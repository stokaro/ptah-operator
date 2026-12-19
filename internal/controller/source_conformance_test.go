package controller

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/runner"
	"github.com/stokaro/ptah-operator/internal/s3source"
	"github.com/stokaro/ptah-operator/internal/sourcecontent"
	"github.com/stokaro/ptah-operator/internal/sourcesnapshot"
	"github.com/stokaro/ptah-operator/test/runnerharness"
)

// The shared source conformance suite. Every source kind a PtahSchema and a
// PtahMigration read from passes through the same scenarios, through the
// code the kind really runs: the manager reads a ConfigMap itself; a Git and
// an HTTPS source are pulled by the runner through Ptah, which a stand-in
// plays at the runner's Executor seam; an S3 source is read by the runner's
// own client from a TLS bucket. The manager builds every Job with the real
// builder, the kubelet's part is runnerharness.Translate, and every result
// reaches the manager as the frame the runner prints.
//
// A fetch container calls the runner package's fetch for its kind directly,
// where cmd/ptah-runner first checks the arguments a fetch mode takes. That
// check is cmd/ptah-runner's TestRunRefusesARemoteFetchItWasNotBuiltFor.
//
// One table names the kinds. Each kind has an entry for every scenario: what
// makes the scenario happen to that kind, and the code and words its refusal
// carries, or why the kind cannot express it. The scenario functions are
// shared and assert the same claim of every kind.

// conformanceScenario is one claim every source kind is held to.
type conformanceScenario struct {
	name string
	// stimulated says each kind's entry carries what makes the scenario
	// happen to it.
	stimulated bool
	// refuses says each kind's entry carries the refusal it must end in.
	refuses bool
	run     func(*testing.T, *conformanceRun, conformanceCell)
}

// conformanceCell is one kind's entry for one scenario.
type conformanceCell struct {
	// impossible, when set, is why the kind cannot express the scenario.
	impossible string
	// stimulus moves or breaks the kind's source as the scenario needs.
	stimulus func(*conformanceRun)
	// refusal is what the refusal must say.
	refusal expectedRefusal
	// atFetch says the refusal comes at the fetch before the first read
	// rather than at the Resolve. Only a kind bound can be held there.
	atFetch bool
}

// expectedRefusal is the result code a refusal carries and the words that
// name its reason.
type expectedRefusal struct {
	code, reason string
}

func (e expectedRefusal) set() bool { return e.code != "" && e.reason != "" }

// sourceKind is one kind of source, how a run of it is stood up, and its
// entry for every scenario.
type sourceKind struct {
	name string
	// field is the operatorv1alpha1.SourceSpec field that selects the kind.
	field string
	open  func(*testing.T, sourceFamily) *conformanceRun
	cells map[string]conformanceCell
}

// conformanceRun is one kind's source under one resource family.
type conformanceRun struct {
	t      *testing.T
	family sourceFamily
	world  *conformanceWorld

	// spec is the source the resource names now.
	spec operatorv1alpha1.SourceSpec
	// files are the selected files the source holds now, as the content
	// digest names them.
	files []sourcecontent.File
	// executor plays Ptah for a Git or an HTTPS source; nil for the others.
	executor runner.Executor
	// fetchFlag is the runner argument of the kind's fetch container.
	fetchFlag string
	// projection, when set, changes what the kubelet projects for the
	// fetch.
	projection func(*runnerharness.Cluster)
	// reads counts the reads the kind's source served.
	reads func() int
	// publish makes the source hold files, and updates spec where the
	// source pins what it holds.
	publish func([]sourcecontent.File)
	// policy names a source policy ConfigMap on spec.
	policy func(document string)

	// bucket is an S3 source's bucket.
	bucket *s3Bucket

	// stepErr is the error the last pass of an in-process read returned.
	stepErr error
	// fetchJob is the Job of the first read after the last Resolve.
	fetchJob *batchv1.Job
}

const (
	scenarioUnchanged         = "unchanged source"
	scenarioContentChange     = "content change"
	scenarioInterruptedRead   = "interrupted resolve"
	scenarioPinnedDigest      = "pinned digest mismatch"
	scenarioFetchMismatch     = "fetch of other content"
	scenarioFetchWritesOther  = "fetch writes other bytes"
	scenarioFetchReportsOther = "fetch reports other content"
	scenarioInterruptedFetch  = "interrupted fetch"
	scenarioKindBound         = "kind bound exceeded"
	scenarioPolicyBound       = "policy bound exceeded"
	conformanceSourcePolicy   = "source-policy"
	conformancePolicyMaxBytes = 4
	// maxConfigMapDataBytes is what the API server admits of a ConfigMap's
	// keys and values together (corev1.MaxSecretSize).
	maxConfigMapDataBytes = 1 << 20
)

// policyRefusal is the manager's refusal of a source past the policy's
// maxContentBytes, the same words for every kind.
var policyRefusal = expectedRefusal{code: "source refused", reason: fmt.Sprintf("more than maxContentBytes %d", conformancePolicyMaxBytes)}

var conformanceScenarios = []conformanceScenario{
	{name: scenarioUnchanged, run: runUnchanged},
	{name: scenarioContentChange, stimulated: true, run: runContentChange},
	{name: scenarioInterruptedRead, stimulated: true, refuses: true, run: runRefusedReadKeepsLastGood},
	{name: scenarioPinnedDigest, stimulated: true, refuses: true, run: runRefusedReadKeepsLastGood},
	{name: scenarioFetchMismatch, stimulated: true, refuses: true, run: runRefusedFetch},
	{name: scenarioFetchWritesOther, stimulated: true, refuses: true, run: runRefusedFetch},
	{name: scenarioFetchReportsOther, stimulated: true, refuses: true, run: runRefusedFetch},
	{name: scenarioInterruptedFetch, stimulated: true, refuses: true, run: runRefusedFetch},
	{name: scenarioKindBound, stimulated: true, refuses: true, run: runBoundRecordsNothing},
	{name: scenarioPolicyBound, refuses: true, run: runPolicyBound},
}

// TestSourceConformance runs every scenario against every kind under every
// family, and counts the cells it ran against the cells the table declares.
func TestSourceConformance(t *testing.T) {
	t.Parallel()
	if err := checkConformanceTable(conformanceKinds(), conformanceScenarios); err != nil {
		t.Fatal(err)
	}
	if err := checkImpossibleCells(conformanceKinds(), conformanceImpossible); err != nil {
		t.Fatal(err)
	}
	var started, ran atomic.Int64
	want := int64(0)
	for _, kind := range conformanceKinds() {
		for _, family := range sourceFamilies {
			for _, scenario := range conformanceScenarios {
				cell := kind.cells[scenario.name]
				if cell.impossible != "" {
					continue
				}
				want++
				t.Run(kind.name+"/"+family.name+"/"+scenario.name, func(t *testing.T) {
					t.Parallel()
					started.Add(1)
					run := kind.open(t, family)
					scenario.run(t, run, cell)
					if !t.Failed() {
						ran.Add(1)
					}
				})
			}
		}
	}
	t.Cleanup(func() {
		if err := checkConformanceCount(started.Load(), ran.Load(), want, subtestsNarrowed()); err != nil {
			t.Error(err)
		}
	})
}

// checkConformanceCount refuses a run in which no cell ran, a cell that
// started did not reach its end, or, unless a pattern narrowed the run,
// fewer cells ran than the table declares.
func checkConformanceCount(started, ran, declared int64, narrowed bool) error {
	switch {
	case started == 0:
		return errors.New("no conformance cell ran")
	case ran != started:
		return fmt.Errorf("%d of the %d conformance cells that started reached their end", ran, started)
	case !narrowed && ran != declared:
		return fmt.Errorf("ran %d conformance cells to their end, want the %d the table declares", ran, declared)
	}
	return nil
}

// subtestsNarrowed reports a -run or -skip pattern that selects among
// subtests, under which a run of fewer cells than the table declares is the
// one asked for.
func subtestsNarrowed() bool {
	for _, name := range []string{"test.run", "test.skip"} {
		if pattern := flag.Lookup(name); pattern != nil && (name == "test.skip" && pattern.Value.String() != "" ||
			strings.Contains(pattern.Value.String(), "/")) {
			return true
		}
	}
	return false
}

// checkConformanceTable refuses a table in which a kind has no entry for a
// scenario, an entry for no scenario, an entry that both runs and is
// declared impossible, an impossible entry without a reason, an entry that
// lacks the stimulus or the refusal its scenario needs, or an entry that
// moves the refusal to the fetch in a scenario other than the kind bound.
func checkConformanceTable(kinds []sourceKind, scenarios []conformanceScenario) error {
	if len(kinds) == 0 || len(scenarios) == 0 {
		return errors.New("the conformance table names no kind or no scenario")
	}
	declared := map[string]conformanceScenario{}
	for _, scenario := range scenarios {
		if _, twice := declared[scenario.name]; twice {
			return fmt.Errorf("the scenario %q is declared twice", scenario.name)
		}
		declared[scenario.name] = scenario
	}
	names := map[string]bool{}
	var errs []error
	for _, kind := range kinds {
		if names[kind.name] {
			errs = append(errs, fmt.Errorf("the kind %s is declared twice", kind.name))
		}
		names[kind.name] = true
		for name := range kind.cells {
			if _, known := declared[name]; !known {
				errs = append(errs, fmt.Errorf("%s has an entry for %q, which no scenario declares", kind.name, name))
			}
		}
		for _, scenario := range scenarios {
			cell, present := kind.cells[scenario.name]
			switch {
			case !present:
				errs = append(errs, fmt.Errorf("%s has no entry for %q: run it or say why it cannot", kind.name, scenario.name))
			case cell.impossible != "" && (cell.stimulus != nil || cell.refusal != expectedRefusal{} || cell.atFetch):
				errs = append(errs, fmt.Errorf("%s both runs %q and declares it impossible", kind.name, scenario.name))
			case cell.impossible != "" && strings.TrimSpace(cell.impossible) != cell.impossible:
				errs = append(errs, fmt.Errorf("%s declares %q impossible with a padded reason", kind.name, scenario.name))
			case cell.impossible != "":
			case scenario.stimulated != (cell.stimulus != nil):
				errs = append(errs, fmt.Errorf("%s's entry for %q has a stimulus %t, want %t", kind.name, scenario.name, cell.stimulus != nil, scenario.stimulated))
			case scenario.refuses != cell.refusal.set() || (!scenario.refuses && cell.refusal != expectedRefusal{}):
				errs = append(errs, fmt.Errorf("%s's entry for %q names the refusal %+v, and the scenario refuses: %t", kind.name, scenario.name, cell.refusal, scenario.refuses))
			case cell.atFetch && scenario.name != scenarioKindBound:
				errs = append(errs, fmt.Errorf("%s's entry for %q moves the refusal to the fetch, which only %q reads", kind.name, scenario.name, scenarioKindBound))
			}
		}
	}
	return errors.Join(errs...)
}

// conformanceImpossible is every cell the table declares impossible, as
// kind/scenario. The run counts its cells against the table, so a cell that
// stops running by being declared impossible has to change this list too.
var conformanceImpossible = []string{
	"ConfigMap/" + scenarioFetchReportsOther,
	"ConfigMap/" + scenarioFetchWritesOther,
	"ConfigMap/" + scenarioPinnedDigest,
	"S3/" + scenarioFetchReportsOther,
	"S3/" + scenarioFetchWritesOther,
}

// checkImpossibleCells refuses a table whose impossible cells are not
// exactly want.
func checkImpossibleCells(kinds []sourceKind, want []string) error {
	var got []string
	for _, kind := range kinds {
		for scenario, cell := range kind.cells {
			if cell.impossible != "" {
				got = append(got, kind.name+"/"+scenario)
			}
		}
	}
	slices.Sort(got)
	want = slices.Sorted(slices.Values(want))
	if !slices.Equal(got, want) {
		return fmt.Errorf("the table declares %q impossible, want %q", got, want)
	}
	return nil
}

// checkKindsCoverSourceSpec refuses a kinds table that leaves out a source
// kind the API declares: every pointer to a *SourceSpec struct among spec's
// fields.
func checkKindsCoverSourceSpec(spec reflect.Type, kinds []sourceKind) error {
	covered := map[string]bool{}
	for _, kind := range kinds {
		covered[kind.field] = true
	}
	examined := 0
	var errs []error
	for field := range spec.Fields() {
		if field.Type.Kind() != reflect.Pointer || !strings.HasSuffix(field.Type.Elem().Name(), "SourceSpec") {
			continue
		}
		examined++
		if !covered[field.Name] {
			errs = append(errs, fmt.Errorf("the source kind %s has no row in the conformance table", field.Name))
		}
		delete(covered, field.Name)
	}
	for field := range covered {
		errs = append(errs, fmt.Errorf("the conformance table names %s, which the API does not declare", field))
	}
	if examined == 0 {
		errs = append(errs, fmt.Errorf("%s declares no source kind", spec.Name()))
	}
	return errors.Join(errs...)
}

// The table covers every source kind the API declares beside an OCI
// reference, which is verified by a policy rather than read by content, and
// each kind has an entry for every scenario. Both checks are shown to refuse
// the tables they exist to catch.
func TestSourceConformanceTableIsComplete(t *testing.T) {
	t.Parallel()
	kinds := conformanceKinds()
	if err := checkKindsCoverSourceSpec(reflect.TypeFor[operatorv1alpha1.SourceSpec](), kinds); err != nil {
		t.Fatal(err)
	}
	if err := checkConformanceTable(kinds, conformanceScenarios); err != nil {
		t.Fatal(err)
	}
	if len(kinds) != 4 {
		t.Fatalf("the table names %d kinds, want ConfigMap, Git, HTTPS and S3", len(kinds))
	}
	if err := checkImpossibleCells(kinds, conformanceImpossible); err != nil {
		t.Fatal(err)
	}
	moreImpossible := conformanceKinds()
	moreImpossible[1].cells[scenarioInterruptedFetch] = conformanceCell{impossible: "a reason"}
	if err := checkImpossibleCells(moreImpossible, conformanceImpossible); err == nil || !strings.Contains(err.Error(), "Git/"+scenarioInterruptedFetch) {
		t.Fatalf("a cell newly declared impossible = %v, want it named", err)
	}

	type FTPSourceSpec struct{}
	type withANamedKind struct {
		ConfigMap *operatorv1alpha1.ConfigMapSourceSpec
		Git       *operatorv1alpha1.GitSourceSpec
		HTTPS     *operatorv1alpha1.HTTPSSourceSpec
		S3        *operatorv1alpha1.S3SourceSpec
		FTP       *FTPSourceSpec
	}
	if err := checkKindsCoverSourceSpec(reflect.TypeFor[withANamedKind](), kinds); err == nil || !strings.Contains(err.Error(), "FTP has no row") {
		t.Fatalf("a kind the table leaves out = %v, want it named", err)
	}
	type withoutS3 struct {
		ConfigMap *operatorv1alpha1.ConfigMapSourceSpec
		Git       *operatorv1alpha1.GitSourceSpec
		HTTPS     *operatorv1alpha1.HTTPSSourceSpec
	}
	if err := checkKindsCoverSourceSpec(reflect.TypeFor[withoutS3](), kinds); err == nil || !strings.Contains(err.Error(), "names S3, which the API does not declare") {
		t.Fatalf("a row for a kind the API dropped = %v, want it named", err)
	}
	if err := checkKindsCoverSourceSpec(reflect.TypeFor[struct{ OCIRef string }](), kinds); err == nil ||
		!strings.Contains(err.Error(), "declares no source kind") {
		t.Fatalf("a spec with no kind = %v, want it refused", err)
	}

	stimulus := func(*conformanceRun) {}
	refusal := expectedRefusal{code: "code", reason: "reason"}
	for name, edit := range map[string]struct {
		change func([]sourceKind) []sourceKind
		want   string
	}{
		"a kind with no entry for a scenario": {
			change: func(kinds []sourceKind) []sourceKind { delete(kinds[1].cells, scenarioKindBound); return kinds },
			want:   "Git has no entry for \"kind bound exceeded\"",
		},
		"an entry for no scenario": {
			change: func(kinds []sourceKind) []sourceKind {
				kinds[0].cells["renamed scenario"] = conformanceCell{impossible: "renamed"}
				return kinds
			},
			want: "ConfigMap has an entry for \"renamed scenario\"",
		},
		"an impossible entry that also runs": {
			change: func(kinds []sourceKind) []sourceKind {
				cell := kinds[2].cells[scenarioPinnedDigest]
				cell.impossible = "cannot"
				kinds[2].cells[scenarioPinnedDigest] = cell
				return kinds
			},
			want: "HTTPS both runs",
		},
		"an impossible entry with a padded reason": {
			change: func(kinds []sourceKind) []sourceKind {
				kinds[0].cells[scenarioPinnedDigest] = conformanceCell{impossible: " "}
				return kinds
			},
			want: "padded reason",
		},
		"a stimulated scenario without its stimulus": {
			change: func(kinds []sourceKind) []sourceKind {
				kinds[3].cells[scenarioContentChange] = conformanceCell{}
				return kinds
			},
			want: "S3's entry for \"content change\" has a stimulus false",
		},
		"a refusing scenario without its refusal": {
			change: func(kinds []sourceKind) []sourceKind {
				kinds[3].cells[scenarioInterruptedFetch] = conformanceCell{stimulus: stimulus, refusal: expectedRefusal{code: "code"}}
				return kinds
			},
			want: "S3's entry for \"interrupted fetch\" names the refusal",
		},
		"a refusal on a scenario that does not refuse": {
			change: func(kinds []sourceKind) []sourceKind {
				kinds[1].cells[scenarioUnchanged] = conformanceCell{refusal: refusal}
				return kinds
			},
			want: "Git's entry for \"unchanged source\" names the refusal",
		},
		"a refusal moved to the fetch outside the kind bound": {
			change: func(kinds []sourceKind) []sourceKind {
				cell := kinds[1].cells[scenarioFetchMismatch]
				cell.atFetch = true
				kinds[1].cells[scenarioFetchMismatch] = cell
				return kinds
			},
			want: "Git's entry for \"fetch of other content\" moves the refusal to the fetch",
		},
		"a kind declared twice": {
			change: func(kinds []sourceKind) []sourceKind { return append(kinds, kinds[0]) },
			want:   "ConfigMap is declared twice",
		},
		"no kind at all": {
			change: func([]sourceKind) []sourceKind { return nil },
			want:   "names no kind",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := checkConformanceTable(edit.change(conformanceKinds()), conformanceScenarios)
			if err == nil || !strings.Contains(err.Error(), edit.want) {
				t.Fatalf("checkConformanceTable() = %v, want a refusal naming %q", err, edit.want)
			}
		})
	}
}

// openWith stands up a run of kind under family: the source holding first, the
// resource naming it, and the manager reconciling it.
func (k *sourceKind) openWith(t *testing.T, family sourceFamily, run *conformanceRun, objects []client.Object) *conformanceRun {
	t.Helper()
	run.t, run.family = t, family
	run.world = family.newWorld(t, run.spec, objects)
	run.world.family = family
	return run
}

// resolve takes the resource through a read of its source, to the claim of
// the first read after it, or to the refusal of the read.
func (r *conformanceRun) resolve() runner.Result {
	r.t.Helper()
	r.stepErr, r.fetchJob = nil, nil
	if r.executor == nil && r.fetchFlag == "--materialize-source-snapshot" {
		// The manager reads a ConfigMap itself, in the pass that claims the
		// read.
		for range 6 {
			if r.stepErr = r.world.step(); r.stepErr != nil || r.world.recorded().failure != nil {
				return runner.Result{}
			}
			if claimed, jobName, _ := r.world.operation(); claimed == r.world.readOperation && jobName != "" {
				r.fetchJob = r.world.dispatched(r.world.readOperation)
				return runner.Result{}
			}
		}
		r.t.Fatalf("the ConfigMap source was never read: %#v", r.world.recorded())
	}
	job := r.world.dispatched(string(operatorv1alpha1.OperationResolve))
	result, frame := r.world.containerOf(job, "--operation", nil).resolve(r.t, r.executor)
	r.world.answer(job, frame)
	if r.world.recorded().failure == nil {
		r.fetchJob = r.world.dispatched(r.world.readOperation)
	}
	return result
}

// settled takes a run through its first read and leaves it as a finished
// cycle does.
func (r *conformanceRun) settled() recordedSource {
	r.t.Helper()
	r.resolve()
	r.requireNoRefusal()
	r.world.settleCycle()
	return r.world.recorded()
}

func (r *conformanceRun) requireNoRefusal() {
	r.t.Helper()
	if r.stepErr != nil {
		r.t.Fatalf("the read failed: %v", r.stepErr)
	}
	if failure := r.world.recorded().failure; failure != nil {
		r.t.Fatalf("the read was refused: %s: %s", failure.Reason, failure.Message)
	}
}

// refusal is what refused the last read: the condition that says so, or the
// error the manager's own read returned.
func (r *conformanceRun) refusal() string {
	if r.stepErr != nil {
		return r.stepErr.Error()
	}
	if failure := r.world.recorded().failure; failure != nil {
		return failure.Reason + ": " + failure.Message
	}
	return ""
}

// requireViewNamesTheFailure holds kubectl ptah's reading of the stored
// resource to the failure the manager recorded: the plugin reads the same
// conditions, and its Source failure line carries the same message. A
// refusal the manager's own read returned is recorded nowhere, so there is
// nothing for the plugin to read.
func (r *conformanceRun) requireViewNamesTheFailure() {
	r.t.Helper()
	recorded := r.world.recorded().failure
	if recorded == nil {
		return
	}
	if got := r.world.sourceFailure(); got == nil || got.Message != recorded.Message {
		r.t.Fatalf("kubectl ptah reads the source failure as %#v; the manager recorded %s: %s", got, recorded.Reason, recorded.Message)
	}
	r.t.Logf("kubectl ptah names the failure on %s", r.world.sourceFailure().Condition)
}

// requireRefusal holds what refused the read to the code and the words the
// kind's entry names.
func requireRefusal(t *testing.T, got string, want expectedRefusal) {
	t.Helper()
	if !refusalMatches(got, want) {
		t.Fatalf("the refusal said %q; want the code %q and the reason %q", got, want.code, want.reason)
	}
	t.Logf("refused: %s", got)
}

func refusalMatches(got string, want expectedRefusal) bool {
	return want.set() && strings.Contains(got, want.code) && strings.Contains(got, want.reason)
}

func selectedDigest(t *testing.T, files []sourcecontent.File) string {
	t.Helper()
	digest, err := sourcecontent.Digest(files)
	if err != nil {
		t.Fatal(err)
	}
	return digest
}

// An unchanged source resolves again to the revision and the content digest
// it resolved to before, and the plan computed from it stays current.
func runUnchanged(t *testing.T, r *conformanceRun, _ conformanceCell) {
	first := r.settled()
	if first.revision == "" || first.content != selectedDigest(t, r.files) {
		t.Fatalf("the first read recorded the revision %q and the content %s; want a revision and %s",
			first.revision, first.content, selectedDigest(t, r.files))
	}
	reads := r.reads()
	r.world.due(r.spec)
	r.resolve()
	r.requireNoRefusal()
	again := r.world.recorded()
	if r.reads() <= reads {
		t.Fatalf("the source served %d reads before the second Resolve and %d after; want it read again", reads, r.reads())
	}
	if again.revision != first.revision || again.content != first.content {
		t.Fatalf("an unchanged source resolved to %q and %s; want %q and %s", again.revision, again.content, first.revision, first.content)
	}
	if !reflect.DeepEqual(again.plan, first.plan) || again.planKept != first.planKept {
		t.Fatalf("an unchanged source moved the plan binding from %#v (plan kept %t) to %#v (plan kept %t)",
			first.plan, first.planKept, again.plan, again.planKept)
	}
}

// A content change moves the content digest and the revision the resource
// records, and retires the plan computed from the content before.
func runContentChange(t *testing.T, r *conformanceRun, cell conformanceCell) {
	first := r.settled()
	cell.stimulus(r)
	r.world.due(r.spec)
	r.resolve()
	r.requireNoRefusal()
	moved := r.world.recorded()
	if want := selectedDigest(t, r.files); moved.content != want || moved.content == first.content {
		t.Fatalf("the changed content resolved to %s, after %s; want %s", moved.content, first.content, want)
	}
	if moved.revision == "" || moved.revision == first.revision {
		t.Fatalf("the changed content kept the revision %q", first.revision)
	}
	if reflect.DeepEqual(moved.plan, first.plan) || (r.family.schema && moved.planKept) {
		t.Fatalf("the changed content kept the plan binding %#v (plan kept %t)", moved.plan, moved.planKept)
	}
}

// A read that is interrupted, or reads other bytes than the source pins, is
// refused, and the resource keeps what it recorded of the last good read:
// nothing of the refused read is recorded, and the last read is not dated
// again.
func runRefusedReadKeepsLastGood(t *testing.T, r *conformanceRun, cell conformanceCell) {
	before := r.settled()
	snapshots := snapshotNamesIn(t, r.world.api)
	cell.stimulus(r)
	r.world.due(r.spec)
	r.resolve()
	requireRefusal(t, r.refusal(), cell.refusal)
	r.requireViewNamesTheFailure()
	// A pass or two later the manager has had the chance to go on to the
	// read, and must not have.
	for range 2 {
		_ = r.world.step()
	}
	if claimed, jobName, _ := r.world.operation(); claimed == r.world.readOperation && jobName != "" {
		t.Fatalf("a refused read went on to dispatch the %s Job %s", claimed, jobName)
	}
	after := r.world.recorded()
	if !reflect.DeepEqual(after.status, before.status) {
		t.Fatalf("a refused read changed what the resource recorded of its source:\nbefore %#v\nafter  %#v", before.status, after.status)
	}
	if after := snapshotNamesIn(t, r.world.api); !slices.Equal(after, snapshots) {
		t.Fatalf("a refused read left the snapshots %q, where %q were", after, snapshots)
	}
}

// A fetch that reads other bytes than the Resolve bound, writes other bytes
// than it reports, or is interrupted, is refused by the runner before the
// operation container could read anything: the destination holds nothing.
// The manager reads the step that refused, and keeps what it recorded of
// the source.
func runRefusedFetch(t *testing.T, r *conformanceRun, cell conformanceCell) {
	r.resolve()
	r.requireNoRefusal()
	r.world.backdateResolution()
	before := r.world.recorded()
	snapshots := snapshotNamesIn(t, r.world.api)
	cell.stimulus(r)
	r.requireFetchRefusedKeepsSource(cell, before, snapshots)
}

// requireFetchRefusedKeepsSource runs the fetch of the claimed read, holds
// its refusal to cell's, and has the manager harvest the failed step: the
// manager names the step, and what it recorded of the source and the
// snapshots it holds are before and snapshots.
func (r *conformanceRun) requireFetchRefusedKeepsSource(cell conformanceCell, before recordedSource, snapshots []string) {
	t := r.t
	t.Helper()
	container := r.world.containerOf(r.fetchJob, r.fetchFlag, r.projection)
	destination, err := container.fetch(t, r.executor)
	if err == nil {
		t.Fatalf("the fetch delivered %s", destination)
	}
	requireRefusal(t, err.Error(), cell.refusal)
	if err := requireNothingDelivered(destination); err != nil {
		t.Fatal(err)
	}
	r.world.failStep(r.fetchJob, container.name)
	after := r.world.recorded()
	if after.failure == nil || !strings.Contains(after.failure.Message, "the "+container.name+" step exited 2") {
		t.Fatalf("the manager recorded %#v; want the %s step named", after.failure, container.name)
	}
	r.requireViewNamesTheFailure()
	if !reflect.DeepEqual(after.status, before.status) {
		t.Fatalf("a refused fetch changed what the resource recorded of its source:\nbefore %#v\nafter  %#v", before.status, after.status)
	}
	if after := snapshotNamesIn(t, r.world.api); !slices.Equal(after, snapshots) {
		t.Fatalf("a refused fetch left the snapshots %q, where %q were", after, snapshots)
	}
}

// requireNothingDelivered refuses a destination that holds a file.
func requireNothingDelivered(destination string) error {
	files, err := readTree(destination)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil
	case errors.Is(err, errNoFile):
		return nil
	case err != nil:
		return fmt.Errorf("read the destination: %w", err)
	}
	return fmt.Errorf("a refused fetch left %d files in %s, the first %s", len(files), destination, files[0].Path)
}

// A source past the kind's own bound is refused with the bound's own words.
// Where the Resolve holds the bound, the resource records nothing: no
// revision, no content digest, no snapshot. Where the bound is held at the
// fetch (atFetch), the Resolve has recorded what Ptah reported, and the
// fetch is refused as any refused fetch is: nothing delivered, the step
// named, the recorded source kept.
func runBoundRecordsNothing(t *testing.T, r *conformanceRun, cell conformanceCell) {
	cell.stimulus(r)
	r.resolve()
	if cell.atFetch {
		r.requireNoRefusal()
		r.world.backdateResolution()
		r.requireFetchRefusedKeepsSource(cell, r.world.recorded(), snapshotNamesIn(t, r.world.api))
		return
	}
	requireRefusal(t, r.refusal(), cell.refusal)
	r.requireViewNamesTheFailure()
	if recorded := r.world.recorded(); recorded.revision != "" || recorded.content != "" || recorded.plan != nil {
		t.Fatalf("a source past its bound recorded %#v", recorded)
	}
	if snapshots := snapshotNamesIn(t, r.world.api); len(snapshots) != 0 {
		t.Fatalf("a source past its bound wrote the snapshot %s", snapshots[0])
	}
}

// A source whose selected files hold more than the source policy's
// maxContentBytes is refused by the manager, whatever the kind, and records
// nothing.
func runPolicyBound(t *testing.T, r *conformanceRun, cell conformanceCell) {
	r.policy(fmt.Sprintf("maxContentBytes: %d\n", conformancePolicyMaxBytes))
	r.world.due(r.spec)
	r.resolve()
	requireRefusal(t, r.refusal(), cell.refusal)
	r.requireViewNamesTheFailure()
	if recorded := r.world.recorded(); recorded.revision != "" || recorded.content != "" || recorded.plan != nil {
		t.Fatalf("a source past the policy's bound recorded %#v", recorded)
	}
	if snapshots := snapshotNamesIn(t, r.world.api); len(snapshots) != 0 {
		t.Fatalf("a source past the policy's bound wrote the snapshot %s", snapshots[0])
	}
}

// failStep plays a Job whose fetch step exited 2, as the runner exits on a
// refused fetch, so that the operation container never started. It
// reconciles until the claim's attempt ends.
func (w *conformanceWorld) failStep(job *batchv1.Job, step string) {
	w.t.Helper()
	claimed, _, attempt := w.operation()
	job.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded"}}
	if err := w.api.Status().Update(context.Background(), job); err != nil {
		w.t.Fatal(err)
	}
	pod := terminalPodForJob(job)
	pod.Status.Phase = corev1.PodFailed
	pod.Status.InitContainerStatuses = nil
	for _, container := range job.Spec.Template.Spec.InitContainers {
		status := corev1.ContainerStatus{Name: container.Name, State: corev1.ContainerState{
			Terminated: &corev1.ContainerStateTerminated{ExitCode: 0, Reason: "Completed"},
		}}
		if container.Name == step {
			status.State.Terminated = &corev1.ContainerStateTerminated{ExitCode: 2, Reason: "Error"}
		}
		pod.Status.InitContainerStatuses = append(pod.Status.InitContainerStatuses, status)
		if container.Name == step {
			break
		}
	}
	pod.Status.ContainerStatuses = []corev1.ContainerStatus{{
		Name: executorContainerName, State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "PodInitializing"}},
	}}
	if err := w.api.Create(context.Background(), pod); err != nil {
		w.t.Fatal(err)
	}
	w.logs.content = nil
	for range 4 {
		w.mustStep()
		if now, _, nowAttempt := w.operation(); now != claimed || nowAttempt != attempt {
			return
		}
	}
	w.t.Fatalf("%s %s never harvested its failed %s Job %s", w.family.name, w.key.Name, claimed, job.Name)
}

// conformanceKinds is the table. It is built per call so that a row of the
// completeness test can edit its own copy.
func conformanceKinds() []sourceKind {
	return []sourceKind{configMapKind(), gitKind(), httpsKind(), s3Kind()}
}

// conformanceFiles is what a source of the family holds, in the form the
// content digest names it: the schema file under its own name, or the files
// of the migration directory under their paths in it. second gives other
// content under the same names.
func conformanceFiles(family sourceFamily, second bool) []sourcecontent.File {
	column := "id int"
	if second {
		column = "id bigint"
	}
	if family.schema {
		return []sourcecontent.File{{Path: "schema.sql", Data: []byte("CREATE TABLE orders (" + column + ");\n")}}
	}
	return []sourcecontent.File{
		{Path: "0000000001_create_orders.down.sql", Data: []byte("DROP TABLE orders;\n")},
		{Path: "0000000001_create_orders.up.sql", Data: []byte("CREATE TABLE orders (" + column + ");\n")},
	}
}

// withPolicy names the source policy ConfigMap on spec, and stores it.
func (r *conformanceRun) withPolicy(spec *operatorv1alpha1.SourceSpec, document string) {
	r.t.Helper()
	withSourcePolicy(spec, conformanceSourcePolicy)
	if err := r.world.api.Create(context.Background(), sourcePolicyConfigMap(conformanceSourcePolicy, "source-policy-uid", document)); err != nil {
		r.t.Fatal(err)
	}
}

func configMapKind() sourceKind {
	const name = "app-source"
	kind := sourceKind{name: "ConfigMap", field: "ConfigMap"}
	kind.open = func(t *testing.T, family sourceFamily) *conformanceRun {
		files := conformanceFiles(family, false)
		source := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: name, UID: "app-source-uid"}, Data: map[string]string{}}
		spec := &operatorv1alpha1.ConfigMapSourceSpec{Name: name}
		for _, file := range files {
			source.Data[file.Path] = string(file.Data)
			spec.Items = append(spec.Items, operatorv1alpha1.ConfigMapSourceItem{Key: file.Path, Path: file.Path})
		}
		run := kind.openWith(t, family, &conformanceRun{
			spec: operatorv1alpha1.SourceSpec{ConfigMap: spec}, files: files, fetchFlag: "--materialize-source-snapshot",
		}, []client.Object{source})
		run.reads = func() int { return run.world.gets(name) }
		run.publish = func(files []sourcecontent.File) {
			stored := &corev1.ConfigMap{}
			if err := run.world.api.Get(context.Background(), client.ObjectKey{Namespace: "team-a", Name: name}, stored); err != nil {
				t.Fatal(err)
			}
			stored.Data = map[string]string{}
			for _, file := range files {
				stored.Data[file.Path] = string(file.Data)
			}
			if err := run.world.api.Update(context.Background(), stored); err != nil {
				t.Fatal(err)
			}
			run.files = files
		}
		run.policy = func(document string) { run.withPolicy(&run.spec, document) }
		return run
	}
	snapshotRefused := apierrors.NewServiceUnavailable("etcd leader changed")
	kind.cells = map[string]conformanceCell{
		scenarioUnchanged: {},
		scenarioContentChange: {stimulus: func(r *conformanceRun) {
			r.publish(conformanceFiles(r.family, true))
		}},
		// The read of the API server cannot stop halfway; what can is the
		// write of the snapshot that holds what it read.
		scenarioInterruptedRead: {
			stimulus: func(r *conformanceRun) {
				r.publish(conformanceFiles(r.family, true))
				r.world.refuseCreates(func(object client.Object) error {
					if sourcesnapshot.IsName(object.GetName()) {
						return snapshotRefused
					}
					return nil
				})
			},
			refusal: expectedRefusal{code: "create source snapshot", reason: "etcd leader changed"},
		},
		scenarioPinnedDigest: {impossible: "a ConfigMap source pins no digest: the manager reads the object and computes the content digest itself"},
		// What the kubelet projects for the copy is the snapshot's bytes;
		// a projection that differs from what the snapshot was taken from
		// is copied nowhere.
		scenarioFetchMismatch: {
			stimulus: func(r *conformanceRun) {
				r.projection = func(cluster *runnerharness.Cluster) {
					for name, data := range cluster.ConfigMaps {
						if sourcesnapshot.IsName(name) {
							// The same size, one byte other: only the hash can tell.
							tampered := bytes.Clone(data[sourcecontent.SnapshotFileKey(0)])
							tampered[0] ^= 0x20
							data[sourcecontent.SnapshotFileKey(0)] = tampered
						}
					}
				}
			},
			refusal: expectedRefusal{code: runner.CodeSourceSnapshotMismatch, reason: "does not match its manifest line"},
		},
		scenarioFetchWritesOther:  {impossible: "no pull reports a ConfigMap snapshot: the runner copies it and holds the bytes to the manifest, which the fetch of other content cell refuses"},
		scenarioFetchReportsOther: {impossible: "no pull reports a ConfigMap snapshot: the manifest the runner holds the copy to is the snapshot's own"},
		scenarioInterruptedFetch: {
			stimulus: func(r *conformanceRun) {
				r.projection = func(cluster *runnerharness.Cluster) {
					for name, data := range cluster.ConfigMaps {
						if sourcesnapshot.IsName(name) {
							delete(data, sourcecontent.SnapshotFileKey(len(r.files)-1))
						}
					}
				}
			},
			refusal: expectedRefusal{code: runner.CodeSourceSnapshotMismatch, reason: "the snapshot holds"},
		},
		scenarioKindBound: {
			// The ConfigMap itself stays within the API server's 1 MiB of
			// keys and values; the snapshot adds the manifest to the
			// values, and that no longer fits.
			stimulus: func(r *conformanceRun) {
				files := slices.Clone(r.files)
				room := maxConfigMapDataBytes
				for _, file := range files[1:] {
					room -= len(file.Path) + len(file.Data)
				}
				room -= len(files[0].Path)
				files[0] = sourcecontent.File{Path: files[0].Path, Data: bytes.Repeat([]byte("-"), room)}
				r.publish(files)
			},
			refusal: expectedRefusal{code: "source refused", reason: "do not fit in a snapshot"},
		},
		scenarioPolicyBound: {refusal: policyRefusal},
	}
	return kind
}

func gitKind() sourceKind {
	kind := sourceKind{name: "Git", field: "Git"}
	directory := func(family sourceFamily) string {
		if family.schema {
			return "db"
		}
		return "db/migrations"
	}
	treeOf := func(family sourceFamily, files []sourcecontent.File) map[string]string {
		tree := map[string]string{"README.md": "not part of the source\n"}
		for _, file := range files {
			tree[directory(family)+"/"+file.Path] = string(file.Data)
		}
		return tree
	}
	kind.open = func(t *testing.T, family sourceFamily) *conformanceRun {
		files := conformanceFiles(family, false)
		remote := newGitRemote(t, treeOf(family, files))
		selected := directory(family)
		if family.schema {
			selected += "/" + files[0].Path
		}
		standIn := &ptahStandIn{git: remote}
		spec := &operatorv1alpha1.GitSourceSpec{URL: "https://git.example.com/acme/app.git", Ref: operatorv1alpha1.GitRef{Branch: "main"}, Path: selected}
		run := kind.openWith(t, family, &conformanceRun{
			spec: operatorv1alpha1.SourceSpec{Git: spec}, files: files, executor: standIn, fetchFlag: "--fetch-git-source",
		}, nil)
		run.reads = standIn.count
		run.publish = func(files []sourcecontent.File) {
			remote.commit(t, treeOf(family, files))
			run.files = files
		}
		run.policy = func(document string) { run.withPolicy(&run.spec, document) }
		return run
	}
	gitRemoteOf := func(r *conformanceRun) *gitRemote { return r.executor.(*ptahStandIn).git }
	kind.cells = map[string]conformanceCell{
		scenarioUnchanged: {},
		scenarioContentChange: {stimulus: func(r *conformanceRun) {
			r.publish(conformanceFiles(r.family, true))
		}},
		// The interruption is the stand-in's: it writes part of the
		// selection and exits 1, which is all the runner sees of it. The
		// refusal is held to the code and the exit, not to the stand-in's
		// own words.
		scenarioInterruptedRead: {
			stimulus: func(r *conformanceRun) {
				r.publish(conformanceFiles(r.family, true))
				r.executor.(*ptahStandIn).setFault(pullInterrupted)
			},
			refusal: expectedRefusal{code: "child_exit", reason: "ptah exited with code 1"},
		},
		// A commit id names its content, so the pin holds unless the remote
		// answers another commit for it; the runner holds the pull to the
		// commit it asked for.
		scenarioPinnedDigest: {
			stimulus: func(r *conformanceRun) {
				pinned := gitRemoteOf(r).head()
				other := gitRemoteOf(r).commit(r.t, treeOf(r.family, conformanceFiles(r.family, true)))
				gitRemoteOf(r).answerWith(pinned, other)
				spec := *r.spec.Git
				spec.Ref = operatorv1alpha1.GitRef{Commit: pinned.String()}
				r.spec.Git = &spec
			},
			refusal: expectedRefusal{code: "invalid_resolve_output", reason: "the pull read another commit than the one asked for"},
		},
		scenarioFetchMismatch: {
			stimulus: func(r *conformanceRun) {
				resolved := gitRemoteOf(r).head()
				other := gitRemoteOf(r).commit(r.t, treeOf(r.family, conformanceFiles(r.family, true)))
				gitRemoteOf(r).answerWith(resolved, other)
			},
			refusal: expectedRefusal{code: runner.CodeGitSourceRefused, reason: "the pull read sha256:"},
		},
		// The pull reports the commit and the content the Resolve bound, and
		// writes other bytes: only the hash of what was written tells.
		scenarioFetchWritesOther: {
			stimulus: func(r *conformanceRun) { r.executor.(*ptahStandIn).setFault(pullWritesOther) },
			refusal:  expectedRefusal{code: runner.CodeGitSourceRefused, reason: "the files the pull wrote give sha256:"},
		},
		// The pull reads the commit the Resolve bound and reports other
		// content at it: the report alone tells.
		scenarioFetchReportsOther: {
			stimulus: func(r *conformanceRun) { r.executor.(*ptahStandIn).setFault(pullReportsOther) },
			refusal:  expectedRefusal{code: runner.CodeGitSourceRefused, reason: "the pull read sha256:"},
		},
		scenarioInterruptedFetch: {
			stimulus: func(r *conformanceRun) { r.executor.(*ptahStandIn).setFault(pullInterrupted) },
			refusal:  expectedRefusal{code: runner.CodeGitSourceRefused, reason: "ptah exited with code 1"},
		},
		// The Resolve records what Ptah reports, oversize file included;
		// the bound is held where the bytes are written, by the fetch.
		scenarioKindBound: {
			stimulus: func(r *conformanceRun) { r.executor.(*ptahStandIn).setFault(pullOversize) },
			refusal:  expectedRefusal{code: runner.CodeGitSourceRefused, reason: sourcecontent.ErrTooLarge.Error()},
			atFetch:  true,
		},
		scenarioPolicyBound: {refusal: policyRefusal},
	}
	return kind
}

// httpsDownload is what an HTTPS or an S3 source of the family downloads: a
// schema file as itself, a migration directory in a tar.gz archive.
func httpsDownload(t *testing.T, family sourceFamily, files []sourcecontent.File) []byte {
	t.Helper()
	if family.schema {
		return files[0].Data
	}
	return tarGzip(t, "app-1.0/db/migrations", files)
}

func httpsSelection(family sourceFamily) (operatorv1alpha1.HTTPSFormat, string) {
	if family.schema {
		return operatorv1alpha1.HTTPSFormatFile, "schema.sql"
	}
	return operatorv1alpha1.HTTPSFormatTarGzip, "app-1.0/db/migrations"
}

func httpsKind() sourceKind {
	kind := sourceKind{name: "HTTPS", field: "HTTPS"}
	kind.open = func(t *testing.T, family sourceFamily) *conformanceRun {
		files := conformanceFiles(family, false)
		remote := &httpsRemote{}
		format, selected := httpsSelection(family)
		download := httpsDownload(t, family, files)
		url := "https://artifacts.example.com/acme/app-1"
		remote.serve(url, download)
		standIn := &ptahStandIn{https: remote}
		spec := &operatorv1alpha1.HTTPSSourceSpec{URL: url, Digest: downloadDigest(download), Format: format, Path: selected}
		run := kind.openWith(t, family, &conformanceRun{
			spec: operatorv1alpha1.SourceSpec{HTTPS: spec}, files: files, executor: standIn, fetchFlag: "--fetch-https-source",
		}, nil)
		run.reads = standIn.count
		run.publish = func(files []sourcecontent.File) {
			download := httpsDownload(t, family, files)
			next := *run.spec.HTTPS
			next.URL, next.Digest = next.URL+"-republished", downloadDigest(download)
			remote.serve(next.URL, download)
			run.spec.HTTPS, run.files = &next, files
		}
		run.policy = func(document string) { run.withPolicy(&run.spec, document) }
		return run
	}
	remoteOf := func(r *conformanceRun) *httpsRemote { return r.executor.(*ptahStandIn).https }
	kind.cells = map[string]conformanceCell{
		scenarioUnchanged: {},
		scenarioContentChange: {stimulus: func(r *conformanceRun) {
			r.publish(conformanceFiles(r.family, true))
		}},
		// The interruption is the stand-in's, as for Git.
		scenarioInterruptedRead: {
			stimulus: func(r *conformanceRun) {
				r.publish(conformanceFiles(r.family, true))
				r.executor.(*ptahStandIn).setFault(pullInterrupted)
			},
			refusal: expectedRefusal{code: "child_exit", reason: "ptah exited with code 1"},
		},
		scenarioPinnedDigest: {
			stimulus: func(r *conformanceRun) {
				remoteOf(r).serve(r.spec.HTTPS.URL, httpsDownload(r.t, r.family, conformanceFiles(r.family, true)))
			},
			refusal: expectedRefusal{code: "invalid_resolve_output", reason: "the pull read the download sha256:"},
		},
		scenarioFetchMismatch: {
			stimulus: func(r *conformanceRun) {
				remoteOf(r).serve(r.spec.HTTPS.URL, httpsDownload(r.t, r.family, conformanceFiles(r.family, true)))
			},
			refusal: expectedRefusal{code: runner.CodeHTTPSSourceRefused, reason: "from the download sha256:"},
		},
		scenarioFetchWritesOther: {
			stimulus: func(r *conformanceRun) { r.executor.(*ptahStandIn).setFault(pullWritesOther) },
			refusal:  expectedRefusal{code: runner.CodeHTTPSSourceRefused, reason: "the files the pull wrote give sha256:"},
		},
		scenarioFetchReportsOther: {
			stimulus: func(r *conformanceRun) { r.executor.(*ptahStandIn).setFault(pullReportsOther) },
			refusal:  expectedRefusal{code: runner.CodeHTTPSSourceRefused, reason: "the pull read sha256:"},
		},
		scenarioInterruptedFetch: {
			stimulus: func(r *conformanceRun) { r.executor.(*ptahStandIn).setFault(pullInterrupted) },
			refusal:  expectedRefusal{code: runner.CodeHTTPSSourceRefused, reason: "ptah exited with code 1"},
		},
		// As for Git, the bound is held by the fetch.
		scenarioKindBound: {
			stimulus: func(r *conformanceRun) { r.executor.(*ptahStandIn).setFault(pullOversize) },
			refusal:  expectedRefusal{code: runner.CodeHTTPSSourceRefused, reason: sourcecontent.ErrTooLarge.Error()},
			atFetch:  true,
		},
		scenarioPolicyBound: {refusal: policyRefusal},
	}
	return kind
}

func s3Kind() sourceKind {
	const caName = "s3-ca"
	kind := sourceKind{name: "S3", field: "S3"}
	key := func(family sourceFamily) string {
		if family.schema {
			return "acme/schema.sql"
		}
		return "acme/app-1.0.tar.gz"
	}
	kind.open = func(t *testing.T, family sourceFamily) *conformanceRun {
		files := conformanceFiles(family, false)
		bucket := newS3Bucket(t)
		body := httpsDownload(t, family, files)
		bucket.put(key(family), s3Version{id: "version-1", body: body})
		format, selected := httpsSelection(family)
		ca := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: caName, UID: "s3-ca-uid"}, Data: map[string]string{"ca.pem": string(bucket.ca)}}
		spec := &operatorv1alpha1.S3SourceSpec{
			Endpoint: bucket.server.URL, Region: "us-east-1", Bucket: conformanceBucket, Key: key(family),
			Digest: downloadDigest(body), Format: format, Path: selected,
			Transport: operatorv1alpha1.S3TransportSpec{CAFrom: &corev1.ConfigMapKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: caName}, Key: "ca.pem"}},
		}
		run := kind.openWith(t, family, &conformanceRun{
			spec: operatorv1alpha1.SourceSpec{S3: spec}, files: files, fetchFlag: "--fetch-s3-source",
		}, []client.Object{ca})
		run.reads = bucket.requests
		versions := 1
		run.publish = func(files []sourcecontent.File) {
			body := httpsDownload(t, family, files)
			versions++
			bucket.put(key(family), s3Version{id: fmt.Sprintf("version-%d", versions), body: body})
			next := *run.spec.S3
			next.Digest = downloadDigest(body)
			run.spec.S3, run.files = &next, files
		}
		run.policy = func(document string) { run.withPolicy(&run.spec, document) }
		run.bucket = bucket
		return run
	}
	kind.cells = map[string]conformanceCell{
		scenarioUnchanged: {},
		scenarioContentChange: {stimulus: func(r *conformanceRun) {
			r.publish(conformanceFiles(r.family, true))
		}},
		scenarioInterruptedRead: {
			stimulus: func(r *conformanceRun) {
				r.publish(conformanceFiles(r.family, true))
				r.bucket.replace(key(r.family), "version-2", func(version *s3Version) { version.truncate = len(version.body) / 2 })
			},
			refusal: expectedRefusal{code: runner.CodeS3SourceRefused, reason: "object ended early"},
		},
		// The object at the key is overwritten with other bytes: the
		// current version is no longer what the spec pins.
		scenarioPinnedDigest: {
			stimulus: func(r *conformanceRun) {
				r.bucket.put(key(r.family), s3Version{id: "version-overwritten", body: httpsDownload(r.t, r.family, conformanceFiles(r.family, true))})
			},
			refusal: expectedRefusal{code: runner.CodeS3SourceRefused, reason: "object digest differs"},
		},
		scenarioFetchMismatch: {
			stimulus: func(r *conformanceRun) {
				r.bucket.replace(key(r.family), "version-1", func(version *s3Version) {
					version.body = httpsDownload(r.t, r.family, conformanceFiles(r.family, true))
				})
			},
			refusal: expectedRefusal{code: runner.CodeS3SourceRefused, reason: "object digest differs"},
		},
		scenarioFetchWritesOther:  {impossible: "no pull reports an S3 object: the runner reads it with its own client and hashes each file as it writes it"},
		scenarioFetchReportsOther: {impossible: "no pull reports an S3 object: the digest the runner holds the files to is the one it computes as it writes them"},
		scenarioInterruptedFetch: {
			stimulus: func(r *conformanceRun) {
				r.bucket.replace(key(r.family), "version-1", func(version *s3Version) { version.truncate = len(version.body) / 2 })
			},
			refusal: expectedRefusal{code: runner.CodeS3SourceRefused, reason: "object ended early"},
		},
		// The object streams one byte past the bound with no declared
		// length, so only the count of what was read can refuse it. A
		// declared length past the bound is refused before the first byte
		// is read; internal/s3source's TestADownloadIsBounded holds that.
		scenarioKindBound: {
			stimulus: func(r *conformanceRun) {
				r.bucket.replace(key(r.family), "version-1", func(version *s3Version) { version.streamed = s3source.MaxDownloadBytes + 1 })
			},
			refusal: expectedRefusal{code: runner.CodeS3SourceRefused, reason: fmt.Sprintf("gave more than %d bytes", s3source.MaxDownloadBytes)},
		},
		scenarioPolicyBound: {refusal: policyRefusal},
	}
	return kind
}

// The filters the scenarios read through refuse what they exist to refuse.
func TestSourceConformanceFiltersRefuse(t *testing.T) {
	t.Parallel()
	want := expectedRefusal{code: runner.CodeGitSourceRefused, reason: "ptah exited with code 1"}
	if !refusalMatches(runner.CodeGitSourceRefused+": ptah exited with code 1: refused", want) {
		t.Fatal("the refusal match refused the refusal it names")
	}
	for _, got := range []string{
		runner.CodeHTTPSSourceRefused + ": ptah exited with code 1: refused",
		runner.CodeGitSourceRefused + ": ptah exited with code 2",
		"",
	} {
		if refusalMatches(got, want) {
			t.Errorf("the refusal match admitted %q", got)
		}
	}
	if refusalMatches("anything", expectedRefusal{}) {
		t.Error("an empty expectation admitted a refusal")
	}

	if err := checkConformanceCount(62, 62, 62, false); err != nil {
		t.Fatalf("a whole run: %v", err)
	}
	if err := checkConformanceCount(3, 3, 62, true); err != nil {
		t.Fatalf("a run a pattern narrowed: %v", err)
	}
	for name, count := range map[string]struct {
		started, ran int64
		narrowed     bool
	}{
		"no cell":                       {},
		"no cell under a pattern":       {narrowed: true},
		"a cell that stopped":           {started: 62, ran: 61},
		"a cell that stopped, narrowed": {started: 3, ran: 2, narrowed: true},
		"fewer cells than declared":     {started: 61, ran: 61},
	} {
		if err := checkConformanceCount(count.started, count.ran, 62, count.narrowed); err == nil {
			t.Errorf("checkConformanceCount() admitted %s", name)
		}
	}

	empty := t.TempDir()
	if err := requireNothingDelivered(empty); err != nil {
		t.Fatalf("an empty destination: %v", err)
	}
	if err := requireNothingDelivered(empty + "/absent"); err != nil {
		t.Fatalf("an absent destination: %v", err)
	}
	written := t.TempDir()
	if err := os.MkdirAll(written+"/nested", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(written+"/nested/0001.up.sql", []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := requireNothingDelivered(written); err == nil || !strings.Contains(err.Error(), "nested/0001.up.sql") {
		t.Fatalf("a destination holding a file = %v, want it refused", err)
	}

	failure := &metav1.Condition{Type: operatorv1alpha1.ConditionReconciliationFailed, Status: metav1.ConditionTrue, Message: "refused"}
	schemaWith := func(conditions ...metav1.Condition) *operatorv1alpha1.PtahSchema {
		schema := schemaFixture()
		schema.Status.Conditions = conditions
		return schema
	}
	if got := schemaRecorded(schemaWith(*failure)).failure; got == nil || got.Message != "refused" {
		t.Fatalf("a failed schema read as %#v", got)
	}
	cleared := *failure
	cleared.Status = metav1.ConditionFalse
	if got := schemaRecorded(schemaWith(cleared)).failure; got != nil {
		t.Fatalf("a cleared failure read as %#v", got)
	}
	migration := migrationFixture()
	migration.Status.Conditions = []metav1.Condition{{
		Type: operatorv1alpha1.ConditionMigrationProgressing, Status: metav1.ConditionTrue,
		Reason: string(operatorv1alpha1.ReasonOperationFailed), Message: "the step exited 2",
	}}
	if got := migrationRecorded(migration).failure; got == nil || got.Message != "the step exited 2" {
		t.Fatalf("a failed migration read as %#v", got)
	}
	migration.Status.Conditions[0].Reason = "Resolving"
	if got := migrationRecorded(migration).failure; got != nil {
		t.Fatalf("a migration at work read as failed: %#v", got)
	}
}
