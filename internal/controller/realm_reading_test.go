package controller

import (
	"context"
	"fmt"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/realmcensus"
	"github.com/stokaro/ptah-operator/internal/realmview"
)

// realmMigration is a migration in namespace that names realm.
func realmMigration(namespace, name, realm string, shared bool) *operatorv1alpha1.PtahMigration {
	migration := realmBoundMigrationFixture(realm, shared)
	migration.Namespace, migration.Name = namespace, name
	migration.UID = types.UID("migration-" + namespace + "-" + name)
	return migration
}

// keyMigration is a migration in namespace that claims a coordination key.
func keyMigration(namespace, name, key string, shared bool) *operatorv1alpha1.PtahMigration {
	migration := migrationFixture()
	migration.Namespace, migration.Name = namespace, name
	migration.UID = types.UID("migration-" + namespace + "-" + name)
	migration.Spec.Target.CoordinationKey = key
	migration.Spec.Target.SharedRealm = shared
	return migration
}

func suspendedSchema(schema *operatorv1alpha1.PtahSchema) *operatorv1alpha1.PtahSchema {
	schema.Spec.Suspend = true
	return schema
}

func beingDeleted(migration *operatorv1alpha1.PtahMigration) *operatorv1alpha1.PtahMigration {
	removal := metav1.NewTime(time.Now())
	migration.DeletionTimestamp = &removal
	migration.Finalizers = []string{"example.invalid/retain"}
	return migration
}

func withEngine(schema *operatorv1alpha1.PtahSchema, engine operatorv1alpha1.DatabaseEngine) *operatorv1alpha1.PtahSchema {
	schema.Spec.Target.Engine = engine
	return schema
}

func migrationWithEngine(migration *operatorv1alpha1.PtahMigration, engine operatorv1alpha1.DatabaseEngine) *operatorv1alpha1.PtahMigration {
	migration.Spec.Target.Engine = engine
	return migration
}

func realmWithEngine(realm *operatorv1alpha1.PtahRealm, engine operatorv1alpha1.DatabaseEngine) *operatorv1alpha1.PtahRealm {
	realm.Spec.Engine = engine
	return realm
}

// kubectl ptah realm prints the census the controller takes. For every
// resource that names a realm and runs, the census the controller takes for
// it and the one the plugin reads agree on the same objects: the same refusal,
// and for a resource the realm admits, the same counts and the same verdict.
// The plugin reads the API server across all namespaces and the controller
// reads only the namespaces a realm lists through its index, so this is where
// the two readings are held to one answer.
//
// Each row declares how many running members the realm admits, which is how
// many censuses it compares, and how many members run nothing, each of which
// the plugin has to place as dormant. A comparison that reached fewer
// compared less than the row claims: a census both readings refuse to take
// agrees on nothing.
func TestTheRealmViewAgreesWithTheControllerCensus(t *testing.T) {
	t.Parallel()
	const name = "orders-primary"
	for _, test := range []struct {
		name    string
		target  realmview.Target
		objects []client.Object
		// admitted is how many running members the realm admits, and
		// dormant how many members that name it run nothing.
		admitted, dormant int
		// standings are members the row exists for, by "Kind
		// namespace/name", and where the plugin has to place them.
		standings map[string]realmcensus.Standing
	}{
		{
			name:   "a Shared realm with an undeclared claimant and one it does not list",
			target: realmview.Target{Realm: name},
			objects: []client.Object{
				realmFixture(name, operatorv1alpha1.RealmSharingShared, "team-a", "team-b"),
				realmBoundSchemaFixture("team-a", "orders", name, true),
				realmMigration("team-b", "orders", name, false),
				realmBoundSchemaFixture("outsider", "rival", name, true),
				withEngine(realmBoundSchemaFixture("team-a", "mysql", name, true), operatorv1alpha1.DatabaseEngineMySQL),
				suspendedSchema(realmBoundSchemaFixture("team-b", "paused", name, false)),
				beingDeleted(realmMigration("team-a", "retired", name, false)),
				realmBoundSchemaFixture("team-a", "billing", "billing-primary", false),
			},
			admitted: 2,
			dormant:  2,
		},
		{
			name:   "a Shared realm every claimant declares, spelled two ways",
			target: realmview.Target{Realm: name},
			objects: []client.Object{
				realmFixture(name, operatorv1alpha1.RealmSharingShared, "team-a", "team-b"),
				withEngine(realmBoundSchemaFixture("team-a", "orders", name, true), "postgres"),
				realmMigration("team-b", "orders", name, true),
				realmBoundSchemaFixture("outsider", "rival", name, false),
			},
			admitted: 2,
		},
		{
			// Every other realm here is PostgreSQL's, so a reading that
			// derived any realm's digest for PostgreSQL would agree with the
			// controller on all of them.
			name:   "a MySQL realm, spelled two ways, and a PostgreSQL resource that names it",
			target: realmview.Target{Realm: name},
			objects: []client.Object{
				realmWithEngine(realmFixture(name, operatorv1alpha1.RealmSharingExclusive, "team-a", "team-b"), operatorv1alpha1.DatabaseEngineMySQL),
				withEngine(realmBoundSchemaFixture("team-a", "orders", name, true), "mariadb"),
				migrationWithEngine(realmMigration("team-b", "orders", name, true), operatorv1alpha1.DatabaseEngineMySQL),
				realmBoundSchemaFixture("team-b", "postgresql", name, true),
			},
			admitted: 2,
			standings: map[string]realmcensus.Standing{
				"PtahSchema team-a/orders":     realmcensus.Claimant,
				"PtahMigration team-b/orders":  realmcensus.Claimant,
				"PtahSchema team-b/postgresql": realmcensus.EngineMismatch,
			},
		},
		{
			name:   "an Exclusive realm with two declared claimants",
			target: realmview.Target{Realm: name},
			objects: []client.Object{
				realmFixture(name, operatorv1alpha1.RealmSharingExclusive, "team-a", "team-b"),
				realmBoundSchemaFixture("team-a", "orders", name, true),
				realmMigration("team-b", "orders", name, true),
			},
			admitted: 2,
		},
		{
			name:   "an Exclusive realm with one claimant",
			target: realmview.Target{Realm: name},
			objects: []client.Object{
				realmFixture(name, operatorv1alpha1.RealmSharingExclusive, "team-a"),
				realmMigration("team-a", "orders", name, false),
				realmBoundSchemaFixture("team-b", "rival", name, false),
			},
			admitted: 1,
		},
		{
			name:   "a realm nobody created",
			target: realmview.Target{Realm: name},
			objects: []client.Object{
				realmBoundSchemaFixture("team-a", "orders", name, true),
				realmMigration("team-b", "orders", name, true),
			},
		},
		{
			name:   "a coordination key",
			target: realmview.Target{Key: "team-a/orders-primary", Namespace: "team-a", Engine: operatorv1alpha1.DatabaseEnginePostgreSQL},
			objects: []client.Object{
				realmSchemaFixture("team-a", "orders", "team-a/orders-primary", true),
				keyMigration("team-a", "orders", "team-a/orders-primary", false),
				suspendedSchema(realmSchemaFixture("team-a", "paused", "team-a/orders-primary", false)),
				realmSchemaFixture("team-b", "orders", "team-a/orders-primary", false),
			},
			admitted: 2,
			dormant:  1,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			api, _ := recordingRealmClient(t, test.objects...)
			view, err := realmview.Load(context.Background(), api, test.target)
			if err != nil {
				t.Fatal(err)
			}
			if !view.Complete || !view.Census.Complete {
				t.Fatalf("the plugin's reading is incomplete against an API that refuses nothing: %+v", view.Unread)
			}

			running, admitted, dormant, placed := 0, 0, 0, 0
			for _, object := range test.objects {
				target, suspended, ok := claimantTarget(object)
				if !ok {
					continue
				}
				at := object.GetNamespace() + "/" + object.GetName()
				member, shown := viewMember(view, object)
				if names := namesRealm(test.target, object.GetNamespace(), target); names != shown {
					t.Errorf("%s names the realm: %t; the plugin shows it: %t", at, names, shown)
				}
				if !shown {
					continue
				}
				if want, declared := test.standings[member.Kind+" "+at]; declared {
					placed++
					if member.Standing != string(want) {
						t.Errorf("%s %s is placed %s, want %s", member.Kind, at, member.Standing, want)
					}
				}
				// A resource that runs nothing takes no census of its own; the
				// plugin has to say so of it, and refuse it nothing.
				if deleting := object.GetDeletionTimestamp() != nil; deleting || suspended {
					dormant++
					want := realmcensus.Suspended
					if deleting {
						want = realmcensus.Deleting
					}
					if member.Standing != string(want) || member.Counted || member.Refusal == nil || *member.Refusal != "" {
						t.Errorf("%s runs nothing and is placed %s, counted %t, refused %s",
							at, member.Standing, member.Counted, viewRefusalText(member.Refusal))
					}
					continue
				}
				running++
				verdict := censusOf(t, api, object.GetNamespace(), target)
				refusal, refused := verdict.refusal()
				if !refused {
					refusal.Reason = ""
				}
				if member.Refusal == nil || *member.Refusal != string(refusal.Reason) {
					t.Errorf("%s: the plugin says refused %s, the controller %q", at, viewRefusalText(member.Refusal), refusal.Reason)
				}
				if member.Counted != verdict.Authorized {
					t.Errorf("%s: the plugin says counted %t, the controller authorized %t", at, member.Counted, verdict.Authorized)
				}
				if !verdict.Authorized {
					continue
				}
				admitted++
				census := view.Census
				if census.Schemas != verdict.Census.Schemas || census.Migrations != verdict.Census.Migrations ||
					census.Undeclared != verdict.Census.Undeclared || census.Claimants != verdict.Census.total() {
					t.Errorf("%s: the plugin counts %+v, the controller %+v", at, census, verdict.Census)
				}
				if census.Contested == nil || *census.Contested != verdict.conflict() || census.Exclusive != verdict.Exclusive {
					t.Errorf("%s: the plugin says contested %s exclusive %t, the controller %t and %t",
						at, viewContestedText(census.Contested), census.Exclusive, verdict.conflict(), verdict.Exclusive)
				}
			}
			// A comparison that reached no member compared nothing, and one
			// that reached fewer than the row declares compared less than it
			// claims.
			if running == 0 {
				t.Fatal("no running member of the realm was compared")
			}
			if admitted != test.admitted || dormant != test.dormant || placed != len(test.standings) {
				t.Fatalf("compared %d censuses, %d dormant members and %d standings; the row declares %d, %d and %d",
					admitted, dormant, placed, test.admitted, test.dormant, len(test.standings))
			}
		})
	}
}

func viewRefusalText(refusal *string) string {
	if refusal == nil {
		return "(undecided)"
	}
	return fmt.Sprintf("%q", *refusal)
}

func viewContestedText(contested *bool) string {
	if contested == nil {
		return "(undecided)"
	}
	return fmt.Sprint(*contested)
}

// claimantTarget is the target a schema or a migration names, and whether it
// is suspended.
func claimantTarget(object client.Object) (operatorv1alpha1.DatabaseTargetSpec, bool, bool) {
	switch typed := object.(type) {
	case *operatorv1alpha1.PtahSchema:
		return typed.Spec.Target, typed.Spec.Suspend, true
	case *operatorv1alpha1.PtahMigration:
		return typed.Spec.Target, typed.Spec.Suspend, true
	}
	return operatorv1alpha1.DatabaseTargetSpec{}, false, false
}

// namesRealm says whether a target names the realm asked for, written out
// rather than read from the census the comparison is about. Every fixture
// key's engine is PostgreSQL.
func namesRealm(realm realmview.Target, namespace string, target operatorv1alpha1.DatabaseTargetSpec) bool {
	if realm.Realm != "" {
		return target.RealmRef != nil && target.RealmRef.Name == realm.Realm
	}
	return namespace == realm.Namespace && target.CoordinationKey == realm.Key && target.Engine == realm.Engine
}

func viewMember(view realmview.View, object client.Object) (realmview.Member, bool) {
	kind := "PtahSchema"
	if _, migration := object.(*operatorv1alpha1.PtahMigration); migration {
		kind = "PtahMigration"
	}
	for _, member := range view.Members {
		if member.Kind == kind && member.Namespace == object.GetNamespace() && member.Name == object.GetName() {
			return member, true
		}
	}
	return realmview.Member{}, false
}
