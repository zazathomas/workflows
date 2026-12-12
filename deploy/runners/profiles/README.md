# Runner policy profiles

Each directory holds the operator-owned policy for one [broker profile](../../runner-broker/profiles/).
Mount it read-only at `/etc/argo-runner/policy.json` or pass it with `--policy`.

| Profile | Runtime | Egress | Digest required | CPU ceiling | Memory ceiling | Workspace |
| --- | --- | --- | --- | --- | --- | --- |
| [evaluation](evaluation/policy.json) | Daemon default | Allowed | No | 4000 mCPU | 8192 MB | 4096 MiB, enforcement optional |
| [standard](standard/policy.json) | Daemon default | Allowed | Yes | 4000 mCPU | 8192 MB | 4096 MiB, enforced |
| [restricted](restricted/policy.json) | `runsc` | Denied | Yes | 2000 mCPU | 4096 MB | 1024 MiB, enforced |

All three policies run jobs as an unprivileged user, allow no writable host mounts and accept no broker credentials by default.
Before production use, add the registries you own, pin `jobSigners` to the public key printed by `argo-runner gate`, install the public key named in `cosignKeys`, and name the broker credentials under `credentials`.
The restricted policy fails closed when `cosign` or its key is missing; install gVisor and verify that the `runsc` runtime is registered with Docker before starting the runner.
Keep private keys, credential values and registry credentials off the runner host.

The policies are ordinary [runner policy files](../../../docs/runners.md#policy-file); every field can only restrict what the broker requests.
[The deployment profiles guide](../../../docs/runner-profiles.md) explains mounts, quotas, network, TLS, upgrade and rollback.
