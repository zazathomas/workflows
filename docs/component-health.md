# Component health diagnostics

This fork exposes the health of optional components separately from workflow access, so an operator can tell whether a cache, the archive or a runner broker is unwell without reading server logs or restarting a process.
Each check is bounded, cached and reports a classification instead of raw backend errors.

The diagnostics are for operators.
They are not readiness or liveness probes, and the deployment's Kubernetes probes should not use them.

## Listing live runs during an archive outage

On the Runs page, select the Live filter or choose **Show live runs without archive** after a list error.
The list uses `workflows.argoproj.io/workflow-archiving-status notin (Archived,Persisted)` and skips archive reads, counts and continuation probes.
The filter applies to the result and any requested totals; select All again to include history after recovery.
Combined and archive-only requests still surface archive errors instead of claiming that partial history is complete.
A request for node details can still require the offload database.

## Components

| Component | Reported by | Meaning |
| --- | --- | --- |
| `workflow-cache` | argo-server | Whether the server's reflected workflow store has completed its first full list. |
| `workflow-archive` | argo-server | Whether the configured workflow archive database answers a bounded read. |
| `database` | runner broker | Whether the broker's PostgreSQL database answers a bounded ping. |
| `credential-provider` | runner broker | Whether the credential store is configured, and whether a configured KMS wraps and unwraps a probe data key. |

The argo-server report covers that replica's own reflector and archive settings.
The broker report covers one pool on the broker replica that answered it, so query each replica when the brokers run behind a load-balanced service.

## States

Every component reports exactly one state.
The distinction matters: a component the deployment does not configure must not page anyone, and a component that has not answered yet must not look broken.

| State | Meaning | Operator action |
| --- | --- | --- |
| `ok` | The configured component answered within its bound. | None. |
| `disabled` | The deployment does not configure the component, such as an archive or credential store that is off. | None. This is not a failure. |
| `unknown` | No definitive answer was obtained, such as before the first cache list or when a check could not run. | Wait for the next check; investigate only if it persists. |
| `failed` | A configured component did not answer or returned an unusable result. | Check the component's own logs and dependencies. |

A failed optional component does not stop live workflow list, watch, submission or log access on argo-server.
The diagnostics endpoint always answers `200 OK` with every component's state; it never turns a component failure into a failing HTTP status or a readiness signal.

## argo-server diagnostics

`GET /api/v1/extensions/component-health` returns the report:

```json
{
  "checkedAt": "2026-12-12T12:00:00Z",
  "components": [
    {"component": "workflow-cache", "state": "ok", "reason": "workflow cache reflects the Kubernetes list"},
    {"component": "workflow-archive", "state": "disabled", "reason": "workflow archive is not configured"}
  ]
}
```

The route uses the same caller authentication as the other extension routes, so it requires a client token or an SSO session with RBAC.
A deployment running the server in server auth mode has no caller identity, so it cannot call this route; use the Prometheus series below instead.
The response holds no workflow names, parameters, node status or namespace data.
It is not namespaced, so it does not check namespace-scoped Workflow permissions; restrict the route at your ingress if only a subset of authenticated users should see it.

```console
curl -H "Authorization: Bearer $ARGO_TOKEN" \
  https://argo-server.example.com/api/v1/extensions/component-health
```

A report is reused for 15 seconds and each probe is limited to 2 seconds.
The server refreshes it once a minute by default, so the Prometheus series below stay current even when no operator polls the endpoint.
A report that is still current is served to every viewer, which bounds the load on the archive database.

### Metrics

argo-server exports one series per component and state:

```text
argo_fork_component_health{component="workflow-cache",state="ok"} 1
argo_fork_component_health{component="workflow-cache",state="failed"} 0
```

Exactly one state is `1` for each component; the others are `0`.
Prometheus scrapes read the last computed report and never start a probe, so optional diagnostics cannot slow a scrape or a live API request.
Label values come from the fixed component and state lists, never from user data.

Example alert:

```promql
argo_fork_component_health{component="workflow-archive",state="failed"} == 1
```

## Broker diagnostics

`GET /v1/admin/health` on the runner broker returns the pool-scoped report:

```json
{
  "scope": "builds/build",
  "checkedAt": "2026-12-12T12:00:00Z",
  "components": [
    {"component": "database", "state": "ok", "reason": "broker database responded"},
    {"component": "credential-provider", "state": "ok", "reason": "local credential keyring is loaded"}
  ]
}
```

The response also includes uncached [replica identity diagnostics](runner-identity.md#replica-diagnostics-and-capacity).
Inspect each replica before switching a dedicated pool to required mode; an older broker missing this field has not confirmed verification.
The route needs a broker admin token with the `fleet:read` scope; see `docs/runner-broker.md` for the token file format.
A missing or unknown token is `401` with `WWW-Authenticate: Bearer`, and a token without `fleet:read` is `403` naming the missing scope.
The report is limited to the token's own pool and never lists another pool.

```console
curl -H "Authorization: Bearer $BROKER_ADMIN_TOKEN" \
  http://runner-broker.example.com:8080/v1/admin/health
```

The check runs at most once per 30 seconds per broker and is limited to 2 seconds in total.
It runs only from this route, never from `/claim`, `/result`, enrollment or plugin submission.
A failing check therefore does not stop scheduling, result reporting or workflow execution.

The credential check opens no stored credential.
A broker without a keyring or KMS reports `disabled`.
A local keyring reports `ok`.
A KMS-backed broker wraps and unwraps a fresh random probe data key, which verifies reachability and permission without reading a value, and reports `failed` when the provider is unavailable, rejects the check or returns a different key.

## What the reports never contain

Reasons are bounded to 200 bytes, one line and free of control characters.
They are fixed classifications, not error text.
The reports never include workflow IDs, node names, credential names or values, key material, worker IDs, actor identities, raw headers, database connection strings or provider error bodies.
Use the component's own logs for detail after a report identifies it.

## Limitations

- The cache component reports whether the reflector completed a list, not whether it is keeping up; a long-running reflector still reports `ok`.
- The archive check reads one indexed row rather than validating the archive schema or a write path.
- The broker credential check proves that the provider wraps and unwraps one probe key; it does not verify every key a rekey may still need.
- Each report is process-local. A load-balanced server or broker answers from one replica, so aggregate the JSON reports or the metric across replicas before drawing a fleet-wide conclusion.
- Multi-replica recovery is provisional until the Phase 4 availability tests are complete; see `argo-assessment.md`.
