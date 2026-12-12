# Workflow watch consistency

The `WatchWorkflows` API streams changes to workflows the way a Kubernetes watch does.
This guide explains where the server streams a watch from, what a list guarantees, and what your client must do to stay consistent.
It covers the server and API only; for the controller and the CRD, use the [upstream Argo Workflows documentation](https://argo-workflows.readthedocs.io/en/latest/).

## Versions

A watch request carries a version in `listOptions.resourceVersion`.

- With no version, or `"0"`, the stream opens with one `ADDED` event per existing workflow that matches the request, followed by every later change. Set `listOptions.sendInitialEvents` to `false` to receive only the changes, without reading an initial snapshot from the cache.
- With any other version, the stream contains only the changes that follow that version.
- With `sendInitialEvents` set to `true`, the server streams from Kubernetes, because only Kubernetes closes the initial events with a bookmark.

Versions are opaque strings: compare them only for equality and never sort them or parse them as numbers.
Every `Workflow` event object carries one in `metadata.resourceVersion`.

## List and watch on the same version

The server reads live workflows from a shared cache that its single reflector keeps from Kubernetes.
For each list request the cache reads the count of matches, the requested page and the version of the newest change applied to the cache under one lock.

- Every page of live workflows carries that version, including a page that is empty.
- A watch from that exact version is served from the cache and receives every change applied after the list.
- A watch from any other version goes to Kubernetes, with the caller's own credentials and from the version supplied.
- The cache keeps no history, so it cannot replay changes it applied after the version the caller holds.

A single-workflow watch reports one workflow only when the request's field selector is exactly that name, as in `metadata.name=my-workflow`.
A field selector with more requirements goes to Kubernetes unchanged.

A single-workflow watch that starts from the present reports the workflow as it exists when the stream starts, never a version looked up earlier.
It fails with `NotFound` when the workflow is neither in the cluster nor in the archive.
When only the archive holds the workflow and its record matches the label selector, the stream reports that record once and then waits.
This applies both to the shared cache and to native fallback, including during cache startup.
A single-workflow watch from a version does not look the workflow up first, so it delivers the `DELETED` event when the workflow was deleted since that version.

## Label selectors

While the cache serves a stream, a workflow that starts to match the label selector arrives as `ADDED`.
A workflow that stops matching leaves as `DELETED`, and that event carries the version the client last held for the workflow, with the version of the change.
The client therefore removes the workflow and never receives the data that made it stop matching.
A workflow deleted from the cluster leaves with its last state.

## What the client must do

1. Call `ListWorkflows` and keep `metadata.resourceVersion` from the response.
2. Call `WatchWorkflows` with that version and merge each event into the listed set by namespace and name.
3. When a stream ends, call `WatchWorkflows` again with the version of the last event you processed, or the version of the list when you processed none.
4. When that stream fails with an error that rejects the version, list again and start over.

The UI’s list watcher fetches a fresh list after each disconnect because the browser does not expose the HTTP status of a failed event stream.
It replaces the displayed rows before watching the new version, so it can remove workflows that disappeared during the gap.

## When a stream ends

- A slow consumer whose buffer overflows is detached, and its stream ends with `ResourceExhausted`.
- When the reflector relists at the version the cache already holds, streams continue.
- When the reflector relists at another version, changes may have been skipped that the cache never streamed.
  The server invents no events for them: every stream served from the cache ends, and each client re-watches from the last version it saw, which the server streams from Kubernetes.
- A version that Kubernetes no longer holds ends the stream with an error; the client must list again.

## Authorization

Both paths authorize with the caller's identity: a `watch` check on `workflows.argoproj.io` for the namespace, and one name for a single-workflow watch.

- The shared cache holds only workflows managed by this server's controller instance ID, and it filters streams by the instance label, the namespace, the name and the label selector.
- Kubernetes authorizes the native watch request directly.
- Treat selectors as filters, not as a security boundary.
  Use namespace RBAC to isolate workflow access.

## Watch load

Every stream served by Kubernetes adds one watch to the kube-apiserver for its lifetime; a stream served by the shared cache adds none.

| Stream | Served from the shared cache when | Kubernetes watches per stream |
|---|---|---|
| List followed by a watch from the list's version | No change reached the cache between the list and the watch | 0, otherwise 1 |
| Watch from the present, with no version or `"0"` | The cache is synced and the request filters by name and labels only | 0, otherwise 1 |
| Watch with `sendInitialEvents` set to `true` | Never | 1 |
| Watch with a field selector other than exactly one name | Never | 1 |
| Watch after the reflector relisted at another version | Only when the client's last version is the relist's version | Otherwise 1 |

The disposable Kind suite in `hack/conformance-version.sh` advances a listed workflow, checks that a stale-version watch replays the update and logs API server watch counts before and during fallback.
Treat these cluster-wide counts as observations, not exact assertions about a single client.
Busy namespaces fall back more often, because any change between a list and its watch moves the cache past the list's version.
Measure `argo_fork_workflow_informer_open_watches` and the kube-apiserver's watch count before and after deployment to compare the load on your installation.
