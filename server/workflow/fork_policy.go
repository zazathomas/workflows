package workflow

import (
	"context"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	"github.com/argoproj/argo-workflows/v4/pkg/client/clientset/versioned"
	"github.com/argoproj/argo-workflows/v4/server/parameter"
)

// workflowPolicy is the package-local boundary between the upstream-derived
// workflow server and the fork's Job policy (docs/job-concurrency.md,
// docs/parameter-sources.md, docs/workflow-fork-hooks.md). One value describes
// what one entry point applies, so Create, Submit, Retry and Resubmit share
// one implementation while keeping their documented differences:
//
//   - Create and Resubmit prepare the run from its own Job controls; Submit
//     takes them from the submitted Job, which owns them, and strips any the
//     caller supplied. Retry re-activates a run in place and prepares nothing.
//   - The parameter contract is validated on Create and Submit, which accept
//     parameters from the caller, and not on Resubmit or Retry, whose run was
//     validated when it was first created.
//   - A created run is placed in its Job's order by the metadata the API
//     server assigns; a retry keeps the metadata of the run it re-activates,
//     so it supersedes every other active run of the Job.
//
// The call sites keep their own ordering, dry-run exits, annotation
// ownership, caller credentials and error codes. The boundary never writes a
// run and never decides whether a dry run is due.
type workflowPolicy struct {
	// preparesRun says the policy prepares the run's Job contract before
	// validation: the control annotations and the synchronization lock.
	preparesRun bool
	// jobOwnsControls says the submitted Job's control annotations are
	// authoritative: the run's own are stripped before the Job's are copied.
	jobOwnsControls bool
	// validatesContract says the run's parameter contract is validated
	// against its parameters. Create reads it from the run and Submit from the
	// submitted Job, which owns the contract of the runs it starts.
	validatesContract bool
	// activation is how the conflict lookup places the run among the active
	// runs of its Job.
	activation runActivation
}

// The policy of each workflow server entry point that creates or re-activates
// a run. An entry point without a value here applies no fork policy.
var (
	createWorkflowPolicy = workflowPolicy{
		preparesRun:       true,
		validatesContract: true,
		activation:        newRun,
	}
	submitWorkflowPolicy = workflowPolicy{
		preparesRun:       true,
		jobOwnsControls:   true,
		validatesContract: true,
		activation:        newRun,
	}
	retryWorkflowPolicy = workflowPolicy{
		activation: reactivatedRun,
	}
	resubmitWorkflowPolicy = workflowPolicy{
		preparesRun: true,
		activation:  newRun,
	}
)

// prepareRun applies the policy to a run before it is validated and created.
// jobAnnotations are the control annotations of the Job the run is submitted
// from, or nil when the run carries its own; defaults are the Job's default
// parameters. A policy that prepares nothing leaves the run untouched, as
// Retry does. An invalid control annotation or parameter contract is returned
// unchanged, for the caller to map to InvalidArgument.
func (p workflowPolicy) prepareRun(wf *wfv1.Workflow, jobAnnotations map[string]string, defaults []wfv1.Parameter) error {
	if !p.preparesRun {
		return nil
	}
	if p.jobOwnsControls {
		stripJobControlAnnotations(wf)
	}
	if p.validatesContract {
		annotations := wf.Annotations
		if p.jobOwnsControls {
			annotations = jobAnnotations
		}
		if err := parameter.ValidateContract(annotations, defaults, wf.Spec.Arguments.Parameters); err != nil {
			return err
		}
	}
	return prepareJobRun(wf, jobAnnotations)
}

// rejectConflict applies the policy's pre-write conflict decision: a run is
// refused while another run of its Job is active. The caller decides whether
// a dry run is due and keeps the request unchanged when the refusal returns.
func (p workflowPolicy) rejectConflict(ctx context.Context, s *workflowServer, wfClient versioned.Interface, wf *wfv1.Workflow) error {
	return s.enforceOnConflictReject(ctx, wfClient, wf, p.activation)
}

// replaceConflict applies the policy's post-write conflict decision: the
// previous active runs of the Job are stopped once the run exists. The caller
// returns the run it wrote, and the warning the decision may add to it is
// never persisted.
func (p workflowPolicy) replaceConflict(ctx context.Context, s *workflowServer, wfClient versioned.Interface, wf *wfv1.Workflow) {
	s.enforceOnConflictReplace(ctx, wfClient, wf, p.activation)
}
