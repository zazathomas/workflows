package workflow

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	workflowpkg "github.com/argoproj/argo-workflows/v4/pkg/apiclient/workflow"
	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	"github.com/argoproj/argo-workflows/v4/server/parameter"
	"github.com/argoproj/argo-workflows/v4/workflow/common"
)

// missingParameterContract requires a parameter neither the Job nor the run
// declares, so it is invalid wherever it is validated.
const missingParameterContract = `{"p":{"required":true}}`

// TestWorkflowPolicyEntryPoints pins the differences between the entry points
// at the policy boundary. A change to one row is a deliberate change to one
// server path, not a silent change to another.
func TestWorkflowPolicyEntryPoints(t *testing.T) {
	for _, tc := range []struct {
		name              string
		policy            workflowPolicy
		preparesRun       bool
		jobOwnsControls   bool
		validatesContract bool
		activation        runActivation
	}{
		{name: "create", policy: createWorkflowPolicy, preparesRun: true, validatesContract: true, activation: newRun},
		{name: "submit", policy: submitWorkflowPolicy, preparesRun: true, jobOwnsControls: true, validatesContract: true, activation: newRun},
		{name: "retry", policy: retryWorkflowPolicy, activation: reactivatedRun},
		{name: "resubmit", policy: resubmitWorkflowPolicy, preparesRun: true, activation: newRun},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.preparesRun, tc.policy.preparesRun)
			assert.Equal(t, tc.jobOwnsControls, tc.policy.jobOwnsControls)
			assert.Equal(t, tc.validatesContract, tc.policy.validatesContract)
			assert.Equal(t, tc.activation, tc.policy.activation)
		})
	}
}

// TestCreatePolicyKeepsAuthorControls tests that a direct create keeps the
// controls on the run itself: they are validated, become the lock, and are
// not replaced by a Job's.
func TestCreatePolicyKeepsAuthorControls(t *testing.T) {
	wf := jobRun("run-2", "", jobControlAnnotations(OnConflictReject))
	require.NoError(t, createWorkflowPolicy.prepareRun(wf, jobControlAnnotations(OnConflictReplace), nil))
	assert.Equal(t, OnConflictReject, wf.Annotations[common.AnnotationKeyOnConflict], "the run's own value wins")
	assert.Equal(t, "1", wf.Annotations[common.AnnotationKeyMaxConcurrentRuns])
	require.NotNil(t, wf.Spec.Synchronization)
	require.Len(t, wf.Spec.Synchronization.Mutexes, 1)

	// The parameter contract of the manifest is validated on create.
	wf = jobRun("run-2", "", map[string]string{parameter.ContractAnnotation: missingParameterContract})
	require.Error(t, createWorkflowPolicy.prepareRun(wf, nil, nil))
	assert.Nil(t, wf.Spec.Synchronization, "nothing is prepared from an invalid manifest")

	// An invalid control is reported too.
	wf = jobRun("run-2", "", map[string]string{common.AnnotationKeyOnConflict: "explode"})
	require.Error(t, createWorkflowPolicy.prepareRun(wf, nil, nil))
}

// TestSubmitPolicyJobOwnsControls tests that a submission takes the controls
// from the Job, not from the run: a caller cannot turn on a policy or raise
// the cap for a Job that omits it.
func TestSubmitPolicyJobOwnsControls(t *testing.T) {
	wf := jobRun("", "", map[string]string{
		common.AnnotationKeyOnConflict:        OnConflictQueue,
		common.AnnotationKeyMaxConcurrentRuns: "9",
		"unrelated.argoproj.io/thing":         "kept",
	})
	job := jobControlAnnotations(OnConflictReplace)
	job["unrelated.argoproj.io/other"] = "not copied"
	require.NoError(t, submitWorkflowPolicy.prepareRun(wf, job, nil))
	assert.Equal(t, OnConflictReplace, wf.Annotations[common.AnnotationKeyOnConflict], "the Job's policy replaces the caller's")
	assert.Equal(t, "1", wf.Annotations[common.AnnotationKeyMaxConcurrentRuns], "the Job's cap replaces the caller's")
	assert.Equal(t, "kept", wf.Annotations["unrelated.argoproj.io/thing"], "unrelated annotations are untouched")
	assert.NotContains(t, wf.Annotations, "unrelated.argoproj.io/other")
	require.Len(t, wf.Spec.Synchronization.Mutexes, 1)

	// A Job that omits the controls leaves none on the run.
	wf = jobRun("", "", map[string]string{
		common.AnnotationKeyOnConflict:        OnConflictReplace,
		common.AnnotationKeyMaxConcurrentRuns: "3",
	})
	require.NoError(t, submitWorkflowPolicy.prepareRun(wf, nil, nil))
	assert.NotContains(t, wf.Annotations, common.AnnotationKeyOnConflict)
	assert.NotContains(t, wf.Annotations, common.AnnotationKeyMaxConcurrentRuns)
	assert.Nil(t, wf.Spec.Synchronization, "the caller's cap is not injected as a lock")

	// The Job's parameter contract is validated against the run's parameters.
	wf = jobRun("", "", nil)
	require.Error(t, submitWorkflowPolicy.prepareRun(wf, map[string]string{parameter.ContractAnnotation: missingParameterContract}, nil))
}

// TestRetryPolicyPreparesNothing tests that a retry re-activates a run in
// place: it never prepares the run and never validates it again, so an
// invalid annotation or contract on the stored run is left to the conflict
// check.
func TestRetryPolicyPreparesNothing(t *testing.T) {
	wf := jobRun("run-1", wfv1.WorkflowFailed, map[string]string{
		common.AnnotationKeyOnConflict: "explode",
		parameter.ContractAnnotation:   missingParameterContract,
	})
	require.NoError(t, retryWorkflowPolicy.prepareRun(wf, jobControlAnnotations(OnConflictReplace), nil))
	assert.Equal(t, "explode", wf.Annotations[common.AnnotationKeyOnConflict], "the stored annotation is left as it is")
	assert.NotContains(t, wf.Annotations, common.AnnotationKeyMaxConcurrentRuns)
	assert.Nil(t, wf.Spec.Synchronization)
}

// TestResubmitPolicySkipsParameterContract tests that a resubmit prepares the
// run's controls but does not validate its parameter contract, which was
// validated when the original run was created.
func TestResubmitPolicySkipsParameterContract(t *testing.T) {
	wf := jobRun("run-1", wfv1.WorkflowFailed, map[string]string{
		parameter.ContractAnnotation:          missingParameterContract,
		common.AnnotationKeyMaxConcurrentRuns: "1",
	})
	require.NoError(t, resubmitWorkflowPolicy.prepareRun(wf, nil, nil))
	require.NotNil(t, wf.Spec.Synchronization, "the run's controls are still prepared")

	// The controls themselves are validated.
	wf = jobRun("run-1", wfv1.WorkflowFailed, map[string]string{common.AnnotationKeyOnConflict: "explode"})
	require.Error(t, resubmitWorkflowPolicy.prepareRun(wf, nil, nil))
}

// TestSubmitPolicyStripsWorkflowMetadataControls tests through the server that
// the controls in a CronWorkflow's workflowMetadata are caller-supplied: the
// CronWorkflow's own annotations own the policy, so the metadata controls are
// stripped and cannot replace a run.
func TestSubmitPolicyStripsWorkflowMetadataControls(t *testing.T) {
	cron := &wfv1.CronWorkflow{
		ObjectMeta: metav1.ObjectMeta{Name: jobName, Namespace: jobNamespace},
		Spec: wfv1.CronWorkflowSpec{
			Schedules: []string{"0 * * * *"},
			WorkflowSpec: wfv1.WorkflowSpec{
				Entrypoint: jobSpec.Entrypoint,
				Templates:  jobSpec.Templates,
			},
			WorkflowMetadata: &metav1.ObjectMeta{Annotations: map[string]string{
				common.AnnotationKeyOnConflict:        OnConflictReplace,
				common.AnnotationKeyMaxConcurrentRuns: "1",
			}},
		},
	}
	running := jobRun("run-0", wfv1.WorkflowRunning, nil)
	running.Labels[common.LabelKeyCronWorkflow] = jobName
	server, ctx, wfClient := newJobServer(t, cron, running)

	wf, err := server.SubmitWorkflow(ctx, &workflowpkg.WorkflowSubmitRequest{Namespace: jobNamespace, ResourceKind: "CronWorkflow", ResourceName: jobName})
	require.NoError(t, err)
	assert.NotContains(t, wf.Annotations, common.AnnotationKeyOnConflict, "the caller-supplied policy is stripped")
	assert.NotContains(t, wf.Annotations, common.AnnotationKeyMaxConcurrentRuns)
	assert.Nil(t, wf.Spec.Synchronization)
	assertNotStopped(t, getRun(t, ctx, wfClient, running.Name))
}

// TestSubmitPolicyValidatesJobContract tests through the server that an
// invalid contract on the submitted Job fails the submission with
// InvalidArgument and creates nothing.
func TestSubmitPolicyValidatesJobContract(t *testing.T) {
	objects := jobFixture(OnConflictQueue)
	objects[0].(*wfv1.WorkflowTemplate).Annotations[parameter.ContractAnnotation] = missingParameterContract
	server, ctx, wfClient := newJobServer(t, objects...)

	_, err := server.SubmitWorkflow(ctx, &workflowpkg.WorkflowSubmitRequest{Namespace: jobNamespace, ResourceKind: "WorkflowTemplate", ResourceName: jobName})
	require.Error(t, err)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	list, err := wfClient.ArgoprojV1alpha1().Workflows(jobNamespace).List(ctx, metav1.ListOptions{})
	require.NoError(t, err)
	assert.Len(t, list.Items, 1, "nothing was created")
}

// TestResubmitPolicyLeavesContractToOriginalRun tests through the server that
// a resubmit of a run whose stored contract is now invalid still succeeds, as
// the run was validated when it was created.
func TestResubmitPolicyLeavesContractToOriginalRun(t *testing.T) {
	objects := jobFixture(OnConflictQueue)
	objects[1].(*wfv1.Workflow).Annotations[parameter.ContractAnnotation] = missingParameterContract
	server, ctx, _ := newJobServer(t, objects...)

	wf, err := server.ResubmitWorkflow(ctx, &workflowpkg.WorkflowResubmitRequest{Namespace: jobNamespace, Name: "run-1"})
	require.NoError(t, err)
	assert.Contains(t, wf.Annotations, parameter.ContractAnnotation, "the contract is carried over, not revalidated")
}

// TestSubmitPolicySkippedByDryRun tests that a dry-run submission prepares the
// run but resolves no conflict: it neither stops nor is refused by an
// existing run.
func TestSubmitPolicySkippedByDryRun(t *testing.T) {
	running := jobRun("run-0", wfv1.WorkflowRunning, nil)
	server, ctx, wfClient := newJobServer(t, jobFixture(OnConflictReject, running)...)

	wf, err := server.SubmitWorkflow(ctx, &workflowpkg.WorkflowSubmitRequest{
		Namespace:     jobNamespace,
		ResourceKind:  "WorkflowTemplate",
		ResourceName:  jobName,
		SubmitOptions: &wfv1.SubmitOpts{DryRun: true},
	})
	require.NoError(t, err)
	assert.Equal(t, OnConflictReject, wf.Annotations[common.AnnotationKeyOnConflict], "the dry run returns the prepared run")
	assert.NotContains(t, wf.Annotations, ReplaceWarningAnnotation)
	assertNotStopped(t, getRun(t, ctx, wfClient, running.Name))
	list, err := wfClient.ArgoprojV1alpha1().Workflows(jobNamespace).List(ctx, metav1.ListOptions{})
	require.NoError(t, err)
	assert.Len(t, list.Items, 2, "the dry run created nothing")
}
