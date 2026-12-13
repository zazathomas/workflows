# Phase 4 verification and rollout checklist

This page is the index for [Phase 4 of the assessment](../argo-assessment.md#phase-4--higher-trust-deployments).
It names the lane that produces each measurement, the command that reproduces it, and the checks you complete before you accept the result in production.
It records no measurement of its own: each lane publishes its revision, fixtures, results and limits in the linked guide, and this page never predicts an outcome.
Copy a lane's result here only from the guide that measured it.

Start from the approval checkpoint, which preserves the Phase 3 working tree at `f6a8350` with no Phase 4 change applied.
Run every command from the repository root inside the containers described in [local development](running-locally.md).
Do not install toolchains on the host and do not hand-edit generated clients, protobufs, schemas or generated documentation.

## Lanes and their evidence

| Lane | Question it answers | Source of measurements | What production acceptance additionally needs |
| --- | --- | --- | --- |
| 4.1 Workload identity | Does an external issuer verify short-lived, scope- and request-bound assertions, and does the documented legacy mode still work? | [runner identity](runner-identity.md) | Rotation, expiry, wrong audience or pool, replay, issuer outage and rollback recorded on a dedicated pilot pool, no Kubernetes credentials on workers. |
| 4.2 Recovery | Do two fleet handlers and two brokers survive failover, database loss and restore without losing acknowledged writes or hiding uncertain outcomes? | [runner recovery](runner-recovery.md) | The measured drill stays within the agreed lab targets below, the runbook has been rehearsed by an operator who did not write it, and backups are unreadable without the authorized keys. |
| 4.3 Integration points | Where does the server join upstream behavior, and does extracted policy keep the same semantics? | [workflow fork hooks](workflow-fork-hooks.md) | The inventory names every call site and the review shows no semantic change outside the extracted interface. |
| 4.3 Fork contract fixtures | Do the seven fork surfaces stay compatible across a version pair? | [fork contracts](fork-contracts.md) | Versioned fixtures exist for parameter options, Run Actions, Run View, fleet, broker admin, plugin and worker protocols, and CI fails on an incompatible change unless a deliberate transition is recorded. |
| 4.3 Version skew | Which server/broker and broker/runner pairs are supported, and in what upgrade order? | [runner version skew](runner-version-skew.md) | The published current/previous combinations and upgrade order match the pair run, and the upstream compatibility lane is unchanged. |

A lane result is lab evidence, not production approval.
Acceptance also needs the canary checks below on your own cluster, your own database version and your own key custody.
Record any case that skipped, and why, beside the lane result rather than treating the lane as passed.

## Pre-change baseline

Measure or record the starting point of each lane before you change it, so the lane has a comparison rather than a memory.

| Area | Baseline at `f6a8350` |
| --- | --- |
| Identity | Workers act on identity the plugin forwards, with no external issuer and no legacy-mode switch to document; see [the runner threat model](runner-threat-model.md). |
| Availability | Multi-replica broker support is labelled provisional pending the Phase 4 drills; see [2.6](phase2-verification.md#26-publish-deployment-profiles-and-component-diagnostics). |
| Recovery | Recovery evidence covers a single broker against one disposable database; see the broker suite in [Phase 2](phase2-verification.md#what-was-run). |
| Fork contracts | Only the upstream API contract is pinned; the fork's own surfaces have no versioned fixtures or pair tests. |
| Version skew | No server/broker or broker/runner pair matrix is published. |

If a lane changes `server/workflow`, `runner/broker`, `persist/sqldb`, `workflow/hydrator` or `workflow/packer`, re-run the Phase 1 smoke profile and compare it with the committed Phase 2 reference before you trust the lane's timings.
Use the commands and container limits in [the performance baseline](phase1-baseline.md).

## Reproduce the drills

Both drills use disposable PostgreSQL, disposable containers and a private Docker network, and they clean up after themselves.
They read no cluster credentials.

| Command | Scope |
| --- | --- |
| `sh hack/phase4-recovery.sh` | Starts two fleet handlers and two brokers against one disposable database, drives acknowledged writes through a failover and a restore, and reports the measured failover and restore times with the write accounting for each. |
| `sh hack/phase4-pairs.sh` | Runs the versioned fork fixtures against the current and previous server/broker and broker/runner pairs, and reports each pair and surface as pass or fail. |

Run both from the repository root with Docker available.
Keep the output directory under `dist/` so you can attach the reports to the change.
The scripts print their pinned images and limits; override them only for a deliberate upgrade, as [the baseline harness](phase1-baseline.md) does.

## Container gates

Every Phase 4 change passes the same gates as the rest of the repository, inside the pinned containers.
The [Phase 2 check wrapper](../hack/phase2-check.sh) provides the modes.

| Command | What it covers |
| --- | --- |
| `sh hack/phase2-check.sh compatibility` | Builds the UI bundle, runs `make compatibility` and `make test-hack`, then the persistence tests and the disposable-database broker suite. |
| `go test ./persist/sqldb/...` in the Go container | Archive, offload and hydrator persistence, including any additive Phase 4 migration. |
| `bash hack/test-broker-postgres.sh` | Every disposable-PostgreSQL broker case; confirm required cases ran instead of skipping. |
| `sh hack/phase2-check.sh ui` | UI unit tests, ESLint and both TypeScript projects. |
| `sh hack/phase2-check.sh e2e` | The mock-backed browser suite over HTTPS. |
| `make lint` | UI lint and type checks, if you did not use the wrapper. |

A gate that cannot run, or that runs with a skipped required case, is an open item in the lane result.
Never record a gate you did not run.

## Upstream checks stay separate

`make upstream-contract` and `make compatibility` prove the upstream Argo Workflows API contract for every release in the [compatibility matrix](compatibility.md).
They stay independent of the fork fixtures and pairs: do not add fork-specific cases to the upstream lane, and do not read an upstream pass as a fork pair pass.
Run the upstream lanes at the revision you intend to release, exactly as [the release process](release.md) requires, and run `sh hack/phase4-pairs.sh` beside them.

## Agreed lab-only targets

These targets were agreed with operations for the lab topology, not for a production service level.
Record the measured value beside each target in the lane result.

| Objective | Target | Scope and limit |
| --- | --- | --- |
| Broker failover | Service returns within 60 seconds | Two fleet handlers, two brokers, one disposable database; measured from the last healthy result write to the first successful claim and result write after failover. |
| Acknowledged-write loss | Zero | A write the broker acknowledged before the fault must survive failover; writes the client never received acknowledgement for may be retried, and the lane result names them as uncertain. |
| Backup restore | Service and data available within 5 minutes | Restored from the last backup snapshot onto empty infrastructure; writes made after that snapshot are outside the target, and the runbook must say so. |
| Key custody | Backups readable only with authorized keys | Restore without the key material must fail, and a restore with an unauthorized key must not decrypt records. |

Failover and restore times are measured, not estimated.
A drill that misses a target is a result to publish, not a reason to adjust the target afterwards.

## Release and canary checks

1. Record the tested commit, image digests, database version, fixtures and seeds for every lane you rely on.
2. Confirm `sh hack/phase4-pairs.sh` covers both supported directions of each pair and names the upgrade order you will publish.
3. Confirm the upstream contract lane passed at the same revision, independently of the fork fixtures.
4. Canary one namespace or one pool with the issuer enabled and the previous mode still documented as rollback.
5. Compare queue age, claim latency, lease errors, revoked or expired assertions, uncertain outcomes and database load with the pre-change baseline before you scale out.
6. Confirm that backups and the credential key or keyring live in separate Secrets, with separate access, before you rely on the restore path.

## Rollback triggers

Roll back on any of these, using the last verified images and the documented legacy mode, never a broader access path and never an unverified image:

- assertion rejection or issuer latency that blocks claims beyond the agreed budget;
- an acknowledged write that does not survive failover, or an uncertain outcome that the fleet reports as success;
- a matched pair that fails a fork fixture, or an upgrade order that the pair run does not support;
- a restore that cannot decrypt records with the authorized key, or that needs unauthorized key access;
- queue growth that does not drain, or lease errors that outlive the failover window.

Revert a migration only through the documented additive rollback, and keep the previous binary supported until the rollback window closes.

## Remaining checks

- Repeat both drills on an idle machine with your deployment's PostgreSQL version before you publish the numbers.
- Apply the identity and recovery configurations to a disposable cluster and rehearse the runbook with an operator.
- Confirm key custody, backup access separation and revocation with your own secret store.
- Keep the multi-replica label provisional in [the profiles](runner-profiles.md) until the recovery lane publishes a passing drill.
- Add each lane's completed revision and result here only after the lane guide records them.
