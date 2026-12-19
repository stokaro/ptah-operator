package workload

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/runner"
)

var updateGoldenJobs = flag.Bool("update", false, "rewrite testdata/jobs from what the builders produce now")

const goldenJobDirectory = "testdata/jobs"

// releasedGitFetchVolumes are the sizes every release up to 0.2.20 gave a Git
// fetch's volumes, before they were sized from what the pull admits.
var releasedGitFetchVolumes = map[string]string{sourceVolumeName: "64Mi", fetchWorkVolumeName: "64Mi"}

type goldenJobCase struct {
	name  string
	build func() (*batchv1.Job, error)
	// unreleased is a case no release before file delivery could build: its
	// source did not exist then, so no Job of it can be running when the
	// manager is upgraded, and testdata/jobs-v0.2.10 holds none.
	unreleased bool
	// rebuildAdds names the variables this release adds to the Job a
	// released builder wrote for the same inputs. The rebuild of such a Job
	// never matches it, so a manager upgraded under one cannot confirm it:
	// a dispatched Apply settles as outcome unknown and a read-only Job runs
	// again. TestCarryCredentialDeliveryRebuildsEveryReleasedJob holds the
	// difference to exactly these variables.
	rebuildAdds []string
	// rebuildResizes names the memory-backed volumes whose size limit this
	// release changed from the one a released builder wrote, with that size.
	// Such a Job is one a manager upgraded under it cannot confirm, as
	// rebuildAdds says, and TestCarryCredentialDeliveryRebuildsEveryReleasedJob
	// holds the difference to exactly these sizes.
	rebuildResizes map[string]string
	// ptahVersion is the Ptah version the case builds for when it is not the
	// fixtures' v0.3.0. Only the version-dependent arguments
	// (migrationPullArguments) and the binding the Job names depend on it.
	ptahVersion string
}

// The operation Job is read by more than the kubelet. The controller-write
// guard rebuilds it and compares, the pod-intent webhook digests its Pod
// template into the admission snapshot, and the typed Job policy in the chart
// matches its shape. A change to one byte of it is a change to each of them,
// so a representative set is pinned here whole, and such a change arrives as a
// diff a reviewer reads rather than as a Pod that stops being admitted.
//
// The set covers both families, every operation type, each registry auth mode,
// the CA snapshot with and without credentials, plain HTTP, the development
// database and the plan fence, the Apply window and termination grace, the
// admission snapshot, every scheduling knob spec.execution offers, set and
// left unset, a Git source by https:// and by ssh://, and an HTTPS source as
// a file and as an archive, each resolved in the operation container and
// fetched before it, a Git and an HTTPS source fetched with a credential on
// the system roots, and a registry credential on the system roots, resolved,
// verified and fetched behind the authority guard.
//
// After an intended change, rewrite the files and review their diff:
//
//	go test ./internal/workload -run TestOperationJobsMatchTheirGoldenFiles -update
func TestOperationJobsMatchTheirGoldenFiles(t *testing.T) {
	t.Parallel()

	cases := goldenJobCases()
	if *updateGoldenJobs {
		if err := os.MkdirAll(goldenJobDirectory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			job, err := test.build()
			if err != nil {
				t.Fatalf("build: %v", err)
			}
			got, err := json.MarshalIndent(job, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, '\n')
			path := filepath.Join(goldenJobDirectory, test.name+".json")
			if *updateGoldenJobs {
				if err := os.WriteFile(path, got, 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read the golden Job: %v", err)
			}
			if !bytes.Equal(got, want) {
				line, wantLine, gotLine := firstDifferentLine(want, got)
				t.Fatalf("%s differs from what the builder produces, first at line %d:\n want: %s\n  got: %s\n"+
					"If the change is intended, rerun with -update and review the diff.", path, line, wantLine, gotLine)
			}
		})
	}

	// A golden file no case produces is a contract nothing checks any longer,
	// and an empty directory would let every row above fail to exist unnoticed.
	t.Run("every golden file has a case", func(t *testing.T) {
		if *updateGoldenJobs {
			t.Skip("the files are being rewritten")
		}
		entries, err := os.ReadDir(goldenJobDirectory)
		if err != nil {
			t.Fatal(err)
		}
		var files []string
		for _, entry := range entries {
			files = append(files, strings.TrimSuffix(entry.Name(), ".json"))
		}
		var names []string
		for _, test := range cases {
			names = append(names, test.name)
		}
		slices.Sort(files)
		slices.Sort(names)
		if len(names) == 0 || !slices.Equal(files, names) {
			t.Fatalf("%s holds %q, want exactly the cases %q", goldenJobDirectory, files, names)
		}
	})
}

// TestOnlyAReadOnlyJobIsCreatedWithItsCleanupTTL reads every Job the golden set
// builds, which covers every operation type of both families. A read-only Job
// carries CleanupTTLSeconds from the moment it is created, so it is collected
// once it finishes whichever claim lets go of it. An Apply carries none: the
// manager chooses its TTL once it has read what the run reported.
func TestOnlyAReadOnlyJobIsCreatedWithItsCleanupTTL(t *testing.T) {
	t.Parallel()

	seen := map[string]bool{}
	for _, test := range goldenJobCases() {
		job, err := test.build()
		if err != nil {
			t.Fatalf("%s: %v", test.name, err)
		}
		operation := job.Labels[LabelOperation]
		seen[job.Labels[LabelComponent]+"/"+operation] = true
		ttl := job.Spec.TTLSecondsAfterFinished
		if operation == "apply" {
			if ttl != nil {
				t.Errorf("%s: an Apply Job is created with ttlSecondsAfterFinished %d, want none", test.name, *ttl)
			}
			continue
		}
		if ttl == nil || *ttl != 300 {
			t.Errorf("%s: a %s Job is created with ttlSecondsAfterFinished %v, want 300", test.name, operation, ttl)
		}
	}
	// Every operation type of both families, so a type the set stops building
	// fails here rather than leaving the rule unread for it.
	for _, want := range []string{
		"schema-operation/resolve", "schema-operation/verify", "schema-operation/observe",
		"schema-operation/plan", "schema-operation/apply",
		"migration-operation/resolve", "migration-operation/verify", "migration-operation/history",
		"migration-operation/apply",
	} {
		if !seen[want] {
			t.Errorf("the golden set builds no %s Job", want)
		}
	}
}

func goldenJobCases() []goldenJobCase {
	builder := builderFixture()
	return []goldenJobCase{
		{
			name: "schema-resolve",
			build: func() (*batchv1.Job, error) {
				return builder.Build(schemaFixture(), operationFixture(operatorv1alpha1.OperationResolve), nil)
			},
		},
		{
			name: "schema-resolve-docker-config-plain-http",
			build: func() (*batchv1.Job, error) {
				schema := sourceContractSchemaFixture(operatorv1alpha1.RegistryAuthDockerConfigJSON)
				schema.Spec.Desired.RegistryAuthFrom.DockerConfigJSONKey = "config"
				return builder.Build(schema, operationFixture(operatorv1alpha1.OperationResolve), nil)
			},
		},
		{
			name: "schema-resolve-anonymous-unset-execution",
			build: func() (*batchv1.Job, error) {
				schema := schemaFixture()
				schema.Spec.Desired.RegistryAuthFrom = nil
				schema.Spec.Desired.Transport = operatorv1alpha1.OCITransportSpec{}
				schema.Spec.Execution = operatorv1alpha1.ExecutionSpec{}
				return builder.Build(schema, operationFixture(operatorv1alpha1.OperationResolve), nil)
			},
		},
		{
			name: "schema-verify-admitted",
			build: func() (*batchv1.Job, error) {
				operation := operationFixture(operatorv1alpha1.OperationVerify)
				operation.AdmissionSnapshot = goldenAdmissionSnapshot()
				return builder.Build(schemaFixture(), operation, nil)
			},
		},
		{
			name: "schema-observe",
			build: func() (*batchv1.Job, error) {
				return builder.Build(schemaFixture(), operationFixture(operatorv1alpha1.OperationObserve), nil)
			},
		},
		{
			// The declared metadata of #447: a mesh opt-out and a label a
			// policy engine selects on, under the operator's own.
			name: "schema-observe-pod-metadata",
			build: func() (*batchv1.Job, error) {
				schema := schemaFixture()
				schema.Spec.Execution.PodMetadata = declaredMetadataFixture()
				return builder.Build(schema, operationFixture(operatorv1alpha1.OperationObserve), nil)
			},
		},
		{
			name: "schema-observe-anonymous-ca-unset-policy",
			build: func() (*batchv1.Job, error) {
				schema := schemaFixture()
				schema.Spec.Desired.RegistryAuthFrom = nil
				operation := operationFixture(operatorv1alpha1.OperationObserve)
				operation.Source.RegistryAuthFrom = nil
				operation.ObservationSeverity = ""
				operation.ObservationConnectTimeout = metav1.Duration{}
				operation.ObservationLockTimeout = metav1.Duration{}
				return builder.Build(schema, operation, nil)
			},
		},
		{
			name: "schema-plan-dev-fence-scheduling",
			build: func() (*batchv1.Job, error) {
				schema := schemaFixture()
				setGoldenScheduling(&schema.Spec.Execution)
				operation := operationFixture(operatorv1alpha1.OperationPlan)
				operation.ObservationProtectedTables = []string{"public.orders", "audit.log"}
				return builder.Build(schema, operation, nil)
			},
		},
		{
			name: "schema-plan-docker-config-plain-http",
			build: func() (*batchv1.Job, error) {
				schema := sourceContractSchemaFixture(operatorv1alpha1.RegistryAuthDockerConfigJSON)
				operation := operationFixture(operatorv1alpha1.OperationPlan)
				operation.Source = &operatorv1alpha1.SourceAccessBinding{
					ResolvedReference: schema.Status.Source.ResolvedReference,
					Digest:            schema.Status.Source.Digest,
					RegistryAuthFrom:  schema.Spec.Desired.RegistryAuthFrom.DeepCopy(),
					Transport:         *schema.Spec.Desired.Transport.DeepCopy(),
				}
				operation.ObservationDev = nil
				operation.ObservationExclude = nil
				return builder.Build(schema, operation, nil)
			},
		},
		{
			// A released builder named nobody to Ptah; this release names the
			// approver status.plan copied from the approval, and the origin of
			// that name. The upgrade from 0.2.12 moves the executor, which
			// retires such a claim anyway.
			name: "schema-apply-admitted-scheduling",
			build: func() (*batchv1.Job, error) {
				schema := schemaFixture()
				setGoldenScheduling(&schema.Spec.Execution)
				plan := planFixture(schema, builder)
				schema.Status.Plan.Approval.Approver = operatorv1alpha1.ApprovalIdentity{Username: "oidc:José García"}
				operation := operationFixture(operatorv1alpha1.OperationApply)
				operation.AdmissionSnapshot = goldenAdmissionSnapshot()
				dispatchNotAfter := metav1.NewTime(operation.StartedAt.Add(300 * time.Second))
				executionNotAfter := metav1.NewTime(operation.StartedAt.Add(540 * time.Second))
				operation.DispatchNotAfter = &dispatchNotAfter
				operation.ExecutionNotAfter = &executionNotAfter
				operation.TerminationGracePeriodSeconds = 45
				return builder.Build(schema, operation, plan)
			},
			rebuildAdds: []string{EnvActor, EnvActorOrigin},
		},
		{
			// A registry credential on the system roots. A released builder
			// wrote no CA grant here; this release carries the owner's pin to
			// the runner whether or not a CA is selected, so do the Verify and
			// History cases below. The upgrade from 0.2.11 moves the executor,
			// which retires such a claim anyway.
			name: "migration-resolve",
			build: func() (*batchv1.Job, error) {
				return builder.BuildMigration(migrationFixture(), migrationOperationFixture(operatorv1alpha1.MigrationOperationResolve), nil)
			},
			rebuildAdds: []string{runner.EnvOCICASHA256Grant},
		},
		{
			name: "migration-resolve-docker-config-ca",
			build: func() (*batchv1.Job, error) {
				migration := migrationFixture()
				migration.Spec.Artifact.RegistryAuthFrom = &operatorv1alpha1.RegistryAuthSource{
					Name: "registry-docker", Mode: operatorv1alpha1.RegistryAuthDockerConfigJSON,
				}
				migration.Spec.Artifact.Transport.CAFrom = goldenRegistryCA()
				return builder.BuildMigration(migration, migrationOperationFixture(operatorv1alpha1.MigrationOperationResolve), nil)
			},
		},
		{
			name: "migration-verify-admitted",
			build: func() (*batchv1.Job, error) {
				operation := migrationOperationFixture(operatorv1alpha1.MigrationOperationVerify)
				operation.AdmissionSnapshot = goldenAdmissionSnapshot()
				return builder.BuildMigration(migrationFixture(), operation, nil)
			},
			rebuildAdds: []string{runner.EnvOCICASHA256Grant},
		},
		{
			name: "migration-history",
			build: func() (*batchv1.Job, error) {
				return builder.BuildMigration(migrationFixture(), migrationOperationFixture(operatorv1alpha1.MigrationOperationHistory), nil)
			},
			rebuildAdds: []string{runner.EnvOCICASHA256Grant},
		},
		{
			name: "migration-history-pod-metadata",
			build: func() (*batchv1.Job, error) {
				migration := migrationFixture()
				migration.Spec.Execution.PodMetadata = declaredMetadataFixture()
				return builder.BuildMigration(migration, migrationOperationFixture(operatorv1alpha1.MigrationOperationHistory), nil)
			},
			rebuildAdds: []string{runner.EnvOCICASHA256Grant},
		},
		{
			name: "migration-history-anonymous-ca-unset-execution",
			build: func() (*batchv1.Job, error) {
				migration := migrationFixture()
				migration.Spec.Artifact.RegistryAuthFrom = nil
				migration.Spec.Execution = operatorv1alpha1.ExecutionSpec{}
				migration.Spec.Policy.LockTimeout = metav1.Duration{}
				operation := migrationOperationFixture(operatorv1alpha1.MigrationOperationHistory)
				operation.Source.RegistryAuthFrom = nil
				operation.Source.Transport.CAFrom = goldenRegistryCA()
				return builder.BuildMigration(migration, operation, nil)
			},
		},
		{
			name: "migration-apply-admitted-scheduling",
			build: func() (*batchv1.Job, error) {
				migration := migrationFixture()
				setGoldenScheduling(&migration.Spec.Execution)
				migration.Spec.Policy.TransactionMode = "file"
				operation := migrationOperationFixture(operatorv1alpha1.MigrationOperationApply)
				operation.AdmissionSnapshot = goldenAdmissionSnapshot()
				operation.Source.RegistryAuthFrom = &operatorv1alpha1.RegistryAuthSource{
					Name: "registry-docker", Mode: operatorv1alpha1.RegistryAuthDockerConfigJSON,
				}
				operation.Source.Transport.CAFrom = goldenRegistryCA()
				return builder.BuildMigration(migration, operation, migrationPlanFixture())
			},
		},
		{
			// A manager configured with Ptah v0.34.0 passes --skip-validation
			// to the pull of an Apply it dispatches.
			name: "migration-apply-ptah-v0.34.0",
			build: func() (*batchv1.Job, error) {
				builder, migration := migrationUnderPtah("v0.34.0", 'c')
				return builder.BuildMigration(migration, migrationOperationFixture(operatorv1alpha1.MigrationOperationApply), migrationPlanFixture())
			},
			ptahVersion: "v0.34.0",
		},
		{
			// The same manager rebuilds the Apply a predecessor configured with
			// v0.33.1 dispatched, under the binding the claim recorded, as the
			// Job that predecessor built: the executor and the version are the
			// recorded ones, and the pull passes nothing v0.33.1 lacks.
			name: "migration-apply-ptah-v0.33.1-binding",
			build: func() (*batchv1.Job, error) {
				builder, _ := migrationUnderPtah("v0.34.0", 'c')
				_, migration := migrationUnderPtah("v0.33.1", 'b')
				return builder.BuildMigrationUnderBinding(migration.Status.ExecutionBinding, migration,
					migrationOperationFixture(operatorv1alpha1.MigrationOperationApply), migrationPlanFixture())
			},
			ptahVersion: "v0.33.1",
		},
		{
			// A drift check mounts its shadow on the history read, which
			// reports its identity, and on the Apply, which is bound to it.
			name: "migration-history-drift-check",
			build: func() (*batchv1.Job, error) {
				migration := migrationFixture()
				migration.Spec.Policy.DriftCheck = goldenDriftCheck()
				return builder.BuildMigration(migration, migrationOperationFixture(operatorv1alpha1.MigrationOperationHistory), nil)
			},
			unreleased: true,
		},
		{
			name: "migration-apply-drift-check",
			build: func() (*batchv1.Job, error) {
				migration := migrationFixture()
				migration.Spec.Policy.DriftCheck = goldenDriftCheck()
				plan := migrationPlanFixture()
				plan.Spec.ShadowIdentityDigest = "sha256:" + strings.Repeat("5", 64)
				return builder.BuildMigration(migration, migrationOperationFixture(operatorv1alpha1.MigrationOperationApply), plan)
			},
			unreleased: true,
		},
		{
			// A history read asked to check for the reviewer carries the
			// instant the check has to be over by, and what it leaves out.
			name: "migration-history-drift-advice",
			build: func() (*batchv1.Job, error) {
				migration := migrationFixture()
				migration.Spec.Policy.DriftCheck = goldenDriftCheck()
				migration.Spec.Policy.DriftCheck.Exclude = []string{"reporting.*", "public.job_queue"}
				operation := migrationOperationFixture(operatorv1alpha1.MigrationOperationHistory)
				operation.DriftAdvice = true
				return builder.BuildMigration(migration, operation, nil)
			},
			unreleased: true,
		},
		{
			// What the check leaves out reaches the Apply that checks, as a set.
			name: "migration-apply-drift-check-exclude",
			build: func() (*batchv1.Job, error) {
				migration := migrationFixture()
				migration.Spec.Policy.DriftCheck = goldenDriftCheck()
				migration.Spec.Policy.DriftCheck.Exclude = []string{"reporting.*", "legacy,archive", "public.job_queue"}
				plan := migrationPlanFixture()
				plan.Spec.ShadowIdentityDigest = "sha256:" + strings.Repeat("5", 64)
				return builder.BuildMigration(migration, migrationOperationFixture(operatorv1alpha1.MigrationOperationApply), plan)
			},
			unreleased: true,
		},
		{
			name: "schema-resolve-git-https",
			build: func() (*batchv1.Job, error) {
				return builder.Build(gitSchemaFixture(gitHTTPSSpec("db/schema.hcl")), operationFixture(operatorv1alpha1.OperationResolve), nil)
			},
		},
		{
			name: "schema-plan-git-https",
			build: func() (*batchv1.Job, error) {
				spec := gitHTTPSSpec("db/schema.hcl")
				operation := operationFixture(operatorv1alpha1.OperationPlan)
				operation.Source = &operatorv1alpha1.SourceAccessBinding{Git: gitBindingOf(spec)}
				return builder.Build(gitSchemaFixture(spec), operation, nil)
			},
			rebuildResizes: releasedGitFetchVolumes,
		},
		{
			// A credential on the system roots. A released builder wrote no CA
			// grant here; this release carries the owner's pin to the runner
			// whether or not a CA is selected. The upgrade from 0.2.11 moves
			// the executor, which retires such a claim anyway.
			name: "schema-plan-git-https-token",
			build: func() (*batchv1.Job, error) {
				spec := gitHTTPSSpec("db/schema.hcl")
				spec.Transport = operatorv1alpha1.GitTransportSpec{}
				operation := operationFixture(operatorv1alpha1.OperationPlan)
				operation.Source = &operatorv1alpha1.SourceAccessBinding{Git: gitBindingOf(spec)}
				return builder.Build(gitSchemaFixture(spec), operation, nil)
			},
			rebuildAdds:    []string{runner.EnvGitCASHA256Grant},
			rebuildResizes: releasedGitFetchVolumes,
		},
		{
			name: "migration-resolve-git-ssh",
			build: func() (*batchv1.Job, error) {
				migration := migrationFixture()
				migration.Spec.Artifact = operatorv1alpha1.SourceSpec{Git: gitSSHSpec("db/migrations")}
				return builder.BuildMigration(migration, migrationOperationFixture(operatorv1alpha1.MigrationOperationResolve), nil)
			},
		},
		{
			name: "migration-apply-git-ssh",
			build: func() (*batchv1.Job, error) {
				spec := gitSSHSpec("db/migrations")
				migration := migrationFixture()
				migration.Spec.Artifact = operatorv1alpha1.SourceSpec{Git: spec}
				migration.Status.Artifact = &operatorv1alpha1.SourceAccessBinding{Git: gitBindingOf(spec)}
				operation := migrationOperationFixture(operatorv1alpha1.MigrationOperationApply)
				operation.Source = &operatorv1alpha1.SourceAccessBinding{Git: gitBindingOf(spec)}
				return builder.BuildMigration(migration, operation, migrationPlanFixture())
			},
			rebuildResizes: releasedGitFetchVolumes,
		},
		{
			name:       "schema-resolve-https-file",
			unreleased: true,
			build: func() (*batchv1.Job, error) {
				return builder.Build(httpsSchemaFixture(httpsFileSpec()), operationFixture(operatorv1alpha1.OperationResolve), nil)
			},
		},
		{
			name:       "schema-plan-https-file",
			unreleased: true,
			build: func() (*batchv1.Job, error) {
				spec := httpsFileSpec()
				operation := operationFixture(operatorv1alpha1.OperationPlan)
				operation.Source = &operatorv1alpha1.SourceAccessBinding{HTTPS: httpsBindingOf(spec)}
				return builder.Build(httpsSchemaFixture(spec), operation, nil)
			},
		},
		{
			name:       "migration-resolve-https-archive",
			unreleased: true,
			build: func() (*batchv1.Job, error) {
				migration := migrationFixture()
				migration.Spec.Artifact = operatorv1alpha1.SourceSpec{HTTPS: httpsArchiveSpec()}
				return builder.BuildMigration(migration, migrationOperationFixture(operatorv1alpha1.MigrationOperationResolve), nil)
			},
		},
		{
			// A credential on the system roots: the owner's CA pin, if the
			// Secret holds one, still reaches the fetch.
			name:       "migration-apply-https-archive-token",
			unreleased: true,
			build: func() (*batchv1.Job, error) {
				spec := httpsArchiveSpec()
				spec.AuthFrom = &operatorv1alpha1.HTTPSAuthSource{Name: "files-token"}
				migration := migrationFixture()
				migration.Spec.Artifact = operatorv1alpha1.SourceSpec{HTTPS: spec}
				migration.Status.Artifact = &operatorv1alpha1.SourceAccessBinding{HTTPS: httpsBindingOf(spec)}
				operation := migrationOperationFixture(operatorv1alpha1.MigrationOperationApply)
				operation.Source = &operatorv1alpha1.SourceAccessBinding{HTTPS: httpsBindingOf(spec)}
				return builder.BuildMigration(migration, operation, migrationPlanFixture())
			},
		},
		{
			name:       "migration-apply-https-archive",
			unreleased: true,
			build: func() (*batchv1.Job, error) {
				spec := httpsArchiveSpec()
				migration := migrationFixture()
				migration.Spec.Artifact = operatorv1alpha1.SourceSpec{HTTPS: spec}
				migration.Status.Artifact = &operatorv1alpha1.SourceAccessBinding{HTTPS: httpsBindingOf(spec)}
				operation := migrationOperationFixture(operatorv1alpha1.MigrationOperationApply)
				operation.Source = &operatorv1alpha1.SourceAccessBinding{HTTPS: httpsBindingOf(spec)}
				return builder.BuildMigration(migration, operation, migrationPlanFixture())
			},
		},
		{
			name:       "schema-resolve-s3-file",
			unreleased: true,
			build: func() (*batchv1.Job, error) {
				return builder.Build(s3SchemaFixture(s3FileSpec()), operationFixture(operatorv1alpha1.OperationResolve), nil)
			},
		},
		{
			name:       "schema-plan-s3-file",
			unreleased: true,
			build: func() (*batchv1.Job, error) {
				spec := s3FileSpec()
				operation := operationFixture(operatorv1alpha1.OperationPlan)
				operation.Source = &operatorv1alpha1.SourceAccessBinding{S3: s3BindingOf(spec)}
				return builder.Build(s3SchemaFixture(spec), operation, nil)
			},
		},
		{
			name:       "migration-resolve-s3-archive",
			unreleased: true,
			build: func() (*batchv1.Job, error) {
				migration := migrationFixture()
				migration.Spec.Artifact = operatorv1alpha1.SourceSpec{S3: s3ArchiveSpec()}
				return builder.BuildMigration(migration, migrationOperationFixture(operatorv1alpha1.MigrationOperationResolve), nil)
			},
		},
		{
			// A key pair on the system roots: the owner's CA pin, if the
			// Secret holds one, still reaches the fetch.
			name:       "migration-apply-s3-archive-keys",
			unreleased: true,
			build: func() (*batchv1.Job, error) {
				spec := s3ArchiveSpec()
				spec.AuthFrom = &operatorv1alpha1.S3AuthSource{Name: "releases-keys"}
				migration := migrationFixture()
				migration.Spec.Artifact = operatorv1alpha1.SourceSpec{S3: spec}
				migration.Status.Artifact = &operatorv1alpha1.SourceAccessBinding{S3: s3BindingOf(spec)}
				operation := migrationOperationFixture(operatorv1alpha1.MigrationOperationApply)
				operation.Source = &operatorv1alpha1.SourceAccessBinding{S3: s3BindingOf(spec)}
				return builder.BuildMigration(migration, operation, migrationPlanFixture())
			},
		},
	}
}

func goldenAdmissionSnapshot() *operatorv1alpha1.PodAdmissionSnapshot {
	return &operatorv1alpha1.PodAdmissionSnapshot{Digest: digest('8'), TemplateDigest: digest('9')}
}

func goldenRegistryCA() *corev1.ConfigMapKeySelector {
	return &corev1.ConfigMapKeySelector{
		LocalObjectReference: corev1.LocalObjectReference{Name: "registry-ca"},
		Key:                  "ca.pem",
	}
}

// setGoldenScheduling sets every scheduling and resource field spec.execution
// offers, so the rows that use it prove each one reaches the Pod.
func setGoldenScheduling(execution *operatorv1alpha1.ExecutionSpec) {
	runtimeClass := "gvisor"
	tolerationSeconds := int64(120)
	execution.Resources = corev1.ResourceRequirements{
		Requests: corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse("250m"),
			corev1.ResourceMemory: resource.MustParse("256Mi"),
		},
		Limits: corev1.ResourceList{
			corev1.ResourceMemory: resource.MustParse("512Mi"),
		},
	}
	execution.NodeSelector = map[string]string{"workload": "database", "zone": "eu-west-1a"}
	execution.Tolerations = []corev1.Toleration{
		{Key: "dedicated", Operator: corev1.TolerationOpEqual, Value: "database", Effect: corev1.TaintEffectNoSchedule},
		{Key: "node.kubernetes.io/unreachable", Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoExecute, TolerationSeconds: &tolerationSeconds},
	}
	execution.Affinity = &corev1.Affinity{
		NodeAffinity: &corev1.NodeAffinity{
			RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{
				NodeSelectorTerms: []corev1.NodeSelectorTerm{{
					MatchExpressions: []corev1.NodeSelectorRequirement{{
						Key: "kubernetes.io/arch", Operator: corev1.NodeSelectorOpIn, Values: []string{"amd64", "arm64"},
					}},
				}},
			},
		},
		PodAntiAffinity: &corev1.PodAntiAffinity{
			PreferredDuringSchedulingIgnoredDuringExecution: []corev1.WeightedPodAffinityTerm{{
				Weight: 50,
				PodAffinityTerm: corev1.PodAffinityTerm{
					TopologyKey: "kubernetes.io/hostname",
					LabelSelector: &metav1.LabelSelector{
						MatchLabels: map[string]string{LabelManagedBy: "ptah-operator"},
					},
				},
			}},
		},
	}
	execution.RuntimeClassName = &runtimeClass
	execution.PriorityClassName = "database-maintenance"
	execution.ImagePullSecrets = []corev1.LocalObjectReference{{Name: "image-pull"}, {Name: "mirror-pull"}}
}

func firstDifferentLine(want, got []byte) (int, string, string) {
	wantLines := strings.Split(string(want), "\n")
	gotLines := strings.Split(string(got), "\n")
	for index := 0; index < max(len(wantLines), len(gotLines)); index++ {
		var wantLine, gotLine string
		if index < len(wantLines) {
			wantLine = wantLines[index]
		}
		if index < len(gotLines) {
			gotLine = gotLines[index]
		}
		if wantLine != gotLine {
			return index + 1, wantLine, gotLine
		}
	}
	return 0, "", ""
}

// goldenDriftCheck is a drift check whose shadow is a Secret of its own.
func goldenDriftCheck() *operatorv1alpha1.MigrationDriftCheck {
	return &operatorv1alpha1.MigrationDriftCheck{Shadow: operatorv1alpha1.DatabaseTargetRef{URLFrom: &corev1.SecretKeySelector{
		LocalObjectReference: corev1.LocalObjectReference{Name: "ledger-shadow"}, Key: "url",
	}}}
}
