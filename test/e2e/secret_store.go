package e2e

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	ptahv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
)

// secretStoreInputs is what the driver hands the SecretProviderClass row: the
// Secrets Store CSI driver, its two sidecars, Vault and Vault's provider,
// each mirrored into the task registry and pinned by digest, and the two
// charts that install them, each checked against the digest the driver pins.
type secretStoreInputs struct {
	DriverImage        string `json:"driverImage"`
	RegistrarImage     string `json:"registrarImage"`
	LivenessProbeImage string `json:"livenessProbeImage"`
	VaultImage         string `json:"vaultImage"`
	ProviderImage      string `json:"providerImage"`
	DriverChart        string `json:"driverChart"`
	VaultChart         string `json:"vaultChart"`
}

// readSecretStoreInputs reads the file the driver wrote. A run that does not
// execute the data plane's own acceptance mirrors nothing and writes an empty
// object, which a row that installs the store has to refuse rather than run
// against images nobody pinned.
func readSecretStoreInputs(document []byte) (secretStoreInputs, error) {
	var inputs secretStoreInputs
	decoder := json.NewDecoder(bytes.NewReader(document))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&inputs); err != nil {
		return secretStoreInputs{}, fmt.Errorf("E2E_SECRET_STORE_FILE: %w", err)
	}
	// In the file's order, so a run that mirrored nothing is refused for the
	// first field every time.
	for _, image := range []struct{ name, reference string }{
		{"driverImage", inputs.DriverImage}, {"registrarImage", inputs.RegistrarImage},
		{"livenessProbeImage", inputs.LivenessProbeImage}, {"vaultImage", inputs.VaultImage},
		{"providerImage", inputs.ProviderImage},
	} {
		if _, _, err := splitDigestReference(image.reference); err != nil {
			return secretStoreInputs{}, fmt.Errorf("E2E_SECRET_STORE_FILE %s: %w", image.name, err)
		}
	}
	for _, chart := range []struct{ name, path string }{
		{"driverChart", inputs.DriverChart}, {"vaultChart", inputs.VaultChart},
	} {
		if !strings.HasSuffix(chart.path, ".tgz") {
			return secretStoreInputs{}, fmt.Errorf("E2E_SECRET_STORE_FILE %s names no chart package", chart.name)
		}
		if info, err := os.Stat(chart.path); err != nil || !info.Mode().IsRegular() {
			return secretStoreInputs{}, fmt.Errorf("E2E_SECRET_STORE_FILE %s does not name a file", chart.name)
		}
	}
	return inputs, nil
}

// splitDigestReference splits an image pinned by digest and by nothing else
// into its repository and its digest.
func splitDigestReference(image string) (repository, digest string, err error) {
	repository, digest, found := strings.Cut(image, "@")
	if !found || repository == "" || strings.ContainsAny(repository, "@ ") || !sha256Pattern.MatchString(digest) {
		return "", "", fmt.Errorf("%q is not an image pinned by digest", image)
	}
	if slash := strings.LastIndex(repository, "/"); strings.Contains(repository[slash+1:], ":") {
		return "", "", fmt.Errorf("%q names a tag beside its digest", image)
	}
	return repository, digest, nil
}

// secretsStoreDriverValues are the driver chart's values: the three mirrored
// images by digest, the pull Secret, no CRD upgrade hook (the chart installs
// its CRDs from crds/ on install, and the hook would be a sixth image), and
// one token request for the audience the Vault role binds. The driver hands
// that token to the provider at mount time; no other audience reaches it.
func secretsStoreDriverValues(inputs secretStoreInputs, pullSecret, audience string) (map[string]any, error) {
	image := func(reference string) (map[string]any, error) {
		repository, digest, err := splitDigestReference(reference)
		return map[string]any{"repository": repository, "digest": digest}, err
	}
	driver, err := image(inputs.DriverImage)
	if err != nil {
		return nil, err
	}
	registrar, err := image(inputs.RegistrarImage)
	if err != nil {
		return nil, err
	}
	probe, err := image(inputs.LivenessProbeImage)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"linux": map[string]any{
			"image": driver, "registrarImage": registrar, "livenessProbeImage": probe,
			"crds": map[string]any{"enabled": false},
		},
		"imagePullSecrets": []any{map[string]any{"name": pullSecret}},
		"tokenRequests":    []any{map[string]any{"audience": audience}},
	}, nil
}

// vaultValues are the Vault chart's values: a dev-mode server, which keeps
// its data in memory and starts unsealed with a known root token, Vault's
// CSI provider, and no injector. The chart writes repository:tag, so the
// digest rides in the tag: a reference with both is pulled by its digest.
func vaultValues(inputs secretStoreInputs, pullSecret string) (map[string]any, error) {
	image := func(reference string) (map[string]any, error) {
		repository, digest, err := splitDigestReference(reference)
		return map[string]any{"repository": repository, "tag": "pinned@" + digest}, err
	}
	vault, err := image(inputs.VaultImage)
	if err != nil {
		return nil, err
	}
	provider, err := image(inputs.ProviderImage)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"global":   map[string]any{"imagePullSecrets": []any{map[string]any{"name": pullSecret}}},
		"injector": map[string]any{"enabled": false},
		"server": map[string]any{
			"image": vault, "dev": map[string]any{"enabled": true},
			"dataStorage": map[string]any{"enabled": false},
		},
		"csi": map[string]any{
			"enabled": true, "image": provider,
			"agent": map[string]any{"image": vault},
		},
	}, nil
}

// classFile is one database URL a Job reads as the file a SecretProviderClass
// object becomes: the volume the builder mounts the class as, the directory
// it mounts it at, the variable that names the file, and the class and the
// object.
type classFile struct {
	volume, directory, variable, class, object string
}

// The builder's three database URL files, each with no class named yet. A
// Job that reads no such URL declares neither the volume nor the variable.
var (
	targetURLFile = classFile{
		volume: "database-url", directory: "/credentials/database", variable: "PTAH_OPERATOR_DB_URL_FILE",
	}
	devURLFile = classFile{
		volume: "development-database-url", directory: "/credentials/development-database",
		variable: "PTAH_OPERATOR_DEV_URL_FILE",
	}
	shadowURLFile = classFile{
		volume: "shadow-database-url", directory: "/credentials/shadow-database",
		variable: "PTAH_OPERATOR_SHADOW_DB_URL_FILE",
	}
	databaseURLFiles = []classFile{targetURLFile, devURLFile, shadowURLFile}
)

// from is the file named for one object of one class.
func (f classFile) from(class, object string) classFile {
	f.class, f.object = class, object
	return f
}

// classURLDelivery holds a Job to giving each database URL in files to the
// ptah container alone, as the file a SecretProviderClass object becomes, and
// to giving it no other database URL. Each file is one read-only CSI volume of
// the Secrets Store CSI driver whose one attribute names the class, mounted
// read-only in that container and in no other, and named by one literal
// variable that holds the path of the object's file. No Secret volume or
// environment variable carries a URL beside them, and a URL the files do not
// name has neither a volume nor a variable in the Job.
func classURLDelivery(job *batchv1.Job, files ...classFile) error {
	if job == nil {
		return errors.New("there is no Job to read")
	}
	if len(files) == 0 {
		return errors.New("the row names no URL file to hold the Job to")
	}
	named := map[string]classFile{}
	for _, file := range files {
		known := slices.ContainsFunc(databaseURLFiles, func(url classFile) bool {
			return url.volume == file.volume && url.directory == file.directory && url.variable == file.variable
		})
		if _, twice := named[file.volume]; !known || twice || file.class == "" || file.object == "" {
			return fmt.Errorf("the row names URL file %+v, which is not one of the builder's, or names it twice", file)
		}
		named[file.volume] = file
	}
	spec := job.Spec.Template.Spec
	for _, url := range databaseURLFiles {
		var volumes []corev1.Volume
		for _, volume := range spec.Volumes {
			if volume.Name == url.volume {
				volumes = append(volumes, volume)
			}
		}
		file, read := named[url.volume]
		switch {
		case !read && len(volumes) != 0:
			return fmt.Errorf("the Job declares a %s volume, and the operation reads no such URL", url.volume)
		case !read:
			continue
		case len(volumes) != 1:
			return fmt.Errorf("the Job declares %d %s volumes", len(volumes), url.volume)
		}
		if err := classVolume(volumes[0], file.class); err != nil {
			return err
		}
	}
	readers := 0
	for _, view := range inPod(append(viewContainers(spec.InitContainers), viewContainers(spec.Containers)...), spec.Volumes) {
		if view.name != "ptah" {
			if namesDatabaseURL(view) {
				return fmt.Errorf("container %s reaches a database URL", view.name)
			}
			continue
		}
		readers++
		if !noCredentialVariable(view) {
			return errors.New("the ptah container holds a credential in its environment")
		}
		for _, url := range databaseURLFiles {
			file, read := named[url.volume]
			if !read {
				if len(view.mountsNamed(url.volume)) != 0 || len(view.envNamed(url.variable)) != 0 {
					return fmt.Errorf("the ptah container names a %s file, and the operation reads no such URL", url.volume)
				}
				continue
			}
			mounts := view.mountsNamed(url.volume)
			if len(mounts) != 1 || !mounts[0].ReadOnly || mounts[0].MountPath != url.directory || mounts[0].SubPath != "" ||
				!exactLiteralEnv(view, url.variable, url.directory+"/"+file.object) ||
				slices.ContainsFunc(view.mounts, func(mount corev1.VolumeMount) bool {
					return mount.Name != url.volume && mount.MountPath == url.directory
				}) {
				return fmt.Errorf("the ptah container does not name object %s of class %s by its file in one read-only mount of %s",
					file.object, file.class, url.volume)
			}
		}
	}
	if readers != 1 {
		return fmt.Errorf("the Job has %d ptah containers, and one reads the URLs", readers)
	}
	return nil
}

// classVolume is a read-only CSI volume of the Secrets Store CSI driver whose
// one attribute names the class, and nothing else.
func classVolume(volume corev1.Volume, class string) error {
	csi := volume.CSI
	if csi == nil || volume.VolumeSource != (corev1.VolumeSource{CSI: csi}) {
		return fmt.Errorf("the %s volume is not a CSI volume alone", volume.Name)
	}
	if csi.Driver != "secrets-store.csi.k8s.io" || csi.ReadOnly == nil || !*csi.ReadOnly || csi.FSType != nil ||
		csi.NodePublishSecretRef != nil ||
		!maps.Equal(csi.VolumeAttributes, map[string]string{"secretProviderClass": class}) {
		return fmt.Errorf("the %s volume is not a read-only Secrets Store CSI volume of class %s and nothing else", volume.Name, class)
	}
	return nil
}

// The runner's codes for an operation whose URL file held no URL, as they open
// the operator's sentence: the target's, and a Plan's development database's.
const (
	missingTargetURL      = "missing_target: "
	missingDevelopmentURL = "missing_dev: "
)

// classTargetRefused is a schema whose Observe the runner refused because the
// target's class did not write the object: the Observe still claimed for its
// next attempt, and ReconciliationFailed True under OperationFailed with the
// runner's code, missing_target, and the operator's sentence naming the file
// and the class, for the generation the schema holds.
func classTargetRefused(schema *ptahv1alpha1.PtahSchema, class, object string) bool {
	return classFileRefused(schema, ptahv1alpha1.OperationObserve, missingTargetURL, class, object)
}

// classDevelopmentDatabaseRefused is a schema whose Plan the runner refused
// because the development database's class did not write the object: the
// Plan still claimed for its next attempt, and ReconciliationFailed True
// under OperationFailed with the runner's code, missing_dev, and the
// operator's sentence naming the file and the class, for the generation the
// schema holds.
func classDevelopmentDatabaseRefused(schema *ptahv1alpha1.PtahSchema, class, object string) bool {
	return classFileRefused(schema, ptahv1alpha1.OperationPlan, missingDevelopmentURL, class, object)
}

// classFileRefused is a schema whose operation the runner refused under code
// because a class did not write the object the schema reads: the operation
// claimed again, and the refusal standing for the generation the schema holds.
// A retry claims the next attempt in the write that records the refusal, so
// the claim is the refused operation's.
func classFileRefused(schema *ptahv1alpha1.PtahSchema, operation ptahv1alpha1.OperationType, code, class, object string) bool {
	active := schema.Status.ActiveOperation
	failed := meta.FindStatusCondition(schema.Status.Conditions, ptahv1alpha1.ConditionReconciliationFailed)
	return active != nil && active.Type == operation &&
		schema.Status.ObservedGeneration == schema.Generation &&
		failed != nil && failed.Status == metav1.ConditionTrue &&
		failed.Reason == string(ptahv1alpha1.ReasonOperationFailed) && failed.ObservedGeneration == schema.Generation &&
		strings.HasPrefix(failed.Message, code) &&
		strings.Contains(failed.Message, fmt.Sprintf("found no URL in file %q", object)) &&
		strings.Contains(failed.Message, fmt.Sprintf("in the volume of SecretProviderClass %q", class))
}

// missingShadowURL opens the operator's sentence for a history read whose
// shadow database file, in a SecretProviderClass volume, held no URL. The
// runner names no shadow then and refuses nothing; the manager writes the
// code.
const missingShadowURL = "missing_shadow: the SecretProviderClass volume holds no URL in the shadow database file"

// classShadowRefused is a migration whose history read found no shadow
// database URL because the shadow's class did not write the object: the
// history read claimed for its next attempt, no plan published, and
// Progressing True under ShadowDatabaseUnavailable with the manager's
// sentence naming the class and the object, for the generation the migration
// holds.
func classShadowRefused(migration *ptahv1alpha1.PtahMigration, class, object string) bool {
	status := migration.Status
	progressing := meta.FindStatusCondition(status.Conditions, ptahv1alpha1.ConditionMigrationProgressing)
	return status.ActiveOperation != nil && status.ActiveOperation.Type == ptahv1alpha1.MigrationOperationHistory &&
		status.ObservedGeneration == migration.Generation && status.Plan == nil &&
		progressing != nil && progressing.Status == metav1.ConditionTrue &&
		progressing.Reason == string(ptahv1alpha1.ReasonShadowDatabaseUnavailable) &&
		progressing.ObservedGeneration == migration.Generation &&
		strings.HasPrefix(progressing.Message, missingShadowURL) &&
		strings.Contains(progressing.Message, fmt.Sprintf("SecretProviderClass %q writes as object %q", class, object))
}

// classShadowPlanHeld is a migration whose history read named the shadow
// database and that holds the plan computed from that read for a person: the
// history's shadow identity the one given, a plan, and ApprovalRequired True
// at the generation the migration holds, with no shadow refusal standing. The
// reason ApprovalRequired carries is not read, as classPlanHeld does not read
// a schema's.
func classShadowPlanHeld(migration *ptahv1alpha1.PtahMigration, shadow string) bool {
	status := migration.Status
	required := meta.FindStatusCondition(status.Conditions, ptahv1alpha1.ConditionMigrationApprovalRequired)
	progressing := meta.FindStatusCondition(status.Conditions, ptahv1alpha1.ConditionMigrationProgressing)
	return status.ObservedGeneration == migration.Generation &&
		shadow != "" && status.History != nil && status.History.ShadowIdentityDigest == shadow &&
		status.Plan != nil && status.Plan.Name != "" &&
		required != nil && required.Status == metav1.ConditionTrue && required.ObservedGeneration == migration.Generation &&
		(progressing == nil || progressing.Reason != string(ptahv1alpha1.ReasonShadowDatabaseUnavailable))
}

// classPlanHeld is a schema that planned the digest and holds the plan for a
// person: ApprovalRequired True at the generation the schema holds, with no
// approval on the plan and no failure standing. A Plan the runner refused
// leaves ReconciliationFailed True until a Plan finishes, so a plan held
// beside it would be an older one. The reason is not read: the pass that
// stores the plan writes PlanReady, and the next pass that finds no approval
// rewrites it to Waiting, so a wait for one reason can miss the plan.
func classPlanHeld(schema *ptahv1alpha1.PtahSchema, digest string) bool {
	status := schema.Status
	required := meta.FindStatusCondition(status.Conditions, ptahv1alpha1.ConditionApprovalRequired)
	failed := meta.FindStatusCondition(status.Conditions, ptahv1alpha1.ConditionReconciliationFailed)
	return status.ObservedGeneration == schema.Generation && status.Source.Digest == digest &&
		status.Plan != nil && status.Plan.Name != "" && status.Plan.Approval == nil &&
		required != nil && required.Status == metav1.ConditionTrue && required.ObservedGeneration == schema.Generation &&
		(failed == nil || failed.Status != metav1.ConditionTrue)
}

// sharedClassRule is the rule a schema whose development database names the
// target's class fails.
const sharedClassRule = "dev.urlFromSecretProviderClass must name another SecretProviderClass than target.urlFromSecretProviderClass"

// sharedClassRefusal says why err is not the API server's refusal of a schema
// whose development database names the target's class: an Invalid answer
// whose one cause is that rule, at spec, in its own words.
func sharedClassRefusal(err error) error {
	if err == nil {
		return errors.New("the API server admitted a development database from the target's class")
	}
	if !apierrors.IsInvalid(err) {
		return fmt.Errorf("the API server refused with reason %s rather than Invalid: %v", apierrors.ReasonForError(err), err)
	}
	var status apierrors.APIStatus
	if !errors.As(err, &status) || status.Status().Details == nil {
		return fmt.Errorf("the refusal names no field: %v", err)
	}
	causes := status.Status().Details.Causes
	if len(causes) != 1 || causes[0].Field != "spec" || !strings.Contains(causes[0].Message, sharedClassRule) {
		return fmt.Errorf("the refusal is not the shared class rule's alone: %v", err)
	}
	return nil
}
