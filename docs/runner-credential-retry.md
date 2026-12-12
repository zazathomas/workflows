# Credential retry: when a job cannot receive its credentials

A remote step can name [broker credentials](runner-broker.md#manage-credentials) that the broker cannot decrypt at claim time.
The key management service behind `BROKER_CREDENTIAL_KMS` may be down, a key may have left the keyring, or a row may still be sealed under a key the broker no longer holds.
The broker delays only the job that asked for that credential and keeps claiming the jobs behind it.
This guide explains what the broker records, how you recognise and recover a delayed job, and how to roll back.

Applies to broker images that include the `blocked_reason` and `retry_at` columns of `runner_broker_jobs`.
Requires PostgreSQL, as every broker pool does.

## What the broker does

- A claim reads the first eligible job, unwraps its credentials' data keys outside every database transaction, and only then takes the pool lock.
- Under the lock it rechecks that exact job, the worker's eligibility and room, and the credentials' allowlists, and then claims, fails or delays it.
- A request that can never be satisfied fails the job with the reason in the node message, as before: an unknown credential name, an allowlist that excludes the workflow, two credentials that define the same variable, or a broker without a key.
- A credential that cannot be decrypted right now delays the job: no attempt is spent, no lease is taken, and the worker's claim moves on to the next job.
- A database error or a cancelled claim records nothing and leaves the job queued.
- The key management service is called at most `5s` per claim, so a hanging provider delays that job and not the worker's whole request.

A delayed job counts as queued and stays subject to its deadline and to `BROKER_INTEREST_SECONDS`.
A credential nobody repairs therefore ends with the job expiring like any other queued step, with `remote deadline expired` or `Argo stopped polling the remote step` in the node message.

## Retry schedule

The wait grows per job and is bounded.

| Failure | Longest wait |
| --- | --- |
| First failure for the job | 2 seconds |
| Each further failure | 30 seconds |

Each wait is shortened by a jitter fixed by the job ID, down to half the listed value, and is never set later than the job's deadline.
The claim asks the key management service once per failure, so a long outage costs one call per blocked job per wait, not one per worker poll.
Jobs of one workflow that fail together retry at staggered times.

## Recognising a delayed job

The fleet view (`GET /v1/admin/fleet`, the Runner Fleet page, and any reader with `fleet:read`) lists a delayed job as queued with two optional fields.

```json
{
  "state": "queued",
  "blockedReason": "credential provider unavailable",
  "retryAt": "2026-05-01T12:00:02Z"
}
```

| Field | Meaning |
| --- | --- |
| `blockedReason` | One of two fixed reasons: `credential provider unavailable` when the key management service did not return a data key, or `credential key unavailable` when a stored row cannot be opened with the keys the broker holds. |
| `retryAt` | When the broker next tries the job's credentials. It is cleared on the claim that hands the job out. |

The reason is a fixed text: it names no credential, no value and no provider message.
`retryAt` may lie in the past while the broker waits for a worker to ask again; it is the time of the last recorded retry.
The two fields are omitted from jobs that are not delayed, so a reader written before this change still works.

## Recovery

1. Find the cause.
   `credential provider unavailable` points at the service behind `BROKER_CREDENTIAL_KMS`: its availability, the token or credentials the broker uses, or network reachability from the broker.
   `credential key unavailable` points at the broker's keys: a row sealed under a key that is no longer in `BROKER_CREDENTIAL_KEY_FILE`, or a credential written by a replica whose keyring differs from the others.
2. Repair it: restore the service, or add the missing key to the keyring and send each replica `SIGHUP` as described in [Rotate keys and use a KMS](runner-broker.md#rotate-keys-and-use-a-kms).
3. Wait for the next retry.
   The claim that finds the credentials readable hands the job out with its values, clears the two fields and records the job's first attempt.
   You do not need to resubmit the workflow.
4. If the job must not wait, stop Argo's polling (cancel the workflow) or let the deadline pass; maintenance then ends the job without an attempt.

Check `argo-runner-broker credential list --json` for the key each credential is sealed under when the reason is `credential key unavailable`, and run `argo-runner-broker credential rekey` after the keys are fixed to move rows to the current key.
Use the same keyring and the same `BROKER_CREDENTIAL_KMS` on every replica of a pool: a replica that cannot unwrap a key records a delay that every replica honours.

## Migration

Run `argo-runner-broker migrate` with `BROKER_DATABASE_URL` set before you start the new image, as for any upgrade.
The migration is additive and idempotent: it adds two nullable-or-defaulted columns to `runner_broker_jobs` and runs under the same advisory lock as the rest of the schema.

```sql
ALTER TABLE runner_broker_jobs ADD COLUMN IF NOT EXISTS blocked_reason text NOT NULL DEFAULT '';
ALTER TABLE runner_broker_jobs ADD COLUMN IF NOT EXISTS retry_at timestamptz;
```

It rewrites no rows and holds no long lock on a busy table.
Existing jobs read as not delayed.
You can run it more than once and you can start replicas of the new image one at a time.

## Rollback

1. Stop the new broker replicas and start the previous image against the same database.
   No schema change is needed: the previous image ignores the two columns, and every statement it runs names its columns explicitly.
2. Accept the previous behaviour for jobs that were delayed.
   The previous image does not read `retry_at`, so it selects such a job as soon as it is eligible; if its credentials still cannot be decrypted, every claim on that replica fails with `503` until the provider recovers.
   Clear the delay first if you prefer that the jobs fail or expire visibly: `UPDATE runner_broker_jobs SET blocked_reason='', retry_at=NULL WHERE scope='<namespace>/<pool>' AND result IS NULL;`
3. Leave the columns in place.
   Dropping them is not needed for rollback and loses the record of which jobs were waiting; a later upgrade would add them again with every job reading as not delayed.
   If your database policy requires the schema to match the running image exactly, drop them only after every replica runs the previous image: `ALTER TABLE runner_broker_jobs DROP COLUMN retry_at, DROP COLUMN blocked_reason;`

Roll back to a verified image only, and never widen access to the key management service or copy keys onto replicas to recover a delayed job.
A restored database backup keeps the two columns, and a restored job that was delayed resumes on its recorded `retryAt`.
