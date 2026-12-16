# Environment variables

Set these on the **argo-server Deployment**, never in the upstream controller's configuration ConfigMap: the controller rejects unknown fields in every [supported release](compatibility.md).

| Variable | Purpose |
| --- | --- |
| `ARGO_SERVER_JOB_WEBHOOK` | Administrator-managed HTTPS endpoint for [Job alerts](job-operations.md#notifications). Requires a managed namespace and the database URL below. Leave both unset to disable delivery (default). |
| `ARGO_SERVER_JOB_ALERT_DATABASE_URL` | PostgreSQL connection string for the Job alert outbox. Supply through a Secret and use a dedicated database per cluster. |
| `ARGO_SERVER_PARAMETER_SOURCE_ALLOW_HOSTS` | Comma-separated HTTPS hostnames allowed for [dynamic parameter sources](parameter-sources.md). Empty (default) disables URL sources. Entries with a scheme, port, wildcard, or trailing comma stop the server at startup. |
| `ARGO_SERVER_RUN_ACTION_ALLOW_HOSTS` | Comma-separated exact DNS hostnames users may open from [Run actions](run-actions.md). Empty (default) offers no links. Malformed names stop the server. This policy grants no server egress. |
| `ARGO_SERVER_RUNNER_BROKERS` | JSON array of standalone [runner broker](runner-broker.md) admin endpoints used by the Runner Fleet page and live remote step logs. Each entry has `namespace`, `pool`, `url`, `tokenFile` or `token`, optional `caFile` or `caPEM`, and a `mode` ([guide](runner-broker.md#broker-modes-on-argo-server)): `read-only` never sends the broker a change and takes no write token, and `managed` sends changes with `writeTokenFile` or `writeToken`, which must differ from the read token. An entry that omits `mode` keeps the legacy behaviour, where the read token also authorizes changes when no write token is set, and argo-server logs a warning for it at startup. Empty (default) disables Runner Fleet integration. Broker tokens carry [scopes](runner-broker.md#scoped-admin-tokens); give the read token the smallest set the UI needs and never give argo-server `tokens:write`. |
| `ARGO_SERVER_RUNNER_BROKERS_FILE` | Path to a JSON file with the same schema as `ARGO_SERVER_RUNNER_BROKERS`. Set at most one of the two variables. |
| `ARGO_SERVER_MAX_ARTIFACT_UPLOAD_BYTES` | Maximum accepted request body size, in bytes, for artifact uploads through `/upload-artifacts/`; a positive integer, default `1073741824` (1 GiB). Larger uploads are rejected with `413`. |
| `ARGO_ARTIFACT_CONTENT_SECURITY_POLICY` | `Content-Security-Policy` header added to artifact file and directory responses; default `sandbox allow-same-origin; base-uri 'none'; default-src 'none'; img-src 'self'; style-src 'self' 'unsafe-inline'`. |
| `ARGO_ARTIFACT_X_FRAME_OPTIONS` | `X-Frame-Options` header added to artifact file and directory responses; default `SAMEORIGIN`. |
| `ARGO_SERVER_MAX_REMOTE_LOG_STREAMS` | Maximum number of live remote step log streams one argo-server replica serves at once; a positive integer, default `64`. A stream opened beyond the cap answers `429` with `Retry-After`. |
| `ARGO_SERVER_SESSION_MAX_AGE` | Absolute lifetime of the browser session that `/auth/token` creates for a client token; a Go duration such as `12h`, default `12h`. Past this age the server drops the session cookie and the UI returns to the sign-in page, however active the session was. Must be positive. |
| `ARGO_SERVER_SESSION_IDLE_TIMEOUT` | How long the browser keeps a client-token session without a request; a Go duration, default `2h`. Activity re-issues the cookie so the timeout slides, but never past the max age. Set `0` to keep the session for the whole max age. |
| `ARGO_SERVER_TOKEN_REVIEW_CACHE_TTL` | How long argo-server reuses a successful client-token review before it checks the token with the API server again; a Go duration, default `1m`. `0` reviews every request. The `--token-review-cache-ttl` flag takes precedence when you give it. A token you revoke, or that expires in Kubernetes, keeps working until its cached review passes. |
| `IP_KEY_FUNC_HEADERS` | Header names used for HTTP rate-limit keys, for the API limiter. Disabled by default: the deployment templates carry `X-Forwarded-For` only as a commented example. Enable it only behind an ingress that overwrites the header. When it is set, the server logs one warning the first time a request arrives with several values in one of the headers, which usually means the ingress forwards client-supplied values. |

All other argo-server runtime variables keep their upstream meaning; see [upstream's reference](https://argo-workflows.readthedocs.io/en/latest/environment-variables/).

## argo-runner

The runner binary (`argo-runner`, see [runners.md](runners.md)) reads these; flags take precedence.

| Variable | Purpose |
| --- | --- |
| `ARGO_RUNNER_SERVER` | Broker HTTPS origin for enrollment; set this explicitly. |
| `ARGO_RUNNER_JOIN_TOKEN` | Single-use join token; `run` also enrols a fresh host on first start when it is set. Drop it afterwards. |
| `ARGO_RUNNER_JOIN_TOKEN_FILE` | Read the single-use token from this mounted file only during enrollment. An explicit flag overrides the file; the file overrides `ARGO_RUNNER_JOIN_TOKEN`. |
| `ARGO_RUNNER_LABELS` | Capability labels for enrolment (comma-separated, such as `gpu,arm64`), matched by template `runsOn` requirements. |
| `ARGO_RUNNER_ATTESTATION` | Attestation type for pools that require it (`aws-iid`). |
| `ARGO_RUNNER_CREDENTIALS_DIR` | Credentials directory, created `0700`; default `/etc/argo-runner` (the containerised runner image sets `/home/rootless/argo-runner`). |
| `ARGO_RUNNER_POLICY` | Runner-local policy file; default `/etc/argo-runner/policy.json`. |
| `ARGO_RUNNER_INSECURE_SKIP_TLS_VERIFY` | `true` skips the server certificate check for self-signed servers; the transport is then open to interception. Prefer distributing the certificate. |
| `ARGO_RUNNER_GATE_LISTEN`, `ARGO_RUNNER_GATE_KEY` | Gate listen address (default `127.0.0.1:8081`) and signing-key path (default `/etc/argo-runner/gate-key`). |
| `DIND_MODE` | Containerised runner flavour: `rootless` (default), `privileged`, or `sysbox`. |
| `DOCKER_HOST` | Docker daemon for the native runner flavour. |

## Standalone runner broker and plugin

| Variable | Purpose |
| --- | --- |
| `BROKER_DATABASE_URL` | PostgreSQL DSN for `serve` and `migrate`. Do not share it with workers or the plugin. |
| `BROKER_NAMESPACE`, `BROKER_POOL` | The single namespace and pool served by this broker Deployment. |
| `BROKER_CONCURRENCY` | Maximum simultaneous job attempts per pool, default 8 (up to 4096). Use the same value on every replica. |
| `BROKER_DB_MAX_OPEN_CONNS` | Maximum open PostgreSQL connections per broker replica, default 32 (1–512). |
| `BROKER_MAX_QUEUED` | Maximum unfinished jobs allowed per pool before returning HTTP 429, default 2048. |
| `BROKER_MAX_CLAIM_WAITERS` | Maximum concurrent idle `/claim` long-poll waiters per broker replica, default 1024. |
| `BROKER_RETENTION_HOURS` | Prune finished jobs (and cascaded log chunks/outputs) older than this many hours during maintenance. Default `0` (disabled). |
| `BROKER_AUDIT_RETENTION_DAYS` | Retain administrative [audit events and attempt metadata](runner-audit.md) for this many days, pruned in bounded batches during maintenance. Default `30`; the value must be a positive integer. Independent of `BROKER_RETENTION_HOURS`: attempt history outlives the jobs and logs it describes, and intermediate outputs are still deleted when a job is reclaimed. |
| `BROKER_PLUGIN_TOKEN_FILE` | File containing the bearer credential for plugin requests. |
| `BROKER_PLUGIN_TOKEN` | Plugin-only fallback when the stock agent's sidecar can inject the credential as an environment variable but cannot add a volume. |
| `BROKER_ADMIN_TOKENS_FILE` | JSON file of [scoped admin tokens](runner-broker.md#scoped-admin-tokens) for the broker's `/v1/admin/*` fleet management, log-reading, credential, and [audit](runner-audit.md) endpoints, such as `[{"token":"...","scopes":["fleet:read","logs:read"]}]`. The broker re-reads it on `SIGHUP` and keeps the last good tokens when the new file is invalid. When set, it replaces `BROKER_ADMIN_TOKEN_FILE`. |
| `BROKER_ADMIN_TOKEN_FILE` | Optional file containing a single bearer credential for the broker's `/v1/admin/*` endpoints; it carries every scope in legacy server mode. In the CLI this file presents one token with whatever scopes the broker grants it. Omit it, `BROKER_ADMIN_TOKENS_FILE`, and `BROKER_ADMIN_TOKEN` to keep the admin API disabled. |
| `BROKER_ADMIN_TOKEN` | Optional inline fallback for `BROKER_ADMIN_TOKEN_FILE`. |
| `BROKER_CREDENTIAL_KEY_FILE` | File with the [keyring](runner-broker.md#rotate-keys-and-use-a-kms) that encrypts [runner credentials](runner-broker.md#manage-credentials) in the broker's database (AES-256-GCM): one key from `argo-runner-broker credential keygen`, the original format, or several keys with one named as current. Mount it from a Secret and use the same file on every broker replica, not on the operator client. The broker re-reads it on `SIGHUP`, so you rotate keys without a restart. Without a keyring and without `BROKER_CREDENTIAL_KMS` the broker starts, but its credential endpoints answer `503` and jobs that request credentials fail. |
| `BROKER_CREDENTIAL_KEY` | Inline fallback for `BROKER_CREDENTIAL_KEY_FILE` when the pod cannot mount a volume; it holds the same keyring formats. Prefer the file, which the broker can reload. |
| `BROKER_CREDENTIAL_KMS` | Key management service that wraps the per-credential data keys ([envelope encryption](runner-broker.md#envelope-encryption-with-a-kms)). `local` or empty (the default) seals credentials directly under the keyring keys, `vault://HOST/v1/MOUNT/keys/NAME` uses HashiCorp Vault Transit, `awskms://KEY-ID-OR-ARN[?region=REGION]` uses AWS KMS with the SDK's default credential chain, and `gcpkms://projects/P/locations/L/keyRings/R/cryptoKeys/K` uses Google Cloud KMS with Application Default Credentials. The broker and the `credential` commands call the service each time they seal or open a credential. |
| `VAULT_TOKEN`, `VAULT_TOKEN_FILE`, `VAULT_NAMESPACE`, `VAULT_CACERT` | Vault Transit settings for `BROKER_CREDENTIAL_KMS=vault://...`: the token (`VAULT_TOKEN` inline, or `VAULT_TOKEN_FILE` when the former is unset), an optional enterprise namespace, and an optional PEM file with the CA certificate of a private Vault CA. |
| `BROKER_INTEREST_SECONDS` | How long after Argo's last poll of a remote step the broker keeps the job alive; a positive integer of seconds, default `900`. Each poll of the step refreshes it. Controller maintenance longer than this window fails every in-flight remote step, so raise it before a long upgrade and set the same value on every replica. A value that is not a positive integer stops the broker at startup. |
| `BROKER_IDENTITY_MODE` | `required` enables [external verification](runner-identity.md) of every plugin submission against an HTTPS issuer before any queue change; empty or `off` keeps the legacy behaviour. The other identity variables are ignored in legacy mode, so rollback is one setting. |
| `BROKER_IDENTITY_ISSUER` | Exact HTTPS endpoint the broker posts to and the exact `iss` claim assertions must carry. User info, a query, and a fragment are refused; redirects are never followed. Required when `BROKER_IDENTITY_MODE=required`. |
| `BROKER_IDENTITY_AUDIENCE` | Exact `aud` claim assertions must carry, such as `argo-runner-broker`. Required when verification is enabled. |
| `BROKER_IDENTITY_KEY_FILE` | File of pinned Ed25519 public keys for [issuer assertions](runner-identity.md#external-issuer-contract), one `keyID:base64` pair per line, with blank lines and `#` comments allowed. Up to 16 keys may be present during rotation; the broker re-reads the file on `SIGHUP`. Required when verification is enabled. |
| `BROKER_IDENTITY_TOKEN_FILE` | Optional file with a bearer credential the broker presents to the identity issuer. The broker re-reads it on every exchange, so rotate the file without restarting; an unreadable, empty, oversized, or invalid replacement fails the exchange closed with `503`, never with a stale token or an unauthenticated request. It is never sent to workers, stored with a submission, or logged. |
| `BROKER_IDENTITY_TIMEOUT` | One exchange with the identity issuer, from `100ms` to `5s`; default `2s`. |
| `BROKER_URL` | HTTPS origin for the plugin and operator CLI; use a certificate trusted by the caller. |
| `BROKER_CA_FILE` | Path to a PEM bundle for outbound plugin, runner, gate, and [identity issuer](runner-identity.md) connections. Certificates supplement system roots. |
| `BROKER_CA_PEM` | Inline alternative to `BROKER_CA_FILE`; set only one. On 4 KiB-page Linux, the name, equals sign, value and terminating NUL must fit in 131072 bytes or the process cannot start. Use only the issuing root or supply a file. |
| `BROKER_TLS_CERT`, `BROKER_TLS_KEY` | TLS certificate and key paths for the broker HTTPS listener. |
| `BROKER_TEST_DATABASE_URL` | Disposable PostgreSQL DSN for broker integration tests. |

## Test and build scripts

These variables configure tests and builds, not the server.

| Variable | Purpose |
| --- | --- |
| `FORK_CONTRACT_BASE` | Trusted full Git SHA for historical fixture comparison. CI supplies the pull-request base or pre-push revision. |
| `FORK_CONTRACT_VERSION` | Test-only version selected by `make fork-contract` from `hack/fork-contracts/versions.json`. |
| `PHASE1_BASELINE_SEED`, `PHASE1_BASELINE_RUN_LIMIT` | [Baseline](phase1-baseline.md) fixture seed (default 20261212) and timeout in seconds (900 smoke, 2400 full). |
| `PHASE1_BASELINE_CPU_LIMIT`, `PHASE1_BASELINE_MEMORY_BYTES` | Go container CPU count and memory in bytes (4 CPUs, 4 GiB). |
| `PHASE1_BASELINE_DATABASE_CPU_LIMIT`, `PHASE1_BASELINE_DATABASE_MEMORY_BYTES` | Disposable PostgreSQL limits (2 CPUs, 1 GiB). |
| `PHASE1_BASELINE_GO_MOD_CACHE`, `PHASE1_BASELINE_GO_BUILD_CACHE`, `PHASE1_BASELINE_KEEP` | Docker cache volume names and whether to keep temporary results (1 to keep). |
| `PHASE1_BASELINE_PROFILE`, `PHASE1_BASELINE_OUT` | Set by the harness inside Docker to select a profile and output directory. |
| `PHASE1_BASELINE_REVISION`, `PHASE1_BASELINE_TREE`, `PHASE1_BASELINE_SUBJECT`, `PHASE1_BASELINE_SUBJECT_DIGEST`, `PHASE1_BASELINE_IMAGE`, `PHASE1_BASELINE_DATABASE_IMAGE` | Recorded automatically by the harness for reproducibility. |
| `ARGO_CONFORMANCE_NAMESPACE` | Namespace for the disposable live conformance scripts; default `argo`. |
| `ARGO_CONFORMANCE_PORT` | Local port forwarded to the disposable argo-server; a free port by default. |
| `ARGO_CONFORMANCE_VERSION` | Release name used in conformance output; `conformance-version.sh` sets it. |
| `ARGO_CONFORMANCE_ACTION_ALLOW_HOSTS` | Optional hostname expected in the disposable server's run-action policy. |
| `KEEP`, `KIND` | Keep the kind cluster after a failure (`1`), and the `kind` binary path. |
| `ARGO_UI_BASE_URL` | UI address used by Playwright; default `http://localhost:8080`. |
| `PLAYWRIGHT_BROWSER_PATH` | Browser executable used by the mock-backed Playwright suite. |
| `VERSION`, `GIT_COMMIT`, `GIT_TAG`, `GIT_TREE_STATE`, `BUILD_DATE` | Build metadata passed by the image release workflow. |
