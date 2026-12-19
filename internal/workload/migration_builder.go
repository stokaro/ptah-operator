package workload

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/dataplane"
	"github.com/stokaro/ptah-operator/internal/fingerprint"
	"github.com/stokaro/ptah-operator/internal/mutationlifecycle"
	"github.com/stokaro/ptah-operator/internal/runner"
	"github.com/stokaro/ptah-operator/internal/schemaselector"
	"github.com/stokaro/ptah-operator/internal/urlsource"
)

const (
	migrationFetchContainerName = "fetch-migrations"

	// migrationsPath is the directory the fetch container writes the migration
	// artifact into, inside the same shared memory volume the schema path uses.
	// The container that holds the database URL reads it and never reaches the
	// registry itself.
	migrationsPath = sourcePath + "/migrations"

	// LabelMigration associates a Job with its namespaced PtahMigration name,
	// as LabelSchema does for a schema operation.
	LabelMigration = "operator.ptah.run/migration"
)

// NameForMigration returns the Job name bound to every field that
// distinguishes one migration operation attempt from another.
//
// The claim persists this name before the Job exists, which is what lets a
// controller that restarted mid-dispatch tell the Job it created from one it
// has not created yet.
func NameForMigration(
	migration *operatorv1alpha1.PtahMigration,
	operation operatorv1alpha1.MigrationOperationStatus,
) (string, error) {
	if migration == nil || migration.Name == "" || migration.UID == "" {
		return "", errors.New("migration name and UID are required")
	}
	if err := validateMigrationOperation(operation); err != nil {
		return "", err
	}

	input := strings.Join([]string{
		string(migration.UID),
		string(operation.Type),
		operation.ID,
		operation.ExecutionBindingID,
		operation.InputFingerprint,
		strconv.FormatInt(int64(operation.Attempt), 10),
	}, "\x00")
	digest := sha256.Sum256([]byte(input))
	suffix := hex.EncodeToString(digest[:8])
	prefix := "ptah-m-" + strings.ToLower(string(operation.Type)) + "-"
	available := 63 - len(prefix) - 1 - len(suffix)
	name := strings.Trim(migration.Name, "-")
	if len(name) > available {
		name = strings.TrimRight(name[:available], "-")
	}
	if name == "" {
		return "", errors.New("migration name cannot form a Job name")
	}
	return prefix + name + "-" + suffix, nil
}

// BuildMigration creates the Job for one already-persisted migration claim.
//
// It reads no Secret. Every credential reaches the Pod as a selector the
// kubelet projects, and the container holding the database URL holds no
// registry credentials: what it reads was written by the fetch container beside
// it.
func (b Builder) BuildMigration(
	migration *operatorv1alpha1.PtahMigration,
	operation operatorv1alpha1.MigrationOperationStatus,
	plan *operatorv1alpha1.PtahMigrationPlan,
) (*batchv1.Job, error) {
	if err := b.validate(); err != nil {
		return nil, err
	}
	if err := validateMigration(migration); err != nil {
		return nil, err
	}
	binding := migration.Status.ExecutionBinding
	if binding.ControllerStateVersion != b.ControllerStateVersion ||
		binding.PtahVersion != b.PtahVersion ||
		binding.ExecutorImage != b.ExecutorImage ||
		binding.RunnerProtocolVersion != int32(runner.ProtocolVersion) ||
		operation.ExecutionBindingID != binding.Epoch {
		return nil, errors.New("migration operation execution binding is stale")
	}
	name, err := NameForMigration(migration, operation)
	if err != nil {
		return nil, err
	}
	if operation.JobName != "" && operation.JobName != name {
		return nil, fmt.Errorf(
			"migration operation Job name %q does not match deterministic name %q",
			operation.JobName, name,
		)
	}

	environment, volumes, mounts, annotations, err := migrationDataPlane(migration, operation, plan)
	if err != nil {
		return nil, err
	}

	job := operationJob{
		family:             migrationOperations,
		owner:              migration,
		name:               name,
		operationType:      string(operation.Type),
		runnerOperation:    string(mutationlifecycle.MigrationOperation(operation.Type).Runner),
		operationID:        operation.ID,
		inputFingerprint:   operation.InputFingerprint,
		executionBindingID: operation.ExecutionBindingID,
		admissionSnapshot:  operation.AdmissionSnapshot,
		execution:          migration.Spec.Execution,
		mutating:           mutationlifecycle.MigrationOperation(operation.Type).Mutating,
		readOnly:           mutationlifecycle.MigrationOperation(operation.Type).ReadOnly(),
		startedAt:          operation.StartedAt,
		executionNotAfter:  operation.ExecutionNotAfter,
		env:                environment,
		volumes:            volumes,
		mounts:             mounts,
		annotations:        annotations,
	}
	if migrationReadsArtifactBytes(operation.Type) {
		// The pull's version-dependent arguments, --skip-validation from Ptah
		// v0.34.0, come from the Ptah version this Job is built for
		// (migrationPullArguments). History and Apply share them: an Apply of
		// the same artifact meets in its run what History met in its read.
		//
		// The run reads the directory the way it read it before Ptah v0.34.0,
		// and the way it reads a Git, an HTTPS, an S3 or a ConfigMap source: by
		// format detection, with no --dir-format from the artifact's
		// annotation. Detection reads a directory whole and refuses a file it
		// leaves out, and a history recorded under its version keys keeps
		// reading the same. An artifact pushed with --dir-format atlas whose
		// files are Ptah pairs reads version key 0000000001 under the Atlas
		// grammar and 1 under detection.
		job.fetch = &artifactFetchRequest{
			source:        *operation.Source,
			containerName: migrationFetchContainerName,
			args: append(
				[]string{"migrations", "pull", operation.Source.ResolvedReference, "--out", migrationsPath},
				ptahArguments(b.PtahVersion, migrationPullArguments)...,
			),
			destination: migrationsPath,
		}
	}
	return b.buildOperationJob(job)
}

// migrationReadsArtifactBytes reports whether an operation needs the artifact's
// files on disk. Resolve and Verify talk to the registry themselves and hold no
// database credential; History and Apply hold the database and read what the
// fetch container left behind.
func migrationReadsArtifactBytes(operation operatorv1alpha1.MigrationOperationType) bool {
	return operation == operatorv1alpha1.MigrationOperationHistory ||
		operation == operatorv1alpha1.MigrationOperationApply
}

func migrationDataPlane(
	migration *operatorv1alpha1.PtahMigration,
	operation operatorv1alpha1.MigrationOperationStatus,
	plan *operatorv1alpha1.PtahMigrationPlan,
) ([]corev1.EnvVar, []corev1.Volume, []corev1.VolumeMount, map[string]string, error) {
	environment := []corev1.EnvVar{
		literalEnv("HOME", workPath),
		literalEnv("TMPDIR", workPath),
		literalEnv(runner.EnvOperationID, operation.ID),
	}
	var volumes []corev1.Volume
	var mounts []corev1.VolumeMount
	annotations := map[string]string{}

	switch operation.Type {
	case operatorv1alpha1.MigrationOperationResolve, operatorv1alpha1.MigrationOperationVerify:
		if migration.Spec.Artifact.ConfigMap != nil {
			return nil, nil, nil, nil, errors.New("a ConfigMap source is read by the manager and has no Resolve or Verify Job")
		}
		if git := migration.Spec.Artifact.Git; git != nil {
			if operation.Type == operatorv1alpha1.MigrationOperationVerify {
				return nil, nil, nil, nil, errors.New("a Git source has no verification policy and no Verify Job")
			}
			var err error
			environment, volumes, mounts, err = addGitAccess(gitResolveRequest(*git, false), environment, volumes, mounts)
			if err != nil {
				return nil, nil, nil, nil, err
			}
			break
		}
		if https := migration.Spec.Artifact.HTTPS; https != nil {
			if operation.Type == operatorv1alpha1.MigrationOperationVerify {
				return nil, nil, nil, nil, errors.New("an HTTPS source has no verification policy and no Verify Job")
			}
			var err error
			environment, volumes, mounts, err = addHTTPSAccess(httpsResolveRequest(*https, false), environment, volumes, mounts)
			if err != nil {
				return nil, nil, nil, nil, err
			}
			break
		}
		if s3 := migration.Spec.Artifact.S3; s3 != nil {
			if operation.Type == operatorv1alpha1.MigrationOperationVerify {
				return nil, nil, nil, nil, errors.New("an S3 source has no verification policy and no Verify Job")
			}
			var err error
			environment, volumes, mounts, err = addS3Access(s3ResolveRequest(*s3, false), environment, volumes, mounts)
			if err != nil {
				return nil, nil, nil, nil, err
			}
			break
		}
		// Only these two reach the registry from the main container, and
		// neither is given a database credential: the registry and the database
		// are never open to the same process.
		environment = append(environment,
			literalEnv("PTAH_PLAIN_HTTP", strconv.FormatBool(migration.Spec.Artifact.Transport.PlainHTTP)),
			literalEnv(runner.EnvRequestedReference, migration.Spec.Artifact.OCIRef),
		)
		var err error
		environment, volumes, mounts, err = addRegistryAccess(
			migration.Spec.Artifact.OCIRef,
			migration.Spec.Artifact.RegistryAuthFrom,
			migration.Spec.Artifact.Transport,
			environment, volumes, mounts,
		)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		if operation.Type == operatorv1alpha1.MigrationOperationVerify {
			if operation.Source == nil {
				return nil, nil, nil, nil, errors.New("migration verify carries no resolved source binding")
			}
			if err := validatePolicyReference(migration.Spec.Artifact.VerificationPolicyFrom); err != nil {
				return nil, nil, nil, nil, err
			}
			environment = append(environment,
				literalEnv(runner.EnvResolvedReference, operation.Source.ResolvedReference),
				literalEnv(runner.EnvVerificationPolicy, verificationPolicyPath),
				literalEnv(runner.EnvExpectedArtifactType, dataplane.MigrationArtifactType),
			)
			volumes = append(volumes, policyVolume(migration.Spec.Artifact.VerificationPolicyFrom))
			mounts = append(mounts, corev1.VolumeMount{Name: policyVolumeName, MountPath: "/verification", ReadOnly: true})
		}
	case operatorv1alpha1.MigrationOperationHistory, operatorv1alpha1.MigrationOperationApply:
		target := operation.Target
		if target == nil {
			return nil, nil, nil, nil, errors.New("migration operation reaching the database carries no target binding")
		}
		var err error
		environment, volumes, mounts, err = withDatabaseURL(environment, volumes, mounts, urlsource.OfBinding(*target))
		if err != nil {
			return nil, nil, nil, nil, err
		}
		// The shadow a drift check replays into is read by the history read,
		// which reports its identity for the plan to bind, and by the Apply,
		// which checks against it. A resource that asks for no check mounts
		// nothing, so its Jobs are the ones it ran before the field existed.
		if check := migration.Spec.Policy.DriftCheck; check != nil {
			variable, volume, mount, err := databaseCredential(runner.EnvShadowDatabaseURLFile,
				shadowDatabaseURLVolumeName, shadowDatabaseURLDirectory, urlsource.OfRef(check.Shadow))
			if err != nil {
				return nil, nil, nil, nil, fmt.Errorf("shadow database: %w", err)
			}
			environment, volumes, mounts = append(environment, variable), append(volumes, volume), append(mounts, mount)
		}
		environment = append(environment,
			literalEnv(runner.EnvExpectedDatabaseEngine, string(target.Engine)),
			literalEnv(runner.EnvCoordinationDigest, operation.CoordinationDigest),
			literalEnv(runner.EnvMigrationsDir, migrationsPath),
			literalEnv("PTAH_CONNECT_TIMEOUT", durationOrDefault(migration.Spec.Execution.ConnectTimeout.Duration, 10*time.Second)),
			// The advisory lock the engine takes for the whole run, which is
			// what policy.lockTimeout is about. Ptah's PTAH_LOCK_TIMEOUT is a
			// different bound -- the per-migration lock wait -- and setting
			// that one here would leave the documented field doing something
			// else than it says.
			literalEnv("PTAH_MIGRATION_LOCK_TIMEOUT", durationOrDefault(migration.Spec.Policy.LockTimeout.Duration, 5*time.Minute)),
		)
		// Only when the resource asked for one, and the runner carries it only
		// to the apply -- `migrations status` has no --tx-mode. An unset mode leaves the
		// variable off, the runner leaves the flag off, and Ptah chooses.
		if mode := strings.TrimSpace(migration.Spec.Policy.TransactionMode); mode != "" {
			environment = append(environment, literalEnv(runner.EnvTransactionMode, mode))
		}
		if operation.Type == operatorv1alpha1.MigrationOperationApply {
			if operation.PlanRef == nil {
				return nil, nil, nil, nil, errors.New("migration apply carries no plan reference")
			}
			if operation.DispatchNotAfter == nil || operation.ExecutionNotAfter == nil {
				return nil, nil, nil, nil, errors.New("migration apply carries no dispatch and execution bounds")
			}
			// The runner refuses a mutating child that names none of this, so
			// the Job that carries it is where the approved plan reaches the
			// data plane. The schema Apply mounts its plan bytes; a migration
			// has no bytes to mount -- `migrations up` reads the artifact
			// directory -- so what travels is the sequence it approved, its
			// digest, and the history it was approved against. The runner
			// digests the sequence again and hands it to `migrations up
			// --expect-sequence`, which compares it with what it selects under
			// the migration lock.
			if err := validateMigrationApplyPlan(migration, operation, plan); err != nil {
				return nil, nil, nil, nil, err
			}
			entries := migrationSequenceEntries(plan.Spec.Migrations)
			repeatables := repeatableSequenceEntries(plan.Spec.Repeatables)
			sequenceDigest, err := fingerprint.MigrationSequenceDigest(entries, repeatables)
			if err != nil {
				return nil, nil, nil, nil, fmt.Errorf("digest the approved migration sequence: %w", err)
			}
			sequence, err := encodeSequence("sequence", entries)
			if err != nil {
				return nil, nil, nil, nil, err
			}
			environment = append(environment,
				literalEnv(runner.EnvExpectedTargetIdentityDigest, plan.Spec.TargetIdentityDigest),
				literalEnv(runner.EnvExpectedCoordinationDigest, plan.Spec.CoordinationDigest),
				literalEnv(runner.EnvExpectedMigrationSequence, sequence),
				literalEnv(runner.EnvExpectedMigrationSequenceDigest, sequenceDigest),
				literalEnv(runner.EnvExpectedMigrationHistoryFingerprint, plan.Spec.HistoryFingerprint),
				literalEnv(runner.EnvDispatchNotAfter, operation.DispatchNotAfter.UTC().Format(time.RFC3339Nano)),
				literalEnv(runner.EnvExecutionNotAfter, operation.ExecutionNotAfter.UTC().Format(time.RFC3339Nano)),
			)
			// The repeatable migrations travel beside the versioned ones, in a
			// variable of their own and under the same digest. A plan without
			// them builds the Job it built before they existed.
			if len(repeatables) > 0 {
				encoded, err := encodeSequence("repeatable sequence", repeatables)
				if err != nil {
					return nil, nil, nil, nil, err
				}
				environment = append(environment, literalEnv(runner.EnvExpectedRepeatableSequence, encoded))
			}
			if plan.Spec.ShadowIdentityDigest != "" {
				environment = append(environment, literalEnv(runner.EnvExpectedShadowIdentityDigest, plan.Spec.ShadowIdentityDigest))
				// What the check leaves out reaches the Apply that checks, and
				// the history read that checks for the reviewer below, as a
				// set, so two orders of one list build one Job. A check that
				// leaves nothing out builds the Job it built before the list
				// existed.
				var err error
				if environment, err = withDriftExclude(environment, migration.Spec.Policy.DriftCheck); err != nil {
					return nil, nil, nil, nil, err
				}
			}
			// Only from the claim, and only when the claim carries a name. A
			// claim a release without the field wrote has none, so this builds
			// the Job that release dispatched and a later manager adopts it.
			// The origin goes beside the name and never alone, because Ptah
			// refuses an origin with no name. No release that wrote a name set
			// the origin, and none ran the executor this one pins, so the Job
			// such a claim dispatched differs from this rebuild already.
			if operation.Actor != "" {
				environment = append(environment,
					literalEnv(EnvActor, operation.Actor),
					literalEnv(EnvActorOrigin, MigrationActorOrigin(operation)),
				)
			}
		}
		// A history read whose claim asks for the drift check for the
		// reviewer carries the instant the check has to be over by, and what
		// the check leaves out, from the same policy the Apply's check reads.
		// The request comes from the claim, so a rebuild builds the same Job.
		if operation.Type == operatorv1alpha1.MigrationOperationHistory && operation.DriftAdvice {
			if check := migration.Spec.Policy.DriftCheck; check != nil {
				notAfter := DriftAdviceNotAfter(operation, migration.Spec.Execution)
				environment = append(environment, literalEnv(runner.EnvDriftAdviceNotAfter, notAfter.UTC().Format(time.RFC3339Nano)))
				var err error
				if environment, err = withDriftExclude(environment, check); err != nil {
					return nil, nil, nil, nil, err
				}
			}
		}
	}
	return environment, volumes, mounts, annotations, nil
}

// withDriftExclude adds what a drift check leaves out, as a set. A check that
// leaves nothing out adds nothing.
func withDriftExclude(environment []corev1.EnvVar, check *operatorv1alpha1.MigrationDriftCheck) ([]corev1.EnvVar, error) {
	if check == nil || len(check.Exclude) == 0 {
		return environment, nil
	}
	if err := schemaselector.Validate(check.Exclude); err != nil {
		return nil, fmt.Errorf("the drift check's exclude list: %w", err)
	}
	return append(environment, literalEnv(runner.EnvDriftExclude, encodeStringArray(schemaselector.Normalize(check.Exclude)))), nil
}

// DriftAdviceNotAfter is the instant the drift check a history read runs for
// the reviewer is stopped at: half the Job's deadline after the claim may
// first be dispatched, less runner.DriftAdviceStopDelay. The Job is created no
// earlier than that, so its deadline counts from no earlier either. A check
// still running at the instant gets SIGTERM, and is killed if it must be by
// half the deadline, after Ptah had its whole cleanup grace to empty the
// shadow. Half the deadline is left for the read's result, so a check that
// runs out of time cannot take the read with it. A deadline too short to
// leave any time asks for a check that reports TimedOut without starting.
func DriftAdviceNotAfter(operation operatorv1alpha1.MigrationOperationStatus, execution operatorv1alpha1.ExecutionSpec) time.Time {
	dispatchable := operation.StartedAt.Time
	if operation.RetryNotBefore != nil && operation.RetryNotBefore.After(dispatchable) {
		dispatchable = operation.RetryNotBefore.Time
	}
	deadline := time.Duration(activeDeadlineSeconds(execution)) * time.Second
	return dispatchable.Add(deadline/2 - runner.DriftAdviceStopDelay)
}

// MigrationSequenceDigest is fingerprint.MigrationSequenceDigest over a plan's
// sequence: its versioned migrations and the repeatable migrations that run
// after them.
//
// It lives here rather than beside the rest of the plan derivation because the
// Job that executes a plan has to carry this digest, and internal/migrationplan
// is built on top of this package. That package's SequenceDigest calls this,
// and the runner digests the sequence it receives with the same function, so
// there is one rule rather than copies that can drift.
func MigrationSequenceDigest(
	planned []operatorv1alpha1.PlannedMigration,
	repeatables []operatorv1alpha1.PlannedRepeatableMigration,
) (string, error) {
	return fingerprint.MigrationSequenceDigest(migrationSequenceEntries(planned), repeatableSequenceEntries(repeatables))
}

// MaxEncodedMigrationSequence is the most bytes the approved sequence may take
// in the Apply Job's environment. The kernel refuses to start a process with
// any one environment string over 128 KiB, and a Job whose container cannot
// start leaves a run nobody can account for, so the bound sits below that with
// room for the variable's name. A plan is refused at publication rather than
// here, by EncodeMigrationSequence.
const MaxEncodedMigrationSequence = 120 << 10

// EncodeMigrationSequence is the approved sequence as the Apply Job carries it,
// or an error when it would not fit. Plan publication calls it so a sequence
// no Job could carry never becomes a plan anyone approves.
func EncodeMigrationSequence(planned []operatorv1alpha1.PlannedMigration) (string, error) {
	return encodeSequence("sequence", migrationSequenceEntries(planned))
}

// EncodeRepeatableSequence is the approved repeatable migrations as the Apply
// Job carries them, in a variable of their own under the same bound, or an
// error when they would not fit.
func EncodeRepeatableSequence(repeatables []operatorv1alpha1.PlannedRepeatableMigration) (string, error) {
	return encodeSequence("repeatable sequence", repeatableSequenceEntries(repeatables))
}

// encodeSequence is one list of an approved sequence as JSON, within the bound
// one environment string can carry. what names the list in an error, and an
// empty list encodes as one, which is what a plan of repeatable migrations
// alone carries as its versioned sequence.
func encodeSequence[T any](what string, entries []T) (string, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	// Escaping <, > and & would make the same key six bytes a character for
	// nothing: the value is read by the runner, never by a browser.
	encoder.SetEscapeHTML(false)
	if entries == nil {
		entries = []T{}
	}
	if err := encoder.Encode(entries); err != nil {
		return "", fmt.Errorf("encode the approved migration %s: %w", what, err)
	}
	encoded := strings.TrimSuffix(buffer.String(), "\n")
	if len(encoded) > MaxEncodedMigrationSequence {
		return "", fmt.Errorf("the approved %s encodes to %d bytes, over the %d an Apply Job can carry",
			what, len(encoded), MaxEncodedMigrationSequence)
	}
	return encoded, nil
}

// repeatableSequenceEntries is a plan's repeatable migrations in the shape the
// digest binds, nil for a plan that carries none.
func repeatableSequenceEntries(planned []operatorv1alpha1.PlannedRepeatableMigration) []fingerprint.RepeatableEntry {
	if len(planned) == 0 {
		return nil
	}
	entries := make([]fingerprint.RepeatableEntry, 0, len(planned))
	for _, repeatable := range planned {
		entries = append(entries, fingerprint.RepeatableEntry{
			Identity:        repeatable.Identity,
			Checksum:        repeatable.Checksum,
			AppliedChecksum: repeatable.AppliedChecksum,
		})
	}
	return entries
}

// migrationSequenceEntries is a plan's sequence in the shape the digest binds.
func migrationSequenceEntries(planned []operatorv1alpha1.PlannedMigration) []fingerprint.SequenceEntry {
	entries := make([]fingerprint.SequenceEntry, 0, len(planned))
	for _, migration := range planned {
		entries = append(entries, fingerprint.SequenceEntry{
			Version:         migration.Version,
			VersionKey:      migration.VersionKey,
			Checksum:        migration.Checksum,
			Checkpoint:      migration.Checkpoint,
			TransactionMode: migration.TransactionMode,
		})
	}
	return entries
}

// validateMigrationApplyPlan refuses to build an Apply Job whose plan is not
// the immutable one the claim named.
//
// A Job is the only thing that reaches the database, so the plan it carries is
// checked here rather than trusted from whoever called: a claim pointing at one
// plan and a Job carrying another would put an unapproved sequence's identity
// in front of the runner.
func validateMigrationApplyPlan(
	migration *operatorv1alpha1.PtahMigration,
	operation operatorv1alpha1.MigrationOperationStatus,
	plan *operatorv1alpha1.PtahMigrationPlan,
) error {
	if plan == nil {
		return errors.New("migration apply requires the plan that authorized it")
	}
	if plan.DeletionTimestamp != nil {
		return errors.New("cannot apply a deleting migration plan")
	}
	if plan.Namespace != migration.Namespace ||
		plan.Name != operation.PlanRef.Name ||
		plan.UID != operation.PlanRef.UID {
		return errors.New("migration apply plan is not the one the claim named")
	}
	if plan.Spec.MigrationRef.Name != migration.Name || plan.Spec.MigrationRef.UID != migration.UID {
		return errors.New("migration apply plan belongs to another migration")
	}
	if !sha256Pattern.MatchString(plan.Spec.TargetIdentityDigest) {
		return errors.New("migration apply plan carries no valid target identity digest")
	}
	if !sha256Pattern.MatchString(plan.Spec.CoordinationDigest) ||
		plan.Spec.CoordinationDigest != operation.CoordinationDigest {
		return errors.New("migration apply coordination digest does not match the immutable plan")
	}
	if !sha256Pattern.MatchString(plan.Spec.HistoryFingerprint) {
		return errors.New("migration apply plan carries no valid history fingerprint")
	}
	// The check the policy asks for is the check the plan bound. A plan
	// without a shadow under a policy that names one would run unchecked, and
	// one with a shadow under a policy that names none has no Secret to read.
	switch checked := migration.Spec.Policy.DriftCheck != nil; {
	case checked && !sha256Pattern.MatchString(plan.Spec.ShadowIdentityDigest):
		return errors.New("the policy asks for a drift check and the migration apply plan binds no shadow database")
	case !checked && plan.Spec.ShadowIdentityDigest != "":
		return errors.New("the migration apply plan binds a shadow database the policy no longer names")
	}
	return nil
}

func validateMigration(migration *operatorv1alpha1.PtahMigration) error {
	if migration == nil {
		return errors.New("migration is required")
	}
	if migration.Name == "" || migration.Namespace == "" || migration.UID == "" {
		return errors.New("migration name, namespace and UID are required")
	}
	if migration.Status.ExecutionBinding == nil {
		return errors.New("migration has no durable execution binding")
	}
	if !executionBindingIDPattern.MatchString(migration.Status.ExecutionBinding.Epoch) {
		return errors.New("migration execution binding epoch is invalid")
	}
	if migration.Spec.Artifact.ConfigMap != nil || migration.Spec.Artifact.Git != nil || migration.Spec.Artifact.HTTPS != nil ||
		migration.Spec.Artifact.S3 != nil {
		return nil
	}
	return validateRequestedReference(migration.Spec.Artifact.OCIRef)
}

func validateMigrationOperation(operation operatorv1alpha1.MigrationOperationStatus) error {
	if !mutationlifecycle.MigrationOperation(operation.Type).Known {
		return fmt.Errorf("unsupported migration operation %q", operation.Type)
	}
	if !sha256Pattern.MatchString(operation.ID) {
		return errors.New("migration operation ID must be a lowercase SHA-256 digest")
	}
	if !sha256Pattern.MatchString(operation.InputFingerprint) {
		return errors.New("migration operation input fingerprint must be a lowercase SHA-256 digest")
	}
	if operation.Attempt < 1 {
		return errors.New("migration operation attempt must be positive")
	}
	if !executionBindingIDPattern.MatchString(operation.ExecutionBindingID) {
		return errors.New("migration operation execution binding ID is invalid")
	}
	if migrationReadsArtifactBytes(operation.Type) {
		if operation.Source == nil {
			return errors.New("migration operation reading the artifact carries no source binding")
		}
		if err := validateArtifactAccessBinding(*operation.Source); err != nil {
			return err
		}
		if operation.Source.Snapshot != nil && operation.Source.Snapshot.SchemaFile != "" {
			return errors.New("a migration snapshot binding names no schema file")
		}
	}
	return nil
}
