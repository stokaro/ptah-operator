//go:build e2e

package e2e

import (
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	ptahv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/test/e2e/harness"
	"github.com/stokaro/ptah-operator/test/e2e/phases"
)

// TestLineSmokePostgreSQL is the line-smoke-postgresql phase.
func TestLineSmokePostgreSQL(t *testing.T) {
	runLineSmoke(t, phases.LineSmokePostgreSQL, "postgresql")
}

// TestLineSmokeMySQL is the line-smoke-mysql phase.
func TestLineSmokeMySQL(t *testing.T) {
	runLineSmoke(t, phases.LineSmokeMySQL, "mysql")
}

// runLineSmoke takes an added release line through the paths its baseline
// proves in full, against the data plane's preparation: a schema from its
// first plan to in sync, a change made behind the operator's back found and
// planned without being applied, and a migration from its history read to
// its applied run. The schema rows are the data plane's helpers and the
// migration rows the migration lifecycle's own opening, so the smoke reads
// a line the way the full acceptance reads the baseline.
func runLineSmoke(t *testing.T, phase phases.Of[phases.LineSmokeInputs], engine string) {
	run, inputs := harness.Begin(t, phase)
	if inputs.Mode != "full" {
		t.Fatal("e2e line smoke: a line smoke runs the data plane's rows in full, against its preparation")
	}
	dataInputs, err := phases.Narrow(inputs, phases.DataPlane)
	if err != nil {
		t.Fatalf("e2e line smoke: %v", err)
	}
	migrationPhase := phases.MigrationsPostgreSQL
	if engine == "mysql" {
		migrationPhase = phases.MigrationsMySQL
	}
	migrationInputs, err := phases.Narrow(inputs, migrationPhase)
	if err != nil {
		t.Fatalf("e2e line smoke: %v", err)
	}
	d := newDataPlane(t, run, dataInputs)
	m := newMigrationRun(t, run, migrationInputs, engine)
	smoke := newLineSchema(engine)

	for _, scenario := range []struct {
		name string
		body func(*testing.T)
	}{
		{"schema-apply", d.scenario(func() { d.lineSchemaApplied(smoke) })},
		{"schema-drift", d.scenario(func() { d.lineDriftPlannedNotApplied(smoke) })},
		{"migration-apply", m.scenario(m.lineMigrationApplied)},
	} {
		if !run.Scenario(scenario.name, scenario.body) {
			return
		}
	}
	run.Logf("e2e line smoke: PASS %s schema apply, drift and migration apply", engine)
}

// lineSchema is the schema a line smoke takes through its lifecycle, and
// what its first scenario leaves the second.
type lineSchema struct {
	// slug is the engine as the fixtures and the database helpers name it,
	// engine as the API does, and dialect the one its artifact is pushed in.
	// A plan is written in the dialect of the server Ptah reached, which
	// planDialect names: mariadb on a MariaDB line.
	slug, engine, dialect string
	name, secret, key     string

	// beforeApply is the ledger before the schema existed, so a count of its
	// Apply Jobs since is a count over the whole smoke.
	beforeApply checkpoint
	// applied is the plan the approval applied, read before the Apply
	// retired it, and settled the schema in sync after it.
	applied *ptahv1alpha1.PtahSchemaPlan
	settled *ptahv1alpha1.PtahSchema
	digest  string
}

func newLineSchema(slug string) *lineSchema {
	s := &lineSchema{slug: slug, name: "e2e-line-" + slug, key: "e2e/line/" + slug}
	switch slug {
	case "postgresql":
		s.engine, s.dialect, s.secret = "PostgreSQL", "postgres", pgSecret
	case "mysql":
		s.engine, s.dialect, s.secret = "MySQL", "mysql", "e2e-line-mysql-db"
	}
	return s
}

// lineSchemaApplied publishes the engine's first schema revision, creates a
// schema for it on the line's server and holds it to the lifecycle's own
// checks: one native plan of that digest waiting for a person, one Apply
// after an exact approval, the approval consumed, the schema in sync on the
// digest by the post-Apply proof, and the declared column in the database.
func (d *dataPlane) lineSchemaApplied(s *lineSchema) {
	d.t.Helper()
	if s.engine == "" {
		d.fatalf("a line smoke has no schema for engine %s", s.slug)
	}
	if s.slug == "mysql" {
		// The MySQL lifecycle's audit account reads only that lifecycle's
		// database, so the smoke's target is a Secret of its own, as there.
		d.check(d.cluster.Client.Create(d.ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: s.secret, Namespace: d.in.TestNamespace},
			Data:       map[string][]byte{"url": []byte(d.credentials.mysqlURL)},
		}), "create the line smoke's MySQL target Secret")
	}
	realm, err := coordinationDigest(s.slug, d.in.TestNamespace, s.key)
	d.check(err, "derive the %s realm", s.name)
	reference := d.registryReference("line-" + s.slug)

	d.logf("starting the %s line smoke", s.engine)
	s.beforeApply = d.checkpointJobs(s.name, "apply")
	observe, plan := d.checkpointJobs(s.name, "observe"), d.checkpointJobs(s.name, "plan")
	s.digest = d.publishSchema(s.slug, "v1", s.dialect, reference, "")
	// The interval is long enough that the only read between this schema's
	// Apply and the end of the smoke is the one the drift scenario asks for.
	d.createSchemaResource(schemaResource{
		name: s.name, engine: s.engine, secret: s.secret, reference: reference, coordinationKey: s.key,
		interval: quiescentInterval,
	})
	d.assertPlan(s.name, reference, s.digest, s.slug, false, observe, plan, false)
	d.assertDatabaseColumn(s.slug, "name", 0)
	planned := d.plan
	s.applied = d.schemaPlan(planned.name)
	postObserve, postPlan := d.checkpointJobs(s.name, "observe"), d.checkpointJobs(s.name, "plan")
	approval := s.name + "-v1"
	d.createExactApproval(s.name, planned.name, approval, s.key, realm)
	d.waitForOneNewJob(s.name, "apply", s.beforeApply)
	d.waitForInSync(s.name, s.digest, postObserve, postPlan)
	d.assertApprovalConsumed(approval, planned.uid)
	d.assertOneNewJob(s.name, "apply", s.beforeApply)
	d.assertDatabaseColumn(s.slug, "name", 1)
	s.settled = d.waitForSchema(s.name, "the applied schema still in sync", func(schema *ptahv1alpha1.PtahSchema) bool {
		return inSync(schema, s.digest)
	})
	d.printReading("line smoke settled schema", s.settled)
	d.logf("PASS %s line smoke: plan %s approved, applied once and in sync", s.engine, planned.name)
}

// lineDriftPlannedNotApplied drops the declared column behind the operator's
// back and asks the schema to read its database. The read it answers finds
// the change and plans it again, and nothing applies the new plan, which
// waits for a person: exactly one Observe Job for the request, created after
// it and before the interval's read; an observation the schema dates after
// the request; DriftDetected for the generation it holds; a plan made from
// the changed database; and one Apply Job over the whole smoke, counted on
// every reading of the wait, with the journal holding the same single Apply.
func (d *dataPlane) lineDriftPlannedNotApplied(s *lineSchema) {
	d.t.Helper()
	if s.settled == nil || s.applied == nil {
		d.fatalf("the drift scenario needs the schema the apply scenario settled")
	}
	next := s.settled.Status.NextReconciliationTime
	if next == nil {
		d.fatalf("%s is in sync with no next read to tell a read on request from", s.name)
	}
	intervalRead := next.Time
	if !intervalRead.After(time.Now().Add(readRequestBound)) {
		d.fatalf("%s reads again at %s, too soon to tell a read on request from the interval's", s.name, intervalRead)
	}
	before := d.checkpointJobs(s.name, "")
	d.dropDeclaredColumn(s.slug)
	d.assertDatabaseColumn(s.slug, "name", 0)

	// The annotation and the timestamps the request is checked against carry
	// whole seconds, so the request names the first second that begins after
	// the change: an Observe Job created no earlier than it read the changed
	// database.
	requested := time.Now().UTC().Truncate(time.Second).Add(time.Second)
	d.sleep(time.Until(requested))
	value := requested.Format(time.RFC3339)
	d.patchSchema(s.name, map[string]any{"metadata": map[string]any{
		"annotations": map[string]any{ptahv1alpha1.ReadRequestAnnotation: value},
	}})
	drifted := d.waitForSchema(s.name, "the dropped column found by the read on request and planned again", func(schema *ptahv1alpha1.PtahSchema) bool {
		if count := d.newJobCountSince(s.name, "apply", s.beforeApply); count != 1 {
			d.fatalf("%s has %d Apply Jobs since it was created, and only the approved plan may apply", s.name, count)
		}
		return schemaObservedOnRequest(schema, value, requested, intervalRead) && driftPlanWaiting(schema) == nil
	})
	after := d.checkpointJobs(s.name, "")
	if err := observedOnRequest(d.observed.between(s.name, "observe", before, after), requested, intervalRead); err != nil {
		d.fatalf("%s: %v", s.name, err)
	}
	d.assertNoJobBetween(s.name, "apply", before, after)
	d.assertOneNewJob(s.name, "apply", s.beforeApply)
	if err := nothingAppliedSince(s.settled, drifted); err != nil {
		d.fatalf("%s: %v", s.name, err)
	}
	fresh := d.schemaPlan(drifted.Status.Plan.Name)
	if !manualFreshPlan(fresh, string(s.applied.UID), s.applied.Spec.ActualStateFingerprint) {
		d.fatalf("%s planned the drift as plan %s, which is not one made from the changed database", s.name, fresh.Name)
	}
	if err := committedPlan(fresh, s.name, s.digest, d.planDialect(s.slug), false, d.controller, d.stateVersion()); err != nil {
		d.fatalf("%s planned the drift as %s, which is not a committed native plan of the same artifact: %v", s.name, fresh.Name, err)
	}
	d.assertDatabaseColumn(s.slug, "name", 0)
	d.printReading("line smoke drifted schema", drifted)
	d.logf("PASS %s line smoke: the dropped column was found and planned as %s, and nothing applied it", s.engine, fresh.Name)
}

// dropDeclaredColumn removes the column the first revision declares, the
// way a person with the server's own login would.
func (d *dataPlane) dropDeclaredColumn(slug string) {
	d.t.Helper()
	const statement = "ALTER TABLE e2e_widgets DROP COLUMN name"
	var err error
	switch slug {
	case "postgresql":
		_, err = d.psqlDefault(statement)
	case "mysql":
		_, err = d.mysql(statement)
	default:
		d.fatalf("unsupported database engine %s", slug)
	}
	d.check(err, "drop the declared column behind the operator")
}

// lineMigrationApplied runs the migration lifecycle's opening and its
// approved run, the two helpers engineMigrations runs, after the
// verification policy the migration phases apply first.
func (m *migrationRun) lineMigrationApplied() {
	m.t.Helper()
	m.migrationPolicy()
	m.migrationAtTheGate()
	m.approvedMigrationApplied(m.approvalName())
	m.logf("PASS %s line smoke: history read, plan approved and applied", m.engine.kind)
}
