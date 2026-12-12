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
A server that lists the runs of the Job before the other run exists stops nothing.
The server that lists later stops the other run only if its own run comes after the other run in this order.
If its own run comes before the other run, both runs stay active, because the other server listed too early to stop anything.
In that case only the Job's lock decides which run holds the mutex.

A retry re-activates a run in place and stops every other active run of the Job, so this order does not apply to a retry.
`reject` is checked before the run is created, so this order plays no part in it.
A creation time or UID that you set in a workflow manifest does not change the check: the API server assigns both when it creates the run.

## Replace warnings

`replace` is best-effort.
The new run exists before the server stops the older ones, and the stops run with the caller's permissions.
When the caller cannot `patch` a workflow, or a stop fails for another reason, the request still succeeds and the server:

- logs the failure with both run names, and
- returns the new run with a `workflows.argoproj.io/replace-warning` annotation that names each run it could not stop and the reason.

The annotation exists only on the returned object.
The server never writes it to Kubernetes, so it is absent when you read the run back.
The UI shows the warning as a notification after submission.

Scheduled CronWorkflow runs and workflows created outside server submission need explicit `spec.synchronization`.
Do not use a user-editable annotation as a tenant quota; enforce namespace-wide concurrency with Kubernetes admission policies or explicit `spec.synchronization` on operator-owned templates.

See [the replacement example](../examples/job-concurrency-replace.yaml).
