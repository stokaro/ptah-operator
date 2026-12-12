package controller

import (
	"context"
	"fmt"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/coordination"
	"github.com/stokaro/ptah-operator/internal/fingerprint"
	"github.com/stokaro/ptah-operator/internal/resultdelivery"
	"github.com/stokaro/ptah-operator/internal/resultdelivery/resulttest"
	"github.com/stokaro/ptah-operator/internal/resultstore"
	"github.com/stokaro/ptah-operator/internal/runner"
)

// engineSpellings are spellings of spec.target.engine the realm digest folds
// to a family, each with the name status gives that family, and spellings it
// folds to none. Until #1266 only PostgreSQL and MySQL ran, and every other
// spelling here stopped Blocked with UnsupportedEngine while the census
// counted it.
var engineSpellings = []struct {
	engine operatorv1alpha1.DatabaseEngine
	family operatorv1alpha1.DatabaseEngine
}{
	{"postgres", operatorv1alpha1.DatabaseEnginePostgreSQL},
	{"postgresql", operatorv1alpha1.DatabaseEnginePostgreSQL},
	{"pgx", operatorv1alpha1.DatabaseEnginePostgreSQL},
	{"POSTGRES", operatorv1alpha1.DatabaseEnginePostgreSQL},
	{"mysql", operatorv1alpha1.DatabaseEngineMySQL},
	{"mariadb", operatorv1alpha1.DatabaseEngineMySQL},
	{"MariaDB", operatorv1alpha1.DatabaseEngineMySQL},
	{"oracle", ""},
	{"cockroachdb", ""},
}

// A schema spelled as a family runs: the engine is supported, the condition
// names the family, and the next pass claims Resolve. One spelled as no family
// still stops Blocked with UnsupportedEngine and claims nothing.
func TestASchemaSpelledAsAFamilyRuns(t *testing.T) {
	t.Parallel()
	for _, spelling := range engineSpellings {
		t.Run(string(spelling.engine), func(t *testing.T) {
			t.Parallel()
			schema := schemaFixture()
			schema.Spec.Target.Engine = spelling.engine
			schema.Status.Conditions = nil
			reconciler, api := fakeReconciler(t, staticLogs{}, schema)
			request := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(schema)}

			actual := &operatorv1alpha1.PtahSchema{}
			for pass := 0; pass < 3; pass++ {
				if _, err := reconciler.Reconcile(context.Background(), request); err != nil {
					t.Fatalf("pass %d: %v", pass, err)
				}
				if err := api.Get(context.Background(), request.NamespacedName, actual); err != nil {
					t.Fatal(err)
				}
				if actual.Status.ActiveOperation != nil {
					break
				}
			}
			supported := findCondition(actual.Status.Conditions, operatorv1alpha1.ConditionEngineSupported)
			if spelling.family == "" {
				if actual.Status.Phase != operatorv1alpha1.PhaseBlocked || actual.Status.ActiveOperation != nil ||
					supported == nil || supported.Status != metav1.ConditionFalse ||
					supported.Reason != string(operatorv1alpha1.ReasonUnsupportedEngine) {
					t.Fatalf("engine %q: phase %q, operation %#v, EngineSupported %#v; want Blocked UnsupportedEngine with no claim",
						spelling.engine, actual.Status.Phase, actual.Status.ActiveOperation, supported)
				}
				assertNoSchemaWork(t, api, actual)
				return
			}
			want := `Database engine "` + string(spelling.family) + `" is supported`
			if supported == nil || supported.Status != metav1.ConditionTrue ||
				supported.Reason != string(operatorv1alpha1.ReasonSupportedEngine) || supported.Message != want {
				t.Fatalf("engine %q: EngineSupported = %#v, want True SupportedEngine %q", spelling.engine, supported, want)
			}
			if actual.Status.Phase == operatorv1alpha1.PhaseBlocked || actual.Status.ActiveOperation == nil ||
				actual.Status.ActiveOperation.Type != operatorv1alpha1.OperationResolve {
				t.Fatalf("engine %q: phase %q, operation %#v; want Resolve claimed", spelling.engine,
					actual.Status.Phase, actual.Status.ActiveOperation)
			}
		})
	}
}

// The migration gate reads the same table: a migration spelled as a family
// claims its first operation, and one spelled as no family stops Blocked.
func TestAMigrationSpelledAsAFamilyRuns(t *testing.T) {
	t.Parallel()
	for _, spelling := range engineSpellings {
		t.Run(string(spelling.engine), func(t *testing.T) {
			t.Parallel()
			migration := migrationFixture()
			migration.Spec.Target.Engine = spelling.engine
			migration.Status.ExecutionBinding = migrationExecutionBinding()
			reconciler, api := fakeMigrationReconciler(t, staticLogs{}, migration)

			if _, err := reconciler.Reconcile(context.Background(), migrationRequest(migration)); err != nil {
				t.Fatalf("Reconcile() error = %v", err)
			}
			actual := readMigration(t, api, migration)
			ready := findCondition(actual.Status.Conditions, operatorv1alpha1.ConditionMigrationReady)
			if spelling.family == "" {
				if actual.Status.Phase != operatorv1alpha1.MigrationPhaseBlocked || actual.Status.ActiveOperation != nil ||
					ready == nil || ready.Reason != string(operatorv1alpha1.ReasonUnsupportedEngine) {
					t.Fatalf("engine %q: phase %q, operation %#v, Ready %#v; want Blocked UnsupportedEngine with no claim",
						spelling.engine, actual.Status.Phase, actual.Status.ActiveOperation, ready)
				}
				return
			}
			if actual.Status.Phase == operatorv1alpha1.MigrationPhaseBlocked || actual.Status.ActiveOperation == nil ||
				ready != nil && ready.Reason == string(operatorv1alpha1.ReasonUnsupportedEngine) {
				t.Fatalf("engine %q: phase %q, operation %#v, Ready %#v; want an operation claimed",
					spelling.engine, actual.Status.Phase, actual.Status.ActiveOperation, ready)
			}
		})
	}
}

// An Observe holds the dialect Ptah reports to the family of the engine, and
// status reports the family whatever the spelling: a target spelled mariadb
// reads a MySQL server, and one spelled pgx a PostgreSQL one. A report of the
// other family is retried and records nothing.
func TestObserveHoldsTheDialectToTheEngineFamily(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		engine   operatorv1alpha1.DatabaseEngine
		dialect  string
		recorded operatorv1alpha1.DatabaseEngine
	}{
		{engine: "pgx", dialect: "postgres", recorded: operatorv1alpha1.DatabaseEnginePostgreSQL},
		{engine: "postgres", dialect: "postgresql", recorded: operatorv1alpha1.DatabaseEnginePostgreSQL},
		{engine: "mariadb", dialect: "mysql", recorded: operatorv1alpha1.DatabaseEngineMySQL},
		{engine: "mariadb", dialect: "mariadb", recorded: operatorv1alpha1.DatabaseEngineMySQL},
		{engine: operatorv1alpha1.DatabaseEnginePostgreSQL, dialect: "postgres", recorded: operatorv1alpha1.DatabaseEnginePostgreSQL},
		{engine: "pgx", dialect: "mysql"},
		{engine: "mariadb", dialect: "postgres"},
	} {
		t.Run(string(row.engine)+" reading "+row.dialect, func(t *testing.T) {
			t.Parallel()
			schema := schemaFixture()
			schema.Spec.Target.Engine = row.engine
			schema.Finalizers = []string{activeOperationFinalizer}
			schema.Status.Phase = operatorv1alpha1.PhaseObserving
			schema.Status.ActiveOperation = &operatorv1alpha1.ActiveOperationStatus{
				Type: operatorv1alpha1.OperationObserve, ID: "observe-family",
				JobName: "observe-family-job", JobUID: "job-uid", StartedAt: metav1.Now(), Attempt: 1,
			}
			bindActiveInput(t, schema)
			realm, err := coordination.Digest(schema.Namespace, schema.Spec.Target)
			if err != nil {
				t.Fatal(err)
			}
			reconciler, api := fakeReconciler(t, staticLogs{}, schema)

			if _, err := reconciler.consumeResult(context.Background(), schema, nil, runner.Result{
				Operation: runner.OperationObserve, CoordinationDigest: realm, TargetIdentityDigest: testDigest,
				DriftReportDigest: testDigest, ObservedDialect: row.dialect,
			}, nil, 0); err != nil {
				t.Fatalf("consumeResult() Observe error = %v", err)
			}
			actual := &operatorv1alpha1.PtahSchema{}
			if err := api.Get(context.Background(), client.ObjectKeyFromObject(schema), actual); err != nil {
				t.Fatal(err)
			}
			if row.recorded == "" {
				failed := findCondition(actual.Status.Conditions, operatorv1alpha1.ConditionReconciliationFailed)
				if actual.Status.Target.DriftReportDigest != "" || actual.Status.Target.Engine != "" ||
					failed == nil || !strings.Contains(failed.Message, familyRefusal(row.engine)) {
					t.Fatalf("engine %q took a %s report: target %#v, ReconciliationFailed %#v",
						row.engine, row.dialect, actual.Status.Target, failed)
				}
				return
			}
			if actual.Status.Target.DriftReportDigest != testDigest || actual.Status.Target.Engine != row.recorded {
				t.Fatalf("engine %q reading %s recorded target %#v, want the report under engine %s",
					row.engine, row.dialect, actual.Status.Target, row.recorded)
			}
		})
	}
}

// A stored plan is read back under the family of the schema's engine: a plan
// Ptah wrote on a PostgreSQL server reads under pgx, and one written on a
// MySQL or MariaDB server under mariadb. A plan of the other family does not.
func TestPlanReadingMatchesUnderTheEngineFamily(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		engine   operatorv1alpha1.DatabaseEngine
		dialect  string
		accepted bool
	}{
		{engine: "pgx", dialect: "postgres", accepted: true},
		{engine: "postgres", dialect: "postgresql", accepted: true},
		{engine: "mariadb", dialect: "mysql", accepted: true},
		{engine: "MariaDB", dialect: "mariadb", accepted: true},
		{engine: "pgx", dialect: "mysql"},
		{engine: "mariadb", dialect: "postgres"},
		{engine: "oracle", dialect: "postgres"},
	} {
		t.Run(string(row.engine)+" reading "+row.dialect, func(t *testing.T) {
			t.Parallel()
			schema := schemaFixture()
			schema.Spec.Target.Engine = row.engine
			content := []byte(strings.Replace(string(safetyPlanDocumentWithStatement(t, "observed-state",
				"CREATE TABLE widgets (id bigint)")), `"dialect":"postgresql"`, `"dialect":"`+row.dialect+`"`, 1))
			plan := &operatorv1alpha1.PtahSchemaPlan{Spec: operatorv1alpha1.PtahSchemaPlanSpec{
				Dialect: row.dialect, StatementCount: 1,
			}}
			err := planReadingMatches(schema, plan, content)
			if row.accepted && err != nil {
				t.Fatalf("engine %q refused a %s plan: %v", row.engine, row.dialect, err)
			}
			if !row.accepted && (err == nil || !strings.Contains(err.Error(), familyRefusal(row.engine))) {
				t.Fatalf("engine %q read a %s plan: %v", row.engine, row.dialect, err)
			}
		})
	}
}

// A Plan's document is decoded under the family of the schema's engine before
// it is published: a PostgreSQL plan publishes for a schema spelled pgx, and a
// MySQL plan for one spelled mariadb, while a plan of the other family is
// retried and publishes nothing.
func TestAPlanPublishesUnderTheEngineFamily(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		engine    operatorv1alpha1.DatabaseEngine
		dialect   string
		published bool
	}{
		{engine: "pgx", dialect: "postgresql", published: true},
		{engine: "postgres", dialect: "postgres", published: true},
		{engine: "mariadb", dialect: "mysql", published: true},
		{engine: "pgx", dialect: "mysql"},
		{engine: "mariadb", dialect: "postgres"},
	} {
		t.Run(string(row.engine)+" planning "+row.dialect, func(t *testing.T) {
			t.Parallel()
			key := mustGenerateTestSealKey()
			r, api, schema := planFixtureUnder(t, key.PublicKey(), planSealPublicKeyDigest(key.PublicKey()), row.engine)
			plan := []byte(strings.Replace(string(safetyPlanDocumentWithStatement(t, "observed-state",
				"INSERT INTO customers (email) VALUES ('family@example.com')")), `"dialect":"postgresql"`, `"dialect":"`+row.dialect+`"`, 1))
			stored := &operatorv1alpha1.PtahSchema{}
			if err := api.Get(context.Background(), client.ObjectKeyFromObject(schema), stored); err != nil {
				t.Fatal(err)
			}
			result := runner.Result{
				ProtocolVersion: runner.ProtocolVersion, Operation: runner.OperationPlan, OperationID: stored.Status.ActiveOperation.ID,
				Stdout: string(plan), PlanOutcome: runner.PlanOutcomeChanges, PlanContentDigest: fingerprint.DigestBytes(plan),
				CoordinationDigest: stored.Status.Target.CoordinationDigest, TargetIdentityDigest: stored.Status.Target.IdentityDigest,
			}
			if _, err := r.consumeResultWithTransport(context.Background(), stored, nil, result, []types.UID{"original-pod"}, 1, true); err != nil {
				t.Fatalf("consume the Plan: %v", err)
			}
			if err := api.Get(context.Background(), client.ObjectKeyFromObject(schema), stored); err != nil {
				t.Fatal(err)
			}
			if !row.published {
				failed := findCondition(stored.Status.Conditions, operatorv1alpha1.ConditionReconciliationFailed)
				if stored.Status.Plan != nil || failed == nil || !strings.Contains(failed.Message, familyRefusal(row.engine)) {
					t.Fatalf("engine %q took a %s plan: plan %#v, ReconciliationFailed %#v",
						row.engine, row.dialect, stored.Status.Plan, failed)
				}
				return
			}
			if stored.Status.Plan == nil || stored.Status.Plan.ContentDigest != fingerprint.DigestBytes(plan) {
				t.Fatalf("engine %q did not publish its %s plan: phase %s, plan %#v", row.engine, row.dialect,
					stored.Status.Phase, stored.Status.Plan)
			}
		})
	}
}

// A result credential is issued for the family of the claim's engine, so a
// claim spelled pgx or postgres gets the identity a PostgreSQL claim gets,
// over either transport. A claim spelled as no family gets an identity the
// certificate cannot carry, and one of the other family an identity the
// runner's Job does not hold.
func TestResultCredentialNamesTheEngineFamily(t *testing.T) {
	trust := enrollmentTrust(t)
	for _, row := range []struct {
		engine string
		issued bool
	}{
		{"PostgreSQL", true},
		{"pgx", true},
		{"postgres", true},
		{"POSTGRESQL", true},
		{"mariadb", false},
		{"oracle", false},
	} {
		for transport, fixture := range map[string]func(*testing.T) *resulttest.Fixture{
			"certificate": func(t *testing.T) *resulttest.Fixture { return resulttest.New(t, "schema-observe") },
			"Pod token":   func(t *testing.T) *resulttest.Fixture { return resulttest.NewPodToken(t, "schema-observe", trust) },
		} {
			t.Run(transport+" spelled "+row.engine, func(t *testing.T) {
				f := fixture(t)
				if f.Identity.Engine != "postgresql" {
					t.Fatalf("the fixture's identity names engine %q, want postgresql", f.Identity.Engine)
				}
				probe := &issuanceProbe{}
				b := f.Identity.Binding
				snapshot := f.Subject.(*operatorv1alpha1.PtahSchema).Status.ActiveOperation.AdmissionSnapshot
				ready, err := issueResultCredential(t.Context(), f.Client(t), probe, nil, f.Subject, b.Kind, f.Job, snapshot,
					b.ExecutionBindingID, b.InputFingerprint, b.Operation, b.OperationID, row.engine)
				if err != nil || !ready || probe.calls != 1 {
					t.Fatalf("issuance under %q: ready=%v calls=%d err=%v", row.engine, ready, probe.calls, err)
				}
				_, uriErr := resultdelivery.CertificateURI(probe.identity)
				if row.issued && (probe.identity != f.Identity || uriErr != nil) {
					t.Fatalf("a claim spelled %q was issued engine %q (%v), want the PostgreSQL identity",
						row.engine, probe.identity.Engine, uriErr)
				}
				if !row.issued && probe.identity == f.Identity {
					t.Fatalf("a claim spelled %q was issued the PostgreSQL identity", row.engine)
				}
			})
		}
	}
}

// A durable result is read back under the family of the claim's engine: a
// result the runner delivered under the postgresql identity is the result of a
// claim spelled pgx or postgres. A claim spelled as no family names no
// identity a result can be read under. The record is found by its binding, so
// the engine decides only whether the identity is one and, for a Plan, which
// dialect its document must carry.
func TestDurableResultReadsUnderTheEngineFamily(t *testing.T) {
	for _, row := range []struct {
		engine operatorv1alpha1.DatabaseEngine
		read   bool
	}{
		{operatorv1alpha1.DatabaseEnginePostgreSQL, true},
		{"pgx", true},
		{"postgres", true},
		{"POSTGRES", true},
		{"oracle", false},
		{"cockroachdb", false},
	} {
		for _, name := range []string{"schema-observe", "migration-history"} {
			t.Run(name+" spelled "+string(row.engine), func(t *testing.T) {
				f := resulttest.New(t, name)
				switch subject := f.Subject.(type) {
				case *operatorv1alpha1.PtahSchema:
					subject.Status.ActiveOperation.Target.Engine = row.engine
				case *operatorv1alpha1.PtahMigration:
					subject.Status.ActiveOperation.Target.Engine = row.engine
				}
				apiClient := &durableTestAPI{Client: f.Client(t)}
				result := runner.Result{ProtocolVersion: runner.ProtocolVersion, Operation: runner.Operation(f.Identity.Binding.Operation),
					OperationID: f.Identity.Binding.OperationID, ChildExitCode: -1,
					Error: &runner.ResultError{Code: "refused", Message: "refused before dispatch"}}
				payload, err := resultdelivery.Encode(f.Identity, result)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := (resultstore.Store{Client: apiClient, Reader: apiClient}).Publish(t.Context(), f.Identity.Binding, payload,
					fingerprint.DigestBytes(payload)); err != nil {
					t.Fatal(err)
				}
				if err := apiClient.Delete(t.Context(), f.Pod); err != nil {
					t.Fatal(err)
				}
				consumer := controllerConsumer(t, apiClient)
				var read func() (terminalEvidence, error)
				switch subject := f.Subject.(type) {
				case *operatorv1alpha1.PtahSchema:
					r := &SchemaReconciler{Client: apiClient, APIReader: apiClient, Results: consumer, Logs: forbiddenResultLogs{t}}
					read = func() (terminalEvidence, error) { return r.terminalLogs(t.Context(), subject, f.Job) }
				case *operatorv1alpha1.PtahMigration:
					r := &MigrationReconciler{Client: apiClient, APIReader: apiClient, Results: consumer, Logs: forbiddenResultLogs{t}}
					read = func() (terminalEvidence, error) { return r.migrationTerminalLogs(t.Context(), subject, f.Job) }
				}
				evidence, err := pollEvidence(t, read)
				var got runner.Result
				if err == nil {
					got, err = evidence.parseResult(result.Operation, result.OperationID)
				}
				consumed := err == nil && got.Error != nil && got.Error.Code == "refused" && evidence.Durable
				if row.read && !consumed {
					t.Fatalf("a claim spelled %q did not read its postgresql result: %v", row.engine, err)
				}
				if !row.read && consumed {
					t.Fatalf("a claim spelled %q read a postgresql result", row.engine)
				}
			})
		}
	}
}

// familyRefusal is how a dialect refusal names the engine: by its family, as
// the API names it, whatever the spelling, so a refusal of a target spelled
// pgx reads as one of a target spelled PostgreSQL.
func familyRefusal(engine operatorv1alpha1.DatabaseEngine) string {
	return fmt.Sprintf("does not match target engine %q", fingerprint.DatabaseEngineName(string(engine)))
}

// The family is what the API calls it, so status names a pgx target as the
// PostgreSQL constant the API declares.
func TestTheFamilyNameIsTheAPIsConstant(t *testing.T) {
	t.Parallel()
	for _, spelling := range engineSpellings {
		if spelling.family == "" {
			continue
		}
		if got := fingerprint.DatabaseEngineName(string(spelling.engine)); got != string(spelling.family) {
			t.Errorf("DatabaseEngineName(%q) = %q, want the API's %q", spelling.engine, got, spelling.family)
		}
	}
}
