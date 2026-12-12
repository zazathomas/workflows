# Workflow watch consistency

The `WatchWorkflows` API streams changes to workflows the way a Kubernetes watch does.
This guide explains how the server chooses where a stream comes from, and what your client must do to stay consistent.
It covers the server and API only; for the controller and the CRD, use the [upstream Argo Workflows documentation](https://argo-workflows.readthedocs.io/en/latest/).

## Versions

A watch request carries a version in `listOptions.resourceVersion`.

- With no version, or `"0"`, the stream opens with one `ADDED` event per existing workflow that matches the request, followed by every later change.
- With any other value, the stream contains only the changes that follow that version.

Versions are opaque strings: compare them only for equality and never sort them or parse them as numbers.
Every `Workflow` event object, and every `ListWorkflows` response that contains live workflows, carries one in `metadata.resourceVersion`.

## List and watch on the same version

The server reads live workflows from a shared cache that its single reflector keeps from Kubernetes.
The cache pairs its rows with the version of the newest change applied to them, under one lock.

- A list returns its rows together with that version.
- A watch from that exact version is served from the cache, and receives every change applied after the list.
- A page with no live workflows carries no version, and a watch started from it begins with a fresh snapshot.

A watch from any other version goes to Kubernetes instead, with the caller's own credentials and from the version supplied.
The cache keeps no history, so it cannot replay changes it applied after the version the caller holds.

A single-workflow watch that starts from the present is also served from the cache: the initial `ADDED` event is the cached row, read under the same lock as the subscription.
A single-workflow watch from a version does not look the workflow up first, so it delivers the `DELETED` event when the workflow was deleted since that version.

## What the client must do

1. Call `ListWorkflows` and keep `metadata.resourceVersion` from the response.
2. Call `WatchWorkflows` with that version and merge each event into the listed set by namespace and name.
3. When a stream ends, call `WatchWorkflows` again with the version of the last event you processed, or the version of the list when you processed none.
4. When that stream fails with an error that rejects the version, list again and start over.
5. When you use a label selector, list again periodically or on reconnect: a workflow that stops matching is removed by a `DELETED` event only while the stream comes from the shared cache.

The bundled UI and the `argo watch` command follow this protocol.

## When a stream ends

- A slow consumer whose buffer overflows is detached, and its stream ends with `ResourceExhausted`.
- A reflector relist brings existing subscribers to the relisted rows with synthetic events, so their set matches a fresh list without a reconnect.
- When the server cannot determine that difference, it ends the streams instead, and each client reconnects from its last version.
- A version that Kubernetes no longer holds ends the stream with an error; the client must list again.

## Authorization

Both paths authorize with the caller's identity: a `watch` check on `workflows.argoproj.io` for the namespace, and one name for a single-workflow watch.

- The shared cache holds only workflows managed by this server's controller instance ID, and filters events by the instance label, the namespace, the name and the label selector.
- The Kubernetes path enforces the caller's RBAC on every request, including label-selector restrictions that a `SelfSubjectAccessReview` cannot express.
- Kubernetes label-selector RBAC restrictions therefore apply only to streams served from Kubernetes; cache-served streams and lists require `watch` and `list` on the namespace.

## Watch load

Every stream served by Kubernetes adds one watch to the kube-apiserver for its lifetime; a stream served by the shared cache adds none.

| Stream | Served from the shared cache when | Kubernetes watches per stream |
|---|---|---|
| List followed by a watch from the list's version | No change reached the cache between the list and the watch | 0, otherwise 1 |
| Watch from the present, with no version or `"0"` | The cache is synced and the request filters by name and labels only | 0, otherwise 1 |
| Watch with `sendInitialEvents` | Never, because the cache emits no bookmark | 1 |
| Watch with a field selector other than one name | Never | 1 |

Busy namespaces fall back more often, because any change between a list and its watch moves the cache past the list's version.
Measure `argo_fork_workflow_informer_open_watches` and the kube-apiserver's watch count before and after deployment to compare the load on your installation.
