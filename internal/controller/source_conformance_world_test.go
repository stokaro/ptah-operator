package controller

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/runner"
	"github.com/stokaro/ptah-operator/internal/sourcebinding"
	"github.com/stokaro/ptah-operator/internal/sourcecontent"
	"github.com/stokaro/ptah-operator/internal/sourceview"
	"github.com/stokaro/ptah-operator/internal/statusview"
	"github.com/stokaro/ptah-operator/test/runnerharness"
)

// sourceFamily is a resource family a source serves: a PtahSchema reads one
// schema file, a PtahMigration a directory of migrations.
type sourceFamily struct {
	name string
	// schema says the source selects one schema file.
	schema bool
	// newWorld stores a resource of the family whose source is spec, beside
	// objects, under a reconciler that builds its Jobs with the real builder.
	newWorld func(t *testing.T, spec operatorv1alpha1.SourceSpec, objects []client.Object) *conformanceWorld
}

var sourceFamilies = []sourceFamily{
	{name: "PtahSchema", schema: true, newWorld: newSchemaConformanceWorld},
	{name: "PtahMigration", newWorld: newMigrationConformanceWorld},
}

// recordedSource is what a resource recorded of its source after a pass.
type recordedSource struct {
	// revision is the kind's own revision: the ConfigMap's UID and
	// resourceVersion, the Git commit, the HTTPS download digest, or the S3
	// version and object digest. Empty, nothing was recorded.
	revision string
	// content is the content digest of the selected files.
	content string
	// plan is the source binding a plan computed now would carry. A plan is
	// current only while this stays the same.
	plan *operatorv1alpha1.PlanSourceBinding
	// planKept reports a schema still holding the plan it held before the
	// pass. A migration publishes its plan as its own object, so it is
	// false there.
	planKept bool
	// status is the whole of what the resource recorded of its source, to
	// hold a refused pass to having written none of it.
	status any
	// failure is the condition that carries a refusal, if one does.
	failure *metav1.Condition
}

// conformanceWorld is one resource in a fake API server and the manager
// reconciling it. The test plays the Job controller and the kubelet: it runs
// the Jobs the manager builds, in process, through runnerharness.Translate.
type conformanceWorld struct {
	t      *testing.T
	family sourceFamily
	api    client.Client
	logs   *replayLogs
	key    client.ObjectKey

	reconcile func(context.Context, ctrl.Request) (ctrl.Result, error)
	// read is the stored resource as an object of its kind.
	read func() client.Object
	// recorded reads what the resource recorded of its source.
	recorded func() recordedSource
	// sourceFailure is the failure kubectl ptah reads from the stored
	// resource's conditions, the one its Source failure line prints.
	sourceFailure func() *sourceview.Failure
	// settleCycle stores the resource as a finished cycle leaves it: at rest,
	// its source read an hour ago, and, for a schema, a plan computed from
	// what the source resolved to.
	settleCycle func()
	// due makes the source due for a read, with spec as the resource's
	// source; a changed spec is a new generation, as the API server makes it.
	due func(spec operatorv1alpha1.SourceSpec)
	// readOperation is the first read after a Resolve, whose Job fetches the
	// source before its operation starts.
	readOperation string
	// operation is the type and Job of the claim in flight, if any.
	operation func() (string, string, int32)

	mu sync.Mutex
	// refuseCreate, when set, answers a Create in its place.
	refuseCreate func(client.Object) error
	// reads counts the reads of each ConfigMap by name, through the cache
	// and past it.
	reads map[string]int
}

// interceptCreates stamps a UID on what the reconciler creates, as the API
// server does and the fake client does not, and lets a scenario refuse a
// write.
func (w *conformanceWorld) interceptCreates(api client.Client) client.Client {
	return interceptor.NewClient(api.(client.WithWatch), interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, object client.Object, options ...client.GetOption) error {
			if _, configMap := object.(*corev1.ConfigMap); configMap {
				w.mu.Lock()
				if w.reads == nil {
					w.reads = map[string]int{}
				}
				w.reads[key.Name]++
				w.mu.Unlock()
			}
			return c.Get(ctx, key, object, options...)
		},
		Create: func(ctx context.Context, c client.WithWatch, object client.Object, options ...client.CreateOption) error {
			w.mu.Lock()
			refuse := w.refuseCreate
			w.mu.Unlock()
			if refuse != nil {
				if err := refuse(object); err != nil {
					return err
				}
			}
			if object.GetUID() == "" {
				object.SetUID(types.UID("created-" + object.GetName()))
			}
			return c.Create(ctx, object, options...)
		},
	})
}

// gets is how many times the manager read the ConfigMap name.
func (w *conformanceWorld) gets(name string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.reads[name]
}

// clearClaim ends the claim in flight as a finished cycle does, and removes
// the Jobs and Pods it left, so the next claim starts from a clean slate.
func (w *conformanceWorld) clearClaim() {
	w.t.Helper()
	for _, list := range []client.ObjectList{&batchv1.JobList{}, &corev1.PodList{}} {
		if err := w.api.List(context.Background(), list, client.InNamespace(w.key.Namespace)); err != nil {
			w.t.Fatal(err)
		}
		items, err := meta.ExtractList(list)
		if err != nil {
			w.t.Fatal(err)
		}
		for _, item := range items {
			if err := w.api.Delete(context.Background(), item.(client.Object)); err != nil {
				w.t.Fatal(err)
			}
		}
	}
}

// backdateResolution dates a schema's recorded resolution an hour earlier,
// so that a later write of the same field is visible on the fixed clock. A
// migration records no time of its resolution, so there is nothing to move.
func (w *conformanceWorld) backdateResolution() {
	w.t.Helper()
	schema, ok := w.read().(*operatorv1alpha1.PtahSchema)
	if !ok || schema.Status.Source.ResolvedAt == nil {
		return
	}
	before := schema.DeepCopy()
	backdated := metav1.NewTime(schema.Status.Source.ResolvedAt.Add(-time.Hour))
	schema.Status.Source.ResolvedAt = &backdated
	if err := w.api.Status().Patch(context.Background(), schema, client.MergeFrom(before)); err != nil {
		w.t.Fatal(err)
	}
}

// refuseCreates makes refuse answer every Create until it is cleared.
func (w *conformanceWorld) refuseCreates(refuse func(client.Object) error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.refuseCreate = refuse
}

// step reconciles once.
func (w *conformanceWorld) step() error {
	_, err := w.reconcile(context.Background(), ctrl.Request{NamespacedName: w.key})
	return err
}

// mustStep reconciles once and fails on an error.
func (w *conformanceWorld) mustStep() {
	w.t.Helper()
	if err := w.step(); err != nil {
		w.t.Fatalf("Reconcile() error = %v", err)
	}
}

// dispatched reconciles until a claim of operationType has its Job, and
// returns the Job.
func (w *conformanceWorld) dispatched(operationType string) *batchv1.Job {
	w.t.Helper()
	for range 8 {
		if claimed, jobName, _ := w.operation(); claimed == operationType && jobName != "" {
			job := &batchv1.Job{}
			err := w.api.Get(context.Background(), client.ObjectKey{Namespace: w.key.Namespace, Name: jobName}, job)
			if err == nil {
				return job
			}
		}
		w.mustStep()
	}
	claimed, jobName, attempt := w.operation()
	w.t.Fatalf("%s %s never dispatched a %s Job: the claim is %q, Job %q, attempt %d; conditions %#v",
		w.family.name, w.key.Name, operationType, claimed, jobName, attempt, conditionsOf(w.read()))
	return nil
}

// answer plays the Job controller and the kubelet for job: its Pod ran and
// printed frame, and the Job completed. It reconciles until the claim's
// attempt ends, and no further.
func (w *conformanceWorld) answer(job *batchv1.Job, frame []byte) {
	w.t.Helper()
	claimed, _, attempt := w.operation()
	job.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}
	if err := w.api.Status().Update(context.Background(), job); err != nil {
		w.t.Fatal(err)
	}
	if err := w.api.Create(context.Background(), terminalPodForJob(job)); err != nil {
		w.t.Fatal(err)
	}
	w.logs.content = frame
	for range 4 {
		w.mustStep()
		if now, _, nowAttempt := w.operation(); now != claimed || nowAttempt != attempt {
			return
		}
	}
	w.t.Fatalf("%s %s never harvested its %s Job %s", w.family.name, w.key.Name, claimed, job.Name)
}

// cluster is what the kubelet reads for a Pod of the namespace: every
// ConfigMap and Secret stored there.
func (w *conformanceWorld) cluster() runnerharness.Cluster {
	w.t.Helper()
	cluster := runnerharness.Cluster{Secrets: map[string]map[string][]byte{}, ConfigMaps: map[string]map[string][]byte{}}
	configMaps := &corev1.ConfigMapList{}
	if err := w.api.List(context.Background(), configMaps, client.InNamespace(w.key.Namespace)); err != nil {
		w.t.Fatal(err)
	}
	for _, configMap := range configMaps.Items {
		data := map[string][]byte{}
		for key, value := range configMap.Data {
			data[key] = []byte(value)
		}
		for key, value := range configMap.BinaryData {
			data[key] = bytes.Clone(value)
		}
		cluster.ConfigMaps[configMap.Name] = data
	}
	secrets := &corev1.SecretList{}
	if err := w.api.List(context.Background(), secrets, client.InNamespace(w.key.Namespace)); err != nil {
		w.t.Fatal(err)
	}
	for _, secret := range secrets.Items {
		cluster.Secrets[secret.Name] = secret.Data
	}
	return cluster
}

// conditionsOf is the conditions of a schema or a migration, for a failure
// message.
func conditionsOf(object client.Object) []metav1.Condition {
	switch resource := object.(type) {
	case *operatorv1alpha1.PtahSchema:
		return resource.Status.Conditions
	case *operatorv1alpha1.PtahMigration:
		return resource.Status.Conditions
	}
	return nil
}

// conformanceTarget is the database URL Secret every operation Pod names.
// The manager never reads it; the kubelet stand-in resolves it.
func conformanceTarget() *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "database", UID: "database-uid"},
		Data:       map[string][]byte{"url": []byte("postgres://conformance@db.team-a.svc:5432/orders")},
	}
}

func newSchemaConformanceWorld(t *testing.T, spec operatorv1alpha1.SourceSpec, objects []client.Object) *conformanceWorld {
	t.Helper()
	schema := schemaFixture()
	schema.Spec.Desired = spec
	schema.Status.ObservedGeneration = 0
	reconciler, api := fakeReconciler(t, &replayLogs{}, append([]client.Object{schema, conformanceTarget()}, objects...)...)
	w := &conformanceWorld{t: t, api: api, key: client.ObjectKeyFromObject(schema)}
	w.logs = reconciler.Logs.(*replayLogs)
	reconciler.Client = w.interceptCreates(api)
	reconciler.APIReader = reconciler.Client
	reconciler.Jobs = classWorkloadBuilder()
	w.reconcile = reconciler.Reconcile
	stored := func() *operatorv1alpha1.PtahSchema {
		actual := &operatorv1alpha1.PtahSchema{}
		if err := api.Get(context.Background(), w.key, actual); err != nil {
			t.Fatal(err)
		}
		return actual
	}
	w.read = func() client.Object { return stored() }
	w.readOperation = string(operatorv1alpha1.OperationObserve)
	w.operation = func() (string, string, int32) {
		operation := stored().Status.ActiveOperation
		if operation == nil {
			return "", "", 0
		}
		return string(operation.Type), operation.JobName, operation.Attempt
	}
	w.recorded = func() recordedSource { return schemaRecorded(stored()) }
	w.sourceFailure = func() *sourceview.Failure {
		return sourceview.SchemaFailure(statusview.FromConditions(stored().Status.Conditions))
	}
	w.settleCycle = func() {
		w.clearClaim()
		actual := stored()
		before := actual.DeepCopy()
		actual.Status.ActiveOperation = nil
		resolvedAt := metav1.NewTime(reconciler.now().Add(-time.Hour))
		later := metav1.NewTime(reconciler.now().Add(time.Hour))
		actual.Status.Source.ResolvedAt = &resolvedAt
		actual.Status.Phase = operatorv1alpha1.PhaseInSync
		actual.Status.NextReconciliationTime = &later
		_, source := sourcebinding.SchemaPlanSource(actual.Status.Source)
		binding := actual.Status.ExecutionBinding
		actual.Status.Plan = &operatorv1alpha1.CurrentPlanStatus{
			Name: "ptah-plan-0123456789abcdef01234567", UID: "plan-uid", Source: source,
			ExecutionBindingID: binding.Epoch, ControllerStateVersion: binding.ControllerStateVersion,
			PtahVersion: binding.PtahVersion, ExecutorImage: binding.ExecutorImage, RunnerProtocolVersion: binding.RunnerProtocolVersion,
		}
		if err := api.Status().Patch(context.Background(), actual, client.MergeFrom(before)); err != nil {
			t.Fatal(err)
		}
	}
	w.due = func(spec operatorv1alpha1.SourceSpec) {
		actual := stored()
		if !reflect.DeepEqual(actual.Spec.Desired, spec) {
			actual.Spec.Desired = spec
			actual.Generation++
			if err := api.Update(context.Background(), actual); err != nil {
				t.Fatal(err)
			}
		}
		actual = stored()
		before := actual.DeepCopy()
		due := metav1.NewTime(reconciler.now().Add(-time.Minute))
		actual.Status.NextReconciliationTime = &due
		if err := api.Status().Patch(context.Background(), actual, client.MergeFrom(before)); err != nil {
			t.Fatal(err)
		}
	}
	return w
}

func schemaRecorded(schema *operatorv1alpha1.PtahSchema) recordedSource {
	source := schema.Status.Source
	recorded := recordedSource{status: *source.DeepCopy(), planKept: schema.Status.Plan != nil}
	_, recorded.plan = sourcebinding.SchemaPlanSource(source)
	switch {
	case source.ConfigMap != nil && source.Snapshot != nil:
		recorded.revision = string(source.ConfigMap.UID) + "@" + source.ConfigMap.ResourceVersion
		recorded.content = source.Snapshot.ContentDigest
	case source.Git != nil:
		recorded.revision, recorded.content = source.Git.Commit, source.Git.ContentDigest
	case source.HTTPS != nil:
		recorded.revision, recorded.content = source.HTTPS.Digest, source.HTTPS.ContentDigest
	case source.S3 != nil:
		recorded.revision, recorded.content = source.S3.VersionID+"@"+source.S3.Digest, source.S3.ContentDigest
	}
	if failed := meta.FindStatusCondition(schema.Status.Conditions, operatorv1alpha1.ConditionReconciliationFailed); failed != nil &&
		failed.Status == metav1.ConditionTrue {
		recorded.failure = failed.DeepCopy()
	}
	return recorded
}

func newMigrationConformanceWorld(t *testing.T, spec operatorv1alpha1.SourceSpec, objects []client.Object) *conformanceWorld {
	t.Helper()
	migration := migrationFixture()
	migration.Spec.Artifact = spec
	reconciler, api := fakeMigrationReconciler(t, &replayLogs{}, append([]client.Object{migration, conformanceTarget()}, objects...)...)
	w := &conformanceWorld{t: t, api: api, key: client.ObjectKeyFromObject(migration)}
	w.logs = reconciler.Logs.(*replayLogs)
	reconciler.Client = w.interceptCreates(api)
	reconciler.APIReader = reconciler.Client
	reconciler.Jobs = workloadBuilderForMigrations()
	w.reconcile = reconciler.Reconcile
	stored := func() *operatorv1alpha1.PtahMigration {
		actual := &operatorv1alpha1.PtahMigration{}
		if err := api.Get(context.Background(), w.key, actual); err != nil {
			t.Fatal(err)
		}
		return actual
	}
	w.read = func() client.Object { return stored() }
	w.readOperation = string(operatorv1alpha1.MigrationOperationHistory)
	w.operation = func() (string, string, int32) {
		operation := stored().Status.ActiveOperation
		if operation == nil {
			return "", "", 0
		}
		return string(operation.Type), operation.JobName, operation.Attempt
	}
	w.recorded = func() recordedSource { return migrationRecorded(stored()) }
	w.sourceFailure = func() *sourceview.Failure {
		migration := stored()
		operation := ""
		if migration.Status.ActiveOperation != nil {
			operation = string(migration.Status.ActiveOperation.Type)
		}
		return sourceview.MigrationFailure(statusview.FromConditions(migration.Status.Conditions), operation, migration.Status.Artifact != nil)
	}
	w.settleCycle = func() {
		w.clearClaim()
		actual := stored()
		before := actual.DeepCopy()
		actual.Status.ActiveOperation = nil
		later := metav1.NewTime(reconciler.now().Add(time.Hour))
		actual.Status.Phase = operatorv1alpha1.MigrationPhaseInSync
		actual.Status.NextReconciliationTime = &later
		if err := api.Status().Patch(context.Background(), actual, client.MergeFrom(before)); err != nil {
			t.Fatal(err)
		}
	}
	w.due = func(spec operatorv1alpha1.SourceSpec) {
		actual := stored()
		if !reflect.DeepEqual(actual.Spec.Artifact, spec) {
			actual.Spec.Artifact = spec
			actual.Generation++
			if err := api.Update(context.Background(), actual); err != nil {
				t.Fatal(err)
			}
		}
		actual = stored()
		before := actual.DeepCopy()
		due := metav1.NewTime(reconciler.now().Add(-time.Minute))
		actual.Status.NextReconciliationTime = &due
		if err := api.Status().Patch(context.Background(), actual, client.MergeFrom(before)); err != nil {
			t.Fatal(err)
		}
	}
	return w
}

func migrationRecorded(migration *operatorv1alpha1.PtahMigration) recordedSource {
	artifact := migration.Status.Artifact
	recorded := recordedSource{status: []any{artifact.DeepCopy(), migration.Status.ConfigMap.DeepCopy(), migration.Status.SourcePolicy.DeepCopy()}}
	_, recorded.plan = sourcebinding.MigrationPlanSource(artifact, migration.Status.ConfigMap, migration.Status.SourcePolicy)
	switch {
	case artifact == nil:
	case artifact.Snapshot != nil && migration.Status.ConfigMap != nil:
		recorded.revision = string(migration.Status.ConfigMap.UID) + "@" + migration.Status.ConfigMap.ResourceVersion
		recorded.content = artifact.Snapshot.ContentDigest
	case artifact.Git != nil:
		recorded.revision, recorded.content = artifact.Git.Commit, artifact.Git.ContentDigest
	case artifact.HTTPS != nil:
		recorded.revision, recorded.content = artifact.HTTPS.Digest, artifact.HTTPS.ContentDigest
	case artifact.S3 != nil:
		recorded.revision, recorded.content = artifact.S3.VersionID+"@"+artifact.S3.Digest, artifact.S3.ContentDigest
	}
	// A refused claim and a retried one both say why on Progressing.
	if progressing := meta.FindStatusCondition(migration.Status.Conditions, operatorv1alpha1.ConditionMigrationProgressing); progressing != nil &&
		(progressing.Reason == string(operatorv1alpha1.ReasonOperationFailed) || progressing.Reason == string(operatorv1alpha1.ReasonConfigurationError)) {
		recorded.failure = progressing.DeepCopy()
	}
	return recorded
}

// podContainer is one container of a Job's Pod, ready to run in process: its
// environment and arguments as the kubelet hands them over, with every path
// under a mount moved to the directory that stands for the volume.
type podContainer struct {
	name string
	args []string
	env  []string
	// volumes are the local directories that stand for the Pod's volumes.
	volumes map[string]string
	mounts  []runnerharness.Mount
}

// containerOf translates job with runnerharness.Translate, the harness's
// stand-in for the kubelet, writes its volumes under a directory of the
// test's, and returns the container that holds flag among its arguments.
// edit, when set, changes what the kubelet would project before it does.
func (w *conformanceWorld) containerOf(job *batchv1.Job, flag string, edit func(*runnerharness.Cluster)) podContainer {
	w.t.Helper()
	cluster := w.cluster()
	if edit != nil {
		edit(&cluster)
	}
	pod, err := runnerharness.Translate(job, cluster)
	if err != nil {
		w.t.Fatalf("translate Job %s: %v", job.Name, err)
	}
	root := w.t.TempDir()
	volumes := map[string]string{}
	for _, volume := range pod.Volumes {
		directory := filepath.Join(root, volume.Name)
		if err := os.MkdirAll(directory, 0o700); err != nil {
			w.t.Fatal(err)
		}
		for _, entry := range volume.Files {
			file := filepath.Join(directory, filepath.FromSlash(entry.Path))
			if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
				w.t.Fatal(err)
			}
			if err := os.WriteFile(file, entry.Data, 0o600); err != nil {
				w.t.Fatal(err)
			}
		}
		volumes[volume.Name] = directory
	}
	for _, container := range pod.Containers {
		if !slices.Contains(container.Args, flag) {
			continue
		}
		run := podContainer{name: container.Name, volumes: volumes, mounts: slices.Clone(container.Mounts)}
		// The longest mount path first, so a mount inside another wins.
		slices.SortFunc(run.mounts, func(a, b runnerharness.Mount) int { return len(b.Path) - len(a.Path) })
		for _, argument := range container.Args {
			run.args = append(run.args, run.local(argument))
		}
		for _, variable := range container.Env {
			run.env = append(run.env, variable.Name+"="+run.local(variable.Value))
		}
		return run
	}
	w.t.Fatalf("Job %s has no container that takes %s", job.Name, flag)
	return podContainer{}
}

// local is value with a path under one of the container's mounts moved to
// the directory that stands for the volume.
func (c podContainer) local(value string) string {
	for _, mount := range c.mounts {
		if value == mount.Path || strings.HasPrefix(value, mount.Path+"/") {
			return c.volumes[mount.Volume] + value[len(mount.Path):]
		}
	}
	return value
}

// flag is the value after name among the container's arguments.
func (c podContainer) flag(name string) string {
	for index, argument := range c.args {
		if argument == name && index+1 < len(c.args) {
			return c.args[index+1]
		}
	}
	return ""
}

// resolve runs the container as the runner binary runs an operation, and
// returns its result framed as the Pod's log carries it.
func (c podContainer) resolve(t *testing.T, executor runner.Executor) (runner.Result, []byte) {
	t.Helper()
	maxResult, err := strconv.ParseInt(c.flag("--max-result-bytes"), 10, 64)
	if err != nil {
		t.Fatalf("container %s: --max-result-bytes: %v", c.name, err)
	}
	maxPlan, err := strconv.ParseInt(c.flag("--max-plan-bytes"), 10, 64)
	if err != nil {
		t.Fatalf("container %s: --max-plan-bytes: %v", c.name, err)
	}
	var diagnostics bytes.Buffer
	result := runner.Run(context.Background(), runner.Config{
		Operation: runner.Operation(c.flag("--operation")), PtahBinary: c.flag("--ptah-binary"),
		MaxResultBytes: maxResult, MaxPlanBytes: maxPlan, Environment: c.env,
		Diagnostics: &diagnostics, Executor: executor, TempDir: t.TempDir(),
	})
	frame, err := runner.MarshalFrame(result)
	if err != nil {
		t.Fatalf("frame the %s result: %v", c.flag("--operation"), err)
	}
	return result, frame
}

// fetch runs the container as the runner binary runs a fetch or a snapshot
// copy, and returns the directory the files were to be written to.
func (c podContainer) fetch(t *testing.T, executor runner.Executor) (string, error) {
	t.Helper()
	if err := runner.CheckProtocolBinding(c.env); err != nil {
		t.Fatalf("container %s: %v", c.name, err)
	}
	ctx, binary, temp := context.Background(), c.flag("--ptah-binary"), t.TempDir()
	var diagnostics bytes.Buffer
	switch {
	case c.flag("--fetch-git-source") != "":
		destination := c.flag("--fetch-git-source")
		return destination, runner.FetchGitSource(ctx, binary, c.env, destination, temp, executor, &diagnostics)
	case c.flag("--fetch-https-source") != "":
		destination := c.flag("--fetch-https-source")
		return destination, runner.FetchHTTPSSource(ctx, binary, c.env, destination, temp, executor, &diagnostics)
	case c.flag("--fetch-s3-source") != "":
		destination := c.flag("--fetch-s3-source")
		return destination, runner.FetchS3Source(ctx, c.env, destination, temp)
	case c.flag("--materialize-source-snapshot") != "":
		destination := c.flag("--materialize-to")
		return destination, runner.MaterializeSourceSnapshot(c.flag("--materialize-source-snapshot"), destination, c.flag("--content-digest"))
	}
	t.Fatalf("container %s runs no fetch: %q", c.name, c.args)
	return "", nil
}

// errNoFile is readTree's answer for a root that holds no file.
var errNoFile = errors.New("no file")

// readTree reads every file under root back, as the operation container finds
// them. A root that does not exist is reported, not read as empty.
func readTree(root string) ([]sourcecontent.File, error) {
	if _, err := os.Lstat(root); err != nil {
		return nil, err
	}
	var files []sourcecontent.File
	err := filepath.WalkDir(root, func(current string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		relative, err := filepath.Rel(root, current)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(current) // #nosec G304 -- the test's own temporary tree
		files = append(files, sourcecontent.File{Path: filepath.ToSlash(relative), Data: data})
		return err
	})
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, errNoFile
	}
	slices.SortFunc(files, func(a, b sourcecontent.File) int { return strings.Compare(a.Path, b.Path) })
	return files, nil
}
