# Remote Linux runner operations

Deploy the [standalone broker and stock Argo plugin](runner-broker.md) before enrolling workers.
Set the runner's server URL to the broker's HTTPS origin and verify its certificate.
Workers use single-use, pool-scoped join tokens, then sign requests with their enrolled Ed25519 key.

Prefer a dedicated Linux account with an existing **rootless host daemon**: `argo-runner run --docker-host unix:///run/user/1000/docker.sock --policy /etc/argo-runner/policy.json` (replace 1000 with that account's UID).
This avoids nested Docker and its outer-container exemptions; the runner still controls every container and volume owned by that daemon.
Never give job containers the socket.
See the [broker admin token schema](runner-broker.md#scoped-admin-tokens) and [strict-reference workflow example](runner-broker.md#install-for-one-trust-domain).

## Containerised runner (DinD)

The release image is `ghcr.io/zazathomas/workflows-runner:4.1.6` for release 4.1.6; use a build containing these changes for the new commands.
For stronger job isolation, install the runtime and use the [Sysbox](../deploy/runners/policy-sysbox.json) or [gVisor](../deploy/runners/policy-gvisor.json) policy.

`Dockerfile.runner` builds one image with the runner binary and a Docker daemon.
It pins Docker 29.10.0 rootless DinD and rebuilds runc 1.5.3, RootlessKit 3.3.0 and the containerd 2.4.2 shim with `golang.org/x/net` 0.62.0 to fix vulnerabilities in the bundled helpers.
The helper sources have pinned commits and archive checksums in the Dockerfile.
The worker omits the unused Compose, buildx and `ctr` clients.
When updating these pins, scan both architectures and run the DinD smoke test and stock-Argo runner conformance before publishing.
The default flavour is rootless DinD; the operator picks the flavour at start with `DIND_MODE`:

| Mode | Start with | Notes |
| --- | --- | --- |
| `rootless` (default) | UID 1000, `--device /dev/fuse --device /dev/net/tun --security-opt seccomp=unconfined --security-opt apparmor=unconfined --security-opt systempaths=unconfined` | dockerd runs under RootlessKit. These flags avoid a privileged outer container but remove its default syscall, AppArmor and masked-path protections. Verify cgroup delegation before relying on job resource limits. |
| `privileged` | `-u 0 --privileged --cgroupns=private -e DIND_MODE=privileged` | Works with Linux containers on Docker Desktop for macOS and with Docker Engine on Linux. Use on a trusted, dedicated or disposable host: a container escape can reach the Docker host. |
| `sysbox` | `-u 0 --runtime=sysbox-runc -e DIND_MODE=sysbox` | dockerd runs inside Sysbox without `--privileged`. Requires a Linux host with Sysbox installed. |

The runner starts the bundled Docker entrypoint to prepare nested cgroups before accepting jobs.
Use a private cgroup namespace, and do not mount the host cgroup tree or Docker socket into DinD.
The inner daemon listens only on its Unix socket, which the executor never mounts into jobs.
Rootless DinD needs unprivileged user namespaces; on hosts exposing `kernel.apparmor_restrict_unprivileged_userns`, this launch requires `0`.
That sysctl affects every process on the host; the flags also remove the outer seccomp and AppArmor filters and expose normally masked system paths.
Use a rootless host daemon instead if you cannot accept those changes.
For Compose, combine `deploy/runners/docker-compose.yml` with `deploy/runners/docker-compose.rootless.yml` or `deploy/runners/docker-compose.privileged.yml`.
To check a rebuilt image on either host, run `hack/test-runner-dind.sh <runner-image>` on a disposable Docker host.
The check starts a real job and verifies CPU, memory, and PID limits inside it.
The image ships the most restrictive policy (no registries allowed); mount your own at `/etc/argo-runner/policy.json` (examples in [`deploy/runners/`](../deploy/runners/)).
Enrolment persists in the `runner-state` volume.

## Inspect a runner

In Runner Fleet, select a hostname (or the runner ID if no hostname is set) to expand its details.
The page shows a pool when you may `get` the virtual `argoproj.io/runnerpools` resource in the pool's namespace, and it offers Drain, Resume, and Revoke only when you may `update` that resource and argo-server runs the pool's broker entry in managed mode; see [fleet permissions](runner-broker.md#fleet-permissions-on-argo-server) and [broker modes](runner-broker.md#broker-modes-on-argo-server).
Enrollment does not go through the page: mint a join token with `argo-runner-broker mint` and an operator token, as [Install for one trust domain](runner-broker.md#install-for-one-trust-domain) describes.
The runner samples the first active non-loopback interface with a private IPv4 or IPv6 address at startup and reports that address and its MAC on signed claim polls.
In DinD these belong to the runner container's network namespace, not necessarily the physical host.
The broker records the TCP peer IP separately; behind an ingress or signing gate it may see only the proxy.
If you know the runner's NAT address, pass it explicitly, for example `argo-runner run --nat-ip 203.0.113.7 --policy /etc/argo-runner/policy.json`.
The runner does not contact an external IP lookup service, and missing addresses display as “Not reported”.
Run `argo-runner-broker migrate` before upgrading the broker; existing workers do not need to re-enroll.

## Running the runner natively

1. Create an unprivileged user with rootless Docker; the runner needs only that user's Docker socket.
2. Install `dist/argo-runner` (from `make runner` or the released image) as `/usr/local/bin/argo-runner`.
3. Write `/etc/argo-runner/policy.json` and provision `/etc/argo-runner` (owned by the runner user, `0700`).
4. Mint a token with `argo-runner-broker mint 15m` and deliver it in a read-only file accessible only to the runner account:

   ```sh
   ARGO_RUNNER_JOIN_TOKEN_FILE=/run/secrets/join argo-runner enrol \
     --server https://runner-broker.example.com --flavour native --labels linux,build
   ```

   For interactive use, `--join-token "$JOIN_TOKEN"` overrides the file but exposes the token in process arguments.
   Omit the token after enrollment; use `argo-runner update --labels linux,gpu --hostname build-01` to change the same identity later.
5. Run the claim loop under systemd:

```ini
[Unit]
Description=Argo Workflows remote runner
# Start the rootless daemon as the runner user first (enable lingering for boot).

[Service]
User=argo-runner
Group=argo-runner
ExecStart=/usr/local/bin/argo-runner run --docker-host unix:///run/user/1000/docker.sock --policy /etc/argo-runner/policy.json
Restart=on-failure
RestartSec=5
NoNewPrivileges=true
ProtectSystem=strict
ProtectHome=true
PrivateTmp=true
ReadWritePaths=/etc/argo-runner
CapabilityBoundingSet=
AmbientCapabilities=

[Install]
WantedBy=multi-user.target
```

`--once` claims and runs a single job, then exits; use it on throwaway hosts.
Runner environment variables are listed in [environment variables](environment-variables.md).

## Policy file

The operator owns the policy; it can only restrict what the control plane requests.

```json
{
  "allowedRegistries": ["docker.io"],
  "requireDigest": true,
  "allowRoot": false,
  "allowEgress": false,
  "runtime": "",
  "jobSigners": [],
  "cosignKeys": [],
  "cosignPath": "cosign",
  "maxCPUMillis": 4000,
  "maxMemoryMB": 8192,
  "defaultCPUMillis": 1000,
  "defaultMemoryMB": 1024,
  "workspaceMB": 1024,
  "readOnlyMounts": [],
  "writableMounts": [],
  "credentials": []
}
```

- `workspaceMB`: a positive value requires a volume driver that accepts the quota. The runner probes before claiming and checks again for each job. Set `allowUnenforcedWorkspaceQuota: true` only if an unbounded volume is acceptable. The default quota is 1024 MiB and has the same enforcement requirement.
  Before upgrading a runner that previously warned about an unenforceable quota, configure quota support or explicitly accept the disk-fill risk with that opt-out.
- `registryCredentialHelpers`: map an allowed registry to its Docker helper suffix, for example `{"registry.example.com":"ecr-login"}`. Install `docker-credential-ecr-login` on the runner PATH and provision read-only pull access. The runner checks registry login at startup and fetches fresh credentials for each pull; registry login does not prove access to every repository.
- `cosignKeys`/`cosignPath`/`cosignTimeout`: verify every job image with the operator-installed `cosign` binary before the container is created. Fail closed (missing binary, timeout, or no key verifying rejects the job), and images must be digest-pinned. Verification does not require a transparency log entry, so the pinned keys are the whole trust anchor.
- `allowEgress`: no destination allow-list. A job with egress reaches every network the runner host can, including `169.254.169.254` and private ranges; the runner warns when it is on.
- `runtime`: the only way to select a sandbox runtime (the control plane has no field for it).
- `jobSigners`: pinned job-spec signer keys (see [the gate](#signed-job-specs-gate)).
- `readOnlyMounts`: operator-owned host paths mounted read-only into job containers (format `"/host/path:/container/path"` or `"/host/path:/container/path:ro"`). Use on a dedicated runner pool for SSH keys, `tbot` or Vault Agent certificate directories, or config files. Writable options, Docker sockets, `/work`, and `/tmp` targets are rejected, and `initWorkspace` never receives these mounts. For non-root jobs (`65534:65534`), set SSH private key ownership and mode to `65534:65534` and `0400`.
- `writableMounts`: operator-owned host directories mounted read-write into job containers (format `"/host/path:/container/path"` or `"/host/path:/container/path:rw"`). Use only on a dedicated, trusted runner pool when jobs must persist files on the runner host. Host system directories (`/etc`, `/proc`, `/sys`, `/dev`, `/boot`, `/root`, `/usr`, `/bin`, `/sbin`, `/lib`, `/lib64`, `/run`, `/var/run`), Docker sockets, `/work`, and `/tmp` targets are refused, and `initWorkspace` never receives these mounts. For non-root jobs, `chown 65534:65534` the host directory.
- `credentials`: names of [credentials registered on the broker](runner-broker.md#manage-credentials) that this runner accepts. It is an allow-list that can only restrict: the broker injects the values of each requested credential into the job environment when a runner claims the job, and the runner refuses a job that names a credential missing from this list before it creates any container. Empty (the default) accepts none. The runner redacts injected values from streamed job logs, but `docker inspect` on the host still shows them.
  The policy no longer accepts a list of operator-owned `.env` files; a policy that still carries that entry fails at startup. To migrate, run `argo-runner-broker credential import ansible.env --name ansible` with the broker configuration, then add `"credentials": ["ansible"]` to the policy.

Sandbox presets ship in [`deploy/runners/`](../deploy/runners/): `policy-gvisor.json` (`runsc`), `policy-sysbox.json` (`sysbox-runc`), `policy-kata.json` (`kata-runtime`), all requiring digest-pinned images with egress off.
Install the runtime on the host, then mount the preset as `/etc/argo-runner/policy.json`.

## Signed job specs (gate)

`argo-runner gate --server https://runner-broker.example.com --listen 127.0.0.1:8081 --key /etc/argo-runner/gate-key` runs an operator-local proxy that signs every claimed job spec with an Ed25519 key (printed on start).
Point the runner at the gate (`argo-runner run --server http://127.0.0.1:8081`) and pin the printed public key in `jobSigners`; the runner then refuses any job whose spec is not signed and fails the node with `job spec has no valid signature`.
The gate signs what the broker returned, including a forged spec from a compromised server, so it protects the transport between gate and runner, not against a compromised control plane.
A claim response larger than 64 MiB is passed through unsigned (and therefore rejected).
Rotation: start a second gate with a new key, add its public key to `jobSigners`, retire the old one.
