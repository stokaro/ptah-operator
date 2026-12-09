// Package workload builds the bounded Kubernetes Jobs used by the schema
// controller. It is deliberately a pure builder: credentials are represented
// only by namespaced Kubernetes references and are never read into controller
// memory.
package workload

import (
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/controllerstate"
	"github.com/stokaro/ptah-operator/internal/coordination"
	"github.com/stokaro/ptah-operator/internal/dataplane"
	"github.com/stokaro/ptah-operator/internal/fingerprint"
	"github.com/stokaro/ptah-operator/internal/mutationlifecycle"
	"github.com/stokaro/ptah-operator/internal/ocireference"
	"github.com/stokaro/ptah-operator/internal/planseal"
	"github.com/stokaro/ptah-operator/internal/planstore"
	"github.com/stokaro/ptah-operator/internal/resultdelivery/jobconfig"
	"github.com/stokaro/ptah-operator/internal/runner"
	"github.com/stokaro/ptah-operator/internal/sourcebinding"
	"github.com/stokaro/ptah-operator/internal/urlsource"
)

const (
	maxPtahVersionBytes = 128

	// LabelManagedBy identifies Jobs managed by this operator.
	LabelManagedBy = "app.kubernetes.io/managed-by"
	// LabelComponent identifies the bounded schema-operation component.
	LabelComponent = "app.kubernetes.io/component"
	// LabelSchema associates a Job with its namespaced PtahSchema name.
	LabelSchema = "operator.ptah.run/schema"
	// LabelOperation identifies the fixed operation executed by a Job.
	LabelOperation = "operator.ptah.run/operation"
	// LabelOperationID carries a label-safe hash of the full operation ID.
	LabelOperationID = "operator.ptah.run/operation-id"

	// ComponentSchemaOperation and ComponentMigrationOperation are the two
	// values LabelComponent takes. They say which resource dispatched a Job,
	// and admission reads them to decide which claim judges it.
	ComponentSchemaOperation    = "schema-operation"
	ComponentMigrationOperation = "migration-operation"

	// AnnotationOperationID binds Pod logs to the full operation claim.
	AnnotationOperationID = "operator.ptah.run/operation-id"
	// AnnotationInputFingerprint records the operation's immutable input hash.
	AnnotationInputFingerprint = "operator.ptah.run/input-fingerprint"
	// AnnotationPtahVersion records the configured data-plane version.
	AnnotationPtahVersion = "operator.ptah.run/ptah-version"
	// AnnotationExecutionBindingID records the durable evidence epoch.
	AnnotationExecutionBindingID = "operator.ptah.run/execution-binding-id"
	// AnnotationControllerImage records the exact manager container content that
	// built and dispatched the Job. It is a record, not a binding: a later
	// manager that shares the execution binding adopts the Job as it stands.
	AnnotationControllerImage = "operator.ptah.run/controller-image"
	// AnnotationControllerRevision records the exact manager build that built
	// and dispatched the Job, on the same terms.
	AnnotationControllerRevision = "operator.ptah.run/controller-revision"
	// AnnotationControllerStateVersion records the manager-side state contract.
	AnnotationControllerStateVersion = "operator.ptah.run/controller-state-version"
	// AnnotationPlanFingerprint records the exact approved plan binding.
	AnnotationPlanFingerprint = "operator.ptah.run/plan-fingerprint"
	// AnnotationPlanContentDigest records the reconstructed plan byte digest.
	AnnotationPlanContentDigest = "operator.ptah.run/plan-content-digest"
	// AnnotationAdmissionSnapshotDigest binds the Job and every resulting Pod
	// to the credential-free admission envelope persisted before dispatch.
	AnnotationAdmissionSnapshotDigest = "operator.ptah.run/admission-snapshot-digest"
	// AnnotationSafeToEvict is the cluster autoscaler's own annotation. A Pod
	// that says "false" is not evicted to remove its node.
	//
	// Every mutating operation Pod says so. An Apply stopped part way is an
	// Apply the controller has to account for before anything else runs, and a
	// scale-down is not a reason to leave one. The annotation binds only the
	// autoscaler: a drain, a preemption and node pressure still stop the Pod,
	// which is what the runner's SIGTERM handling is for.
	AnnotationSafeToEvict = "cluster-autoscaler.kubernetes.io/safe-to-evict"

	mainContainerName     = "ptah"
	initContainerName     = "install-runner"
	guardContainerName    = "validate-source-authority"
	fetchContainerName    = "fetch-schema"
	snapshotContainerName = "copy-source-snapshot"
	runnerVolumeName      = "runner"
	workVolumeName        = "work"
	fetchWorkVolumeName   = "fetch-work"
	policyVolumeName      = "verification-policy"
	planVolumeName        = "plan"
	sourceVolumeName      = "schema-source"
	snapshotVolumeName    = "source-snapshot"
	dockerVolumeName      = "registry-docker-config"
	caVolumeName          = "registry-ca"
	caSnapshotVolumeName  = "registry-ca-snapshot"

	runnerPath             = "/runner/ptah-runner"
	ptahBinaryPath         = "/usr/local/bin/ptah"
	workPath               = "/work"
	verificationPolicyPath = "/verification/policy.yaml"
	planPath               = "/plan"
	sourcePath             = "/source"
	sourceFilePath         = "/source/schema.hcl"
	schemaSnapshotPath     = "/source/schema"
	snapshotPath           = "/snapshot"
	fetchWorkPath          = "/fetch-work"
	dockerConfigPath       = "/credentials/docker"
	caSourceFilePath       = "/credentials/ca-source/ca.pem"
	caSnapshotFilePath     = "/credentials/ca-snapshot/ca.pem"

	defaultActiveDeadlineSeconds int64 = 900
	runnerVolumeBytes                  = 64 << 20
	workVolumeBytes                    = 128 << 20
	sourceVolumeBytes                  = 64 << 20
	fetchWorkVolumeBytes               = 64 << 20
	caSnapshotVolumeBytes              = 2 << 20
)

var (
	imageDigestPattern        = regexp.MustCompile(`^[^[:space:]@]+@sha256:[0-9a-f]{64}$`)
	sha256Pattern             = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	executionBindingIDPattern = regexp.MustCompile(`^v1-[0-9a-f]{32}$`)
)

// Builder contains the manager's immutable execution configuration. Every
// image must be content-addressed so a resumed operation cannot silently run
// new code.
//
// Two parts of it play different roles. PtahVersion, ExecutorImage,
// ControllerStateVersion and the runner protocol decide what a plan means
// when it runs, and a plan and its approval bind them. ControllerImage,
// ControllerRevision and RunnerImage identify the manager's own release: a Job
// and a plan record them, and nothing is invalidated when only they change.
type Builder struct {
	// ResultEndpoint selects durable delivery when installation wiring is ready.
	// Empty retains the legacy log path during development integration.
	ResultEndpoint string
	// ResultServerTrust supplies the current public CA bundle for a new Job.
	// When set, durable delivery uses the explicit receiver-audience Pod token.
	ResultServerTrust      func() []byte
	ExecutorImage          string
	RunnerImage            string
	PtahVersion            string
	ControllerImage        string
	ControllerRevision     string
	ControllerStateVersion int32
	// PlanSealPublicKey is this manager process's current public key. A Plan
	// Job's runner seals its plan payload to it; nothing else reads it. It
	// travels as an ordinary literal environment variable, so the Pod
	// admission snapshot that binds the rest of the Job template binds this
	// value too -- a tampered Job that carries a different key fails
	// admission the same way a tampered coordination digest does.
	PlanSealPublicKey planseal.PublicKey
}

// Validate checks the immutable execution configuration before the manager
// starts accepting reconciliation work.
func (b Builder) Validate() error { return b.validate() }

// MarkMutatingOperation adds what a mutating operation Job and its Pod carry
// beyond the operation envelope. The builder writes the marks through it, and
// every check that holds a Job to an exact annotation set adds them through it
// too, so no check can fall behind the builder on which keys an Apply Job has.
func MarkMutatingOperation(annotations map[string]string) {
	annotations[AnnotationSafeToEvict] = "false"
}

// NameFor delegates to the package-level deterministic naming contract.
func (b Builder) NameFor(
	schema *operatorv1alpha1.PtahSchema,
	operation operatorv1alpha1.ActiveOperationStatus,
) (string, error) {
	if err := b.validate(); err != nil {
		return "", err
	}
	return NameFor(schema, operation)
}

// NameForMigration delegates to the package-level deterministic naming contract.
func (b Builder) NameForMigration(
	migration *operatorv1alpha1.PtahMigration,
	operation operatorv1alpha1.MigrationOperationStatus,
) (string, error) {
	if err := b.validate(); err != nil {
		return "", err
	}
	return NameForMigration(migration, operation)
}

// ExecutionBinding returns what this manager executes with: the components a
// plan fingerprint and an approval bind, and whose change starts a new
// execution epoch.
func (b Builder) ExecutionBinding() (
	controllerStateVersion int32,
	ptahVersion string,
	executorImage string,
	runnerProtocolVersion int32,
) {
	return b.ControllerStateVersion, b.PtahVersion, b.ExecutorImage, int32(runner.ProtocolVersion)
}

// ManagerIdentity returns the manager's own release: its image, its revision
// and the runner image built from the same source. Jobs and plans record it;
// nothing binds it.
func (b Builder) ManagerIdentity() (controllerImage, controllerRevision, runnerImage string) {
	return b.ControllerImage, b.ControllerRevision, b.RunnerImage
}

// NameFor returns the Job name bound to every field that distinguishes an
// active operation attempt. The status claim can persist this name before the
// controller creates the Job.
func NameFor(schema *operatorv1alpha1.PtahSchema, operation operatorv1alpha1.ActiveOperationStatus) (string, error) {
	if schema == nil || schema.Name == "" || schema.UID == "" {
		return "", errors.New("schema name and UID are required")
	}
	if err := validateOperation(operation); err != nil {
		return "", err
	}

	input := strings.Join([]string{
		string(schema.UID),
		string(operation.Type),
		operation.ID,
		operation.ExecutionBindingID,
		operation.InputFingerprint,
		strconv.FormatInt(int64(operation.Attempt), 10),
	}, "\x00")
	digest := sha256.Sum256([]byte(input))
	suffix := hex.EncodeToString(digest[:8])
	prefix := "ptah-" + strings.ToLower(string(operation.Type)) + "-"
	available := 63 - len(prefix) - 1 - len(suffix)
	name := strings.Trim(schema.Name, "-")
	if len(name) > available {
		name = strings.TrimRight(name[:available], "-")
	}
	if name == "" {
		return "", errors.New("schema name cannot form a Job name")
	}
	return prefix + name + "-" + suffix, nil
}

// Build creates one immutable-intent Job. plan must be nil except for Apply,
// where it must be the committed current plan.
func (b Builder) Build(
	schema *operatorv1alpha1.PtahSchema,
	operation operatorv1alpha1.ActiveOperationStatus,
	plan *operatorv1alpha1.PtahSchemaPlan,
) (*batchv1.Job, error) {
	if err := b.validate(); err != nil {
		return nil, err
	}
	if err := validateSchema(schema); err != nil {
		return nil, err
	}
	if schema.Status.ExecutionBinding.ControllerStateVersion != b.ControllerStateVersion ||
		schema.Status.ExecutionBinding.PtahVersion != b.PtahVersion ||
		schema.Status.ExecutionBinding.ExecutorImage != b.ExecutorImage ||
		schema.Status.ExecutionBinding.RunnerProtocolVersion != int32(runner.ProtocolVersion) ||
		operation.ExecutionBindingID != schema.Status.ExecutionBinding.Epoch {
		return nil, errors.New("active operation execution binding is stale")
	}
	name, err := NameFor(schema, operation)
	if err != nil {
		return nil, err
	}
	if operation.JobName != "" && operation.JobName != name {
		return nil, fmt.Errorf("active operation Job name %q does not match deterministic name %q", operation.JobName, name)
	}

	jobInput := buildInput{schema: schema, operation: operation, plan: plan, planSealPublicKey: b.PlanSealPublicKey}
	if err := jobInput.validate(); err != nil {
		return nil, err
	}
	var source operatorv1alpha1.SourceAccessBinding
	if operation.Type == operatorv1alpha1.OperationObserve || operation.Type == operatorv1alpha1.OperationPlan {
		source, err = schemaFetchBinding(schema, operation)
		if err != nil {
			return nil, err
		}
		jobInput.schemaFile = sourceFilePath
		switch {
		case source.Snapshot != nil:
			jobInput.schemaFile = schemaSnapshotPath + "/" + source.Snapshot.SchemaFile
		case source.Git != nil:
			jobInput.schemaFile = gitSchemaFile(schemaSnapshotPath, *source.Git)
		case source.HTTPS != nil:
			jobInput.schemaFile = httpsSchemaFile(schemaSnapshotPath, *source.HTTPS)
		case source.S3 != nil:
			jobInput.schemaFile = s3SchemaFile(schemaSnapshotPath, *source.S3)
		}
	}
	if operation.Type == operatorv1alpha1.OperationApply &&
		(!sourcebinding.WrittenContract(plan.Spec.ContractVersion, plan.Spec.Source) ||
			plan.Spec.ControllerStateVersion != b.ControllerStateVersion ||
			plan.Spec.PtahVersion != b.PtahVersion ||
			plan.Spec.ExecutorImage != b.ExecutorImage ||
			plan.Spec.RunnerProtocolVersion != int32(runner.ProtocolVersion)) {
		return nil, errors.New("apply plan execution-component binding is stale")
	}
	environment, volumes, mounts, annotations, err := jobInput.dataPlane()
	if err != nil {
		return nil, err
	}

	job := operationJob{
		family:             schemaOperations,
		owner:              schema,
		name:               name,
		operationType:      string(operation.Type),
		runnerOperation:    string(mutationlifecycle.SchemaOperation(operation.Type).Runner),
		operationID:        operation.ID,
		inputFingerprint:   operation.InputFingerprint,
		executionBindingID: operation.ExecutionBindingID,
		admissionSnapshot:  operation.AdmissionSnapshot,
		execution:          schema.Spec.Execution,
		mutating:           mutationlifecycle.SchemaOperation(operation.Type).Mutating,
		readOnly:           mutationlifecycle.SchemaOperation(operation.Type).ReadOnly(),
		startedAt:          operation.StartedAt,
		executionNotAfter:  operation.ExecutionNotAfter,
		env:                environment,
		volumes:            volumes,
		mounts:             mounts,
		annotations:        annotations,
	}
	if operation.Type == operatorv1alpha1.OperationApply {
		job.terminationGracePeriodSeconds = operation.TerminationGracePeriodSeconds
	}
	if operation.Type == operatorv1alpha1.OperationObserve || operation.Type == operatorv1alpha1.OperationPlan {
		// Registry credentials stay in the fetch pair: the operation container
		// holds the database URL and reads only the verified, digest-pinned
		// schema the fetch left behind. A ConfigMap source has no credential:
		// its snapshot is checked against the bound content digest and copied
		// in before the operation container starts.
		//
		// --skip-parse leaves the schema unparsed in the fetch, so a fault in
		// the file is found by the operation container, which holds no
		// registry credential and can name it, rather than by the fetch, whose
		// words never reach status. The fetch still checks the manifest, the
		// layer types, sizes, digests and names (stokaro/ptah#5554).
		job.fetch = &artifactFetchRequest{
			source:        source,
			containerName: fetchContainerName,
			args:          []string{"schema", "pull", source.ResolvedReference, "--out", sourceFilePath, "--skip-parse"},
			destination:   schemaSnapshotPath,
			schema:        true,
		}
	}
	return b.buildOperationJob(job)
}

type buildInput struct {
	schema    *operatorv1alpha1.PtahSchema
	operation operatorv1alpha1.ActiveOperationStatus
	plan      *operatorv1alpha1.PtahSchemaPlan
	// planSealPublicKey is the manager's current public key, carried into a
	// Plan Job's environment. No other operation reads it.
	planSealPublicKey planseal.PublicKey
	// schemaFile is where an Observe or Plan operation reads the desired
	// schema: the file the fetch writes, or the file a snapshot holds.
	schemaFile string
}

func (i buildInput) validate() error {
	if i.schema.Spec.Desired.ConfigMap != nil &&
		(i.operation.Type == operatorv1alpha1.OperationResolve || i.operation.Type == operatorv1alpha1.OperationVerify) {
		return errors.New("a ConfigMap source is read by the manager and has no Resolve or Verify Job")
	}
	if i.schema.Spec.Desired.Git != nil && i.operation.Type == operatorv1alpha1.OperationVerify {
		return errors.New("a Git source has no verification policy and no Verify Job")
	}
	if i.schema.Spec.Desired.HTTPS != nil && i.operation.Type == operatorv1alpha1.OperationVerify {
		return errors.New("an HTTPS source has no verification policy and no Verify Job")
	}
	if i.schema.Spec.Desired.S3 != nil && i.operation.Type == operatorv1alpha1.OperationVerify {
		return errors.New("an S3 source has no verification policy and no Verify Job")
	}
	switch i.operation.Type {
	case operatorv1alpha1.OperationResolve:
		if i.plan != nil {
			return errors.New("resolve operation cannot carry a plan")
		}
		if i.schema.Spec.Desired.Git != nil || i.schema.Spec.Desired.HTTPS != nil || i.schema.Spec.Desired.S3 != nil {
			return nil
		}
		return validateRequestedReference(i.schema.Spec.Desired.OCIRef)
	case operatorv1alpha1.OperationVerify:
		if i.plan != nil {
			return errors.New("verify operation cannot carry a plan")
		}
		if err := validateRequestedReference(i.schema.Spec.Desired.OCIRef); err != nil {
			return err
		}
		if _, err := validatedResolvedReference(i.schema); err != nil {
			return err
		}
		if i.operation.VerificationPolicyUID == "" || !sha256Pattern.MatchString(i.operation.VerificationPolicyDigest) {
			return errors.New("verify operation requires an immutable verification policy binding")
		}
		return validatePolicyReference(i.schema.Spec.Desired.VerificationPolicyFrom)
	case operatorv1alpha1.OperationObserve, operatorv1alpha1.OperationPlan:
		if i.plan != nil {
			return fmt.Errorf("%s operation cannot carry a plan", i.operation.Type)
		}
		if i.operation.Target == nil || urlsource.OfBinding(*i.operation.Target).Validate() != nil {
			return fmt.Errorf("%s operation requires an immutable target URL binding", i.operation.Type)
		}
		if i.operation.Source == nil {
			return fmt.Errorf("%s operation requires immutable artifact access", i.operation.Type)
		}
		if err := sourcebinding.ValidateAccess(*i.operation.Source); err != nil {
			return err
		}
		if !sha256Pattern.MatchString(i.operation.CoordinationDigest) {
			return fmt.Errorf("%s operation requires a valid coordination binding", i.operation.Type)
		}
		if pending := i.schema.Status.PendingObservation; pending != nil && !sha256Pattern.MatchString(pending.Plan.TargetIdentityDigest) {
			return fmt.Errorf("%s operation that proves an Apply requires the applied plan's target identity", i.operation.Type)
		}
		if i.operation.Type == operatorv1alpha1.OperationPlan &&
			(i.operation.LeaseDurationSeconds < 5 || i.operation.LeaseDurationSeconds > 86460) {
			return errors.New("plan operation lease duration is outside the supported range")
		}
		return nil
	case operatorv1alpha1.OperationApply:
		if err := validateApplyPlan(i.schema, i.plan); err != nil {
			return err
		}
		if i.operation.Target == nil || urlsource.OfBinding(*i.operation.Target).Validate() != nil {
			return errors.New("apply operation requires an immutable target URL binding")
		}
		if !sha256Pattern.MatchString(i.operation.CoordinationDigest) ||
			i.operation.CoordinationDigest != i.plan.Spec.CoordinationDigest {
			return errors.New("apply operation coordination digest does not match the immutable plan")
		}
		if i.operation.TargetIdentityDigest != i.plan.Spec.TargetIdentityDigest {
			return errors.New("apply operation target identity does not match the immutable plan")
		}
		if i.operation.LeaseDurationSeconds < 5 || i.operation.LeaseDurationSeconds > 86460 {
			return errors.New("apply operation lease duration is outside the supported range")
		}
		if i.operation.StartedAt.IsZero() {
			return errors.New("apply operation requires an immutable start time")
		}
		if i.operation.DispatchNotAfter == nil || i.operation.ExecutionNotAfter == nil ||
			!i.operation.DispatchNotAfter.After(i.operation.StartedAt.Time) ||
			i.operation.ExecutionNotAfter.Before(i.operation.DispatchNotAfter) ||
			i.operation.TerminationGracePeriodSeconds < 1 || i.operation.TerminationGracePeriodSeconds > 300 ||
			i.operation.ExecutionNotAfter.Add(time.Duration(i.operation.TerminationGracePeriodSeconds)*time.Second).
				After(i.operation.StartedAt.Add(time.Duration(i.operation.LeaseDurationSeconds)*time.Second)) {
			return errors.New("apply operation requires a valid immutable execution horizon")
		}
		return nil
	default:
		return fmt.Errorf("unsupported operation %q", i.operation.Type)
	}
}

func (i buildInput) dataPlane() (
	[]corev1.EnvVar,
	[]corev1.Volume,
	[]corev1.VolumeMount,
	map[string]string,
	error,
) {
	environment := []corev1.EnvVar{
		literalEnv("HOME", workPath),
		literalEnv("TMPDIR", workPath),
		literalEnv(runner.EnvOperationID, i.operation.ID),
	}
	var volumes []corev1.Volume
	var mounts []corev1.VolumeMount
	annotations := map[string]string{}

	mainUsesRegistry := (i.operation.Type == operatorv1alpha1.OperationResolve ||
		i.operation.Type == operatorv1alpha1.OperationVerify) && i.schema.Spec.Desired.Git == nil && i.schema.Spec.Desired.HTTPS == nil &&
		i.schema.Spec.Desired.S3 == nil
	if mainUsesRegistry {
		environment = append(environment, literalEnv("PTAH_PLAIN_HTTP", strconv.FormatBool(i.schema.Spec.Desired.Transport.PlainHTTP)))
		var err error
		environment, volumes, mounts, err = addRegistryAccess(
			i.schema.Spec.Desired.OCIRef,
			i.schema.Spec.Desired.RegistryAuthFrom,
			i.schema.Spec.Desired.Transport,
			environment,
			volumes,
			mounts,
		)
		if err != nil {
			return nil, nil, nil, nil, err
		}
	}

	switch i.operation.Type {
	case operatorv1alpha1.OperationResolve:
		if git := i.schema.Spec.Desired.Git; git != nil {
			// Ptah's pull reaches the repository from the operation
			// container, which holds no database credential.
			var err error
			environment, volumes, mounts, err = addGitAccess(gitResolveRequest(*git, true), environment, volumes, mounts)
			if err != nil {
				return nil, nil, nil, nil, err
			}
			break
		}
		if https := i.schema.Spec.Desired.HTTPS; https != nil {
			// Ptah's pull reaches the server from the operation container,
			// which holds no database credential.
			var err error
			environment, volumes, mounts, err = addHTTPSAccess(httpsResolveRequest(*https, true), environment, volumes, mounts)
			if err != nil {
				return nil, nil, nil, nil, err
			}
			break
		}
		if s3 := i.schema.Spec.Desired.S3; s3 != nil {
			// The runner reads the object from the operation container,
			// which holds no database credential.
			var err error
			environment, volumes, mounts, err = addS3Access(s3ResolveRequest(*s3, true), environment, volumes, mounts)
			if err != nil {
				return nil, nil, nil, nil, err
			}
			break
		}
		environment = append(environment, literalEnv(runner.EnvRequestedReference, i.schema.Spec.Desired.OCIRef))
	case operatorv1alpha1.OperationVerify:
		resolved, _ := validatedResolvedReference(i.schema)
		environment = append(environment,
			literalEnv(runner.EnvRequestedReference, i.schema.Spec.Desired.OCIRef),
			literalEnv(runner.EnvResolvedReference, resolved),
			literalEnv(runner.EnvVerificationPolicy, verificationPolicyPath),
			literalEnv(runner.EnvExpectedArtifactType, dataplane.SchemaArtifactType),
		)
		volumes = append(volumes, policyVolume(i.schema.Spec.Desired.VerificationPolicyFrom))
		mounts = append(mounts, corev1.VolumeMount{Name: policyVolumeName, MountPath: "/verification", ReadOnly: true})
	case operatorv1alpha1.OperationObserve:
		target := *i.operation.Target
		var err error
		environment, volumes, mounts, err = withDatabaseURL(environment, volumes, mounts, urlsource.OfBinding(target))
		if err != nil {
			return nil, nil, nil, nil, err
		}
		environment = append(environment,
			literalEnv(runner.EnvExpectedDatabaseEngine, string(target.Engine)),
			literalEnv(runner.EnvCoordinationDigest, i.operation.CoordinationDigest),
			literalEnv(runner.EnvSchemaFile, i.schemaFile),
			literalEnv("PTAH_CONNECT_TIMEOUT", durationOrDefault(i.operation.ObservationConnectTimeout.Duration, 10*time.Second)),
			literalEnv("PTAH_LOCK_TIMEOUT", durationOrDefault(i.operation.ObservationLockTimeout.Duration, 30*time.Second)),
			literalEnv("PTAH_SEVERITY", stringOrDefault(i.operation.ObservationSeverity, "all")),
		)
		environment = appendProofTargetBinding(environment, i.schema.Status.PendingObservation)
	case operatorv1alpha1.OperationPlan:
		target := *i.operation.Target
		var err error
		environment, volumes, mounts, err = withDatabaseURL(environment, volumes, mounts, urlsource.OfBinding(target))
		if err != nil {
			return nil, nil, nil, nil, err
		}
		environment = append(environment,
			literalEnv(runner.EnvExpectedDatabaseEngine, string(target.Engine)),
			literalEnv(runner.EnvCoordinationDigest, i.operation.CoordinationDigest),
			literalEnv(runner.EnvSchemaFile, i.schemaFile),
			literalEnv("PTAH_CONNECT_TIMEOUT", durationOrDefault(i.operation.ObservationConnectTimeout.Duration, 10*time.Second)),
			literalEnv("PTAH_LOCK_TIMEOUT", durationOrDefault(i.operation.ObservationLockTimeout.Duration, 30*time.Second)),
			literalEnv(runner.EnvPlanSealPublicKey, i.planSealPublicKey.Encode()),
			literalEnv(runner.EnvSealedPlanJobName, i.operation.JobName),
		)
		environment = appendProofTargetBinding(environment, i.schema.Status.PendingObservation)
		if i.operation.ObservationDev != nil {
			variable, volume, mount, err := databaseCredential(runner.EnvDevelopmentDatabaseURLFile,
				developmentDatabaseURLVolumeName, developmentDatabaseURLDirectory, urlsource.OfRef(*i.operation.ObservationDev))
			if err != nil {
				return nil, nil, nil, nil, fmt.Errorf("development database: %w", err)
			}
			environment, volumes, mounts = append(environment, variable), append(volumes, volume), append(mounts, mount)
		}
		if len(i.operation.ObservationExclude) > 0 {
			environment = append(environment, literalEnv("PTAH_EXCLUDE", encodeStringArray(i.operation.ObservationExclude)))
		}
		// The fence the plan is computed under. The runner passes it to the plan
		// command only: an Apply executes a plan that was already refused or
		// approved, and asking the same question there would answer it twice.
		if len(i.operation.ObservationProtectedTables) > 0 {
			environment = append(environment,
				literalEnv("PTAH_PROTECTED_TABLES", encodeStringArray(i.operation.ObservationProtectedTables)))
		}
	case operatorv1alpha1.OperationApply:
		// validate refused an Apply whose claim binds no target.
		target := *i.operation.Target
		projections, err := planstore.VolumeSources(i.plan)
		if err != nil {
			return nil, nil, nil, nil, fmt.Errorf("build plan projection: %w", err)
		}
		mode := int32(0o440)
		volumes = append(volumes, corev1.Volume{
			Name: planVolumeName,
			VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
				Sources:     projections,
				DefaultMode: &mode,
			}},
		})
		mounts = append(mounts, corev1.VolumeMount{Name: planVolumeName, MountPath: planPath, ReadOnly: true})
		environment, volumes, mounts, err = withDatabaseURL(environment, volumes, mounts, urlsource.OfBinding(target))
		if err != nil {
			return nil, nil, nil, nil, err
		}
		environment = append(environment,
			literalEnv(runner.EnvExpectedDatabaseEngine, string(target.Engine)),
			literalEnv(runner.EnvCoordinationDigest, i.operation.CoordinationDigest),
			literalEnv(runner.EnvPlanDir, planPath),
			literalEnv(runner.EnvExpectedPlanContentDigest, i.plan.Spec.ContentDigest),
			literalEnv(runner.EnvExpectedCoordinationDigest, i.plan.Spec.CoordinationDigest),
			literalEnv(runner.EnvExpectedTargetIdentityDigest, i.plan.Spec.TargetIdentityDigest),
			literalEnv(runner.EnvDispatchNotAfter, i.operation.DispatchNotAfter.UTC().Format(time.RFC3339Nano)),
			literalEnv(runner.EnvExecutionNotAfter, i.operation.ExecutionNotAfter.UTC().Format(time.RFC3339Nano)),
			literalEnv("PTAH_CONNECT_TIMEOUT", durationOrDefault(i.schema.Spec.Execution.ConnectTimeout.Duration, 10*time.Second)),
			literalEnv("PTAH_LOCK_TIMEOUT", durationOrDefault(i.schema.Spec.Policy.LockTimeout.Duration, 30*time.Second)),
			literalEnv("PTAH_TX_MODE", stringOrDefault(i.schema.Spec.Policy.TransactionMode, "file")),
		)
		// Who the run records in ptah_schema_apply_log, and why that name. The
		// run reference beside them is the runner's to pass: it is the claim's
		// operation ID, which the runner already holds.
		if actor, origin := SchemaApplyActor(i.schema); actor != "" {
			environment = append(environment, literalEnv(EnvActor, actor), literalEnv(EnvActorOrigin, origin))
		}
		annotations[AnnotationPlanFingerprint] = i.plan.Spec.Fingerprint
		annotations[AnnotationPlanContentDigest] = i.plan.Spec.ContentDigest
	}
	return environment, volumes, mounts, annotations, nil
}

// appendProofTargetBinding binds a read that proves an Apply to the target that
// Apply was planned for, as the Apply itself is bound. The runner refuses the
// read before it starts the child when the URL names another target, so a
// proof whose Secret moved neither logs in to the new target nor reads it,
// however long it waits there. An ordinary read carries no binding: it is how
// a new target is learned. Which reads are proofs is decided again on harvest,
// by schemaClaimServesProof in internal/controller; the two have to agree.
func appendProofTargetBinding(environment []corev1.EnvVar, pending *operatorv1alpha1.PendingObservationStatus) []corev1.EnvVar {
	if pending == nil {
		return environment
	}
	return append(environment, literalEnv(runner.EnvExpectedTargetIdentityDigest, pending.Plan.TargetIdentityDigest))
}

// artifactFetch builds the container pair that materializes one verified,
// digest-pinned artifact into a shared memory volume: a guard that validates
// the source authority, and a fetch that holds the registry credentials.
//
// Both resources share it on purpose. This pair is where the registry
// credentials live, and the whole point of it is that the container which later
// holds the database URL never sees them. A second copy would be a second place
// for that separation to drift.
// snapshotCopy builds the init container that checks a ConfigMap source's
// snapshot against the bound content digest and copies its files into the
// source volume. It is the runner, as the guard is, and it holds no
// credential: the snapshot is mounted read-only, and the container that holds
// the database URL starts only if every file gives the digest.
func (b Builder) snapshotCopy(
	snapshot operatorv1alpha1.SourceSnapshotBinding,
	destination string,
	resources corev1.ResourceRequirements,
) (corev1.Container, []corev1.Volume) {
	mode := int32(0o440)
	volumes := []corev1.Volume{
		{Name: sourceVolumeName, VolumeSource: corev1.VolumeSource{EmptyDir: memoryVolume(sourceVolumeBytes)}},
		{Name: snapshotVolumeName, VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
			LocalObjectReference: corev1.LocalObjectReference{Name: snapshot.Name},
			DefaultMode:          &mode,
		}}},
	}
	container := corev1.Container{
		Name:            snapshotContainerName,
		Image:           b.ExecutorImage,
		ImagePullPolicy: corev1.PullIfNotPresent,
		Command:         []string{runnerPath},
		Args: []string{
			"--materialize-source-snapshot", snapshotPath,
			"--materialize-to", destination,
			"--content-digest", snapshot.ContentDigest,
		},
		Env:             []corev1.EnvVar{runnerProtocolEnv()},
		Resources:       resources,
		SecurityContext: hardenedContainerContext(),
		VolumeMounts: []corev1.VolumeMount{
			{Name: runnerVolumeName, MountPath: "/runner", ReadOnly: true},
			{Name: snapshotVolumeName, MountPath: snapshotPath, ReadOnly: true},
			{Name: sourceVolumeName, MountPath: sourcePath},
		},
		// A refused snapshot is the one failure here a person has to read:
		// the runner's refusal goes to the Pod's status, where kubectl
		// describe shows it. It names paths and digests, never file bytes.
		TerminationMessagePolicy: corev1.TerminationMessageFallbackToLogsOnError,
	}
	return container, volumes
}

func (b Builder) artifactFetch(
	source operatorv1alpha1.SourceAccessBinding,
	fetchName string,
	fetchArgs []string,
	resources corev1.ResourceRequirements,
) (corev1.Container, corev1.Container, []corev1.Volume, error) {
	environment := []corev1.EnvVar{
		literalEnv("HOME", fetchWorkPath),
		literalEnv("TMPDIR", fetchWorkPath),
		literalEnv("PTAH_PLAIN_HTTP", strconv.FormatBool(source.Transport.PlainHTTP)),
	}
	volumes := []corev1.Volume{
		{Name: sourceVolumeName, VolumeSource: corev1.VolumeSource{EmptyDir: memoryVolume(sourceVolumeBytes)}},
		{Name: fetchWorkVolumeName, VolumeSource: corev1.VolumeSource{EmptyDir: memoryVolume(fetchWorkVolumeBytes)}},
	}
	mounts := []corev1.VolumeMount{
		{Name: sourceVolumeName, MountPath: sourcePath},
		{Name: fetchWorkVolumeName, MountPath: fetchWorkPath},
	}
	environment, registryVolumes, registryMounts, err := addRegistryAccess(
		source.ResolvedReference,
		source.RegistryAuthFrom,
		source.Transport,
		environment,
		nil,
		nil,
	)
	if err != nil {
		return corev1.Container{}, corev1.Container{}, nil, err
	}
	volumes = append(volumes, registryVolumes...)
	mounts = append(mounts, registryMounts...)
	guardMounts := []corev1.VolumeMount{{Name: runnerVolumeName, MountPath: "/runner", ReadOnly: true}}
	fetchMounts := append([]corev1.VolumeMount{{Name: runnerVolumeName, MountPath: "/runner", ReadOnly: true}}, mounts...)
	guardArgs := []string{"--validate-oci-source", source.ResolvedReference}
	if source.Transport.CAFrom != nil {
		volumes = append(volumes, corev1.Volume{
			Name:         caSnapshotVolumeName,
			VolumeSource: corev1.VolumeSource{EmptyDir: memoryVolume(caSnapshotVolumeBytes)},
		})
		filteredFetchMounts := fetchMounts[:0]
		for _, mount := range fetchMounts {
			if mount.Name == caVolumeName {
				guardMounts = append(guardMounts, mount)
				continue
			}
			filteredFetchMounts = append(filteredFetchMounts, mount)
		}
		fetchMounts = append(filteredFetchMounts,
			corev1.VolumeMount{Name: caSnapshotVolumeName, MountPath: "/credentials/ca-snapshot", ReadOnly: true},
		)
		guardMounts = append(guardMounts,
			corev1.VolumeMount{Name: caSnapshotVolumeName, MountPath: "/credentials/ca-snapshot"},
		)
		guardArgs = append(guardArgs, "--snapshot-oci-ca-to", caSnapshotFilePath)
	}
	guardEnvironment := selectEnvironment(environment,
		"PTAH_PLAIN_HTTP",
		"PTAH_OCI_REGISTRY",
		runner.EnvOCIAuthMode,
		runner.EnvOCIAuthRegistryGrant,
		runner.EnvOCIAllowPlainHTTPGrant,
		runner.EnvOCIHasCA,
		runner.EnvOCICASourceFile,
		runner.EnvOCICASHA256Grant,
	)
	// The guard is the runner from execution.runnerImage, and it authorizes
	// the fetch that follows it. It refuses a protocol other than its own
	// before it authorizes anything.
	guardEnvironment = append(guardEnvironment, runnerProtocolEnv())
	fetchEnvironment := omitEnvironment(environment,
		runner.EnvOCIAuthMode,
		runner.EnvOCIAuthRegistryGrant,
		runner.EnvOCIAllowPlainHTTPGrant,
		runner.EnvOCIHasCA,
		runner.EnvOCICASourceFile,
		runner.EnvOCICASHA256Grant,
	)
	if source.Transport.CAFrom != nil {
		fetchEnvironment = append(fetchEnvironment, literalEnv("PTAH_OCI_CA_FILE", caSnapshotFilePath))
	}
	// The fetch is Ptah's pull behind the runner, which reads the registry
	// credential from its files and gives it to Ptah's environment alone. The
	// runner refuses a protocol other than its own before it reads anything.
	fetchEnvironment = append(fetchEnvironment, runnerProtocolEnv())
	sort.Slice(guardEnvironment, func(left, right int) bool { return guardEnvironment[left].Name < guardEnvironment[right].Name })
	sort.Slice(fetchEnvironment, func(left, right int) bool { return fetchEnvironment[left].Name < fetchEnvironment[right].Name })
	guard := corev1.Container{
		Name:            guardContainerName,
		Image:           b.ExecutorImage,
		ImagePullPolicy: corev1.PullIfNotPresent,
		Command:         []string{runnerPath},
		Args:            guardArgs,
		Env:             guardEnvironment,
		Resources:       resources,
		SecurityContext: hardenedContainerContext(),
		VolumeMounts:    guardMounts,
		// A refusal leaves its record in the termination message, where the
		// controller reads why the guard stopped the fetch. The file and
		// nothing else: the record is the only thing the guard says there.
		// It is the API server's default, so a Job built before this said so
		// is built the same.
		TerminationMessagePolicy: corev1.TerminationMessageReadFile,
	}
	fetch := corev1.Container{
		Name:            fetchName,
		Image:           b.ExecutorImage,
		ImagePullPolicy: corev1.PullIfNotPresent,
		Command:         []string{runnerPath},
		Args:            append(slices.Clone(ociFetchPrefix), fetchArgs...),
		WorkingDir:      fetchWorkPath,
		Env:             fetchEnvironment,
		Resources:       resources,
		SecurityContext: hardenedContainerContext(),
		VolumeMounts:    fetchMounts,
	}
	return guard, fetch, volumes, nil
}

func schemaFetchBinding(
	schema *operatorv1alpha1.PtahSchema,
	operation operatorv1alpha1.ActiveOperationStatus,
) (operatorv1alpha1.SourceAccessBinding, error) {
	if (operation.Type == operatorv1alpha1.OperationObserve || operation.Type == operatorv1alpha1.OperationPlan) && operation.Source != nil {
		source := *operation.Source.DeepCopy()
		if err := sourcebinding.ValidateAccess(source); err != nil {
			return operatorv1alpha1.SourceAccessBinding{}, err
		}
		if source.Snapshot != nil && source.Snapshot.SchemaFile == "" {
			return operatorv1alpha1.SourceAccessBinding{}, errors.New("a schema snapshot binding names the schema file")
		}
		if pending := schema.Status.PendingObservation; pending != nil &&
			!sourcebinding.AccessGives(source, pending.Plan.ArtifactDigest, pending.Plan.Source) {
			return operatorv1alpha1.SourceAccessBinding{}, errors.New("post-apply artifact access does not match the applied plan")
		}
		return source, nil
	}
	if access := sourcebinding.SchemaAccess(schema.Spec.Desired, schema.Status.Source); access != nil {
		if err := validatedReadySource(schema); err != nil {
			return operatorv1alpha1.SourceAccessBinding{}, err
		}
		if err := sourcebinding.ValidateAccess(*access); err != nil {
			return operatorv1alpha1.SourceAccessBinding{}, err
		}
		return *access, nil
	}
	resolved, err := validatedVerifiedSource(schema)
	if err != nil {
		return operatorv1alpha1.SourceAccessBinding{}, err
	}
	source := operatorv1alpha1.SourceAccessBinding{
		ResolvedReference: resolved,
		Digest:            schema.Status.Source.Digest,
	}
	if schema.Spec.Desired.RegistryAuthFrom != nil {
		source.RegistryAuthFrom = schema.Spec.Desired.RegistryAuthFrom.DeepCopy()
	}
	schema.Spec.Desired.Transport.DeepCopyInto(&source.Transport)
	if err := validateArtifactAccessBinding(source); err != nil {
		return operatorv1alpha1.SourceAccessBinding{}, err
	}
	return source, nil
}

func validateArtifactAccessBinding(source operatorv1alpha1.SourceAccessBinding) error {
	return sourcebinding.ValidateAccess(source)
}

func addRegistryAccess(
	reference string,
	auth *operatorv1alpha1.RegistryAuthSource,
	transport operatorv1alpha1.OCITransportSpec,
	environment []corev1.EnvVar,
	volumes []corev1.Volume,
	mounts []corev1.VolumeMount,
) ([]corev1.EnvVar, []corev1.Volume, []corev1.VolumeMount, error) {
	authority, err := ocireference.Authority(reference)
	if err != nil {
		return nil, nil, nil, errors.New("registry access requires a valid OCI source authority")
	}
	if auth != nil {
		if strings.TrimSpace(auth.Name) == "" {
			return nil, nil, nil, errors.New("registry auth Secret name is required")
		}
		mode := auth.Mode
		if mode == "" {
			mode = operatorv1alpha1.RegistryAuthEnvironment
		}
		environment = append(environment,
			literalEnv(runner.EnvOCIAuthMode, string(mode)),
			literalEnv("PTAH_OCI_REGISTRY", authority),
			requiredSecretEnv(
				runner.EnvOCIAuthRegistryGrant,
				auth.Name,
				operatorv1alpha1.RegistryAuthoritySecretKey,
			),
		)
		switch mode {
		case operatorv1alpha1.RegistryAuthEnvironment:
			variables, volume, mount := optionalCredentials(registryCredentialsVolumeName, registryCredentialsDirectory, auth.Name, []credentialItem{
				{fileVariable: runner.EnvOCIUsernameFile, key: stringOrDefault(auth.UsernameKey, "username"), name: "username"},
				{fileVariable: runner.EnvOCIPasswordFile, key: stringOrDefault(auth.PasswordKey, "password"), name: "password"},
				{fileVariable: runner.EnvOCITokenFile, key: stringOrDefault(auth.TokenKey, "token"), name: "token"},
			})
			environment = append(environment, variables...)
			volumes = append(volumes, volume)
			mounts = append(mounts, mount)
		case operatorv1alpha1.RegistryAuthDockerConfigJSON:
			key := stringOrDefault(auth.DockerConfigJSONKey, corev1.DockerConfigJsonKey)
			mode := int32(0o440)
			volumes = append(volumes, corev1.Volume{
				Name: dockerVolumeName,
				VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
					SecretName: auth.Name,
					Items:      []corev1.KeyToPath{{Key: key, Path: "config.json", Mode: &mode}},
				}},
			})
			mounts = append(mounts, corev1.VolumeMount{Name: dockerVolumeName, MountPath: dockerConfigPath, ReadOnly: true})
			environment = append(environment, literalEnv("DOCKER_CONFIG", dockerConfigPath))
		default:
			return nil, nil, nil, fmt.Errorf("unsupported registry auth mode %q", mode)
		}
		if transport.PlainHTTP {
			environment = append(environment, requiredSecretEnv(
				runner.EnvOCIAllowPlainHTTPGrant,
				auth.Name,
				operatorv1alpha1.RegistryAllowPlainHTTPSecretKey,
			))
		}
		// Plain HTTP makes no TLS connection, so a CA pin has nothing to bind
		// there; sending the credential in clear text takes the owner's
		// allowPlainHTTP grant instead.
		if !transport.PlainHTTP {
			environment = append(environment, caGrantEnv(
				runner.EnvOCICASHA256Grant,
				auth.Name,
				operatorv1alpha1.RegistryCASHA256SecretKey,
				transport.CAFrom != nil,
			))
		}
	}

	if ca := transport.CAFrom; ca != nil {
		if transport.PlainHTTP {
			return nil, nil, nil, errors.New("registry CA cannot be used with plain HTTP")
		}
		if ca.Name == "" || ca.Key == "" {
			return nil, nil, nil, errors.New("registry CA ConfigMap name and key are required")
		}
		mode := int32(0o440)
		volumes = append(volumes, corev1.Volume{
			Name: caVolumeName,
			VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
				LocalObjectReference: ca.LocalObjectReference,
				Items:                []corev1.KeyToPath{{Key: ca.Key, Path: "ca.pem", Mode: &mode}},
				Optional:             ca.Optional,
			}},
		})
		mounts = append(mounts, corev1.VolumeMount{Name: caVolumeName, MountPath: "/credentials/ca-source", ReadOnly: true})
		environment = append(environment,
			literalEnv(runner.EnvOCICASourceFile, caSourceFilePath),
			literalEnv(runner.EnvOCIHasCA, "true"),
		)
	}

	return environment, volumes, mounts, nil
}

func (b Builder) validate() error {
	if b.ResultEndpoint != "" {
		if err := jobconfig.ValidateEndpoint(b.ResultEndpoint); err != nil {
			return err
		}
	}
	if !imageDigestPattern.MatchString(b.ControllerImage) {
		return errors.New("controller image must be pinned by a lowercase SHA-256 digest")
	}
	if err := controllerstate.ValidateRevision(b.ControllerRevision); err != nil {
		return err
	}
	if b.ControllerStateVersion < 1 {
		return errors.New("controller state version must be positive")
	}
	if !imageDigestPattern.MatchString(b.ExecutorImage) {
		return errors.New("executor image must be pinned by a lowercase SHA-256 digest")
	}
	if !imageDigestPattern.MatchString(b.RunnerImage) {
		return errors.New("runner image must be pinned by a lowercase SHA-256 digest")
	}
	if strings.TrimSpace(b.PtahVersion) == "" || strings.TrimSpace(b.PtahVersion) != b.PtahVersion {
		return errors.New("ptah version is required")
	}
	if len(b.PtahVersion) > maxPtahVersionBytes {
		return fmt.Errorf("ptah version must be at most %d bytes", maxPtahVersionBytes)
	}
	return nil
}

func validateSchema(schema *operatorv1alpha1.PtahSchema) error {
	if schema == nil {
		return errors.New("schema is required")
	}
	if schema.Namespace == "" || schema.Name == "" || schema.UID == "" {
		return errors.New("schema namespace, name, and UID are required")
	}
	if schema.DeletionTimestamp != nil {
		return errors.New("cannot create an operation Job for a deleting schema")
	}
	if schema.Status.ExecutionBinding == nil ||
		!executionBindingIDPattern.MatchString(schema.Status.ExecutionBinding.Epoch) {
		return errors.New("schema durable execution binding is required")
	}
	if schema.Status.ExecutionBinding.ControllerStateVersion < 1 {
		return errors.New("schema durable execution binding has no controller state version")
	}
	if err := urlsource.OfTarget(schema.Spec.Target).Validate(); err != nil {
		return fmt.Errorf("target: %w", err)
	}
	if _, err := schemaCoordinationDigest(schema); err != nil {
		return err
	}
	if schema.Spec.Execution.ActiveDeadlineSeconds != 0 &&
		(schema.Spec.Execution.ActiveDeadlineSeconds < 30 || schema.Spec.Execution.ActiveDeadlineSeconds > 86400) {
		return errors.New("active deadline must be between 30 and 86400 seconds")
	}
	return nil
}

func validateOperation(operation operatorv1alpha1.ActiveOperationStatus) error {
	if !mutationlifecycle.SchemaOperation(operation.Type).Known {
		return fmt.Errorf("unsupported operation %q", operation.Type)
	}
	if strings.TrimSpace(operation.ID) == "" {
		return errors.New("active operation ID is required")
	}
	if !sha256Pattern.MatchString(operation.InputFingerprint) {
		return errors.New("active operation input fingerprint must be a lowercase SHA-256 digest")
	}
	if operation.Attempt < 1 {
		return errors.New("active operation attempt must be positive")
	}
	if !executionBindingIDPattern.MatchString(operation.ExecutionBindingID) {
		return errors.New("active operation execution binding ID is invalid")
	}
	return nil
}

func validateRequestedReference(reference string) error {
	if _, err := ocireference.Parse(reference); err != nil {
		return errors.New("requested schema reference must be an OCI reference without credentials, whitespace, or query data")
	}
	return nil
}

func validatedResolvedReference(schema *operatorv1alpha1.PtahSchema) (string, error) {
	reference := schema.Status.Source.ResolvedReference
	if err := ocireference.ValidateResolution(
		schema.Status.Source.RequestedReference,
		reference,
		schema.Status.Source.Digest,
	); err != nil {
		return "", errors.New("resolved schema reference must bind the requested repository and recorded SHA-256 digest")
	}
	return reference, nil
}

func validatedVerifiedSource(schema *operatorv1alpha1.PtahSchema) (string, error) {
	reference, err := validatedResolvedReference(schema)
	if err != nil {
		return "", err
	}
	if !schema.Status.Source.Verified {
		return "", errors.New("database operation requires a verified source")
	}
	if schema.Status.Source.ArtifactType != dataplane.SchemaArtifactType {
		return "", errors.New("database operation requires the schema artifact type")
	}
	return reference, nil
}

// validatedSnapshotSource accepts a schema whose ConfigMap source was read
// and copied into a snapshot. It is the ConfigMap counterpart of
// validatedVerifiedSource: such a source has no verification policy, and the
// snapshot is what later operations read.
func validatedSnapshotSource(schema *operatorv1alpha1.PtahSchema) error {
	source := schema.Status.Source
	if schema.Spec.Desired.ConfigMap == nil || source.ConfigMap == nil || source.Snapshot == nil {
		return errors.New("database operation requires a ConfigMap source copied into a snapshot")
	}
	if source.ConfigMap.Name != schema.Spec.Desired.ConfigMap.Name || source.ConfigMap.UID == "" {
		return errors.New("the snapshot was copied from another ConfigMap")
	}
	if source.Snapshot.SchemaFile == "" {
		return errors.New("the schema snapshot names no schema file")
	}
	return sourcebinding.ValidateAccess(operatorv1alpha1.SourceAccessBinding{Snapshot: source.Snapshot})
}

// validatedReadySource accepts a schema whose source later operations may
// read: a verified OCI artifact, a ConfigMap source in a snapshot, or a Git
// commit, an HTTPS download or an S3 object version resolved for the source
// the spec names. None of the last three has a verification policy, so none
// is ever Verified.
func validatedReadySource(schema *operatorv1alpha1.PtahSchema) error {
	if schema.Status.Source.Git != nil {
		if !sourcebinding.GitResolved(schema.Spec.Desired.Git, schema.Status.Source.Git) {
			return errors.New("the Git commit was resolved for another source")
		}
		return nil
	}
	if schema.Status.Source.HTTPS != nil {
		if !sourcebinding.HTTPSResolved(schema.Spec.Desired.HTTPS, schema.Status.Source.HTTPS) {
			return errors.New("the HTTPS download was resolved for another source")
		}
		return nil
	}
	if schema.Status.Source.S3 != nil {
		if !sourcebinding.S3Resolved(schema.Spec.Desired.S3, schema.Status.Source.S3) {
			return errors.New("the S3 object was resolved for another source")
		}
		return nil
	}
	if schema.Status.Source.Snapshot != nil {
		return validatedSnapshotSource(schema)
	}
	_, err := validatedVerifiedSource(schema)
	return err
}

func validatePolicyReference(selector *corev1.ConfigMapKeySelector) error {
	if selector == nil || selector.Name == "" || selector.Key == "" {
		return errors.New("verification policy ConfigMap name and key are required")
	}
	return nil
}

func validateApplyPlan(schema *operatorv1alpha1.PtahSchema, plan *operatorv1alpha1.PtahSchemaPlan) error {
	if plan == nil {
		return errors.New("apply operation requires a plan")
	}
	if err := fingerprint.ValidatePlanContractVersion(plan.Spec.ContractVersion); err != nil {
		return fmt.Errorf("apply plan contract is not supported: %w", err)
	}
	if plan.Namespace != schema.Namespace || plan.Spec.SchemaRef.Name != schema.Name || plan.Spec.SchemaRef.UID != schema.UID {
		return errors.New("apply plan does not belong to the schema UID in this namespace")
	}
	if plan.DeletionTimestamp != nil {
		return errors.New("cannot apply a deleting plan")
	}
	ready := meta.FindStatusCondition(plan.Status.Conditions, operatorv1alpha1.ConditionPlanStorageReady)
	if plan.Status.ObservedGeneration != plan.Generation || ready == nil || ready.Status != metav1.ConditionTrue ||
		ready.ObservedGeneration != plan.Generation {
		return errors.New("apply plan storage is not committed Ready for its current generation")
	}
	if len(plan.Status.PublishedChunks) != len(plan.Spec.Chunks) {
		return errors.New("apply plan does not bind every published chunk")
	}
	for index, published := range plan.Status.PublishedChunks {
		if published.Index != int32(index) || published.Name != plan.Spec.Chunks[index].Name || published.UID == "" {
			return errors.New("apply plan has an invalid published-chunk binding")
		}
	}
	if err := validatedReadySource(schema); err != nil {
		return fmt.Errorf("apply plan source is no longer verified: %w", err)
	}
	if schema.Status.Plan == nil {
		return errors.New("schema has no current plan binding")
	}
	coordinationDigest, err := schemaCoordinationDigest(schema)
	if err != nil {
		return err
	}
	if coordinationDigest != plan.Spec.CoordinationDigest {
		return errors.New("apply plan coordination key is stale")
	}
	current := schema.Status.Plan
	applyPolicy := schema.Spec.Policy.Apply
	if applyPolicy == "" {
		applyPolicy = operatorv1alpha1.ApplyPolicyOnApproval
	}
	if applyPolicy == operatorv1alpha1.ApplyPolicyNever {
		return errors.New("current policy forbids apply operations")
	}
	if plan.Spec.Destructive && !schema.Spec.Policy.AllowDestructive {
		return errors.New("current policy forbids destructive plans")
	}
	// A plan that changes privileges waits for a person under Always as well,
	// the same as a destructive one. The controller decides this before it
	// claims the Apply; this decides it again from the immutable plan, and the
	// controller-write webhook runs it once more when it rebuilds the Job.
	if (applyPolicy == operatorv1alpha1.ApplyPolicyOnApproval || plan.Spec.Destructive ||
		len(plan.Spec.PrivilegeChanges) > 0) &&
		(current.Approval == nil || current.Approval.Name == "" || current.Approval.UID == "") {
		return errors.New("current policy requires an immutable plan approval")
	}
	if current.Name != plan.Name || current.UID != plan.UID ||
		current.Fingerprint != plan.Spec.Fingerprint || current.ContentDigest != plan.Spec.ContentDigest ||
		!sourcebinding.SamePlanSource(current.ArtifactDigest, current.Source, plan.Spec.ArtifactDigest, plan.Spec.Source) ||
		current.CoordinationDigest != plan.Spec.CoordinationDigest ||
		current.TargetIdentityDigest != plan.Spec.TargetIdentityDigest ||
		current.ActualStateFingerprint != plan.Spec.ActualStateFingerprint ||
		current.DesiredStateFingerprint != plan.Spec.DesiredStateFingerprint ||
		current.PolicyFingerprint != plan.Spec.PolicyFingerprint ||
		current.VerificationPolicyUID != plan.Spec.VerificationPolicyUID ||
		current.VerificationPolicyDigest != plan.Spec.VerificationPolicyDigest ||
		current.ExecutionBindingID == "" || current.ExecutionBindingID != plan.Spec.ExecutionBindingID ||
		current.ExecutionBindingID != schema.Status.ExecutionBinding.Epoch ||
		current.ControllerImage == "" || current.ControllerImage != plan.Spec.ControllerImage ||
		current.ControllerRevision == "" || current.ControllerRevision != plan.Spec.ControllerRevision ||
		current.ControllerStateVersion < 1 || current.ControllerStateVersion != plan.Spec.ControllerStateVersion ||
		current.PtahVersion != plan.Spec.PtahVersion || current.ExecutorImage != plan.Spec.ExecutorImage ||
		current.RunnerImage != plan.Spec.RunnerImage || current.RunnerProtocolVersion != plan.Spec.RunnerProtocolVersion ||
		current.Destructive != plan.Spec.Destructive ||
		!slices.Equal(current.PrivilegeChanges, plan.Spec.PrivilegeChanges) ||
		current.StatementCount != plan.Spec.StatementCount {
		return errors.New("apply plan is not the schema current plan")
	}
	statusArtifact, statusSource := sourcebinding.SchemaPlanSource(schema.Status.Source)
	if !sourcebinding.SamePlanSource(plan.Spec.ArtifactDigest, plan.Spec.Source, statusArtifact, statusSource) ||
		plan.Spec.VerificationPolicyUID != schema.Status.Source.VerificationPolicyUID ||
		plan.Spec.VerificationPolicyDigest != schema.Status.Source.VerificationPolicyDigest ||
		plan.Spec.CoordinationDigest != schema.Status.Target.CoordinationDigest ||
		plan.Spec.TargetIdentityDigest != schema.Status.Target.IdentityDigest ||
		plan.Spec.ControllerStateVersion < 1 || plan.Spec.ControllerStateVersion != schema.Status.ExecutionBinding.ControllerStateVersion ||
		plan.Spec.PtahVersion != schema.Status.ExecutionBinding.PtahVersion ||
		plan.Spec.ExecutorImage != schema.Status.ExecutionBinding.ExecutorImage ||
		plan.Spec.RunnerProtocolVersion != schema.Status.ExecutionBinding.RunnerProtocolVersion {
		return errors.New("apply plan source or target binding is stale")
	}
	if !sha256Pattern.MatchString(plan.Spec.ContentDigest) || !sha256Pattern.MatchString(plan.Spec.Fingerprint) ||
		!sha256Pattern.MatchString(plan.Spec.CoordinationDigest) {
		return errors.New("apply plan has an invalid digest binding")
	}
	return nil
}

func schemaCoordinationDigest(schema *operatorv1alpha1.PtahSchema) (string, error) {
	digest, err := coordination.Digest(schema.Namespace, schema.Spec.Target)
	if err != nil {
		return "", fmt.Errorf("derive database coordination digest: %w", err)
	}
	return digest, nil
}

// policyVolume mounts a selector validatePolicyReference already accepted.
func policyVolume(selector *corev1.ConfigMapKeySelector) corev1.Volume {
	mode := int32(0o440)
	return corev1.Volume{
		Name: policyVolumeName,
		VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
			LocalObjectReference: selector.LocalObjectReference,
			Items:                []corev1.KeyToPath{{Key: selector.Key, Path: "policy.yaml", Mode: &mode}},
			Optional:             selector.Optional,
		}},
	}
}

func memoryVolume(size int64) *corev1.EmptyDirVolumeSource {
	return &corev1.EmptyDirVolumeSource{
		Medium:    corev1.StorageMediumMemory,
		SizeLimit: quantity(size),
	}
}

// withDatabaseURL gives the operation container the target database URL
// selector names, as a file.
func withDatabaseURL(
	environment []corev1.EnvVar,
	volumes []corev1.Volume,
	mounts []corev1.VolumeMount,
	source urlsource.Source,
) ([]corev1.EnvVar, []corev1.Volume, []corev1.VolumeMount, error) {
	variable, volume, mount, err := databaseCredential(runner.EnvDatabaseURLFile, databaseURLVolumeName, databaseURLDirectory, source)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("target: %w", err)
	}
	return append(environment, variable), append(volumes, volume), append(mounts, mount), nil
}

func requiredSecretEnv(name, secret, key string) corev1.EnvVar {
	return corev1.EnvVar{
		Name: name,
		ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: secret},
			Key:                  key,
		}},
	}
}

// optionalSecretEnv is a variable the kubelet leaves out when the Secret
// holds no such key.
func optionalSecretEnv(name, secret, key string) corev1.EnvVar {
	variable := requiredSecretEnv(name, secret, key)
	optional := true
	variable.ValueFrom.SecretKeyRef.Optional = &optional
	return variable
}

// caGrantEnv carries a credential Secret's CA digest to the runner. With a
// CA selected the Secret has to hold one, so the Pod does not start without
// it. With none selected it still reaches the runner when the Secret holds
// one, because an owner who pinned the CA a credential may be sent under has
// not agreed to the system roots either, and the runner refuses that
// pairing before the executor runs.
func caGrantEnv(name, secret, key string, caSelected bool) corev1.EnvVar {
	if caSelected {
		return requiredSecretEnv(name, secret, key)
	}
	return optionalSecretEnv(name, secret, key)
}

func selectEnvironment(environment []corev1.EnvVar, names ...string) []corev1.EnvVar {
	selected := make(map[string]struct{}, len(names))
	for _, name := range names {
		selected[name] = struct{}{}
	}
	result := make([]corev1.EnvVar, 0, len(names))
	for _, variable := range environment {
		if _, ok := selected[variable.Name]; ok {
			result = append(result, variable)
		}
	}
	return result
}

func omitEnvironment(environment []corev1.EnvVar, names ...string) []corev1.EnvVar {
	omitted := make(map[string]struct{}, len(names))
	for _, name := range names {
		omitted[name] = struct{}{}
	}
	result := make([]corev1.EnvVar, 0, len(environment))
	for _, variable := range environment {
		if _, ok := omitted[variable.Name]; !ok {
			result = append(result, variable)
		}
	}
	return result
}

// literalEnv is a variable whose process reads value exactly as given. The
// kubelet expands $(VAR) and reduces $$ to $ in every literal EnvVar.Value
// before the process starts, and a person's input may hold either: $ is legal
// in a PostgreSQL or MySQL identifier, in a URL and in a path. Doubling every $
// is what makes that expansion give the value back; no variable here asks the
// kubelet to expand anything.
func literalEnv(name, value string) corev1.EnvVar {
	return corev1.EnvVar{Name: name, Value: strings.ReplaceAll(value, "$", "$$")}
}

func durationOrDefault(value, fallback time.Duration) string {
	if value <= 0 {
		value = fallback
	}
	return value.String()
}

func stringOrDefault(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func encodeStringArray(values []string) string {
	var encoded strings.Builder
	writer := csv.NewWriter(&encoded)
	_ = writer.Write(values)
	writer.Flush()
	return strings.TrimSuffix(encoded.String(), "\n")
}

func shortLabelHash(value string) string {
	digest := sha256.Sum256([]byte(value))
	return hex.EncodeToString(digest[:8])
}

// OperationIDLabelValue returns the bounded label value placed on every Pod
// for one full operation ID. Controllers must still verify AnnotationOperationID
// after selecting by this collision-resistant hash.
func OperationIDLabelValue(value string) string { return shortLabelHash(value) }

// boundedDeadline returns the Job deadline. A mutating operation carries an
// absolute instant after which its child may not still be running, and the Job
// deadline is what remains of it, so a Pod scheduled late inherits the original
// bound rather than a fresh one.
//
// A window that has already closed yields no Job: Kubernetes refuses a
// non-positive activeDeadlineSeconds, and a claim whose execution bound passed
// before dispatch is one the controller has to retire rather than send.
// JobDeadlineGrace is how long a migration Apply Job outlives the window that
// authorized it.
//
// Without it the two die together. The window ends at startedAt plus the
// deadline, and the Job's own relative deadline runs from its status.startTime,
// which is later by the snapshot and dispatch boundaries -- so a Pod that starts
// near the end of the window is killed by Kubernetes on DeadlineExceeded at very
// nearly the instant the runner would have refused it, and the Job ends with no
// runner frame at all.
//
// With the grace the Pod starts, and the runner refuses on
// dispatch_deadline_expired before it opens the database and says so in its
// frame. That does not settle the run: a refusal is the runner's account, and
// what clears an unresolved record is a reading of the database, so the run is
// still recorded as one nobody accounted for. What changes is the evidence the
// record carries -- the refusal, named, instead of nothing -- and that the
// refusal can be observed at all, which a Pod killed at the same instant never
// allowed.
//
// The value is the margin this operator already uses for the same kind of
// boundary: the Lease outlives the window by a minute, and the Lease duration
// now covers this grace as well, so a Job bounded by it cannot still be running
// when the Lease has gone to another operation. The child's context deadline is
// the window itself, so the extra life is refusal time and the time a child
// asked to stop at the window takes to do so (runner.ChildStopDelay, twenty
// seconds of the Pod's default grace), not execution time.
//
// A schema Apply takes no grace. Its Job ends with its window, and the fault
// suite proves what Kubernetes' DeadlineExceeded leaves behind on that path; a
// runner deadline a minute ahead of the Job's would make that proof one nothing
// can reach. The late start the grace makes observable is #182's, a migration's.
const JobDeadlineGrace = time.Minute

// maximumActiveDeadlineSeconds is what the API accepts and what the typed Job
// guard enforces, so the grace may not carry a Job past it.
const maximumActiveDeadlineSeconds int64 = 86400

func boundedDeadline(
	fallback int64,
	bounded bool,
	startedAt metav1.Time,
	notAfter *metav1.Time,
	grace time.Duration,
) (int64, error) {
	if !bounded || notAfter == nil {
		return fallback, nil
	}
	remaining := int64(notAfter.Sub(startedAt.Time) / time.Second)
	if remaining <= 0 {
		return 0, errors.New("operation execution window closed before dispatch")
	}
	return min(remaining+int64(grace/time.Second), maximumActiveDeadlineSeconds), nil
}

func activeDeadlineSeconds(execution operatorv1alpha1.ExecutionSpec) int64 {
	if execution.ActiveDeadlineSeconds > 0 {
		return execution.ActiveDeadlineSeconds
	}
	return defaultActiveDeadlineSeconds
}

func quantity(bytes int64) *resource.Quantity {
	value := *resource.NewQuantity(bytes, resource.BinarySI)
	return &value
}

func copyMap[M ~map[string]string](source M) map[string]string {
	if source == nil {
		return nil
	}
	result := make(map[string]string, len(source))
	for key, value := range source {
		result[key] = value
	}
	return result
}

func copyStringPointer(value *string) *string {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}

// ProtocolVersion exposes the runner binding used when a plan is constructed.
const ProtocolVersion = runner.ProtocolVersion
