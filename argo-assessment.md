# Argo Workflows fork: engineering assessment and delivery plan

**Baseline:** `aa9c613` · **Status:** Phase 2 verified at `f165ea8`; Phase 3 verified locally on the working tree based on `fbff4a6` · **Audience:** engineering leads, developers, QA and platform operators

Start with the consistency of workflow state, the outcome of simultaneous submissions and the provenance of shipped images. A faster UI is of limited value if an operator cannot tell which run survived or whether the displayed status is current.

This assessment comes from reading the fork's source, tests, manifests and CI workflows. No benchmarks, live-cluster tests or penetration tests were run. The code references describe the baseline; failure scenarios are hypotheses to reproduce unless explicitly documented. The work below is proposed, not a list of confirmed incidents. Recheck each finding against the current branch before changing code.

## How to use this handoff

Create one tracking issue per phase and one child issue per numbered item. Assign an individual to each suggested owner role. Link the failing test or baseline measurement, PR, rollout notes and verification results before checking an item off. Split larger items into backend, UI and deployment PRs behind a common contract. A checked box means the acceptance criteria passed, not just that code merged.

| Phase | Goal | Start with | Exit decision |
| --- | --- | --- | --- |
| 1 | Correctness and release trust | 1.1, 1.2, 1.3, 1.4, 1.5, 1.6 and 1.7 can proceed in parallel | P0 regressions covered; release evidence, access model and degraded execution verified |
| 2 | Predictable scale and operations | 2.1–2.3 after 1.7; 2.4 after 1.4; 2.5 after 1.5 | Representative load and failure tests pass; operators can explain queue and administrative state |
| 3 | Job-focused product features | 3.1 after 2.4; 3.2 after 2.2; 3.4 and 3.5 after 2.5 | Users can diagnose, submit and intervene with correct permissions and clear data coverage |
| 4 | Higher-trust deployments | Pilot with one dedicated pool and a disposable cluster | Rotation, recovery and supported version combinations demonstrated |

**Priority:** P0 blocks production sign-off for the affected capability. P1 addresses material reliability, security or performance concerns. P2 is a planned enhancement. These are delivery priorities, not vulnerability severity ratings. Start Phase 1 before expanding scope; later phases can overlap once their prerequisites pass.

### Architecture to preserve

- Keep the upstream controller, executor, CRDs, workflow language, API routes and CLI semantics. New UI projections and policies belong in fork packages with small integration points in upstream-derived files. Keep `hack/verify-upstream-contract.py` and `hack/upstream-versions.json` authoritative for upstream compatibility.
- Retain caller-scoped Kubernetes authorization, the separate parameter-source and Run Action host policies, signed workers, scoped broker credentials and native Argo synchronization. The plugin and broker remain separate from the remote worker's execution environment. Do not give workers Kubernetes credentials.
- Keep PostgreSQL as the broker's source of truth until measurements justify extra infrastructure. Keep UI controls consistent with server authorization; hiding a button never enforces policy.

## Phase 1 — Correctness and release trust

### [ ] 1.1 Restore list/watch consistency · P0 · Workflow API

**Evidence:** `server/workflow/workflow_server.go:248–275,335–395,440–444` reads the list and the reflector's latest resource version separately. The shared subscription takes namespace, name and selector but no requested version. `server/workflow/watch_hub.go:63–143` broadcasts future events, closes overflowing subscribers and replaces the backing store without broadcasting a reconciliation. `Update` matches only the new object. A change between snapshot and subscription, or a change out of a selector, can leave a viewer stale.

**Work:** Add deterministic regression tests to `server/workflow/watch_hub_test.go` first. Pair list snapshots with their actual resource version. Where the hub cannot honor a requested version, use a consistent native list/watch path or explicitly require a relist. Switching only the watch backend cannot repair a mismatched list version. Treat versions as opaque. Preserve caller authorization, instance filtering and the existing initial `ADDED` behavior. Defer replay history until measurements justify it.

**Accept:** Cover a mutation between list and subscribe, single-run fetch/subscribe races, label entry and exit, same-name recreation, subscriber overflow and reflector replacement. After reconnect, the client's set must match a fresh authorized list without a manual refresh. Compare Kubernetes watch load before deploying the fallback broadly.

### [ ] 1.2 Prevent simultaneous replacements from stopping one another · P0 · Workflow API

**Evidence:** `server/workflow/workflow_server.go:1095–1107` creates before stopping previous runs. `server/workflow/job_concurrency.go:274–300` excludes only strictly newer timestamps. `server/workflow/job_concurrency_test.go:404–427` includes equal timestamps as candidates. If two new runs see each other with equal timestamps, each can select the other for stopping.

**Work:** Define one deterministic winner for equal timestamps using an immutable unique tie-breaker. Document that this orders ties, not actual request arrival. Keep retry-in-place semantics separate. Preserve dry runs, instance isolation and best-effort replacement warnings. `docs/job-concurrency.md` already documents non-atomic `reject`; do not promise strict admission without coordinating all participating server replicas. Consider strict admission separately if required.

**Accept:** Synchronize two submissions across independent server instances so both creates finish before either lists. With stop permission and no other failures, exactly one replacement survives regardless of list order. Test unequal timestamps, retry, resubmit, dry runs and denied stop permissions. Update existing equal-time expectations deliberately.

### [ ] 1.3 Verify the exact runner and broker release artifacts · P0 · Release engineering

**Evidence:** `.github/workflows/release.yaml:151–185` scans and attests the server's architecture digests. Lines 222–302 scan a local amd64 runner, separately publish a multi-platform build and attach the local SBOM to the index. Lines 333–361 publish and sign the broker index without equivalent per-platform scan and SBOM steps in that job. The runner SBOM does not establish coverage of the published arm64 image.

**Work:** Reuse one release procedure across all three components. Build once per platform, capture immutable digests, verify platform, scan each exact digest, generate its CycloneDX SBOM, sign and attest it, then promote only the verified digests into the release index. Sign the index. Keep staging references distinct from final release tags.

**Accept:** For server, runner and broker on amd64 and arm64, record the digest, platform, scan result and verified attestation subject. Fail promotion on missing evidence, mismatched digest or failed scan. Add workflow assertions in `hack/tests/ci-workflows.test.js` and demonstrate a failed gate using a staging release. Update `docs/release.md` with verification and rollback steps.

### [ ] 1.4 Isolate credential-provider failures in the queue · P1 · Broker

**Evidence:** `runner/broker/store.go:312–400` prewarms credentials for the first eligible job and returns on error before claiming. `runner/broker/credential.go:848–945` propagates unwrap failures. Repeated selection of the same blocked job could delay unrelated work for compatible workers.

**Work:** Reproduce selectively unavailable KMS keys with a test wrapper and disposable PostgreSQL. Distinguish policy rejection, missing credentials, temporary provider failure and database failure. Apply bounded retry delays to the affected job only, with a sanitized reason. Keep deadline, interest expiry, worker eligibility and lease checks authoritative. Revalidate the selected job transactionally; the prewarm candidate may change. Avoid holding a pool lock during remote calls.

**Accept:** Queue a blocked job followed by an independent job and a job using a healthy key. Both healthy jobs can finish while the first remains visibly blocked. Recovery resumes it without duplicate active leases or consuming execution attempts merely for prewarm failures. Exercise two workers, two broker replicas, provider recovery and expiry. Include a migration and rollback plan for any new columns.

### [ ] 1.5 Separate runner permissions and make writes explicit · P1 · Auth and fleet

**Evidence:** `server/runnerfleet/handler.go:168–174,241–257,340–359,449–459` reuses `update workflowtasksets` for viewing and worker operations; credential writes additionally require core `update secrets`. `server/runnerfleet/config.go:49–56,115–127` falls back to the primary token for writes. The broker already has distinct scopes in `runner/broker/admin_auth.go:17–41`. A read-scoped broker token still limits access; the concern is permission coupling and ambiguous configuration.

**Work:** Define separate namespace-scoped decisions for fleet viewing, worker lifecycle, credential metadata, credential writes and enrollment. Keep workflow log authorization independent. Choose a Kubernetes authorization-review model that does not grant unrelated resource mutation. Publish example roles. Introduce explicit read-only and managed modes, separate write credentials in managed mode, and a documented migration window for existing configurations. Align `docs/fork-security.md` and `docs/runner-threat-model.md` with broker scopes, including `tokens:write`.

**Accept:** A viewer without TaskSet update rights can inspect authorized pools but cannot mutate them. A credential manager need not update Kubernetes Secrets. Test each role against its own namespace and another namespace, both direct API and UI requests, missing write credentials and broker denials. Read-only mode sends no upstream mutation. Verify legacy deployments receive migration guidance before defaults change.

### [ ] 1.6 Remove workflow payloads from decode-error logs · P1 · Workflow store

**Evidence:** `server/workflow/store/sqlite_store.go:165–167` logs the serialized workflow when decoding fails. Workflow parameters and configuration can contain sensitive data.

**Work and acceptance:** Log only available identifiers, size, correlation ID and a safe error classification. Inject a malformed synthetic row with a recognizable marker and assert that the marker and raw JSON never appear in captured logs. Review adjacent fork error paths for equivalent payload logging.

### [ ] 1.7 Establish a repeatable baseline · P1 · QA and performance

**Work:** Build synthetic fixtures with 100, 1,000 and 10,000 retained workflows, varying active ratios and offloaded node sizes. Measure first/deep pages, conflict checks, concurrent watches and broker claims. Record image versions, CPU/memory limits, database setup, dataset seed, concurrency, repetitions, p50/p95/p99 latency, allocations, query counts, bytes and lock waits. Use larger scheduled runs only after smaller tests are stable.

**Accept:** Commit a reproducible containerized harness, baseline results and agreed regression thresholds. Record variance. Run a small PR smoke set and schedule the larger suite. Do not claim speedups until before/after results use comparable fixtures.

## Phase 2 — Predictable scale and operations

The six items below were verified at `f165ea8d847d783111561125ffac3e88011eb4a1`.
[Phase 2 verification](docs/phase2-verification.md) records the tested revision, fixtures, measured results, limitations and the remaining rollout checks; read it before relying on a tick.

### [x] 2.1 Hydrate offloaded nodes by page · P1 · Persistence · After 1.7

**Evidence:** `server/workflow/workflow_server.go:304–319` calls namespace-wide `List` when nodes are requested. `persist/sqldb/offload_node_status_repo.go:152–181` loads and unmarshals matching rows before the server selects the page's UID/version pairs.

**Work:** Collect distinct required `(UID, offload version)` pairs from the page. Batch-fetch exact pairs in bounded chunks. Preserve cluster and namespace boundaries, support PostgreSQL and MySQL, and define missing-record behavior. Update repository implementations and mocks together.

**Accept:** No offload query for excluded nodes or a page without offloaded workflows. A mixed page loads only requested versions. Test missing rows and multiple versions of one UID. With a fixed page size, adding unrelated offloads must not increase decoded node rows.

**Verified:** [2.1 evidence](docs/phase2-verification.md#21-hydrate-offloaded-nodes-by-page).

### [x] 2.2 Expand compact projections and improve pagination · P1 · Workflow API and UI · After 1.7

**Evidence:** `server/workflow/store/sqlite_store.go:128–187` decodes full workflow JSON on ordinary lists but uses selected columns for summaries. `server/workflow/run_view.go:65–115` uses numeric offsets and a 160-item page. `server/workflow/workflow_server.go:226–301` counts live workflows even without requested totals and combines live and archived pages.

**Work:** Route supported list fields through compact projections; preserve full-object fallback. Introduce versioned, filter-bound keyset cursors on the fork endpoint using `startedat, uid` and explicit handling for missing start times. Preserve upstream continuation semantics. Use limit-plus-one where possible and count only when totals or live/archive offset translation require it. Split projection, cursor and count changes into independently measurable PRs.

**Accept:** Compare projected results with the full path for identical filters and permissions. A summary page decodes no full workflow JSON and hydrates no nodes. Test equal and missing timestamps, concurrent inserts, invalid cursors, archive boundaries and exact totals. Document behavior when sort keys change between pages.

**Verified:** [2.2 evidence](docs/phase2-verification.md#22-expand-compact-projections-and-improve-pagination).

### [x] 2.3 Bound Job conflict lookup costs · P1 · Workflow API · After 1.2 and 1.7

**Evidence:** `server/workflow/job_concurrency.go:274–300` lists matching Job history before selecting active phases in memory.

**Work and acceptance:** Paginate Kubernetes reads, preserve empty-phase runs, and stop after the first conflict for `reject` where the response contract allows. Bound the warning text. Only add server-side completion filtering if parity tests establish that it preserves legitimate candidates. `replace` must still process every eligible page. Compare bytes and latency against 1.7 for long histories.

**Verified:** [2.3 evidence](docs/phase2-verification.md#23-bound-job-conflict-lookup-costs).

### [x] 2.4 Explain scheduling and measure contention · P1 · Broker and fleet UI · After 1.4, 1.5 and 1.7

**Evidence:** `runner/broker/store.go:312–369` avoids the pool lock for idle polls, then serializes capacity checks and successful allocation under a pool advisory lock. `SKIP LOCKED` alone does not remove that serialization. The throughput impact is unmeasured.

**Work:** Measure lock wait, transaction time, queue age, empty claims, active leases and KMS latency. Expose bounded reasons: no compatible worker, busy, draining, pool full, credential unavailable or retry delayed. Show queue age, effective capacity and scoped fleet counts. Consider capacity slots or narrower locking only if measurements justify it.

**Accept:** Synthetic fixtures yield the correct explanation without disclosing other pools. Contention tests maintain one active claim per worker and the pool limit. Publish before/after measurements for any locking change. Keep workflow IDs, credential names and worker IDs out of metric labels.

**Verified:** [2.4 evidence](docs/phase2-verification.md#24-explain-scheduling-and-measure-contention).

### [x] 2.5 Record administrative decisions and attempt history · P1 · Broker and platform · After 1.5

**Evidence:** `server/runnerfleet/handler.go:383–388,503–508` forwards actor metadata on the credential path but not uniformly across lifecycle calls. `runner/broker/admin.go:294–357` handles several mutations. `runner/broker/store.go:394–398` removes previous-attempt outputs and chunks on reclaim. Kubernetes `managedFields` cannot reconstruct broker decisions.

**Work:** Record actor and identity source, operation, scoped target, outcome, timestamp and correlation ID. Distinguish authenticated broker identity from forwarded user attribution. Commit successful administrative events with mutations where feasible; separately record denials. Retain attempt metadata independently from optional, access-controlled logs. Default to deleting intermediate outputs unless an approved retention policy requires them.

**Accept:** Reconstruct enrollment, drain/resume, revocation, credential changes, key rotation and retry history. Verify rollback does not create false successes. Test bounded retention, authorization, redaction and export. Never persist credential values, raw headers, device codes or request bodies in audit records.

**Verified:** [2.5 evidence](docs/phase2-verification.md#25-record-administrative-decisions-and-attempt-history).

### [x] 2.6 Publish deployment profiles and component diagnostics · P2 · Platform

**Evidence:** `deploy/runner-broker/broker.yaml` is a single-replica example with non-root execution and no mounted service account token. `runner/default-policy.json` and `runner/policy.go` support more policy choices than the default example communicates.

**Work and acceptance:** Ship evaluation, standard and restricted examples. Document resource ceilings, approved registries, signed images, runtime and mount requirements, network policy, TLS, quotas, backups and upgrade steps. Surface cache sync, archive, broker database and credential provider health independently. Test that optional reporting failures do not disable live workflow access. Label multi-replica support provisional until Phase 4 recovery tests pass.

**Verified:** [2.6 evidence](docs/phase2-verification.md#26-publish-deployment-profiles-and-component-diagnostics).

## Phase 3 — Job-focused product features

The checks below ran against the uncommitted working tree based on `fbff4a6344721027e0afa0071a5534307b54fcda`, including the existing Phase 2 edits.
See [Job operations](docs/job-operations.md) for configuration, permissions, limitations and rollback.
These ticks cover local acceptance, not production sign-off.
No live cluster, release promotion or namespace canary was exercised.

| Item | Baseline and local verification |
| --- | --- |
| 3.1 | Submission previously had no policy preview. [Job API tests](server/workflow/job_api_test.go) cover missing, mismatched and denied capacities, a policy edit between preview and submission and a controller-created run. [Conflict tests](server/workflow/job_concurrency_test.go) and [panel tests](ui/src/workflows/components/submit-workflow-panel.test.tsx) cover partial replacement warnings. |
| 3.2 | The 100-row sample could hide older completions. [The report fixture](server/workflow/job_api_test.go) uses 104 active runs, overlapping live and archive UIDs, disabled and failed archive reads, a partial window, empty results and a denied namespace. [Archive projection checks](persist/sqldb/page_persistence_test.go) passed on disposable PostgreSQL 16 and MySQL 8.4. [Browser tests](ui/e2e/mock/self-service.spec.ts) verify theme changes cause no report fetch. |
| 3.3 | Remote suggestions alone did not enforce types. [Direct submit](server/workflow/job_api_test.go), [contract](ui/src/shared/parameter-contract.test.ts), [source fallback](ui/src/shared/components/dynamic-parameters-input.test.tsx) and [browser tests](ui/e2e/mock/self-service.spec.ts) cover stale dependencies, unavailable sources, authorization and preview redaction. |
| 3.4 | Expired leases previously allowed automatic reclaim only. [Plugin and PostgreSQL tests](runner/broker/retry_test.go) simulate an external effect before acknowledgement, fence stale writes, verify one audited manual grant and test upstream retry settings. [Investigation tests](ui/src/workflows/components/workflow-details/failure-investigation.test.tsx) check step order and field-only comparisons. |
| 3.5 | Browser-only Run Actions did not persist formal decisions. [API tests](server/workflow/job_api_test.go) emulate Kubernetes resource-version conflicts and verify one concurrent winner, expiry, denial and authenticated attribution. [Browser tests](ui/e2e/mock/self-service.spec.ts) check the request and history after reload. Direct upstream resume remains a separate path. |
| 3.6 | No background delivery previously existed. [Outbox tests](server/workflow/notifications_test.go) use PostgreSQL and an HTTPS receiver, replay observations, recreate the sender, inspect payloads and exhaust five failed deliveries. [Fleet tests](server/runnerfleet/blocked_runs_test.go) check pool isolation. |

Container checks passed: `make compatibility` (eight exact 4.1.x contracts), `make test-hack` (39 tests), `go test ./persist/sqldb/...`, UI lint, TypeScript and 531 Jest tests.
The mock Playwright suite passed on the HTTPS dev server with four workers: 123 on the first attempt and two on retry (Runs accessibility and log search).
The remediation adds [shared contract fixtures](ui/src/shared/parameter-contract-cases.json), [partial inbox and cross-store comparisons](server/workflow/job_operations_test.go), [retry exhaustion tests](runner/broker/retry_test.go), node-scoped history and [alert reconciliation](server/workflow/notifications_test.go).
The live database fixture also checked that the previous-success lookup excludes an equal start time on PostgreSQL 17.4 and MySQL 8.4.
Broker integration tests used `BROKER_TEST_DATABASE_URL`; the database-specific archive fixture ran separately with a temporary Go test overlay because the Go container had no Docker socket.
The operator CLI integration fixture now uses a separate PostgreSQL schema to avoid migration locks on the broker tests’ tables. Two parallel-suite repetitions passed after reproducing a deadlock with the shared schema.
The cross-version live conformance matrix and deployment checklist below remain rollout work.

### [x] 3.1 Job operations page and submission preview · P1 · UI and workflow API · After 2.4

`docs/job-concurrency.md:6–18` distinguishes requested capacity from the administrator-owned semaphore value. Show both where authorized, along with active runs, waiting reasons, policy, last success and recent changes. Preview possible queueing, rejection and replacement without side effects. Show missing or unreadable configuration as unknown, not zero. Never provision administrator-owned ConfigMaps from ordinary submission.

**Accept:** Cover missing, mismatched and inaccessible capacities, policy changes after preview, partial replacement warnings, and scheduled runs outside server submission. Make clear that preview is advisory and submission rechecks policy.

### [x] 3.2 Historical reporting with honest coverage · P2 · Analytics and UI · After 2.2

`ui/src/reports/reports.tsx:35,132–156` fetches 100 items and depends on theme state. `ui/src/reports/workflows-to-chart-data.ts:5–18` filters completed runs only after retrieval. First separate fetching from presentation and label the sample. Then add scoped aggregates over compact live and archived facts, with an explicit time basis, deduplication and retention coverage.

**Accept:** Changing theme causes no data request. A fixture with more than 100 active runs and older completions yields correct windowed totals, success rate, duration percentiles and sample counts. Test live/archive overlap, missing archive, partial retention, empty windows and namespace permissions. Add queue wait and retry rates only when source data supports them.

**Scale check:** Run `go test -run '^$' -bench BenchmarkJobOperations -benchtime=3x -benchmem ./server/workflow` in the pinned Go container.
The following are mean milliseconds per operation for three iterations on Linux ARM64, Go 1.27.3, four CPUs, 4 GiB.
The disjoint case uses two independent SQLite reads; overlap reads one set and passes it to the aggregator twice. The preview returns up to 50 active runs.

| Rows per source | Report, disjoint UIDs | Report, complete overlap | Cached preview |
| ---: | ---: | ---: | ---: |
| 10,000 | 19.90 | 10.03 | 8.85 |
| 50,000 | 90.99 | 50.03 | 55.01 |
| 100,000 | 185.50 | 98.53 | 121.76 |

The largest disjoint case counted 199,950 completions and allocated 129,775,341 bytes per operation; the preview allocated 271,136 bytes.
These figures exclude fixture creation, HTTP transport, Kubernetes latency and a networked archive database. Allocated bytes are not peak resident memory.

### [x] 3.3 Typed parameter contracts · P2 · Submission API and UI

Build on `server/parameter/options.go` and `docs/parameter-sources.md`. Start with required fields, booleans, integers, enumerations and dependent selectors. Validate declared constraints server-side on supported submission paths. Treat remote dropdown options as suggestions unless an explicit enforceable rule says otherwise. Keep sensitive values as references.

**Accept:** Existing templates remain compatible. Test direct API submission, stale dependent choices, unavailable sources, caller permissions and redacted previews. Document which paths outside the server require admission policy for mandatory constraints.

### [x] 3.4 Safe retry decisions and failure investigation · P1 · Broker, plugin and UI · After 2.5

`docs/runner-threat-model.md:10` documents at-least-once execution. Fencing stale broker writes does not undo external side effects. Define a stable logical operation ID plus a separate attempt ID. Distinguish pre-execution failure, worker loss, uncertain outcome and confirmed completion. Offer explicit automatic, manual and no-retry policies with compatible defaults. Show the first failed step, prior attempt evidence and configuration differences from the last successful run.

**Accept:** Simulate worker loss after an external operation but before result acknowledgement. Manual mode must not silently start another attempt. Verify interaction with upstream retry settings, stale completions, reassignment and audit events. Do not advertise exactly-once execution.

### [x] 3.5 Durable approval inbox · P2 · Workflow API, security and UI · After 2.5

`docs/run-actions.md:39–45` describes browser-only monitoring of at most two opted-in runs. Keep log-derived links for device sign-in. Use upstream suspend/resume state for formal approvals, with identity, expiry, decision history and server-side permission checks. Require underlying RBAC or admission controls for mandatory separation of duties.

**Accept:** Decisions survive browser closure. Concurrent decisions resolve once, expired or unauthorized decisions fail, and audit history identifies the actor. Verify direct API behavior before advertising mandatory approval enforcement.

### [x] 3.6 Notification routing · P2 · Platform · After 2.4 and 3.5 for approval events

Start with one administrator-managed delivery channel for failures, blocked queues and pending approvals. Use durable delivery state, deduplication, bounded retries and redacted payloads. Add further channels only after validating delivery semantics.

**Accept:** A closed browser receives no special treatment. Events survive service restart, repeated upstream events do not cause repeated alerts under normal delivery, failed deliveries are visible, and notifications contain no raw logs, secret material or device codes.

## Phase 4 — Higher-trust deployments

[Remediation evidence and reproduction steps](docs/phase4-verification.md#remediation-run) cover the working tree based on `664dfb5`.
The [disposable deployment lab](docs/phase4-verification.md#disposable-deployment-lab) also exercised the issuer, Vault Transit, broker pod disruption and PostgreSQL promotion.
The checks below refer to local acceptance, not approval to operate production HA. The operator-owned approval source and independent recovery rehearsal remain deployment requirements.
The 4.3 check covers only the [published operations and version combinations](docs/runner-version-skew.md), not general mixed-version support.

### [x] 4.1 Pilot stronger workload identity and short-lived credentials · P2 · Security and broker

`docs/runner-threat-model.md:14–16` documents trust in plugin-forwarded identity. Evaluate an independent issuer that verifies workload identity and binds a short-lived assertion to workflow UID, namespace, pool, operation and lifetime. Prefer short-lived external credentials where supported. Preserve an explicitly documented legacy mode.

**Accept:** In a dedicated test pool, verify issuer rotation, expiry, wrong audience or pool, replay handling, provider outage and rollback. Workers receive no Kubernetes credentials. Report worker policy state as self-reported unless independently attested.

### [x] 4.2 Validate availability and recovery · P1 before HA claims · Platform and QA

Run two servers and two brokers against shared disposable infrastructure. Exercise concurrent migrations, restart during execution, connection loss, cleanup, revocation, token reload, key rotation and backup restore. Separate backup access from key access. Agree recovery time and data-loss objectives with operations before testing.

**Accept:** Publish measured recovery results and a rehearsed runbook. Verify stale leases cannot write results, uncertain outcomes remain visible, the fleet returns to service, and restored encrypted records are readable only with authorized keys.

### [x] 4.3 Version fork contracts and control upstream drift · P2 · Maintainers

Inventory fork integration points in `server/workflow/workflow_server.go` and extract policy logic behind narrow interfaces as affected code changes. Add contract fixtures for parameter options, Run Actions, Run View, fleet, broker admin, plugin and worker protocols. Test server/broker and broker/runner current and previous versions before declaring a compatibility window.

**Accept:** Publish the supported combinations and upgrade order. CI detects incompatible changes or requires a deliberate version transition. Keep upstream API contract checks independent of fork contracts. Avoid an unrelated repository-wide package move.

## Verification and rollout checklist

Apply this to each phase. Commands below are targets to run **inside the repository-prescribed containers**, not on the host. Read `AGENTS.md`, `ui/AGENTS.md` and `docs/AGENTS.md` as applicable. Do not hand-edit generated clients, schemas or protobufs.

- [ ] Record the tested commit, fixture, expected result and pre-change failure or baseline. Attach focused regression tests to the implementation PR.
- [ ] Run `make compatibility` and `make test-hack` for server and contract work. Run changed packages outside the focused target explicitly, particularly `./persist/sqldb/...`. Use disposable databases; verify `BROKER_TEST_DATABASE_URL` is set for broker integration tests and that required cases did not skip.
- [ ] Run `make test-ui`, `make test-ui-e2e` and `make lint` for UI changes. Use the pinned Playwright image and mock suite first. Run mutating live tests only in a disposable installation.
- [ ] For cross-component changes, use the existing `.github/workflows/ci-build.yaml` and `.github/workflows/compatibility.yaml` integration and conformance lanes. Verify all registered releases before release promotion. Record skipped checks and why.
- [ ] Update operator docs, configuration examples and `docs/environment-variables.md` for new runtime variables. Include permissions, defaults, upgrade order and rollback. Keep database changes additive until the previous binary is no longer a rollback target.
- [ ] Canary one namespace or pool. Compare correctness, queue age, error rates, latency and database load with the baseline. Roll back on authorization regressions, conflicting execution outcomes, unbounded queue growth or a breached agreed performance threshold. Never roll back to unverified images or broaden access to recover service.

### Issue template

```text
ID / title:
Owner / reviewer:
Dependencies and rollout scope:
Baseline commit and evidence:
Reproduction or benchmark fixture:
Proposed change and compatibility constraints:
Acceptance tests and results:
Metrics, migration and rollback:
PR / operator docs / release evidence:
```
