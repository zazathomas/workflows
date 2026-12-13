# Phase 4 verification and rollout checklist

This page indexes [Phase 4 of the assessment](../argo-assessment.md#phase-4--higher-trust-deployments).
Each lane publishes its revision, fixtures, results and limits in the guide linked below; this page names the reproduction entry points and the checks that remain yours as the operator.
The laboratory results below are local evidence, not production sign-off.
Phase 4 starts from the approval checkpoint at `f6a8350`, which preserves the Phase 3 working tree.

## Remediation run

The dirty working tree based on `664dfb51871a87387292892dbf1b680068bcafa6` passed the [restore drill](runner-recovery.md#measured-results) and all [eight peer combinations](runner-version-skew.md) against fork tag `4.1.7` (`3dc589d`).
The separate process drill restored routed service through a signed heartbeat, uploaded artifact, persisted result and fresh fleet read in 0.014607 seconds.
The structured reports are `dist/phase4/recovery.json` and `dist/phase4/pairs.json`. The reports identify the source tree and harness independently; regenerate them on the release commit.
A temporary v2 fixture set retained v1 and passed both test processes. Rewriting a v1 fixture and its baseline together fails the protected-base regression test.

The reference issuer used a local TLS listener, a temporary independent approval manifest and disposable PostgreSQL 17.4.
The broker returned 503 for interrupted and timed-out response transfers, 403 for malformed and oversized complete documents, and queued no rejected work.
The admission saturation test also exercised a signed heartbeat and result while all 32 verification slots were occupied.

| Pre-existing submissions | Serial µs/op | Four-way parallel µs/op |
| ---: | ---: | ---: |
| 100 | 601 | 363 |
| 500 | 587 | 405 |
| 1,000 | 612 | 350 |

These are 500 measured polls per case on Linux ARM64 with four CPUs. Parallel time is elapsed time divided by completed operations, not single-request latency.
The test uses a local issuer and synthetic approved submissions, not 1,000 simultaneous workers or a remote production identity provider.
The container checks passed all eight upstream 4.1.x contracts, the focused Go suites, 46 Python tooling tests and 23 CI and release workflow tests.
Three smoke runs passed 88 correctness checks each and raised two, zero and two advisory timing flags respectively.
The exact flagged workloads differed between runs. Repeat the profiles on the release host before interpreting timing changes.
## Disposable deployment lab

Run this only from a trusted checkout on a dedicated local Docker daemon, never in a shared cluster or against real data.
Kind requires a privileged node, and the temporary tooling container has access to the Docker socket.
Allow at least 8 GiB of Docker memory and 12 GiB of free Docker storage for cold caches.
The driver uses a fresh kubeconfig inside the container, accepts no cluster or database target and publishes no registry images.

```bash
bash hack/phase4-lab.sh --disposable
```

The driver builds the broker and a protocol-only worker from the checkout, runs the following checks, then removes the cluster, temporary credentials, lab images, private network and database.
It retains downloaded base images and named Go caches for reuse.
Use `dist/phase4/lab.json` for the revision, working tree state, platform, image digests, timings and passed checks of that run.
Use a successful exit and check the revision before relying on the file.

| Local check | Pre-commit observation on Linux ARM64 |
| --- | --- |
| Kind 1.34.0 | Evaluation, standard and restricted broker deployments passed TLS and scoped health checks. The standard profile's in-cluster Service client completed 3 s after pod deletion. |
| Dedicated pool | Both broker pods verified the issuer independently. An unapproved payload returned 403; an offline issuer returned 503 and left the queue empty. |
| External Vault Transit 1.20.4 | A paused provider returned 503 on a credential write. The encrypted row retained its original version. The recovered provider accepted the write. |
| Signed worker | A pod without a mounted Kubernetes token enrolled, claimed the approved job, verified synthetic credential delivery, sent a heartbeat and recorded success. It never executes the requested container. |
| PostgreSQL 17.4 | A synchronous standby applied 100,001 jobs and 100,001 attempts. After fencing the primary, manual promotion and a write through the existing Service DNS took 3 s. |
| Backup restore | A streamed logical dump restored into an empty database in 3 s including count and digest comparisons for jobs, attempts and encrypted credential rows. Both original brokers returned the acknowledged result without a restart. |

The namespace and cluster guards on the inner scripts are mandatory. Do not invoke those scripts separately.
The approval plan is synthetic and prepared before broker requests; it does not connect to an operator's trusted system of record.
The lab uses a single Kind node, an in-memory development Vault with TLS, and isolated non-TLS PostgreSQL traffic inside the lab.
It does not establish production key custody, CNI enforcement, automatic election, multi-zone availability, or a recovery objective on production data.
The 100,000 additional history rows represent count, not the distribution or size of a real archive.
For deployment approval, repeat the runbook with verified release images on the target topology and have a separate operator review the results.

## Lanes and their evidence

| Lane | Question it answers | Source of measurements | What your acceptance additionally needs |
| --- | --- | --- | --- |
| 4.1 Workload identity | Does an external issuer verify short-lived, scope- and request-bound assertions, and does the documented legacy mode still work? | [runner identity](runner-identity.md) | Rotation, expiry, wrong audience or pool, replay, issuer outage and rollback recorded on a dedicated pilot pool, with no Kubernetes credentials on workers. |
| 4.2 Recovery | Do two fleet handlers and two brokers survive failover, database loss and restore without losing acknowledged writes or hiding uncertain outcomes? | [runner recovery](runner-recovery.md) | The drill stays within the agreed lab targets below on your topology, and an operator who did not write the change rehearses the runbook. |
| 4.3 Integration points | Where does the server join upstream behavior, and does extracted policy keep the same semantics? | [workflow fork hooks](workflow-fork-hooks.md) | The inventory names every call site and review shows no semantic change outside the extracted interface. |
| 4.3 Fork contract fixtures | Do the seven fork surfaces keep their current v1 wire behavior? | [fork contracts](fork-contracts.md) | Versioned fixtures pin the current v1 wire behavior of parameter options, Run Actions, Run View, fleet, broker admin, plugin and worker protocols, and CI fails on an incompatible change unless a deliberate transition is recorded. |
| 4.3 Version skew | Which server/broker and broker/runner pairs are supported, and in what upgrade order? | [runner version skew](runner-version-skew.md) | The published current/previous combinations and upgrade order match the pair run, and the upstream compatibility lane is unchanged. |

A lane result is lab evidence, not production approval.
Acceptance also needs the canary checks below on your own cluster, your own database version and your own key custody.
Record any case that skipped, and why, beside the lane result rather than treating the lane as passed.

## Pre-change baseline

Record the starting point of each lane before you change it, so the lane has a comparison rather than a memory.

| Area | Baseline at `f6a8350` |
| --- | --- |
| Identity | The broker trusts the identity the plugin forwards; no external issuer verifies it. See [the runner threat model](runner-threat-model.md). |
| Availability | Broker tests already run two replicas against one disposable database for scheduling contention, but no drill covers failover during acknowledged writes. Multi-replica support stays provisional; see [2.6](phase2-verification.md#26-publish-deployment-profiles-and-component-diagnostics). |
| Recovery | Migration and key-rotation cases run against disposable databases in the broker suite; no restore or fleet-outage drill exists. See [Phase 2](phase2-verification.md#what-was-run). |
| Fork contracts | Only the upstream API contract is pinned; the fork surfaces have no versioned fixtures and no peer pair run. |
| Version skew | No server/broker or broker/runner pair matrix is published. |

If a lane changes `server/workflow`, `runner/broker`, `persist/sqldb`, `workflow/hydrator` or `workflow/packer`, re-run the Phase 1 smoke profile against the committed Phase 2 reference before you trust the lane's timings.
See [the performance baseline](phase1-baseline.md) for that harness.

## Reproduce the drills

| Command | Scope |
| --- | --- |
| `sh hack/phase4-recovery.sh` | Runs the recovery drill with two fleet handlers, two brokers and disposable PostgreSQL. |
| `sh hack/phase4-pairs.sh` | Runs the current and previous peer combinations over peer operations for the server/broker and broker/runner pairs. |

Both scripts use disposable containers, a private Docker network and no cluster credentials. The deployment lab above separately creates a real disposable Kubernetes cluster.
The lane guides document their arguments, reports and supported overrides.

## Container gates

Every Phase 4 change passes the repository's existing gates inside the pinned containers.

| Command | What it covers |
| --- | --- |
| `sh hack/phase2-check.sh compatibility` | Builds the UI bundle, runs `make compatibility` and `make test-hack`, then the persistence tests and the disposable-database broker suite. |
| `make fork-contract` in the Go container | Every supported fork version, including the extension wire examples and trusted Git base comparison when supplied. |
| `go test ./persist/sqldb/...` in the Go container | Archive, offload and hydrator persistence, including any additive Phase 4 migration. |
| `bash hack/test-broker-postgres.sh` | Every disposable-PostgreSQL broker case; confirm required cases ran instead of skipping. |
| `sh hack/phase2-check.sh ui` | UI unit tests, ESLint and both TypeScript projects. |
| `sh hack/phase2-check.sh e2e` | The mock-backed browser suite over HTTPS. |
| `make lint` | UI lint and type checks, if you did not use the wrapper. |

A gate that cannot run, or that runs with a skipped required case, is an open item in the lane result.

## Upstream checks stay separate

`make upstream-contract` and `make compatibility` prove the upstream Argo Workflows API contract for every release in the [compatibility matrix](compatibility.md).
They stay independent of the fork fixtures and pairs: do not add fork-specific cases to the upstream lane, and do not read an upstream pass as a fork pair pass.
Run the upstream lanes at the revision you intend to release, as [the release process](release.md) requires, and run `sh hack/phase4-pairs.sh` beside them.

## Agreed lab-only targets

These targets are agreed for this lab only; they are not production service levels and carry no external sign-off.

| Objective | Target | Scope |
| --- | --- | --- |
| Broker failover | Service returns within 60 seconds | Two fleet handlers, two brokers, one disposable database. |
| Acknowledged-write loss | Zero | Writes the broker acknowledged before the fault must survive it; writes without acknowledgement may be retried and are recorded as uncertain. |
| Backup restore | Service available within 5 minutes | Restored from the last backup snapshot; writes made after that snapshot are outside the target. |
| Restored records | Protected records stay unreadable without an authorized key | A restore may succeed without key material, but records encrypted under the broker key must not decrypt without it. |

A drill that misses a target is a result to publish, not a target to revise afterwards.

## Release and canary checks

1. Record the tested revision, image digests, database version, fixtures and seeds for every lane you rely on.
2. Confirm the pair run covers both supported directions and matches the upgrade order you publish.
3. Confirm the upstream contract lane passed at the same revision, independently of the fork work.
4. Canary one namespace or one pool with the issuer enabled and the documented legacy mode available as rollback.
5. Compare queue age, claim latency, lease errors, rejected or expired assertions, uncertain outcomes and database load with the pre-change baseline before scaling out.
6. Rehearse the documented rollback, including the additive migration rollback.

## Rollback triggers

- Assertion rejection or issuer latency that blocks claims beyond the budget recorded in the lane guide.
- An acknowledged write that does not survive failover, or an uncertain outcome the fleet reports as success.
- A peer pair that fails a supported operation, or an upgrade order the pair run does not support.
- A restored protected record that decrypts without an authorized key, or one that stays unreadable with the authorized key.
- Queue growth that does not drain, or lease errors that outlive the failover window.

Roll back to the last verified images and the documented legacy mode, never a broader access path and never an unverified image.
Revert a migration only through its documented additive rollback.

## Remaining checks

- Repeat both drills on an idle machine with your deployment's PostgreSQL version before publishing numbers.
- Apply the identity and recovery configurations to a disposable cluster and rehearse the runbook with an operator.
- Test key custody and revocation with your own secret store: a restore without the authorized key must not expose protected records.
- Keep multi-replica support provisional after a passing lab drill; a production HA claim needs your own cluster run.
