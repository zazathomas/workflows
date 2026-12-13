# Runner recovery drill

Use this drill to rehearse the Phase 4 recovery objectives for the standalone runner broker and the Runner Fleet handlers.
The script starts disposable infrastructure, runs the real handlers and brokers, and fails when a measurement exceeds an agreed budget.
The results here are lab evidence, not production sign-off.

## Objectives

| Objective | Budget | Failure condition |
| --- | --- | --- |
| Failover from the first broker replica stopping to a persisted claim and result | 60 seconds | No surviving replica serves an acknowledged write through a signed claim and result |
| Runner Fleet failover and replica restart | 60 seconds | A handler cannot serve fresh broker data, or a restarted replica does not return to service |
| Database reconnect after a held outage | 30 seconds | The broker needs a restart or does not recover within the budget |
| Backup restore from restore start to a persisted claim and result | 300 seconds | The restored rows differ from the snapshot, or the restored broker cannot complete a signed claim and result |
| Acknowledged writes lost | 0 | A write acknowledged before the disruption is missing or unusable afterwards |

An acknowledged write means the broker returned success for a submission, mutation or result.
A status page or a cached fleet snapshot does not count as service.
The drill reads the persisted row, claims the job with a signed worker through a replica, records its result, and checks the database.

## Lab topology

- One PostgreSQL 17.4 container with a temporary data directory, on a private Docker network with no published ports.
- A non-superuser database owner for the broker and tests, so a database connection limit really refuses the broker's new connections while a separate superuser control session holds and releases the outage.
- A random marker row that both the broker and control connections must find before any fault injection, proving both point at the disposable database.
- Recovery tests that compile only with the `recoverydrill` build tag, which the script sets; an ordinary `BROKER_TEST_DATABASE_URL` run never injects faults.
- Two independent `runner/broker` server instances, each with its own database connection pool and the same namespace, pool and credential keyring.
- Two `server/runnerfleet` handlers, each configured against one of the brokers.
- Simulated caller authorization through the handlers' real namespace-scoped `SelfSubjectAccessReview` path.
- The repository's digest-pinned Go builder image for all compilation and test execution.
- Unique container, network and volume names per run, removed on exit unless `PHASE4_RECOVERY_KEEP=1` is set.

The broker instances and handlers run in the test process.
They execute the real HTTP handler, store, lease, audit and credential code against real PostgreSQL, but they are not separate operating-system processes or cluster nodes.

## Rehearsed cases

1. Two replicas call the schema migration at the same time; the advisory lock makes one wait for the other instead of racing the schema.
2. One replica acknowledges a submission and then stops; the surviving replica serves that row, hands it to a signed worker and persists the result before the failover clock stops.
3. A replica restarts with fresh database connections; a signed heartbeat renews the in-flight lease and the persisted result stops the restart clock.
4. The database refuses new connections and its backends are terminated; the broker fails cleanly, reconnects without a restart and still returns the acknowledged data. The test restores the connection limit even on failure.
5. A manual-retry job loses its lease; the uncertain outcome is visible, an authorized retry is required, the old worker's result is fenced and a second worker receives the next attempt.
6. The admin token file is reloaded; the old token is rejected, the new token works and a viewer still cannot mutate.
7. The credential keyring rotates online; rows are rekeyed under the new key and a broker holding only the retired key cannot decrypt them.
8. A worker is revoked and its retained identity is deleted; finished work leaves under the configured retention.
9. A real `pg_dump` is taken into its own volume and restored into a clean database; the restored rows, result, attempt history and audit events match the snapshot digest.
10. The restored broker lets a real signed worker claim the queued job and persists its result before the restore clock stops.
11. The restored credential opens with the authorized per-run key and fails with a different per-run key that has the same key identifier.

## Measured results

Measured from `sh hack/phase4-recovery.sh` in the remediation working tree based on `664dfb51871a87387292892dbf1b680068bcafa6`, not the unmodified commit.
The script writes `dist/phase4/recovery.json` and CI retains it as `phase4-recovery`.
The report records the Git revision and tree state, source and harness digests, pinned Go and PostgreSQL images, platform, start and finish times, and measurements.
The Go test binaries ran as Linux arm64 containers with PostgreSQL 17.4 and the repository's pinned Go image.
Times vary with the host; the budgets do not.

| Measurement | Result |
| --- | ---: |
| Concurrent migration | 0.039 s |
| Broker failover through a persisted claim and result | 0.010 s |
| Replica restart through a persisted claim and result | 0.011 s |
| In-flight attempt accepted after the restart | 1 heartbeat and result |
| Database outage held before recovery | 1.014 s |
| Database reconnect | 0.005 s |
| Admin token reload | 0.001 s |
| Credential key rotation | 0.002 s |
| Runner Fleet failover | 0.003 s |
| Runner Fleet offline detection | 0.000 s |
| Runner Fleet restart | 0.008 s |
| Backup size | 27,999 bytes |
| Restore start to persisted claim and result | 4 s |
| Acknowledged writes lost | 0 |

The drill also recorded one fenced stale lease, one visible uncertain outcome, one successful revocation and cleanup, two handlers and two brokers.
The drill checks three acknowledged result IDs after reconnect and two acknowledged submissions after fleet restart.
It rejects missing counts or mismatches and calculates missing writes from the five observations. It does not measure writes after the snapshot.

## Backup and key separation

The database dump goes to a volume that only the `pg_dump` and `pg_restore` containers mount.
Credential keyrings and the drill state file go to a different volume that the restore verifier mounts without the dump.
The dump contains encrypted credential rows and no key material.
Each run generates fresh key material, records it only on the key volume, and writes a second key with the same identifier for the negative check.
A database backup alone therefore cannot reveal a credential, and the restored rows open only with the authorized keyring.

The verifier hashes deterministic, full-column JSON rows for jobs, credentials, attempts, audit events, workers, tokens, worker proofs, issuer nonces, outputs and log chunks.
All ten tables must have fixtures. The verifier checks a rotated and a revoked identity, a consumed nonce, an approved retry, an unapproved hold, a delayed job, the retained log and artifact bytes.
It compares that digest with the digest recorded before the dump, so a partial restore fails even when the row counts match.
It also checks that the completed job's result is present, the queued job is still queued before the claim and the ciphertext does not contain the plaintext value.

## Run the drill

```bash
sh hack/phase4-recovery.sh
```

The script needs Docker and fails rather than skipping a required case.
Server and runner pull requests run this lane alongside the pair tests; schedules and manual dispatch still run it.
It refuses to use an operator-supplied database; it always creates its own temporary PostgreSQL container.
Set `PHASE4_RECOVERY_KEEP=1` to keep the containers, volumes and logs for inspection.
Remove them by hand afterwards.

The recovery test files are guarded by the `recoverydrill` build tag, which the script adds to the pinned Go build.
Without that tag, the broker and fleet packages keep their ordinary tests and never perform fault injection.
Optional overrides exist for slower machines: `PHASE4_RECOVERY_BUILD_LIMIT`, `PHASE4_RECOVERY_SUITE_LIMIT`, `PHASE4_RECOVERY_TEST_LIMIT`, `PHASE4_RECOVERY_READY_LIMIT` and `PHASE4_RECOVERY_GO_JOBS`.
The Go module and build caches use the same named volumes as the other repository checks.

## Rehearsed runbook for a real installation

1. Agree the recovery time and recovery point objectives with operations before testing.
2. Verify the PostgreSQL backup, the separate credential-key backup and the restore procedure in a disposable namespace.
3. Run two broker replicas on one PostgreSQL database, with the same keyring or KMS, the same scoped token file, `BROKER_CONCURRENCY` and `BROKER_INTEREST_SECONDS` on every replica.
4. Submit a known remote step and record the broker's acknowledgement and its persisted row.
5. Stop one broker replica and keep its database connections open no longer than the process takes to exit.
6. Through the surviving replica or its Runner Fleet handler, read the acknowledged job, claim it and record a result.
7. Submit a new remote step through the surviving replica and confirm its result.
8. Restart the stopped replica with fresh database connections and confirm it serves the same acknowledged data.
9. Restore the dump into a clean database, start a broker with the authorized keyring only, and confirm the credential opens and a signed claim/result cycle persists.
10. Confirm the same restored snapshot fails to decrypt with any other key, then drain workers, revoke the test identities and remove the disposable resources.

Never broaden authorization, disable TLS or reuse an unverified image to recover service.
Do not restore a database backup with a different credential key set; the encrypted rows become unreadable.

## Limitations

The [disposable deployment lab](phase4-verification.md#disposable-deployment-lab) complements the in-process drill with real pods, a separate Vault Transit process and synchronous PostgreSQL promotion.
It measures manual recovery on one machine, not automated failover.

The original in-process drill runs the real broker and Runner Fleet code, but not a multi-node cluster, a real Kubernetes API server, a real network partition or a real KMS.
Caller authorization is simulated through the handler's review path, and broker replicas are separate server instances in one process.
PostgreSQL 17.4 is the only database exercised.
The local keyring replaces external KMS envelope encryption.
The measured values come from one disposable lab run; rerun the script on the target host before relying on the numbers.

High availability remains provisional.
Use the result as evidence that the recovery path works under the tested conditions, not as a production guarantee.
