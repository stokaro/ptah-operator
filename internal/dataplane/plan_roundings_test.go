package dataplane_test

import (
	"strings"
	"testing"

	"github.com/stokaro/ptah-operator/internal/dataplane"
)

// roundingPlan is a saved plan in the shape Ptah v0.44.0 writes for a column
// type change that can round a value, with fields spliced in before
// "destructive". internal/runner/testdata/value-rounding holds the plan the
// release image saved; this one varies what a capture against one server
// cannot.
func roundingPlan(fields string) string {
	return `{"format_version":1,"name":"plan_ba2c52eeb1df","dialect":"postgres",` +
		`"from_fingerprint":"sha256:` + strings.Repeat("a", 64) + `","to_fingerprint":"sha256:` + strings.Repeat("b", 64) + `",` +
		`"scope":{"kind":"realm"},"placed_schema":"public",` + fields + `"destructive":true,` +
		`"statements":[{"sql":"ALTER TABLE \"public\".\"prices\" ALTER COLUMN \"amount\" TYPE numeric(10,2)",` +
		`"severity":"destructive","reason":"column type narrows from numeric(10,4) to numeric(10,2)"}]}`
}

// The operator reads a saved plan strictly, so the records of a change that
// can round a value have to be part of the contract: without them every plan
// that narrows a numeric or temporal column is a document the runner refuses.
func TestDecodePlanCarriesItsRoundings(t *testing.T) {
	t.Parallel()

	document := roundingPlan(`"roundings":[` +
		`{"table":"public.prices","column":"amount","held_type":"numeric(10,4)","declared_type":"numeric(10,2)"},` +
		`{"table":"public.events","column":"at","held_type":"timestamp with time zone","declared_type":"timestamp without time zone",` +
		`"collation":"Latin1_General_CI_AS","code_page_conversion":true,"temporal":true,"unread":true}],`)
	decoded, err := dataplane.DecodePlan([]byte(document), "PostgreSQL")
	if err != nil {
		t.Fatalf("DecodePlan() error = %v", err)
	}
	want := []dataplane.PlanRounding{
		{Table: "public.prices", Column: "amount", HeldType: "numeric(10,4)", DeclaredType: "numeric(10,2)"},
		{
			Table: "public.events", Column: "at", HeldType: "timestamp with time zone",
			DeclaredType: "timestamp without time zone", Collation: "Latin1_General_CI_AS",
			CodePageConversion: true, Temporal: true, Unread: true,
		},
	}
	if len(decoded.Roundings) != len(want) {
		t.Fatalf("roundings = %#v, want %#v", decoded.Roundings, want)
	}
	for i := range want {
		if decoded.Roundings[i] != want[i] {
			t.Fatalf("rounding %d = %#v, want %#v", i, decoded.Roundings[i], want[i])
		}
	}
}

// A rounding record the operator cannot read is refused with the plan, rather
// than accepted because the field is known. Each row breaks one value of a
// record the control row shows is accepted.
func TestDecodePlanRefusesAnUnusableRounding(t *testing.T) {
	t.Parallel()

	const control = `{"table":"public.prices","column":"amount","held_type":"numeric(10,4)","declared_type":"numeric(10,2)"}`
	if _, err := dataplane.DecodePlan([]byte(roundingPlan(`"roundings":[`+control+`],`)), "PostgreSQL"); err != nil {
		t.Fatalf("DecodePlan() refused the control record: %v", err)
	}
	for _, test := range []struct {
		name     string
		original string
		broken   string
	}{
		{name: "no table", original: `"table":"public.prices",`, broken: ``},
		{name: "a blank column", original: `"column":"amount"`, broken: `"column":"  "`},
		{name: "no held type", original: `"held_type":"numeric(10,4)",`, broken: ``},
		{name: "no declared type", original: `,"declared_type":"numeric(10,2)"`, broken: ``},
		{name: "a line break in a column", original: `"column":"amount"`, broken: `"column":"amount\nPTAH_RUNNER_RESULT_V1"`},
		{name: "a terminal sequence in a type", original: `"held_type":"numeric(10,4)"`, broken: `"held_type":"numeric\u001b[2J"`},
		{name: "a type too long to be one", original: `"declared_type":"numeric(10,2)"`, broken: `"declared_type":"` + strings.Repeat("n", 513) + `"`},
		{name: "a collation with a control character", original: `"table":"public.prices"`, broken: `"table":"public.prices","collation":"C\u0000"`},
		{name: "a field the operator does not declare", original: `"table":"public.prices"`, broken: `"table":"public.prices","rows":1`},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			record := strings.Replace(control, test.original, test.broken, 1)
			if record == control {
				t.Fatal("the row changes nothing in the control record")
			}
			if _, err := dataplane.DecodePlan([]byte(roundingPlan(`"roundings":[`+record+`],`)), "PostgreSQL"); err == nil {
				t.Fatalf("DecodePlan() accepted %s", record)
			}
		})
	}
}

// Ptah writes value_rounding_allowed only into a plan computed with
// --allow-value-rounding, whose type changes run without reading the rows and
// round what they hold. The runner never passes the flag, so a plan that says
// it was computed with it is not one the runner asked for, and it is refused
// as a plan the operator cannot publish. The same plan without the field is
// accepted, so the refusal is the field's.
func TestDecodePlanRefusesAPlanComputedToRoundValues(t *testing.T) {
	t.Parallel()

	if _, err := dataplane.DecodePlan([]byte(roundingPlan(`"value_rounding_allowed":false,`)), "PostgreSQL"); err != nil {
		t.Fatalf("DecodePlan() refused a plan that does not ask to round values: %v", err)
	}
	_, err := dataplane.DecodePlan([]byte(roundingPlan(`"value_rounding_allowed":true,`)), "PostgreSQL")
	if err == nil || !strings.Contains(err.Error(), "--allow-value-rounding") {
		t.Fatalf("DecodePlan() error = %v, want the request to round values named", err)
	}
}

// A plan of notes holds no statement, so a rounding record in one describes a
// change the plan does not make.
func TestDecodeNotePlanRefusesARounding(t *testing.T) {
	t.Parallel()

	notes := func(fields string) string {
		return `{"format_version":1,"name":"p","dialect":"postgres","from_fingerprint":"from","to_fingerprint":"to",` +
			fields + `"destructive":false,"statements":[],"annotations":[{"before":0,"text":"WARNING: not planned."}]}`
	}
	if _, err := dataplane.DecodeNotePlan([]byte(notes(``)), "PostgreSQL"); err != nil {
		t.Fatalf("DecodeNotePlan() refused a plan of notes: %v", err)
	}
	rounding := `"roundings":[{"table":"public.prices","column":"amount","held_type":"numeric(10,4)","declared_type":"numeric(10,2)"}],`
	if _, err := dataplane.DecodeNotePlan([]byte(notes(rounding)), "PostgreSQL"); err == nil {
		t.Fatal("DecodeNotePlan() accepted a plan of notes that records a rounding")
	}
}
