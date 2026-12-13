# Workflow fork hooks and upstream sync review

This fork keeps the upstream workflow server and changes it only at narrow, documented points.
This page inventories those points so an upstream sync, a refactor or a review can find every fork hook in `server/workflow` and re-check the behaviour it promises.
Keep the upstream API contract checks independent of these hooks: [`hack/verify-upstream-contract.py`](../hack/verify-upstream-contract.py) and [`hack/upstream-versions.json`](../hack/upstream-versions.json) answer "does this release speak the same API", while this inventory answers "does the fork still behave the same at its integration points".
The peer and deployment surfaces (parameter sources, Run Actions, Run View, fleet, broker admin, plugin and worker protocols) have their own documents, linked below; this page covers their workflow-server integration.

## Policy boundary at Create, Submit, Retry and Resubmit

[`server/workflow/fork_policy.go`](../server/workflow/fork_policy.go) is the only place that decides what one entry point applies of the fork's Job policy.
The four entry points share one implementation and keep their documented differences as data in `createWorkflowPolicy`, `submitWorkflowPolicy`, `retryWorkflowPolicy` and `resubmitWorkflowPolicy`.
`workflowPolicy.prepareRun` prepares the run before validation; `workflowPolicy.rejectConflict` and `workflowPolicy.replaceConflict` resolve the `on-conflict` decision before and after the write.

| Entry point | `prepareRun` | Control annotations | Parameter contract | Conflict activation | Write order | Errors |
| --- | --- | --- | --- | --- | --- | --- |
| `CreateWorkflow` | Yes | The run owns them | Validated from the run | `newRun` | reject, then `Create`, then replace | `InvalidArgument` from preparation and validation |
| `SubmitWorkflow` | Yes | The Job owns them: the run's are stripped, the Job's copied | Validated from the Job annotations against the Job defaults | `newRun` | reject, then `Create`, then replace | `InvalidArgument` from preparation and validation |
| `RetryWorkflow` | No | The stored run owns them | Not revalidated | `reactivatedRun` | reject, then pod deletion and `Update`, then replace | `AlreadyExists` from reject; `InvalidArgument` for an invalid control |
| `ResubmitWorkflow` | Yes | The run owns them, carried over by `util.FormulateResubmitWorkflow` | Not revalidated | `newRun` | namespace set, reject, then `util.SubmitWorkflow`, then replace | `InvalidArgument` from preparation; `AlreadyExists` from reject |

Preserve these properties when touching the boundary or its call sites.

- A dry run returns before any conflict decision and never writes, stops or re-activates a run; preparation still happens, so the dry run reports the policy it would apply.
- `rejectConflict` runs before the create, the pod deletion or the retry update, so a refusal changes nothing.
- `replaceConflict` runs after the write, is best-effort, and reports a partial replacement only through `ReplaceWarningAnnotation` on the returned object; the server never persists that annotation.
- Caller credentials come from `auth.GetWfClient(ctx)`; the boundary never constructs a client or writes a run.
- The controller instance boundary comes from `instanceid.Service`: `scanJobRuns` scopes every list, and the create paths label and validate the run as before.
- `RetryWorkflow` is deliberately exempt from preparation and contract validation; do not add validation to it under the guise of sharing code.
- Error mapping stays at the call site: preparation and validation errors become `InvalidArgument`, while the conflict check returns its own status.

## Integration inventory

Each row is a surface where fork code meets upstream-derived code.
The regression checks are the tests to run and to extend when the surface changes; they are all in `server/workflow` unless stated.

| Surface | Stable symbols | Fork responsibility | Regression checks |
| --- | --- | --- | --- |
| List and read path | `workflowServer.ListWorkflows`, `workflowServer.listLiveWorkflows`, `pageWorkflowList`, `pageItems`, `extendedListOptions`, `getWorkflow`, `lookupWorkflow`, `getLatestWorkflow` | Combine live rows, archive rows and a paired resource version; keep counts exact when requested; keep the archive fallback behind the caller's permissions | `TestListWorkflow`, `TestListWorkflowsPagesWithoutCounts`, `TestListWorkflowsEmptyPageCarriesVersion`, `TestListWorkflowsRemainingCountKeepsExactTotals`, `TestListWorkflowsDeepFilteredTotalsAreExact`, `TestListWorkflowsBoundaryContinuationRespectsSelectors` |
| Watch path | `workflowServer.WatchWorkflows`, `workflowWatchHub`, `IsSynced`, `subscribeAt`, `subscribeSnapshot`, `announce`, `Replace`, `detachAll` | Serve a watch from the shared hub only when it can guarantee every change after the caller's version, and fall back to Kubernetes with the caller's client otherwise | `TestWatchWorkflows`, `TestWatchWorkflowsFromListVersion`, `TestWatchWorkflowsHubEmitsInitialAddedForRV0`, `TestWatchWorkflowsReconnectsFromLastVersion`, `TestWatchWorkflowsExpiredVersionRequiresList`, `TestWatchWorkflowsRelistEndsStreamAndClientConverges`, `TestWatchWorkflowsNamedSnapshotAnnouncesOnlyWhatExists`, `TestWatchWorkflowsFieldSelectorsStayWithKubernetes`, `TestArchivedWatchNativeFallback`, `TestWorkflowWatchHubCouplesListWithVersion`, `TestWorkflowWatchHubRelistEndsStreams` |
| Hydration | `workflowServer.hydrateOffloadPage`, `hydrator.Interface` calls in `GetWorkflow`, `WatchWorkflows`, `RetryWorkflow`, `StopWorkflow` and `SetWorkflow` | Read only the offloaded node status the page or object references, in the workflow's namespace, and keep a missing record visible as missing nodes | `TestHydrateOffloadPage`, `TestHydrateOffloadPageReadsNothing`, `TestListWorkflowsHydratesOnlyThePageOffloads` |
| Compact projections and pagination | `compactListFields`, `compactListFieldsSupported`, `compactListItemFieldSupported`, `recordProjectionPage`, `listProjectionPages`, `workflowWatchHub.ListWorkflowProjectionPage`, `ListWorkflowProjectionPageUncounted`, `store.WorkflowProjector`, `store.WorkflowPageLister`, `store.WorkflowUncountedPageLister` | Project only field masks the store can serve, fall back to full rows otherwise, and count projected versus full pages | `TestCompactListFieldsSupported`, `TestListWorkflowsProjectsSupportedFields`, `TestListWorkflowsProjectionPreservesTotals`, `TestListWorkflowsArchivePageProjectsLiveRows`, `TestListWorkflowsUnsupportedFieldsUseFullRows`, `TestListWorkflowsUncountedPageAtWatchHub` |
| Job controls and conflicts | `jobConcurrency`, `prepareJobRun`, `injectConcurrency`, `jobMutexName`, `stripJobControlAnnotations`, `copyJobAnnotations`, `enforceOnConflictReject`, `enforceOnConflictReplace`, `setReplaceWarning`, `listRunningWorkflowsOfJob`, `scanJobRuns`, `conflictingRuns`, `createdAfter`, `jobLabelSelector` | Implement `max-concurrent-runs` as a controller-enforced lock and `on-conflict` as queue, replace or reject, bounded in cost and message size | `TestOnConflictPolicies`, `TestOnConflictReplaceFailure`, `TestOnConflictRejectIgnoresFinishedRuns`, `TestOnConflictNeedsJobLabel`, `TestOnConflictSkippedByDryRun`, `TestOnConflictRejectReportsInvalidPolicy`, `TestOnConflictIsolatesControllerInstances`, `TestOnConflictReplaceSimultaneousRuns`, `TestOnConflictRejectSimultaneousRuns`, `TestJobConflictReadsPages`, `TestOnConflictRejectStopsAtFirstConflictPage`, `TestOnConflictReplaceScansEveryPage`, `TestJobConflictPageErrors`, `TestOnConflictNamesAndWarningsAreBounded` |
| Entry-point policy | `workflowPolicy.prepareRun`, `workflowPolicy.rejectConflict`, `workflowPolicy.replaceConflict`, `createWorkflowPolicy`, `submitWorkflowPolicy`, `retryWorkflowPolicy`, `resubmitWorkflowPolicy` | Keep the per-entry-point preparation, annotation ownership, contract validation and activation in one table | `TestWorkflowPolicyEntryPoints`, `TestCreatePolicyKeepsAuthorControls`, `TestSubmitPolicyJobOwnsControls`, `TestRetryPolicyPreparesNothing`, `TestResubmitPolicySkipsParameterContract`, `TestSubmitPolicyStripsWorkflowMetadataControls`, `TestSubmitPolicyValidatesJobContract`, `TestResubmitPolicyLeavesContractToOriginalRun`, `TestSubmitPolicySkippedByDryRun` |
| Parameter contract | `parameter.ValidateContract`, `parameter.ContractAnnotation`; call sites in `workflowPolicy.prepareRun` | Validate required, typed and dependent parameters on Create and Submit, never echo a submitted value, and leave Resubmit and Retry exempt | `TestJobContractDirectSubmit`, `TestParameterContractParity` (`server/parameter`), `TestSubmitPolicyValidatesJobContract`, `TestResubmitPolicyLeavesContractToOriginalRun` |
| Job API and approvals | `JobAPI`, `NewJobAPI`, `JobAPI.ServeHTTP`, `JobAPI.preview`, `JobAPI.report`, `runReport.aggregate`, `waitState`, `JobAPI.comparison`, `JobAPI.inbox`, `JobAPI.decide`, `pendingApproval`, `approvalActor` | Serve the unversioned Job endpoints with caller authorization, bounded facts and redacted payloads; approvals use upstream suspend/resume state | `TestJobPreviewRechecksPolicy`, `TestScheduledRunPreview`, `TestJobReportWindow`, `TestJobApprovalAPI`, `TestPartialApprovalInboxAndIndependentCapacity` |
| Job history and Run View | `JobAPI.comparison`, `RunView`, `NewRunView`, `RunView.ServeHTTP`, `fallbackRunViewPage`, `runViewCompare`, `runViewCursor`, `projectWorkflow` | Compare live and archived history across stores, and page the Run View with filter-bound keyset cursors | `TestJobHistoryAcrossStores`, `TestRunViewAuthorizesBeforeProjectingSummary`, `TestRunViewContinuesFromOpaqueFilterBoundCursor`, `TestRunViewRejectsInvalidAndCrossFilterCursors` |
| Notifications | `RunNotifications`, `notifier.observe`, `notifier.observePool`, `notifier.emit`, `notifier.enqueue`, `notifier.deliver` | Deliver alert events durably with deduplication, bounded retries and redacted payloads, without changing workflow state | `TestPostgresAlertOutbox`, `TestPostgresActionReconciliation` |

Adjacent surfaces are inventory-driven elsewhere: parameter sources and options in [`parameter-sources.md`](parameter-sources.md), Run Actions in [`run-actions.md`](run-actions.md), Run View pagination in [`run-view-pagination.md`](run-view-pagination.md), fleet and broker administration in [`runner-broker.md`](runner-broker.md) and [`runner-audit.md`](runner-audit.md), and the plugin and worker protocols in [`runner-threat-model.md`](runner-threat-model.md).

## Reviewing an upstream sync

`server/`, `workflow/` and `util/` are tracked by the filtered sync, so an upstream change can move, rename or reorder code these hooks depend on.
Review the sync in this order.

1. Run the upstream checks and the fork checks separately, inside the pinned Go container: `make upstream-versions`, `make upstream-contract` and `make test-hack` for the upstream contract, and `go test -mod=readonly -tags=kubernetes_protomessage_one_more_release ./server/workflow` for these hooks.
2. Diff every file named in the inventory and confirm each symbol still exists or that its replacement is wired in.
3. Re-read `CreateWorkflow`, `SubmitWorkflow`, `RetryWorkflow` and `ResubmitWorkflow` and check that each still calls `prepareRun` (not Retry), `rejectConflict` before the write, and `replaceConflict` after it.
4. Check the ordering that the policy relies on: instance labelling and creator labelling, then preparation, then validation, then dry-run exits, then the conflict decisions.
5. Check the annotation ownership of Submit: the Job's controls are authoritative, and a caller-supplied value is stripped before the copy.
6. Check that hydration still precedes field cleaning in reads and watches, and that a projected page never claims fields the projection does not hold.
7. Check that list and watch still pair rows with the version they were read at, and that an unavailable or expired version falls back to Kubernetes instead of a stale hub stream.
8. Keep the fork's regression tests with their upstream counterparts when an upstream test file is merged, and add a focused test for any behaviour the sync changes.
9. Do not hand-edit generated clients, protobufs, schemas or documentation; follow [`AGENTS.md`](../AGENTS.md) instead.

`make compatibility` and `make test-hack` remain the authority for the supported upstream releases; this inventory never replaces them.
