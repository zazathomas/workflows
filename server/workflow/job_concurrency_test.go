package workflow

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"

	workflowpkg "github.com/argoproj/argo-workflows/v4/pkg/apiclient/workflow"
	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	wffake "github.com/argoproj/argo-workflows/v4/pkg/client/clientset/versioned/fake"
	"github.com/argoproj/argo-workflows/v4/server/auth"
	authtypes "github.com/argoproj/argo-workflows/v4/server/auth/types"
	"github.com/argoproj/argo-workflows/v4/server/clusterworkflowtemplate"
	"github.com/argoproj/argo-workflows/v4/server/workflowtemplate"
	"github.com/argoproj/argo-workflows/v4/util/instanceid"
	"github.com/argoproj/argo-workflows/v4/util/logging"
	"github.com/argoproj/argo-workflows/v4/workflow/common"
)

const (
	jobNamespace = "ns"
	jobName      = "tpl"
)

var jobSpec = wfv1.WorkflowSpec{
	Entrypoint: "whalesay",
	Templates: []wfv1.Template{
		{Name: "whalesay", Container: &corev1.Container{Image: "docker/whalesay:latest", Command: []string{"cowsay"}}},
	},
}

func jobWorkflow(annotations map[string]string, labels map[string]string) *wfv1.Workflow {
	return &wfv1.Workflow{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "run-1",
			Namespace:   jobNamespace,
			UID:         types.UID("uid-1"),
			Annotations: annotations,
			Labels:      labels,
		},
	}
}

// jobRun is a run of the Job, in the given phase.
func jobRun(name string, phase wfv1.WorkflowPhase, annotations map[string]string) *wfv1.Workflow {
	wf := &wfv1.Workflow{
		ObjectMeta: metav1.ObjectMeta{
			Name:        name,
			Namespace:   jobNamespace,
			UID:         types.UID("uid-" + name),
			Annotations: annotations,
			Labels:      map[string]string{common.LabelKeyWorkflowTemplate: jobName},
		},
		Spec:   jobSpec,
		Status: wfv1.WorkflowStatus{Phase: phase},
	}
	return wf
}

// jobControlAnnotations returns the Job control annotations for a policy.
func jobControlAnnotations(policy string) map[string]string {
	return map[string]string{
		common.AnnotationKeyMaxConcurrentRuns: "1",
		common.AnnotationKeyOnConflict:        policy,
	}
}

// newJobServer returns a workflow server backed by a fake clientset holding
// objects, with the caller's clients in the context. The fake fills in the
// names of runs created with generateName, as the API server does.
func newJobServer(t *testing.T, objects ...runtime.Object) (*workflowServer, context.Context, *wffake.Clientset) {
	wfClient := wffake.NewSimpleClientset(objects...)
	wfClient.PrependReactor("create", "workflows", generateNameReactor)
	kubeClient := fake.NewClientset()
	ctx := logging.TestContext(t.Context())
	ctx = context.WithValue(ctx, auth.WfKey, wfClient)
	ctx = context.WithValue(ctx, auth.KubeKey, kubeClient)
	ctx = context.WithValue(ctx, auth.ClaimsKey, &authtypes.Claims{Claims: jwt.Claims{Subject: "my-sub"}})
	server := NewServer(ctx, instanceid.NewService(""), nil, nil, wfClient, nil, nil, workflowtemplate.NewClientStore(), clusterworkflowtemplate.NewClientStore(), nil, nil, nil)
	return server.(*workflowServer), ctx, wfClient
}

func getRun(t *testing.T, ctx context.Context, wfClient *wffake.Clientset, name string) *wfv1.Workflow {
	t.Helper()
	current, err := wfClient.ArgoprojV1alpha1().Workflows(jobNamespace).Get(ctx, name, metav1.GetOptions{})
	require.NoError(t, err)
	return current
}

func assertNotStopped(t *testing.T, wf *wfv1.Workflow) {
	t.Helper()
	assert.Empty(t, wf.Spec.Shutdown, "%s was not stopped", wf.Name)
}

func TestInjectConcurrency(t *testing.T) {
	// A limit of one injects the workflow mutex.
	wf := jobWorkflow(map[string]string{common.AnnotationKeyMaxConcurrentRuns: "1"},
		map[string]string{common.LabelKeyWorkflowTemplate: "tpl"})
	require.NoError(t, injectConcurrency(wf))
	require.NotNil(t, wf.Spec.Synchronization)
	require.Len(t, wf.Spec.Synchronization.Mutexes, 1)
	assert.Equal(t, "job-wt-tpl", wf.Spec.Synchronization.Mutexes[0].Name)

	// The mutex matches the Job identity the dispatcher counts (the claim
	// label prefix "wt-").
	assert.Contains(t, wf.Spec.Synchronization.Mutexes[0].Name, "wt-tpl")

	// No annotation: nothing injected.
	wf = jobWorkflow(nil, nil)
	require.NoError(t, injectConcurrency(wf))
	assert.Nil(t, wf.Spec.Synchronization)

	// A larger limit adds a semaphore and preserves existing locks.
	wf = jobWorkflow(map[string]string{common.AnnotationKeyMaxConcurrentRuns: "3"}, nil)
	wf.Spec.Synchronization = &wfv1.Synchronization{Mutexes: []*wfv1.Mutex{{Name: "author-lock"}}}
	require.NoError(t, injectConcurrency(wf))
	require.Len(t, wf.Spec.Synchronization.Mutexes, 1)
	assert.Equal(t, "author-lock", wf.Spec.Synchronization.Mutexes[0].Name)
	require.Len(t, wf.Spec.Synchronization.Semaphores, 1)
	assert.Equal(t, JobConcurrencyConfigMap, wf.Spec.Synchronization.Semaphores[0].ConfigMapKeyRef.Name)
	assert.Equal(t, "job-wf-run-1", wf.Spec.Synchronization.Semaphores[0].ConfigMapKeyRef.Key)

	// An invalid annotation is rejected.
	wf = jobWorkflow(map[string]string{common.AnnotationKeyMaxConcurrentRuns: "three"}, nil)
	assert.Error(t, injectConcurrency(wf))
	wf = jobWorkflow(map[string]string{common.AnnotationKeyOnConflict: "explode"}, nil)
	assert.Error(t, injectConcurrency(wf))
}

func TestJobMutexName(t *testing.T) {
	wf := jobWorkflow(nil, map[string]string{common.LabelKeyWorkflowTemplate: "tpl"})
	assert.Equal(t, "job-wt-tpl", jobMutexName(wf))
	wf.Labels = map[string]string{common.LabelKeyClusterWorkflowTemplate: "ctpl"}
	assert.Equal(t, "job-cwt-ctpl", jobMutexName(wf))
	wf.Labels = map[string]string{common.LabelKeyCronWorkflow: "cron"}
	assert.Equal(t, "job-cron-cron", jobMutexName(wf))

	// A workflow without a Job label is its own Job, named after the
	// workflow, or after its generateName while it has no name yet.
	wf.Labels = nil
	assert.Equal(t, "job-wf-run-1", jobMutexName(wf))
	wf.Name = ""
	wf.GenerateName = "run-"
	assert.Equal(t, "job-wf-run-", jobMutexName(wf))
}

func TestCopyJobAnnotations(t *testing.T) {
	wf := jobWorkflow(nil, nil)
	src := map[string]string{
		common.AnnotationKeyMaxConcurrentRuns: "2",
		common.AnnotationKeyOnConflict:        "replace",
		"unrelated.argoproj.io/thing":         "kept out",
	}
	copyJobAnnotations(wf, src)
	assert.Equal(t, "2", wf.Annotations[common.AnnotationKeyMaxConcurrentRuns])
	assert.Equal(t, "replace", wf.Annotations[common.AnnotationKeyOnConflict])
	assert.NotContains(t, wf.Annotations, "unrelated.argoproj.io/thing")

	// The workflow's own values win over the Job's.
	wf = jobWorkflow(map[string]string{common.AnnotationKeyOnConflict: "reject"}, nil)
	copyJobAnnotations(wf, src)
	assert.Equal(t, "reject", wf.Annotations[common.AnnotationKeyOnConflict])
}

func TestPrepareJobRun(t *testing.T) {
	// The Job's annotations are copied onto the run and become its lock.
	wf := jobWorkflow(nil, map[string]string{common.LabelKeyWorkflowTemplate: "tpl"})
	require.NoError(t, prepareJobRun(wf, jobControlAnnotations(OnConflictReject)))
	assert.Equal(t, "reject", wf.Annotations[common.AnnotationKeyOnConflict])
	assert.Equal(t, "1", wf.Annotations[common.AnnotationKeyMaxConcurrentRuns])
	require.Len(t, wf.Spec.Synchronization.Mutexes, 1)

	// A run without a Job (a resubmit) keeps its own annotations, and a
	// lock it already carries is not duplicated.
	wf = jobWorkflow(jobControlAnnotations(OnConflictReplace), map[string]string{common.LabelKeyWorkflowTemplate: "tpl"})
	require.NoError(t, injectConcurrency(wf))
	require.NoError(t, prepareJobRun(wf, nil))
	assert.Equal(t, "replace", wf.Annotations[common.AnnotationKeyOnConflict])
	require.Len(t, wf.Spec.Synchronization.Mutexes, 1)

	wf = jobWorkflow(map[string]string{common.AnnotationKeyOnConflict: "explode"}, nil)
	assert.Error(t, prepareJobRun(wf, nil))
}

// entryPoint is a way of starting a run of the Job through the server.
type entryPoint struct {
	name string
	// call starts a run.
	call func(t *testing.T, server *workflowServer, ctx context.Context) (*wfv1.Workflow, error)
	// created is the number of runs the entry point adds when it succeeds.
	created int
}

// jobEntryPoints returns the ways of starting a run of the Job through the
// server. The Job's policy is carried by the fixtures (jobFixture) or, for a
// direct create, by the workflow itself.
func jobEntryPoints(policy string) []entryPoint {
	return []entryPoint{
		{
			name: "create",
			call: func(t *testing.T, server *workflowServer, ctx context.Context) (*wfv1.Workflow, error) {
				wf := jobRun("run-2", "", jobControlAnnotations(policy))
				return server.CreateWorkflow(ctx, &workflowpkg.WorkflowCreateRequest{Namespace: jobNamespace, Workflow: wf})
			},
			created: 1,
		},
		{
			name: "submit",
			call: func(t *testing.T, server *workflowServer, ctx context.Context) (*wfv1.Workflow, error) {
				return server.SubmitWorkflow(ctx, &workflowpkg.WorkflowSubmitRequest{Namespace: jobNamespace, ResourceKind: "WorkflowTemplate", ResourceName: jobName})
			},
			created: 1,
		},
		{
			name: "resubmit",
			call: func(t *testing.T, server *workflowServer, ctx context.Context) (*wfv1.Workflow, error) {
				return server.ResubmitWorkflow(ctx, &workflowpkg.WorkflowResubmitRequest{Namespace: jobNamespace, Name: "run-1"})
			},
			created: 1,
		},
		{
			name: "retry",
			call: func(t *testing.T, server *workflowServer, ctx context.Context) (*wfv1.Workflow, error) {
				return server.RetryWorkflow(ctx, &workflowpkg.WorkflowRetryRequest{Namespace: jobNamespace, Name: "run-1"})
			},
			created: 0,
		},
	}
}

// jobFixture returns the objects of a Job with the given policy: the
// WorkflowTemplate the submit entry point uses, the failed run the resubmit
// and retry entry points use, and the given active runs.
func jobFixture(policy string, active ...*wfv1.Workflow) []runtime.Object {
	objects := []runtime.Object{
		&wfv1.WorkflowTemplate{
			ObjectMeta: metav1.ObjectMeta{Name: jobName, Namespace: jobNamespace, Annotations: jobControlAnnotations(policy)},
			Spec:       wfv1.WorkflowSpec{Templates: jobSpec.Templates, Entrypoint: jobSpec.Entrypoint},
		},
		jobRun("run-1", wfv1.WorkflowFailed, jobControlAnnotations(policy)),
	}
	for _, wf := range active {
		objects = append(objects, wf)
	}
	return objects
}

func TestOnConflictPolicies(t *testing.T) {
	running := jobRun("run-0", wfv1.WorkflowRunning, nil)
	for _, policy := range []string{OnConflictQueue, OnConflictReplace} {
		for _, entry := range jobEntryPoints(policy) {
			t.Run(entry.name+" "+policy, func(t *testing.T) {
				server, ctx, wfClient := newJobServer(t, jobFixture(policy, running)...)
				wf, err := entry.call(t, server, ctx)
				require.NoError(t, err, "%s must succeed with on-conflict=%s", entry.name, policy)
				require.NotNil(t, wf)
				assert.NotContains(t, wf.Annotations, ReplaceWarningAnnotation, "a complete replacement raises no warning")

				list, err := wfClient.ArgoprojV1alpha1().Workflows(jobNamespace).List(ctx, metav1.ListOptions{})
				require.NoError(t, err)
				assert.Len(t, list.Items, 2+entry.created)

				switch policy {
				case OnConflictReplace:
					assert.Equal(t, wfv1.ShutdownStrategyStop, getRun(t, ctx, wfClient, "run-0").Spec.Shutdown, "the previous run was stopped (onExit handlers still run)")
				default:
					assertNotStopped(t, getRun(t, ctx, wfClient, "run-0"))
				}
				if entry.name == "retry" {
					assert.Equal(t, wfv1.WorkflowUnknown, getRun(t, ctx, wfClient, "run-1").Status.Phase, "the failed run was retried")
				}
			})
		}
	}

	t.Run("reject", func(t *testing.T) {
		for _, entry := range jobEntryPoints(OnConflictReject) {
			t.Run(entry.name, func(t *testing.T) {
				server, ctx, wfClient := newJobServer(t, jobFixture(OnConflictReject, running)...)
				wf, err := entry.call(t, server, ctx)
				require.Error(t, err)
				assert.Nil(t, wf)
				assert.Equal(t, codes.AlreadyExists, status.Code(err))
				assert.Contains(t, err.Error(), "a run of this Job is already active (run-0)")
				assertNotStopped(t, getRun(t, ctx, wfClient, "run-0"))

				// Nothing was created or changed.
				list, err := wfClient.ArgoprojV1alpha1().Workflows(jobNamespace).List(ctx, metav1.ListOptions{})
				require.NoError(t, err)
				assert.Len(t, list.Items, 2)
				assert.Equal(t, wfv1.WorkflowFailed, getRun(t, ctx, wfClient, "run-1").Status.Phase, "the failed run was not retried")
			})
		}
	})
}

// TestOnConflictReplaceFailure tests that a run on-conflict=replace could not
// stop is reported on the returned workflow, and only there.
func TestOnConflictReplaceFailure(t *testing.T) {
	old := jobRun("run-old", wfv1.WorkflowRunning, nil)
	stuck := jobRun("run-stuck", wfv1.WorkflowRunning, nil)
	for _, entry := range jobEntryPoints(OnConflictReplace) {
		t.Run(entry.name, func(t *testing.T) {
			server, ctx, wfClient := newJobServer(t, jobFixture(OnConflictReplace, old, stuck)...)
			// The caller may not stop run-stuck, e.g. it lacks patch on it.
			wfClient.PrependReactor("patch", "workflows", func(action ktesting.Action) (bool, runtime.Object, error) {
				if action.(ktesting.PatchAction).GetName() == stuck.Name {
					return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: "argoproj.io", Resource: "workflows"}, stuck.Name, errors.New("user \"my-sub\" cannot patch resource \"workflows\""))
				}
				return false, nil, nil
			})

			wf, err := entry.call(t, server, ctx)
			require.NoError(t, err, "replace is best-effort: the request still succeeds")
			require.NotNil(t, wf)
			require.Contains(t, wf.Annotations, ReplaceWarningAnnotation)
			assert.Contains(t, wf.Annotations[ReplaceWarningAnnotation], "1 of 2 previous runs of this Job could not be stopped")
			assert.Contains(t, wf.Annotations[ReplaceWarningAnnotation], "run-stuck")
			assert.Contains(t, wf.Annotations[ReplaceWarningAnnotation], "cannot patch resource")
			assert.NotContains(t, wf.Annotations[ReplaceWarningAnnotation], "run-old")

			// The other run was stopped, and the warning is not persisted.
			assert.Equal(t, wfv1.ShutdownStrategyStop, getRun(t, ctx, wfClient, old.Name).Spec.Shutdown)
			assertNotStopped(t, getRun(t, ctx, wfClient, stuck.Name))
			assert.NotContains(t, getRun(t, ctx, wfClient, wf.Name).Annotations, ReplaceWarningAnnotation)
		})
	}
}

func TestOnConflictRejectIgnoresFinishedRuns(t *testing.T) {
	// Only Running and Pending runs conflict; finished ones do not.
	finished := jobRun("run-old", wfv1.WorkflowSucceeded, nil)
	for _, entry := range jobEntryPoints(OnConflictReject) {
		t.Run(entry.name, func(t *testing.T) {
			server, ctx, _ := newJobServer(t, jobFixture(OnConflictReject, finished)...)
			_, err := entry.call(t, server, ctx)
			require.NoError(t, err)
		})
	}
}

func TestOnConflictNeedsJobLabel(t *testing.T) {
	// A workflow created without a Job label is its own Job: nothing conflicts.
	server, ctx, wfClient := newJobServer(t, jobRun("run-0", wfv1.WorkflowRunning, nil))
	wf := &wfv1.Workflow{
		ObjectMeta: metav1.ObjectMeta{Name: "run-2", Namespace: jobNamespace, Annotations: jobControlAnnotations(OnConflictReject)},
		Spec:       jobSpec,
	}
	created, err := server.CreateWorkflow(ctx, &workflowpkg.WorkflowCreateRequest{Namespace: jobNamespace, Workflow: wf})
	require.NoError(t, err)
	assert.Equal(t, "run-2", created.Name)
	assertNotStopped(t, getRun(t, ctx, wfClient, "run-0"))
}

func TestOnConflictSkippedByDryRun(t *testing.T) {
	// A dry run validates the manifest only: it is neither refused by nor
	// stops an existing run.
	server, ctx, wfClient := newJobServer(t, jobFixture(OnConflictReject, jobRun("run-0", wfv1.WorkflowRunning, nil))...)
	for _, policy := range []string{OnConflictReject, OnConflictReplace} {
		wf := jobRun("run-2", "", jobControlAnnotations(policy))
		dry, err := server.CreateWorkflow(ctx, &workflowpkg.WorkflowCreateRequest{
			Namespace:     jobNamespace,
			Workflow:      wf,
			CreateOptions: &metav1.CreateOptions{DryRun: []string{"All"}},
		})
		require.NoError(t, err, policy)
		assert.Equal(t, policy, dry.Annotations[common.AnnotationKeyOnConflict])
		assert.NotContains(t, dry.Annotations, ReplaceWarningAnnotation)
	}
	assertNotStopped(t, getRun(t, ctx, wfClient, "run-0"))
	list, err := wfClient.ArgoprojV1alpha1().Workflows(jobNamespace).List(ctx, metav1.ListOptions{})
	require.NoError(t, err)
	assert.Len(t, list.Items, 2, "the dry runs created nothing")
}

func TestOnConflictRejectReportsInvalidPolicy(t *testing.T) {
	// A retry validates the annotations of the run it re-activates; the
	// other entry points already validated them when the run was created.
	invalid := jobRun("run-1", wfv1.WorkflowFailed, map[string]string{common.AnnotationKeyOnConflict: "explode"})
	server, ctx, _ := newJobServer(t, invalid)
	_, err := server.RetryWorkflow(ctx, &workflowpkg.WorkflowRetryRequest{Namespace: jobNamespace, Name: "run-1"})
	require.Error(t, err)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	assert.Contains(t, err.Error(), common.AnnotationKeyOnConflict)
}

func TestListRunningWorkflowsOfJob(t *testing.T) {
	now := metav1.Now()
	older := jobRun("run-old", wfv1.WorkflowRunning, nil)
	older.CreationTimestamp = now
	pending := jobRun("run-pending", wfv1.WorkflowPending, nil)
	pending.CreationTimestamp = now
	newer := jobRun("run-new", wfv1.WorkflowRunning, nil)
	newer.CreationTimestamp = metav1.NewTime(now.Add(time.Minute))
	_, ctx, _ := newJobServer(t, older, newer, pending)
	wfClient := auth.GetWfClient(ctx)

	run := jobRun("run-1", "", nil)
	run.CreationTimestamp = now

	// A new run supersedes only the runs created before it.
	running, err := listRunningWorkflowsOfJob(ctx, wfClient, run, newRun)
	require.NoError(t, err)
	require.Len(t, running, 2)
	assert.ElementsMatch(t, []string{"run-old", "run-pending"}, runNamesOf(running))

	// A retried run keeps its name and creation time, and supersedes every
	// other active run.
	running, err = listRunningWorkflowsOfJob(ctx, wfClient, run, reactivatedRun)
	require.NoError(t, err)
	require.Len(t, running, 3)
	assert.ElementsMatch(t, []string{"run-new", "run-old", "run-pending"}, runNamesOf(running))

	// A run with no Job label has no conflicts.
	running, err = listRunningWorkflowsOfJob(ctx, wfClient, jobWorkflow(nil, nil), newRun)
	require.NoError(t, err)
	assert.Empty(t, running)
}

func runNamesOf(running []wfv1.Workflow) []string {
	names := make([]string, len(running))
	for i := range running {
		names[i] = running[i].Name
	}
	return names
}
