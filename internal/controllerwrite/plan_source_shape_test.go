package controllerwrite

import (
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/fingerprint"
	"github.com/stokaro/ptah-operator/internal/planstore"
	"github.com/stokaro/ptah-operator/internal/sourcebinding"
)

// A plan computed from a source binds the source's revision in place of an
// artifact digest, and the revision's form is the kind's: a ConfigMap's UID,
// or a "sha256:" digest for Git, HTTPS and S3: of the URL and the path, or of
// the endpoint, bucket, key and path. Each row
// recomputes the fingerprint and the contract version over the source it
// holds, so a refusal can only come from the source check and an acceptance
// shows the rest of the shape held.
func TestValidatePlanShapeHoldsEachSourceKindToItsRevision(t *testing.T) {
	t.Parallel()
	shapeDigest := func(char byte) string { return "sha256:" + strings.Repeat(string(char), 64) }
	for _, row := range []struct {
		name    string
		source  operatorv1alpha1.PlanSourceBinding
		refused bool
	}{
		{name: "a ConfigMap by its UID", source: operatorv1alpha1.PlanSourceBinding{
			Kind: operatorv1alpha1.SourceKindConfigMap, Revision: "0b6f9a52-2d3e-4c1a-9f0e-6b1d2c3e4f50",
		}},
		{name: "a Git source by the digest of its URL and path", source: operatorv1alpha1.PlanSourceBinding{
			Kind: operatorv1alpha1.SourceKindGit, Revision: shapeDigest('4'),
		}},
		{name: "an HTTPS source by the digest of its URL and path", source: operatorv1alpha1.PlanSourceBinding{
			Kind: operatorv1alpha1.SourceKindHTTPS, Revision: shapeDigest('5'),
		}},
		{name: "an HTTPS source with its URL as the revision", refused: true, source: operatorv1alpha1.PlanSourceBinding{
			Kind: operatorv1alpha1.SourceKindHTTPS, Revision: "https://files.example.com/app/1.4.0/schema.hcl",
		}},
		{name: "an HTTPS source with an uppercase revision digest", refused: true, source: operatorv1alpha1.PlanSourceBinding{
			Kind: operatorv1alpha1.SourceKindHTTPS, Revision: strings.ToUpper(shapeDigest('a')),
		}},
		{name: "an S3 source by the digest of its object and path", source: operatorv1alpha1.PlanSourceBinding{
			Kind: operatorv1alpha1.SourceKindS3, Revision: shapeDigest('8'),
		}},
		{name: "an S3 source with its key as the revision", refused: true, source: operatorv1alpha1.PlanSourceBinding{
			Kind: operatorv1alpha1.SourceKindS3, Revision: "s3://app-releases/app/1.4.0/app.tar.gz",
		}},
		{name: "an S3 source whose content digest is not one", refused: true, source: operatorv1alpha1.PlanSourceBinding{
			Kind: operatorv1alpha1.SourceKindS3, Revision: shapeDigest('8'), ContentDigest: "sha256:abc",
		}},
		{name: "a Git source with its URL as the revision", refused: true, source: operatorv1alpha1.PlanSourceBinding{
			Kind: operatorv1alpha1.SourceKindGit, Revision: "https://git.example.com/acme/app.git",
		}},
		{name: "a kind the API does not name", refused: true, source: operatorv1alpha1.PlanSourceBinding{
			Kind: "OCI", Revision: shapeDigest('6'),
		}},
		{name: "an HTTPS source whose content digest is not one", refused: true, source: operatorv1alpha1.PlanSourceBinding{
			Kind: operatorv1alpha1.SourceKindHTTPS, Revision: shapeDigest('5'), ContentDigest: "sha256:abc",
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			source := row.source
			if source.ContentDigest == "" {
				source.ContentDigest = shapeDigest('7')
			}
			schema, plan := sourcePlanFixture(t, &source)
			err := validatePlanShape(plan, schema)
			switch {
			case row.refused && (err == nil || err.Error() != "plan contains an invalid source binding"):
				t.Fatalf("validatePlanShape() = %v, want the source binding refused", err)
			case !row.refused && err != nil:
				t.Fatalf("validatePlanShape() = %v, want the plan accepted", err)
			}
		})
	}
}

// The manager's plan write is held to the family of the schema's engine: a
// schema spelled pgx stores a PostgreSQL plan, one spelled mariadb a MySQL or
// MariaDB plan, and neither stores a plan of the other family.
func TestValidatePlanShapeHoldsTheDialectToTheEngineFamily(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		engine  operatorv1alpha1.DatabaseEngine
		dialect string
		refused bool
	}{
		{engine: "pgx", dialect: "postgres"},
		{engine: "postgresql", dialect: "postgresql"},
		{engine: "mariadb", dialect: "mysql"},
		{engine: "MariaDB", dialect: "mariadb"},
		{engine: operatorv1alpha1.DatabaseEngineMySQL, dialect: "mariadb"},
		{engine: "pgx", dialect: "mysql", refused: true},
		{engine: "mariadb", dialect: "postgres", refused: true},
		{engine: "oracle", dialect: "postgres", refused: true},
	} {
		t.Run(string(row.engine)+" storing "+row.dialect, func(t *testing.T) {
			t.Parallel()
			source := operatorv1alpha1.PlanSourceBinding{
				Kind: operatorv1alpha1.SourceKindConfigMap, Revision: "0b6f9a52-2d3e-4c1a-9f0e-6b1d2c3e4f50",
				ContentDigest: "sha256:" + strings.Repeat("7", 64),
			}
			schema, plan := planShapeFixture(t, &source, row.engine, row.dialect)
			err := validatePlanShape(plan, schema)
			switch {
			case row.refused && (err == nil || err.Error() != "plan dialect does not match the schema target engine"):
				t.Fatalf("validatePlanShape() = %v, want the %s plan refused under engine %s", err, row.dialect, row.engine)
			case !row.refused && err != nil:
				t.Fatalf("validatePlanShape() = %v, want the %s plan stored under engine %s", err, row.dialect, row.engine)
			}
		})
	}
}

// sourcePlanFixture is a schema and a plan computed from source, prepared by
// the plan store, with the contract version and the fingerprint the source
// binding calls for.
func sourcePlanFixture(t *testing.T, source *operatorv1alpha1.PlanSourceBinding) (*operatorv1alpha1.PtahSchema, *operatorv1alpha1.PtahSchemaPlan) {
	t.Helper()
	return planShapeFixture(t, source, operatorv1alpha1.DatabaseEnginePostgreSQL, "postgres")
}

// planShapeFixture is sourcePlanFixture for a schema whose engine is spelled
// engine and a plan Ptah wrote in dialect.
func planShapeFixture(
	t *testing.T,
	source *operatorv1alpha1.PlanSourceBinding,
	engine operatorv1alpha1.DatabaseEngine,
	dialect string,
) (*operatorv1alpha1.PtahSchema, *operatorv1alpha1.PtahSchemaPlan) {
	t.Helper()
	shapeDigest := func(char byte) string { return "sha256:" + strings.Repeat(string(char), 64) }
	schema := &operatorv1alpha1.PtahSchema{
		ObjectMeta: metav1.ObjectMeta{Name: "orders", Namespace: "application", UID: "schema-uid"},
		Spec: operatorv1alpha1.PtahSchemaSpec{Target: operatorv1alpha1.DatabaseTargetSpec{
			Engine: engine,
		}},
	}
	policy, err := schemaPolicyFingerprint(schema)
	if err != nil {
		t.Fatal(err)
	}
	content := []byte("CREATE TABLE orders (id bigint PRIMARY KEY);\n")
	spec := operatorv1alpha1.PtahSchemaPlanSpec{
		ContractVersion:         sourcebinding.ContractVersion(source),
		SchemaRef:               operatorv1alpha1.ImmutableObjectReference{Name: schema.Name, UID: schema.UID},
		ContentDigest:           fingerprint.DigestBytes(content),
		Source:                  source,
		CoordinationDigest:      shapeDigest('c'),
		TargetIdentityDigest:    shapeDigest('d'),
		ActualStateFingerprint:  shapeDigest('a'),
		DesiredStateFingerprint: shapeDigest('b'),
		PolicyFingerprint:       policy,
		ExecutionBindingID:      "v1-" + strings.Repeat("9", 32),
		ControllerImage:         "example.test/controller@" + shapeDigest('1'),
		ControllerRevision:      "test-revision",
		ControllerStateVersion:  1,
		PtahVersion:             "v0.26.0",
		ExecutorImage:           "example.test/ptah@" + shapeDigest('2'),
		RunnerImage:             "example.test/runner@" + shapeDigest('3'),
		RunnerProtocolVersion:   1,
		Dialect:                 dialect,
		StatementCount:          1,
	}
	if spec.Fingerprint, err = planstore.Binding(schema.UID, spec).Fingerprint(); err != nil {
		t.Fatal(err)
	}
	plan, _, err := planstore.Prepare(schema, spec, content)
	if err != nil {
		t.Fatalf("planstore.Prepare() = %v", err)
	}
	return schema, plan
}
