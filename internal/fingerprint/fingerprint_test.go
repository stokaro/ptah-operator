package fingerprint_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/stokaro/ptah-operator/internal/fingerprint"
)

func TestNormalizeSet(t *testing.T) {
	t.Parallel()

	got := fingerprint.NormalizeSet([]string{" b ", "a", "", "b", "a"})
	want := []string{"a", "b"}
	if len(got) != len(want) {
		t.Fatalf("NormalizeSet() = %#v, want %#v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("NormalizeSet() = %#v, want %#v", got, want)
		}
	}
}

// Every spelling the digests fold reads as its family, and the API names that
// family PostgreSQL or MySQL. A spelling of no family comes back as it was
// given, so whatever compares it still refuses it.
func TestDatabaseEngineFamilyFoldsEverySpellingTheDigestsFold(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		engine, family, name string
		runs                 bool
	}{
		{"PostgreSQL", "postgresql", "PostgreSQL", true},
		{"postgres", "postgresql", "PostgreSQL", true},
		{"postgresql", "postgresql", "PostgreSQL", true},
		{"pgx", "postgresql", "PostgreSQL", true},
		{"PGX", "postgresql", "PostgreSQL", true},
		{"MySQL", "mysql", "MySQL", true},
		{"mysql", "mysql", "MySQL", true},
		{"mariadb", "mysql", "MySQL", true},
		{"MariaDB", "mysql", "MySQL", true},
		{"Oracle", "Oracle", "Oracle", false},
		{"sqlite", "sqlite", "sqlite", false},
		{"", "", "", false},
	} {
		t.Run(test.engine, func(t *testing.T) {
			t.Parallel()
			if got := fingerprint.DatabaseEngineFamily(test.engine); got != test.family {
				t.Errorf("DatabaseEngineFamily(%q) = %q, want %q", test.engine, got, test.family)
			}
			if got := fingerprint.DatabaseEngineName(test.engine); got != test.name {
				t.Errorf("DatabaseEngineName(%q) = %q, want %q", test.engine, got, test.name)
			}
			canonical, err := fingerprint.CanonicalDatabaseEngine(test.engine)
			if (err == nil) != test.runs || test.runs && canonical != test.family {
				t.Errorf("CanonicalDatabaseEngine(%q) = %q, %v; want the family %q when the spelling runs (%t)",
					test.engine, canonical, err, test.family, test.runs)
			}
		})
	}
}

func TestDatabaseCoordinationDigestBindsEngineNamespaceAndExactKey(t *testing.T) {
	t.Parallel()

	postgres, err := fingerprint.DatabaseCoordinationDigest("PostgreSQL", "payments", "prod/payments-primary")
	if err != nil {
		t.Fatal(err)
	}
	for _, alias := range []string{"postgres", "postgresql", "pgx"} {
		aliasDigest, err := fingerprint.DatabaseCoordinationDigest(alias, "payments", "prod/payments-primary")
		if err != nil {
			t.Fatal(err)
		}
		if aliasDigest != postgres {
			t.Fatalf("engine alias %q produced %q, want %q", alias, aliasDigest, postgres)
		}
	}

	mysql, err := fingerprint.DatabaseCoordinationDigest("MySQL", "payments", "prod/payments-primary")
	if err != nil {
		t.Fatal(err)
	}
	otherKey, err := fingerprint.DatabaseCoordinationDigest("PostgreSQL", "payments", "prod/payments-replica")
	if err != nil {
		t.Fatal(err)
	}
	if mysql == postgres || otherKey == postgres {
		t.Fatal("engine or exact coordination-key change retained the digest")
	}
	if strings.Contains(postgres, "payments-primary") {
		t.Fatal("coordination digest exposed the plaintext key")
	}
}

// The attack a coordination key used to allow: anybody who could create a
// resource in another namespace wrote the same key and joined the realm. The
// namespace is part of the identity, so the same string elsewhere is another
// realm, another census and another Lease.
func TestTheSameKeyInAnotherNamespaceIsAnotherRealm(t *testing.T) {
	t.Parallel()

	owner, err := fingerprint.DatabaseCoordinationDigest("PostgreSQL", "team-a", "orders")
	if err != nil {
		t.Fatal(err)
	}
	intruder, err := fingerprint.DatabaseCoordinationDigest("PostgreSQL", "team-b", "orders")
	if err != nil {
		t.Fatal(err)
	}
	if intruder == owner {
		t.Fatal("a key written in another namespace named the same realm")
	}
	// A key cannot spell its way into another namespace either: the
	// namespace is a field of its own, not a prefix of the key.
	spelled, err := fingerprint.DatabaseCoordinationDigest("PostgreSQL", "team-b", "team-a/orders")
	if err != nil {
		t.Fatal(err)
	}
	if spelled == owner {
		t.Fatal("a key that spells another namespace named that namespace's realm")
	}
}

func TestDatabaseCoordinationDigestRejectsNonCanonicalKeyOrNamespace(t *testing.T) {
	t.Parallel()

	for _, key := range []string{"", " production", "production ", "Production", "prod key", strings.Repeat("a", 254)} {
		if _, err := fingerprint.DatabaseCoordinationDigest("PostgreSQL", "payments", key); err == nil {
			t.Fatalf("DatabaseCoordinationDigest accepted %q", key)
		}
	}
	for _, namespace := range []string{"", "Payments", "team/a", "-team", strings.Repeat("a", 64)} {
		if _, err := fingerprint.DatabaseCoordinationDigest("PostgreSQL", namespace, "production"); err == nil {
			t.Fatalf("DatabaseCoordinationDigest accepted namespace %q", namespace)
		}
	}
	if _, err := fingerprint.DatabaseCoordinationDigest("SQLite", "payments", "production"); err == nil {
		t.Fatal("DatabaseCoordinationDigest accepted an unsupported engine")
	}
}

// A realm is named once, at cluster scope, and every namespace it admits
// derives the same identity from it -- which no namespace key can derive.
func TestDatabaseRealmDigestIsOneIdentityNoKeyReaches(t *testing.T) {
	t.Parallel()

	realm, err := fingerprint.DatabaseRealmDigest("PostgreSQL", "orders-primary")
	if err != nil {
		t.Fatal(err)
	}
	alias, err := fingerprint.DatabaseRealmDigest("postgres", "orders-primary")
	if err != nil {
		t.Fatal(err)
	}
	if alias != realm {
		t.Fatalf("engine alias produced %q, want %q", alias, realm)
	}
	mysql, err := fingerprint.DatabaseRealmDigest("MySQL", "orders-primary")
	if err != nil {
		t.Fatal(err)
	}
	other, err := fingerprint.DatabaseRealmDigest("PostgreSQL", "orders-replica")
	if err != nil {
		t.Fatal(err)
	}
	if mysql == realm || other == realm {
		t.Fatal("engine or realm name change retained the digest")
	}
	for _, namespace := range []string{"orders-primary", "default", "team-a"} {
		key, err := fingerprint.DatabaseCoordinationDigest("PostgreSQL", namespace, "orders-primary")
		if err != nil {
			t.Fatal(err)
		}
		if key == realm {
			t.Fatalf("the key orders-primary in namespace %s derived the realm's digest", namespace)
		}
	}

	for _, name := range []string{"", "Orders", "orders/primary", "orders_primary", "-orders", strings.Repeat("a", 254)} {
		if _, err := fingerprint.DatabaseRealmDigest("PostgreSQL", name); err == nil {
			t.Fatalf("DatabaseRealmDigest accepted %q", name)
		}
	}
	if _, err := fingerprint.DatabaseRealmDigest("SQLite", "orders-primary"); err == nil {
		t.Fatal("DatabaseRealmDigest accepted an unsupported engine")
	}
}

func TestPlanBindingEveryInputInvalidatesFingerprint(t *testing.T) {
	t.Parallel()

	base := completePlanBinding()
	want, err := base.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}

	mutations := map[string]func(*fingerprint.PlanBinding){
		"SchemaUID":                func(v *fingerprint.PlanBinding) { v.SchemaUID += "-new" },
		"PlanContentDigest":        func(v *fingerprint.PlanBinding) { v.PlanContentDigest += "-new" },
		"ArtifactDigest":           func(v *fingerprint.PlanBinding) { v.ArtifactDigest += "-new" },
		"CoordinationDigest":       func(v *fingerprint.PlanBinding) { v.CoordinationDigest += "-new" },
		"TargetIdentityDigest":     func(v *fingerprint.PlanBinding) { v.TargetIdentityDigest += "-new" },
		"ActualStateFingerprint":   func(v *fingerprint.PlanBinding) { v.ActualStateFingerprint += "-new" },
		"DesiredStateFingerprint":  func(v *fingerprint.PlanBinding) { v.DesiredStateFingerprint += "-new" },
		"PolicyFingerprint":        func(v *fingerprint.PlanBinding) { v.PolicyFingerprint += "-new" },
		"VerificationPolicyUID":    func(v *fingerprint.PlanBinding) { v.VerificationPolicyUID += "-new" },
		"VerificationPolicyDigest": func(v *fingerprint.PlanBinding) { v.VerificationPolicyDigest += "-new" },
		"ExecutionBindingID":       func(v *fingerprint.PlanBinding) { v.ExecutionBindingID = "v1-44444444444444444444444444444444" },
		"ControllerStateVersion":   func(v *fingerprint.PlanBinding) { v.ControllerStateVersion++ },
		"PtahVersion":              func(v *fingerprint.PlanBinding) { v.PtahVersion += "-new" },
		"ExecutorImage":            func(v *fingerprint.PlanBinding) { v.ExecutorImage += "-new" },
		"RunnerProtocolVersion":    func(v *fingerprint.PlanBinding) { v.RunnerProtocolVersion++ },
		"Destructive":              func(v *fingerprint.PlanBinding) { v.Destructive = !v.Destructive },
		"PrivilegeChanges": func(v *fingerprint.PlanBinding) {
			v.PrivilegeChanges = append(append([]string(nil), v.PrivilegeChanges...), "Role")
		},
		"StatementCount": func(v *fingerprint.PlanBinding) { v.StatementCount++ },
		// A version 1 binding has no source, so the case turns it into the
		// version 2 binding of the same plan. TestPlanBindingHoldsTheSourceToItsContract
		// changes each source field of a version 2 binding.
		"Source": func(v *fingerprint.PlanBinding) { *v = completeSourcePlanBinding() },
	}
	// Keyed by field name, and checked against the type: a field added to the
	// binding with no case here fails instead of going unmeasured. Prose keys
	// read better and cannot be checked against anything.
	bindingType := reflect.TypeOf(fingerprint.PlanBinding{})
	for index := range bindingType.NumField() {
		name := bindingType.Field(index).Name
		if name == "ContractVersion" {
			// Not an input: it is the contract these fields are read under,
			// and ValidatePlanContractVersion is what holds it.
			continue
		}
		if _, declared := mutations[name]; !declared {
			t.Fatalf("no case mutates %s, so nothing here says whether it is inside the fingerprint", name)
		}
	}
	for name, mutate := range mutations {
		name, mutate := name, mutate
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			changed := base
			mutate(&changed)
			got, err := changed.Fingerprint()
			if err != nil {
				t.Fatal(err)
			}
			if got == want {
				t.Fatalf("mutation %q did not change fingerprint %s", name, got)
			}
		})
	}
}

// TestPlanBindingReadsPrivilegeChangesAsASet holds the privilege kinds to what
// they mean: which kinds of authority the plan changes. The order the
// classifier found them in, and a kind found twice, change nothing; a kind
// dropped does.
func TestPlanBindingReadsPrivilegeChangesAsASet(t *testing.T) {
	t.Parallel()

	base := completePlanBinding()
	base.PrivilegeChanges = []string{"Grant", "Role"}
	want, err := base.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	for name, kinds := range map[string][]string{
		"reordered":  {"Role", "Grant"},
		"duplicated": {"Grant", "Role", "Grant"},
	} {
		same := base
		same.PrivilegeChanges = kinds
		got, err := same.Fingerprint()
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("%s privilege kinds changed the fingerprint", name)
		}
	}
	for name, kinds := range map[string][]string{
		"one kind dropped": {"Grant"},
		"none":             nil,
	} {
		other := base
		other.PrivilegeChanges = kinds
		got, err := other.Fingerprint()
		if err != nil {
			t.Fatal(err)
		}
		if got == want {
			t.Errorf("%s privilege kinds kept the fingerprint", name)
		}
	}
	if len(base.PrivilegeChanges) != 2 || base.PrivilegeChanges[0] != "Grant" || base.PrivilegeChanges[1] != "Role" {
		t.Fatalf("Fingerprint() rewrote the caller's slice: %v", base.PrivilegeChanges)
	}

	empty := completePlanBinding()
	empty.StatementCount = 0
	if _, err := empty.Fingerprint(); err == nil {
		t.Fatal("Fingerprint() accepted a plan with no statements")
	}
}

// TestPlanBindingLeavesTheManagerOut holds the binding to what decides a plan's
// meaning when it runs. The manager's image and revision, and the runner image
// built beside it, change with every release of the operator; a fingerprint
// that held them would retire every pending approval on a patch release. The
// runner's enforcement is bound through RunnerProtocolVersion instead.
func TestPlanBindingLeavesTheManagerOut(t *testing.T) {
	t.Parallel()

	bindingType := reflect.TypeOf(fingerprint.PlanBinding{})
	for _, name := range []string{"ControllerImage", "ControllerRevision", "RunnerImage"} {
		if _, found := bindingType.FieldByName(name); found {
			t.Errorf("PlanBinding carries %s, so a manager release would change every plan's fingerprint", name)
		}
	}
	for _, name := range []string{"ControllerStateVersion", "PtahVersion", "ExecutorImage", "RunnerProtocolVersion"} {
		if _, found := bindingType.FieldByName(name); !found {
			t.Errorf("PlanBinding lost %s, which decides what the plan means when it runs", name)
		}
	}
}

// TestPlanBindingAcceptsOnlyTheCurrentContract pins the one plan contract this
// manager reads. Every other version is refused before any field is looked at,
// so a plan of any other contract is never given an identity under today's
// approval semantics.
func TestPlanBindingAcceptsOnlyTheContractsItWrites(t *testing.T) {
	t.Parallel()

	current := completePlanBinding()
	got, err := current.Fingerprint()
	if err != nil {
		t.Fatalf("current binding: %v", err)
	}
	// The digest is also computed outside Go, by the acceptance fixtures, so a
	// change to the encoding has to show up here first.
	if got != currentPlanBindingFingerprint {
		t.Fatalf("current fingerprint = %q, want %q", got, currentPlanBindingFingerprint)
	}

	for _, version := range []int32{fingerprint.CurrentPlanContractVersion - 1, fingerprint.SourcePlanContractVersion + 1} {
		other := current
		other.ContractVersion = version
		if _, err := other.Fingerprint(); err == nil || !strings.Contains(err.Error(), "unsupported plan contract version") {
			t.Fatalf("contract version %d error = %v, want unsupported-version refusal", version, err)
		}
		if err := fingerprint.ValidatePlanContractVersion(version); err == nil {
			t.Fatalf("ValidatePlanContractVersion(%d) accepted a version this manager does not write", version)
		}
	}
	if err := fingerprint.ValidatePlanContractVersion(fingerprint.SourcePlanContractVersion); err != nil {
		t.Fatalf("ValidatePlanContractVersion(source): %v", err)
	}
	if err := fingerprint.ValidatePlanContractVersion(fingerprint.CurrentPlanContractVersion); err != nil {
		t.Fatalf("ValidatePlanContractVersion(current): %v", err)
	}

	for name, test := range map[string]struct {
		mutate func(*fingerprint.PlanBinding)
		want   string
	}{
		"malformed execution epoch": {
			mutate: func(b *fingerprint.PlanBinding) { b.ExecutionBindingID = "retired-epoch" },
			want:   "valid execution binding ID",
		},
		"negative state version": {
			mutate: func(b *fingerprint.PlanBinding) { b.ControllerStateVersion = -1 },
			want:   "controller state version",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			binding := completePlanBinding()
			test.mutate(&binding)
			if _, err := binding.Fingerprint(); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want a refusal naming %q", err, test.want)
			}
		})
	}
}

const currentPlanBindingFingerprint = "sha256:1a17fdf1e6ce784125fbddb5913fa46164af6bbb35a484cddb1a703e28760cb1"

func TestOperationIDIgnoresMapInsertionOrder(t *testing.T) {
	t.Parallel()

	a, err := (fingerprint.OperationInput{
		ContractVersion: 1,
		SchemaUID:       "uid",
		Operation:       "Observe",
		Inputs:          map[string]any{"a": 1, "b": 2},
	}).ID()
	if err != nil {
		t.Fatal(err)
	}
	b, err := (fingerprint.OperationInput{
		ContractVersion: 1,
		SchemaUID:       "uid",
		Operation:       "Observe",
		Inputs:          map[string]any{"b": 2, "a": 1},
	}).ID()
	if err != nil {
		t.Fatal(err)
	}
	if a != b {
		t.Fatalf("map insertion order changed operation ID: %s != %s", a, b)
	}
}

// TestPlanBindingRefusesAnIncompleteBinding is the other half of the contract
// above, and it has the same blind spot to close: the requirements are a map,
// so one empty field exercises the whole loop and an entry that goes missing is
// invisible to coverage. Three could be deleted with every package green.
//
// A binding with a hole in it must not be given an identity. An empty policy
// fingerprint, say, would let two plans decided under different policies -- one
// of which failed to produce one -- share the digest an approval names.
func TestPlanBindingRefusesAnIncompleteBinding(t *testing.T) {
	t.Parallel()

	// A plan that is not destructive and changes no privilege is the common
	// case, so the zero value of these two is a reading, not a gap. Each
	// contract version also leaves out the fields the other one binds.
	for version, absent := range map[string]map[string]bool{
		"artifact": {"Destructive": true, "PrivilegeChanges": true, "Source": true},
		"source": {
			"Destructive": true, "PrivilegeChanges": true,
			"ArtifactDigest": true, "VerificationPolicyUID": true, "VerificationPolicyDigest": true,
		},
	} {
		bindingType := reflect.TypeOf(fingerprint.PlanBinding{})
		checked := 0
		for index := range bindingType.NumField() {
			field := bindingType.Field(index)
			if absent[field.Name] {
				continue
			}
			checked++
			t.Run(version+"/"+field.Name, func(t *testing.T) {
				t.Parallel()

				binding := completePlanBinding()
				if version == "source" {
					binding = completeSourcePlanBinding()
				}
				if _, err := binding.Fingerprint(); err != nil {
					t.Fatalf("the complete binding was refused: %v", err)
				}
				reflect.ValueOf(&binding).Elem().Field(index).Set(reflect.Zero(field.Type))
				if _, err := binding.Fingerprint(); err == nil {
					t.Fatalf("a binding with no %s was given a fingerprint", field.Name)
				}
			})
		}
		if checked < 15 {
			t.Fatalf("%s: checked %d fields", version, checked)
		}
	}
}

// A version 2 plan binds its source in place of the artifact and the policy,
// and a binding that mixes the two contracts has no identity.
func TestPlanBindingHoldsTheSourceToItsContract(t *testing.T) {
	t.Parallel()

	source := completeSourcePlanBinding()
	digest, err := source.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	artifact, err := completePlanBinding().Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if digest == artifact {
		t.Fatal("a source plan and an artifact plan share a fingerprint")
	}
	for name, mutate := range map[string]func(*fingerprint.PlanBinding){
		"source on version 1":          func(b *fingerprint.PlanBinding) { b.ContractVersion = fingerprint.CurrentPlanContractVersion },
		"artifact digest on version 2": func(b *fingerprint.PlanBinding) { b.ArtifactDigest = "sha256:artifact" },
		"policy UID on version 2":      func(b *fingerprint.PlanBinding) { b.VerificationPolicyUID = "uid" },
		"policy digest on version 2":   func(b *fingerprint.PlanBinding) { b.VerificationPolicyDigest = "sha256:policy" },
		"no source kind":               func(b *fingerprint.PlanBinding) { b.Source.Kind = "" },
		"no source revision":           func(b *fingerprint.PlanBinding) { b.Source.Revision = "" },
		"no content digest":            func(b *fingerprint.PlanBinding) { b.Source.ContentDigest = "" },
		"version 3":                    func(b *fingerprint.PlanBinding) { b.ContractVersion = 3 },
	} {
		binding := completeSourcePlanBinding()
		mutate(&binding)
		if _, err := binding.Fingerprint(); err == nil {
			t.Errorf("%s was given a fingerprint", name)
		}
	}
	for name, mutate := range map[string]func(*fingerprint.PlanBinding){
		"revision":       func(b *fingerprint.PlanBinding) { b.Source.Revision = "another-uid" },
		"content digest": func(b *fingerprint.PlanBinding) { b.Source.ContentDigest = "sha256:other" },
	} {
		binding := completeSourcePlanBinding()
		mutate(&binding)
		other, err := binding.Fingerprint()
		if err != nil || other == digest {
			t.Errorf("another %s kept the fingerprint: %v", name, err)
		}
	}
}

func completeSourcePlanBinding() fingerprint.PlanBinding {
	binding := completePlanBinding()
	binding.ContractVersion = fingerprint.SourcePlanContractVersion
	binding.ArtifactDigest = ""
	binding.VerificationPolicyUID = ""
	binding.VerificationPolicyDigest = ""
	binding.Source = &fingerprint.PlanSource{Kind: "ConfigMap", Revision: "configmap-uid", ContentDigest: "sha256:content"}
	return binding
}

// completePlanBinding is a binding every check accepts, which is what makes a
// single emptied field attributable to the check that rejects it.
func completePlanBinding() fingerprint.PlanBinding {
	return fingerprint.PlanBinding{
		ContractVersion:          fingerprint.CurrentPlanContractVersion,
		SchemaUID:                "schema-uid",
		PlanContentDigest:        "sha256:plan",
		ArtifactDigest:           "sha256:artifact",
		CoordinationDigest:       "sha256:coordination",
		TargetIdentityDigest:     "sha256:target",
		ActualStateFingerprint:   "sha256:actual",
		DesiredStateFingerprint:  "sha256:desired",
		PolicyFingerprint:        "sha256:policy",
		VerificationPolicyUID:    "verification-policy-uid",
		VerificationPolicyDigest: "sha256:verification",
		ExecutionBindingID:       "v1-33333333333333333333333333333333",
		ControllerStateVersion:   1,
		PtahVersion:              "v0.3.0",
		ExecutorImage:            "example.invalid/ptah@sha256:executor",
		RunnerProtocolVersion:    1,
		PrivilegeChanges:         []string{"Grant"},
		StatementCount:           3,
	}
}

// A sequence with no repeatable migration digests to what 0.2.15 computed for
// it, so a plan published before repeatable migrations keeps its fingerprint.
// One with a repeatable migration binds each of its fields and the order of the
// repeatable migrations, and differs from the same versions alone.
func TestMigrationSequenceDigestBindsEachRepeatableMigration(t *testing.T) {
	t.Parallel()

	entries := []fingerprint.SequenceEntry{
		{Version: 3, Checksum: "checksum-3"},
		{Version: 4, VersionKey: "4", Checksum: "checksum-4", TransactionMode: "none"},
	}
	// The digest internal/fingerprint at the 0.2.15 tag returns for entries.
	const released = "sha256:3d66c4e24465336767143c09d129efec228c094eeb4a15f4b4030ebf50dfbcee"
	versionsAlone, err := fingerprint.MigrationSequenceDigest(entries, nil)
	if err != nil {
		t.Fatal(err)
	}
	if versionsAlone != released {
		t.Fatalf("the versions alone digest to %s, and 0.2.15 digested them to %s", versionsAlone, released)
	}
	repeatables := func() []fingerprint.RepeatableEntry {
		return []fingerprint.RepeatableEntry{
			{Identity: "item_names", Checksum: "h1:" + strings.Repeat("B", 43) + "=", AppliedChecksum: "h1:" + strings.Repeat("A", 43) + "="},
			{Identity: "totals", Checksum: "h1:" + strings.Repeat("C", 43) + "="},
		}
	}
	base, err := fingerprint.MigrationSequenceDigest(entries, repeatables())
	if err != nil {
		t.Fatal(err)
	}
	if base == versionsAlone {
		t.Fatal("the repeatable migrations left the digest as the versions alone have it")
	}
	for name, mutate := range map[string]func([]fingerprint.RepeatableEntry) []fingerprint.RepeatableEntry{
		"another identity": func(r []fingerprint.RepeatableEntry) []fingerprint.RepeatableEntry { r[0].Identity = "names"; return r },
		"other content": func(r []fingerprint.RepeatableEntry) []fingerprint.RepeatableEntry {
			r[0].Checksum = "h1:" + strings.Repeat("D", 43) + "="
			return r
		},
		"another applied content": func(r []fingerprint.RepeatableEntry) []fingerprint.RepeatableEntry {
			r[0].AppliedChecksum = ""
			return r
		},
		"the other order": func(r []fingerprint.RepeatableEntry) []fingerprint.RepeatableEntry {
			return []fingerprint.RepeatableEntry{r[1], r[0]}
		},
		"one fewer": func(r []fingerprint.RepeatableEntry) []fingerprint.RepeatableEntry { return r[:1] },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			digest, err := fingerprint.MigrationSequenceDigest(entries, mutate(repeatables()))
			if err != nil {
				t.Fatal(err)
			}
			if digest == base {
				t.Fatalf("a sequence with %s digests to the same value", name)
			}
		})
	}
	alone, err := fingerprint.MigrationSequenceDigest(nil, repeatables())
	if err != nil || alone == base {
		t.Fatalf("the repeatable migrations alone digest to %s (%v), as with the versions", alone, err)
	}
	if _, err := fingerprint.MigrationSequenceDigest(nil, nil); err == nil {
		t.Fatal("an empty sequence was digested")
	}
}
