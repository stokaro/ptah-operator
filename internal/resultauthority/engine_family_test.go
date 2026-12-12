package resultauthority

import (
	"errors"
	"testing"

	api "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/resultdelivery"
	"github.com/stokaro/ptah-operator/internal/resultdelivery/resulttest"
)

// claimSpellings are spellings a claim's target may carry against a result
// certificate issued for PostgreSQL. The certificate names the family, so a
// claim spelled as another name of PostgreSQL is the same engine and one of
// another family, or of none, is not.
var claimSpellings = []struct {
	engine   api.DatabaseEngine
	admitted bool
}{
	{api.DatabaseEnginePostgreSQL, true},
	{"postgres", true},
	{"pgx", true},
	{"POSTGRESQL", true},
	{"mariadb", false},
	{"MySQL", false},
	{"oracle", false},
}

// The authority compares the family of the claim's engine with the family the
// certificate names, for the schema's active operation, the migration's, and a
// schema Apply retiring under a rotated binding.
func TestTheAuthorityComparesEngineFamilies(t *testing.T) {
	for _, subject := range []struct {
		name    string
		fixture func(*testing.T) *resulttest.Fixture
		spell   func(*resulttest.Fixture, api.DatabaseEngine)
	}{
		{"a schema operation", func(t *testing.T) *resulttest.Fixture {
			return resulttest.New(t, "schema-apply-admitted-scheduling")
		}, func(f *resulttest.Fixture, engine api.DatabaseEngine) {
			f.Subject.(*api.PtahSchema).Status.ActiveOperation.Target.Engine = engine
		}},
		{"a migration operation", func(t *testing.T) *resulttest.Fixture {
			return resulttest.New(t, "migration-apply-admitted-scheduling")
		}, func(f *resulttest.Fixture, engine api.DatabaseEngine) {
			f.Subject.(*api.PtahMigration).Status.ActiveOperation.Target.Engine = engine
		}},
		{"a retiring schema Apply", retiringApplyFixture, func(f *resulttest.Fixture, engine api.DatabaseEngine) {
			f.Subject.(*api.PtahSchema).Status.PendingObservation.Target.Engine = engine
		}},
	} {
		for _, spelling := range claimSpellings {
			t.Run(subject.name+" spelled "+string(spelling.engine), func(t *testing.T) {
				f := subject.fixture(t)
				if f.Identity.Engine != "postgresql" {
					t.Fatalf("the fixture's certificate names engine %q, want postgresql", f.Identity.Engine)
				}
				subject.spell(f, spelling.engine)
				err := (Authorizer{Reader: f.Client(t)}).Check(t.Context(), f.Identity)
				if spelling.admitted && err != nil {
					t.Fatalf("Check() = %v, want a claim spelled %q admitted under postgresql", err, spelling.engine)
				}
				if !spelling.admitted && !errors.Is(err, resultdelivery.ErrAuthority) {
					t.Fatalf("Check() = %v, want a claim spelled %q refused under postgresql", err, spelling.engine)
				}
			})
		}
	}
}
