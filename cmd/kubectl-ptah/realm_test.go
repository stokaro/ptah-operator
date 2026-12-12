package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sschema "k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/realmview"
	"github.com/stokaro/ptah-operator/pkg/planread/planreadtest"
)

const (
	realmGoldenDirectory = "testdata/realm"
	ordersRealm          = "production-orders-primary"
	ordersKey            = "prod/application/orders-primary"
)

// realmAPI is a fake API server holding objects that refuses, as RBAC would,
// the lists named by resource and namespace ("" for the list across all
// namespaces) and the gets named by resource.
func realmAPI(t *testing.T, objects []client.Object, forbidden ...string) client.Client {
	t.Helper()
	refused := map[string]bool{}
	for _, list := range forbidden {
		refused[list] = true
	}
	return fake.NewClientBuilder().WithScheme(planreadtest.Scheme(t)).WithObjects(objects...).
		WithInterceptorFuncs(interceptor.Funcs{
			Get: func(ctx context.Context, delegate client.WithWatch, key client.ObjectKey, object client.Object, options ...client.GetOption) error {
				if _, realm := object.(*operatorv1alpha1.PtahRealm); realm && refused["ptahrealms"] {
					return forbiddenTo("get", "ptahrealms", key.Namespace, key.Name)
				}
				return delegate.Get(ctx, key, object, options...)
			},
			List: func(ctx context.Context, delegate client.WithWatch, list client.ObjectList, options ...client.ListOption) error {
				listOptions := client.ListOptions{}
				listOptions.ApplyOptions(options)
				resource := "ptahschemas"
				if _, migrations := list.(*operatorv1alpha1.PtahMigrationList); migrations {
					resource = "ptahmigrations"
				}
				if refused[resource+"/"+listOptions.Namespace] {
					return forbiddenTo("list", resource, listOptions.Namespace, "")
				}
				return delegate.List(ctx, list, options...)
			},
		}).Build()
}

// forbiddenTo is the 403 a kube-apiserver answers a request RBAC refuses.
func forbiddenTo(verb, resource, namespace, name string) error {
	where := "at the cluster scope"
	if namespace != "" {
		where = fmt.Sprintf("in the namespace %q", namespace)
	}
	return apierrors.NewForbidden(k8sschema.GroupResource{Group: operatorv1alpha1.GroupVersion.Group, Resource: resource}, name,
		fmt.Errorf("User \"realm-reader\" cannot %s resource %q in API group %q %s",
			verb, resource, operatorv1alpha1.GroupVersion.Group, where))
}

// runRealm runs the plugin against api. The namespace is -n when the command
// line passes one, and the kubeconfig context's, "application", when not.
func runRealm(t *testing.T, api client.Client, arguments ...string) (int, string, string) {
	t.Helper()
	previous := connector
	connector = func(_, _, namespace string, _ time.Duration) (client.Client, string, error) {
		if namespace == "" {
			namespace = "application"
		}
		return api, namespace, nil
	}
	t.Cleanup(func() { connector = previous })
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), arguments, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func ordersPtahRealm(sharing operatorv1alpha1.RealmSharing, namespaces ...string) *operatorv1alpha1.PtahRealm {
	return &operatorv1alpha1.PtahRealm{
		ObjectMeta: metav1.ObjectMeta{Name: ordersRealm},
		Spec: operatorv1alpha1.PtahRealmSpec{
			Engine: operatorv1alpha1.DatabaseEnginePostgreSQL, Namespaces: namespaces, Sharing: sharing,
		},
	}
}

func realmTarget(engine operatorv1alpha1.DatabaseEngine, realm, key string, shared bool) operatorv1alpha1.DatabaseTargetSpec {
	target := operatorv1alpha1.DatabaseTargetSpec{Engine: engine, CoordinationKey: key, SharedRealm: shared}
	if realm != "" {
		target.RealmRef = &operatorv1alpha1.PtahRealmReference{Name: realm}
	}
	return target
}

// realmSchema and realmMigration are a claimant as the operator last wrote
// its status: a phase, and the Ready condition a schema reports a Blocked
// phase's reason in, or the Blocked condition a migration reports one with.
func realmSchema(namespace, name string, target operatorv1alpha1.DatabaseTargetSpec, phase operatorv1alpha1.ReconciliationPhase, reason string) *operatorv1alpha1.PtahSchema {
	schema := &operatorv1alpha1.PtahSchema{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
		Spec:       operatorv1alpha1.PtahSchemaSpec{Target: target},
		Status:     operatorv1alpha1.PtahSchemaStatus{Phase: phase},
	}
	if reason != "" {
		schema.Status.Conditions = []metav1.Condition{{
			Type: operatorv1alpha1.ConditionReady, Status: metav1.ConditionFalse, Reason: reason, Message: "refused",
		}}
	}
	return schema
}

func realmMigration(namespace, name string, target operatorv1alpha1.DatabaseTargetSpec, phase operatorv1alpha1.MigrationPhase, reason string) *operatorv1alpha1.PtahMigration {
	migration := &operatorv1alpha1.PtahMigration{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
		Spec:       operatorv1alpha1.PtahMigrationSpec{Target: target},
		Status:     operatorv1alpha1.PtahMigrationStatus{Phase: phase},
	}
	if reason != "" {
		migration.Status.Conditions = []metav1.Condition{{
			Type: operatorv1alpha1.ConditionMigrationBlocked, Status: metav1.ConditionTrue, Reason: reason, Message: "refused",
		}}
	}
	return migration
}

// contestedRealm is a Shared realm two namespaces manage, with one claimant
// that has not declared it shared, and every way a resource that names it can
// stand outside its census: a namespace it does not list, another engine,
// suspended, and being deleted.
func contestedRealm() []client.Object {
	postgres, mysql := operatorv1alpha1.DatabaseEnginePostgreSQL, operatorv1alpha1.DatabaseEngineMySQL
	paused := realmSchema("sandbox", "paused", realmTarget(postgres, ordersRealm, "", false), operatorv1alpha1.PhaseSuspended, "")
	paused.Spec.Suspend = true
	retiring := realmMigration("reporting", "retiring", realmTarget(postgres, ordersRealm, "", true), operatorv1alpha1.MigrationPhaseInSync, "")
	removal := metav1.NewTime(time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC))
	retiring.DeletionTimestamp, retiring.Finalizers = &removal, []string{"example.invalid/retain"}
	return []client.Object{
		ordersPtahRealm(operatorv1alpha1.RealmSharingShared, "application", "reporting"),
		realmSchema("application", "storefront", realmTarget(postgres, ordersRealm, "", true), operatorv1alpha1.PhaseBlocked, "RealmConflict"),
		realmMigration("reporting", "orders", realmTarget(postgres, ordersRealm, "", false), operatorv1alpha1.MigrationPhaseBlocked, "RealmConflict"),
		realmSchema("sandbox", "rival", realmTarget(postgres, ordersRealm, "", true), operatorv1alpha1.PhaseBlocked, "RealmNotAuthorized"),
		realmMigration("application", "legacy", realmTarget(mysql, ordersRealm, "", true), operatorv1alpha1.MigrationPhaseBlocked, "RealmNotAuthorized"),
		paused,
		retiring,
		// Another realm, and a key: neither names this realm.
		realmSchema("application", "billing", realmTarget(postgres, "billing-primary", "", false), operatorv1alpha1.PhaseInSync, ""),
		realmSchema("application", "catalog", realmTarget(postgres, "", ordersKey, false), operatorv1alpha1.PhaseInSync, ""),
	}
}

// keyRealm is a coordination key's realm in namespace application, beside
// the same key in another namespace and for another engine.
func keyRealm() []client.Object {
	postgres := operatorv1alpha1.DatabaseEnginePostgreSQL
	return []client.Object{
		realmSchema("application", "storefront", realmTarget("postgres", "", ordersKey, true), operatorv1alpha1.PhaseInSync, ""),
		realmMigration("application", "orders", realmTarget(postgres, "", ordersKey, true), operatorv1alpha1.MigrationPhaseInSync, ""),
		realmSchema("application", "cache", realmTarget(operatorv1alpha1.DatabaseEngineMySQL, "", ordersKey, false), operatorv1alpha1.PhaseInSync, ""),
		realmSchema("reporting", "storefront", realmTarget(postgres, "", ordersKey, false), operatorv1alpha1.PhaseInSync, ""),
	}
}

// realmCase is one cluster, the command line that reads a realm from it, and
// what the reading has to say.
type realmCase struct {
	name      string
	arguments []string
	objects   func() []client.Object
	forbidden []string
	status    int
	// says are lines the text has to carry beside the golden file, each a
	// claim the case exists for, so a golden file rewritten by -update cannot
	// quietly stop making it.
	says []string
	// members is where the JSON places each member, as "namespace/name
	// standing counted refusal", in the order it lists them. A refusal the
	// census leaves undecided reads (undecided).
	members  []string
	census   realmview.Census
	complete bool
	unread   []string
}

func realmCases() []realmCase {
	return []realmCase{
		{
			name:      "realm-contested",
			arguments: []string{"realm", ordersRealm},
			objects:   contestedRealm,
			status:    exitOK,
			says: []string{
				"Claimants:            2 (1 PtahSchema, 1 PtahMigration), 1 of them without spec.target.sharedRealm\n",
				"Contested:            yes: each claimant is refused with RealmConflict",
				"PtahSchema     application  storefront  Blocked    claimant                       yes     RealmConflict\n",
				"PtahSchema     sandbox      rival       Blocked    refused: namespace not listed  yes     RealmNotAuthorized\n",
				"PtahMigration  application  legacy      Blocked    refused: another engine        yes     RealmNotAuthorized\n",
				"PtahSchema     sandbox      paused      Suspended  not counted: suspended         no      -\n",
			},
			members: []string{
				"application/legacy EngineMismatch false RealmNotAuthorized",
				"application/storefront Claimant true RealmConflict",
				"reporting/orders Claimant true RealmConflict",
				"reporting/retiring Deleting false ",
				"sandbox/paused Suspended false ",
				"sandbox/rival NamespaceNotListed false RealmNotAuthorized",
			},
			census:   realmview.Census{Claimants: 2, Schemas: 1, Migrations: 1, Undeclared: 1, Contested: new(true), Complete: true},
			complete: true,
		},
		{
			// A reader who may not list across namespaces still gets the whole
			// census, from the namespaces the realm lists, and is told what that
			// leaves out: the resource in sandbox the realm refuses.
			name:      "realm-namespaces-only",
			arguments: []string{"realm", ordersRealm},
			objects:   contestedRealm,
			forbidden: []string{"ptahschemas/", "ptahmigrations/"},
			status:    exitOK,
			says: []string{
				"Not read: listing ptahschemas across all namespaces is forbidden to you (RBAC):",
				"The census is complete: every namespace the realm lists was read.",
			},
			members: []string{
				"application/legacy EngineMismatch false RealmNotAuthorized",
				"application/storefront Claimant true RealmConflict",
				"reporting/orders Claimant true RealmConflict",
				"reporting/retiring Deleting false ",
			},
			census: realmview.Census{Claimants: 2, Schemas: 1, Migrations: 1, Undeclared: 1, Contested: new(true), Complete: true},
			unread: []string{"ptahschemas across all namespaces", "ptahmigrations across all namespaces"},
		},
		{
			// One admitted namespace the reader cannot list: the census is
			// partial, and it says so rather than printing one claimant as all
			// of them. The operator refuses storefront with RealmConflict,
			// because the undeclared reporting/orders it counts is the one
			// missing here, so the verdict and storefront's refusal are
			// unknown rather than no.
			name:      "realm-namespace-forbidden",
			arguments: []string{"realm", ordersRealm, "-o", "text"},
			objects:   contestedRealm,
			forbidden: []string{"ptahschemas/", "ptahmigrations/", "ptahmigrations/reporting"},
			status:    exitOK,
			says: []string{
				"Claimants:            1 (1 PtahSchema, 0 PtahMigration), in the namespaces that could be read\n",
				"Contested:            unknown: the claimants that could be read do not contest it",
				"Not read: listing ptahmigrations in namespace reporting is forbidden to you (RBAC):",
				"The census is incomplete:",
				"find the realm contested.\n",
			},
			members: []string{
				"application/legacy EngineMismatch false RealmNotAuthorized",
				"application/storefront Claimant true (undecided)",
			},
			census: realmview.Census{Claimants: 1, Schemas: 1},
			unread: []string{
				"ptahschemas across all namespaces", "ptahmigrations across all namespaces", "ptahmigrations in namespace reporting",
			},
		},
		{
			// The resources that name a realm nobody created are what a reader
			// of exit 3 looks for, so they are printed.
			name:      "realm-missing",
			arguments: []string{"realm", ordersRealm},
			objects: func() []client.Object {
				return slices.DeleteFunc(contestedRealm(), func(object client.Object) bool {
					_, realm := object.(*operatorv1alpha1.PtahRealm)
					return realm
				})
			},
			status: exitAbsent,
			says: []string{
				"Realm:                PtahRealm production-orders-primary, which does not exist\n",
				"Claimants:            none: a PtahRealm that does not exist admits no resource\n",
				"PtahSchema     application  storefront  Blocked    refused: no such PtahRealm  yes     RealmConflict\n",
			},
			members: []string{
				"application/legacy RealmNotFound false RealmNotAuthorized",
				"application/storefront RealmNotFound false RealmNotAuthorized",
				"reporting/orders RealmNotFound false RealmNotAuthorized",
				"reporting/retiring Deleting false ",
				"sandbox/paused Suspended false ",
				"sandbox/rival RealmNotFound false RealmNotAuthorized",
			},
			census:   realmview.Census{Contested: new(false), Complete: true},
			complete: true,
		},
		{
			name:      "key",
			arguments: []string{"realm", "--key", ordersKey, "--engine", "PostgreSQL", "-n", "application"},
			objects:   keyRealm,
			status:    exitOK,
			says: []string{
				"Realm:                coordination key prod/application/orders-primary in namespace application\n",
				"Claimants:            2 (1 PtahSchema, 1 PtahMigration)\n",
				"Contested:            no\n",
			},
			members: []string{
				"application/orders Claimant true ",
				"application/storefront Claimant true ",
			},
			census:   realmview.Census{Claimants: 2, Schemas: 1, Migrations: 1, Contested: new(false), Complete: true},
			complete: true,
		},
		{
			name:      "key-migrations-forbidden",
			arguments: []string{"realm", "--key", ordersKey, "--engine", "postgres"},
			objects:   keyRealm,
			forbidden: []string{"ptahmigrations/application"},
			status:    exitOK,
			says: []string{
				"Claimants:            1 (1 PtahSchema, 0 PtahMigration), in the namespaces that could be read\n",
				"Contested:            unknown:",
				"Not read: listing ptahmigrations in namespace application is forbidden to you (RBAC):",
				"The census is incomplete:",
			},
			members: []string{"application/storefront Claimant true (undecided)"},
			census:  realmview.Census{Claimants: 1, Schemas: 1},
			unread:  []string{"ptahmigrations in namespace application"},
		},
		{
			// A partial census that finds the realm contested is right: a
			// claimant it could not read can only add to the conflict. So the
			// verdict is yes, and each claimant it counted is refused.
			name:      "realm-contested-in-part",
			arguments: []string{"realm", ordersRealm},
			objects:   contestedRealm,
			forbidden: []string{"ptahschemas/", "ptahmigrations/", "ptahschemas/reporting"},
			status:    exitOK,
			says: []string{
				"Claimants:            2 (1 PtahSchema, 1 PtahMigration), 1 of them without spec.target.sharedRealm, in the namespaces that could be read\n",
				"Contested:            yes: each claimant is refused with RealmConflict",
				"Not read: listing ptahschemas in namespace reporting is forbidden to you (RBAC):",
				"is contested whatever is missing: another claimant can only add to the conflict.\n",
			},
			members: []string{
				"application/legacy EngineMismatch false RealmNotAuthorized",
				"application/storefront Claimant true RealmConflict",
				"reporting/orders Claimant true RealmConflict",
				"reporting/retiring Deleting false ",
			},
			census: realmview.Census{Claimants: 2, Schemas: 1, Migrations: 1, Undeclared: 1, Contested: new(true)},
			unread: []string{
				"ptahschemas across all namespaces", "ptahschemas in namespace reporting", "ptahmigrations across all namespaces",
			},
		},
	}
}

// The command prints what the golden file holds, carries the claims each case
// is for, and exits with the case's status. stderr says why exit 3 is exit 3
// and is empty otherwise: a list RBAC refused is stated in the census itself.
func TestRealmPrintsTheCensus(t *testing.T) {
	if *updateGolden {
		if err := os.MkdirAll(realmGoldenDirectory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, test := range realmCases() {
		t.Run(test.name, func(t *testing.T) {
			code, stdout, stderr := runRealm(t, realmAPI(t, test.objects(), test.forbidden...), test.arguments...)
			if code != test.status {
				t.Fatalf("exit %d, want %d\nstdout:\n%s\nstderr:\n%s", code, test.status, stdout, stderr)
			}
			if (stderr != "") != (test.status == exitAbsent) {
				t.Fatalf("stderr with exit %d:\n%s", code, stderr)
			}
			path := filepath.Join(realmGoldenDirectory, test.name+".txt")
			if *updateGolden {
				if err := os.WriteFile(path, []byte(stdout), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			golden, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read the golden census (run go test -update to write it): %v", err)
			}
			if stdout != string(golden) {
				t.Fatalf("kubectl ptah realm printed a census %s does not hold:\n%s", path, stdout)
			}
			for _, want := range test.says {
				if !strings.Contains(stdout, want) {
					t.Fatalf("the census does not say %q:\n%s", want, stdout)
				}
			}
			if len(test.unread) == 0 && strings.Contains(stdout, "Not read:") {
				t.Fatalf("a census read whole says something was not read:\n%s", stdout)
			}
		})
	}
}

// A golden file that no case writes is a census nothing checks any longer.
func TestEveryRealmGoldenFileHasACase(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob(filepath.Join(realmGoldenDirectory, "*.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no golden census is stored, so the golden test compared nothing")
	}
	names := map[string]bool{}
	for _, test := range realmCases() {
		names[test.name+".txt"] = true
	}
	for _, file := range files {
		if !names[filepath.Base(file)] {
			t.Errorf("%s belongs to no realm case", file)
		}
	}
}

// -o json places every member as the text does, counts what the operator
// counts, and names every list it could not read with complete false, so a
// script cannot take a partial census for a whole one.
func TestRealmJSONCarriesTheCensus(t *testing.T) {
	for _, test := range realmCases() {
		t.Run(test.name, func(t *testing.T) {
			arguments := append(slices.Clone(test.arguments), "-o", "json")
			code, stdout, _ := runRealm(t, realmAPI(t, test.objects(), test.forbidden...), arguments...)
			if code != test.status {
				t.Fatalf("exit %d, want %d:\n%s", code, test.status, stdout)
			}
			var view realmview.View
			decoder := json.NewDecoder(strings.NewReader(stdout))
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&view); err != nil {
				t.Fatalf("decode the census: %v\n%s", err, stdout)
			}
			if view.Members == nil {
				t.Fatal("members is null; a census that found none carries []")
			}
			var placed []string
			for _, member := range view.Members {
				refusal := "(undecided)"
				if member.Refusal != nil {
					refusal = *member.Refusal
				}
				placed = append(placed, fmt.Sprintf("%s/%s %s %t %s",
					member.Namespace, member.Name, member.Standing, member.Counted, refusal))
			}
			if !slices.Equal(placed, test.members) {
				t.Fatalf("members placed as\n%s\nwant\n%s", strings.Join(placed, "\n"), strings.Join(test.members, "\n"))
			}
			if !reflect.DeepEqual(view.Census, test.census) {
				t.Fatalf("census = %s, want %s", censusText(view.Census), censusText(test.census))
			}
			// What a script reads is the document, and an undecided verdict is
			// not there for it to read as false.
			if decided := strings.Contains(stdout, `"contested":`); decided != (test.census.Contested != nil) {
				t.Fatalf("the document carries contested: %t; the census decided it: %t\n%s", decided, test.census.Contested != nil, stdout)
			}
			undecided := strings.Count(stdout, `"standing":`) - strings.Count(stdout, `"refusal":`)
			if want := strings.Count(strings.Join(test.members, "\n"), "(undecided)"); undecided != want {
				t.Fatalf("the document leaves %d refusals out, and %d are undecided\n%s", undecided, want, stdout)
			}
			var unread []string
			for _, list := range view.Unread {
				where := "across all namespaces"
				if list.Namespace != "" {
					where = "in namespace " + list.Namespace
				}
				if !list.Forbidden || !strings.Contains(list.Message, "forbidden") {
					t.Errorf("the unread list %s %s does not carry the API server's refusal: %+v", list.Resource, where, list)
				}
				unread = append(unread, list.Resource+" "+where)
			}
			if view.Complete != test.complete || !slices.Equal(unread, test.unread) {
				t.Fatalf("complete %t, unread %v; want %t and %v", view.Complete, unread, test.complete, test.unread)
			}
			if (view.Realm == nil) == (view.CoordinationKey == nil) {
				t.Fatalf("the census names realm %+v and key %+v; it names one", view.Realm, view.CoordinationKey)
			}
		})
	}
}

// censusText prints a census with its verdict rather than the verdict's
// address.
func censusText(census realmview.Census) string {
	contested := "undecided"
	if census.Contested != nil {
		contested = fmt.Sprint(*census.Contested)
	}
	return fmt.Sprintf("%+v contested %s", census, contested)
}

// What the reader asked for is carried: a PtahRealm with what it says, or a
// key with its namespace and engine.
func TestRealmJSONNamesTheRealm(t *testing.T) {
	code, stdout, _ := runRealm(t, realmAPI(t, contestedRealm()), "realm", ordersRealm, "-o", "json")
	var view realmview.View
	if err := json.Unmarshal([]byte(stdout), &view); code != exitOK || err != nil {
		t.Fatalf("exit %d, %v", code, err)
	}
	want := realmview.Realm{
		Name: ordersRealm, Exists: true, Engine: "PostgreSQL", Namespaces: []string{"application", "reporting"}, Sharing: "Shared",
	}
	if view.Realm == nil || view.Realm.Name != want.Name || !view.Realm.Exists || view.Realm.Engine != want.Engine ||
		!slices.Equal(view.Realm.Namespaces, want.Namespaces) || view.Realm.Sharing != want.Sharing {
		t.Fatalf("realm = %+v, want %+v", view.Realm, want)
	}
	if member := view.Members[1]; member.Phase != "Blocked" || member.Blocked == nil ||
		member.Blocked.Reason != "RealmConflict" || member.Blocked.Message != "refused" || !member.SharedRealm || member.Engine != "PostgreSQL" {
		t.Fatalf("application/storefront reads %+v", member)
	}

	code, stdout, _ = runRealm(t, realmAPI(t, keyRealm()), "realm", "--key", ordersKey, "--engine", "postgres", "-n", "application", "-o", "json")
	view = realmview.View{}
	if err := json.Unmarshal([]byte(stdout), &view); code != exitOK || err != nil {
		t.Fatalf("exit %d, %v", code, err)
	}
	if key := view.CoordinationKey; key == nil || *key != (realmview.CoordinationKey{Key: ordersKey, Namespace: "application", Engine: "postgres"}) {
		t.Fatalf("coordinationKey = %+v", key)
	}
}

// A key nothing names in the namespace is not there, and exits 3; the same
// key in another namespace is another realm.
func TestRealmKeyNothingNames(t *testing.T) {
	code, stdout, stderr := runRealm(t, realmAPI(t, keyRealm()), "realm", "--key", ordersKey, "--engine", "PostgreSQL", "-n", "billing")
	if code != exitAbsent {
		t.Fatalf("exit %d, want %d\n%s%s", code, exitAbsent, stdout, stderr)
	}
	if !strings.Contains(stdout, "No resource that could be read names this realm.") ||
		!strings.Contains(stderr, "no PtahSchema or PtahMigration in namespace billing names coordination key "+ordersKey) {
		t.Fatalf("stdout:\n%s\nstderr:\n%s", stdout, stderr)
	}
	// Nothing found because nothing could be read is a partial census, not an
	// absent realm.
	code, stdout, stderr = runRealm(t, realmAPI(t, keyRealm(), "ptahschemas/billing"), "realm", "--key", ordersKey, "--engine", "PostgreSQL", "-n", "billing")
	if code != exitOK || !strings.Contains(stdout, "The census is incomplete:") {
		t.Fatalf("exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
}

// The PtahRealm is what decides the census, so a reader who may not get it
// gets nothing that looks like one, and so does a list that failed for any
// reason RBAC did not give.
func TestRealmFailsWithoutTheRealm(t *testing.T) {
	code, stdout, stderr := runRealm(t, realmAPI(t, contestedRealm(), "ptahrealms"), "realm", ordersRealm)
	if code != exitFailed || stdout != "" ||
		!strings.Contains(stderr, "kubectl-ptah: read the PtahRealm production-orders-primary: ptahrealms.operator.ptah.run \"production-orders-primary\" is forbidden") {
		t.Fatalf("exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}

	broken := fake.NewClientBuilder().WithScheme(planreadtest.Scheme(t)).WithObjects(contestedRealm()...).
		WithInterceptorFuncs(interceptor.Funcs{
			List: func(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error {
				return apierrors.NewInternalError(errors.New("etcdserver: request timed out"))
			},
		}).Build()
	code, stdout, stderr = runRealm(t, broken, "realm", ordersRealm)
	if code != exitFailed || stdout != "" || !strings.Contains(stderr, "list ptahschemas across all namespaces: ") {
		t.Fatalf("exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
}

func TestRealmUsage(t *testing.T) {
	api := realmAPI(t, contestedRealm())
	for _, test := range []struct {
		arguments []string
		says      string
	}{
		{[]string{"realm"}, "name one PtahRealm, or a coordination key with --key"},
		{[]string{"realm", "a", "b"}, "name one PtahRealm, or a coordination key with --key"},
		{[]string{"realm", ordersRealm, "--key", ordersKey, "--engine", "PostgreSQL"}, "name a PtahRealm or a coordination key, not both"},
		{[]string{"realm", ordersRealm, "--engine", "PostgreSQL"}, "--engine and -n go with --key"},
		{[]string{"realm", ordersRealm, "-n", "application"}, "--engine and -n go with --key"},
		{[]string{"realm", "--key", ordersKey}, "a coordination key is a realm for one engine: pass --engine"},
		{[]string{"realm", "--key", ordersKey, "--engine", "Oracle"}, "unsupported database engine"},
		{[]string{"realm", "--key", "Not A Key", "--engine", "PostgreSQL"}, "coordination key must be"},
		{[]string{"realm", "Not_A_Realm"}, "realm name must be a DNS-1123 subdomain"},
		{[]string{"realm", ordersRealm, "-o", "yaml"}, `unknown output format "yaml"`},
		{[]string{"realm", ordersRealm, "--bogus"}, "unknown flag: --bogus"},
	} {
		code, stdout, stderr := runRealm(t, api, test.arguments...)
		if code != exitUsage {
			t.Fatalf("run(%v) = %d, want %d\n%s", test.arguments, code, exitUsage, stderr)
		}
		if !strings.Contains(stderr, test.says) {
			t.Fatalf("run(%v) did not say %q:\n%s", test.arguments, test.says, stderr)
		}
		if stdout != "" {
			t.Fatalf("run(%v) wrote to stdout while refusing the command line:\n%s", test.arguments, stdout)
		}
	}
	if code, _, stderr := runRealm(t, api, "realm", "--help"); code != exitOK || !strings.Contains(stderr, "kubectl ptah realm <realm> | --key <key> --engine <engine>") {
		t.Fatalf("realm --help = %d:\n%s", code, stderr)
	}
}

// A target the command line names whole is refused before the kubeconfig is
// read, so a name no realm can have exits 2 however the kubeconfig fails. A
// key without -n is a realm in the kubeconfig context's namespace, so only
// that one waits for it.
func TestRealmRefusesATargetBeforeReadingTheKubeconfig(t *testing.T) {
	previous := connector
	connected := 0
	connector = func(string, string, string, time.Duration) (client.Client, string, error) {
		connected++
		return nil, "", errors.New("read the kubeconfig: open /nonexistent/config: no such file or directory")
	}
	t.Cleanup(func() { connector = previous })
	run := func(arguments ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), arguments, &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}

	for _, test := range []struct {
		arguments []string
		says      string
	}{
		{[]string{"realm", "Not_A_Realm"}, "realm name must be a DNS-1123 subdomain"},
		{[]string{"realm", "--key", ordersKey, "--engine", "Oracle", "-n", "application"}, "unsupported database engine"},
		{[]string{"realm", "--key", "Not A Key", "--engine", "PostgreSQL", "-n", "application"}, "coordination key must be"},
	} {
		code, stdout, stderr := run(test.arguments...)
		if code != exitUsage || stdout != "" || !strings.Contains(stderr, test.says) {
			t.Errorf("run(%v) = %d, want %d saying %q\nstdout:\n%s\nstderr:\n%s", test.arguments, code, exitUsage, test.says, stdout, stderr)
		}
	}
	if connected != 0 {
		t.Fatalf("a target the command line refuses read the kubeconfig %d times", connected)
	}

	// The same kubeconfig is what fails a target that is right, and a key
	// whose namespace it was to name.
	for _, arguments := range [][]string{
		{"realm", ordersRealm},
		{"realm", "--key", "Not A Key", "--engine", "PostgreSQL"},
	} {
		code, _, stderr := run(arguments...)
		if code != exitFailed || !strings.Contains(stderr, "read the kubeconfig") {
			t.Errorf("run(%v) = %d, want %d naming the kubeconfig\n%s", arguments, code, exitFailed, stderr)
		}
	}
	if connected != 2 {
		t.Fatalf("read the kubeconfig %d times for two targets it had to answer", connected)
	}
}
