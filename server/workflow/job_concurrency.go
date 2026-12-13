package workflow

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"google.golang.org/grpc/codes"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	"github.com/argoproj/argo-workflows/v4/pkg/client/clientset/versioned"
	sutils "github.com/argoproj/argo-workflows/v4/server/utils"
	"github.com/argoproj/argo-workflows/v4/util/instanceid"
	"github.com/argoproj/argo-workflows/v4/util/logging"
	"github.com/argoproj/argo-workflows/v4/workflow/common"
	"github.com/argoproj/argo-workflows/v4/workflow/util"
)

// On-conflict policies (docs/job-concurrency.md).
const (
	JobConcurrencyConfigMap = "argo-job-concurrency"
	OnConflictQueue         = "queue"
	OnConflictReplace       = "replace"
	OnConflictReject        = "reject"

	// ReplaceWarningAnnotation is set on the Workflow the server returns when
	// on-conflict=replace could not stop every previous run of the Job. Its
	// value names the runs that may still be running. The server never
	// persists it: it describes the response, not the run.
	ReplaceWarningAnnotation = "workflows.argoproj.io/replace-warning"

	// jobConflictPageSize is how many runs of a Job the server asks
	// Kubernetes for at a time when it looks for conflicts. The API server
	// may return fewer runs and a continue token, which the next request
	// carries, so a Job with a long history costs a bounded response per
	// request instead of one response the size of the whole history.
	jobConflictPageSize = 500

	// jobConflictNameLimit bounds how many run names an error or a
	// replacement warning lists, so a Job with a long history cannot make a
	// response grow with that history.
	jobConflictNameLimit = 10

	// jobConflictMessageLimit bounds the length in bytes of a replacement
	// warning. A warning that has to be cut ends with a marker.
	jobConflictMessageLimit = 1024
)

// jobControlAnnotationKeys are the exact Job control keys the server submit
// path copies from the submitted resource (WorkflowTemplate,
// ClusterWorkflowTemplate or CronWorkflow) onto the workflow.
var jobControlAnnotationKeys = []string{
	common.AnnotationKeyMaxConcurrentRuns,
	common.AnnotationKeyOnConflict,
}

// isJobControlAnnotation reports whether key is a Job-level concurrency control.
func isJobControlAnnotation(key string) bool {
	for _, exact := range jobControlAnnotationKeys {
		if key == exact {
			return true
		}
	}
	return false
}

// stripJobControlAnnotations removes the Job control annotations from a
// workflow, so the submitted Job's own controls can be copied without a
// caller-supplied value surviving on the run.
func stripJobControlAnnotations(wf *wfv1.Workflow) {
	for key := range wf.Annotations {
		if isJobControlAnnotation(key) {
			delete(wf.Annotations, key)
		}
	}
}

func copyJobAnnotations(wf *wfv1.Workflow, src map[string]string) {
	if len(src) == 0 {
		return
	}
	if wf.Annotations == nil {
		wf.Annotations = map[string]string{}
	}
	for key, value := range src {
		if _, has := wf.Annotations[key]; !has && isJobControlAnnotation(key) {
			wf.Annotations[key] = value
		}
	}
}

// jobConcurrency reads and validates the max-concurrent-runs and on-conflict
// annotations of a workflow. max 0 means no cap.
func jobConcurrency(wf *wfv1.Workflow) (max int, onConflict string, err error) {
	onConflict = OnConflictQueue
	if raw := wf.Annotations[common.AnnotationKeyOnConflict]; raw != "" {
		switch raw {
		case OnConflictQueue, OnConflictReplace, OnConflictReject:
			onConflict = raw
		default:
			return 0, "", fmt.Errorf("%s must be one of %q, %q, %q, got %q",
				common.AnnotationKeyOnConflict, OnConflictQueue, OnConflictReplace, OnConflictReject, raw)
		}
	}
	raw := wf.Annotations[common.AnnotationKeyMaxConcurrentRuns]
	if raw == "" {
		return 0, onConflict, nil
	}
	max, parseErr := strconv.Atoi(raw)
	if parseErr != nil || max < 1 {
		return 0, "", fmt.Errorf("%s must be a positive integer, got %q", common.AnnotationKeyMaxConcurrentRuns, raw)
	}
	return max, onConflict, nil
}

// prepareJobRun applies the Job controls to a run before it is validated and
// created. jobAnnotations are the control annotations of the Job the run is
// submitted from, or nil when the run carries its own (a direct create or a
// resubmit); the run's own values win over the Job's. The max-concurrent-runs
// cap becomes the controller-enforced lock. An invalid control annotation is
// an error.
func prepareJobRun(wf *wfv1.Workflow, jobAnnotations map[string]string) error {
	copyJobAnnotations(wf, jobAnnotations)
	return injectConcurrency(wf)
}

// injectConcurrency adds a controller-enforced job lock. For limits above one
// the administrator provisions the named semaphore's capacity in a ConfigMap.
func injectConcurrency(wf *wfv1.Workflow) error {
	max, _, err := jobConcurrency(wf)
	if err != nil {
		return err
	}
	if max < 1 {
		return nil
	}
	if wf.Spec.Synchronization == nil {
		wf.Spec.Synchronization = &wfv1.Synchronization{}
	}
	name := jobMutexName(wf)
	if max == 1 {
		for _, mutex := range wf.Spec.Synchronization.Mutexes {
			if mutex != nil && mutex.Name == name && !mutex.Database && (mutex.Namespace == "" || mutex.Namespace == wf.Namespace) {
				return nil
			}
		}
		wf.Spec.Synchronization.Mutexes = append(wf.Spec.Synchronization.Mutexes, &wfv1.Mutex{Name: name})
		return nil
	}
	for _, semaphore := range wf.Spec.Synchronization.Semaphores {
		if semaphore != nil && semaphore.ConfigMapKeyRef != nil && semaphore.ConfigMapKeyRef.Name == JobConcurrencyConfigMap && semaphore.ConfigMapKeyRef.Key == name && (semaphore.Namespace == "" || semaphore.Namespace == wf.Namespace) {
			return nil
		}
	}
	wf.Spec.Synchronization.Semaphores = append(wf.Spec.Synchronization.Semaphores, &wfv1.SemaphoreRef{
		ConfigMapKeyRef: &corev1.ConfigMapKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: JobConcurrencyConfigMap}, Key: name},
	})
	return nil
}

// jobMutexName is the synchronization mutex name of a workflow's Job. It is
// stable for the same Job across runs and distinct between Jobs. A workflow
// without a Job label is its own Job: its name identifies it, or its
// generateName when it has none yet, so the runs of one manifest share a
// lock instead of every unnamed run sharing the same one.
func jobMutexName(wf *wfv1.Workflow) string {
	if name := wf.Labels[common.LabelKeyWorkflowTemplate]; name != "" {
		return "job-wt-" + name
	}
	if name := wf.Labels[common.LabelKeyClusterWorkflowTemplate]; name != "" {
		return "job-cwt-" + name
	}
	if name := wf.Labels[common.LabelKeyCronWorkflow]; name != "" {
		return "job-cron-" + name
	}
	if wf.Name != "" {
		return "job-wf-" + wf.Name
	}
	return "job-wf-" + wf.GenerateName
}

// runActivation distinguishes a run the server has just created, a run a
// retry re-activated in place and a run that is not created yet. Each is
// excluded from its own conflicts by name. A new run supersedes the active
// runs of its Job that come before it and loses to the ones that come after
// it, which won a race against it: by creation time, then by UID for runs
// created in the same second (see createdAfter). A re-activated run keeps
// the name and creation time of the run it retried, and supersedes every
// other active run of its Job, whatever their creation times and UIDs. A
// run that is not created yet is not placed in that order: every other
// active run conflicts with it.
type runActivation int

const (
	newRun runActivation = iota
	reactivatedRun
	requestedRun
)

// enforceOnConflictReject applies on-conflict=reject before a run is created
// or re-activated: while another run of its Job is active, the request fails
// with AlreadyExists and nothing changes. The other policies pass, but an
// invalid control annotation is reported here, before anything is created.
// Only workflows with a Job label (a template or cron) have a conflict to
// resolve; a workflow without one is its own Job.
//
// The refusal reports a conflict, not every conflict: the scan stops at the
// first page that holds one and names at most jobConflictNameLimit runs, so a
// long history costs one list request rather than its whole history.
func (s *workflowServer) enforceOnConflictReject(ctx context.Context, wfClient versioned.Interface, wf *wfv1.Workflow, activation runActivation) error {
	_, onConflict, err := jobConcurrency(wf)
	if err != nil {
		return sutils.ToStatusError(err, codes.InvalidArgument)
	}
	if onConflict != OnConflictReject {
		return nil
	}
	// A run that is not created yet cannot be placed in the order of the
	// created runs: the API server assigns its creation time and UID when it
	// creates it, and discards what the request carries. Every other active
	// run of the Job conflicts with it.
	if activation == newRun {
		activation = requestedRun
	}
	var names []string
	active := 0
	err = scanJobRuns(ctx, wfClient, wf, activation, func(page []wfv1.Workflow) (bool, error) {
		active += len(page)
		for i := range page {
			if len(names) < jobConflictNameLimit {
				names = append(names, page[i].Name)
			}
		}
		return active > 0, nil
	})
	if err != nil {
		return err
	}
	if active == 0 {
		return nil
	}
	return sutils.ToStatusError(
		fmt.Errorf("a run of this Job is already active (%s); %s is set to %q", summarizeRunNames(names, active), common.AnnotationKeyOnConflict, OnConflictReject),
		codes.AlreadyExists)
}

// enforceOnConflictReplace applies on-conflict=replace once a run has been
// created or re-activated: the previous active runs of its Job are stopped,
// their onExit handlers still running. It is best-effort and never fails the
// request. A run that could not be stopped is logged, and
// ReplaceWarningAnnotation on wf names it for the caller, who returns wf
// without persisting the annotation.
func (s *workflowServer) enforceOnConflictReplace(ctx context.Context, wfClient versioned.Interface, wf *wfv1.Workflow, activation runActivation) {
	_, onConflict, err := jobConcurrency(wf)
	if err != nil || onConflict != OnConflictReplace {
		return
	}
	// StopWorkflow logs, and requires a logger in the context (the gRPC
	// interceptors put one there; be defensive for other callers).
	ctx = withLogger(ctx)
	logger := logging.RequireLoggerFromContext(ctx)
	fields := logging.Fields{"namespace": wf.Namespace, "workflow": wf.Name, "policy": OnConflictReplace}
	// replace stops every eligible run, so it follows the whole history of
	// the Job, page after page, and holds only the active runs.
	running, err := listRunningWorkflowsOfJob(ctx, wfClient, wf, activation)
	if err != nil {
		logger.WithError(err).WithFields(fields).Error(ctx, "workflow created but the previous runs it replaces could not be listed")
		setReplaceWarning(wf, fmt.Sprintf("the previous runs of this Job could not be listed to stop them: %v", err))
		return
	}
	failures := 0
	failed := make([]string, 0, jobConflictNameLimit)
	for i := range running {
		previous := &running[i]
		err := util.StopWorkflow(ctx, wfClient.ArgoprojV1alpha1().Workflows(previous.Namespace), s.hydrator, previous.Name, "", "superseded by a newer run of the same Job")
		var alreadyShutdown util.AlreadyShutdownError
		switch {
		case err == nil, apierrors.IsNotFound(err), errors.As(err, &alreadyShutdown):
			// Stopped, already gone, or finished on its own: nothing is left running.
		default:
			failures++
			if len(failed) < jobConflictNameLimit {
				failed = append(failed, fmt.Sprintf("%s (%v)", previous.Name, err))
			}
			logger.WithError(err).WithFields(logging.Fields{
				"namespace": previous.Namespace, "previousWorkflow": previous.Name, "replacementWorkflow": wf.Name,
			}).Warn(ctx, "could not stop previous run")
		}
	}
	if failures == 0 {
		return
	}
	warning := fmt.Sprintf("%s is %q but %d of %d previous runs of this Job could not be stopped and may still be running: %s",
		common.AnnotationKeyOnConflict, OnConflictReplace, failures, len(running), summarizeFailures(failed, failures))
	warning = boundMessage(warning)
	logger.WithFields(fields).Error(ctx, "workflow created but replacement was incomplete: "+warning)
	setReplaceWarning(wf, warning)
}

// setReplaceWarning records on wf the previous runs that on-conflict=replace
// could not stop. The annotation is only set on the object returned to the
// caller; the server never writes it back to Kubernetes.
func setReplaceWarning(wf *wfv1.Workflow, message string) {
	if wf.Annotations == nil {
		wf.Annotations = map[string]string{}
	}
	wf.Annotations[ReplaceWarningAnnotation] = boundMessage(message)
}

// summarizeRunNames lists the names it was given and says how many runs the
// list leaves out, so a message that names runs stays bounded whatever the
// length of the Job's history.
func summarizeRunNames(names []string, total int) string {
	if more := total - len(names); more > 0 {
		return strings.Join(names, ", ") + fmt.Sprintf(" and %d more", more)
	}
	return strings.Join(names, ", ")
}

// summarizeFailures lists the failed stops it was given, with their reasons,
// and says how many failures the list leaves out.
func summarizeFailures(failed []string, failures int) string {
	if more := failures - len(failed); more > 0 {
		return strings.Join(failed, ", ") + fmt.Sprintf(", and %d more", more)
	}
	return strings.Join(failed, ", ")
}

// boundMessage cuts a message to jobConflictMessageLimit bytes, on a rune
// boundary, so a long error from the API server cannot make a response grow
// without bound. A cut message ends with a marker.
func boundMessage(message string) string {
	if len(message) <= jobConflictMessageLimit {
		return message
	}
	const suffix = " (truncated)"
	cut := jobConflictMessageLimit - len(suffix)
	for cut > 0 && !utf8.RuneStart(message[cut]) {
		cut--
	}
	return message[:cut] + suffix
}

// withLogger makes sure the context carries a logger.
func withLogger(ctx context.Context) context.Context {
	if logging.GetLoggerFromContextOrNil(ctx) == nil {
		return logging.WithLogger(ctx, logging.NewSlogLogger(logging.Info, logging.Text))
	}
	return ctx
}

// listRunningWorkflowsOfJob lists the active runs of the workflow's Job (by
// template label) that conflict with it, leaving out the run itself. A new
// run also leaves out the runs that come after it (see createdAfter). A
// workflow with no Job label returns nothing.
func listRunningWorkflowsOfJob(ctx context.Context, wfClient versioned.Interface, wf *wfv1.Workflow, activation runActivation) ([]wfv1.Workflow, error) {
	var running []wfv1.Workflow
	err := scanJobRuns(ctx, wfClient, wf, activation, func(page []wfv1.Workflow) (bool, error) {
		running = append(running, page...)
		return false, nil
	})
	if err != nil {
		return nil, err
	}
	return running, nil
}

// scanJobRuns lists the runs of the workflow's Job a page at a time and
// passes the conflicts of each page to visit. visit returns true to end the
// scan, for a caller that has what it needs and leaves the rest of the
// history unread. A page may hold no conflict; the scan continues while the
// API server returns a continue token.
//
// The pages of one list are one consistent snapshot as long as the API server
// keeps it for the continue token, so a run created while the scan runs can
// only appear in it from its first page. That does not make the scan atomic:
// a run created after the scan starts is not seen at all, and the create and
// stop paths remain the authority on which run survives.
func scanJobRuns(ctx context.Context, wfClient versioned.Interface, wf *wfv1.Workflow, activation runActivation, visit func([]wfv1.Workflow) (bool, error)) error {
	labelSelector := jobLabelSelector(wf)
	if labelSelector == "" {
		return nil
	}
	if wf.Namespace == "" {
		return sutils.ToStatusError(fmt.Errorf("namespace is required"), codes.InvalidArgument)
	}
	options := metav1.ListOptions{LabelSelector: labelSelector, Limit: jobConflictPageSize}
	instanceid.NewService(wf.Labels[common.LabelKeyControllerInstanceID]).With(&options)
	for {
		list, err := wfClient.ArgoprojV1alpha1().Workflows(wf.Namespace).List(ctx, options)
		if err != nil {
			return sutils.ToStatusError(fmt.Errorf("failed to list the runs of this Job: %w", err), codes.Internal)
		}
		stop, err := visit(conflictingRuns(list.Items, wf, activation))
		if err != nil || stop || list.Continue == "" {
			return err
		}
		if list.Continue == options.Continue {
			// A token the server returns unchanged would read the same page
			// again, forever.
			return sutils.ToStatusError(errors.New("the API server returned the continue token of the same page"), codes.Internal)
		}
		options.Continue = list.Continue
	}
}

// conflictingRuns returns the runs in a page that conflict with wf, in the
// order the page holds them: a run with no phase yet, a running run or a
// pending run. A run with no phase has not started and is preserved as a
// candidate, as it always was.
func conflictingRuns(candidates []wfv1.Workflow, wf *wfv1.Workflow, activation runActivation) []wfv1.Workflow {
	var running []wfv1.Workflow
	for i := range candidates {
		candidate := candidates[i]
		if candidate.Name == wf.Name || (activation == newRun && createdAfter(&candidate, wf)) {
			continue
		}
		switch candidate.Status.Phase {
		case "", wfv1.WorkflowRunning, wfv1.WorkflowPending:
			running = append(running, candidate)
		}
	}
	return running
}

// createdAfter reports whether candidate comes after run in the order that
// decides which of two created runs of a Job supersedes the other: by
// creation time, then by UID.
//
// Kubernetes records creation times to the second, so two runs created in
// one second, for example by two server replicas handling two submissions
// at once, carry equal times. Each replica then lists both runs and, with
// no tie-breaker, each stops the other. The UID is assigned by the API
// server and never changes, so the run with the lexicographically greater
// UID comes after the other one and supersedes it. Every replica reaches
// the same decision for the same two runs, whatever order the API server
// lists them in. The order resolves ties only: it does not show which
// request reached the servers first.
//
// A run that has no creation time of its own cannot be placed in the order,
// so nothing comes after it. Two runs with equal times and no UID to tell
// them apart are not ordered either: they conflict as they always did.
func createdAfter(candidate, run *wfv1.Workflow) bool {
	if run.CreationTimestamp.IsZero() {
		return false
	}
	if !candidate.CreationTimestamp.Time.Equal(run.CreationTimestamp.Time) {
		return candidate.CreationTimestamp.Time.After(run.CreationTimestamp.Time)
	}
	return candidate.UID != "" && run.UID != "" && candidate.UID > run.UID
}

// jobLabelSelector returns the label selector of a workflow's Job runs
// (empty when the workflow has no Job label).
func jobLabelSelector(wf *wfv1.Workflow) string {
	if name := wf.Labels[common.LabelKeyWorkflowTemplate]; name != "" {
		return fmt.Sprintf("%s=%s", common.LabelKeyWorkflowTemplate, name)
	}
	if name := wf.Labels[common.LabelKeyClusterWorkflowTemplate]; name != "" {
		return fmt.Sprintf("%s=%s", common.LabelKeyClusterWorkflowTemplate, name)
	}
	if name := wf.Labels[common.LabelKeyCronWorkflow]; name != "" {
		return fmt.Sprintf("%s=%s", common.LabelKeyCronWorkflow, name)
	}
	return ""
}
