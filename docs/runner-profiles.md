# Deployment profiles for the broker and runners

Use one of three starting points instead of editing the single example in `deploy/runner-broker/`.
The profiles change limits, signatures, runtime and network reach; they do not change the broker or runner protocol.
The manifests and policies are in [`deploy/runner-broker/profiles/`](../deploy/runner-broker/profiles/) and [`deploy/runners/profiles/`](../deploy/runners/profiles/), with a README beside each set.
`runner/deployment_profiles_test.go` parses every profile and checks the broker security context, TLS, probes, quotas and policy ceilings.

## Choose a profile

| Profile | Use it for | Broker network policy | Runner runtime | Egress | Image digest | Signature hooks |
| --- | --- | --- | --- | --- | --- | --- |
| [evaluation](../deploy/runner-broker/profiles/evaluation/broker.yaml) | A disposable cluster or a first trial | No | Daemon default | Allowed | Optional | None |
| [standard](../deploy/runner-broker/profiles/standard/broker.yaml) | A production pool of trusted job authors | Yes | Daemon default | Allowed | Required | Add per pool |
| [restricted](../deploy/runner-broker/profiles/restricted/broker.yaml) | Untrusted or regulated job authors | Yes | `runsc` | Denied | Required | Add before rollout |

A profile is a starting point, not a complete security review.
The standard and restricted policies leave `jobSigners` and `cosignKeys` empty because only you can supply the public keys.
Add them before you depend on signatures; the restricted policy fails closed once a key is configured but `cosign` or its public key is missing.

## Broker limits

| Profile | Replicas | Concurrency | Max queued | DB connections | Claim waiters | Retention | Request / limit | Namespace quota |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| Evaluation | 1 | 2 | 256 | 8 | 128 | 24 hours | 100m / 128Mi, 1 / 512Mi | No |
| Standard | 1 | 8 | 2048 | 32 | 1024 | 30 days | 250m / 256Mi, 2 / 1Gi | Yes |
| Restricted | 1 | 4 | 1024 | 16 | 256 | 30 days | 250m / 256Mi, 1 / 768Mi | Yes |

Every profile runs the broker as UID/GID `65532` with a read-only root filesystem, no service-account token, `allowPrivilegeEscalation: false`, all capabilities dropped and the `RuntimeDefault` seccomp profile.
`BROKER_INTEREST_SECONDS` is `900` in every profile; use the same value on every replica.

## Runner limits

| Profile | Runtime | Egress | Digest required | CPU ceiling | Memory ceiling | Defaults | Workspace |
| --- | --- | --- | --- | --- | --- | --- | --- |
| Evaluation | Daemon default | Allowed | No | 4000 mCPU | 8192 MB | 1000 mCPU, 2048 MB | 4096 MiB, enforcement optional |
| Standard | Daemon default | Allowed | Yes | 4000 mCPU | 8192 MB | 1000 mCPU, 2048 MB | 4096 MiB, enforced |
| Restricted | `runsc` | Denied | Yes | 2000 mCPU | 4096 MB | 500 mCPU, 1024 MB | 1024 MiB, enforced |

All three policies set `allowRoot: false`, allow no writable host mounts and accept no broker credentials.
The evaluation profile sets `allowUnenforcedWorkspaceQuota: true` so a trial can start without a quota-capable volume driver; its jobs can fill the runner disk.
The standard and restricted profiles require a driver-enforced quota and refuse to claim a job when the driver cannot enforce it.

## Registries and signatures

`allowedRegistries` matches the registry domain of the image reference, not a repository path.
The evaluation and standard policies allow `docker.io`, `ghcr.io` and `registry.k8s.io`; the restricted policy allows `ghcr.io` only.
Replace those lists with the registries you own, and map private registries to a Docker credential-helper suffix with `registryCredentialHelpers`.
Never put registry credentials on a worker; use a read-only pull credential and a dedicated helper account.

The standard and restricted policies require digests, so a tag cannot change what a claimed job runs.
Pair a private registry with `cosignKeys` and install the public key and the `cosign` binary on the runner; verification fails closed.
Pin `jobSigners` to the public key printed by `argo-runner gate` when every job must pass the operator's signer.
The gate proves transport integrity, not that a trusted party composed the job; the registry allow-list, credentials allow-list and sandbox runtime remain the effective limits.
Digest pinning and signatures do not grant network isolation by themselves; keep the restricted profile's `allowEgress: false` when a job must not reach anything else.

## Runtime and mounts

The `runtime` field is the only place a sandbox runtime is selected; the control plane cannot set it.
Leave it empty to use the daemon default, or install the runtime and set `runsc`, `kata-runtime` or `sysbox-runc`.
The restricted policy expects gVisor's `runsc`; verify that Docker lists the runtime and run a smoke job before accepting work.
Matching presets for the existing runtime images are [`policy-gvisor.json`](../deploy/runners/policy-gvisor.json), [`policy-sysbox.json`](../deploy/runners/policy-sysbox.json) and [`policy-kata.json`](../deploy/runners/policy-kata.json).

All shipped profiles keep `readOnlyMounts` and `writableMounts` empty.
Add `"/host/path:/container/path"` or `"/host/path:/container/path:ro"` only for operator-owned files a job needs, such as an SSH key or a Vault Agent certificate directory.
For non-root jobs, `chown 65534:65534` the host path and use mode `0400` for private keys.
The runner refuses system directories, Docker sockets, workspace and tmp targets, and duplicate targets.
Add `writableMounts` only on a dedicated, trusted pool, because the job can change anything in that host directory.

Mount the policy itself read-only, as [`runner-deployment.yaml`](../deploy/runners/runner-deployment.yaml) does, and keep it out of reach of job authors.
Workers hold no Kubernetes credentials and mount no service-account token.

## TLS

The broker terminates HTTPS with `BROKER_TLS_CERT` and `BROKER_TLS_KEY`, mounted read-only from `runner-broker-tls`.
The certificate must cover the Service name and every worker-facing hostname.
For a private CA, give workers `BROKER_CA_FILE` or `BROKER_CA_PEM`; do not use `ARGO_RUNNER_INSECURE_SKIP_TLS_VERIFY` outside a throwaway test.
Use a database DSN with `sslmode=verify-full` and a CA the broker trusts; the profiles read the DSN from the `runner-broker-database` Secret.
Keep the plugin token, scoped admin tokens and credential key in separate Secrets from the database and from workers.
The broker image is distroless; reload changed token or keyring files with `SIGHUP` from a debug container instead of restarting the process.

## Network policy

The standard and restricted manifests ship a `NetworkPolicy` that allows ingress on port 8443 from the `builds` plugin namespace and the `ingress-nginx` controller, and egress only to PostgreSQL on 5432 in the `database` namespace and to cluster DNS in `kube-system`.
Rename those namespaces, or remove the policy when your CNI does not enforce it.
A network policy grants nothing by itself; the plugin namespace still needs the broker Service route, and external workers still need TLS and a restricted ingress path.
Restrict `/v1/plugin/submit` to the trusted agent network and do not expose the broker's admin or credential routes publicly.
The evaluation profile omits the policy so a disposable cluster can start without labels; do not carry that omission into production.
Do not give job containers the Docker socket or reach the cloud metadata address; the restricted profile denies egress and the runner's per-job network is internal.

## Quotas and back-pressure

The standard and restricted `ResourceQuota` leaves room for one rolling update of the single broker replica; adjust or remove it when other workloads share `runner-system`.
`BROKER_CONCURRENCY` caps simultaneous attempts, `BROKER_MAX_QUEUED` returns `429` when the queue is full, and `BROKER_DB_MAX_OPEN_CONNS` bounds database connections per replica.
The runner's `maxCPUMillis`, `maxMemoryMB` and `workspaceMB` are separate limits: the broker resource quota does not bound a remote job, and a runner ceiling does not bound the broker.
Size `workspaceMB` for the largest artifact a job writes, and keep quota enforcement enabled on production hosts.

## Backups, audit and retention

Back up PostgreSQL with point-in-time recovery, and back up the credential-key Secret in a separate backup set with separate access.
A database backup plus the key reveals every credential; losing the key loses every stored credential.
Keep the key off runner hosts and out of the plugin, and use `BROKER_CREDENTIAL_KMS` when a database backup must not expose data keys.
Test a restore into a disposable namespace before you rely on it.

The standard and restricted profiles set `BROKER_RETENTION_HOURS=720`, so finished jobs, their log chunks and intermediate outputs are pruned after 30 days.
Administrative audit records and attempt metadata use their own configurable retention, which defaults to 30 days and is independent of job pruning; see [the broker guide](runner-broker.md) for the audit retention and pool-scoped export settings.
The broker deletes intermediate outputs unless an approved retention policy requires them, and it caps a job's persisted log at 1 MiB per attempt.
Deleting a job record removes its idempotency record, so do not prune a job while Argo may still poll it.

## Component health

Check each component separately; one optional report must not decide whether live workflows are served.

| Component | Check | Failure effect |
| --- | --- | --- |
| argo-server process and UI | `/api/v1/info`, the readiness probe and a UI load | The server is not ready; live workflow APIs may be unavailable. |
| Template informer/cache sync | Server startup and informer logs, then a template read | A stale cache can show old templates; it does not widen authorization. |
| Workflow archive | An archived-workflow query and the archive database health | Archived queries fail; live workflows remain available when the archive is optional. |
| Broker database | Broker logs, admin fleet health and a claim/result cycle | New claims and administrative changes fail; the liveness probe checks only the listener, so the process is not restarted in a loop and live Kubernetes workflows keep running. |
| Credential provider or KMS | Credential metadata, a job that requests a credential, and the fleet's scoped reason | Only jobs that need an unavailable credential wait; jobs without credentials continue. |

The broker reports bounded reasons such as no compatible worker, busy, draining, pool full, credential unavailable and retry delayed.
Those reasons are scoped to the pool you may read; the Runner Fleet page never shows another namespace's pool.
The liveness probe is a TCP check by design, so a database or KMS outage does not make Kubernetes restart the broker.
The test in `runner/deployment_profiles_test.go` enforces that separation for every profile.

## Provisional high availability

The profiles keep `replicas: 1` and annotate support `runner-profiles.argoproj.io/ha: provisional`.
Do not claim multi-replica availability until the Phase 4 recovery tests pass for two servers and two brokers.
If you scale a broker before then, use one shared PostgreSQL database, the same keyring or KMS, the same scoped token list, and the same `BROKER_CONCURRENCY` and `BROKER_INTEREST_SECONDS` on every replica.
Do not publish an HA claim from a single successful rolling update.

## Upgrade

1. Back up the database and the credential-key Secret, and test the restore path.
2. Verify the new broker and runner digests with `cosign verify` and keep the previous signed digests available.
3. Raise `BROKER_INTEREST_SECONDS` if controller maintenance will stop agent polling for longer than 15 minutes.
4. Drain the pool, stop every broker replica, take a final backup and run `argo-runner-broker migrate` with the new image and the production DSN.
5. Apply the broker manifest for your profile, roll out the single replica and check readiness, the fleet page and a claim/result cycle.
6. Apply the runner policy ConfigMap, drain workers if the policy becomes stricter, restart the runner and enroll or verify a worker.

The [execution ID migration](runner-audit.md#migration-and-upgrade) changes the attempt primary key.
Do not run a broker that writes the old attempt format on the upgraded database.
Canary one namespace or pool before changing the others, and compare queue age, error rate and database load with your baseline.
The broker guide describes the [admin token](runner-broker.md#scoped-admin-tokens), [credential key](runner-broker.md#manage-credentials) and [mode migration](runner-broker.md#broker-modes-on-argo-server) details.

## Rollback

1. Drain the pool and stop new submissions; pending broker jobs do not transfer to a previous dispatcher.
2. Deploy the previous signed broker and runner digests; do not roll back to an unverified image.
3. Restore the previous policy ConfigMap and broker manifest, then start the runner and verify enrollment, a claim and a result.
4. If the previous binary cannot read the migrated schema, restore the matching database backup; never restore a backup from a different credential key set.
5. Remove temporary interest-window or quota changes once the rollback is complete.

Never broaden authorization or disable TLS to recover service.
Record the tested commit, profile, image digests and validation results with the change.

## Validation

When `hack/conformance-runner-version.sh` creates a disposable Kind cluster, it also runs `hack/conformance-broker-profiles.sh` after the mixed workflow test.
The script deploys each broker profile against a disposable migrated PostgreSQL database and checks rollout, scoped TLS health, database and credential-provider state, and the expected policy and quota objects.
It does not prove CNI enforcement, runner sandbox isolation or a full claim cycle for each policy.
The script skips clusters supplied by the operator.
For local service disruption, issuer verification, external Transit outage, standby promotion and restore, use the [disposable deployment lab](phase4-verification.md#disposable-deployment-lab).

`hack/phase2-check.sh` runs every check in the repository's pinned containers and leaves the host untouched.

```bash
bash -n hack/phase2-check.sh
bash hack/phase2-check.sh compatibility
bash hack/phase2-check.sh ui
bash hack/phase2-check.sh e2e
bash hack/phase2-check.sh all
```

`compatibility` builds the UI bundle, fetches any missing registered upstream tag, runs `make compatibility`, `make test-hack`, `go test ./persist/sqldb/...` and the disposable PostgreSQL broker suite from [`hack/test-broker-postgres.sh`](../hack/test-broker-postgres.sh).
`ui` copies the sources into a throwaway directory before `make test-ui` and `make lint`, so `eslint --fix` cannot change your checkout.
`e2e` installs the locked UI dependencies in the Playwright image, starts the dev server on a private Docker network and runs `playwright.mock.config.ts` against the pinned browser image.
The script reuses the Go module and build caches, the UI `node_modules` volume and the Yarn cache, and keeps a separate `node_modules` volume for the Debian-based Playwright image because native modules are not portable between Alpine and glibc.
It derives the Playwright tag from `ui/yarn.lock` and verifies the running driver matches before the browser tests; override it only with `PHASE2_PLAYWRIGHT_IMAGE` during a deliberate upgrade.
Set `PHASE2_KEEP=1` to keep the E2E dev-server container and network for inspection.

Run the focused profile test directly in the Go image when you are changing only these files:

```bash
docker run --rm -v "$PWD":/src -w /src \
  -v workflows-go-mod:/go/pkg/mod -v workflows-go-cache:/root/.cache/go-build \
  -e GOFLAGS='-mod=readonly -tags=kubernetes_protomessage_one_more_release' \
  golang:1.27.3-alpine3.23 go test -p 3 ./runner -run 'Profile|Policy'
```

## Limitations

The local Phase 2 checks validate profile manifests structurally; only the separate Kind runner conformance lane deploys them.
The network policy namespaces, image references and Secret names are examples you must replace.
The shipped policies do not pin a job signer or a cosign key, and the standard and restricted profiles leave the workspace driver and sandbox runtime installation to you.
Multi-replica support and recovery results are provisional; the [Phase 2 assessment](../argo-assessment.md) records the remaining Phase 4 evidence.
