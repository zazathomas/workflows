# Recommended enterprise features

Features that would make the fork fit a regulated, multi-team environment.
`docs/enterprise-roadmap.md` already lists audit export, quota dashboards, signed templates, SSO session management, OpenTelemetry, cost reports, indexed search, keyless Cosign, OIDC federation, object-store artifacts, append-only broker logs, a Job catalog and maintenance windows.
Those remain valid; this document adds the gaps found during the review in `to-fix.md` and orders everything by the risk it removes.
None of the items change upstream CRDs, the controller or the executor.

Sizes are rough: S is a few days, M is one to three weeks, L is longer than a month.

## 1. Governance and approvals

### Approval gates

Size: M. Depends on: app-level roles (section 2).

A `workflows.argoproj.io/requires-approval` annotation on a Job makes the server inject a `suspend` step at the entrypoint when the run is submitted.
Only callers who hold the approver role for the namespace can resume it, and the server records who approved, when, and the reason they typed.
The Runs list shows an "Awaiting approval" chip and the Run page shows the approver dialog.
Production namespaces can require a second approver (four-eyes), enforced server-side so the submitter cannot approve their own run.

Why: today anyone with `create` on workflows can start any Job in the namespace. Most compliance programs want a human sign-off for production changes, and the suspend/resume primitive already exists upstream.

### Credential change control

Size: M. Resolves: S2 and part of S5 in `to-fix.md`.

- Bind each credential to the templates and service accounts that may request it. The plugin forwards `spec.serviceAccountName`, the template label and the creator label; the broker rejects a submission whose identity is not on the credential's list.
- Keep a version history per credential (key names, actor, timestamp, reason) and show it in the Runner Fleet panel. Values are never stored in history.
- Optional second approver for writes in pools marked `protected`.
- Emit an audit event for every create, replace, delete and every job injection (job ID, credential name, version).

Why: a pool credential is currently available to every template author in the namespace, and the only record of a change is `updated_by`.

### Template promotion

Size: L.

Give WorkflowTemplates a lifecycle: a template is authored in a development namespace, promoted to staging and production by an operator, and each promotion copies an immutable version with a content hash and signer.
The Jobs page shows a "verified" badge for templates whose hash matches a recorded promotion.
A namespace setting can refuse submissions of unpromoted templates.
This builds on the signed-templates roadmap item and gives it a workflow.

### Policy bundles

Size: S.

Ship Kyverno and Gatekeeper policy sets in `deploy/policies/` that enforce what the docs currently ask operators to remember: no arbitrary Secret references or service-account selection in plugin namespaces, digest-pinned images for remote steps, `spec.synchronization` on CronWorkflows that carry the concurrency annotation, and no pod patches by workflow authors.
Document them in `docs/deployment.md` with a test that applies each policy on kind.

## 2. Identity and access

### App-level roles

Size: M.

Define viewer, submitter, operator and admin roles per namespace, mapped from OIDC groups through the existing SSO RBAC service-account rules.
Add an "Effective permissions" page under User Info that runs `SelfSubjectRulesReview` and lists what the caller can do in the selected namespace, so RBAC denials can be diagnosed without `kubectl`.
Hide UI actions the caller cannot perform rather than showing a 403 afterwards.

### Scoped API tokens

Size: M.

Let users mint personal and team API tokens from the UI with a scope (namespaces, verbs), an expiry, and a name.
Store a hash server-side, show last-used time, and allow revocation.
CI systems then get a token that cannot drain the runner fleet or read credentials metadata.
Internally a token maps to a Kubernetes service account token, so the caller-scoped model stays intact.

### Session policy

Size: S. Resolves: S8.

- Idle timeout and absolute lifetime for client-token and SSO sessions, configurable on the Deployment.
- Server-side session table so "log out everywhere" and admin-initiated revocation work.
- Step-up authentication (re-enter token or re-run the OIDC flow) before credential writes, worker revoke, and approval actions.

### Group sync

Size: M.

Pull group membership from the IdP (SCIM or a periodic OIDC group claim refresh) so a user removed from a group loses access before their cookie expires.
The upstream SSO mode evaluates claims at login only.

## 3. Audit and compliance

### Immutable audit log

Size: M. Resolves: part of S5.

Record every submit, stop, terminate, delete, retry, resubmit, parameter-source fetch, run-action link open, credential operation, worker enrol, drain and revoke, and every login and token mint.
Each record carries the actor, namespace, resource, correlation ID, client address and outcome.
Write them to an append-only table in the archive database with a hash chain so tampering is detectable, and export to stdout JSON, OTLP and a webhook sink.
Add an Activity page in the UI with filters, and a per-Run "History" tab that shows the records for that run.

### Retention and legal hold

Size: M.

Per-namespace retention for runs, archived runs, broker jobs and remote logs, with an archival step to object storage before deletion.
A legal-hold flag on a run or a namespace suspends deletion.
The broker gets a `prune` command and a scheduled job manifest; today completed `runner_broker_jobs` rows accumulate without limit.

### Compliance evidence export

Size: S. Depends on: immutable audit log.

A CLI command and an API endpoint that produce a signed CSV or JSON bundle for a time range: who ran which Job with which parameters and credentials, who approved, and which workers executed remote steps.
This is what SOC 2 and ISO 27001 auditors ask for.

## 4. Secrets

### Envelope encryption and online rotation

Size: M. Resolves: S3.

Store a `key_id` per credential row, hold a keyring of current plus previous keys in the broker, and support a KMS provider (AWS KMS, GCP KMS, Azure Key Vault, Vault Transit) that wraps a per-credential data key.
Rotation becomes an online background re-encrypt with no broker restart.

### External secret backends

Size: L.

Let a credential reference a path in Vault or a Kubernetes Secret resolved by External Secrets Operator instead of storing the value in the broker.
The broker fetches it at claim time with its own identity.
Rotation then happens in the backend and no values are stored in PostgreSQL.

### Short-lived cloud identity for remote jobs

Size: L.

Exchange the per-job identity token for short-lived cloud credentials (AWS STS, GCP Workload Identity Federation, Azure federated credentials) inside the runner before the container starts.
Jobs stop needing static cloud keys as credentials at all.
The roadmap mentions this; it should follow envelope encryption because it reuses the same provider abstraction.

## 5. Operations

### High-availability manifests

Size: S.

In `deploy/runner-broker/`: two broker replicas, a PodDisruptionBudget, an HPA on request rate, NetworkPolicies for broker ingress (workers, plugin, argo-server) and egress (PostgreSQL only), and a documented PgBouncer sidecar.
For argo-server, add the same PDB and NetworkPolicy examples to `deploy/manifests/`.

### Metrics, dashboards and alerts

Size: M.

Export `argo_runner_broker_queue_depth`, `argo_runner_broker_claim_latency_seconds`, `argo_runner_broker_online_workers`, `argo_runner_broker_credential_resolve_errors_total`, `argo_runner_broker_jobs_expired_total` by reason, and argo-server extension latencies (the run-view histogram exists already).
Ship Grafana dashboards and Prometheus alert rules in `deploy/monitoring/`: no online workers, queue growing with idle workers, interest expiries (which indicate controller trouble), credential errors, and parameter-source 5xx rate.

### Upgrade and disaster recovery

Size: S. Resolves: F6.

- Configurable `interest` window and a broker drain mode that stops claims but keeps serving results, so controller and broker upgrades do not fail in-flight remote steps.
- A backup and restore runbook that pairs the broker database with its key Secret, with a verification script that restores into a scratch database and lists credential metadata.
- Blue/green guidance for argo-server behind an ingress.

### Notifications

Size: M.

Slack, Microsoft Teams, email and generic webhook delivery for run failure, run success on request, approval needed, run action pending, worker offline, and credential changed.
Routing is by namespace and Job label, configured in a ConfigMap owned by operators.
Users subscribe per Job from the UI.
This replaces the stale reference to a "notification worker" in the Helm values.

## 6. Multi-tenancy and cost

### Server-enforced quotas

Size: M.

Per-namespace limits on concurrent runs, runs per hour and remote runner minutes, enforced in the submit path with a clear error, and shown on the Dashboard with current usage.
The existing per-Job annotation is user-editable and is documented as unsuitable for tenant quotas; this closes that gap.

### Tenant runner pools

Size: S.

Document and template a pool per tenant: broker Deployment, PostgreSQL schema, plugin credential and policy preset, with a label scheme that the Runner Fleet page uses to group pools by team.
Show the isolation level (shared host, dedicated host, sandboxed runtime) as a chip on each pool.

### Chargeback reports

Size: M.

Extend Reports with CPU-seconds, memory-seconds and remote runner minutes per namespace, Job and creator, exportable as CSV and as a monthly scheduled email.
Builds on the cost-attribution roadmap item.

## 7. Developer and operator experience

### CLI and SDK parity

Size: M.

Add `argo runner-fleet`, `argo runner-credential` and `argo run-view` subcommands that call the extension endpoints, and generate client bindings so platform teams can script what the UI does.
Today credential management from a terminal requires database access through `argo-runner-broker credential`.

### Parameter presets and validation

Size: M.

Per-Job parameter schemas (regex, enum, min and max, required), saved presets per team, and a dry-run diff of the rendered Workflow before launch.
Dynamic parameter sources already give the options; this adds validation of free-text values and a way to reuse a known-good set.

### Ownership and runbooks on Jobs

Size: S.

Annotations for owning team, on-call contact and runbook URL, shown on the Job page and in failure notifications, with a Markdown panel for the runbook rendered on the Job detail page.

### Global search and activity feed

Size: M. Depends on: indexed search from the roadmap and the audit log above.

One search box across Jobs, Runs, Schedules and workers, and a home-page feed of recent activity in the namespaces the caller can read.

## Suggested sequence

1. Session policy, policy bundles, HA manifests, upgrade and DR docs. Small, and they close review findings.
2. Immutable audit log and the credential change-control items. These unlock the compliance export and the Activity UI.
3. Envelope encryption, scoped API tokens, app-level roles.
4. Approval gates, notifications, server-enforced quotas.
5. Metrics and dashboards, chargeback, CLI parity.
6. Template promotion, external secret backends, short-lived cloud identity, global search.
