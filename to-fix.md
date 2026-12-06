# Findings report

Review of the fork's added features (dynamic parameter sources, run actions, per-Job concurrency, remote runners and broker, Runner Fleet and credentials, session hardening, enhanced UI) against the code that implements them.
Each finding names the file, states what happens today, why it matters, and what to change.
Severity reflects impact in a production deployment with caller-scoped auth and the documented RBAC.

## How the review was done

- Read `README.md` and every guide in `docs/`, then traced each advertised behaviour to its handler, store, UI service and tests.
- Ran `go vet` and `go test` for `server/parameter`, `server/runaction`, `server/runnerfleet`, `server/workflow`, `server/apiserver`, `server/auth`, `runner/...` and `pkg/runner/api` in the pinned `golang:1.27.3-alpine3.23` container. Every package passes. The broker's PostgreSQL integration tests skip without `BROKER_TEST_DATABASE_URL`.
- Ran `yarn lint` and `yarn test` in `node:24-alpine3.23`. Lint is clean; 88 Jest suites and 436 tests pass.
- Read the CI conformance scripts (`hack/conformance*.sh`) and `.github/workflows/compatibility.yaml`. They run a kind cluster per supported upstream release and cover submit, watch, logs, CronWorkflow, the run-action policy endpoint, server-mode isolation of parameter sources, and a real broker plus runner job through the stock controller.
- No live cluster was used for this review. Findings come from code reading plus the unit and CI coverage above.

## Summary

| ID | Severity | Area | Title |
| --- | --- | --- | --- |
| S1 | Medium | Runner | Log redaction misses secrets that straddle a read boundary |
| S2 | Medium | Broker | Any plugin-token holder can request any pool credential |
| S3 | Medium | Broker | Single static key with no envelope encryption or online rotation |
| S4 | Medium | Deploy | `IP_KEY_FUNC_HEADERS=X-Forwarded-For` is on by default in the Helm values |
| S5 | Low | Broker | One all-powerful admin token, no scope, no rotation, 403 instead of 401 |
| S6 | Low | Broker | `/rotate` accepts a new worker key without proof of possession |
| S7 | Low | Server | Worker drain/revoke reveals configured pools before the RBAC check |
| S8 | Low | Server | Client-token sessions have no idle or absolute timeout |
| F1 | High | Server | Live remote logs fail for runs with compressed or offloaded node status |
| F2 | Medium | Server | `on-conflict: reject` and `replace` are not applied on Resubmit, Retry or CreateWorkflow |
| F3 | Low | Server | `replace` failures are logged but the API still returns success |
| F4 | Low | Broker, Server | Log chunk boundaries corrupt multi-byte UTF-8 characters |
| F5 | Low | Broker | Rejected submissions return one generic message |
| F6 | Medium | Broker | Running remote jobs are killed if the controller stops polling for two minutes |
| F7 | Trivial | Broker | Unreachable second `/enrol` branch |
| F8 | Trivial | Deploy | Stale comment refers to a notification worker that does not exist |
| P1 | Medium | Broker | Fleet snapshot loads the full request JSON of every active job |
| P2 | Medium | Server, Broker | Live log streams are unbounded and share the broker's worker slot pool |
| P3 | Medium | Broker | Every plugin poll takes the pool-wide lock and runs the expiry sweep |
| P4 | Medium | Server, Archive | Name and title search scans the full workflow JSON on every row |
| P5 | Low | Server | Runner Fleet page fetches brokers one at a time |
| P6 | Low | Broker | Log append is a full-column concatenation |

## Security findings

### S1. Log redaction misses secrets that straddle a read boundary

Severity: Medium
Files: `runner/executor.go` (`streamLogs`, `redactSecrets`, `secretValues`)

The runner reads the Docker log stream in chunks of `api.MaxLogChunkBytes`, demuxes each chunk, calls `redactSecrets` on that chunk alone, and uploads it.
A credential value whose bytes fall across two reads is not matched by `bytes.ReplaceAll` in either chunk, so part or all of it reaches the broker's `logs` column and the Logs panel in the UI.
The comment above `secretValues` already describes this as best effort.
Separately, `secretValues` adds every secret value regardless of length, so a one- or two-character value turns unrelated log text into `[REDACTED]`.

Impact: a job that prints a token near a chunk boundary leaks it to anyone who can read the run's logs. Docker's follow stream delivers records of a few KiB, so boundaries are frequent in chatty jobs.

Fix:
- Keep a holdback of `maxSecretLen - 1` bytes at the end of each decoded chunk and prepend it to the next read before redacting; flush the holdback when the stream ends.
- Skip values shorter than four bytes and log a warning at job start that they cannot be redacted.
- Add a unit test in `runner/executor_test.go` that writes a secret split across two `Read` calls and asserts the uploaded chunks never contain it.

### S2. Any plugin-token holder can request any pool credential

Severity: Medium (design)
Files: `runner/broker/plugin.go` (`submission`), `runner/broker/credential.go` (`resolveCredentials`), `runner/broker/server.go` (`validate`)

A submission carries `credentials: [name, ...]` and nothing else about who is asking.
The broker checks that the names exist in the pool and injects the values at claim time.
`docs/runner-threat-model.md` states this: anyone who can submit a template in the namespace can use every credential registered for the pool.

Impact: a pool with one high-privilege credential (a cloud deploy key) exposes it to every template author in the namespace, and the runner-side allow-list cannot distinguish authors because it only sees names.

Fix:
- The plugin already receives `args.Workflow`. Forward `spec.serviceAccountName`, the template label and the creator label in the submission.
- Add an optional `allowedServiceAccounts` and `allowedTemplates` list to each credential (new columns on `runner_broker_credentials`, exposed on the admin PUT body and the UI panel).
- Reject at `submit` time when the submission's identity does not match, so the step fails before it is queued, and return the reason (see F5).

### S3. Single static key with no envelope encryption or online rotation

Severity: Medium
Files: `runner/broker/credential.go`, `cmd/argo-runner-broker/main.go`

Credentials are sealed with AES-256-GCM under one 32-byte key read from `BROKER_CREDENTIAL_KEY_FILE`.
The row stores no key identifier, so `RotateCredentialKey` has to re-encrypt everything in one transaction and the broker must restart to pick up the new key.
A database backup plus the Secret that holds the key reveals every value.

Fix:
- Store a `key_id` per row and let the broker hold a small keyring (current plus previous) so rotation is online and a broker started with the new key can still read old rows during the migration window.
- Add an envelope mode: a per-credential data key wrapped by AWS KMS, GCP KMS or Vault Transit, selected by a `BROKER_CREDENTIAL_KMS` setting. Keep the file key as the default.
- Document the backup pairing more strongly in `docs/runner-broker.md`: the key Secret must not live in the same backup set as the database.

### S4. `IP_KEY_FUNC_HEADERS=X-Forwarded-For` is on by default in the Helm values

Severity: Medium
File: `deploy/helm-server-values.yaml`

The values file sets `IP_KEY_FUNC_HEADERS` to `X-Forwarded-For` with a comment that the ingress must overwrite the header.
When it does not, any client can choose its own rate-limit key by sending the header, which bypasses the API limiter or lets one client exhaust another client's budget.

Fix: remove the entry from the default values and show it as a commented example, or move it to a documented overlay for ingresses known to strip the header. Add a startup warning when the header is configured and the first request arrives with more than one value.

### S5. One all-powerful admin token, no scope, no rotation, 403 instead of 401

Severity: Low
Files: `runner/broker/admin.go` (`serveAdmin`), `server/runnerfleet/config.go`

The same bearer token reads the fleet, drains and revokes workers, reads logs, and creates, replaces or deletes credentials.
argo-server holds it in memory and forwards an `X-Argo-Actor` header that the broker trusts as the audit actor.
Changing the token requires restarting both the broker and argo-server.
A wrong token returns 403; 401 is the correct status for a missing or invalid credential.

Fix:
- Accept a list of tokens with a scope each (`fleet:read`, `fleet:write`, `credentials:read`, `credentials:write`, `logs:read`) from a file the broker re-reads on SIGHUP.
- Give argo-server the smallest scope set the UI needs and keep a separate write token for the CLI.
- Return 401 with `WWW-Authenticate: Bearer`.

### S6. `/rotate` accepts a new worker key without proof of possession

Severity: Low
File: `runner/broker/server.go` (`case "/rotate"`)

A worker authenticates with its current key and submits a new public key.
The broker stores it without a signature made by the new private key, so a worker (or whoever holds its current key) can register a public key it cannot use, locking the worker out, or register a key belonging to another party.

Fix: require the request body to include a signature over `runnerID || newPublicKey || timestamp` made with the new private key, and verify it before the `UPDATE`.

### S7. Worker drain/revoke reveals configured pools before the RBAC check

Severity: Low
File: `server/runnerfleet/handler.go` (`handleWorkerAction`)

The handler resolves `namespace/pool` in `h.byKey` and returns `404 runner pool is not configured` before calling `canOperate`.
An authenticated user without the fleet permission can therefore enumerate pool names by observing 404 versus 403.
`handleCredentials` already authorizes first; the comment in `handleWorkerAction` acknowledges the difference.

Fix: move the `h.byKey` lookup after `h.authorize`, and cover it with a test that a non-operator gets 403 for both a configured and an unconfigured pool.

### S8. Client-token sessions have no idle or absolute timeout

Severity: Low
Files: `server/apiserver/token_login.go`, `server/auth/cookie/cookie.go`, `server/auth/gatekeeper.go` (`reviewToken`)

`/auth/token` sets a session cookie with no `Max-Age`, so the browser keeps it until it closes.
`reviewToken` caches a successful `SelfSubjectReview` for `tokenReviewCacheTTL`, so a token revoked in Kubernetes keeps working for that window.
There is no server-side session record to invalidate.

Fix:
- Set a `Max-Age` from a new `ARGO_SERVER_SESSION_MAX_AGE` (default 12h) and re-issue the cookie on activity to get an idle timeout.
- Expose the review cache TTL as a flag and document the revocation delay.
- Consider a server-side session table (see `new-features.md`, identity section) for logout-all.

## Functional findings

### F1. Live remote logs fail for runs with compressed or offloaded node status

Severity: High
File: `server/runnerfleet/handler.go` (`handleLogs`, `findNode`, `resolveRunnerPool`)

`handleLogs` fetches the Workflow with the caller's client and looks the node up in `wf.Status.Nodes`.
When the controller has compressed the node status (`status.compressedNodes`) or offloaded it to SQL (`status.offloadNodeStatusVersion`), `Status.Nodes` is empty on the object returned by the API server.
The handler then answers `404 workflow node not found` and the Logs panel shows no remote output.
`AGENTS.md` records the invariant: any reader outside the controller must hydrate first. `workflow_server.go` does this through `s.hydrator`; the runner fleet handler does not.

Impact: exactly the large, long-running workflows where remote steps are common lose live logs, and the error message blames the node.

Fix:
- Pass the `hydrator.Interface` from `apiserver` into `runnerfleet.NewHandler` and call `Hydrate(ctx, wf)` after the `Get`.
- Add a handler test with a compressed workflow fixture that asserts the node is found.

### F2. `on-conflict: reject` and `replace` are not applied on Resubmit, Retry or CreateWorkflow

Severity: Medium
Files: `server/workflow/workflow_server.go` (`CreateWorkflow`, `ResubmitWorkflow`, `RetryWorkflow`), `workflow/util/util.go` (`FormulateResubmitWorkflow`)

`SubmitWorkflow` copies the Job's annotations onto the run, injects the lock and calls `resolveConflict`.
`CreateWorkflow` injects the lock but never calls `resolveConflict`.
`FormulateResubmitWorkflow` copies the template labels and the spec (so the injected mutex survives) and drops annotations, so a resubmitted run has no `on-conflict` value.
`RetryWorkflow` reuses the existing object and also skips `resolveConflict`.
The result is that `reject` and `replace` silently behave like `queue` for the Resubmit and Retry buttons in the UI and for `argo submit` with a full manifest.

Fix:
- Factor the submit path's annotation copy and `resolveConflict` call into one helper and call it from `CreateWorkflow`, `ResubmitWorkflow` and `RetryWorkflow`.
- In `FormulateResubmitWorkflow`, keep the two Job control annotations alongside the labels it already preserves.
- Extend `job_concurrency_test.go` with a resubmit case for each policy.
- Until fixed, add the gap to `docs/job-concurrency.md` next to the existing CronWorkflow caveat.

### F3. `replace` failures are logged but the API still returns success

Severity: Low
File: `server/workflow/workflow_server.go` (end of `submitWorkflow`)

After the new run is created, `resolveConflict` stops older runs with the caller's client.
If the caller lacks `patch` on workflows, or a stop fails, the server logs an error and returns the new run with HTTP 200.
The UI shows a successful submission while the previous run keeps going.

Fix: return the warning in the response. The gRPC `Workflow` message has no spare field, so set a `workflows.argoproj.io/replace-warning` annotation on the returned object (not persisted) or add a gRPC trailer the UI reads; surface it as a notification.

### F4. Log chunk boundaries corrupt multi-byte UTF-8 characters

Severity: Low
Files: `runner/broker/admin.go` (`JobLogs`), `server/runnerfleet/handler.go` (`handleLogs`)

`JobLogs` slices the `bytea` column by byte offset and returns `string(chunk)` in a JSON field.
Go's JSON encoder replaces invalid UTF-8 with U+FFFD, so a multi-byte character split across two polls is rewritten in both halves and the handler's `pending +=` concatenation can no longer reassemble it.

Fix: return the chunk base64-encoded (or as a JSON array of bytes) and decode in the handler before splitting lines, or trim the chunk back to the last complete rune boundary before encoding and advance `NextOffset` accordingly.

### F5. Rejected submissions return one generic message

Severity: Low
Files: `runner/broker/server.go` (`validate`, submit branch of `ServeHTTP`), `runner/broker/plugin.go`

`validate` returns `errConflict` for every shape error (bad node name, non-digest image, too many artifacts, missing input, oversized inline data), the HTTP branch collapses that to `400 invalid or unsupported remote step`, and the plugin reports `broker rejected the remote step` to the workflow node.
A template author cannot tell which of a dozen rules failed.

Fix: return a typed validation error with a specific message (names and limits only, never values), pass it through in the 400 body, and have the plugin copy the body into the node message.

### F6. Running remote jobs are killed if the controller stops polling for two minutes

Severity: Medium
File: `runner/broker/store.go` (`interestSeconds`, `expire`)

`interest` is refreshed on every plugin poll and expires 120 seconds after the last one.
`expire` then fails the job with "Argo stopped polling the remote step" and the next heartbeat tells the worker to stop.
A controller upgrade, leader election delay, or an agent pod restart that lasts longer than two minutes terminates every running remote job in the pool, even though the worker is healthy and the job may be nearly done.

Fix: make the window configurable (`BROKER_INTEREST_SECONDS`, default 900) and document in `docs/runner-broker.md` that controller maintenance longer than the window fails in-flight remote steps.

### F7. Unreachable second `/enrol` branch

Severity: Trivial
File: `runner/broker/server.go`

`ServeHTTP` handles `api.APIPathPrefix + "/enrol"` at the top and returns. The later `if endpoint == "/enrol"` can never match. Delete it.

### F8. Stale comment refers to a notification worker that does not exist

Severity: Trivial
File: `deploy/helm-server-values.yaml`

The comment "Configure notification delivery on the separate fork worker" describes a component that is not in the repository or the docs. Remove it or replace it with the real purpose of the `extraEnv` block.

## Performance findings

### P1. Fleet snapshot loads the full request JSON of every active job

Severity: Medium
File: `runner/broker/admin.go` (`Fleet`)

The query selects `request` (the whole submission, including inline input artifacts of up to 256 KiB) for every job with `result IS NULL`, up to the 512-job queue cap, and unmarshals each one to read the workflow UID, name, namespace, node and retry.
The Runner Fleet page polls every 10 seconds per open browser tab, so a busy pool costs tens of megabytes of PostgreSQL I/O and JSON decoding per viewer per minute.

Fix: select only the fields the snapshot needs:

```sql
SELECT id, request->'workflow'->>'uid', request->'workflow'->>'name', request->'workflow'->>'namespace',
       request->>'node', (request->>'retry')::int, capabilities, created, deadline, attempt, worker, lease
FROM runner_broker_jobs WHERE ...
```

Consider an expression index on `(scope, created) WHERE result IS NULL` (already present) and a short server-side cache of the snapshot (2 to 5 seconds) shared across viewers.

### P2. Live log streams are unbounded and share the broker's worker slot pool

Severity: Medium
Files: `server/runnerfleet/handler.go` (`handleLogs`), `runner/broker/server.go` (`ServeHTTP`)

Each open Logs panel for a remote step holds one goroutine on argo-server and issues one `GET /v1/admin/logs` per second until the job finishes or the tab closes.
argo-server does not cap how many such streams it runs.
On the broker, admin requests take a slot from the same 128-slot channel used by worker claim, heartbeat, result and artifact calls, so enough viewers can make workers see `429 broker busy` and miss heartbeats.
Each poll also runs `substring(logs FROM n)` and `octet_length(logs)` on a column up to 1 MiB.

Fix:
- Cap concurrent log streams per argo-server replica (for example 64) and return 429 with a message beyond it.
- Back off polling to 2 to 5 seconds when the previous chunk was empty.
- Give admin routes their own slot pool on the broker, sized separately from the worker pool.
- Longer term, move to the append-only log table already on the roadmap so reads are by range rather than by substring.

### P3. Every plugin poll takes the pool-wide lock and runs the expiry sweep

Severity: Medium
File: `runner/broker/store.go` (`submit`, `expire`)

`submit` is called by the plugin every 5 seconds for every running remote node.
It begins a transaction, takes the scope-wide advisory lock, runs the `expire` UPDATE across the whole scope, then reads one row.
All submits for a pool serialize on that lock, and the expiry UPDATE scans every unfinished job each time.
`Maintain` already runs `expire` every 30 seconds.

Fix: remove `expire` from `submit`, keep it in `Maintain`, and take the advisory lock only on the insert path (`sql.ErrNoRows`). The idempotency row lock (`FOR UPDATE`) is enough for the refresh path.

### P4. Name and title search scans the full workflow JSON on every row

Severity: Medium
Files: `persist/sqldb/selector.go` (`runSubstringClauses`), `server/workflow/store/sqlite_store.go`

The Runs list filter builds `lower(name) like ? or lower(json_extract(workflow, '$.metadata.annotations."workflows.argoproj.io/title"')) like ?` (or the `->>` form on PostgreSQL).
Neither the live SQLite cache nor the archive table has a column or index for the title, so each search reads and parses every row's JSON in the namespace.
Label substring search joins the labels table with a leading-wildcard LIKE, which also cannot use the existing index.

Fix:
- Add a stored `title` column to `argo_workflows` (SQLite) populated on insert, and a generated column plus `pg_trgm` GIN index on the archive table through a new migration in `persist/sqldb`.
- Index `lower(name)` and `lower(labels.name || '=' || labels.value)` with trigram indexes on PostgreSQL; on MySQL fall back to a prefix match for labels.
- The roadmap already lists this; it should move ahead of UI work because it affects every search on large installations.

### P5. Runner Fleet page fetches brokers one at a time

Severity: Low
File: `server/runnerfleet/handler.go` (`handleFleet`)

`handleFleet` calls `fetchFleet` for each authorized broker in sequence, and each endpoint has a 10-second client timeout.
Two unreachable brokers delay the page by 20 seconds before the healthy pools render.

Fix: fan out with `errgroup` and a per-call timeout of 3 to 5 seconds, then assemble the response in the configured order.

### P6. Log append is a full-column concatenation

Severity: Low
File: `runner/broker/server.go` (`transfer`, logs branch)

`UPDATE ... SET logs = logs || $6` rewrites the whole `bytea` value on every chunk, so a 1 MiB log costs on the order of hundreds of megabytes of writes over its lifetime, and PostgreSQL keeps a dead tuple per append until vacuum.

Fix: the roadmap's append-only `runner_broker_log_chunks` table. Until then, raise the worker's chunk size so fewer appends happen.

## Things that are in good shape

These are noted so they are not re-reviewed without reason.

- Parameter sources: the server rebuilds the URL from the template annotation and ignores any client-supplied URL; ConfigMap and Secret reads use the caller's identity; Secret headers cannot cross namespaces; the dialer resolves DNS and refuses private, loopback, NAT64, 6to4 and benchmark ranges; the environment proxy is disabled; redirects must stay on the same host; responses are capped at 2 MiB and 1000 options; a per-credential limiter and a 32-slot semaphore bound load; Secret-backed responses are never cached.
- Run actions: the server publishes only the host allowlist; parsing is in the browser with a strict schema; links must be HTTPS on an exact listed host with no credentials or port; the monitor follows at most two runs and persists only run identity and the marker in `sessionStorage`; the dialog names the destination host and warns about template editors.
- Broker enrollment and request authentication: join tokens are hashed, expire, and are consumed in the same transaction that stores the worker key; every request carries an Ed25519 proof over method, path, query, body hash, timestamp and nonce; nonces are stored in PostgreSQL so replicas share replay protection; claim uses `FOR UPDATE SKIP LOCKED`; later attempts replace the job token so stale results are refused.
- Credential store: AES-256-GCM with a random nonce per write and associated data bound to scope and name; the admin API never returns a value; the runner policy allow-list is enforced before any container is created; job-supplied variables cannot be tagged as credential-derived.
- Extension endpoints are mounted behind `authenticateExtension`, which refuses server auth mode and SSO without RBAC, and `run-view` checks `list workflows` with `SelfSubjectAccessReview` before touching the cache.
- The CSP forbids inline scripts, plugins and foreign `<base>` targets; `/auth/token` requires a same-origin `Origin`, validates the token with `SelfSubjectReview`, sets `HttpOnly` and `SameSite=Strict`, and refuses SSO tokens.
- Archive search escapes `!`, `%` and `_` and binds every value as a parameter on all three dialects.

## Suggested order of work

1. F1 (hydration) and S1 (redaction holdback): small, contained, each with a unit test.
2. P1 and P3: two query changes in the broker that remove the main scaling limits.
3. F2 and F3: make `on-conflict` consistent across submit paths and report replace failures.
4. S4 and F8: Helm values cleanup.
5. P2 and P5: stream caps and concurrent fleet fetch.
6. S2, S3, S5: credential scoping, key management and admin token scopes. These are larger and belong with the items in `new-features.md`.
7. F4, F5, F6, S6, S7, S8, F7, P4, P6 as capacity allows; P4 before any installation with more than a few tens of thousands of archived runs.
