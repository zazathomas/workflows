package harness

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"math"
	"math/rand/v2"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	"github.com/argoproj/argo-workflows/v4/workflow/common"
)

// Offload is one offloaded node status as the SQL repository stores it: the
// JSON alone, with the key it is found by.
type Offload struct {
	UID, Version, Namespace string
	JSON                    []byte
}

// Fixture is a deterministic set of retained workflows with their offloaded
// node status. The same spec and seed always build the same fixture.
type Fixture struct {
	// Workflows are the retained workflows, oldest first.
	Workflows []*wfv1.Workflow
	// Offloads are the node statuses stored outside their workflows.
	Offloads []Offload
	// Active is how many workflows are Running; the rest finished.
	Active int
	// Offloaded is how many workflows keep their nodes offloaded.
	Offloaded int
	// Namespaces are the fixture's namespaces, in the order its workflows use them.
	Namespaces []string
	// WorkflowBytes and OffloadBytes are the JSON bytes the fixture stores.
	WorkflowBytes, OffloadBytes int

	digest string
}

// Namespace returns the name of a fixture's namespace i.
func Namespace(i int) string { return fmt.Sprintf("team-%02d", i) }

// FixtureSpec describes a fixture.
type FixtureSpec struct {
	// Workflows is how many workflows the fixture holds.
	Workflows int
	// ActiveRatio is the share of workflows that are Running. The rest
	// finished, as Succeeded or, one in three of them, Failed.
	ActiveRatio float64
	// Namespaces is how many namespaces the workflows are spread over, in
	// order of their age: the newest are in the first.
	Namespaces int
	// Jobs spreads the workflows over so many Jobs, each with its own
	// concurrency controls: workflow i runs Job build-(i mod Jobs). Zero
	// gives no workflow a Job.
	Jobs int
	// OffloadRatio is the share of workflows whose node status is offloaded.
	OffloadRatio float64
	// OffloadNodes is how many nodes each offloaded workflow has.
	OffloadNodes int
	// InlineNodes is how many nodes each other workflow keeps inline.
	InlineNodes int
	// InstanceID is the controller instance ID every workflow is labelled with.
	InstanceID string
}

// Generate builds the fixture of spec from seed.
func Generate(spec FixtureSpec, seed uint64) *Fixture {
	r := rand.New(rand.NewPCG(seed, seed))
	n := spec.Workflows
	running := draw(r, n, int(math.Round(spec.ActiveRatio*float64(n))))
	offload := draw(r, n, int(math.Round(spec.OffloadRatio*float64(n))))
	f := &Fixture{
		Workflows:  make([]*wfv1.Workflow, 0, n),
		Namespaces: make([]string, max(spec.Namespaces, 1)),
		Active:     tally(running),
	}
	for i := range f.Namespaces {
		f.Namespaces[i] = Namespace(i)
	}
	const started = "2026-01-01T00:00:00Z"
	base, _ := time.Parse(time.RFC3339, started)
	content := fnv.New64a()
	for i := range n {
		// The newest workflow is first: a list page sorts by start time, newest first.
		start := base.Add(time.Duration(n-1-i) * 3 * time.Minute)
		namespace := f.Namespaces[i%len(f.Namespaces)]
		name := fmt.Sprintf("run-%06d-%s", i, text(r, 5, "abcdefghijklmnopqrstuvwxyz0123456789"))
		phase := wfv1.WorkflowSucceeded
		switch {
		case running[i]:
			phase = wfv1.WorkflowRunning
		case r.IntN(3) == 0:
			phase = wfv1.WorkflowFailed
		}
		wf := &wfv1.Workflow{
			TypeMeta: metav1.TypeMeta{APIVersion: "argoproj.io/v1alpha1", Kind: "Workflow"},
			ObjectMeta: metav1.ObjectMeta{
				Name:              name,
				Namespace:         namespace,
				UID:               uid(r),
				ResourceVersion:   strconv.Itoa(1000 + i),
				Generation:        3,
				CreationTimestamp: metav1.NewTime(start.Add(-2 * time.Minute)),
				Labels: map[string]string{
					common.LabelKeyControllerInstanceID: spec.InstanceID,
					common.LabelKeyPhase:                string(phase),
					common.LabelKeyCompleted:            strconv.FormatBool(!running[i]),
					"team":                              namespace,
				},
				Annotations: map[string]string{
					"workflows.argoproj.io/title":   word(r, "Merge Deploy Build Verify Publish Audit") + " " + word(r, "service worker reports index agent gateway") + " " + strconv.Itoa(i),
					"workflows.argoproj.io/creator": "baseline-" + text(r, 5, "abcdefghijklmnopqrstuvwxyz"),
				},
			},
			Spec: wfv1.WorkflowSpec{
				Entrypoint:         "build",
				ServiceAccountName: "build-bot",
				Arguments: wfv1.Arguments{Parameters: []wfv1.Parameter{
					{Name: "revision", Value: wfv1.AnyStringPtr(text(r, 40, "0123456789abcdef"))},
					{Name: "channel", Value: wfv1.AnyStringPtr(word(r, "stable beta edge"))},
					{Name: "verbose", Value: wfv1.AnyStringPtr(strconv.FormatBool(r.IntN(2) == 0))},
				}},
				Templates: templates(text(r, 60, "abcdefghijklmnopqrstuvwxyz -")),
			},
			Status: wfv1.WorkflowStatus{
				Phase:      phase,
				StartedAt:  metav1.NewTime(start),
				Conditions: conditions(phase),
			},
		}
		if !running[i] {
			wf.Status.FinishedAt = metav1.NewTime(start.Add(time.Duration(r.IntN(30)+2) * time.Minute))
		}
		if spec.Jobs > 0 {
			wf.Labels[common.LabelKeyWorkflowTemplate] = fmt.Sprintf("build-%d", i%spec.Jobs)
			wf.Annotations[common.AnnotationKeyMaxConcurrentRuns] = strconv.Itoa(1 + i%3)
			wf.Annotations[common.AnnotationKeyOnConflict] = []string{OnConflictQueue, OnConflictReplace, OnConflictReject}[i%3]
		}
		nodeCount := spec.InlineNodes
		if offload[i] && spec.OffloadNodes > 0 {
			nodeCount = spec.OffloadNodes
		}
		nodes := Nodes(r, name, nodeCount, start, running[i])
		if offload[i] && spec.OffloadNodes > 0 {
			// The repository keeps the nodes as JSON in a record named by a
			// digest of them, as the SQL repository does.
			raw, err := json.Marshal(nodes)
			if err != nil {
				panic(err)
			}
			sum := fnv.New32a()
			_, _ = sum.Write(raw)
			version := "fnv:" + strconv.FormatUint(uint64(sum.Sum32()), 10)
			wf.Status.OffloadNodeStatusVersion = version
			f.Offloads = append(f.Offloads, Offload{UID: string(wf.UID), Version: version, Namespace: namespace, JSON: raw})
			f.Offloaded++
			f.OffloadBytes += len(raw)
			_, _ = content.Write(raw)
		} else {
			wf.Status.Nodes = nodes
		}
		raw, err := json.Marshal(wf)
		if err != nil {
			panic(err)
		}
		f.WorkflowBytes += len(raw)
		_, _ = content.Write(raw)
		f.Workflows = append(f.Workflows, wf)
	}
	f.digest = fmt.Sprintf("%016x", content.Sum64())
	return f
}

// On-conflict policies of a Job (docs/job-concurrency.md).
const (
	OnConflictQueue   = "queue"
	OnConflictReplace = "replace"
	OnConflictReject  = "reject"
)

// Digest identifies the fixture by its content.
func (f *Fixture) Digest() string { return f.digest }

// Objects returns the workflows as the objects a store's Replace takes.
func (f *Fixture) Objects() []any {
	objects := make([]any, len(f.Workflows))
	for i := range f.Workflows {
		objects[i] = f.Workflows[i]
	}
	return objects
}

// Facts describes the fixture for a workload's setup.
func (f *Fixture) Facts() []Fact {
	return []Fact{
		IntFact("workflows", len(f.Workflows), "count"),
		IntFact("active_workflows", f.Active, "count"),
		IntFact("offloaded_workflows", f.Offloaded, "count"),
		IntFact("namespaces", len(f.Namespaces), "count"),
		IntFact("workflow_json_bytes", f.WorkflowBytes, "bytes"),
		IntFact("workflow_json_bytes_mean", f.WorkflowBytes/len(f.Workflows), "bytes"),
		IntFact("offload_json_bytes", f.OffloadBytes, "bytes"),
	}
}

// IntFact is a fact whose value is an integer count.
func IntFact(name string, value int, unit string) Fact {
	return Fact{Name: name, Value: strconv.Itoa(value), Unit: unit}
}

// Nodes returns the node status of a workflow named name: one steps node over
// count pod nodes. A running workflow's nodes are still running.
func Nodes(r *rand.Rand, name string, count int, started time.Time, running bool) wfv1.Nodes {
	steps := []string{"checkout", "unit-tests", "package"}
	phase := wfv1.NodeSucceeded
	if running {
		phase = wfv1.NodeRunning
	}
	nodes := wfv1.Nodes{name: {
		ID: name, Name: name, DisplayName: name, Type: wfv1.NodeTypeSteps, TemplateName: "build",
		Phase: phase, StartedAt: metav1.NewTime(started), Progress: wfv1.Progress(fmt.Sprintf("%d/%d", count, count)),
	}}
	for j := range count {
		step := steps[j%len(steps)]
		id := fmt.Sprintf("%s-%d", name, j)
		node := wfv1.NodeStatus{
			ID: id, Name: fmt.Sprintf("%s-%d", step, j/len(steps)+1), DisplayName: fmt.Sprintf("%s(%d)", step, j),
			Type: wfv1.NodeTypePod, TemplateName: step, Phase: phase, BoundaryID: name,
			StartedAt: metav1.NewTime(started.Add(time.Duration(j) * 20 * time.Second)),
		}
		if !running {
			node.FinishedAt = metav1.NewTime(node.StartedAt.Add(time.Duration(r.IntN(240)+3) * time.Second))
		}
		nodes[id] = node
	}
	return nodes
}

// templates returns a workflow's templates: three container steps of one
// steps template.
func templates(command string) []wfv1.Template {
	container := func() *corev1.Container {
		return &corev1.Container{Name: "main", Image: "docker/whalesay:latest", Command: []string{"sh", "-c"}, Args: []string{command}}
	}
	return []wfv1.Template{
		{Name: "build", Steps: []wfv1.ParallelSteps{
			{Steps: []wfv1.WorkflowStep{{Name: "checkout", Template: "checkout"}, {Name: "unit-tests", Template: "unit-tests"}}},
			{Steps: []wfv1.WorkflowStep{{Name: "package", Template: "package"}}},
		}},
		{Name: "checkout", Container: container()},
		{Name: "unit-tests", Container: container()},
		{Name: "package", Container: container()},
	}
}

func conditions(phase wfv1.WorkflowPhase) []wfv1.Condition {
	condition := wfv1.Condition{Type: wfv1.ConditionTypeCompleted, Status: metav1.ConditionTrue, Message: "workflow " + string(phase)}
	if phase == wfv1.WorkflowRunning {
		condition.Status, condition.Message = metav1.ConditionFalse, "workflow is running"
	}
	return []wfv1.Condition{condition}
}

// draw marks count of n positions, chosen at random.
func draw(r *rand.Rand, n, count int) []bool {
	picked := make([]bool, n)
	for _, i := range r.Perm(n) {
		if count == 0 {
			break
		}
		picked[i] = true
		count--
	}
	return picked
}

func tally(marks []bool) int {
	total := 0
	for _, mark := range marks {
		if mark {
			total++
		}
	}
	return total
}

// uid returns a version-4-like UID, as the API server assigns one.
func uid(r *rand.Rand) types.UID {
	return types.UID(fmt.Sprintf("%08x-%04x-4%03x-%04x-%012x", r.Uint32(), r.Uint32()&0xffff, r.Uint32()&0xfff, 0x8000|r.Uint32()&0xfff, r.Uint64()&0xffffffffffff))
}

// text returns n characters drawn at random from alphabet.
func text(r *rand.Rand, n int, alphabet string) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = alphabet[r.IntN(len(alphabet))]
	}
	return string(b)
}

// word returns one word drawn at random from the space-separated words of
// vocabulary.
func word(r *rand.Rand, vocabulary string) string {
	words := strings.Fields(vocabulary)
	return words[r.IntN(len(words))]
}
