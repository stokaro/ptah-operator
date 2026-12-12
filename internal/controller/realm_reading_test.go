package controller

import (
	"context"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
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

// kubectl ptah realm prints the census the controller takes. For every
// resource that names a realm and runs, the census the controller takes for
// it and the one the plugin reads agree on the same objects: the same refusal,
// and for a resource the realm admits, the same counts and the same verdict.
// The plugin reads the API server across all namespaces and the controller
// reads only the namespaces a realm lists through its index, so this is where
// the two readings are held to one answer.
func TestTheRealmViewAgreesWithTheControllerCensus(t *testing.T) {
	t.Parallel()
	const name = "orders-primary"
	for _, test := range []struct {
		name    string
		target  realmview.Target
		objects []client.Object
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
		},
		{
			name:   "an Exclusive realm with two declared claimants",
			target: realmview.Target{Realm: name},
			objects: []client.Object{
				realmFixture(name, operatorv1alpha1.RealmSharingExclusive, "team-a", "team-b"),
				realmBoundSchemaFixture("team-a", "orders", name, true),
				realmMigration("team-b", "orders", name, true),
			},
		},
		{
			name:   "an Exclusive realm with one claimant",
			target: realmview.Target{Realm: name},
			objects: []client.Object{
				realmFixture(name, operatorv1alpha1.RealmSharingExclusive, "team-a"),
				realmMigration("team-a", "orders", name, false),
				realmBoundSchemaFixture("team-b", "rival", name, false),
			},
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

			running := 0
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
				if !shown || object.GetDeletionTimestamp() != nil || suspended {
					continue
				}
				running++
				verdict := censusOf(t, api, object.GetNamespace(), target)
				refusal, refused := verdict.refusal()
				if !refused {
					refusal.Reason = ""
				}
				if member.Refusal != string(refusal.Reason) {
					t.Errorf("%s: the plugin says refused %q, the controller %q", at, member.Refusal, refusal.Reason)
				}
				if member.Counted != verdict.Authorized {
					t.Errorf("%s: the plugin says counted %t, the controller authorized %t", at, member.Counted, verdict.Authorized)
				}
				if !verdict.Authorized {
					continue
				}
				census := view.Census
				if census.Schemas != verdict.Census.Schemas || census.Migrations != verdict.Census.Migrations ||
					census.Undeclared != verdict.Census.Undeclared || census.Claimants != verdict.Census.total() {
					t.Errorf("%s: the plugin counts %+v, the controller %+v", at, census, verdict.Census)
				}
				if census.Contested != verdict.conflict() || census.Exclusive != verdict.Exclusive {
					t.Errorf("%s: the plugin says contested %t exclusive %t, the controller %t and %t",
						at, census.Contested, census.Exclusive, verdict.conflict(), verdict.Exclusive)
				}
			}
			// A comparison that reached no member compared nothing.
			if running == 0 {
				t.Fatal("no running member of the realm was compared")
			}
			for _, member := range view.Members {
				if (member.Standing == "Suspended" || member.Standing == "Deleting") && (member.Counted || member.Refusal != "") {
					t.Errorf("%s/%s runs nothing and is counted %t, refused %q", member.Namespace, member.Name, member.Counted, member.Refusal)
				}
			}
		})
	}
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
