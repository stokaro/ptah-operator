package realmcensus_test

import (
	"testing"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/realmcensus"
)

// placement is where one member is expected to stand.
type placement struct {
	namespace, name string
	standing        realmcensus.Standing
	counted         bool
	refusal         operatorv1alpha1.ConditionReason
}

func requirePlaced(t *testing.T, reading realmcensus.Reading, want []placement) {
	t.Helper()
	if len(reading.Members) != len(want) {
		t.Fatalf("the reading placed %d members, want %d: %+v", len(reading.Members), len(want), reading.Members)
	}
	for index, member := range reading.Members {
		expected := want[index]
		if member.Namespace != expected.namespace || member.Name != expected.name ||
			member.Standing != expected.standing || member.Counted != expected.counted {
			t.Errorf("member %d = %s/%s %s counted %t, want %s/%s %s counted %t", index,
				member.Namespace, member.Name, member.Standing, member.Counted,
				expected.namespace, expected.name, expected.standing, expected.counted)
		}
		if got := reading.Refusal(member); got != expected.refusal {
			t.Errorf("%s/%s is refused %q, want %q", member.Namespace, member.Name, got, expected.refusal)
		}
	}
}

// A PtahRealm's reading places every resource that names it: the ones it
// counts, the ones it refuses and why, and the ones that run nothing. A
// resource that names another realm is not in it.
func TestOfRealmPlacesEveryResourceThatNamesTheRealm(t *testing.T) {
	t.Parallel()
	mysql := named(realmcensus.Migration, "team-a", "mysql", realmName, true)
	mysql.Target.Engine = operatorv1alpha1.DatabaseEngineMySQL
	// Suspension is decided before the census, so a suspended resource in a
	// namespace the realm does not list is dormant, not refused.
	pausedOutside := named(realmcensus.Schema, "outsider", "paused", realmName, false)
	pausedOutside.Suspended = true
	retiring := named(realmcensus.Schema, "team-b", "retiring", realmName, false)
	retiring.Deleting, retiring.Suspended = true, true
	members := []realmcensus.Member{
		named(realmcensus.Schema, "team-a", "orders", realmName, true),
		named(realmcensus.Migration, "team-b", "orders", realmName, false),
		named(realmcensus.Schema, "outsider", "rival", realmName, false),
		mysql,
		pausedOutside,
		retiring,
		named(realmcensus.Schema, "team-a", "billing", "billing-primary", false),
		keyed(realmcensus.Schema, "team-a", "keyed", realmName, false),
	}

	reading := realmcensus.OfRealm(realmName, realm(operatorv1alpha1.RealmSharingShared, "team-a", "team-b"), members)
	if want := (realmcensus.Census{Schemas: 1, Migrations: 1, Undeclared: 1}); reading.Census != want {
		t.Fatalf("census = %+v, want %+v", reading.Census, want)
	}
	if reading.Exclusive || !reading.Contested() {
		t.Fatalf("a Shared realm with an undeclared claimant: exclusive %t, contested %t", reading.Exclusive, reading.Contested())
	}
	requirePlaced(t, reading, []placement{
		{"team-a", "orders", realmcensus.Claimant, true, operatorv1alpha1.ReasonRealmConflict},
		{"team-b", "orders", realmcensus.Claimant, true, operatorv1alpha1.ReasonRealmConflict},
		{"outsider", "rival", realmcensus.NamespaceNotListed, false, operatorv1alpha1.ReasonRealmNotAuthorized},
		{"team-a", "mysql", realmcensus.EngineMismatch, false, operatorv1alpha1.ReasonRealmNotAuthorized},
		{"outsider", "paused", realmcensus.Suspended, false, ""},
		{"team-b", "retiring", realmcensus.Deleting, false, ""},
	})
}

// The same claimants, all declared, on a Shared realm: nobody is refused but
// the resource the realm does not list. On an Exclusive realm the declarations
// do not matter.
func TestOfRealmDecidesTheConflictByTheRealmAndTheDeclarations(t *testing.T) {
	t.Parallel()
	members := []realmcensus.Member{
		named(realmcensus.Schema, "team-a", "orders", realmName, true),
		named(realmcensus.Migration, "team-b", "orders", realmName, true),
		named(realmcensus.Schema, "outsider", "rival", realmName, false),
	}
	shared := realmcensus.OfRealm(realmName, realm(operatorv1alpha1.RealmSharingShared, "team-a", "team-b"), members)
	if shared.Contested() || shared.Census.Undeclared != 0 {
		t.Fatalf("declared claimants of a Shared realm: %+v, contested %t", shared.Census, shared.Contested())
	}
	requirePlaced(t, shared, []placement{
		{"team-a", "orders", realmcensus.Claimant, true, ""},
		{"team-b", "orders", realmcensus.Claimant, true, ""},
		{"outsider", "rival", realmcensus.NamespaceNotListed, false, operatorv1alpha1.ReasonRealmNotAuthorized},
	})

	exclusive := realmcensus.OfRealm(realmName, realm(operatorv1alpha1.RealmSharingExclusive, "team-a", "team-b"), members)
	if !exclusive.Exclusive || !exclusive.Contested() {
		t.Fatalf("two claimants of an Exclusive realm: exclusive %t, contested %t", exclusive.Exclusive, exclusive.Contested())
	}
	alone := realmcensus.OfRealm(realmName, realm(operatorv1alpha1.RealmSharingExclusive, "team-a"), members)
	if alone.Contested() || alone.Census.Total() != 1 {
		t.Fatalf("one claimant of an Exclusive realm: %+v, contested %t", alone.Census, alone.Contested())
	}
}

// A realm nobody created refuses every resource that names it and counts none.
func TestOfRealmWithoutARealmRefusesEveryone(t *testing.T) {
	t.Parallel()
	paused := named(realmcensus.Schema, "team-a", "paused", realmName, true)
	paused.Suspended = true
	reading := realmcensus.OfRealm(realmName, nil, []realmcensus.Member{
		named(realmcensus.Schema, "team-a", "orders", realmName, true),
		named(realmcensus.Migration, "team-b", "orders", realmName, true),
		paused,
	})
	if reading.Census.Total() != 0 || reading.Contested() || reading.Exclusive {
		t.Fatalf("a missing realm: %+v, exclusive %t, contested %t", reading.Census, reading.Exclusive, reading.Contested())
	}
	requirePlaced(t, reading, []placement{
		{"team-a", "orders", realmcensus.RealmNotFound, false, operatorv1alpha1.ReasonRealmNotAuthorized},
		{"team-b", "orders", realmcensus.RealmNotFound, false, operatorv1alpha1.ReasonRealmNotAuthorized},
		{"team-a", "paused", realmcensus.Suspended, false, ""},
	})
}

// A key's realm is the key in one namespace for one engine family: the same
// key elsewhere, or for another engine, is another realm.
func TestOfKeyReadsOneNamespace(t *testing.T) {
	t.Parallel()
	const key = "team-a/orders-primary"
	spelled := keyed(realmcensus.Migration, "team-a", "spelled", key, false)
	spelled.Target.Engine = "postgres"
	mysql := keyed(realmcensus.Schema, "team-a", "mysql", key, false)
	mysql.Target.Engine = operatorv1alpha1.DatabaseEngineMySQL
	paused := keyed(realmcensus.Schema, "team-a", "paused", key, false)
	paused.Suspended = true
	members := []realmcensus.Member{
		keyed(realmcensus.Schema, "team-a", "orders", key, true),
		spelled,
		keyed(realmcensus.Schema, "team-b", "orders", key, false),
		mysql,
		paused,
		keyed(realmcensus.Schema, "team-a", "billing", "team-a/billing-primary", false),
		named(realmcensus.Schema, "team-a", "named", key, false),
	}

	reading, err := realmcensus.OfKey("team-a", key, operatorv1alpha1.DatabaseEnginePostgreSQL, members)
	if err != nil {
		t.Fatal(err)
	}
	if want := (realmcensus.Census{Schemas: 1, Migrations: 1, Undeclared: 1}); reading.Census != want || reading.Exclusive {
		t.Fatalf("census = %+v exclusive %t, want %+v and not exclusive", reading.Census, reading.Exclusive, want)
	}
	requirePlaced(t, reading, []placement{
		{"team-a", "orders", realmcensus.Claimant, true, operatorv1alpha1.ReasonRealmConflict},
		{"team-a", "spelled", realmcensus.Claimant, true, operatorv1alpha1.ReasonRealmConflict},
		{"team-a", "paused", realmcensus.Suspended, false, ""},
	})

	if _, err := realmcensus.OfKey("team-a", "Not A Key", operatorv1alpha1.DatabaseEnginePostgreSQL, members); err == nil {
		t.Fatal("a key the API refuses was read as a realm")
	}
	if _, err := realmcensus.OfKey("team-a", key, "Oracle", members); err == nil {
		t.Fatal("an unsupported engine was read as a realm")
	}
}
