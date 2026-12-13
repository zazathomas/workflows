# Phase 2 verification

This page records what was verified for [Phase 2 of the assessment](../argo-assessment.md#phase-2--predictable-scale-and-operations), at which revision, on which fixtures, and what remains before an operator relies on it.
It links the automated checks that substantiate each checked item.
It does not repeat the operator guidance; follow the linked guide for configuration and rollback.

## Remediation reference

The [new reports](../hack/phase2-baseline/results/) measure the working tree based on `fbff4a6`, not the unmodified commit.
Both record `tree: dirty` and production source digest `sha256:1100c9176199ef772063b99bd2f496849a93cb12a8277d1e1363bfc4e3c21014`.
The original Phase 1 reference remains unchanged.
CI now compares like-for-like against the expanded Phase 2 profiles and validates both generations.
Re-run on the release commit before treating timings as production evidence.

| Profile | Workloads | Correctness checks |
| --- | ---: | ---: |
| Smoke | 39 | 88 |
| Full | 120 | 270 |

At 10,000 workflows the cluster-wide 100-row compact page took 4.54 ms p95 on the first page and 13.50 ms deep in the list.
The exact-total variant took 16.54 ms p95.
Each compact request used one projection, zero full-row reads and zero offload decodes.
The older summary mask selects all metadata and deliberately exercises the full-row fallback; it is not a compact projection benchmark.
The store also measures first and deep run-view keyset reads separately.

First claims skip previous-attempt cleanup, returning the single-worker claim and completion workload to 16 SQL statements instead of 19.
The shared workloads exceeded ten Phase 1 thresholds, all for per-namespace offload calls.
On the cluster-wide 64-node workload the first and deep pages used seven calls each but decoded only 19 and 17 rows respectively instead of 2,000.
The in-memory fixture does not measure SQL network latency.

The remediation also exercised the shared page persistence check against disposable PostgreSQL 17.4 and MySQL 8.4 databases, including migration, multiple chunks, missing pairs, namespace isolation, unlabeled workflow archival, exact count and continuation.
The PostgreSQL broker suite covers migration, key rotation rollback and preserving independent executions across job retention.
The mock browser suite covers an explicit switch to live runs during an archive failure.
The Kind profile deployment check is separate and still requires a cluster run.

## Original tested revision and environment

| Field | Value |
| --- | --- |
| Tested commit | `f165ea8d847d783111561125ffac3e88011eb4a1` |
| Tree | clean at measurement, so the reports name the commit they measured |
| Production code digest | `sha256:9e3c4f38d2043c5c0f7aa0ca2d80355dd44add1091d3f49a4a7c671506287500` over `server/workflow`, `runner/broker`, `persist/sqldb`, `workflow/hydrator` and `workflow/packer` |
| Host | macOS arm64 with Docker 29.9.2; the containers report `linux/arm64` |
| Go container | `golang:1.27.3-alpine3.23@sha256:8a5046497cda39860b832ffdbe8dd66018a0f05bb01352f533a36e7e2ced66a0`, 4 CPUs, 4 GiB, `GOMAXPROCS=4` |
| Database container | `postgres:17.4-alpine` by digest, 2 CPUs, 1 GiB, temporary storage in memory |
| UI containers | the Dockerfile's digest-pinned Node image and `mcr.microsoft.com/playwright:v1.64.0` |
| Seed | `20261212` for both harnesses |

The measurements cover production code only; this page and `hack/phase2-check.sh` changed after them.

## What was run

| Command | Result |
| --- | --- |
| `bash hack/phase1-baseline/run.sh smoke dist/phase2-smoke` | Valid smoke run: 17 server workloads and 44 correctness checks, 10 store workloads and 10 checks, 5 broker workloads and 21 checks; 11 s after the images and caches were warm. |
| `bash hack/phase1-baseline/run.sh compare hack/phase1-baseline/results/smoke dist/phase2-smoke` | Exits 0 without `--strict`; 10 metrics crossed an investigation threshold, discussed under [the baseline comparison](#baseline-comparison). |
| `bash hack/phase1-baseline/check.sh` | Harness tests pass and both committed profiles (full and smoke) validate. |
| `bash hack/phase2-jobs/run.sh smoke dist/phase2-jobs-smoke` | A 1,000-run Job history passes the cost test and writes its report. |
| `bash hack/test-broker-postgres.sh` | Every `TestPostgres*` case in `runner/broker` ran and passed against a disposable PostgreSQL; none skipped. |
| `go test ./server/workflow/... ./persist/sqldb/... ./runner/` in the Go container | All four packages pass. |
| `go test ./server/apiserver/` in the Go container with the UI bundle built | Passes; the package embeds `ui/dist/app`. |
| `bash hack/phase2-check.sh ui` | 88 suites and 508 UI tests pass, including `runner-fleet.test.tsx`; ESLint and both TypeScript projects pass. |
| `bash hack/phase2-check.sh e2e` | 117 mock-backed browser tests pass with 4 flaky cases that pass on retry, including `e2e/mock/runner-fleet.spec.ts`. |

The `compatibility` mode of `hack/phase2-check.sh` was not run end to end here because it repeats the repository-wide Go suite that the merge pipeline runs; its persistence and broker parts were run separately, as listed above.

## 2.1 Hydrate offloaded nodes by page

**Acceptance:** no offload query for excluded nodes or for a page without offloaded workflows; a mixed page loads only requested versions; missing rows and several versions of one UID work; adding unrelated offloads does not increase decoded rows at a fixed page size.

- The page collects the distinct `(UID, offload version)` pairs of its own workflows, groups them by namespace and asks `OffloadNodeStatusBulkReader.ListByUIDVersions` for exactly those pairs in bounded chunks (`server/workflow/workflow_server.go`, `persist/sqldb/offload_node_status_repo.go`).
  One UID with two versions stays two exact matches, and the same pair in another namespace never resolves to the wrong record.
- A pair without a record keeps its workflow and its offload version, sets its nodes to nil and logs one warning naming the namespace, name, UID and version; the page is still served.
- A repository without the bulk reader still lists its namespace, and the result is narrowed to the page's pairs, so an older implementation does not fabricate nodes.
- A projected page and a page whose field mask excludes `items.status.nodes` hydrate nothing.
- Tests: `TestHydrateOffloadPage`, `TestHydrateOffloadPageReadsNothing`, `TestListWorkflowsHydratesOnlyThePageOffloads`, `Test_offloadPairsCond`, `Test_pageUUIDVersions`, `Test_chunkUUIDVersions`, `Test_nodeOffloadRepo_ListByUIDVersionsWithoutPairs`, `Test_explosiveOffloadNodeStatusRepo_ListByUIDVersions`.
- The Phase 1 harness asserts the property directly: every `list_page` workload reports `only_the_page_offloads_are_decoded` and `no_namespace_wide_offload_list` as passed.
  The 64-node case reports `7 offload rows were decoded, want 7 for the pages served` and `0 namespace-wide offload reads`.

Measured at a fixed page size of 10, 100 workflows, compared with the pre-Phase 2 reference:

| Case | Store page calls | Offload list calls | Offload rows decoded | Response bytes |
| --- | ---: | ---: | ---: | ---: |
| First page, no offloads, all fields | 2 → 1 | 1 → 0 | 0 → 0 | 43,398 → 43,398 |
| First page, 16-node offloads | 2 → 1 | 1 → 1 | 3 → 1 | 45,390 → 45,390 |
| Deep page, 16-node offloads | 2 → 1 | 1 → 2 | 20 → 2 | 47,336 → 47,336 |
| First page, 64-node offloads | 2 → 1 | 1 → 1 | 3 → 1 | 57,079 → 57,079 |
| Deep page, 64-node offloads | 2 → 1 | 1 → 2 | 20 → 2 | 70,742 → 70,742 |

The deep rows fall because the older read decoded every offloaded record of the namespace, while the page now decodes only its own versions.
The extra list call on a deep page is the per-namespace exact-pair request; it costs less than the rows it replaces.

**Limits:** the harness uses an in-memory offload repository, so this measures node decoding and selection, not the SQL round trip.
The MySQL and PostgreSQL query paths are not run against a live database here; only the statement builder is covered by unit tests.
Chunk size and missing-row behaviour are unit tested, not exercised against a production table.

## 2.2 Expand compact projections and improve pagination

**Acceptance:** projected results match the full path for the same filters and permissions; a summary page decodes no workflow JSON and hydrates no nodes; equal and missing start times, concurrent inserts, invalid cursors, archive boundaries and exact totals are covered; behaviour on a changed sort key is documented.

- Unsupported list fields fall back to the full row, so the projection never silently drops data (`TestListWorkflowsUnsupportedFieldsUseFullRows`, `TestCompactListFieldsSupported`).
  `TestListWorkflowsProjectionPreservesTotals`, `TestListWorkflowsArchivePageProjectsLiveRows` and `TestListWorkflowsProjectsSupportedFields` compare projected pages against the full path.
- `server/workflow/store/projection_test.go` proves a projection decodes no workflow JSON and reads no node status, and that projections and full rows agree.
- The fork's run-view endpoint returns a versioned, filter-bound cursor over `startedat, uid`, with missing start times sorting after started runs (`server/workflow/run_view.go`, [run-view pagination](run-view-pagination.md)).
  `TestRunViewContinuesFromOpaqueFilterBoundCursor` and `TestRunViewRejectsInvalidAndCrossFilterCursors` cover the cursor contract, and `TestListRunViewPageOrdersTiesAndMissingTimes`, `TestListRunViewPageNeverDecodesWorkflowJSON` and `TestListRunViewPageFollowsInsertsAndMovingSortKeys` cover ordering, inserts and moving keys.
- Counting is separate: a page without `remainingItemCount` reads one row beyond the page, and an archive continuation is probed with a zero-row query instead of a count (`TestListWorkflowsPagesWithoutCounts`, `TestListWorkflowsArchivePageWithoutCounts`, `TestListWorkflowsFullLivePageProbesTheArchiveForContinuation`).
  Exact totals are still produced when requested (`TestListWorkflowsRemainingCountKeepsExactTotals`, `TestListWorkflowsDeepFilteredTotalsAreExact`, `TestListWorkflowsBoundaryContinuationRespectsSelectors`).
- The measurement confirms the live store is read once per page instead of twice in every smoke `list_page` case (2 → 1 store call) with byte-identical responses, and that a summary page makes no offload read.

**Limits:** the opaque cursor is a fork extension only; upstream `continue` semantics and totals are unchanged, as the equal response bytes and the total tests show.
Archive integration is exercised against the in-memory archive, not a MySQL or PostgreSQL archive database.

## 2.3 Bound Job conflict lookup costs

**Acceptance:** paginated Kubernetes reads, empty-phase runs preserved, `reject` stops at the first conflicting page, warning text bounded, `replace` reads every eligible page, and long histories compared with the Phase 1 baseline.

- The scan pages at 500 runs with the API server's continue token, keeps runs with no phase, and treats a repeated continue token as a failed list ([job concurrency](job-concurrency.md#conflict-reads-and-long-histories)).
  `reject` stops at the first page holding a conflict and names at most 10 runs; the `replace` warning is cut at 1,024 bytes on a rune boundary.
- Tests: `server/workflow/job_concurrency_test.go` and `server/workflow/job_concurrency_phase2_test.go`, including `TestJobConflictHistoryCost`, which fails on a correctness violation rather than a timing.
- Smoke measurement of a 1,000-run history: `reject` reads 1 page, 500 rows and 2.18 MB in 4.33 ms p50, against 1 page, 1,000 rows and 4.36 MB in 8.40 ms for the single-response read.
  `replace` reads 2 pages, the same 1,000 rows and the same bytes in 7.18 ms against 6.97 ms.
- The committed [full report](../hack/phase2-jobs/results/job-conflict-cost.json) measures a 10,000-run history with the same `server/workflow/job_concurrency.go` digest as the tested commit (`sha256:d3919d28…`), so the reference and the code agree even though the report's tree was dirty.
  At 10,000 runs, paged `reject` reads 5% of the rows and bytes (1 page, 500 rows, 2.2 MiB) with a p50 of 4.9 ms against 83.1 ms; paged `replace` reads 20 pages and the same 10,000 rows with a p50 of 100.1 ms against 77.1 ms.

**Limits:** the harness uses the in-process fake clientset, so row, page and request counts are real but bytes are JSON sizes and latencies are not an API server's.
`replace` is measured as its lookup only; the stops it makes afterwards are unchanged.
The 1,000-run differences lie inside the run variance described in the report.

## 2.4 Explain scheduling and measure contention

**Acceptance:** fixtures yield the correct explanation without disclosing other pools; contention keeps one active claim per worker and the pool limit; before/after measurements accompany any locking change; metric labels stay free of workflow, credential and worker identifiers.

- The broker reports pool-scoped counters, queue age and effective capacity in `GET /v1/admin/fleet`, and one bounded reason per queued job ([runner scheduling](runner-scheduling.md)).
  Reasons come from a fixed set, and the persisted `blockedReason` stays visible beside `retryAt`.
- Tests: `TestJobSchedulingReason`, `TestEffectiveCapacity`, `TestQueueAgeSeconds`, `TestSchedulingDiagnosticsShape`, `TestSchedulingKMSLatencyIsMeasured` and `TestPostgresSchedulingContentionKeepsUniquenessAndCap`, which asserts one live lease per worker and the pool limit with two replicas and more workers than slots.
  The disposable-database suite passed, so that case ran rather than skipped.
- The Phase 1 smoke run asserts the same invariants through `no_job_claimed_twice`, `no_worker_held_two_live_leases` and `a_claim_used_one_attempt`; its five broker workloads and 21 checks passed.
- The fleet page is covered by `ui/src/runners/runner-fleet.test.tsx` (in the 508 passing UI tests) and by `ui/e2e/mock/runner-fleet.spec.ts` (in the passing browser suite), including a broker reason outside the fixed set being replaced by a general wait rather than echoed.
- No locking change shipped, so there is no before/after lock comparison to publish.
  The claim path still unwraps data keys before taking the pool advisory lock.

**Limits:** the counters are per replica and in memory.
The contention test runs against one disposable PostgreSQL on 2 CPUs, not a production pool.

## 2.5 Record administrative decisions and attempt history

**Acceptance:** reconstruct enrollment, drain/resume, revocation, credential changes, key rotation and retry history; rollback creates no false successes; bounded retention, authorization, redaction and export are tested; no credential values, raw headers, device codes or request bodies are persisted.

- Events and attempts are stored per pool in PostgreSQL, read with `audit:read`, retained for `BROKER_AUDIT_RETENTION_DAYS` (default 30) and pruned in bounded batches ([audit events](runner-audit.md)).
  Successful mutations commit with their event; denials are recorded separately; a failed or partial rekey is never recorded as a success.
- Intermediate outputs are still deleted on reclaim, so attempt metadata outlives the job without retaining its outputs.
- Tests: `TestPostgresAuditHistory` reconstructs enrollment, drain, resume, revoke, credential changes, rekey and refusal history, checks bounded retention independently of job pruning, and checks that a pool exports only its own records.
  `TestSanitizeAuditFields` and `TestAdminAuditNeedsScope` cover redaction and authorization, and `TestAdminAuditRoutes` covers paging and filters.
  `TestPostgresCredentialRetryIsolatesBlockedJob` and the other credential-retry cases check that a delayed job spends no attempt and that a retry appears as a new attempt.
- `docs/environment-variables.md` documents `BROKER_AUDIT_RETENTION_DAYS`; the migration and rollback are additive and documented in the guide.

**Limits:** the events are not tamper-evident, and nothing is backfilled for decisions made before the upgrade.
Export is the admin API and the CLI, not a shipping pipeline.
The retention boundary uses the broker's clock, so replica skew shifts it.

## 2.6 Publish deployment profiles and component diagnostics

**Acceptance:** evaluation, standard and restricted examples with documented limits, registries, signatures, runtime and mounts, network policy, TLS, quotas, backups and upgrades; independent health for cache sync, archive, broker database and credential provider; an optional reporting failure does not disable live workflow access; multi-replica support stays provisional.

- `deploy/runner-broker/profiles/` and `deploy/runners/profiles/` hold the three profiles; [deployment profiles](runner-profiles.md) and [deployment](deployment.md) document ceilings, registries, TLS, quotas, backups, upgrade and rollback.
  `TestDeploymentProfileRunnerPolicies`, `TestDeploymentProfileBrokerManifests` and `TestDeploymentProfilesGetStricter` parse every manifest, check the security context, TLS, probes, quotas and policy ceilings, and check that the liveness probe stays a listener check so a database or KMS outage cannot restart the broker.
  They pass in the `./runner` package run above.
- Component health is reported independently per component with `ok`, `disabled`, `unknown` and `failed` ([component health](component-health.md)).
  `TestComponentHealthDoesNotBlockLiveWorkflowAccess`, `TestComponentHealthKeepsStatesIndependent`, `TestComponentHealthBoundsSlowAndPanickingProbes`, `TestComponentHealthSanitizesReasons` and the broker `TestComponentHealth*` cases pass, and `TestPostgresComponentHealth` confirms the broker report on a disposable database.
  `TestComponentHealthExtensionRequiresAuthentication` and `TestComponentHealthEndpointAlwaysReports` cover the server route.
- Multi-replica support is labelled provisional in the profiles and the guides, pending the Phase 4 recovery tests.

**Limits:** the profiles are validated structurally, not applied to a cluster.
The network policy namespaces, image references and Secret names are examples.
No sandbox runtime, quota driver or TLS certificate was exercised.

## Baseline comparison

The comparison is the tested commit against the committed smoke reference at `26e4367`, the pre-Phase 2 baseline; both were measured on the same machine with the same images, seed, fixtures and container limits.
The comparator exits 0 because it only fails with `--strict`; it flagged 10 metrics.

Structural, expected changes:

- `store_calls` 2 → 1 on every `list_page` workload: a page without a requested total no longer counts its scope.
- `offload_list_calls` 1 → 0 on a page with no offloaded workflow and 1 → 2 on the deep offload pages, with decoded rows falling 90–95%: exact pairs are fetched per namespace instead of listing the namespace.
- Broker `sql_statements` per claim grew from 16 to 19 and from 33.3 to 37.0, while `lock_acquisitions` is unchanged.
  Attempt recording adds at least one insert per claim; attribute the remainder in review before treating the growth as a cost.

Advisory flags to re-measure before drawing a conclusion:

- p95 latency on two small `list_page` cases (1.28 → 2.62 ms and 0.76 → 1.22 ms) and on both broker claim cases (4.6 → 8.0 ms and 64.4 → 122.2 ms).
  The reference documentation already notes that a shared machine overstates these small cases and that a flagged measurement must be repeated on an idle machine.
- `advisory_lock_ms` per claim grew 36–115% in the same two claim cases, alongside the added statements inside the claim transaction.
  This is the measurement to repeat for 2.4; it is not evidence of a lock change, because none was made.

## Remaining rollout checks

- Run `bash hack/phase2-check.sh compatibility` at the release revision, covering the repository-wide Go suite, `make test-hack`, `./persist/sqldb/...` and the disposable-database broker suite.
- Re-run the full Phase 1 profile at the release revision on an idle ARM64 machine and compare it with `--strict`; treat the smoke flags above as open until then.
- Repeat the database tests against your deployment’s database versions and production-scale fixtures.
- Canary one namespace or pool: compare queue age, lock wait, SQL statements per claim, error rate and database load with the baseline before scaling.
- Apply each profile to a disposable cluster and check probes, network policy, TLS, quota and a claim/result cycle; keep the HA claim provisional until the Phase 4 tests pass.
- Run the audit migration and the 30-day pruning on a copy of a production database, then rehearse the documented rollback.
- Confirm in CI that the browser suite runs against the HTTPS dev server the wrapper now starts, so the mock suite keeps a secure browser context.
