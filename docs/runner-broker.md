# Run a workflow on Kubernetes and remote Linux

Use native Argo templates for Kubernetes steps and the `runner` executor plugin for remote steps.
The stock controller and agent run both kinds of step without `disableAgentPodCreation`.
The plugin submits the resolved step and polls for its result over HTTPS.
The standalone broker keeps queue and attempt state in PostgreSQL and stores job credentials encrypted under its own key; the remote `argo-runner` still enrolls and polls over its existing signed protocol.
Neither the broker nor remote workers need Kubernetes credentials.

## Install for one trust domain

The [example manifests](../deploy/runner-broker/) use Argo Workflows v4.1.6, namespace `builds`, and pool `build`.
Each broker deployment serves one namespace and pool; use separate credentials and broker deployments for distinct trust domains.

1. Build and publish the image using `docker buildx build --platform linux/arm64,linux/amd64 -f Dockerfile.runner-broker -t "$BROKER_IMAGE" --push .` after setting `BROKER_IMAGE` to your registry and tag.
   Verify the pushed image and replace the references in both manifests with its registry digest.
2. Create `runner-system` and `builds`, and provision a dedicated PostgreSQL database with TLS verification for the broker's database connection.
   Run `argo-runner-broker migrate` with `BROKER_DATABASE_URL` before starting the broker.
3. In `runner-system`, create Secrets `runner-broker-database` (key `url`), `runner-broker-tls` (`tls.crt` and `tls.key`), and `runner-broker-plugin` (`token`).
   Generate the key that encrypts stored credentials and keep it in the Secret `runner-broker-credential-key` (key `key`); [Manage credentials](#manage-credentials) describes how the broker uses it.

   ```bash
   argo-runner-broker credential keygen \
     | kubectl -n runner-system create secret generic runner-broker-credential-key --from-file=key=/dev/stdin
   ```

   Copy only the plugin token to a separate Secret named `runner-broker-plugin` in `builds`.
   Use a random token with at least 32 bytes of entropy and certificates trusted by both the plugin and workers.
   The certificate must cover the Service hostname and any separately configured worker-facing hostname.
   If you issue it from a private CA, inject its PEM into the plugin through `BROKER_CA_PEM` and configure the workers to trust that CA.
4. Apply `broker.yaml`, `plugin.yaml`, and `workflow-rbac.yaml`.
   Give the controller its upstream task-set permissions, including `patch` on `workflowtasksets/status` for reconciliation.
   The example creates the token Secret the stock v4.1 agent mounts for `runner-workflow`.
   Keep that Secret scoped to the workflow service account and out of reach of job authors.
   Enable `ARGO_EXECUTOR_PLUGINS=true` on the controller, leave workflow-level plugins disabled, and set `disableAgentPodCreation: false` in its configuration.
   Remove the old `ARGO_SERVER_RUNNERS_*` environment variables and runner-specific RBAC from any previous installation.
5. Expose the broker to the worker network with TLS and ingress request limits.
   Expose the runner protocol to workers; restrict `/v1/plugin/submit` to the trusted agent network at the ingress or use a private Service route for it.
   Do not log request queries, bodies, or authorization headers.
6. Run `argo-runner-broker mint 15m` in the operator environment with the broker configuration to get a single-use pool token.
   Enroll each runner against the broker HTTPS origin and use a fresh credentials directory when migrating from the embedded dispatcher.
   Remove the join token after enrollment and run the existing `argo-runner run` with a restrictive local policy.
   Use `argo-runner-broker revoke RUNNER_ID` to revoke a worker.
7. Submit [the mixed workflow](../examples/mixed-runner-broker.yaml).
   It starts in a Kubernetes pod, executes a remote step, then checks the returned artifact in another Kubernetes pod.

Keep the plugin credential, plugin ConfigMap, agent pod, and task-set status out of reach of workflow authors.
In particular, a Kubernetes pod creator can normally ask the kubelet to inject a namespace Secret even without Kubernetes `get` on that Secret.
Use operator-owned templates and admission controls to prevent arbitrary Secret references, service account selection, agent access, and pod patches in the plugin namespace.
Apply NetworkPolicy with a CNI that enforces it, and use disposable or sandboxed workers for jobs that cross a trust boundary.

## Retries, limits, and migration

Specify `node: "{{node.name}}"` on each remote step.
If the template uses Argo `retryStrategy`, also include `retry: "{{retries}}"` in the `runner` body so each Argo retry has a distinct broker identity.
Repeated plugin calls with the same workflow UID, node name, retry index, and input body return the same job.
If a worker misses its lease, the broker can give the job another attempt; it rejects results and uploads from the previous claim.
Jobs with external side effects still need idempotency because execution is at least once.
The broker asks the worker to stop on heartbeat if Argo has not polled the step for two minutes or the deadline expires.
The deadline includes time spent queued and defaults to 30 minutes.

The broker supports parameters, inline raw inputs and UTF-8 output artifacts, with a combined maximum of four artifacts and caps of 256 KiB on aggregate input data and on each output.
Logs are persisted in PostgreSQL with a per-attempt cap of 1 MiB.
To enable the operator-scoped **Runner Fleet** page (`/runners`) and live remote step log streaming in the Run's Logs panel, configure a dedicated `BROKER_ADMIN_TOKEN_FILE` on each broker and point `argo-server` at those brokers with `ARGO_SERVER_RUNNER_BROKERS` or `ARGO_SERVER_RUNNER_BROKERS_FILE`.
Viewing the Runner Fleet page and draining or revoking workers requires caller-scoped authentication (client auth or SSO with RBAC) with Kubernetes RBAC to `update` `workflowtasksets` in the pool's namespace.
Managing credentials needs the same access plus `update` on `secrets` in the pool's namespace; see [Manage credentials](#manage-credentials).
Streaming live logs for a remote step requires read access to the Workflow in Kubernetes.
You can also drain or revoke workers directly from the CLI with `argo-runner-broker drain RUNNER_ID` and `argo-runner-broker revoke RUNNER_ID`.
Draining stops a worker from claiming new jobs while allowing its active attempt to finish; revoking immediately terminates its access.
This implementation does not provide object-store transfers, worker attestation, or automatic retention of completed jobs.
Job credentials come from the broker's own encrypted store; the broker does not read Kubernetes Secrets.
Monitor database growth and archive it according to your retention policy; deleting a job record while Argo may still poll it removes its idempotency record.
Drain any old runs before updating argo-server; the embedded dispatcher and its API have been removed.
For rollback, drain the broker before returning to the previous server image and controller configuration.
Pending broker jobs do not transfer back to the previous dispatcher.

## Manage credentials

Register job credentials on the broker instead of placing `.env` files on runner hosts.
The broker stores each credential in PostgreSQL with its values encrypted (AES-256-GCM) and injects the values into the job environment only when a runner claims a job that asks for the credential.
No API returns a value: list, read, and write responses carry the name, the key names, the version, timestamps, and the last writer.

### Provision the key

1. Generate a key with `argo-runner-broker credential keygen`.
2. Store the output, unchanged, in the Secret `runner-broker-credential-key` (key `key`) in `runner-system`.
   `broker.yaml` mounts that Secret read-only at `/etc/broker-credential-key/key` and sets `BROKER_CREDENTIAL_KEY_FILE` to the path.
3. Use the same key on every broker replica and in the operator environment where you run the `credential` commands.

Without a key the broker still starts, but its credential endpoints answer `503 runner credentials are not configured on this broker` and every job that names a credential fails instead of running.
Back up the key with the database: the stored values are unreadable without it, and anyone who holds both the key and a database backup can read every credential.
Keep the key off the runner hosts and out of the plugin.

### Register, rotate, and delete credentials

Run the CLI with the broker configuration (`BROKER_DATABASE_URL`, `BROKER_NAMESPACE`, `BROKER_POOL`, and `BROKER_CREDENTIAL_KEY_FILE`); it writes to the database directly and needs no admin token.

```bash
argo-runner-broker credential import ansible.env --name ansible  # migrate an existing .env file
argo-runner-broker credential list
argo-runner-broker credential delete ansible
```

`import` accepts the format the runner used to load from host `.env` files: `KEY=VALUE` lines, `#` comments, optional `export ` prefixes, single or double quotes, and `\n` escapes.
`set` writes or replaces the entries of one credential without a file.
You can also open the pool's credentials panel on the Runner Fleet page to list credentials, create or replace one, and delete one.
A credential name is a DNS-1123 label of at most 32 characters.
A pool stores at most 64 credentials (a further write fails with `409 credential limit reached`), one job requests at most 16, and the plaintext of one credential is at most 256 KiB.

Replacing a credential with `import`, `set`, or the page creates a new version.
A claim that starts afterwards receives the new values; an attempt that has already started keeps the values it was given.
`argo-runner-broker credential rekey` re-encrypts every stored credential under a new key.
Run it with the current key in `BROKER_CREDENTIAL_KEY_FILE` and a fresh key from `credential keygen`, then restart the broker with the new key.

### Reference credentials from a template

```yaml
plugin:
  runner:
    node: "{{node.name}}"
    pool: build
    credentials: [ansible]
    image: ghcr.io/org/ansible@sha256:<digest>
    command: [ansible-playbook]
    args: [site.yml]
```

The broker validates the names when the plugin submits the step, so an unknown name fails the step before it is queued.
When a runner claims the job, the broker decrypts the credentials and adds each entry to the job's environment as a secret variable tagged with the credential name.
The values are not stored with the job's request and do not change its idempotency fingerprint.
A job-supplied variable with the same name is dropped in favour of the credential value.
The runner redacts the values from streamed logs like any other secret variable; `docker inspect` on the host still shows them.

The runner policy's `credentials` allow-list decides which names a host accepts (see [the policy file](runners.md#policy-file)); a job that names a credential the runner does not allow fails before any container is created.
Request a credential only from a template you trust, because the job container can read every value you request for it.

### Required RBAC on argo-server

argo-server proxies `/api/v1/extensions/runner-fleet/pools/{namespace}/{pool}/credentials` and `/credentials/{name}` to the broker's admin API, so credential management needs the `BROKER_ADMIN_TOKEN_FILE` and `ARGO_SERVER_RUNNER_BROKERS` configuration described above.
Both paths require caller-scoped authentication (client auth or SSO with RBAC):

- Listing and reading credentials require `update` on `workflowtasksets` in the pool's namespace, the same check as the Runner Fleet page.
- Creating, replacing, or deleting a credential additionally requires `update` on `secrets` in the pool's namespace.

argo-server forwards the caller's user name, and the broker records it as the credential's last writer.
A Role for operators allowed to manage credentials in `builds` (bind it with a RoleBinding):

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: runner-fleet-credentials
  namespace: builds
rules:
  - apiGroups: [argoproj.io]
    resources: [workflowtasksets]
    verbs: [update]
  - apiGroups: [""]
    resources: [secrets]
    verbs: [update]
```

## Decoupling into a standalone repository

The remote runner subsystem has zero imports from `server/` or `workflow/`, so you can extract it into its own repository (for example, `argo-remote-runner`) without changing `argo-server` or the UI.

1. **Move files to the new repository**:
   - Go packages: `runner/`, `pkg/runner/api/`, `cmd/argo-runner/`, and `cmd/argo-runner-broker/`.
   - Container builds: `Dockerfile.runner` and `Dockerfile.runner-broker`.
   - Manifests and docs: `deploy/runner-broker/`, `deploy/runners/`, `docs/runner-broker.md`, `docs/runners.md`, `docs/runner-threat-model.md`, `examples/mixed-runner-broker.yaml`, and `examples/runner-labels-gpu.yaml`.
2. **Initialize a standalone Go module**:
   - Run `go mod init github.com/<org>/argo-remote-runner` and rewrite internal imports from `github.com/argoproj/argo-workflows/v4/{runner,pkg/runner/api,cmd/argo-runner}` to the new module path.
   - Replace the two small internal utility imports (`util/logging` → stdlib `log/slog`, and `util/cmd` → direct `spf13/cobra` flags).
   - Keep `github.com/argoproj/argo-workflows/v4` as a normal `go.mod` dependency (or vendor the narrow JSON structs) for the two upstream API types used by `runner/broker/plugin.go` and `pkg/runner/api/template.go`: `pkg/apis/workflow/v1alpha1` and `pkg/plugins/executor`.
3. **Move CI and release workflows**:
   - Move the runner/broker build, unit/integration test, DinD conformance, and GHCR image-publish jobs out of this fork's GitHub Actions workflows into the new repository.
   - Publish `argo-runner` and `argo-runner-broker` images on their own semver cadence, independent of upstream Argo Workflows releases.
4. **Remove runner artifacts from this fork**:
   - Delete the moved directories, Dockerfiles, and Makefile targets so this fork remains a minimal `argo-server` + embedded UI overlay.

