# Run a workflow on Kubernetes and remote Linux

Use native Argo templates for Kubernetes steps and the `runner` executor plugin for remote steps.
The stock controller and agent run both kinds of step without `disableAgentPodCreation`.
The plugin submits the resolved step and polls for its result over HTTPS.
The standalone broker keeps queue and attempt state in PostgreSQL and stores job credentials encrypted under a keyring of local keys or under data keys wrapped by your key management service; the remote `argo-runner` still enrolls and polls over its existing signed protocol.
Neither the broker nor remote workers need Kubernetes credentials.

## Install for one trust domain

The [example manifests](../deploy/runner-broker/) use Argo Workflows v4.1.6, namespace `builds`, and pool `build`.
Each broker deployment serves one namespace and pool; use separate credentials and broker deployments for distinct trust domains.

1. Build and publish the image using `docker buildx build --platform linux/arm64,linux/amd64 -f Dockerfile.runner-broker -t "$BROKER_IMAGE" --push .` after setting `BROKER_IMAGE` to your registry and tag.
   Verify the pushed image and replace the references in both manifests with its registry digest.
2. Create `runner-system` and `builds`, and provision a dedicated PostgreSQL database with TLS verification for the broker's database connection.
   Run `argo-runner-broker migrate` with `BROKER_DATABASE_URL` before starting the broker.
   When upgrading an existing audit database, [stop all writers and back up first](runner-audit.md#rollback); the attempt key changes.
3. In `runner-system`, create Secrets `runner-broker-database` (key `url`), `runner-broker-tls` (`tls.crt` and `tls.key`), and `runner-broker-plugin` (`token`).
   Generate the key that encrypts stored credentials and keep it in the Secret `runner-broker-credential-key` (key `key`); [Manage credentials](#manage-credentials) describes how the broker uses it.
   Store this Secret in a different backup set from the database, because a database backup plus the key reveals every credential.

   ```bash
   argo-runner-broker credential keygen \
     | kubectl -n runner-system create secret generic runner-broker-credential-key --from-file=key=/dev/stdin
   ```

   Copy only the plugin token to a separate Secret named `runner-broker-plugin` in `builds`.
   Use a random token with at least 32 bytes of entropy and certificates trusted by both the plugin and workers.
   The certificate must cover the Service hostname and any separately configured worker-facing hostname.
   For a private CA, use `BROKER_CA_FILE` to supplement the system trust store on each client.
   Stock ExecutorPlugin ConfigMaps cannot add volumes to the agent pod, and workflow volumes do not propagate to it.
   Bake the public CA bundle into a derived plugin image and point the variable at its path, or set `BROKER_CA_PEM` to just the issuing root.
   Never inject a merged 200 KB bundle through an environment variable: Linux can reject exec before the plugin can report an error.
   Once the process starts, a bad CA, broker URL or plugin token configuration produces an Error node with the configuration reason; an RPC caller still needs the agent token.
   Create `runner-broker-admin` in `runner-system` with the key `tokens.json` holding the [scoped token list](#scoped-admin-tokens), including an operator token with `tokens:write` for enrollment.
4. Apply `broker.yaml`, `plugin.yaml`, and `workflow-rbac.yaml`.
   Apply `fleet-rbac.yaml` as well when people manage the pool from the Runner Fleet page; it holds the [fleet permissions](#fleet-permissions-on-argo-server) they need.
   Give the controller its upstream task-set permissions, including `patch` on `workflowtasksets/status` for reconciliation.
   The example creates the token Secret the stock v4.1 agent mounts for `runner-workflow`.
   Keep that Secret scoped to the workflow service account and out of reach of job authors.
   Enable `ARGO_EXECUTOR_PLUGINS=true` on the controller, leave workflow-level plugins disabled, and set `disableAgentPodCreation: false` in its configuration.
   Remove the old `ARGO_SERVER_RUNNERS_*` environment variables and runner-specific RBAC from any previous installation.
5. Expose the broker to the worker network with TLS and ingress request limits.
   Expose the runner protocol to workers; restrict `/v1/plugin/submit` to the trusted agent network at the ingress or use a private Service route for it.
   Do not log request queries, bodies, or authorization headers.
6. Run `argo-runner-broker mint 15m` with `BROKER_URL` set to the broker HTTPS origin and `BROKER_ADMIN_TOKEN_FILE` pointing at the operator’s bearer token to get a single-use pool token.
   Enroll each runner against the broker HTTPS origin and use a fresh credentials directory when migrating from the embedded dispatcher.
   Remove the join token after enrollment and start `argo-runner run` with a restrictive local policy.
   The fleet snapshot's `lastSeen` (also exposed as `lastHeartbeat`) records the most recent enrollment, claim poll or job heartbeat.
   Use `argo-runner update --labels linux,gpu --hostname worker-1` to update this worker without minting another token.
   Use `argo-runner-broker revoke RUNNER_ID` to revoke a worker.
7. Install the operator-owned [WorkflowTemplate](../examples/mixed-runner-broker.yaml) with `kubectl apply -f examples/mixed-runner-broker.yaml`, then run `kubectl create -f examples/mixed-runner-reference.yaml` to submit the [referencing Workflow](../examples/mixed-runner-reference.yaml).
   This also works with `workflowRestrictions.templateReferencing: Strict`.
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
Each poll of the step refreshes the job's interest window, which lasts `BROKER_INTEREST_SECONDS` (default `900`, or 15 minutes).
The broker asks the worker to stop on heartbeat once Argo has not polled the step for that long or the deadline expires.
Maintenance that stops the controller's agent from polling for longer than the interest window, such as a controller upgrade, a leader election, or an agent pod restart, fails every in-flight remote step in the pool, even on healthy workers.
Raise `BROKER_INTEREST_SECONDS` before such maintenance, lower it again afterwards, and set the same value on every replica.
The deadline includes time spent queued and defaults to 30 minutes.

The broker supports parameters, inline raw inputs and UTF-8 output artifacts, with a combined maximum of four artifacts and caps of 256 KiB on aggregate input data and on each output.
Logs are persisted in PostgreSQL with a per-attempt cap of 1 MiB.
To enable the operator-scoped **Runner Fleet** page (`/runners`) and live remote step log streaming in the Run's Logs panel, configure [scoped admin tokens](#scoped-admin-tokens) on each broker with `BROKER_ADMIN_TOKENS_FILE` and point `argo-server` at those brokers with `ARGO_SERVER_RUNNER_BROKERS` or `ARGO_SERVER_RUNNER_BROKERS_FILE`.
Each open Logs panel holds one live stream, and an argo-server replica serves at most `ARGO_SERVER_MAX_REMOTE_LOG_STREAMS` of them at once (default `64`); a stream opened beyond that cap answers `429` with `Retry-After`.
Viewing the Runner Fleet page requires caller-scoped authentication (client auth or SSO with RBAC).
It shows a pool only to callers who may `get` the virtual `argoproj.io/runnerpools` resource in the pool's namespace, and draining or revoking workers, reading credential metadata, writing credentials, and managing enrollment each need their own permission; see [Fleet permissions on argo-server](#fleet-permissions-on-argo-server).
What argo-server may send a broker also depends on that broker entry's `mode`; see [Broker modes on argo-server](#broker-modes-on-argo-server).
Streaming live logs for a remote step requires read access to the Workflow in Kubernetes and no fleet permission.
You can also drain or revoke workers directly from the CLI with `argo-runner-broker drain RUNNER_ID` and `argo-runner-broker revoke RUNNER_ID`.
Draining stops a worker from claiming new jobs while allowing its active attempt to finish; revoking immediately terminates its access.
This implementation does not provide object-store transfers, worker attestation, or automatic retention of completed jobs.
Administrative events and attempt metadata are retained separately under `BROKER_AUDIT_RETENTION_DAYS` (default 30 days); the [audit guide](runner-audit.md) describes what they contain, how to export them, and how to roll back.
Job credentials come from the broker's own encrypted store; the broker does not read Kubernetes Secrets.
Monitor database growth and archive it according to your retention policy; deleting a job record while Argo may still poll it removes its idempotency record.
Drain any old runs before updating argo-server; the embedded dispatcher and its API have been removed.
For rollback, drain the broker before returning to the previous server image and controller configuration.
Pending broker jobs do not transfer back to the previous dispatcher.

## Scoped admin tokens

The broker's `/v1/admin/*` endpoints accept bearer tokens, and each token carries a subset of these scopes.
When upgrading, configure the token list and roll out the broker first, then switch operator tooling to the matching CLI and remove database and credential-key access from operator clients.
Older operator binaries still have direct database access if they retain those credentials.

| Scope | What it allows |
| --- | --- |
| `fleet:read` | Read the fleet snapshot with `GET /v1/admin/fleet`, which the Runner Fleet page shows. |
| `fleet:write` | Drain or revoke a worker with `POST /v1/admin/workers/{id}/drain` and `/revoke`. |
| `credentials:read` | List credentials with `GET /v1/admin/credentials` and read one with `GET /v1/admin/credentials/{name}`; neither returns a value. |
| `credentials:write` | Store, replace, or delete a credential with `PUT` and `DELETE /v1/admin/credentials/{name}`. |
| `tokens:write` | Mint or invalidate join tokens (`POST /v1/admin/tokens`, `DELETE /v1/admin/tokens/{id}`). Listing outstanding IDs requires `fleet:read`. |
| `logs:read` | Read remote step logs with `GET /v1/admin/logs` and scoped execution history with `GET /v1/admin/attempts`, which the live log stream polls. |
| `retry:write` | Authorize one reassignment after worker loss with `POST /v1/admin/retry` ([manual retry](job-operations.md#remote-retries)). Reserve for operators, never argo-server. |
| `audit:read` | Export this pool's administrative events and attempt history with `GET /v1/admin/audit` and `GET /v1/admin/audit/attempts`; see the [audit guide](runner-audit.md). Give it to an operator token, never to argo-server. |

Set `BROKER_ADMIN_TOKENS_FILE` to a JSON file that lists each token with its scopes, for example one mounted from a Secret:

```json
[
  {"token": "<random string for argo-server>", "scopes": ["fleet:read", "logs:read", "credentials:read"]},
  {"token": "<a different random string for operators>", "scopes": ["fleet:read", "fleet:write", "credentials:read", "credentials:write", "tokens:write"]},
  {"token": "<a third random string for audit exports>", "scopes": ["audit:read"]}
]
```

Each token has 32 to 128 characters without whitespace, each entry lists at least one known scope, and no token appears twice.
A file that breaks these rules stops the broker at startup; a later edit that breaks them keeps the last good tokens and logs the reason without echoing a token.
Send the broker `SIGHUP` to load a changed file without a restart; the same signal also re-reads `BROKER_CREDENTIAL_KEY_FILE`.
The broker image is distroless and has no shell, so send the signal from a debug container that shares the broker's process namespace, which requires permission to create ephemeral containers:

```bash
kubectl -n runner-system debug deploy/runner-broker --image=busybox:1.36 --target=broker -- sh -c 'kill -HUP 1'
```

The broker answers `401` with `WWW-Authenticate: Bearer` when the token is missing or unknown, and `403` naming the missing scope when a valid token lacks it.
argo-server turns both into a `502` on the Runner Fleet page: the first means the broker rejected the token configured on this server, the second that the token is not allowed to do that on the runner broker.

Give argo-server the smallest set of scopes it needs on the read token: `fleet:read` for the Runner Fleet page, `logs:read` for live remote step logs, and `credentials:read` for the credentials panel.
Keep `audit:read` off every token argo-server is given: the fleet page and its proxy routes never read audit records, and exports are an operator task.
Only when operators may drain, resume, revoke, or write credentials from the UI, list `fleet:write` and `credentials:write` on a second token and configure it as `writeToken` or `writeTokenFile` in that broker's `ARGO_SERVER_RUNNER_BROKERS` entry; argo-server uses it only for the calls that change broker state.
The scopes match the [fleet permissions](#fleet-permissions-on-argo-server) one to one.

| Fleet permission in the pool's namespace | Broker scope and the token that carries it |
| --- | --- |
| `get` on `argoproj.io/runnerpools` | `fleet:read`, on the read token |
| `update` on `argoproj.io/runnerpools` | `fleet:write`, on the write token |
| `get` on `argoproj.io/runnercredentials` | `credentials:read`, on the read token |
| `update` on `argoproj.io/runnercredentials` | `credentials:write`, on the write token |
| `update` on `argoproj.io/runnerenrollments` | `tokens:write`, on an operator token at the broker. Keep it off the tokens argo-server is given. |

Never give argo-server a token with `tokens:write`, and keep the broker's legacy single admin token, which carries every scope, off its configuration as well: whoever holds such a token can mint join tokens at the broker directly.
argo-server itself offers no request that mints or revokes a join token, and draining or revoking a worker sends none, so no fleet permission and no worker operation mints a token through argo-server.
Keep a separate token with `tokens:write` for operator tooling that mints join tokens, and never place it in argo-server's configuration or the plugin.
Operator commands use the running broker's HTTPS admin API, including when invoked inside the pod; the CLI never selects a token from the server's token list.
Supply one token via `BROKER_ADMIN_TOKEN_FILE` (preferred) or `BROKER_ADMIN_TOKEN` and use `BROKER_CA_FILE` if needed.
With no admin API configured these commands cannot run; only `migrate` uses the database directly and `credential keygen` needs neither database nor API.
Pod exec is still privileged because it exposes the broker's mounted secrets and database access.
Restrict Kubernetes `pods/exec` and access to the database credentials accordingly.
Run `argo-runner-broker tokens list` to see unspent tokens by ID and expiry, then `argo-runner-broker revoke-token ID` to invalidate one.
Spent and expired tokens do not appear; absence alone does not distinguish the two.
Revoking a worker removes it from the fleet list and the enrolled count on the next refresh; it still contributes to `revokedWorkers`.
Use `argo-runner-broker delete-worker RUNNER_ID` to remove the retained identity without deleting its job history.

`BROKER_ADMIN_TOKEN_FILE` and `BROKER_ADMIN_TOKEN` hold a single token that carries every scope.
Use them only when you do not need scopes; `BROKER_ADMIN_TOKENS_FILE` takes precedence when both are set.

## Audit events and attempt history

The broker records each administrative decision and each job attempt in PostgreSQL.
Worker enrollment, signing-key rotation, drain, resume, revoke, delete, join-token changes, credential changes, credential rekeys and keyring reloads become events with an authenticated identity, forwarded actor, correlation identifier, scoped target and outcome.
Refused admin requests are recorded separately as denials, and a successful mutation commits with its event in one transaction, so a rolled-back change never appears as a success.
Attempt metadata records the worker, start and end of every claim, including retries that abandon an earlier attempt.
Neither record holds a credential value, a request body, a header or log output.

Export the pool's records with an `audit:read` token:

```bash
argo-runner-broker audit --outcome denied
argo-runner-broker audit --attempts --job <job-id>
```

Set `BROKER_AUDIT_RETENTION_DAYS` (default `30`) to change retention; it is independent of `BROKER_RETENTION_HOURS` and cannot be disabled.
The [audit guide](runner-audit.md) covers the schema, authorization, upgrade order, rollback and limitations in full.

## Manage credentials

Register job credentials on the broker instead of placing `.env` files on runner hosts.
The broker stores each credential in PostgreSQL with its values encrypted (AES-256-GCM) and injects the values into the job environment only when a runner claims a job that asks for the credential.
No API returns a value: list, read, and write responses carry the name, the key names, the version, the key that sealed it, timestamps, the allowlists, and the last writer.

### Provision the key

1. Generate a key with `argo-runner-broker credential keygen`.
2. Store the output, unchanged, in the Secret `runner-broker-credential-key` (key `key`) in `runner-system`.
   `broker.yaml` mounts that Secret read-only at `/etc/broker-credential-key/key` and sets `BROKER_CREDENTIAL_KEY_FILE` to the path.
   The file holds one key, or a [keyring](#rotate-keys-and-use-a-kms) of several keys with one named as current.
3. Use the same file and `BROKER_CREDENTIAL_KMS` on every broker replica. The operator CLI needs neither.

Without a keyring and without a KMS the broker still starts, but its credential endpoints answer `503 runner credentials are not configured on this broker` and every job that names a credential fails instead of running.
Back up the key Secret and the PostgreSQL database in separate backup sets with separate access controls.
The stored values are unreadable without the key, so losing the key loses every credential.
The key Secret **MUST NOT** be stored in the same backup set as the PostgreSQL database, because anyone who holds both can read every credential.
With a KMS configured, a database backup alone reveals nothing, because the data keys stay wrapped; keep the KMS key just as separate from the database backups.
Keep the key off the runner hosts and out of the plugin.

### Register, rotate, and delete credentials

Set `BROKER_URL` and present a scoped token: `credentials:read` to list, `credentials:write` to set, import, delete or rekey.

```bash
argo-runner-broker credential import ansible.env --name ansible  # migrate an existing .env file
argo-runner-broker credential set deploy-key --from-env deploy.env --allow-service-account deploy --allow-template release-pipeline
argo-runner-broker credential list
argo-runner-broker credential delete ansible
```

`import` accepts the format the runner used to load from host `.env` files: `KEY=VALUE` lines, `#` comments, optional `export ` prefixes, single or double quotes, and `\n` escapes.
`set` writes or replaces the entries of one credential with `--entry KEY=VALUE` flags or a `--from-env FILE`.
Both take `--allow-service-account` and `--allow-template` to set the credential's [allowlists](#restrict-a-credential-to-selected-workflows).
You can also open the pool's credentials panel on the Runner Fleet page to list credentials, create or replace one, and delete one.
A credential name is a DNS-1123 label of at most 32 characters.
A pool stores at most 64 credentials (a further write fails with `409 credential limit reached`), one job requests at most 16, and the plaintext of one credential is at most 256 KiB.

Both `import` and `set` write through the broker's admin API and never expose a value to the caller.
A temporary failure to open a credential for a job delays that job alone while other jobs keep running; the [runner credential retry guide](runner-credential-retry.md) explains the delay, how a delayed job shows it, and how to verify recovery.
Replacing a credential with `import`, `set`, or the page creates a new version and replaces its allowlists.
A claim that starts afterwards receives the new values; an attempt that has already started keeps the values it was given.
`argo-runner-broker credential rekey` re-encrypts every stored credential under the current key: the keyring's current key, or the KMS in envelope mode.
Only the broker handles encryption keys.
It works in batches while the broker keeps serving.

### Rotate keys and use a KMS

The file behind `BROKER_CREDENTIAL_KEY_FILE` is a keyring.
Each credential row records the key that sealed it (`keyId` in `credential list --json`), new credentials are sealed under the current key, and every key in the keyring opens the rows that name it.
The file takes three forms:

- one base64 key from `credential keygen`, the original format, which the broker keeps as key `default`;
- one `id:base64` pair per line, with `#` comments allowed, where the first line names the current key;
- a JSON object such as `{"current":"k2","keys":{"k1":"<base64>","k2":"<base64>"}}`.

Rotate the local keys without restarting the broker:

1. Add the new key to the file and make it current, keeping the old key in place.
2. Update the Secret, wait for the kubelet to project the file into each broker pod, and send each broker `SIGHUP` as [described above](#scoped-admin-tokens).
   The broker re-reads the file, seals new writes under the new key, and still opens the rows sealed under the old one.
   A file that does not parse leaves the current keys in place and logs the reason.
3. Run `argo-runner-broker credential rekey` after the broker reloads the file to re-seal every stored credential under the current key.
4. Remove the old key from the file and send `SIGHUP` again, once no row names it.

Errors name a key's identifier, never its value.

### Envelope encryption with a KMS

Set `BROKER_CREDENTIAL_KMS` to wrap each credential's data key with a key management service instead of sealing credentials under local keys alone:

| Value | Service | Credentials it reads |
| --- | --- | --- |
| `local`, or empty | None: the keyring keys seal credentials directly with AES-256-GCM. | `BROKER_CREDENTIAL_KEY_FILE` or `BROKER_CREDENTIAL_KEY` |
| `vault://HOST/v1/MOUNT/keys/NAME` | HashiCorp Vault Transit | `VAULT_TOKEN` or `VAULT_TOKEN_FILE`; optional `VAULT_NAMESPACE` and `VAULT_CACERT` |
| `awskms://KEY-ID-OR-ARN[?region=REGION]` | AWS KMS, with requests signed by SigV4 | The AWS SDK's default credential chain, and `AWS_REGION` unless the ARN or the query names the region |
| `gcpkms://projects/P/locations/L/keyRings/R/cryptoKeys/K` | Google Cloud KMS | Application Default Credentials |

In this mode the broker seals each credential under a random data key, stores the ciphertext together with the data key wrapped by the KMS, and binds both to the pool and the credential name.
A database backup therefore reveals nothing on its own, and denying the broker access to the KMS key makes every stored credential unreadable.
The broker calls the KMS each time it opens or seals a credential, so a job that requests credentials can only be claimed while the service is reachable.
Rows sealed under keyring keys stay readable while the keyring is configured, and `credential rekey` moves them to the KMS.
With `BROKER_CREDENTIAL_KMS` alone and no keyring, the broker and the `credential` commands run in envelope mode only.
A KMS that wraps keys must also be able to unwrap the rows a previous key sealed, so keep the old KMS key enabled until a rekey has moved its rows.

### Restrict a credential to selected workflows

By default every workflow in the pool may request any credential, so register a credential without restrictions only when every job author in the pool may use it.
To narrow that, give a credential an `allowedServiceAccounts` list, an `allowedTemplates` list, or both.
The plugin forwards two identities with every submission: the workflow's `spec.serviceAccountName`, and the name of the WorkflowTemplate, ClusterWorkflowTemplate, or CronWorkflow that started the workflow.
The broker compares them with the credential's lists:

- `allowedServiceAccounts`: only a workflow whose `spec.serviceAccountName` is in the list receives the credential. A workflow that leaves `serviceAccountName` empty matches no restricted credential, so set it explicitly in templates that use one.
- `allowedTemplates`: only a workflow started from a WorkflowTemplate, ClusterWorkflowTemplate, or CronWorkflow with a name in the list receives the credential. A workflow submitted directly matches no restricted credential.

An empty list imposes no restriction, each list holds at most 32 DNS-1123 subdomains, and a credential with both lists must match both.
The broker checks the lists when the plugin submits the step, so a mismatch fails the step before it is queued.
It checks them again when a runner claims the job, so a job queued before you tightened a credential is held to the new lists too.
The node message names the credential and the restriction that failed, never the identity it was compared against.

Set the lists when you write a credential:

```bash
argo-runner-broker credential set deploy-key --from-env deploy.env \
  --allow-service-account deploy \
  --allow-template release-pipeline
```

The `PUT /v1/admin/credentials/{name}` body takes the same values as `allowedServiceAccounts` and `allowedTemplates`, and the credentials panel on the Runner Fleet page offers the two lists as comma-separated fields.
`credential list` shows the stored lists in its `SERVICE_ACCOUNTS` and `TEMPLATES` columns, and the panel displays them under the credential.
Replacing a credential replaces its lists as well; omit them, or send them empty, to lift a restriction.

The broker trusts the identity the plugin forwards, so the lists constrain job authors and not a holder of the plugin token, who can submit directly with any identity.
Restricting by service account is only as strong as your control over who may set `serviceAccountName` in the namespace; pair it with admission policy or operator-owned templates, and keep the runner policy's `credentials` allow-list as the last control.

### Reference credentials from a template

```yaml
apiVersion: argoproj.io/v1alpha1
kind: WorkflowTemplate
metadata: {name: ansible, namespace: builds}
spec:
  serviceAccountName: runner-workflow
  entrypoint: configure
  templates:
    - name: configure
      plugin:
        runner:
          node: "{{node.name}}"
          pool: build
          credentials: [ansible]
          image: ghcr.io/org/ansible@sha256:<digest>
          command: [ansible-playbook]
          args: [site.yml]
---
apiVersion: argoproj.io/v1alpha1
kind: Workflow
metadata: {generateName: ansible-, namespace: builds}
spec:
  workflowTemplateRef: {name: ansible}
```

The broker validates the names and the credential's allowlists when the plugin submits the step, so an unknown name, or a workflow that a restricted credential does not allow, fails the step before it is queued with the reason in the node message.
When a runner claims the job, the broker decrypts the credentials and adds each entry to the job's environment as a secret variable tagged with the credential name.
The values are not stored with the job's request and do not change its idempotency fingerprint.
A job-supplied variable with the same name is dropped in favour of the credential value.
The runner redacts the values from streamed logs like any other secret variable; `docker inspect` on the host still shows them.

The runner policy's `credentials` allow-list decides which names a host accepts (see [the policy file](runners.md#policy-file)); a job that names a credential the runner does not allow fails before any container is created.
Request a credential only from a template you trust, because the job container can read every value you request for it.

## Fleet permissions on argo-server

The Runner Fleet page and its proxy routes require caller-scoped authentication (client auth or SSO with RBAC).
argo-server decides each fleet request with a namespace-scoped `SelfSubjectAccessReview` of a virtual resource in the `argoproj.io` group.
No CRD defines these resources and no object of them exists: they only name the five fleet actions, so a Role in the pool's namespace grants exactly the actions its rules list and nothing else.

| Action | Permission in the pool's namespace | Broker scope |
| --- | --- | --- |
| See a pool on the Runner Fleet page | `get` on `argoproj.io/runnerpools` | `fleet:read` |
| Drain, resume, or revoke a worker | `update` on `argoproj.io/runnerpools` | `fleet:write` |
| List credentials and read their metadata | `get` on `argoproj.io/runnercredentials` | `credentials:read` |
| Create, replace, or delete a credential | `update` on `argoproj.io/runnercredentials` | `credentials:write` |
| Manage enrollment | `update` on `argoproj.io/runnerenrollments` | `tokens:write`, on an operator token at the broker |

A fleet Role needs no `update` on `workflowtasksets` and no access to Secrets, so a viewer without task-set rights can inspect a pool and a credential manager never receives Secret write access.
The workflow service account keeps its own task-set permissions from `workflow-rbac.yaml`; they let the stock agent run a step and play no part in the fleet page.
A RoleBinding to a ClusterRole whose rules match every resource of `argoproj.io`, such as one with `resources: ["*"]`, grants all five actions.

[`deploy/runner-broker/fleet-rbac.yaml`](../deploy/runner-broker/fleet-rbac.yaml) holds one Role per combination of actions, with a RoleBinding for each.
It uses namespace `builds` and example groups; change both to yours.

| Role | See the pool | Drain, resume, revoke | Read credential metadata | Write credentials | Manage enrollment |
| --- | --- | --- | --- | --- | --- |
| `runner-fleet-viewer` | yes | no | no | no | no |
| `runner-fleet-operator` | yes | yes | no | no | no |
| `runner-fleet-credential-reader` | yes | no | yes | no | no |
| `runner-fleet-credential-writer` | yes | no | yes | yes | no |
| `runner-fleet-enroller` | yes | no | no | no | yes |

argo-server also proxies `/api/v1/extensions/runner-fleet/pools/{namespace}/{pool}/credentials` and `/credentials/{name}` to the broker's admin API, so the page needs the [scoped admin tokens](#scoped-admin-tokens) described above on each broker.
It forwards the caller's user name with a credential write, and the broker records it as the credential's last writer.

**Enrollment stays at the broker.**
argo-server offers no request that mints or revokes a join token, so `update` on `runnerenrollments` is advisory: it changes nothing that argo-server sends, whatever scopes the tokens in its configuration carry.
It marks the caller as allowed to manage the pool's enrollment, and that person mints a token with `argo-runner-broker mint` and an operator token, as in step 6 of [Install for one trust domain](#install-for-one-trust-domain).
Draining or revoking a worker through the page sends the broker no token request.
Keep `tokens:write` off every token argo-server is given: a token that carries it, such as the broker's legacy single admin token, can mint join tokens at the broker directly.

**Remote step logs are independent of fleet permissions.**
The Logs panel streams a remote step's log for any caller who can read the Workflow in Kubernetes, because argo-server reads the Workflow with the caller's identity before it asks the broker.
No `runnerpools`, `runnercredentials`, or `runnerenrollments` permission applies to logs.

**Each request is checked when it arrives.**
A caller without the permission for a request receives `403` with a message that names it, such as `operator permission required (update runnercredentials)`.
The check runs in the namespace of the request and before argo-server looks up the pool, so the status reveals neither which pools exist nor anything about another namespace: a caller who holds every fleet Role in one namespace sees no pool of another.
Hiding a control never enforces a permission; the server does.

**The fleet reply tells the page what the caller may do.**
Each pool in the reply of `GET /api/v1/extensions/runner-fleet` carries a `permissions` object:

```json
"permissions": {
  "manageWorkers": true,
  "readCredentials": true,
  "writeCredentials": false,
  "manageEnrollment": false
}
```

- `manageWorkers`: the caller may drain, resume, and revoke the pool's workers, and the broker entry is in managed mode.
- `readCredentials`: the caller may list the pool's credentials and read their metadata.
- `writeCredentials`: the caller may create, replace, and delete the pool's credentials, and the broker entry is in managed mode.
- `manageEnrollment`: the caller holds `update` on `runnerenrollments` and the broker entry is in managed mode; enrollment itself happens at the broker.

argo-server computes these values for the caller of each request after reviewing the five permissions and applying the broker's mode.
It never stores them with the fleet snapshot that callers share, so one caller's permissions are never shown to another.

## Broker modes on argo-server

Each entry of `ARGO_SERVER_RUNNER_BROKERS` or `ARGO_SERVER_RUNNER_BROKERS_FILE` names a `mode` that says whether argo-server may change that broker.

| Mode | What argo-server sends the broker | Tokens the entry takes |
| --- | --- | --- |
| `read-only` | Reads only: the fleet snapshot, credential metadata, and remote step logs. A drain, resume, revoke, or credential write is refused with `403 this server is configured read-only for this runner broker`, and the pool reports no management permission. | `token` or `tokenFile`; the entry must not set a write token. |
| `managed` | Reads, and for callers with the matching permission a drain, resume, revoke, or credential write. | `token` or `tokenFile` for reads and `writeToken` or `writeTokenFile` for changes. The write token must differ from the read token. |

```json
[
  {"namespace": "builds", "pool": "build", "url": "https://broker.example:8443", "mode": "read-only", "tokenFile": "/etc/broker-admin/read"},
  {"namespace": "builds", "pool": "gpu", "url": "https://gpu-broker.example:8443", "mode": "managed", "tokenFile": "/etc/broker-admin/read", "writeTokenFile": "/etc/broker-admin/write"}
]
```

In `read-only` mode argo-server never builds a request that changes broker state, whatever permission a caller holds.
In `managed` mode every change goes out with the write token, so the read token can stay free of `fleet:write` and `credentials:write`.
An entry in `managed` mode without a write token, with a write token equal to the read token, or an entry in `read-only` mode with a write token stops the server at startup.

### Migrate an entry that omits `mode`

An entry without `mode` keeps the behaviour of releases that predate modes: changes are allowed, and when no write token is set the read token authorizes them as well.
argo-server accepts such an entry and logs one warning per pool at startup, naming the pool and no token.
The legacy default is deprecated: it keeps working for the 4.1 release line, and a later release refuses an entry without `mode` at startup.
Set the mode on every entry before you upgrade past 4.1.

Upgrade in this order, so no step leaves callers without access:

1. Apply `fleet-rbac.yaml` with your namespace and groups, and keep the grants that older servers need meanwhile.
   The virtual resources are inert for an argo-server that predates them.
2. Put a read token with `fleet:read`, `logs:read`, and where the credentials panel is used `credentials:read` in the broker's token list, and for pools that operators manage from the UI a separate write token with `fleet:write` and `credentials:write`.
   Leave `tokens:write` on the operator token only, and send the broker `SIGHUP`.
3. Set `mode` on each entry: `managed` with the write token for pools that operators manage from the UI, and `read-only` with no write token for the others.
4. Roll out argo-server and check that its startup log no longer warns about an entry without `mode`.
   Open the Runner Fleet page as a viewer, as an operator, and as a credential role.
5. Remove `update` on `workflowtasksets` and `update` on `secrets` from the people who used the older fleet page, once you no longer need to roll back.

To roll back, deploy the previous image and restore the older grants until the rollback is complete.
Remove `mode` from each entry first: an image that predates modes rejects the unknown field and does not start.
`writeToken` and `writeTokenFile` are understood by both versions.
The previous image checks `update` on `workflowtasksets` for every fleet request and additionally `update` on `secrets` for a credential write, so keep those grants for the fleet operators until the rollback window has passed.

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

