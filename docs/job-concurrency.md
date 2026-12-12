# Per-Job concurrency and on-conflict

The server adds a workflow-level lock when you submit a Job with `workflows.argoproj.io/max-concurrent-runs`.
It preserves other synchronization locks on the workflow.

For a limit of one, set the annotation to `"1"`; the server adds a mutex.
For a higher limit, create an administrator-owned ConfigMap named `argo-job-concurrency` in the workflow namespace.
Set the data key `job-wt-<template name>`, `job-cwt-<template name>` or `job-cron-<cron name>` to the configured limit as a string.
The stock controller enforces the semaphore; the ConfigMap value determines its capacity.

Use `workflows.argoproj.io/on-conflict` to choose how the server handles an existing run of the same Job (the same template or cron label, namespace and controller instance):

- `queue` (default): the controller queues runs when the synchronization lock is full.
- `replace`: the server creates the new run and then stops the older active runs of the Job.
  Their `onExit` handlers still run.
  The new run already exists and is still subject to its lock.
- `reject`: the server checks for an existing active run before it creates a new one and refuses the request with `AlreadyExists` while one is active.
  The check is not atomic across submissions; only the controller's lock enforces capacity.
  It reads the Job's history in pages and stops at the first page that holds a conflict.

## Where the server enforces the policy

Every entry point that starts a run applies both annotations, so the Resubmit and Retry buttons in the UI behave the same as Submit.
A run carries the Job's `max-concurrent-runs` and `on-conflict` annotations, and the server reads the policy from them.

| Entry point | Where the annotations come from | `reject` | `replace` |
|---|---|---|---|
| Submit: `argo submit <template or cron>`, the UI Submit button (`SubmitWorkflow`) | The WorkflowTemplate, ClusterWorkflowTemplate or CronWorkflow. Job control annotations on the submit request are ignored. | Refuses before the run is created. | Stops the previous runs after the run is created. |
| Create: `argo submit -f workflow.yaml` (`CreateWorkflow`) | The workflow manifest. | Same as Submit. | Same as Submit. |
| Resubmit (`ResubmitWorkflow`) | The original run, which keeps the Job's annotations. | Refuses while another run of the Job is active, including the original run if it is still running. | Stops the previous runs after the new run is created. |
| Retry (`RetryWorkflow`) | The retried run. | Refuses while another run of the Job is active. | Stops the other active runs after the retry takes effect. |

A retry re-activates a run in place, so it never conflicts with itself.
With `replace`, it stops every other active run of the Job, not only the runs older than the original.

Neither dry-run option (`--dry-run`, `--server-dry-run`) enforces `on-conflict`: a dry run is neither refused by nor stops an existing run.

## Simultaneous replacements

Kubernetes records the creation time of a run to the second.
Two runs created within the same second, for example by two users who submit at once to different server replicas, have the same creation time.
When each replica lists the runs of the Job after both runs exist, exactly one run survives: the server stops the other run and leaves the surviving run untouched.
The surviving run is the one created later.
When both runs have the same creation time, the surviving run is the one with the lexicographically greater UID.
The API server assigns the UID and never changes it, so every server replica picks the same run for the same pair of runs, whatever order the API server lists the runs in.
This order resolves ties only: it does not show which request reached the servers first.

The order does not make `replace` one atomic decision.
A server that lists before the other run exists stops nothing.
The server that lists later stops the other run only if its own run comes after it in this order.
If its own run comes before it, both runs stay active and only the Job's lock decides which one holds the mutex.

A retry re-activates a run in place and stops every other active run of the Job, so this order does not apply to a retry.
`reject` is checked before the run is created, so this order plays no part in it.
A creation time or UID that you set in a workflow manifest does not change the check: the API server assigns both when it creates the run.

## Conflict reads and long histories

The server reads the runs of a Job in Kubernetes list pages of at most 500 runs.
It passes the continue token of one page to the next request and stops when the API server returns none, so the pages are one list rather than repeated full reads.
The scope is unchanged: the Job label, the namespace and the controller instance of the run.
A run with no phase yet, a `Running` run and a `Pending` run are all candidates.
The creation-time-then-UID order and the exclusion of the run itself do not depend on where a page boundary falls.
The API server keeps the pages of one list consistent for its continue token, so a run created after the scan starts is not seen; the create and stop paths remain the authority on which run survives.

`reject` stops at the first page that holds a conflict and fails the request there.
The refusal names at most 10 of those runs and counts the rest, for example `run-1, ..., run-10 and 490 more`.
A conflict on a later page still costs the pages before it, and a history with no conflict costs every page.

`replace` reads every page, because it stops every eligible run.
A page the API server cannot serve leaves the server with a partial history, so it stops nothing and reports the warning below instead.
A server that returns the continue token it was given is treated as a failed list rather than read again forever.

## Replace warnings

`replace` is best-effort.
The new run exists before the server stops the older ones, and the stops run with the caller's permissions.
When the caller cannot `patch` a workflow, or a stop fails for another reason, the request still succeeds and the server:

- logs the failure with both run names, and
- returns the new run with a `workflows.argoproj.io/replace-warning` annotation that names the runs it could not stop and the reason.

The warning names at most 10 failed stops and counts the rest.
It is cut at 1,024 bytes and ends with `(truncated)` when it is, so a long history or a long API error cannot make the response grow without bound.
A cut falls on a rune boundary.
The refusal of `reject` is bounded the same way.

The annotation exists only on the returned object.
The server never writes it to Kubernetes, so it is absent when you read the run back.
The UI shows the warning as a notification after submission.

Scheduled CronWorkflow runs and workflows created outside server submission need explicit `spec.synchronization`.
Do not use a user-editable annotation as a tenant quota; enforce namespace-wide concurrency with Kubernetes admission policies or explicit `spec.synchronization` on operator-owned templates.

See [the replacement example](../examples/job-concurrency-replace.yaml).

## Measure the conflict read

The [measurement harness](../hack/phase2-jobs/) compares the two reads of one seeded Job history in the pinned Go container: the whole history in one response, which is how the server read it before pagination, and one page at a time.
It measures `reject`'s scan and `replace`'s lookup through the functions the server calls.
You need Docker and no Kubernetes namespace, cluster credentials or broker tokens.

```bash
bash hack/phase2-jobs/run.sh smoke dist/phase2-smoke
bash hack/phase2-jobs/run.sh full dist/phase2-full
```

`smoke` measures a 1,000-run history and finishes in seconds; `full` adds a 10,000-run history.
The run fails on a correctness violation, such as a scan that stops at the wrong page or reads the wrong rows, never on a timing.
It writes `job-conflict-cost.json` and removes its temporary results on exit unless you give a results directory.
The report records the tested commit, the digest of the code measured, the image, the CPU and memory limits, the seed, the fixture sizes and each case's repetitions, percentiles, standard deviation and coefficient of variation (`cv`).
The `PHASE2_JOBS_*` variables the script sets configure the measurement only; the server reads none of them.
Set `PHASE2_JOBS_CPU_LIMIT`, `PHASE2_JOBS_MEMORY_BYTES`, `PHASE2_JOBS_SEED` or `PHASE2_JOBS_GO_MOD_CACHE` and `PHASE2_JOBS_GO_BUILD_CACHE` to change the run.

### Reference run

The [committed report](../hack/phase2-jobs/results/job-conflict-cost.json) measured commit `7a65f1f` from a dirty tree whose conflict code had digest `sha256:d3919d28…` on Linux arm64 with seed `20261212`.
The Go 1.27.3 container had 4 CPUs and 4 GiB, and each case ran 3 operations in 5 repetitions.
Each fixture holds one Job with 5% of its runs active and 8 inline nodes per run, so a run occupies about 4.4 KiB of node and template JSON.
At 10,000 runs the history holds 501 active runs and 43.6 MiB of JSON; one page holds 500 runs and 2.2 MiB.

These are selected latencies in milliseconds for the 10,000-run history, not service-level objectives.

| Policy | Read | p50 | p95 | cv | List requests | Rows | Response bytes | Allocated |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| `reject` | whole history, one response | 83.1 | 138.0 | 0.29 | 1 | 10,000 | 43.6 MiB | 159 MiB |
| `reject` | page by page | 4.9 | 6.8 | 0.19 | 1 | 500 | 2.2 MiB | 6.7 MiB |
| `replace` | whole history, one response | 77.1 | 100.1 | 0.12 | 1 | 10,000 | 43.6 MiB | 160 MiB |
| `replace` | page by page | 100.1 | 112.0 | 0.06 | 20 | 10,000 | 43.6 MiB | 135 MiB |

For this history, `reject` reads 5% of the rows and response bytes that one response reads, and its p50 is 0.06 of that read's.
That is the lower bound the policy allows: the first page holds an active run.
`replace` reads every page and the same total bytes, in 20 responses instead of one, and its p50 is 1.3 times the single-response read in this process.
Paging bounds a response; it does not make a full scan cheaper.
At 1,000 runs the same comparison saves only the second page, and the difference lies inside the run's variance.

A second full run with the same seed, image and limits produced p50 of 4.5 ms for the paged `reject` read and 93.4 ms for its single-response read, and 114.5 ms and 85.5 ms for the paged and single-response `replace` reads.
`cv` across a case's operations reached 0.9 for the 1,000-run cases, so treat ordering between cases under about 50 ms as unmeasured.
Only the 10,000-run reads show a difference larger than the variation.

### Limitations

- Kubernetes requests go to the in-process fake clientset of `k8s.io/client-go`.
  Request, row and page counts are real, but response bytes are the JSON size of the runs returned rather than wire framing, and the latencies are not an API server's.
- The measurement times the conflict read the server calls, not the whole submit handler, TLS, API server decoding or the controller.
- The single-response mode ignores the limit the paged read sends, so the same scan code measures the read the server made before pagination.
- `replace` is measured as its lookup only.
  The stops it makes afterwards are unchanged by pagination and cost one request per active run.
- All operations run in one process on the container's CPUs; a shared machine leaves the small cases noisy.
  For a controlled before/after comparison, repeat both revisions with the same seed, fixtures, image, limits and concurrency on an idle machine.
  The harness claims no speedup for `replace`.
