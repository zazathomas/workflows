package workflow

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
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
	server, ctx := newJobServerWithClient(t, wfClient, "")
	return server, ctx, wfClient
}

// newJobServerWithClient returns a workflow server of the given controller
// instance whose caller reaches Kubernetes through wfClient.
func newJobServerWithClient(t *testing.T, wfClient *wffake.Clientset, instanceID string) (*workflowServer, context.Context) {
	kubeClient := fake.NewClientset()
	ctx := logging.TestContext(t.Context())
	ctx = context.WithValue(ctx, auth.WfKey, wfClient)
	ctx = context.WithValue(ctx, auth.KubeKey, kubeClient)
	ctx = context.WithValue(ctx, auth.ClaimsKey, &authtypes.Claims{Claims: jwt.Claims{Subject: "my-sub"}})
	server := NewServer(ctx, instanceid.NewService(instanceID), nil, nil, wfClient, nil, nil, workflowtemplate.NewClientStore(), clusterworkflowtemplate.NewClientStore(), nil, nil, nil)
	return server.(*workflowServer), ctx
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

func TestReplaceWarningBudget(t *testing.T) {
	for _, body := range []string{strings.Repeat("x", jobConflictMessageLimit), strings.Repeat("界", 1024), strings.Repeat("a", 10000)} {
		wf := &wfv1.Workflow{}
		setReplaceWarning(wf, body)
		warning := wf.Annotations[ReplaceWarningAnnotation]
		require.LessOrEqual(t, len(warning), jobConflictMessageLimit)
		require.True(t, utf8.ValidString(warning))
		if len(body) == jobConflictMessageLimit {
			require.Equal(t, body, warning)
		} else {
			require.True(t, strings.HasSuffix(warning, " (truncated)"))
		}
	}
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
	// UIDs as the API server assigns them. They order two runs created in the
	// same second.
	const (
		lowUID  types.UID = "1c62f6c9-07c4-46b0-8fd1-2eefb5f8f5a1"
		runUID  types.UID = "5b0d1e7a-3f4c-4e2a-9b1d-000000000003"
		highUID types.UID = "9a4be3d2-5b4a-4a3b-9d0e-7c6f1a2b3d4c"
	)
	older := jobRun("run-older", wfv1.WorkflowRunning, nil)
	older.CreationTimestamp = metav1.NewTime(now.Add(-time.Second))
	older.UID = highUID
	// Created in the same second as the run, with a UID that comes before
	// the run's own.
	previous := jobRun("run-previous", wfv1.WorkflowPending, nil)
	previous.CreationTimestamp = now
	previous.UID = lowUID
	// Created in the same second with a UID that comes after the run's own:
	// it won the tie, so the run does not supersede it.
	tied := jobRun("run-tied", wfv1.WorkflowRunning, nil)
	tied.CreationTimestamp = now
	tied.UID = highUID
	// Created in the same second with no UID to order it by.
	unordered := jobRun("run-unordered", wfv1.WorkflowRunning, nil)
	unordered.UID = ""
	unordered.CreationTimestamp = now
	newer := jobRun("run-newer", wfv1.WorkflowRunning, nil)
	newer.CreationTimestamp = metav1.NewTime(now.Add(time.Minute))
	newer.UID = lowUID
	_, ctx, _ := newJobServer(t, older, previous, tied, unordered, newer)
	wfClient := auth.GetWfClient(ctx)

	run := jobRun("run-1", "", nil)
	run.CreationTimestamp = now
	run.UID = runUID

	// A new run supersedes the runs that come before it: the ones created
	// earlier, and the ones created in the same second whose UID comes before
	// its own, or that have no UID. The runs created after it, later or in the
	// same second with a greater UID, won a race against it and are left alone.
	running, err := listRunningWorkflowsOfJob(ctx, wfClient, run, newRun)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"run-older", "run-previous", "run-unordered"}, runNamesOf(running))

	// A retried run keeps the name, creation time and UID of the run it
	// retried, and supersedes every other active run, whatever their creation
	// times and UIDs.
	running, err = listRunningWorkflowsOfJob(ctx, wfClient, run, reactivatedRun)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"run-older", "run-previous", "run-tied", "run-unordered", "run-newer"}, runNamesOf(running))

	// A run that is not created yet, as in the on-conflict check before
	// create, is not placed in the order even when the request carries a
	// creation time and a UID: every other active run conflicts with it.
	requested := jobRun("run-1", "", nil)
	requested.CreationTimestamp = metav1.NewTime(now.Add(-time.Hour))
	requested.UID = highUID
	running, err = listRunningWorkflowsOfJob(ctx, wfClient, requested, requestedRun)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"run-older", "run-previous", "run-tied", "run-unordered", "run-newer"}, runNamesOf(running))

	// A created run without a creation time is not placed in the order
	// either.
	running, err = listRunningWorkflowsOfJob(ctx, wfClient, jobRun("run-1", "", nil), newRun)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"run-older", "run-previous", "run-tied", "run-unordered", "run-newer"}, runNamesOf(running))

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

func TestOnConflictRejectIgnoresRequestedMetadata(t *testing.T) {
	// A workflow manifest can carry a creation time and a UID. They do not
	// place the run in the order of the created runs, where the active run
	// would come after it and no longer conflict: the API server assigns both
	// when it creates the run. The request is refused as any other is.
	active := jobRun("run-0", wfv1.WorkflowRunning, nil)
	active.CreationTimestamp = metav1.NewTime(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	for _, requested := range []struct {
		name string
		edit func(wf *wfv1.Workflow)
	}{
		{
			name: "an earlier creation time",
			edit: func(wf *wfv1.Workflow) {
				wf.CreationTimestamp = metav1.NewTime(active.CreationTimestamp.Add(-time.Hour))
			},
		},
		{
			name: "the same creation time and a greater UID",
			edit: func(wf *wfv1.Workflow) {
				wf.CreationTimestamp = active.CreationTimestamp
				wf.UID = "ffffffff-ffff-ffff-ffff-ffffffffffff"
			},
		},
	} {
		t.Run(requested.name, func(t *testing.T) {
			server, ctx, wfClient := newJobServer(t, jobFixture(OnConflictReject, active)...)
			wf := jobRun("run-2", "", jobControlAnnotations(OnConflictReject))
			requested.edit(wf)
			_, err := server.CreateWorkflow(ctx, &workflowpkg.WorkflowCreateRequest{Namespace: jobNamespace, Workflow: wf})
			require.Error(t, err)
			assert.Equal(t, codes.AlreadyExists, status.Code(err))
			assertNotStopped(t, getRun(t, ctx, wfClient, active.Name))
			list, err := wfClient.ArgoprojV1alpha1().Workflows(jobNamespace).List(ctx, metav1.ListOptions{})
			require.NoError(t, err)
			assert.Len(t, list.Items, 2, "nothing was created")
		})
	}
}

// listTheseRuns serves every list of workflows from the given runs and
// honors the label selector of the request, which the fake client ignores.
// A reactor must not call back into its own client, which stays locked
// while it runs the reactors, so the runs are given to it up front.
func listTheseRuns(wfClient *wffake.Clientset, runs ...runtime.Object) {
	wfClient.PrependReactor("list", "workflows", func(action ktesting.Action) (bool, runtime.Object, error) {
		selector := action.(ktesting.ListAction).GetListRestrictions().Labels
		list := &wfv1.WorkflowList{}
		for _, run := range runs {
			wf, ok := run.(*wfv1.Workflow)
			if !ok {
				continue
			}
			if selector == nil || selector.Matches(labels.Set(wf.Labels)) {
				list.Items = append(list.Items, *wf.DeepCopy())
			}
		}
		return true, list, nil
	})
}

func TestOnConflictIsolatesControllerInstances(t *testing.T) {
	// A server manages only the runs of its controller instance. A run of
	// the same Job under another instance, or under any instance for a server
	// without one, is not a conflict: it neither stops a new run nor makes
	// the server refuse one.
	foreign := jobRun("run-foreign", wfv1.WorkflowRunning, nil)
	foreign.Labels[common.LabelKeyControllerInstanceID] = "other-instance"
	for _, policy := range []string{OnConflictReject, OnConflictReplace} {
		for _, serverKind := range []struct {
			name       string
			instanceID string
		}{
			{name: "a server without an instance ID", instanceID: ""},
			{name: "a server with an instance ID", instanceID: "my-instance"},
		} {
			t.Run(policy+" by "+serverKind.name, func(t *testing.T) {
				runs := jobFixture(policy, foreign)
				wfClient := wffake.NewSimpleClientset(runs...)
				server, ctx := newJobServerWithClient(t, wfClient, serverKind.instanceID)
				listTheseRuns(wfClient, runs...)
				_, err := server.CreateWorkflow(ctx, &workflowpkg.WorkflowCreateRequest{
					Namespace: jobNamespace,
					Workflow:  jobRun("run-2", "", jobControlAnnotations(policy)),
				})
				require.NoError(t, err, "a run under another controller instance is no conflict")
				assertNotStopped(t, getRun(t, ctx, wfClient, foreign.Name))
			})
		}
	}
}

// runStamp is the identity a jobStore gives the run a server creates.
type runStamp struct {
	created metav1.Time
	uid     types.UID
}

// jobStore is the backing state that independent servers share in the
// simultaneous-submission tests: one store the servers reach through their
// own clients, as server replicas reach one API server. It gives each
// created run its name, UID and creation time, lists the runs in a chosen
// order and holds the requests of one verb until every server has made its
// request.
type jobStore struct {
	client *wffake.Clientset
	// stamps maps each server to the identity of the run it creates.
	stamps map[string]runStamp
	// holds is the verb whose requests wait for every server: "create", so
	// that both runs exist before either server lists them, or "list", so
	// that both servers list before either creates its run.
	holds       string
	reverseList bool

	mu      sync.Mutex
	arrived map[string]int
	gates   map[string]chan struct{}
}

func newJobStore(policy string, stamps map[string]runStamp, holds string, reverseList bool) *jobStore {
	return &jobStore{
		client:      wffake.NewSimpleClientset(jobFixture(policy)...),
		stamps:      stamps,
		holds:       holds,
		reverseList: reverseList,
		arrived:     map[string]int{},
		gates:       map[string]chan struct{}{},
	}
}

// invoke serves one request of the server named replica.
func (s *jobStore) invoke(replica string, action ktesting.Action) (bool, runtime.Object, error) {
	ctx := context.Background()
	workflows := s.client.ArgoprojV1alpha1().Workflows(action.GetNamespace())
	switch action.GetResource().Resource {
	case "workflowtemplates":
		if action.GetVerb() != "get" {
			return false, nil, nil
		}
		template, err := s.client.ArgoprojV1alpha1().WorkflowTemplates(action.GetNamespace()).Get(ctx, action.(ktesting.GetAction).GetName(), metav1.GetOptions{})
		return true, template, err
	case "workflows":
	default:
		return false, nil, nil
	}
	switch action.GetVerb() {
	case "create":
		wf := action.(ktesting.CreateAction).GetObject().(*wfv1.Workflow).DeepCopy()
		stamp := s.stamps[replica]
		wf.Name = "run-" + replica
		wf.UID = stamp.uid
		wf.CreationTimestamp = stamp.created
		created, err := workflows.Create(ctx, wf, metav1.CreateOptions{})
		if err != nil {
			return true, nil, err
		}
		return true, created, s.hold("create")
	case "list":
		list, err := workflows.List(ctx, metav1.ListOptions{})
		if err != nil {
			return true, nil, err
		}
		selector := action.(ktesting.ListAction).GetListRestrictions().Labels
		matching := &wfv1.WorkflowList{}
		for i := range list.Items {
			if selector == nil || selector.Matches(labels.Set(list.Items[i].Labels)) {
				matching.Items = append(matching.Items, list.Items[i])
			}
		}
		slices.SortFunc(matching.Items, func(a, b wfv1.Workflow) int { return cmp.Compare(a.Name, b.Name) })
		if s.reverseList {
			slices.Reverse(matching.Items)
		}
		return true, matching, s.hold("list")
	case "get":
		current, err := workflows.Get(ctx, action.(ktesting.GetAction).GetName(), metav1.GetOptions{})
		return true, current, err
	case "patch":
		patch := action.(ktesting.PatchAction)
		patched, err := workflows.Patch(ctx, patch.GetName(), patch.GetPatchType(), patch.GetPatch(), metav1.PatchOptions{})
		return true, patched, err
	case "update":
		updated, err := workflows.Update(ctx, action.(ktesting.UpdateAction).GetObject().(*wfv1.Workflow), metav1.UpdateOptions{})
		return true, updated, err
	case "delete":
		return true, nil, workflows.Delete(ctx, action.(ktesting.DeleteAction).GetName(), metav1.DeleteOptions{})
	}
	return false, nil, nil
}

// hold returns once every server has made its request of verb, unless the
// store holds another verb.
func (s *jobStore) hold(verb string) error {
	if verb != s.holds {
		return nil
	}
	s.mu.Lock()
	gate, ok := s.gates[verb]
	if !ok {
		gate = make(chan struct{})
		s.gates[verb] = gate
	}
	s.arrived[verb]++
	if s.arrived[verb] == len(s.stamps) {
		close(gate)
	}
	s.mu.Unlock()
	select {
	case <-gate:
		return nil
	// A server that waits longer than this for the other one fails its
	// request instead of leaving the test stuck.
	case <-time.After(10 * time.Second):
		return errors.New("the other server never made its request")
	}
}

func (s *jobStore) run(t *testing.T, name string) *wfv1.Workflow {
	t.Helper()
	current, err := s.client.ArgoprojV1alpha1().Workflows(jobNamespace).Get(context.Background(), name, metav1.GetOptions{})
	require.NoError(t, err)
	return current
}

// jobReplica is one of the independent servers that share a jobStore: it has
// its own server instance, caller and client, and shares nothing else.
type jobReplica struct {
	name   string
	server *workflowServer
	ctx    context.Context
}

func newJobReplica(t *testing.T, name string, store *jobStore) *jobReplica {
	wfClient := wffake.NewSimpleClientset()
	wfClient.PrependReactor("*", "*", func(action ktesting.Action) (bool, runtime.Object, error) {
		return store.invoke(name, action)
	})
	server, ctx := newJobServerWithClient(t, wfClient, "")
	return &jobReplica{name: name, server: server, ctx: ctx}
}

// submission is a way for a server to start one run of the Job.
type submission struct {
	name   string
	submit func(r *jobReplica) (*wfv1.Workflow, error)
}

// simultaneousSubmissions returns the ways two servers can each start one
// run of the Job with the given policy. The store names the run.
func simultaneousSubmissions(policy string) []submission {
	return []submission{
		{
			name: "create",
			submit: func(r *jobReplica) (*wfv1.Workflow, error) {
				wf := jobRun("", "", jobControlAnnotations(policy))
				wf.GenerateName = "run-"
				return r.server.CreateWorkflow(r.ctx, &workflowpkg.WorkflowCreateRequest{Namespace: jobNamespace, Workflow: wf})
			},
		},
		{
			name: "submit",
			submit: func(r *jobReplica) (*wfv1.Workflow, error) {
				return r.server.SubmitWorkflow(r.ctx, &workflowpkg.WorkflowSubmitRequest{Namespace: jobNamespace, ResourceKind: "WorkflowTemplate", ResourceName: jobName})
			},
		},
		{
			name: "resubmit",
			submit: func(r *jobReplica) (*wfv1.Workflow, error) {
				return r.server.ResubmitWorkflow(r.ctx, &workflowpkg.WorkflowResubmitRequest{Namespace: jobNamespace, Name: "run-1"})
			},
		},
	}
}

// submitSimultaneously runs a submission on every replica at once and
// returns what each returned.
func submitSimultaneously(replicas []*jobReplica, entry submission) ([]*wfv1.Workflow, []error) {
	submitted := make([]*wfv1.Workflow, len(replicas))
	errs := make([]error, len(replicas))
	var wg sync.WaitGroup
	for i, replica := range replicas {
		wg.Go(func() {
			submitted[i], errs[i] = entry.submit(replica)
		})
	}
	wg.Wait()
	return submitted, errs
}

func simultaneousReplicas(t *testing.T, store *jobStore) []*jobReplica {
	return []*jobReplica{newJobReplica(t, "x", store), newJobReplica(t, "y", store)}
}

func TestOnConflictReplaceSimultaneousRuns(t *testing.T) {
	now := metav1.Now()
	const lowUID, highUID types.UID = "1c62f6c9-07c4-46b0-8fd1-2eefb5f8f5a1", "9a4be3d2-5b4a-4a3b-9d0e-7c6f1a2b3d4c"
	// Two servers each create a run before either lists the runs of the
	// Job. Each lists both runs, so without an order between runs created
	// in the same second each would stop the other. Exactly one survives:
	// the run that comes after the other by creation time, then by UID.
	scenarios := []struct {
		name     string
		stamps   map[string]runStamp
		survives string
	}{
		{
			name:     "created in the same second",
			stamps:   map[string]runStamp{"x": {created: now, uid: highUID}, "y": {created: now, uid: lowUID}},
			survives: "x",
		},
		{
			name:     "created in the same second with the UIDs the other way round",
			stamps:   map[string]runStamp{"x": {created: now, uid: lowUID}, "y": {created: now, uid: highUID}},
			survives: "y",
		},
		{
			name: "created a second apart",
			stamps: map[string]runStamp{
				"x": {created: now, uid: highUID},
				"y": {created: metav1.NewTime(now.Add(time.Second)), uid: lowUID},
			},
			survives: "y",
		},
	}
	listOrders := []struct {
		name    string
		reverse bool
	}{
		{name: "listed in name order", reverse: false},
		{name: "listed in reverse name order", reverse: true},
	}
	for _, scenario := range scenarios {
		for _, entry := range simultaneousSubmissions(OnConflictReplace) {
			for _, listOrder := range listOrders {
				t.Run(scenario.name+", "+entry.name+", "+listOrder.name, func(t *testing.T) {
					// Both creations are visible before either server lists.
					store := newJobStore(OnConflictReplace, scenario.stamps, "create", listOrder.reverse)
					submitted, errs := submitSimultaneously(simultaneousReplicas(t, store), entry)
					for i, err := range errs {
						require.NoError(t, err, "submission %d must succeed: replacement is best-effort", i)
						assert.NotContains(t, submitted[i].Annotations, ReplaceWarningAnnotation)
					}
					// The same run survives whichever server created it,
					// whichever entry point started the runs and whichever order
					// the API server listed them in.
					for _, name := range []string{"x", "y"} {
						current := store.run(t, "run-"+name)
						if name == scenario.survives {
							assertNotStopped(t, current)
							continue
						}
						assert.Equal(t, wfv1.ShutdownStrategyStop, current.Spec.Shutdown, "%s is stopped by the surviving run", current.Name)
					}
				})
			}
		}
	}
}

func TestOnConflictRejectSimultaneousRuns(t *testing.T) {
	// reject is not an atomic admission. Two servers that both find no other
	// active run each create their run, and the UID order of runs created in
	// the same second does not turn one of them away.
	now := metav1.Now()
	stamps := map[string]runStamp{
		"x": {created: now, uid: "9a4be3d2-5b4a-4a3b-9d0e-7c6f1a2b3d4c"},
		"y": {created: now, uid: "1c62f6c9-07c4-46b0-8fd1-2eefb5f8f5a1"},
	}
	for _, entry := range simultaneousSubmissions(OnConflictReject) {
		t.Run(entry.name, func(t *testing.T) {
			// Both servers list before either creates its run.
			store := newJobStore(OnConflictReject, stamps, "list", false)
			submitted, errs := submitSimultaneously(simultaneousReplicas(t, store), entry)
			for i, err := range errs {
				require.NoError(t, err, "submission %d finds no other active run", i)
				require.NotNil(t, submitted[i])
			}
			for _, name := range []string{"x", "y"} {
				assertNotStopped(t, store.run(t, "run-"+name))
			}
		})
	}
}

// pagedLists serves the lists of a Job's runs one page at a time, as the API
// server does when a page holds fewer runs than the request asked for. The
// fake clientset ignores the limit and the continue token, so pagination
// needs a reactor of its own.
type pagedLists struct {
	// runs are the runs the list holds, in the order the API server returns
	// them.
	runs []*wfv1.Workflow
	// pageSize is how many runs one response holds, at most the requested
	// limit.
	pageSize int
	// failOn, when positive, fails the request for that page, the first page
	// being 1.
	failOn int
	// repeatToken answers every page after the first with the continue token
	// it was given, as a broken server would.
	repeatToken bool

	mu     sync.Mutex
	pages  int
	listed int
}

// pageJobRuns installs lists on wfClient.
func pageJobRuns(wfClient *wffake.Clientset, lists *pagedLists) {
	wfClient.PrependReactor("list", "workflows", func(action ktesting.Action) (bool, runtime.Object, error) {
		lists.mu.Lock()
		defer lists.mu.Unlock()
		lists.pages++
		if lists.failOn == lists.pages {
			return true, nil, apierrors.NewInternalError(errors.New("the API server could not serve the page"))
		}
		options := action.(ktesting.ListActionImpl).ListOptions
		selector := action.(ktesting.ListAction).GetListRestrictions().Labels
		matching := make([]*wfv1.Workflow, 0, len(lists.runs))
		for _, run := range lists.runs {
			if selector == nil || selector.Matches(labels.Set(run.Labels)) {
				matching = append(matching, run)
			}
		}
		offset := 0
		if options.Continue != "" {
			parsed, err := strconv.Atoi(options.Continue)
			if err != nil || parsed < 0 || parsed > len(matching) {
				return true, nil, apierrors.NewBadRequest("invalid continue token")
			}
			offset = parsed
		}
		size := lists.pageSize
		if options.Limit > 0 && int(options.Limit) < size {
			size = int(options.Limit)
		}
		end := min(offset+size, len(matching))
		page := &wfv1.WorkflowList{}
		for _, run := range matching[offset:end] {
			page.Items = append(page.Items, *run.DeepCopy())
		}
		lists.listed += len(page.Items)
		if end < len(matching) {
			page.Continue = strconv.Itoa(end)
			if lists.repeatToken && options.Continue != "" {
				page.Continue = options.Continue
			}
		}
		return true, page, nil
	})
}

// jobHistory returns a Job's runs in the order the API server returns them:
// finished and active runs, a run that has no phase yet, and the run under
// test itself. now is the creation time of that run.
func jobHistory(now metav1.Time) []*wfv1.Workflow {
	older := jobRun("run-older", wfv1.WorkflowRunning, nil)
	older.CreationTimestamp = metav1.NewTime(now.Add(-time.Minute))
	// A run that has not been given a phase yet is still a candidate.
	noPhase := jobRun("run-nophase", "", nil)
	noPhase.CreationTimestamp = metav1.NewTime(now.Add(-time.Minute))
	finished := jobRun("run-finished", wfv1.WorkflowSucceeded, nil)
	finished.CreationTimestamp = metav1.NewTime(now.Add(-time.Minute))
	pending := jobRun("run-pending", wfv1.WorkflowPending, nil)
	pending.CreationTimestamp = metav1.NewTime(now.Add(-time.Minute))
	self := jobRun("run-1", wfv1.WorkflowRunning, nil)
	self.CreationTimestamp = now
	return []*wfv1.Workflow{older, noPhase, finished, pending, self}
}

// TestJobConflictReadsPages tests that the conflict lookup follows the pages
// of a Job's history, preserves runs without a phase and the run itself, and
// keeps the creation-time-then-UID order across page boundaries.
func TestJobConflictReadsPages(t *testing.T) {
	now := metav1.Now()
	runs := jobHistory(now)
	// A run created after the run under test won a race against it and is no
	// conflict for it, whichever page it is listed on.
	newer := jobRun("run-newer", wfv1.WorkflowRunning, nil)
	newer.CreationTimestamp = metav1.NewTime(now.Add(time.Minute))
	runs = append(runs, newer)

	wfClient := wffake.NewSimpleClientset()
	_, ctx := newJobServerWithClient(t, wfClient, "")
	lists := &pagedLists{runs: runs, pageSize: 2}
	pageJobRuns(wfClient, lists)

	run := jobRun("run-1", "", nil)
	run.CreationTimestamp = now
	running, err := listRunningWorkflowsOfJob(ctx, wfClient, run, newRun)
	require.NoError(t, err)
	// The empty-phase run is a candidate, the finished run is not, and the
	// run created after the run under test is not either.
	assert.Equal(t, []string{"run-older", "run-nophase", "run-pending"}, runNamesOf(running))
	// Six runs in pages of two are three requests for a full list.
	assert.Equal(t, 3, lists.pages)
	assert.Equal(t, 6, lists.listed, "a full list reads every page")

	// A retry supersedes every other active run, including the newer one, and
	// still reads every page.
	lists.pages, lists.listed = 0, 0
	running, err = listRunningWorkflowsOfJob(ctx, wfClient, run, reactivatedRun)
	require.NoError(t, err)
	assert.Equal(t, []string{"run-older", "run-nophase", "run-pending", "run-newer"}, runNamesOf(running))
	assert.Equal(t, 3, lists.pages)
}

// TestOnConflictRejectStopsAtFirstConflictPage tests that reject reads one
// page once it holds a conflict, and follows the history until it finds one.
func TestOnConflictRejectStopsAtFirstConflictPage(t *testing.T) {
	now := metav1.Now()
	// Page 1 holds a conflict, page 3 holds another.
	early := jobRun("run-early", wfv1.WorkflowRunning, nil)
	early.CreationTimestamp = metav1.NewTime(now.Add(-time.Minute))
	late := jobRun("run-late", wfv1.WorkflowRunning, nil)
	late.CreationTimestamp = metav1.NewTime(now.Add(-time.Minute))
	finished := jobRun("run-finished", wfv1.WorkflowSucceeded, nil)
	finished.CreationTimestamp = metav1.NewTime(now.Add(-time.Minute))
	filler := jobRun("run-filler", wfv1.WorkflowSucceeded, nil)
	filler.CreationTimestamp = metav1.NewTime(now.Add(-time.Minute))

	for _, scenario := range []struct {
		name       string
		runs       []*wfv1.Workflow
		conflictAt int
		wantPages  int
	}{
		{
			name:       "a conflict on the first page stops the scan",
			runs:       []*wfv1.Workflow{early, finished, filler, late},
			conflictAt: 1,
			wantPages:  1,
		},
		{
			name:       "a conflict on a later page is found",
			runs:       []*wfv1.Workflow{finished, filler, early, late},
			conflictAt: 2,
			wantPages:  2,
		},
		{
			name:       "no conflict anywhere reads every page",
			runs:       []*wfv1.Workflow{finished, filler},
			conflictAt: 0,
			wantPages:  1,
		},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			wfClient := wffake.NewSimpleClientset()
			server, ctx := newJobServerWithClient(t, wfClient, "")
			lists := &pagedLists{runs: scenario.runs, pageSize: 2}
			pageJobRuns(wfClient, lists)

			run := jobRun("run-1", "", jobControlAnnotations(OnConflictReject))
			run.CreationTimestamp = now
			err := server.enforceOnConflictReject(ctx, wfClient, run, newRun)
			if scenario.conflictAt == 0 {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Equal(t, codes.AlreadyExists, status.Code(err))
			assert.Contains(t, err.Error(), "a run of this Job is already active (run-early")
			if scenario.conflictAt == 1 {
				assert.NotContains(t, err.Error(), "run-late", "the scan stopped at the first page that holds a conflict")
			}
			assert.Equal(t, scenario.wantPages, lists.pages)
		})
	}
}

// TestOnConflictReplaceScansEveryPage tests that replace stops the active runs
// on every page of the Job's history, not only the first one.
func TestOnConflictReplaceScansEveryPage(t *testing.T) {
	now := metav1.Now()
	first := jobRun("run-first", wfv1.WorkflowRunning, nil)
	first.CreationTimestamp = metav1.NewTime(now.Add(-time.Minute))
	finished := jobRun("run-finished", wfv1.WorkflowSucceeded, nil)
	finished.CreationTimestamp = metav1.NewTime(now.Add(-time.Minute))
	last := jobRun("run-last", wfv1.WorkflowPending, nil)
	last.CreationTimestamp = metav1.NewTime(now.Add(-time.Minute))
	runs := []*wfv1.Workflow{first, finished, last}

	wfClient := wffake.NewSimpleClientset(first, finished, last)
	server, ctx := newJobServerWithClient(t, wfClient, "")
	lists := &pagedLists{runs: runs, pageSize: 1}
	pageJobRuns(wfClient, lists)

	run := jobRun("run-new", "", jobControlAnnotations(OnConflictReplace))
	run.CreationTimestamp = now
	server.enforceOnConflictReplace(ctx, wfClient, run, newRun)

	assert.NotContains(t, run.Annotations, ReplaceWarningAnnotation)
	assert.Equal(t, wfv1.ShutdownStrategyStop, getRun(t, ctx, wfClient, first.Name).Spec.Shutdown)
	assert.Equal(t, wfv1.ShutdownStrategyStop, getRun(t, ctx, wfClient, last.Name).Spec.Shutdown, "the pending run on the last page was stopped too")
	assert.Greater(t, lists.pages, 1, "replace read every page of the history")
}

// TestJobConflictPageErrors tests that a page the API server cannot serve
// fails reject, and makes replace warn without stopping anything: a partial
// history is not a replacement decision.
func TestJobConflictPageErrors(t *testing.T) {
	now := metav1.Now()
	finished := jobRun("run-finished", wfv1.WorkflowSucceeded, nil)
	finished.CreationTimestamp = metav1.NewTime(now.Add(-time.Minute))
	active := jobRun("run-active", wfv1.WorkflowRunning, nil)
	active.CreationTimestamp = metav1.NewTime(now.Add(-time.Minute))
	runs := []*wfv1.Workflow{finished, active}

	t.Run("reject", func(t *testing.T) {
		wfClient := wffake.NewSimpleClientset()
		server, ctx := newJobServerWithClient(t, wfClient, "")
		lists := &pagedLists{runs: runs, pageSize: 1, failOn: 2}
		pageJobRuns(wfClient, lists)

		run := jobRun("run-new", "", jobControlAnnotations(OnConflictReject))
		run.CreationTimestamp = now
		err := server.enforceOnConflictReject(ctx, wfClient, run, newRun)
		require.Error(t, err)
		assert.Equal(t, codes.Internal, status.Code(err))
		assert.Contains(t, err.Error(), "failed to list the runs of this Job")
		assert.Equal(t, 2, lists.pages)
	})

	t.Run("replace", func(t *testing.T) {
		wfClient := wffake.NewSimpleClientset(finished, active)
		server, ctx := newJobServerWithClient(t, wfClient, "")
		lists := &pagedLists{runs: runs, pageSize: 1, failOn: 2}
		pageJobRuns(wfClient, lists)

		run := jobRun("run-new", "", jobControlAnnotations(OnConflictReplace))
		run.CreationTimestamp = now
		server.enforceOnConflictReplace(ctx, wfClient, run, newRun)

		require.Contains(t, run.Annotations, ReplaceWarningAnnotation)
		assert.Contains(t, run.Annotations[ReplaceWarningAnnotation], "could not be listed")
		assertNotStopped(t, getRun(t, ctx, wfClient, active.Name))
		assert.Equal(t, 2, lists.pages)
	})

	t.Run("a repeated continue token ends the scan", func(t *testing.T) {
		wfClient := wffake.NewSimpleClientset()
		_, ctx := newJobServerWithClient(t, wfClient, "")
		// Three runs in pages of one: the second page still has a run left, so
		// the server can answer it with the token it was given.
		other := jobRun("run-other", wfv1.WorkflowSucceeded, nil)
		other.CreationTimestamp = metav1.NewTime(now.Add(-time.Minute))
		lists := &pagedLists{runs: []*wfv1.Workflow{finished, active, other}, pageSize: 1, repeatToken: true}
		pageJobRuns(wfClient, lists)

		_, err := listRunningWorkflowsOfJob(ctx, wfClient, jobRun("run-1", "", nil), reactivatedRun)
		require.Error(t, err)
		assert.Equal(t, codes.Internal, status.Code(err))
		assert.Contains(t, err.Error(), "continue token")
	})
}

// TestOnConflictNamesAndWarningsAreBounded tests that a Job with a long
// history cannot make a refusal or a replacement warning grow with it.
func TestOnConflictNamesAndWarningsAreBounded(t *testing.T) {
	now := metav1.Now()
	active := make([]*wfv1.Workflow, 25)
	objects := make([]runtime.Object, len(active))
	for i := range active {
		active[i] = jobRun(fmt.Sprintf("run-%02d", i), wfv1.WorkflowRunning, nil)
		active[i].CreationTimestamp = metav1.NewTime(now.Add(-time.Minute))
		objects[i] = active[i]
	}

	t.Run("a refusal names at most the limit", func(t *testing.T) {
		wfClient := wffake.NewSimpleClientset(objects...)
		server, ctx := newJobServerWithClient(t, wfClient, "")
		run := jobRun("run-new", "", jobControlAnnotations(OnConflictReject))
		run.CreationTimestamp = now
		err := server.enforceOnConflictReject(ctx, wfClient, run, newRun)
		require.Error(t, err)
		assert.Equal(t, codes.AlreadyExists, status.Code(err))
		assert.Contains(t, err.Error(), "and 15 more")
		assert.LessOrEqual(t, len(err.Error()), 1024+len(common.AnnotationKeyOnConflict)+64, "the refusal stays bounded")
	})

	t.Run("a warning names at most the limit", func(t *testing.T) {
		wfClient := wffake.NewSimpleClientset(objects...)
		server, ctx := newJobServerWithClient(t, wfClient, "")
		wfClient.PrependReactor("patch", "workflows", func(action ktesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: "argoproj.io", Resource: "workflows"}, action.(ktesting.PatchAction).GetName(), errors.New("no patch"))
		})
		run := jobRun("run-new", "", jobControlAnnotations(OnConflictReplace))
		run.CreationTimestamp = now
		server.enforceOnConflictReplace(ctx, wfClient, run, newRun)

		warning := run.Annotations[ReplaceWarningAnnotation]
		require.NotEmpty(t, warning)
		assert.Contains(t, warning, "25 of 25 previous runs of this Job could not be stopped")
		assert.Contains(t, warning, ", and 15 more")
		assert.NotContains(t, warning, "run-24", "only the first failures are named")
	})

	t.Run("a long warning is cut", func(t *testing.T) {
		long := make([]runtime.Object, 12)
		for i := range long {
			wf := jobRun(fmt.Sprintf("run-%03d-%s", i, strings.Repeat("x", 200)), wfv1.WorkflowRunning, nil)
			wf.CreationTimestamp = metav1.NewTime(now.Add(-time.Minute))
			long[i] = wf
		}
		wfClient := wffake.NewSimpleClientset(long...)
		server, ctx := newJobServerWithClient(t, wfClient, "")
		wfClient.PrependReactor("patch", "workflows", func(action ktesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: "argoproj.io", Resource: "workflows"}, action.(ktesting.PatchAction).GetName(), errors.New("no patch"))
		})
		run := jobRun("run-new", "", jobControlAnnotations(OnConflictReplace))
		run.CreationTimestamp = now
		server.enforceOnConflictReplace(ctx, wfClient, run, newRun)

		warning := run.Annotations[ReplaceWarningAnnotation]
		require.NotEmpty(t, warning)
		assert.LessOrEqual(t, len(warning), jobConflictMessageLimit)
		assert.True(t, strings.HasSuffix(warning, " (truncated)"), "a cut warning is marked: %q", warning)
		assert.True(t, utf8.ValidString(warning), "the cut falls on a rune boundary")
	})
}
