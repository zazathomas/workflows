# Job operations

Use the fork server and UI together with a [supported 4.1.x controller](compatibility.md).
The `/api/v1/extensions/jobs/` routes require client authentication or SSO with RBAC and a single `namespace` query parameter.
A server that manages one namespace refuses requests for others.
The read routes require `list` on `workflows.argoproj.io` in that namespace.

## Preview a submission

Open a namespace template, cluster template or schedule, or review the preview in a template’s Run job panel.
The server reads the Job with your credentials and checks your right to list workflows in the target namespace.
After cache synchronization, it counts active runs and finds the last success using the reflected SQLite columns for this Job, namespace and controller instance.
It decodes at most 50 active workflow rows for wait details, not the complete execution history.
Before synchronization it uses a paged Kubernetes list with your credentials.
The cache may lag recent changes, so the preview never authorizes a submission.
It counts all active runs, shows up to 50, reports the last observed success and lists up to five recent managed field changes.
The manager identifies a Kubernetes client, not necessarily the person who made the change.

For example, with `ARGO_SERVER` set to the server origin and `ARGO_TOKEN` to the full authorization header value:

```sh
curl -fsS -H "Authorization: $ARGO_TOKEN" \
  "$ARGO_SERVER/api/v1/extensions/jobs/preview?namespace=argo&kind=WorkflowTemplate&name=deploy"
```

You need `get` on the named WorkflowTemplate, ClusterWorkflowTemplate or CronWorkflow.
A limit of one uses a mutex.
For larger limits you need `get` on the administrator's `argo-job-concurrency` ConfigMap to see the semaphore capacity.
Missing, invalid or unreadable capacity appears as unknown.
The server never creates the ConfigMap.
The controller uses the configured capacity even if it differs from the request.
Active counts include waiting runs and do not measure occupied slots.
Submission rechecks [conflict policy](job-concurrency.md) and reports partial replacement failures on the response only.
Scheduled runs can appear in the preview but bypass server submission, so configure their synchronization explicitly.

## Reports

Reports uses `GET /api/v1/extensions/jobs/report?namespace=argo` with optional Kubernetes `labels` selectors.
It counts retained runs by start time over the last 30 days in UTC, including both endpoints.
The server reads only the UID, phase, start and finish columns for reports, and prefers the live row when a UID also appears in the archive.
Each source contributes up to 100,000 matching rows and the UI marks truncation.
The two reads do not share a snapshot.
An unavailable archive leaves live results visible.
The earliest observed start does not guarantee continuous retention.

Success rate divides succeeded runs by succeeded, failed and errored runs.
Nearest-rank duration percentiles exclude missing and negative durations.
The charts separately sample completions among the latest 100 retrieved runs and can be empty even when the window contains completions.
Neither source establishes queue wait or retry rates.
The comparison lookup also reads a name so the UI can retrieve the chosen workflow by name and UID.
Each server replica allows two concurrent analytical requests (reports or comparisons), eight interactive reads and four approval decisions.
Requests over a class limit receive HTTP 429; a report cannot take an approval slot.

## Parameter contracts

Declare local rules on the Job, alongside its ordinary arguments.
For example, save this as `deploy.yaml` and apply it with `kubectl apply -n argo -f deploy.yaml` in a disposable namespace where you can create WorkflowTemplates.

```yaml
apiVersion: argoproj.io/v1alpha1
kind: WorkflowTemplate
metadata:
  name: deploy
  annotations:
    workflows.argoproj.io/parameter-contract: |
      {"region":{"enum":["eu","us"],"required":true},
       "zone":{"dependsOn":"region","choices":{"eu":["eu-a"],"us":["us-a"]},"required":true},
       "publish":{"type":"boolean"},"copies":{"type":"integer"},
       "profile":{"type":"reference","enum":["build-key"],"required":true}}
spec:
  entrypoint: check
  arguments:
    parameters:
      - {name: region, value: eu}
      - {name: zone, value: eu-a}
      - {name: publish, value: "false"}
      - {name: copies, value: "1"}
      - {name: profile, value: build-key}
  templates:
    - name: check
      container: {image: busybox:1.37, command: ["true"]}
```

Use literal `true` or `false` and signed base-ten 64-bit integers.
Optional empty answers skip value checks, not contract validation.
An invalid declaration, dependency cycle or reference without an allowed name list blocks submission.
The UI compares integer bounds exactly, including both endpoints of the signed 64-bit range.
Survey answers and entrypoint overrides participate in dependent selector resolution and clear stale values when a parent changes.
Password survey answers are not passed to remote option sources.
A reference is an allowed name only, never a credential value or an instruction to read a Secret.
Keep resolution and authorization in the component that uses the reference.
Do not pass secrets in form fields, URLs or annotations.
Use [parameter sources](parameter-sources.md) for suggestions; the server does not call the remote service during validation.
The preview does not send answers.

`SubmitWorkflow` checks the source Job's contract against defaults and submitted overrides, including API and dry-run requests.
`CreateWorkflow` checks contracts on the submitted manifest only and does not inherit a referenced template's contract.
Existing templates without the annotation keep their previous behavior.
Use admission policy for mandatory validation across direct Kubernetes creates, schedules, alternate template references, retry, resubmit and other paths outside these checks.

## Remote retries

Upgrade the broker, workers and executor plugin before opting in.
The broker adds `retry_grant` and `worker_reported` columns at migration time.
Do not leave older brokers serving the same pool: they do not check grants.
In a [runner template](runner-broker.md), set `plugin.runner.retryPolicy` to one of:

- `automatic` (default): another worker may reclaim an expired lease, up to three claims in total.
- `manual`: after loss, the broker waits for an operator grant for that attempt while Argo continues polling and the deadline permits.
- `none`: the broker never reassigns the lost attempt and maintenance reports an error.

Disable upstream `retryStrategy` for manual and none, including retries on parent steps.
The plugin rejects a visible template retry strategy or a nonzero retry index for either policy.
A new node, retry from a parent or new workflow can still start separate work.
For automatic Argo retries, pass `retry: "{{retries}}"` and set `operationKey` to a stable identifier unique to the logical action within the workflow, including any loop index.
Without a key, the operation identity uses the node name, which can change across Argo retries.
The worker supplies `ARGO_OPERATION_ID` (scoped by pool, workflow UID and key) and `ARGO_ATTEMPT_ID` (execution UUID and claim number) to the container.
Use the operation ID for downstream idempotency.
An expired lease fences broker writes but cannot undo an external effect.

Check the first failed step and recorded attempt messages in the run summary.
The comparison chooses the latest successful start strictly before the failed run started, considering live and archived history separately.
If a configured source fails, the UI does not present an incomplete comparison as authoritative.
Only changed top-level field names are shown; object key order does not affect the comparison.
Expand **Remote attempt history** for a failed remote step on a live workflow to see up to 50 retained attempts, newest first.
The server rechecks access to the live workflow, verifies its UID and resolves the node and pool itself.
The broker's `logs:read` scope allows this node-specific projection via `GET /v1/admin/attempts`; it does not grant general audit access.
Run the broker migration to add workflow and node lookup columns and the retry authorization time.
Rows pruned before migration cannot be reconstructed from the deleted job.
Runner Fleet shows manual holds and identifiers under Review attempt.
Use the [attempt audit](runner-audit.md) and verify the destination before authorizing another execution.
Only a broker operator with `retry:write` should run the following, using the job ID, execution UUID and attempt from the held job:

```sh
curl -fsS -H "Authorization: Bearer $RETRY_TOKEN" -H 'Content-Type: application/json' \
  --data "{\"jobID\":\"$JOB_ID\",\"executionID\":\"$EXECUTION_ID\",\"attempt\":$ATTEMPT}" \
  "$BROKER_URL/v1/admin/retry"
```

The broker records the grant in the same transaction and refuses stale or repeated grants.
A granted attempt shows as authorized until the next claim, not as waiting for another decision.
A disabled policy, expired window or exhausted attempt limit cannot receive another grant.
Authorization never resolves uncertainty about prior external effects.
Keep this scope off argo-server and plugin tokens.

## Approval inbox

Set the workflow label `workflows.argoproj.io/approvals: "true"` on runs with indefinite upstream `suspend` steps, for example through `spec.workflowMetadata.labels` on a WorkflowTemplate.
Open **Runs → Approval inbox** in that namespace.
Review the step, linked run, Job, start and expiry times before confirming approval or rejection.
Environment and creator labels provide context, not verified identity.
A partial inbox reports workflows whose node status could not be inspected and still shows the readable requests.
Decisions on unreadable workflows fail closed.
Each active suspend step expires for inbox decisions 24 hours after it starts.
Expiry leaves the step suspended; a timed Argo suspend can resume independently.
Device sign-in still uses [Run Actions](run-actions.md).

List `GET /api/v1/extensions/jobs/approvals?namespace=argo` and use its `continue` token for the next page of up to 100 workflows.
Post JSON containing `name`, `uid`, `node`, `version` and `decision` (`approve` or `reject`) to the same URL.
The server checks workflow `get` and `update`, obtains the SSO subject or Kubernetes SelfSubjectReview username and updates the suspend node and `workflows.argoproj.io/approval-history` together.
Client authentication requires `create` on `selfsubjectreviews.authentication.k8s.io` for attribution.
Approval applies available output defaults; use upstream tooling if a step requires additional outputs.
Rejection fails the step, subject to Argo's error handling.
Refresh on conflict rather than replaying a decision against a later suspension.

History lasts as long as the workflow metadata and the inbox shows retained live workflows only.
Workflow writers can modify annotations and use upstream resume directly.
Protect decision history, approver identity and separation of duties with Kubernetes RBAC, admission controls and independent API audit logs before relying on mandatory approvals.

## Notifications

Set both [environment variables](environment-variables.md) on a server managing one namespace, for example `argo`.
Supply `ARGO_SERVER_JOB_WEBHOOK` and `ARGO_SERVER_JOB_ALERT_DATABASE_URL` from Secret keys rather than putting webhook credentials or database passwords in manifests.
Use a trusted HTTPS receiver, restrict egress and use a dedicated PostgreSQL database per cluster with TLS and permissions to create and update `argo_job_alerts` and its index.
The server service account needs workflow `list`, `watch` and `get` in the namespace and access to any configured offload store.
The optional broker observer uses the configured pool's `fleet:read` token and checks the workflow UID and controller instance before enqueueing.

The server lists retained workflows at startup, then watches them for failure, mutex or semaphore waits and pending approvals.
It also samples configured runner pools about once a minute for blocked jobs.
Short waits between polls and transitions that disappear during downtime may go unobserved.
Enabling delivery can alert on existing runs.
Delivery does not depend on an open browser.
The receiver gets only `id`, `namespace`, `uid` and `kind` (`failure`, `queue-blocked` or `approval-pending`).
It must deduplicate `Idempotency-Key` across lost acknowledgements and return a 2xx response within five seconds.
Failures are historical and deduplicate by workflow UID and execution start, so an in-place retry can produce a separate alert.
Approval keys include the suspension episode. Each observed synchronization or pool wait stays open across duplicate updates and closes on observed recovery.
Deletion cancels outstanding actionable alerts; a deleted object never creates a new request.
Before sending or retrying an actionable alert, the server checks the live UID, controller instance and current wait or suspension state.
An unavailable dependency defers that check without spending a webhook attempt. A resolved or expired action becomes `cancelled`.
A change after the final check can still race an in-flight HTTP request. Always check the live run before acting.
The migration adds internal workflow names, queue source identifiers and an open-wait index, not new webhook fields.
Stop old senders before upgrading. Previously queued actions without a lookup name are cancelled; a relist can emit new episode keys for retained workflows.
After five unsuccessful attempts with delays of 10, 20, 40 and 80 seconds, inspect the failed rows:

```sql
SELECT scope, id, kind, attempts, created FROM argo_job_alerts WHERE state = 'failed';
```

Keep sent keys while the source workflows remain visible or a relist can resend alerts.
Monitor table size and archive old records after workflow deletion.
Prometheus exposes `argo_fork_job_alerts{state=~"pending|failed"}` and `argo_fork_job_alert_oldest_pending_seconds` from a 30-second database sample.
Use the maximum across replicas for these shared outbox gauges.
The per-replica counter `argo_fork_job_alert_transitions_total{state}` counts delivery outcomes, including retries, successes, cancellations at delivery and exhausted deliveries.
There are no workflow, recipient or credential labels.

## Rollback

Disable delivery by removing both variables and restarting the server; retain the outbox for recovery.
Remove new contract and approval declarations only after resolving pending decisions and reviewing admission requirements.
Drain or terminate restricted remote jobs before reverting any broker or plugin, then remove the new fields and scope from configuration.
Keep additive columns and audit records through the rollback window.
Roll the UI and server back together to a verified image.
