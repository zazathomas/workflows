# Enterprise roadmap

This roadmap captures recommended enterprise capabilities to build on top of this fork's remaining high-value extensions (Enhanced UI, Dynamic Parameter Sources, Run Actions, Per-Job Concurrency, and Remote Linux Runners) without modifying upstream Argo Workflows CRDs, controller, or executor binaries.

## Audit, RBAC, and policy-as-code

- **Structured audit trail and SIEM export**: Emit structured JSON audit records to stdout, OTLP, or an allowlisted webhook sink for login, job submission, parameter-source fetches, and runner enrollment or revocation, including actor ID, namespace, workflow UID, and correlation ID.
- **Namespace quota and concurrency dashboard**: Surface Kubernetes `ResourceQuota`, `LimitRange`, and per-Job mutex or semaphore utilization in the UI so teams immediately see why runs are queued or rejected.
- **Signed and verified Job templates**: Extend the runner's Ed25519 and Cosign verification pattern to `WorkflowTemplate` and `ClusterWorkflowTemplate` definitions, allowing administrators to require reviewed templates in protected namespaces and display a verified badge in the Jobs catalog.
- **Enterprise SSO session management**: Configurable idle and absolute client-token session timeouts (`ARGO_SERVER_SESSION_IDLE_TIMEOUT`, `ARGO_SERVER_SESSION_MAX_AGE`) are shipped; see [client-token sessions](deployment.md#client-token-sessions). Remaining work: OIDC group-claim refresh, server-side session revocation (logout-all), and an **Effective Permissions** view on the User Info page so operators and users can diagnose RBAC denials.

## Operational resilience, observability, and FinOps

- **End-to-end OpenTelemetry tracing and Prometheus metrics**: Instrument fork extension handlers (`parameter-options`, `run-view`, `run-action-policy`) and runner broker queue depth, claim latency, and active worker counts (`argo_runner_broker_*`).
- **Cost and resource attribution reports**: Extend the Reports view with per-namespace and per-Job CPU/memory-seconds, failure-rate trends, P50/P95 duration regressions, and top-failing steps.
- **Indexed archive search**: Extracting `workflows.argoproj.io/title` into an indexed column (in the live SQLite store and the archive migration, with `pg_trgm` GIN indexes on PostgreSQL and prefix label matching on MySQL) is shipped. Remaining work: switch the live SQLite cache to WAL mode with read-write locking so server-side run searches scale to hundreds of thousands of archived runs.

## Remote runner fleet management

The operator-scoped Runner Fleet page and live remote step logs already ship; see the [runner broker guide](runner-broker.md).

- **Keyless Cosign and OIDC workload identity**: Support Fulcio and Rekor keyless image verification in `runner/cosign.go` and short-lived OIDC token exchange (AWS STS, GCP Workload Identity Federation, Vault) for remote jobs, eliminating static signing keys and long-lived secrets.
- **Object-store artifact brokering**: Broker short-lived pre-signed S3, GCS, or Azure URLs so remote runners can transfer large binary artifacts beyond the 256 KiB inline PostgreSQL cap.
- **Append-only broker log storage and retention**: Storing remote log chunks in the append-only `runner_broker_log_chunks` table (with range reads) is shipped. Remaining work: automated archival and pruning for completed `runner_broker_jobs` rows.

## Developer and operator experience

- **Self-service Job catalog and parameter UX**: Add Job tags and categories, Markdown runbook panels on the Job detail page, parameter validation regexes and schemas, saved parameter presets per team, and dry-run preview diffs before launch.
- **Maintenance windows and deployment freezes**: Allow platform administrators to toggle a namespace or cluster-wide deployment freeze that blocks non-emergency submissions during incidents, with a visible UI banner.
