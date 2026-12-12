package e2e

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	validationfield "k8s.io/apimachinery/pkg/util/validation/field"

	ptahv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/planseal"
	"github.com/stokaro/ptah-operator/internal/workload"
)

// secretStoreFile is a file the driver could have written, with both chart
// packages present on disk.
func secretStoreFile(t *testing.T) (secretStoreInputs, map[string]any) {
	t.Helper()
	directory := t.TempDir()
	charts := map[string]string{}
	for _, name := range []string{"secrets-store-csi-driver.tgz", "vault.tgz"} {
		path := filepath.Join(directory, name)
		if err := os.WriteFile(path, []byte("chart"), 0o600); err != nil {
			t.Fatal(err)
		}
		charts[name] = path
	}
	registry := "e2e-registry.ptah-e2e.svc.cluster.local:5000/"
	inputs := secretStoreInputs{
		DriverImage:        registry + "secrets-store-driver@" + builderDigest('1'),
		RegistrarImage:     registry + "csi-node-driver-registrar@" + builderDigest('2'),
		LivenessProbeImage: registry + "csi-livenessprobe@" + builderDigest('3'),
		VaultImage:         registry + "vault@" + builderDigest('4'),
		ProviderImage:      registry + "vault-csi-provider@" + builderDigest('5'),
		DriverChart:        charts["secrets-store-csi-driver.tgz"],
		VaultChart:         charts["vault.tgz"],
	}
	document := map[string]any{
		"driverImage": inputs.DriverImage, "registrarImage": inputs.RegistrarImage,
		"livenessProbeImage": inputs.LivenessProbeImage, "vaultImage": inputs.VaultImage,
		"providerImage": inputs.ProviderImage, "driverChart": inputs.DriverChart, "vaultChart": inputs.VaultChart,
	}
	return inputs, document
}

func TestReadSecretStoreInputsRefusesWhatTheRowCannotInstall(t *testing.T) {
	t.Parallel()
	want, document := secretStoreFile(t)
	encoded, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	got, err := readSecretStoreInputs(encoded)
	if err != nil || got != want {
		t.Fatalf("readSecretStoreInputs() = %+v, %v; want %+v", got, err, want)
	}
	for _, test := range []struct {
		name   string
		edit   func(map[string]any)
		refuse string
	}{
		{"a run that mirrored nothing", func(document map[string]any) { clear(document) }, "driverImage"},
		{"a tagged image", func(document map[string]any) {
			document["vaultImage"] = "e2e-registry:5000/vault:2.0.4"
		}, "vaultImage"},
		{"a tag beside the digest", func(document map[string]any) {
			document["providerImage"] = "e2e-registry:5000/vault-csi-provider:1.7.4@" + builderDigest('5')
		}, "providerImage"},
		{"a short digest", func(document map[string]any) {
			document["registrarImage"] = "e2e-registry:5000/csi-node-driver-registrar@sha256:abc"
		}, "registrarImage"},
		{"a chart that is not a package", func(document map[string]any) {
			document["vaultChart"] = strings.TrimSuffix(document["vaultChart"].(string), ".tgz")
		}, "vaultChart"},
		{"a chart that is not on disk", func(document map[string]any) {
			document["driverChart"] = filepath.Join(t.TempDir(), "absent.tgz")
		}, "driverChart"},
		{"a field the row does not read", func(document map[string]any) { document["injectorImage"] = "x" }, "unknown field"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			_, document := secretStoreFile(t)
			test.edit(document)
			encoded, err := json.Marshal(document)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := readSecretStoreInputs(encoded); err == nil || !strings.Contains(err.Error(), test.refuse) {
				t.Fatalf("readSecretStoreInputs() error = %v, want one naming %s", err, test.refuse)
			}
		})
	}
}

// The charts write an image as repository@digest (the driver's) or as
// repository:tag (Vault's), so each set of values has to carry the digest the
// driver mirrored and nothing a tag could move.
func TestSecretStoreChartValuesPinEveryImage(t *testing.T) {
	t.Parallel()
	inputs, _ := secretStoreFile(t)
	driver, err := secretsStoreDriverValues(inputs, "pull", "vault")
	if err != nil {
		t.Fatal(err)
	}
	vault, err := vaultValues(inputs, "pull")
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(map[string]any{"driver": driver, "vault": vault})
	if err != nil {
		t.Fatal(err)
	}
	for _, digest := range []byte("12345") {
		if !strings.Contains(string(encoded), builderDigest(digest)) {
			t.Fatalf("the chart values do not carry digest %s: %s", builderDigest(digest), encoded)
		}
	}
	linux := driver["linux"].(map[string]any)
	if image := linux["image"].(map[string]any); image["digest"] != builderDigest('1') ||
		image["repository"] != strings.TrimSuffix(inputs.DriverImage, "@"+builderDigest('1')) {
		t.Fatalf("driver image = %v", image)
	}
	if requests := driver["tokenRequests"].([]any); len(requests) != 1 ||
		requests[0].(map[string]any)["audience"] != "vault" {
		t.Fatalf("token requests = %v, want the store's audience alone", requests)
	}
	server := vault["server"].(map[string]any)
	if image := server["image"].(map[string]any); image["tag"] != "pinned@"+builderDigest('4') {
		t.Fatalf("Vault server image = %v", image)
	}
	inputs.VaultImage = "e2e-registry:5000/vault:2.0.4"
	if _, err := vaultValues(inputs, "pull"); err == nil {
		t.Fatal("Vault values were built from a tagged image")
	}
}

// classTargetSchema is the row's schema as the builder reads it: the target
// and the development database name a class and its object each, and the
// execution names the ServiceAccount the Vault role binds.
func classTargetSchema() *ptahv1alpha1.PtahSchema {
	schema := sourceContractSchema(ptahv1alpha1.RegistryAuthEnvironment)
	schema.Spec.Target.URLFrom = nil
	schema.Spec.Target.URLFromSecretProviderClass = &ptahv1alpha1.SecretProviderClassObjectSelector{
		Name: "e2e-store-orders", ObjectName: "orders-url",
	}
	schema.Spec.Dev = &ptahv1alpha1.DatabaseTargetRef{
		URLFromSecretProviderClass: &ptahv1alpha1.SecretProviderClassObjectSelector{
			Name: "e2e-store-scratch", ObjectName: "scratch-url",
		},
	}
	schema.Spec.Execution.ServiceAccountName = "e2e-store-operations"
	return schema
}

// classTargetJobs are the Observe and Plan Jobs the manager's builder writes
// for the row's schema, read back through JSON as the API server returns them.
func classTargetJobs(t *testing.T) []batchv1.Job {
	t.Helper()
	var key planseal.PublicKey
	for index := range key {
		key[index] = byte(index)
	}
	builder := workload.Builder{
		ExecutorImage: "example.invalid/ptah@" + builderDigest('d'), RunnerImage: "example.invalid/operator@" + builderDigest('e'),
		PtahVersion: "v0.3.0", ControllerImage: "example.invalid/manager@" + builderDigest('f'),
		ControllerRevision: "controller-test-revision", ControllerStateVersion: 1, PlanSealPublicKey: key,
	}
	schema := classTargetSchema()
	var jobs []batchv1.Job
	for _, operation := range []ptahv1alpha1.OperationType{ptahv1alpha1.OperationObserve, ptahv1alpha1.OperationPlan} {
		active := ptahv1alpha1.ActiveOperationStatus{
			Type: operation, ID: builderDigest('8'), InputFingerprint: builderDigest('f'),
			ExecutionBindingID: schema.Status.ExecutionBinding.Epoch,
			StartedAt:          metav1.NewTime(time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)), Attempt: 1,
			Target: &ptahv1alpha1.DatabaseTargetBinding{
				Engine:                     schema.Spec.Target.Engine,
				URLFromSecretProviderClass: schema.Spec.Target.URLFromSecretProviderClass.DeepCopy(),
			},
			Source: &ptahv1alpha1.SourceAccessBinding{
				ResolvedReference: schema.Status.Source.ResolvedReference, Digest: schema.Status.Source.Digest,
				RegistryAuthFrom: schema.Spec.Desired.RegistryAuthFrom.DeepCopy(),
				Transport:        *schema.Spec.Desired.Transport.DeepCopy(),
			},
			CoordinationDigest: builderDigest('c'), TargetIdentityDigest: builderDigest('b'),
			ObservationSeverity: schema.Spec.Policy.DriftSeverity, ObservationConnectTimeout: schema.Spec.Execution.ConnectTimeout,
			ObservationLockTimeout: schema.Spec.Policy.LockTimeout,
		}
		if operation == ptahv1alpha1.OperationPlan {
			active.LeaseDurationSeconds = 660
			active.ObservationDev = schema.Spec.Dev.DeepCopy()
		}
		job, err := builder.Build(schema.DeepCopy(), active, nil)
		if err != nil {
			t.Fatalf("Build(%s) error = %v", operation, err)
		}
		encoded, err := json.Marshal(job)
		if err != nil {
			t.Fatal(err)
		}
		var roundTripped batchv1.Job
		if err := json.Unmarshal(encoded, &roundTripped); err != nil {
			t.Fatal(err)
		}
		jobs = append(jobs, roundTripped)
	}
	return jobs
}

// classTargetFiles are the URL files the row holds each of the builder's Jobs
// to: the target's for every operation, and the development database's for a
// Plan.
func classTargetFiles(t *testing.T, job *batchv1.Job) []classFile {
	t.Helper()
	target := targetURLFile.from("e2e-store-orders", "orders-url")
	switch operation := job.Labels[labelOperation]; operation {
	case "observe":
		return []classFile{target}
	case "plan":
		return []classFile{target, devURLFile.from("e2e-store-scratch", "scratch-url")}
	default:
		t.Fatalf("the builder wrote a %q Job", operation)
		return nil
	}
}

// The builder's three URL files are the volumes and the variables the data
// plane's filters know, so a URL the row does not name is still one it looks
// for.
func TestDatabaseURLFilesAreTheFiltersOwn(t *testing.T) {
	t.Parallel()
	if len(databaseURLFiles) != len(databaseURLVolumes) {
		t.Fatalf("%d URL files for %d URL volumes", len(databaseURLFiles), len(databaseURLVolumes))
	}
	for index, file := range databaseURLFiles {
		if file.volume != databaseURLVolumes[index] || !slices.Contains(databaseURLVariables, file.variable) ||
			file.class != "" || file.object != "" {
			t.Errorf("URL file %+v is not URL volume %s with one of the variables the filters read", file, databaseURLVolumes[index])
		}
	}
}

// The row holds the operator's Jobs to classURLDelivery, so the Jobs the
// manager's builder writes have to pass it, and every way of reaching a URL
// past the one container and its volumes has to be refused.
func TestClassURLDeliveryHoldsTheBuildersJobs(t *testing.T) {
	t.Parallel()
	jobs := classTargetJobs(t)
	for index := range jobs {
		if err := classURLDelivery(&jobs[index], classTargetFiles(t, &jobs[index])...); err != nil {
			t.Fatalf("the builder's %s Job was refused: %v", jobs[index].Labels[labelOperation], err)
		}
	}
	volume := func(job *batchv1.Job, name string) *corev1.Volume {
		for index := range job.Spec.Template.Spec.Volumes {
			if job.Spec.Template.Spec.Volumes[index].Name == name {
				return &job.Spec.Template.Spec.Volumes[index]
			}
		}
		t.Fatalf("the builder's %s Job has no %s volume", job.Labels[labelOperation], name)
		return nil
	}
	ptah := func(job *batchv1.Job) *corev1.Container {
		for index := range job.Spec.Template.Spec.Containers {
			if job.Spec.Template.Spec.Containers[index].Name == "ptah" {
				return &job.Spec.Template.Spec.Containers[index]
			}
		}
		t.Fatal("the builder's Job has no ptah container")
		return nil
	}
	setEnv := func(job *batchv1.Job, name, value string) {
		for index, variable := range ptah(job).Env {
			if variable.Name == name {
				ptah(job).Env[index].Value = value
				return
			}
		}
		t.Fatalf("the ptah container has no %s", name)
	}
	target := func(job *batchv1.Job) *corev1.Volume { return volume(job, "database-url") }
	writable := false
	for _, test := range []struct {
		name string
		// plan is set for a mistake only a Plan's Job, which reads the
		// development database too, can carry.
		plan bool
		edit func(*batchv1.Job)
	}{
		{name: "another class", edit: func(job *batchv1.Job) { target(job).CSI.VolumeAttributes["secretProviderClass"] = "other" }},
		{name: "a second attribute", edit: func(job *batchv1.Job) { target(job).CSI.VolumeAttributes["usePodIdentity"] = "true" }},
		{name: "another driver", edit: func(job *batchv1.Job) { target(job).CSI.Driver = "other.csi.example" }},
		{name: "a writable volume", edit: func(job *batchv1.Job) { target(job).CSI.ReadOnly = &writable }},
		{name: "a node publish Secret", edit: func(job *batchv1.Job) {
			target(job).CSI.NodePublishSecretRef = &corev1.LocalObjectReference{Name: "store-credentials"}
		}},
		{name: "a Secret volume", edit: func(job *batchv1.Job) {
			target(job).VolumeSource = corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "database"}}
		}},
		{name: "a Secret beside the class", edit: func(job *batchv1.Job) {
			target(job).Secret = &corev1.SecretVolumeSource{SecretName: "database"}
		}},
		{name: "a second target volume", edit: func(job *batchv1.Job) {
			spec := &job.Spec.Template.Spec
			spec.Volumes = append(spec.Volumes, *target(job).DeepCopy())
		}},
		{name: "another object", edit: func(job *batchv1.Job) {
			setEnv(job, "PTAH_OPERATOR_DB_URL_FILE", "/credentials/database/url")
		}},
		{name: "a writable mount", edit: func(job *batchv1.Job) {
			for index, mount := range ptah(job).VolumeMounts {
				if mount.Name == "database-url" {
					ptah(job).VolumeMounts[index].ReadOnly = false
				}
			}
		}},
		{name: "the URL in the environment", edit: func(job *batchv1.Job) {
			ptah(job).Env = append(ptah(job).Env, corev1.EnvVar{Name: "PTAH_DB_URL", Value: "postgres://e2e@db/e2e"})
		}},
		{name: "an init container that mounts the volume", edit: func(job *batchv1.Job) {
			spec := &job.Spec.Template.Spec
			spec.InitContainers[0].VolumeMounts = append(spec.InitContainers[0].VolumeMounts,
				corev1.VolumeMount{Name: "database-url", MountPath: "/credentials/database", ReadOnly: true})
		}},
		{name: "a shadow database the operation does not read", edit: func(job *batchv1.Job) {
			spec := &job.Spec.Template.Spec
			shadow := *target(job).DeepCopy()
			shadow.Name = "shadow-database-url"
			spec.Volumes = append(spec.Volumes, shadow)
		}},
		{name: "a shadow database file variable", edit: func(job *batchv1.Job) {
			ptah(job).Env = append(ptah(job).Env,
				corev1.EnvVar{Name: "PTAH_OPERATOR_SHADOW_DB_URL_FILE", Value: "/credentials/shadow-database/url"})
		}},
		{name: "the development database from the target's class", plan: true, edit: func(job *batchv1.Job) {
			volume(job, "development-database-url").CSI.VolumeAttributes["secretProviderClass"] = "e2e-store-orders"
		}},
		{name: "the development database under another object", plan: true, edit: func(job *batchv1.Job) {
			setEnv(job, "PTAH_OPERATOR_DEV_URL_FILE", "/credentials/development-database/scratch")
		}},
		{name: "the development database mounted at the target's path", plan: true, edit: func(job *batchv1.Job) {
			for index, mount := range ptah(job).VolumeMounts {
				if mount.Name == "development-database-url" {
					ptah(job).VolumeMounts[index].MountPath = "/credentials/database"
				}
			}
		}},
		{name: "the development database from a Secret", plan: true, edit: func(job *batchv1.Job) {
			volume(job, "development-database-url").VolumeSource = corev1.VolumeSource{
				Secret: &corev1.SecretVolumeSource{SecretName: "scratch"},
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			edited := 0
			for _, built := range classTargetJobs(t) {
				if test.plan && built.Labels[labelOperation] != "plan" {
					continue
				}
				edited++
				job := built.DeepCopy()
				test.edit(job)
				if err := classURLDelivery(job, classTargetFiles(t, &built)...); err == nil {
					t.Fatalf("the %s Job passed with %s", job.Labels[labelOperation], test.name)
				}
			}
			if edited == 0 {
				t.Fatal("no Job of the builder carried the mistake")
			}
		})
	}
	observe, plan := &jobs[0], &jobs[1]
	if observe.Labels[labelOperation] != "observe" || plan.Labels[labelOperation] != "plan" {
		t.Fatalf("the builder wrote %s and %s Jobs", observe.Labels[labelOperation], plan.Labels[labelOperation])
	}
	for name, held := range map[string]error{
		"an object the Job does not name":             classURLDelivery(observe, targetURLFile.from("e2e-store-orders", "url")),
		"an Observe held to the development database": classURLDelivery(observe, classTargetFiles(t, plan)...),
		"a Plan held to the target alone":             classURLDelivery(plan, classTargetFiles(t, observe)...),
		"no file at all":                              classURLDelivery(observe),
		"the target named twice": classURLDelivery(observe, targetURLFile.from("e2e-store-orders", "orders-url"),
			targetURLFile.from("e2e-store-orders", "orders-url")),
		"a file of no class": classURLDelivery(observe, targetURLFile),
		"a file the builder does not write": classURLDelivery(observe,
			classFile{volume: "database-url", directory: "/credentials/url", variable: "PTAH_OPERATOR_DB_URL_FILE",
				class: "e2e-store-orders", object: "orders-url"}),
	} {
		if held == nil {
			t.Errorf("the builder's Job passed for %s", name)
		}
	}
}

// The readings the row's waits matched on kind: the Plan the runner refused
// for the development database file the class did not write, and the plan
// held once the class wrote it, at the same generation; the Observe the runner
// refused for the target file its class did not write; and the migration
// whose history read named no shadow because its class did not write the
// object, and the plan it held once the class wrote it.
const (
	classDevRefusedReading    = "secret-store-dev-refused-schema.json"
	classPlanHeldReading      = "secret-store-plan-schema.json"
	classTargetRefusedReading = "secret-store-target-refused-schema.json"
	classShadowRefusedReading = "secret-store-shadow-refused-migration.json"
	classShadowPlanReading    = "secret-store-shadow-plan-migration.json"
)

// readClassReading is a reading the row printed: the generation it held and
// its status.
func readClassReading(t *testing.T, file string) *ptahv1alpha1.PtahSchema {
	t.Helper()
	body, err := os.ReadFile("../../testdata/e2e/readings/" + file)
	if err != nil {
		t.Fatal(err)
	}
	schema := &ptahv1alpha1.PtahSchema{}
	if err := json.Unmarshal(body, schema); err != nil {
		t.Fatalf("decode %s: %v", file, err)
	}
	if schema.Generation == 0 || len(schema.Status.Conditions) == 0 {
		t.Fatalf("%s holds no generation or no conditions, so nothing here reads it", file)
	}
	return schema
}

// readClassMigrationReading is a migration reading the row printed: the
// generation it held and its status.
func readClassMigrationReading(t *testing.T, file string) *ptahv1alpha1.PtahMigration {
	t.Helper()
	body, err := os.ReadFile("../../testdata/e2e/readings/" + file)
	if err != nil {
		t.Fatal(err)
	}
	migration := &ptahv1alpha1.PtahMigration{}
	if err := json.Unmarshal(body, migration); err != nil {
		t.Fatalf("decode %s: %v", file, err)
	}
	if migration.Generation == 0 || len(migration.Status.Conditions) == 0 {
		t.Fatalf("%s holds no generation or no conditions, so nothing here reads it", file)
	}
	return migration
}

// changedMigrationReading is a copy of migration with one change a mistake
// would make.
func changedMigrationReading(migration *ptahv1alpha1.PtahMigration, change func(*ptahv1alpha1.PtahMigration)) *ptahv1alpha1.PtahMigration {
	changed := migration.DeepCopy()
	change(changed)
	return changed
}

// migrationConditionOf is the condition of kind in migration, which the test
// changes in place.
func migrationConditionOf(t *testing.T, migration *ptahv1alpha1.PtahMigration, kind string) *metav1.Condition {
	t.Helper()
	condition := meta.FindStatusCondition(migration.Status.Conditions, kind)
	if condition == nil {
		t.Fatalf("the reading has no %s condition to change", kind)
	}
	return condition
}

// changedClassReading is a copy of schema with one change a mistake would make.
func changedClassReading(t *testing.T, schema *ptahv1alpha1.PtahSchema, change func(*ptahv1alpha1.PtahSchema)) *ptahv1alpha1.PtahSchema {
	t.Helper()
	changed := schema.DeepCopy()
	change(changed)
	return changed
}

// conditionOf is the condition of kind in schema, which the test changes in
// place.
func conditionOf(t *testing.T, schema *ptahv1alpha1.PtahSchema, kind string) *metav1.Condition {
	t.Helper()
	condition := meta.FindStatusCondition(schema.Status.Conditions, kind)
	if condition == nil {
		t.Fatalf("the reading has no %s condition to change", kind)
	}
	return condition
}

func TestClassDevelopmentDatabaseRefusedNeedsTheRunnersCodeAtTheGeneration(t *testing.T) {
	t.Parallel()
	const class, object = "e2e-store-scratch", "scratch-url"
	refused := readClassReading(t, classDevRefusedReading)
	if !classDevelopmentDatabaseRefused(refused, class, object) {
		t.Fatal("classDevelopmentDatabaseRefused refused the reading the row matched")
	}
	if classDevelopmentDatabaseRefused(readClassReading(t, classPlanHeldReading), class, object) {
		t.Error("classDevelopmentDatabaseRefused accepted the plan held once the class wrote the object")
	}
	if classDevelopmentDatabaseRefused(readClassReading(t, classTargetRefusedReading), class, object) {
		t.Error("classDevelopmentDatabaseRefused accepted the Observe refused for the target's file")
	}
	failed := ptahv1alpha1.ConditionReconciliationFailed
	for name, change := range map[string]func(*ptahv1alpha1.PtahSchema){
		"no failure standing": func(schema *ptahv1alpha1.PtahSchema) {
			conditionOf(t, schema, failed).Status = metav1.ConditionFalse
		},
		"a failure of an older generation": func(schema *ptahv1alpha1.PtahSchema) {
			conditionOf(t, schema, failed).ObservedGeneration--
		},
		"a status of an older generation": func(schema *ptahv1alpha1.PtahSchema) {
			schema.Status.ObservedGeneration--
		},
		"a spec edited since": func(schema *ptahv1alpha1.PtahSchema) {
			schema.Generation++
		},
		"the reason of a configuration the manager refused": func(schema *ptahv1alpha1.PtahSchema) {
			conditionOf(t, schema, failed).Reason = string(ptahv1alpha1.ReasonConfigurationError)
		},
		"the target's file missing": func(schema *ptahv1alpha1.PtahSchema) {
			condition := conditionOf(t, schema, failed)
			condition.Message = strings.Replace(condition.Message, missingDevelopmentURL, "missing_target: ", 1)
		},
		"another object": func(schema *ptahv1alpha1.PtahSchema) {
			condition := conditionOf(t, schema, failed)
			condition.Message = strings.Replace(condition.Message, `"scratch-url"`, `"url"`, 1)
		},
		"the target's class": func(schema *ptahv1alpha1.PtahSchema) {
			condition := conditionOf(t, schema, failed)
			condition.Message = strings.Replace(condition.Message, `"e2e-store-scratch"`, `"e2e-store-orders"`, 1)
		},
		"an Observe claimed": func(schema *ptahv1alpha1.PtahSchema) {
			schema.Status.ActiveOperation.Type = ptahv1alpha1.OperationObserve
		},
		"no operation claimed": func(schema *ptahv1alpha1.PtahSchema) {
			schema.Status.ActiveOperation = nil
		},
	} {
		if classDevelopmentDatabaseRefused(changedClassReading(t, refused, change), class, object) {
			t.Errorf("classDevelopmentDatabaseRefused accepted %s", name)
		}
	}
}

func TestClassTargetRefusedNeedsTheRunnersCodeAtTheGeneration(t *testing.T) {
	t.Parallel()
	const class, object = "e2e-store-orders", "orders-url"
	refused := readClassReading(t, classTargetRefusedReading)
	if !classTargetRefused(refused, class, object) {
		t.Fatal("classTargetRefused refused the reading the row matched")
	}
	for name, file := range map[string]string{
		"the Plan refused for the development database's file": classDevRefusedReading,
		"the plan held once both classes wrote their objects":  classPlanHeldReading,
	} {
		if classTargetRefused(readClassReading(t, file), class, object) {
			t.Errorf("classTargetRefused accepted %s", name)
		}
	}
	failed := ptahv1alpha1.ConditionReconciliationFailed
	for name, change := range map[string]func(*ptahv1alpha1.PtahSchema){
		"no failure standing": func(schema *ptahv1alpha1.PtahSchema) {
			conditionOf(t, schema, failed).Status = metav1.ConditionFalse
		},
		"a failure of an older generation": func(schema *ptahv1alpha1.PtahSchema) {
			conditionOf(t, schema, failed).ObservedGeneration--
		},
		"a status of an older generation": func(schema *ptahv1alpha1.PtahSchema) {
			schema.Status.ObservedGeneration--
		},
		"a spec edited since": func(schema *ptahv1alpha1.PtahSchema) {
			schema.Generation++
		},
		"the reason of a configuration the manager refused": func(schema *ptahv1alpha1.PtahSchema) {
			conditionOf(t, schema, failed).Reason = string(ptahv1alpha1.ReasonConfigurationError)
		},
		"the development database's file missing": func(schema *ptahv1alpha1.PtahSchema) {
			condition := conditionOf(t, schema, failed)
			condition.Message = strings.Replace(condition.Message, missingTargetURL, missingDevelopmentURL, 1)
		},
		"the object the class wrote": func(schema *ptahv1alpha1.PtahSchema) {
			condition := conditionOf(t, schema, failed)
			condition.Message = strings.Replace(condition.Message, `"orders-url"`, `"orders"`, 1)
		},
		"the development database's class": func(schema *ptahv1alpha1.PtahSchema) {
			condition := conditionOf(t, schema, failed)
			condition.Message = strings.Replace(condition.Message, `"e2e-store-orders"`, `"e2e-store-scratch"`, 1)
		},
		"a Plan claimed": func(schema *ptahv1alpha1.PtahSchema) {
			schema.Status.ActiveOperation.Type = ptahv1alpha1.OperationPlan
		},
		"no operation claimed": func(schema *ptahv1alpha1.PtahSchema) {
			schema.Status.ActiveOperation = nil
		},
	} {
		if classTargetRefused(changedClassReading(t, refused, change), class, object) {
			t.Errorf("classTargetRefused accepted %s", name)
		}
	}
}

func TestClassShadowRefusedNeedsTheCodeAndNoPlanAtTheGeneration(t *testing.T) {
	t.Parallel()
	const class, object = "e2e-store-shadow", "shadow-url"
	refused := readClassMigrationReading(t, classShadowRefusedReading)
	if !classShadowRefused(refused, class, object) {
		t.Fatal("classShadowRefused refused the reading the row matched")
	}
	if classShadowRefused(readClassMigrationReading(t, classShadowPlanReading), class, object) {
		t.Error("classShadowRefused accepted the plan held once the class wrote the object")
	}
	progressing := ptahv1alpha1.ConditionMigrationProgressing
	for name, change := range map[string]func(*ptahv1alpha1.PtahMigration){
		"no refusal standing": func(migration *ptahv1alpha1.PtahMigration) {
			migrationConditionOf(t, migration, progressing).Status = metav1.ConditionFalse
		},
		"a refusal of an older generation": func(migration *ptahv1alpha1.PtahMigration) {
			migrationConditionOf(t, migration, progressing).ObservedGeneration--
		},
		"a status of an older generation": func(migration *ptahv1alpha1.PtahMigration) {
			migration.Status.ObservedGeneration--
		},
		"a spec edited since": func(migration *ptahv1alpha1.PtahMigration) {
			migration.Generation++
		},
		"an ordinary failure's reason": func(migration *ptahv1alpha1.PtahMigration) {
			migrationConditionOf(t, migration, progressing).Reason = string(ptahv1alpha1.ReasonOperationFailed)
		},
		"a shadow URL the runner could not identify": func(migration *ptahv1alpha1.PtahMigration) {
			condition := migrationConditionOf(t, migration, progressing)
			condition.Message = strings.Replace(condition.Message, "missing_shadow: ", "invalid_shadow: ", 1)
		},
		"the sentence for a Secret key": func(migration *ptahv1alpha1.PtahMigration) {
			condition := migrationConditionOf(t, migration, progressing)
			condition.Message = strings.Replace(condition.Message, "the SecretProviderClass volume holds no URL in the shadow database file",
				"the shadow database Secret key holds no URL", 1)
		},
		"the object the class wrote": func(migration *ptahv1alpha1.PtahMigration) {
			condition := migrationConditionOf(t, migration, progressing)
			condition.Message = strings.Replace(condition.Message, `"shadow-url"`, `"shadow"`, 1)
		},
		"another class": func(migration *ptahv1alpha1.PtahMigration) {
			condition := migrationConditionOf(t, migration, progressing)
			condition.Message = strings.Replace(condition.Message, `"e2e-store-shadow"`, `"e2e-store-orders"`, 1)
		},
		"a plan published": func(migration *ptahv1alpha1.PtahMigration) {
			migration.Status.Plan = &ptahv1alpha1.ImmutableObjectReference{Name: "ptah-mplan-e2e", UID: "plan-uid"}
		},
		"an Apply claimed": func(migration *ptahv1alpha1.PtahMigration) {
			migration.Status.ActiveOperation.Type = ptahv1alpha1.MigrationOperationApply
		},
		"no operation claimed": func(migration *ptahv1alpha1.PtahMigration) {
			migration.Status.ActiveOperation = nil
		},
	} {
		if classShadowRefused(changedMigrationReading(refused, change), class, object) {
			t.Errorf("classShadowRefused accepted %s", name)
		}
	}
}

func TestClassShadowPlanHeldNeedsTheShadowAndThePlanAtTheGeneration(t *testing.T) {
	t.Parallel()
	held := readClassMigrationReading(t, classShadowPlanReading)
	if held.Status.History == nil || !sha256Pattern.MatchString(held.Status.History.ShadowIdentityDigest) {
		t.Fatal("the reading names no shadow, so nothing here holds a predicate to one")
	}
	shadow := held.Status.History.ShadowIdentityDigest
	if !classShadowPlanHeld(held, shadow) {
		t.Fatal("classShadowPlanHeld refused the reading the row matched")
	}
	if classShadowPlanHeld(readClassMigrationReading(t, classShadowRefusedReading), shadow) {
		t.Error("classShadowPlanHeld accepted the history read that named no shadow")
	}
	if classShadowPlanHeld(changedMigrationReading(held, func(migration *ptahv1alpha1.PtahMigration) {
		migration.Status.History.ShadowIdentityDigest = ""
	}), "") {
		t.Error("classShadowPlanHeld accepted a history that names no shadow, held to no shadow")
	}
	required := ptahv1alpha1.ConditionMigrationApprovalRequired
	for name, change := range map[string]func(*ptahv1alpha1.PtahMigration){
		"no approval required": func(migration *ptahv1alpha1.PtahMigration) {
			migrationConditionOf(t, migration, required).Status = metav1.ConditionFalse
		},
		"a plan of an older generation": func(migration *ptahv1alpha1.PtahMigration) {
			migrationConditionOf(t, migration, required).ObservedGeneration--
		},
		"a status of an older generation": func(migration *ptahv1alpha1.PtahMigration) {
			migration.Status.ObservedGeneration--
		},
		"a spec edited since": func(migration *ptahv1alpha1.PtahMigration) {
			migration.Generation++
		},
		"no plan": func(migration *ptahv1alpha1.PtahMigration) {
			migration.Status.Plan = nil
		},
		"a plan with no name": func(migration *ptahv1alpha1.PtahMigration) {
			migration.Status.Plan.Name = ""
		},
		"no history": func(migration *ptahv1alpha1.PtahMigration) {
			migration.Status.History = nil
		},
		"a history that names no shadow": func(migration *ptahv1alpha1.PtahMigration) {
			migration.Status.History.ShadowIdentityDigest = ""
		},
		"another shadow": func(migration *ptahv1alpha1.PtahMigration) {
			migration.Status.History.ShadowIdentityDigest = "sha256:" + strings.Repeat("0", 64)
		},
		"the shadow refusal standing": func(migration *ptahv1alpha1.PtahMigration) {
			meta.SetStatusCondition(&migration.Status.Conditions, metav1.Condition{
				Type: ptahv1alpha1.ConditionMigrationProgressing, Status: metav1.ConditionTrue,
				Reason: string(ptahv1alpha1.ReasonShadowDatabaseUnavailable), ObservedGeneration: migration.Generation,
				Message: missingShadowURL + " (missing or empty)",
			})
		},
	} {
		if classShadowPlanHeld(changedMigrationReading(held, change), shadow) {
			t.Errorf("classShadowPlanHeld accepted %s", name)
		}
	}
}

func TestClassPlanHeldNeedsThePlanAndNoFailureAtTheGeneration(t *testing.T) {
	t.Parallel()
	held := readClassReading(t, classPlanHeldReading)
	digest := held.Status.Source.Digest
	required := ptahv1alpha1.ConditionApprovalRequired
	if !classPlanHeld(held, digest) {
		t.Fatal("classPlanHeld refused the reading the row matched")
	}
	if classPlanHeld(readClassReading(t, classDevRefusedReading), digest) {
		t.Error("classPlanHeld accepted the Plan the runner refused")
	}
	// The pass after the one that stored the plan rewrites the reason, and
	// the plan is held all the same.
	for _, reason := range []ptahv1alpha1.ConditionReason{ptahv1alpha1.ReasonPlanReady, ptahv1alpha1.ReasonWaiting} {
		if !classPlanHeld(changedClassReading(t, held, func(schema *ptahv1alpha1.PtahSchema) {
			conditionOf(t, schema, required).Reason = string(reason)
		}), digest) {
			t.Errorf("classPlanHeld refused the plan held under reason %s", reason)
		}
	}
	for name, change := range map[string]func(*ptahv1alpha1.PtahSchema){
		"no approval required": func(schema *ptahv1alpha1.PtahSchema) {
			conditionOf(t, schema, required).Status = metav1.ConditionFalse
		},
		"a plan of an older generation": func(schema *ptahv1alpha1.PtahSchema) {
			conditionOf(t, schema, required).ObservedGeneration--
		},
		"a status of an older generation": func(schema *ptahv1alpha1.PtahSchema) {
			schema.Status.ObservedGeneration--
		},
		"another source": func(schema *ptahv1alpha1.PtahSchema) {
			schema.Status.Source.Digest = "sha256:" + strings.Repeat("0", 64)
		},
		"no plan": func(schema *ptahv1alpha1.PtahSchema) {
			schema.Status.Plan = nil
		},
		"a plan with no name": func(schema *ptahv1alpha1.PtahSchema) {
			schema.Status.Plan.Name = ""
		},
		"an approved plan": func(schema *ptahv1alpha1.PtahSchema) {
			schema.Status.Plan.Approval = &ptahv1alpha1.ConsumedApprovalStatus{Name: "e2e-secret-store-v1"}
		},
		"a failure standing": func(schema *ptahv1alpha1.PtahSchema) {
			meta.SetStatusCondition(&schema.Status.Conditions, metav1.Condition{
				Type: ptahv1alpha1.ConditionReconciliationFailed, Status: metav1.ConditionTrue,
				Reason: string(ptahv1alpha1.ReasonOperationFailed), ObservedGeneration: schema.Generation,
				Message: missingDevelopmentURL + "the Plan found no URL",
			})
		},
	} {
		if classPlanHeld(changedClassReading(t, held, change), digest) {
			t.Errorf("classPlanHeld accepted %s", name)
		}
	}
}

func TestSharedClassRefusalNeedsTheRuleAlone(t *testing.T) {
	t.Parallel()
	kind := schema.GroupKind{Group: "ptah.run", Kind: "PtahSchema"}
	invalid := func(causes ...*validationfield.Error) error {
		return apierrors.NewInvalid(kind, "e2e-secret-store", causes)
	}
	spec := validationfield.NewPath("spec")
	if err := sharedClassRefusal(invalid(validationfield.Invalid(spec, "object", sharedClassRule))); err != nil {
		t.Fatalf("sharedClassRefusal refused the API server's answer: %v", err)
	}
	for name, err := range map[string]error{
		"an admitted schema": nil,
		"a webhook's denial": apierrors.NewForbidden(schema.GroupResource{Group: "ptah.run", Resource: "ptahschemas"},
			"e2e-secret-store", errors.New(sharedClassRule)),
		"another rule": invalid(validationfield.Invalid(spec, "object",
			"a URL from a SecretProviderClass needs execution.serviceAccountName to name an account other than default")),
		"the rule beside another": invalid(validationfield.Invalid(spec, "object", sharedClassRule),
			validationfield.Required(spec.Child("target"), "")),
		"the rule at another field": invalid(validationfield.Invalid(spec.Child("dev"), "object", sharedClassRule)),
		"the shadow's rule": invalid(validationfield.Invalid(spec, "object",
			"policy.driftCheck.shadow.urlFromSecretProviderClass must name another SecretProviderClass than target.urlFromSecretProviderClass")),
	} {
		if sharedClassRefusal(err) == nil {
			t.Errorf("sharedClassRefusal accepted %s", name)
		}
	}
}
