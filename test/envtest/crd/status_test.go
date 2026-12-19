package crd_test

import (
	"context"
	"strings"
	"testing"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/stokaro/ptah-operator/internal/dataplane"
)

func finding(category string) map[string]any {
	return map[string]any{"category": category, "count": int64(1), "severity": "safe"}
}

// The status rules bind the controller, not a person: status is written
// through its own subresource, and the schema is what stops a malformed
// observation from being published there.
func TestPtahSchemaStatusRefusesAMalformedDriftSummary(t *testing.T) {
	plane.Require(t)
	t.Parallel()

	namespace := newNamespace(t, "schema-status")
	schema := schemaBase(namespace)()
	if err := api.Create(context.Background(), schema); err != nil {
		t.Fatalf("store PtahSchema %s: %v", schema.GetName(), err)
	}

	tests := []struct {
		name   string
		target map[string]any
		want   cause
	}{
		{
			name:   "one category summarized twice",
			target: map[string]any{"driftFindingCount": int64(2), "driftFindings": []any{finding("tables_added"), finding("tables_added")}},
			want:   cause{"status.target.driftFindings[1]", "Duplicate value"},
		},
		{
			name:   "a category outside its pattern",
			target: map[string]any{"driftFindingCount": int64(1), "driftFindings": []any{finding("triggers_renamed")}},
			want:   cause{"status.target.driftFindings[0].category", "should match"},
		},
		{
			name:   "a near miss of a Ptah v0.23.0 category",
			target: map[string]any{"driftFindingCount": int64(1), "driftFindings": []any{finding("column_types_narrowing")}},
			want:   cause{"status.target.driftFindings[0].category", "should match"},
		},
		{
			name:   "a Ptah v0.23.0 category with a kind",
			target: map[string]any{"driftFindingCount": int64(1), "driftFindings": []any{finding("column_identities_removed:ptah.run/postgres/identity")}},
			want:   cause{"status.target.driftFindings[0].category", "should match"},
		},
		{
			name:   "a near miss of a Ptah v0.33.1 category",
			target: map[string]any{"driftFindingCount": int64(1), "driftFindings": []any{finding("table_collation_changed")}},
			want:   cause{"status.target.driftFindings[0].category", "should match"},
		},
		{
			name:   "a Ptah v0.33.1 category with a kind",
			target: map[string]any{"driftFindingCount": int64(1), "driftFindings": []any{finding("column_charsets_converted:ptah.run/mysql/column")}},
			want:   cause{"status.target.driftFindings[0].category", "should match"},
		},
		{
			name:   "a feature category whose kind has no path",
			target: map[string]any{"driftFindingCount": int64(1), "driftFindings": []any{finding("feature_changes:ptah.run")}},
			want:   cause{"status.target.driftFindings[0].category", "should match"},
		},
		{
			name: "a feature category longer than its bound",
			target: map[string]any{"driftFindingCount": int64(1), "driftFindings": []any{
				finding("feature_changes:ptah.run/" + strings.Repeat("k", 130)),
			}},
			want: cause{"status.target.driftFindings[0].category", "may not be more than 153 bytes"},
		},
		{
			name:   "a severity outside its enum",
			target: map[string]any{"driftFindingCount": int64(1), "driftFindings": []any{merged(finding("tables_added"), map[string]any{"severity": "fatal"})}},
			want:   cause{"status.target.driftFindings[0].severity", "Unsupported value"},
		},
		{
			name:   "a summary of nothing",
			target: map[string]any{"driftFindingCount": int64(0), "driftFindings": []any{merged(finding("tables_added"), map[string]any{"count": int64(0)})}},
			want:   cause{"status.target.driftFindings[0].count", "greater than or equal to 1"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			observed := reread(t, schema)
			set(t, observed, test.target, "status", "target")
			err := api.Status().Update(context.Background(), observed, client.DryRunAll)
			if mismatch := refusalMismatch(err, test.want); mismatch != nil {
				t.Errorf("status of PtahSchema %s: %v", schema.GetName(), mismatch)
			}
		})
	}

	t.Run("a complete summary is published", func(t *testing.T) {
		t.Parallel()
		observed := reread(t, schema)
		set(t, observed, map[string]any{
			"driftFindingCount": int64(3),
			"driftFindings":     []any{merged(finding("tables_removed"), map[string]any{"severity": "destructive"}), merged(finding("tables_added"), map[string]any{"count": int64(2)})},
		}, "status", "target")
		if err := api.Status().Update(context.Background(), observed, client.DryRunAll); err != nil {
			t.Fatalf("the API server refused a well-formed drift summary on PtahSchema %s: %v", schema.GetName(), err)
		}
	})

	// The pattern admits the feature categories with their kind, the undecided
	// category, and a category only an earlier Ptah emitted: a summary an
	// earlier manager stored still has to validate when anything rewrites the
	// status.
	t.Run("feature, undecided and earlier categories are published", func(t *testing.T) {
		t.Parallel()
		observed := reread(t, schema)
		set(t, observed, map[string]any{
			"driftFindingCount": int64(4),
			"driftFindings": []any{
				finding("extensions_added"),
				finding("feature_access_widened:ptah.run/pgdefaultprivilege/default-privilege"),
				finding("feature_changes:ptah.run/pgextension/extension-change"),
				merged(finding("undecided"), map[string]any{"severity": "warning"}),
			},
		}, "status", "target")
		if err := api.Status().Update(context.Background(), observed, client.DryRunAll); err != nil {
			t.Fatalf("the API server refused feature, undecided and earlier categories on PtahSchema %s: %v", schema.GetName(), err)
		}
	})

	// Ptah v0.33.1 reports a table whose default collation changes and a
	// column whose character set converts under categories of their own, at
	// the severities it gives them. The row names them, so a vocabulary that
	// lost them would not pass here by publishing a shorter list.
	t.Run("Ptah v0.33.1's categories are published", func(t *testing.T) {
		t.Parallel()
		observed := reread(t, schema)
		set(t, observed, map[string]any{
			"driftFindingCount": int64(3),
			"driftFindings": []any{
				merged(finding("column_charsets_converted"), map[string]any{"severity": "destructive"}),
				merged(finding("columns_modified"), map[string]any{"severity": "warning"}),
				merged(finding("table_collations_changed"), map[string]any{"severity": "warning"}),
			},
		}, "status", "target")
		if err := api.Status().Update(context.Background(), observed, client.DryRunAll); err != nil {
			t.Fatalf("the API server refused Ptah v0.33.1's categories on PtahSchema %s: %v", schema.GetName(), err)
		}
	})

	// Ptah v0.35.0 reports a role membership whose options differ from the
	// declaration's under a category of its own, as a warning.
	t.Run("Ptah v0.35.0's category is published", func(t *testing.T) {
		t.Parallel()
		observed := reread(t, schema)
		set(t, observed, map[string]any{
			"driftFindingCount": int64(1),
			"driftFindings": []any{
				merged(finding("role_memberships_modified"), map[string]any{"severity": "warning"}),
			},
		}, "status", "target")
		if err := api.Status().Update(context.Background(), observed, client.DryRunAll); err != nil {
			t.Fatalf("the API server refused Ptah v0.35.0's category on PtahSchema %s: %v", schema.GetName(), err)
		}
	})

	// Ptah v0.44.0 reports a constraint the declaration disables and the
	// server holds enabled, a SQL Server DENY added or removed, and a table the
	// selection keeps whole because it holds an excluded part, each under a
	// category of its own.
	t.Run("Ptah v0.44.0's categories are published", func(t *testing.T) {
		t.Parallel()
		observed := reread(t, schema)
		set(t, observed, map[string]any{
			"driftFindingCount": int64(4),
			"driftFindings": []any{
				merged(finding("constraints_disabled"), map[string]any{"severity": "warning"}),
				merged(finding("denies_added"), map[string]any{"severity": "warning"}),
				merged(finding("denies_removed"), map[string]any{"severity": "warning"}),
				merged(finding("removals_blocked"), map[string]any{"severity": "destructive"}),
			},
		}, "status", "target")
		if err := api.Status().Update(context.Background(), observed, client.DryRunAll); err != nil {
			t.Fatalf("the API server refused Ptah v0.44.0's categories on PtahSchema %s: %v", schema.GetName(), err)
		}
	})

	// A report may find drift it lists under no category, as Ptah before
	// v0.16.0 did for a grant. The controller records it as a safe highest
	// severity with no summaries and no count, and the schema has to take that
	// shape as it takes any other.
	t.Run("drift in no category is published", func(t *testing.T) {
		t.Parallel()
		observed := reread(t, schema)
		set(t, observed, map[string]any{"highestDriftSeverity": "safe"}, "status", "target")
		if err := api.Status().Update(context.Background(), observed, client.DryRunAll); err != nil {
			t.Fatalf("the API server refused drift in no category on PtahSchema %s: %v", schema.GetName(), err)
		}
	})
}

// status.pendingBindingRetirement is what decides which leftovers of a retired
// execution binding the controller waits for, adopts and cleans up, so the
// schema is what keeps a malformed record from being published: an epoch that
// is not one, a Job under an operation that does not exist or with no name, a
// plan named by something that is not its identity.
func TestPtahSchemaStatusRefusesAMalformedBindingRetirement(t *testing.T) {
	plane.Require(t)
	t.Parallel()

	namespace := newNamespace(t, "schema-retirement")
	schema := schemaBase(namespace)()
	if err := api.Create(context.Background(), schema); err != nil {
		t.Fatalf("store PtahSchema %s: %v", schema.GetName(), err)
	}

	const retiredEpoch = "v1-0123456789abcdef0123456789abcdef"
	plan := func() map[string]any {
		return map[string]any{
			"name":        "ptah-plan-0123456789abcdef01234567",
			"uid":         "4f0c8a52-50b6-4b4e-9d53-6a1f0d8c2e11",
			"fingerprint": "sha256:" + strings.Repeat("c", 64),
		}
	}
	job := func() map[string]any {
		return map[string]any{
			"operation": "Apply",
			"name":      "ptah-apply-application-0123456789abcdef",
			"uid":       "a6b0f3c4-8f0e-4a3b-9d1c-2e5f7a9b0c1d",
		}
	}
	const field = "status.pendingBindingRetirement"

	tests := []struct {
		name   string
		record map[string]any
		want   cause
	}{
		{
			name:   "a record that names no retired epoch",
			record: map[string]any{"plan": plan()},
			want:   cause{field + ".retiredEpoch", "Required value"},
		},
		{
			name:   "a retired epoch that is not an epoch",
			record: map[string]any{"retiredEpoch": "v1-not-an-epoch", "plan": plan()},
			want:   cause{field + ".retiredEpoch", "should match"},
		},
		{
			name:   "a Job under an operation that does not exist",
			record: map[string]any{"retiredEpoch": retiredEpoch, "job": merged(job(), map[string]any{"operation": "Rehearse"})},
			want:   cause{field + ".job.operation", "Unsupported value"},
		},
		{
			name:   "a Job with no name",
			record: map[string]any{"retiredEpoch": retiredEpoch, "job": merged(job(), map[string]any{"name": ""})},
			want:   cause{field + ".job.name", "should be at least 1 chars long"},
		},
		{
			name:   "a plan named by something that is not its fingerprint",
			record: map[string]any{"retiredEpoch": retiredEpoch, "plan": merged(plan(), map[string]any{"fingerprint": "sha256:plan"})},
			want:   cause{field + ".plan.fingerprint", "should match"},
		},
		{
			name: "a plan without its UID",
			record: map[string]any{"retiredEpoch": retiredEpoch, "plan": map[string]any{
				"name": plan()["name"], "fingerprint": plan()["fingerprint"],
			}},
			want: cause{field + ".plan.uid", "Required value"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			observed := reread(t, schema)
			set(t, observed, test.record, "status", "pendingBindingRetirement")
			err := api.Status().Update(context.Background(), observed, client.DryRunAll)
			if mismatch := refusalMismatch(err, test.want); mismatch != nil {
				t.Errorf("status of PtahSchema %s: %v", schema.GetName(), mismatch)
			}
		})
	}

	for _, admitted := range []struct {
		name   string
		record map[string]any
	}{
		{
			name:   "a rotation that retired a plan and a dispatched Apply",
			record: map[string]any{"retiredEpoch": retiredEpoch, "plan": plan(), "job": job()},
		},
		{
			// A create the retired claim started may commit later, so its UID
			// is not known yet.
			name: "a Job whose UID is still to be adopted",
			record: map[string]any{"retiredEpoch": retiredEpoch, "job": map[string]any{
				"operation": "Observe", "name": "ptah-observe-application-0123456789abcdef",
			}},
		},
	} {
		t.Run(admitted.name, func(t *testing.T) {
			t.Parallel()
			observed := reread(t, schema)
			set(t, observed, admitted.record, "status", "pendingBindingRetirement")
			if err := api.Status().Update(context.Background(), observed, client.DryRunAll); err != nil {
				t.Fatalf("the API server refused a well-formed retirement record on PtahSchema %s: %v", schema.GetName(), err)
			}
		})
	}
}

// Summaries are keyed by category, so the largest summary the runner frames
// without a kind names every category of the vocabulary once, the qualified
// ones bare. It publishes, which is why the list needs no way to say it was cut
// short: the controller copies the runner's summaries, which are the whole
// report, and the runner refuses a report larger than the bound. The row holds
// the vocabulary to the list's bound and to the installed pattern, so the day
// either stops taking it the row says a complete report no longer publishes.
func TestEveryDriftCategoryPublishesInOneSummary(t *testing.T) {
	plane.Require(t)
	t.Parallel()

	categories := append(dataplane.DriftFindingCategories(), dataplane.DriftFindingQualifiedCategories()...)
	if len(categories) == 0 {
		t.Fatal("the drift vocabulary is empty, so this row would measure nothing")
	}
	if bound := driftFindingsBound(t); int64(len(categories)) > bound {
		t.Fatalf("the drift vocabulary has %d categories and status.target.driftFindings holds %d, so a report "+
			"that names every category no longer publishes", len(categories), bound)
	}

	namespace := newNamespace(t, "schema-every-category")
	schema := schemaBase(namespace)()
	if err := api.Create(context.Background(), schema); err != nil {
		t.Fatalf("store PtahSchema %s: %v", schema.GetName(), err)
	}
	summaries := make([]any, len(categories))
	for index, category := range categories {
		summaries[index] = finding(category)
	}
	observed := reread(t, schema)
	set(t, observed, map[string]any{
		"driftFindingCount": int64(len(categories)),
		"driftFindings":     summaries,
	}, "status", "target")
	if err := api.Status().Update(context.Background(), observed, client.DryRunAll); err != nil {
		t.Fatalf("the API server refused every category summarized once on PtahSchema %s: %v", schema.GetName(), err)
	}
}

// driftFindings reads status.target.driftFindings out of the CRD the API
// server installed, rather than out of a copy here that could drift from it.
func driftFindings(t *testing.T) apiextensionsv1.JSONSchemaProps {
	t.Helper()
	for _, crd := range plane.Environment.CRDs {
		if crd.Name != "ptahschemas.operator.ptah.run" {
			continue
		}
		for _, version := range crd.Spec.Versions {
			if version.Storage {
				return version.Schema.OpenAPIV3Schema.Properties["status"].Properties["target"].Properties["driftFindings"]
			}
		}
	}
	t.Fatal("the PtahSchema CRD is not among the installed CRDs")
	return apiextensionsv1.JSONSchemaProps{}
}

// The name a migration records in the database's log sits in the claim, bounded
// by the column it ends up in and held to the form the encoder writes. The stored
// rows are read back, so pruning would fail them as well as a refusal would.
func TestPtahMigrationClaimBoundsTheActorItRecords(t *testing.T) {
	plane.Require(t)
	t.Parallel()

	namespace := newNamespace(t, "migration-actor")
	migration := migrationBase(namespace)()
	if err := api.Create(context.Background(), migration); err != nil {
		t.Fatalf("store PtahMigration %s: %v", migration.GetName(), err)
	}
	digest := "sha256:" + strings.Repeat("a", 64)
	claim := func(actor string) map[string]any {
		return map[string]any{
			"type": "Apply", "id": digest, "inputFingerprint": digest, "jobName": "ptah-m-apply-orders",
			"startedAt": "2026-11-06T12:00:00Z", "attempt": int64(1),
			"executionBindingID": "v1-" + strings.Repeat("b", 32), "actor": actor,
		}
	}

	for _, actor := range []string{
		"kubernetes-admin",
		"oidc:Jos%C3%A9 Garc%C3%ADa %24(HOME)",
		"system:ptah-operator:apply-always:team-a/orders",
		strings.Repeat("a", 256),
		strings.Repeat("a", 247) + "%C3%A9...",
	} {
		stored := reread(t, migration)
		set(t, stored, claim(actor), "status", "activeOperation")
		if err := api.Status().Update(context.Background(), stored); err != nil {
			t.Fatalf("the status refused the actor %q: %v", actor, err)
		}
		got, _, err := unstructured.NestedString(reread(t, migration).Object, "status", "activeOperation", "actor")
		if err != nil || got != actor {
			t.Fatalf("the claim read back actor %q (%v), want %q", got, err, actor)
		}
	}

	for _, test := range []struct {
		name  string
		actor string
		want  string
	}{
		{"one character over the column", strings.Repeat("a", 257), "Too long"},
		{"a variable reference the kubelet would expand", "oidc:$(HOME)", "should match"},
		{"a name that was not encoded", "oidc:José García", "should match"},
		{"a line break", "some\none", "should match"},
		{"a percent sign that opens no escape", "50%off", "should match"},
		{"an escape cut in half", "oidc:Jos%C3%A", "should match"},
		{"a lowercase escape", "oidc:Jos%c3%a9", "should match"},
		{"an escape of a byte that stays as it stands", "%41", "should match"},
	} {
		t.Run(test.name, func(t *testing.T) {
			refused := reread(t, migration)
			set(t, refused, claim(test.actor), "status", "activeOperation")
			err := api.Status().Update(context.Background(), refused, client.DryRunAll)
			if mismatch := refusalMismatch(err, cause{"status.activeOperation.actor", test.want}); mismatch != nil {
				t.Error(mismatch)
			}
		})
	}
}

// driftFindingsBound is the most summaries status.target.driftFindings holds.
func driftFindingsBound(t *testing.T) int64 {
	t.Helper()
	findings := driftFindings(t)
	if findings.MaxItems == nil {
		t.Fatal("status.target.driftFindings declares no maxItems")
	}
	return *findings.MaxItems
}

func TestPtahMigrationPlanStatusKeysConditionsByType(t *testing.T) {
	plane.Require(t)
	t.Parallel()

	namespace := newNamespace(t, "migration-plan-status")
	plan := resource("PtahMigrationPlan", namespace, "ptah-mplan-19581e27de7ced00ff1ce50b", migrationPlanSpec())
	if err := api.Create(context.Background(), plan); err != nil {
		t.Fatalf("store PtahMigrationPlan %s: %v", plan.GetName(), err)
	}
	condition := map[string]any{
		"type": "Published", "status": "True", "reason": "ChunksPublished",
		"message": "", "lastTransitionTime": "2026-09-20T09:12:45Z",
	}

	observed := reread(t, plan)
	set(t, observed, []any{condition, merged(condition, map[string]any{"status": "False"})}, "status", "conditions")
	err := api.Status().Update(context.Background(), observed, client.DryRunAll)
	if mismatch := refusalMismatch(err, cause{"status.conditions[1]", "Duplicate value"}); mismatch != nil {
		t.Errorf("two Published conditions on PtahMigrationPlan %s: %v", plan.GetName(), mismatch)
	}

	observed = reread(t, plan)
	set(t, observed, []any{merged(condition, map[string]any{"reason": "chunks published"})}, "status", "conditions")
	err = api.Status().Update(context.Background(), observed, client.DryRunAll)
	if mismatch := refusalMismatch(err, cause{"status.conditions[0].reason", "should match"}); mismatch != nil {
		t.Errorf("a reason with a space on PtahMigrationPlan %s: %v", plan.GetName(), mismatch)
	}

	observed = reread(t, plan)
	set(t, observed, []any{condition}, "status", "conditions")
	if err := api.Status().Update(context.Background(), observed); err != nil {
		t.Fatalf("the API server refused one well-formed condition on PtahMigrationPlan %s: %v", plan.GetName(), err)
	}
	if conditions, _, _ := unstructured.NestedSlice(reread(t, plan).Object, "status", "conditions"); len(conditions) != 1 {
		t.Fatalf("PtahMigrationPlan %s stored %d conditions, want 1", plan.GetName(), len(conditions))
	}
}
