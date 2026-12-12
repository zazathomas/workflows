# Explain runner scheduling and contention

The broker still serializes capacity checks and successful allocation under one PostgreSQL advisory lock per namespace and pool.
This guide covers the measurements that make that cost visible, the bounded explanations the Runner Fleet page shows for queued jobs, and the guarantees that hold under contention.
The lock is retained deliberately; no locking change ships without before and after measurements on the same fixture.

## What the broker measures

Each broker replica keeps cumulative, pool-scoped counters and reports them in `GET /v1/admin/fleet`.
No counter uses a workflow ID, worker ID, credential name, pool name or other per-object value as a label, so cardinality stays fixed.
The counters restart with the broker process.

| Field | Meaning |
| --- | --- |
| `scheduling.lockWaitMillis` | Time spent waiting for the pool advisory lock, including one statement round trip. |
| `scheduling.lockAcquisitions` | Advisory lock statements, the denominator for the wait. |
| `scheduling.transactionMillis` | Time inside the scheduling transactions that claim, delay or fail a job. |
| `scheduling.transactions` | Scheduling transactions, the denominator for the duration. |
| `scheduling.claims` | Claim calls a worker made. |
| `scheduling.emptyClaims` | Claim calls that found no job for that worker. |
| `scheduling.activeLeases` | Jobs holding a live lease when the snapshot was taken. |
| `scheduling.kmsLatencyMillis` | Remote data-key wrap and unwrap time. |
| `scheduling.kmsCalls` | Remote wrap and unwrap calls. |
| `scheduling.reasons` | Queued jobs by bounded explanation; every reason is present, including zero counts. |

The claim path still unwraps key-management data keys before it takes the pool lock, so a slow provider delays one job instead of every claim.

## Queue age and effective capacity

`health.queueAgeSeconds` is the age of the oldest queued job on the broker's clock.
`health.effectiveCapacity` is the pool's configured `concurrency` limited by active, online, non-draining workers, because one worker holds at most one live lease.
`health.activeJobs` counts live leases, so `activeJobs / effectiveCapacity` shows how much of the available capacity the pool is using.
A broker that cannot accept work reports effective capacity `0`; a full queue age does not depend on the browser's clock.

## Bounded reasons

A queued job carries one `schedulingReason` from this fixed set.
The text never contains a workflow, node, worker, credential or provider message.

| Reason | Meaning |
| --- | --- |
| `no-compatible-worker` | No active, online worker declares every capability the job requests. |
| `busy` | Every compatible worker already holds a live lease. |
| `draining` | The compatible workers are draining and take no new job. |
| `pool-full` | The pool holds as many live leases as its `concurrency`. |
| `credential-unavailable` | The job waits for a credential the broker cannot decrypt right now. |
| `retry-delayed` | The job waits for a retry time the broker set. |

A future `retryAt` is reported first as `retry-delayed`, because the deadline is why the job cannot be claimed yet.
The persisted `blockedReason` stays on the same job, so the credential context remains visible beside the retry time.
Once that deadline passes and before a worker claims the job, the same row reports `credential-unavailable` until the next claim delays it again.
Both are reported before worker state, because the job would still wait after a worker became free.
A queued job that a compatible idle worker could take carries no scheduling reason.
The reasons in a pool snapshot are scoped to that broker's namespace and pool, and argo-server returns the pool only to a caller allowed to view it.

## Older brokers and servers

A broker that predates these fields omits the `scheduling` object and the two health fields.
The Runner Fleet proxy then leaves the diagnostics out and falls back to the pool's configured `concurrency`; the page measures queue age from the queued jobs the broker lists and the pool's `serverTime`.
An older argo-server ignores the new fields in a current broker's reply, so a rolling upgrade in either direction is safe.

## Contention guarantees

Claims take the pool advisory lock, recheck the exact candidate under it and then claim.
That keeps two invariants under concurrent replicas and workers:

- One worker holds at most one live lease.
- The pool never holds more live leases than its configured `concurrency`.

Completing a job frees a slot for the next claim; a failed or delayed job releases the lock before the claim moves on.
The broker tests exercise two replicas and more workers than slots and assert both invariants after each round.

## Reading the page

The Runner Fleet page shows effective capacity, queue age and one chip per queued reason with its count.
The jobs table shows each queued job's age and reason beside its state.
The page shows only the pools the caller may `get` as `argoproj.io/runnerpools`, and it offers no scheduling control that could bypass the broker's own capacity checks.

## Limits

The counters are per replica, in memory and cumulative; use the fleet response from each replica or aggregate in your monitoring system.
The lock wait includes one statement round trip, so compare it against `lockAcquisitions` rather than reading it as lock wait alone.
Queue age is an age, not a percentile, and the page does not sample historical latency.
Do not add high-cardinality labels when exporting these numbers.
