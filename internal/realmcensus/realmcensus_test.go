package realmcensus_test

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/fingerprint"
	"github.com/stokaro/ptah-operator/internal/realmcensus"
)

const realmName = "orders-primary"

func realm(sharing operatorv1alpha1.RealmSharing, namespaces ...string) *operatorv1alpha1.PtahRealm {
	return &operatorv1alpha1.PtahRealm{
		ObjectMeta: metav1.ObjectMeta{Name: realmName},
		Spec: operatorv1alpha1.PtahRealmSpec{
			Engine: operatorv1alpha1.DatabaseEnginePostgreSQL, Namespaces: namespaces, Sharing: sharing,
		},
	}
}

func named(kind realmcensus.Kind, namespace, name, realm string, shared bool) realmcensus.Member {
	return realmcensus.Member{
		Kind: kind, Namespace: namespace, Name: name,
		Target: operatorv1alpha1.DatabaseTargetSpec{
			Engine:      operatorv1alpha1.DatabaseEnginePostgreSQL,
			RealmRef:    &operatorv1alpha1.PtahRealmReference{Name: realm},
			SharedRealm: shared,
		},
	}
}

func keyed(kind realmcensus.Kind, namespace, name, key string, shared bool) realmcensus.Member {
	return realmcensus.Member{
		Kind: kind, Namespace: namespace, Name: name,
		Target: operatorv1alpha1.DatabaseTargetSpec{
			Engine: operatorv1alpha1.DatabaseEnginePostgreSQL, CoordinationKey: key, SharedRealm: shared,
		},
	}
}

func realmDigest(t *testing.T) string {
	t.Helper()
	digest, err := fingerprint.DatabaseRealmDigest(string(operatorv1alpha1.DatabaseEnginePostgreSQL), realmName)
	if err != nil {
		t.Fatal(err)
	}
	return digest
}

// Every way a PtahRealm refuses a claim has its own standing, and an engine is
// compared as a family, as the digest compares it.
func TestRefusalNamesWhyTheRealmRefuses(t *testing.T) {
	t.Parallel()
	unsupported := realm(operatorv1alpha1.RealmSharingShared, "team-a")
	unsupported.Spec.Engine = "Oracle"
	for _, test := range []struct {
		name      string
		realm     *operatorv1alpha1.PtahRealm
		namespace string
		engine    operatorv1alpha1.DatabaseEngine
		want      realmcensus.Standing
	}{
		{"admitted", realm(operatorv1alpha1.RealmSharingShared, "team-a"), "team-a", "PostgreSQL", ""},
		{"another spelling of the engine", realm(operatorv1alpha1.RealmSharingShared, "team-a"), "team-a", "postgres", ""},
		{"no such realm", nil, "team-a", "PostgreSQL", realmcensus.RealmNotFound},
		{"namespace not listed", realm(operatorv1alpha1.RealmSharingShared, "team-a"), "team-b", "PostgreSQL", realmcensus.NamespaceNotListed},
		{"another engine", realm(operatorv1alpha1.RealmSharingShared, "team-a"), "team-a", "MySQL", realmcensus.EngineMismatch},
		{"an engine nobody supports", realm(operatorv1alpha1.RealmSharingShared, "team-a"), "team-a", "Oracle", realmcensus.EngineMismatch},
		{"a realm of an unsupported engine", unsupported, "team-a", "PostgreSQL", realmcensus.EngineMismatch},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			got := realmcensus.Refusal(test.realm, test.namespace, test.engine)
			if got != test.want {
				t.Fatalf("Refusal = %q, want %q", got, test.want)
			}
			if admits := realmcensus.Admits(test.realm, test.namespace, test.engine); admits != (test.want == "") {
				t.Fatalf("Admits = %t beside the refusal %q", admits, got)
			}
			if got != "" && !got.Refused() {
				t.Fatalf("%q is a refusal that does not say it refuses", got)
			}
		})
	}
	for _, standing := range []realmcensus.Standing{realmcensus.Claimant, realmcensus.Suspended, realmcensus.Deleting} {
		if standing.Refused() {
			t.Errorf("%s reads as a refusal", standing)
		}
	}
}

// A census counts a member of its realm that runs, by kind, and how many of
// them have not declared the realm shared; it counts nothing else.
func TestCountAddsOnlyMembersThatClaimTheRealm(t *testing.T) {
	t.Parallel()
	digest := realmDigest(t)
	suspended := named(realmcensus.Schema, "team-a", "paused", realmName, false)
	suspended.Suspended = true
	deleting := named(realmcensus.Migration, "team-a", "retired", realmName, false)
	deleting.Deleting = true
	mysql := named(realmcensus.Schema, "team-a", "mysql", realmName, false)
	mysql.Target.Engine = operatorv1alpha1.DatabaseEngineMySQL
	unknownKind := named("PtahSomething", "team-a", "other", realmName, false)

	var census realmcensus.Census
	for _, test := range []struct {
		member realmcensus.Member
		counts bool
	}{
		{named(realmcensus.Schema, "team-a", "orders", realmName, false), true},
		{named(realmcensus.Migration, "team-b", "orders", realmName, true), true},
		{named(realmcensus.Schema, "team-a", "billing", "billing-primary", false), false},
		{keyed(realmcensus.Schema, "team-a", "keyed", realmName, false), false},
		{suspended, false},
		{deleting, false},
		{mysql, false},
		{unknownKind, false},
	} {
		if counted := census.Count(test.member, digest); counted != test.counts {
			t.Errorf("Count(%s %s/%s) = %t, want %t", test.member.Kind, test.member.Namespace, test.member.Name, counted, test.counts)
		}
	}
	if want := (realmcensus.Census{Schemas: 1, Migrations: 1, Undeclared: 1}); census != want || census.Total() != 2 {
		t.Fatalf("census = %+v (total %d), want %+v", census, census.Total(), want)
	}
}

func TestContestedIsMoreThanOneClaimantWithoutAgreement(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		census    realmcensus.Census
		exclusive bool
		want      bool
	}{
		{realmcensus.Census{}, true, false},
		{realmcensus.Census{Schemas: 1, Undeclared: 1}, true, false},
		{realmcensus.Census{Schemas: 1, Migrations: 1}, false, false},
		{realmcensus.Census{Schemas: 1, Migrations: 1}, true, true},
		{realmcensus.Census{Schemas: 2, Undeclared: 1}, false, true},
		{realmcensus.Census{Migrations: 2, Undeclared: 2}, false, true},
	} {
		if got := test.census.Contested(test.exclusive); got != test.want {
			t.Errorf("%+v, exclusive %t: Contested = %t, want %t", test.census, test.exclusive, got, test.want)
		}
	}
}

func TestExclusiveIsAnythingButShared(t *testing.T) {
	t.Parallel()
	for sharing, want := range map[operatorv1alpha1.RealmSharing]bool{
		operatorv1alpha1.RealmSharingShared:    false,
		operatorv1alpha1.RealmSharingExclusive: true,
		"Sometimes":                            true,
	} {
		if got := realmcensus.Exclusive(realm(sharing, "team-a")); got != want {
			t.Errorf("Exclusive(%q) = %t, want %t", sharing, got, want)
		}
	}
}

// The member constructors carry what the census decides by from the object.
func TestMembersCarryTheSpecAndDormancy(t *testing.T) {
	t.Parallel()
	now := metav1.Now()
	schema := &operatorv1alpha1.PtahSchema{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "orders", DeletionTimestamp: &now},
		Spec: operatorv1alpha1.PtahSchemaSpec{
			Target: operatorv1alpha1.DatabaseTargetSpec{Engine: "PostgreSQL", CoordinationKey: "k", SharedRealm: true},
		},
	}
	member := realmcensus.SchemaMember(schema)
	if member.Kind != realmcensus.Schema || member.Namespace != "team-a" || member.Name != "orders" ||
		member.Target != schema.Spec.Target || !member.Deleting || member.Suspended || !member.Dormant() {
		t.Fatalf("SchemaMember = %+v", member)
	}
	migration := &operatorv1alpha1.PtahMigration{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-b", Name: "billing"},
		Spec: operatorv1alpha1.PtahMigrationSpec{
			Target:  operatorv1alpha1.DatabaseTargetSpec{Engine: "MySQL", CoordinationKey: "k"},
			Suspend: true,
		},
	}
	member = realmcensus.MigrationMember(migration)
	if member.Kind != realmcensus.Migration || member.Namespace != "team-b" || member.Name != "billing" ||
		member.Target != migration.Spec.Target || member.Deleting || !member.Suspended || !member.Dormant() {
		t.Fatalf("MigrationMember = %+v", member)
	}
	migration.Spec.Suspend = false
	if realmcensus.MigrationMember(migration).Dormant() {
		t.Fatal("a migration that runs reads as dormant")
	}
}
