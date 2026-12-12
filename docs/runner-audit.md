# Audit events and attempt history

The broker records its own administrative decisions and one metadata row per job attempt.
Both live in PostgreSQL, stay inside the pool that produced them, and are read through the broker's admin API with the `audit:read` scope.
This guide explains what is stored, how it is retained, how to export it, and how to upgrade and roll back.

Applies to broker images that create the `runner_broker_events` and `runner_broker_attempts` tables.
Requires PostgreSQL, as every broker pool does.
Configure the broker with [scoped admin tokens](runner-broker.md#scoped-admin-tokens); Kubernetes `managedFields` and pod logs cannot reconstruct these decisions.

## What the broker records

An **event** is one decision: a worker enrollment, a worker lifecycle change, a join-token mint or revocation, a credential write, deletion or rekey, a credential-key reload, or a refused admin request.
Each event stores the timestamp, an operation, an outcome, the identity the broker authenticated, the actor it was told about, the scoped target, a correlation identifier, and a bounded reason or detail.

| Field | Meaning |
| --- | --- |
| `sequence` | Order within the pool; also the paging cursor. |
| `time` | When the broker committed the event. |
| `operation` | One fixed name: `worker.enrol`, `worker.drain`, `worker.resume`, `worker.revoke`, `worker.delete`, `token.mint`, `token.revoke`, `token.list`, `credential.put`, `credential.read`, `credential.delete`, `credential.rekey`, `credential.key.reload`, `fleet.read`, `logs.read`, or `audit.read`. |
| `outcome` | `success`, `denied` or `failed`. |
| `identity` | Who the broker itself authenticated: `broker-admin` for a scoped admin token, `join-token` for enrollment, or `broker` for a process action such as a keyring reload. |
| `actor` | The operator name argo-server or the CLI forwarded in `X-Argo-Actor`, sanitized and capped at 128 bytes. It is attribution, not authentication: the broker never treats it as an identity. |
| `target` | The scoped object: a runner ID, a credential name, or a join-token identifier (a digest, never the token). |
| `correlation` | The bounded identifier forwarded in `X-Argo-Correlation-ID`, or one argo-server or the CLI generated, so a request can be followed across both processes. |
| `reason` | A fixed explanation for a denial or failure, such as `missing scope credentials:write`. |
| `detail` | Bounded success context, such as the credential version and sealing key, or how many credentials a rekey moved. |

An **attempt** is one claim of one job.
It stores the job ID, the attempt number, the worker ID, the start and end times, and the outcome: `running` while it has no end, `Succeeded`, `Failed` or `Error` from the reported result, `abandoned` when the job was retried before that attempt reported, or `expired` when the job ended without a result.
No log output, artifact, request body, submission, parameter, credential name or credential value is stored with an attempt.
Logs remain in their own access-controlled table and are deleted with the job; attempt metadata is independent of both.

The broker never stores credential entries or values, request bodies, raw headers, join tokens, device codes or pod logs in either table.
The `actor`, `correlation`, `target`, `reason` and `detail` columns are trimmed and bounded before the insert, and a value that is not a safe correlation token is dropped whole rather than truncated.
Intermediates are not retained: when a job is reclaimed, the broker still deletes the previous attempt's outputs and log chunks, exactly as before.

## Transactional recording

A successful mutation and the event that records it commit in the same PostgreSQL transaction.
That covers worker drain, resume, revoke and delete, enrollment, join-token mint and revocation, and credential create, replace and delete.
If the event insert fails, the mutation rolls back, so an operator never sees a change that the audit trail does not contain.

A rekey and a keyring reload span several transactions, so their event is written after the work completes: `success` with the number of rows moved or the current key identifier, or `failed` with a fixed reason.
A partial rekey is never recorded as a success.

A denial is recorded separately, before the refusal is answered.
Recording a denial is best effort: if PostgreSQL is unavailable the caller still receives the same `401` or `403`, and the missing record never turns into a success.
A request with no valid admin token learns nothing and is not attributed to a pool; only an authenticated token that lacks a route's scope produces a `denied` event.
A mutation that fails validation or finds no such target records no success.

## Attempt history and retries

The claim transaction inserts the attempt row, and the result transaction closes it.
When a worker loses its lease and the job is claimed again, the open attempt is closed as `abandoned` before the next attempt starts, so a retry is visible as two rows rather than one overwritten count.
An expired job closes its attempt as `expired`.
The job ID stays the key, so a job ID that is pruned and later submitted again keeps one readable history for its current incarnation.

## Configuration and retention

Set `BROKER_AUDIT_RETENTION_DAYS` to the number of days to keep events and attempts.
The default is `30` and the value must be a positive integer; retention cannot be disabled, so an operator cannot accidentally stop keeping it.
Retention is independent of `BROKER_RETENTION_HOURS`, which prunes finished jobs together with their logs and outputs.

Maintenance prunes expired records in bounded batches during the broker's regular maintenance pass, so a large delete never holds a lock over the whole table.
Events are pruned by their commit time and attempts by their start time.
Tune retention with your database retention policy: each mutation adds one event row, and each job claim adds one attempt row.

Use the same configuration on every replica of a pool.
Every replica runs maintenance, so a batch may be deleted by any of them; the age rule gives the same result.

## Authorization

Reading the audit trail needs the `audit:read` scope on the broker's admin API.
Give it to an operator token, not to argo-server: the Runner Fleet page and its [fleet permissions](runner-broker.md#fleet-permissions-on-argo-server) never read audit records, and argo-server proxies no audit route.

```json
[
  {"token": "<random string for argo-server>", "scopes": ["fleet:read", "logs:read", "credentials:read"]},
  {"token": "<a different random string for operators>", "scopes": ["audit:read"]}
]
```

The audit reader is pool-scoped by construction: a broker serves one namespace and pool, and every query filters on that scope.
A token for one pool cannot export another pool's events or attempts, even when several pools share one PostgreSQL database.
Protect the database itself as well: the records name operators, runners and credentials, which is sensitive operational data even though it holds no secret value.

## Export

Set `BROKER_URL` and present a token with `audit:read` through `BROKER_ADMIN_TOKEN_FILE` or `BROKER_ADMIN_TOKEN`.

```bash
argo-runner-broker audit                                   # newest events, default page of 200
argo-runner-broker audit --json                            # the page object, including next
argo-runner-broker audit --operation credential.put        # one operation
argo-runner-broker audit --outcome denied                  # refusals only
argo-runner-broker audit --limit 500 --before 4102         # the next, older page
argo-runner-broker audit --attempts --job <job-id>         # one job's retry history
argo-runner-broker audit --attempts --json --limit 1000    # a bounded attempt export
```

The same data is available from the admin API:

| Request | Returns |
| --- | --- |
| `GET /v1/admin/audit` | Events, newest first. |
| `GET /v1/admin/audit/events` | The same events. |
| `GET /v1/admin/audit/attempts` | Attempts, newest first. |

Both accept `limit` (1 to 1000, default 200), `before` (the `next` value of the previous page), and `operation` and `outcome` for events.
The attempts route also accepts `job`.
A page that is not the last one returns `next`; pass it as `before` for the next, older page.
A `limit` above 1000 is clamped.
Both responses name the `namespace` and `pool` they belong to.

## Migration and upgrade

Run `argo-runner-broker migrate` with `BROKER_DATABASE_URL` set before you start the new image, as for any upgrade.
The migration is additive and idempotent: it creates two tables and their indexes under the same advisory lock as the rest of the schema.

```sql
CREATE TABLE IF NOT EXISTS runner_broker_events (
  seq bigserial PRIMARY KEY, scope text NOT NULL,
  created timestamptz NOT NULL DEFAULT clock_timestamp(),
  operation text NOT NULL, outcome text NOT NULL,
  identity text NOT NULL DEFAULT '', actor text NOT NULL DEFAULT '',
  target text NOT NULL DEFAULT '', correlation text NOT NULL DEFAULT '',
  reason text NOT NULL DEFAULT '', detail text NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS runner_broker_attempts (
  seq bigserial UNIQUE NOT NULL, job text NOT NULL, scope text NOT NULL,
  attempt int NOT NULL, worker text NOT NULL DEFAULT '',
  started timestamptz NOT NULL DEFAULT clock_timestamp(), ended timestamptz,
  outcome text NOT NULL DEFAULT '',
  PRIMARY KEY(job, attempt)
);
```

PostgreSQL takes a short table lock for each new table, and the statements add nothing to an existing job table, so schedule the migration like any other schema change.
Existing jobs read as they did, and attempts begin with the next claim.
A previous image ignores both tables, so you can run replicas of the new and previous images side by side during a rollout.
Upgrade the broker before the operator CLI: an older CLI simply has no `audit` command.

## Rollback

1. Stop the new broker replicas and start the previous image against the same database.
   No schema change is needed: the previous image ignores both tables, and every statement it runs names its columns explicitly.
2. Accept that decisions made while the new image ran are not added to by the previous image.
   The events and attempts already committed stay readable by the new image if you roll forward again.
3. Leave the tables in place.
   Dropping them is not needed for rollback and loses the record of the decisions; a later upgrade would create them empty.
   If your database policy requires the schema to match the running image exactly, drop both only after every replica runs the previous image: `DROP TABLE runner_broker_attempts, runner_broker_events;`
4. Roll back to a verified image only, and never broaden database or broker token access to recover service.

## Limitations

- Events are not tamper-evident: the broker does not sign them and a database administrator can change them.
- The broker does not backfill: decisions made before the upgrade and attempts claimed before it are not reconstructed.
- The broker does not ship events to an external system; export them with the admin API if you need an independent copy.
- A request without a valid admin token is refused before it can be attributed, so it produces no event.
- A job that is rejected before its first claim has no attempt row, because no attempt ran.
- The audit reader returns only what its own pool recorded; use one token per pool to export several pools.
- Maintenance uses the broker's clock, so clock skew between replicas and PostgreSQL shifts the retention boundary.
- A successful mutation now also requires the event insert to succeed; if the audit table is unwritable, that mutation answers `503` rather than committing unrecorded.
