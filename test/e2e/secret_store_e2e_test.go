//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	ptahv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/resultdelivery"
	"github.com/stokaro/ptah-operator/internal/runner"
)

const (
	secretStoreDriverNamespace = "e2e-secrets-store"
	secretStoreVaultNamespace  = "e2e-vault"
	secretStoreVaultPod        = "vault-0"
	// secretStoreAudience is the audience the driver requests a token for and
	// the Vault role binds, which no other token the Pod holds carries.
	secretStoreAudience = "vault"
	secretStoreRole     = "ptah-e2e-store"
	// The target's URL, at a KV version 2 path, and the class that reads it.
	// The class first writes the URL under another name than the one the
	// schema reads.
	secretStorePath     = "secret/ptah/e2e-store"
	secretStoreDataPath = "secret/data/ptah/e2e-store"
	secretStoreClass    = "e2e-store-orders"
	secretStoreObject   = "orders-url"
	secretStoreMisnamed = "orders"
	// The development database's URL and its own class. The class first
	// writes the URL under another name than the one the schema reads.
	secretStoreDevPath     = "secret/ptah/e2e-store-scratch"
	secretStoreDevDataPath = "secret/data/ptah/e2e-store-scratch"
	secretStoreDevClass    = "e2e-store-scratch"
	secretStoreDevObject   = "scratch-url"
	secretStoreDevMisnamed = "scratch"
	secretStoreAccount     = "e2e-store-operations"
	secretStoreOther       = "e2e-store-other"
	secretStoreSchema      = "e2e-secret-store"
	secretStoreKey         = "e2e/secret-store/postgresql"
	secretStoreApproval    = "e2e-secret-store-v1"
	secretStoreTable       = "e2e_secret_store_orders"
	secretStoreVaultAddr   = "http://vault." + secretStoreVaultNamespace + ".svc:8200"
	secretStoreVaultToken  = "root"
	// The URL of the migration's drift check shadow and its own class, which
	// also first writes it under another name.
	secretStoreShadowPath     = "secret/ptah/e2e-store-shadow"
	secretStoreShadowDataPath = "secret/data/ptah/e2e-store-shadow"
	secretStoreShadowClass    = "e2e-store-shadow"
	secretStoreShadowObject   = "shadow-url"
	secretStoreShadowMisnamed = "shadow"
	secretStoreMigration      = "e2e-secret-store-ledger"
	secretStoreMigrationKey   = "e2e/secret-store/ledger"
)

// secretProviderClassTarget is the row for database URLs that
// SecretProviderClasses of the Secrets Store CSI driver read from Vault
// (#831): the target's, and a development database's from a second class.
// The operation Pod mounts each class as that URL's volume, and the driver
// reads the store with the Pod's ServiceAccount token for the audience the
// Vault role binds. The manager reads neither the classes nor Vault.
//
// The API server first refuses the schema with its development database
// from the target's class. The schema it admits names another class for it.
// Each class first writes its URL under another name than the one the schema
// reads. The role first binds another ServiceAccount, so the store refuses the
// Pod of the first operation that reads the database, the Observe, and the
// resource names the class in the kubelet's words. Binding the role to the
// resource's ServiceAccount lets the same Job finish, with no action on the
// resource: its Pod mounts the class and finds no target file, and the runner
// refuses the Observe with missing_target; the resource names the class and
// the object. Each refusal below is lifted by an edit to the class alone,
// which the next attempt's Pod reads when it mounts the class. The Plan that
// follows the Observe mounts both classes and finds no development database
// file, and the runner refuses it with missing_dev before Ptah starts. Once
// the class writes the object under the name the schema reads, the Plan's
// next attempt plans, at the generation the refusals were reported for.
//
// A migration, created once the role binds the account, reads its target from
// a Secret and its drift check's shadow from a third class. Its history read
// finds no shadow file and names no shadow, so the manager publishes no plan
// and reports missing_shadow under ShadowDatabaseUnavailable, naming the class
// and the object. The history read only identifies the shadow by its URL, and
// the row approves no plan, so nothing connects to the shadow and its database
// is not created. Once the class writes the object, the next history read
// names the shadow and the migration holds a plan bound to it.
//
// The login's password
// then changes, in PostgreSQL and in Vault, between the Plan and its Apply:
// the Apply's Pod reads the store when it starts, so it connects with the
// new password, which is the only one the server still takes. Last, a token
// for the result receiver's audience, which every operation Pod projects, is
// refused by the role a token for the store's audience logs in with.
func (d *dataPlane) secretProviderClassTarget() {
	d.t.Helper()
	content, err := os.ReadFile(d.in.SecretStoreFile)
	d.check(err, "read E2E_SECRET_STORE_FILE")
	inputs, err := readSecretStoreInputs(content)
	d.check(err, "read the Secrets Store CSI driver and Vault the driver mirrored")
	d.installSecretStore(inputs)

	namespace := d.in.TestNamespace
	target, rotated := d.credentials.secretStorePGURL, d.credentials.secretStoreRotatedPGURL
	parsed, err := url.Parse(target)
	d.check(err, "parse the row's database URL")
	password, _ := parsed.User.Password()
	for _, database := range []string{secretStorePGDatabase, secretStoreDevPGDatabase} {
		count, err := d.psqlDefault("SELECT count(*) FROM pg_database WHERE datname='" + database + "'")
		d.check(err, "look PostgreSQL database %s up", database)
		if removeWhitespace(count) != "0" {
			d.fatalf("PostgreSQL database %s already exists, and the row needs one that holds nothing", database)
		}
		_, err = d.psqlDefault("CREATE DATABASE " + database)
		d.check(err, "create PostgreSQL database %s", database)
	}
	d.createDocumentedPostgreSQLLogin(secretStorePGLogin, secretStorePGDatabase, false)
	d.createIsolatedPostgreSQLDatabase(secretStoreLedgerPGDatabase, secretStoreLedgerPGSecret, d.credentials.secretStoreLedgerPGURL)

	d.vaultMust(nil, "auth", "enable", "kubernetes")
	d.vaultMust(nil, "write", "auth/kubernetes/config", "kubernetes_host=https://kubernetes.default.svc:443")
	d.vaultMust([]byte(`path "`+secretStoreDataPath+`" { capabilities = ["read"] }`+"\n"+
		`path "`+secretStoreDevDataPath+`" { capabilities = ["read"] }`+"\n"+
		`path "`+secretStoreShadowDataPath+`" { capabilities = ["read"] }`+"\n"),
		"policy", "write", secretStoreRole, "-")
	d.bindSecretStoreRole(secretStoreOther)
	d.vaultMust([]byte(target), "kv", "put", secretStorePath, "url=-")
	d.vaultMust([]byte(d.credentials.secretStoreDevPGURL), "kv", "put", secretStoreDevPath, "url=-")
	d.vaultMust([]byte(d.credentials.secretStoreShadowPGURL), "kv", "put", secretStoreShadowPath, "url=-")

	for _, account := range []string{secretStoreAccount, secretStoreOther} {
		d.mustCreate(map[string]any{
			"apiVersion": "v1", "kind": "ServiceAccount",
			"metadata":                     map[string]any{"namespace": namespace, "name": account},
			"automountServiceAccountToken": false,
			"imagePullSecrets":             []any{map[string]any{"name": registryPullSecret}},
		})
	}
	d.mustCreate(
		secretStoreClassDocument(namespace, secretStoreClass, secretStoreMisnamed, secretStoreDataPath),
		secretStoreClassDocument(namespace, secretStoreDevClass, secretStoreDevMisnamed, secretStoreDevDataPath),
		secretStoreClassDocument(namespace, secretStoreShadowClass, secretStoreShadowMisnamed, secretStoreShadowDataPath),
	)

	reference := d.registryReference("secret-store-postgresql")
	digest := d.publishSchema("secret-store-postgresql", "v1", "postgres", reference, "")
	// The same document with the development database from the target's
	// class is refused, and the one the row creates is the control.
	shared := &unstructured.Unstructured{Object: d.secretStoreSchemaDocument(reference, secretStoreClass)}
	d.check(sharedClassRefusal(d.cluster.Client.Create(d.ctx, shared, client.DryRunAll)),
		"send %s with its development database from the target's class", secretStoreSchema)
	d.mustCreate(d.secretStoreSchemaDocument(reference, secretStoreDevClass))

	classWords := " (volume database-url reads SecretProviderClass " + namespace + "/" + secretStoreClass + ")"
	refused := d.waitForSchema(secretStoreSchema, "the schema to say the store refused the Observe's Pod", func(schema *ptahv1alpha1.PtahSchema) bool {
		return podConfigurationReported(schema, `MountVolume.SetUp failed for volume "database-url"`) &&
			podConfigurationReported(schema, classWords)
	})
	d.printReading("secret store refusal schema", secretStoreReading(refused))
	if operation := refused.Status.ActiveOperation.Type; operation != ptahv1alpha1.OperationObserve {
		d.fatalf("%s reports the store's refusal for a %s, and the first operation that reads the database is an Observe",
			secretStoreSchema, operation)
	}
	observe := refused.Status.ActiveOperation.JobName
	if !readyConditionNamesJob(refused, observe) {
		d.fatalf("%s does not name Job %s in its Ready condition", secretStoreSchema, observe)
	}
	events := d.waitForSchemaEvent(secretStoreSchema, "PodConfigurationError", classWords, func(events []corev1.Event) bool {
		return podConfigurationEventRecorded(events, refused, classWords)
	})
	pods := &corev1.PodList{}
	d.mustList(pods, client.MatchingLabels{"job-name": observe})
	mounts := &corev1.EventList{}
	d.mustList(mounts, client.MatchingFields{"involvedObject.kind": "Pod", "reason": "FailedMount"})
	if !kubeletReportedMountFailure(mounts.Items, pods.Items, observe, `MountVolume.SetUp failed for volume "database-url"`) {
		d.fatalf("the kubelet recorded no FailedMount Event against a Pod of Job %s for the class volume", observe)
	}
	document := append(append(append(d.jsonBytes(refused), d.jsonBytes(events)...), d.jsonBytes(pods)...), d.jsonBytes(mounts)...)
	d.check(holdsNoSecretValue(document, target, password),
		"read the resource, its Warnings, Job %s's Pods and the kubelet's mount Events for what Vault holds", observe)
	d.scan(document, "the resource, its Warnings, the Pods of a Job the store refused and their mount Events")

	d.bindSecretStoreRole(secretStoreAccount)
	// The migration starts once the role binds the account, so the Pod of its
	// history read mounts the shadow's class at once.
	source, migration := d.secretStoreMigrationDocuments()
	d.mustCreate(source, migration)
	shadowRefused := d.waitForMigration(secretStoreMigration, "the history read to name no shadow, as the class does not write the object",
		func(migration *ptahv1alpha1.PtahMigration) bool {
			return classShadowRefused(migration, secretStoreShadowClass, secretStoreShadowObject)
		})
	d.printReading("secret store shadow refusal migration", secretStoreMigrationReading(shadowRefused))
	d.scanObject(shadowRefused, "the migration whose history read found no shadow database file")
	d.writeClassObject(secretStoreShadowClass, secretStoreShadowObject, secretStoreShadowDataPath)

	targetRefused := d.waitForSchema(secretStoreSchema, "the Observe to stop on the target file the class does not write",
		func(schema *ptahv1alpha1.PtahSchema) bool {
			return classTargetRefused(schema, secretStoreClass, secretStoreObject)
		})
	d.printReading("secret store target refusal schema", secretStoreReading(targetRefused))
	d.scanObject(targetRefused, "the schema whose Observe found no target file")
	finished := &batchv1.Job{}
	d.mustGet(observe, finished)
	if finished.Status.Succeeded != 1 {
		d.fatalf("Job %s did not finish once the role bound its account: %+v", observe, finished.Status)
	}
	if targetRefused.Generation != refused.Generation {
		d.fatalf("%s moved from generation %d to %d while nothing but the Vault role changed",
			secretStoreSchema, refused.Generation, targetRefused.Generation)
	}
	d.writeClassObject(secretStoreClass, secretStoreObject, secretStoreDataPath)

	devRefused := d.waitForSchemaThrough(secretStoreSchema, "the Plan to stop on the development database file the class does not write",
		func(schema *ptahv1alpha1.PtahSchema) bool {
			return classTargetRefused(schema, secretStoreClass, secretStoreObject)
		},
		func(schema *ptahv1alpha1.PtahSchema) bool {
			return classDevelopmentDatabaseRefused(schema, secretStoreDevClass, secretStoreDevObject)
		})
	d.printReading("secret store development database refusal schema", secretStoreReading(devRefused))
	d.scanObject(devRefused, "the schema whose Plan found no development database file")
	if devRefused.Generation != refused.Generation {
		d.fatalf("%s moved from generation %d to %d while only the Vault role and the target's class changed",
			secretStoreSchema, refused.Generation, devRefused.Generation)
	}
	d.holdSecretStoreJobs(map[string]int{"observe": 1, "plan": 1})
	d.writeClassObject(secretStoreDevClass, secretStoreDevObject, secretStoreDevDataPath)
	planned := d.waitForSchemaThrough(secretStoreSchema, "the Plan's next attempt to plan once the class writes the object",
		func(schema *ptahv1alpha1.PtahSchema) bool {
			return classDevelopmentDatabaseRefused(schema, secretStoreDevClass, secretStoreDevObject)
		},
		func(schema *ptahv1alpha1.PtahSchema) bool { return classPlanHeld(schema, digest) })
	d.printReading("secret store plan schema", secretStoreReading(planned))
	d.scanObject(planned, "the schema that planned with both URLs from classes")
	if planned.Generation != refused.Generation {
		d.fatalf("%s moved from generation %d to %d while only the Vault role and the classes changed",
			secretStoreSchema, refused.Generation, planned.Generation)
	}
	d.holdSecretStoreJobs(map[string]int{"plan": 1})
	d.secretStoreShadowPlanned(shadowRefused)

	// The password moves between the Plan and its Apply, in the server and
	// in the store. The old one stops working at once, so an Apply that read
	// anything but the store at its start could not connect.
	_, err = d.execIn(pgService, "sh", "-ec",
		`PGPASSWORD="$POSTGRES_PASSWORD" psql -h 127.0.0.1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" -v ON_ERROR_STOP=1 -Atq `+
			`-c "ALTER ROLE $1 PASSWORD '${POSTGRES_PASSWORD}Rotated'"`, "sh", secretStorePGLogin)
	d.check(err, "rotate the password of %s", secretStorePGLogin)
	// Through the Service: the image trusts a loopback connection without a
	// password, so only a connection the Pods could make tests one.
	host := pgService + "." + namespace + ".svc.cluster.local"
	login := func(suffix string) (string, error) {
		return d.execIn(pgService, "sh", "-ec",
			`PGPASSWORD="${POSTGRES_PASSWORD}$1" psql -h "$2" -U "$3" -d "$4" -v ON_ERROR_STOP=1 -Atqc "SELECT 1"`,
			"sh", suffix, host, secretStorePGLogin, secretStorePGDatabase)
	}
	if output, err := login(""); err == nil || !strings.Contains(output+err.Error(), "password authentication failed") {
		d.fatalf("%s logs in with its old password, or fails for another reason: %v", secretStorePGLogin, err)
	}
	_, err = login("Rotated")
	d.check(err, "log in as %s with its new password", secretStorePGLogin)
	d.vaultMust([]byte(rotated), "kv", "put", secretStorePath, "url=-")

	plan := d.schemaPlan(planned.Status.Plan.Name)
	d.mustCreate(approvalDocument(namespace, secretStoreApproval, secretStoreSchema, string(planned.UID),
		plan.Name, string(plan.UID), plan.Spec.Fingerprint))
	d.waitForApprovedPlanConverged(secretStoreSchema, digest, plan.Spec.Fingerprint, string(plan.UID),
		"the Apply to converge with the URL the store holds after the rotation")
	converged := &ptahv1alpha1.PtahSchema{}
	d.mustGet(secretStoreSchema, converged)
	d.scanObject(converged, "the schema the Apply converged")
	tables, err := d.psql(secretStorePGDatabase,
		"SELECT count(*) FROM information_schema.tables WHERE table_schema='public' AND table_name='"+secretStoreTable+"'")
	d.check(err, "read the tables of %s", secretStorePGDatabase)
	if removeWhitespace(tables) != "1" {
		d.fatalf("the Apply did not create %s in %s", secretStoreTable, secretStorePGDatabase)
	}
	d.holdSecretStoreJobs(map[string]int{"apply": 1})

	// Every operation Pod projects a token for the result receiver. The role
	// binds the store's audience, so that token logs in nowhere.
	d.assertSecretStoreLogin(resultdelivery.TokenAudience, false)
	d.assertSecretStoreLogin(secretStoreAudience, true)

	d.deleteAndWait(secretStoreSchema, 180*time.Second)
	d.waitForClassVolumesGone(180 * time.Second)
	d.removeSecretStore()
	d.logf("PASS database URLs from SecretProviderClasses: the store's refusal names the class; an Observe without its target file, " +
		"a Plan without its development database file and a history read without its shadow file name the class and the object, " +
		"and each recovers by an edit to the class alone; the Apply reads the rotated URL, and the result token logs in nowhere")
}

// holdSecretStoreJobs holds every live Job of the row's schema that reads a
// database to the URLs its operation reads from the classes: the target's
// for every operation, and the development database's for a Plan alone. It
// reads the log of every container of their Pods that has stopped for the
// password the URLs carry. needed is how many live Jobs of each operation
// the row needs, and the hold has to have read a stopped container of each:
// at least that many Jobs, and exactly that many Applies, since the row
// approves one plan.
func (d *dataPlane) holdSecretStoreJobs(needed map[string]int) {
	d.t.Helper()
	target := targetURLFile.from(secretStoreClass, secretStoreObject)
	files := map[string][]classFile{
		"observe": {target},
		"plan":    {target, devURLFile.from(secretStoreDevClass, secretStoreDevObject)},
		"apply":   {target},
	}
	parsed, err := url.Parse(d.credentials.secretStorePGURL)
	d.check(err, "parse the row's database URL")
	password, _ := parsed.User.Password()
	held, read := map[string]int{}, map[string]int{}
	var logs []byte
	for _, job := range d.liveSchemaJobs(secretStoreSchema) {
		operation := job.Labels[labelOperation]
		delivery, reads := files[operation]
		if !reads {
			continue
		}
		held[operation]++
		d.check(classURLDelivery(&job, delivery...), "hold %s Job %s to the class volumes", operation, job.Name)
		pods := &corev1.PodList{}
		d.mustList(pods, client.MatchingLabels{"job-name": job.Name})
		for _, pod := range ownedPods(pods.Items, job.UID) {
			for _, status := range append(slices.Clone(pod.Status.InitContainerStatuses), pod.Status.ContainerStatuses...) {
				if status.State.Terminated == nil {
					continue
				}
				log, err := d.cluster.ContainerLog(d.ctx, d.in.TestNamespace, pod.Name, status.Name)
				d.check(err, "read the log of container %s of Pod %s", status.Name, pod.Name)
				read[operation]++
				logs = append(logs, log...)
			}
		}
	}
	for operation, count := range needed {
		if held[operation] < count || (operation == "apply" && held[operation] != count) {
			d.fatalf("%s has %d live %s Jobs to hold to the class volumes, and the row needs %d", secretStoreSchema,
				held[operation], operation, count)
		}
		if read[operation] == 0 {
			d.fatalf("no container of a live %s Job of %s has stopped, so the row read no log of one", operation, secretStoreSchema)
		}
	}
	if len(logs) > 0 {
		d.check(holdsNoSecretValue(logs, password), "read the logs of %s's operation Pods for the password", secretStoreSchema)
		d.scan(logs, "the logs of operation Pods that read their URLs from SecretProviderClasses")
	}
}

// secretStoreShadowPlanned waits for the row's migration to hold a plan
// computed from a history read that named the shadow its class writes, at the
// generation its refusal was reported for, and deletes the migration. The
// shadow's identity is derived from the URL the row put in Vault, and the plan
// has to bind the same one.
func (d *dataPlane) secretStoreShadowPlanned(refused *ptahv1alpha1.PtahMigration) {
	d.t.Helper()
	shadow, err := runner.TargetIdentityDigest(d.credentials.secretStoreShadowPGURL)
	d.check(err, "derive the identity of the shadow database URL")
	planned := d.waitForMigration(secretStoreMigration, "the history read to name the shadow once the class writes the object",
		func(migration *ptahv1alpha1.PtahMigration) bool { return classShadowPlanHeld(migration, shadow) })
	d.printReading("secret store shadow plan migration", secretStoreMigrationReading(planned))
	d.scanObject(planned, "the migration that planned with its shadow from a class")
	if planned.Generation != refused.Generation {
		d.fatalf("%s moved from generation %d to %d while only the shadow's class changed",
			secretStoreMigration, refused.Generation, planned.Generation)
	}
	plan := &ptahv1alpha1.PtahMigrationPlan{}
	d.mustGet(planned.Status.Plan.Name, plan)
	if plan.Spec.ShadowIdentityDigest != shadow {
		d.fatalf("plan %s binds shadow %q, and the history read named %s", plan.Name, plan.Spec.ShadowIdentityDigest, shadow)
	}
	d.auditLabeledJobsBeforeDelete(labelMigration, secretStoreMigration, nil)
	current := &ptahv1alpha1.PtahMigration{}
	d.mustGet(secretStoreMigration, current)
	d.check(d.cluster.Client.Delete(d.ctx, current), "delete %s", secretStoreMigration)
	deadline := time.Now().Add(180 * time.Second)
	for {
		err := d.get(secretStoreMigration, &ptahv1alpha1.PtahMigration{})
		if apierrors.IsNotFound(err) {
			return
		}
		if time.Now().After(deadline) {
			d.fatalf("%s was still there 180s after its delete: %v", secretStoreMigration, err)
		}
		d.sleep(time.Second)
	}
}

// waitForMigration reads the migration every two seconds until match holds,
// and returns the document that satisfied it, auditing the Jobs that finished
// since the last read. A migration Blocked for the spec it holds stops for a
// person, so the wait ends at once and prints what it read.
func (d *dataPlane) waitForMigration(name, description string, match func(*ptahv1alpha1.PtahMigration) bool) *ptahv1alpha1.PtahMigration {
	d.t.Helper()
	deadline := time.Now().Add(waitTimeout)
	var last *ptahv1alpha1.PtahMigration
	for time.Now().Before(deadline) {
		d.auditCompletedJobs()
		migration := &ptahv1alpha1.PtahMigration{}
		if err := d.get(name, migration); err == nil {
			last = migration
			if match(migration) {
				return migration
			}
			blocked := meta.FindStatusCondition(migration.Status.Conditions, ptahv1alpha1.ConditionMigrationBlocked)
			if blocked != nil && blocked.Status == metav1.ConditionTrue && blocked.ObservedGeneration == migration.Generation {
				d.printReading("last "+name, secretStoreMigrationReading(migration))
				d.fatalf("%s stopped Blocked with reason %s while waiting for %s", name, blocked.Reason, description)
			}
		}
		d.sleep(2 * time.Second)
	}
	if last != nil {
		d.printReading("last "+name, secretStoreMigrationReading(last))
	}
	d.fatalf("timed out waiting for %s: %s", name, description)
	return nil
}

// secretStoreReading is what the row prints of a schema it matched: the
// generation it held and its status, which the predicates read.
func secretStoreReading(schema *ptahv1alpha1.PtahSchema) map[string]any {
	return map[string]any{"metadata": map[string]any{"generation": schema.Generation}, "status": schema.Status}
}

// secretStoreMigrationReading is secretStoreReading for the row's migration.
func secretStoreMigrationReading(migration *ptahv1alpha1.PtahMigration) map[string]any {
	return map[string]any{"metadata": map[string]any{"generation": migration.Generation}, "status": migration.Status}
}

// secretStoreMigrationFiles are the migration's sequence, as keys of its
// ConfigMap. The row approves no plan, so nothing runs them.
var secretStoreMigrationFiles = []struct{ key, path, body string }{
	{"0001-up", "0000000001_create_ledger.up.sql", "CREATE TABLE e2e_secret_store_ledger (\n    id INTEGER PRIMARY KEY\n);\n"},
	{"0001-down", "0000000001_create_ledger.down.sql", "DROP TABLE e2e_secret_store_ledger;\n"},
}

// secretStoreMigrationDocuments are the row's migration and the ConfigMap it
// reads its sequence from, which needs no registry. The migration reads its
// target from a Secret and its drift check's shadow from the shadow's class,
// under the ServiceAccount the Vault role binds, and retries a failed read
// after the shortest interval the API takes.
func (d *dataPlane) secretStoreMigrationDocuments() (source, migration map[string]any) {
	data, items := map[string]any{}, []any{}
	for _, file := range secretStoreMigrationFiles {
		data[file.key] = file.body
		items = append(items, map[string]any{"key": file.key, "path": file.path})
	}
	source = map[string]any{
		"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"namespace": d.in.TestNamespace, "name": secretStoreMigration},
		"data":     data,
	}
	migration = map[string]any{
		"apiVersion": ptahSchemaAPIVersion, "kind": "PtahMigration",
		"metadata": map[string]any{"namespace": d.in.TestNamespace, "name": secretStoreMigration},
		"spec": map[string]any{
			"target": map[string]any{
				"engine": "PostgreSQL", "coordinationKey": secretStoreMigrationKey,
				"urlFrom": map[string]any{"name": secretStoreLedgerPGSecret, "key": "url"},
			},
			"artifact": map[string]any{"configMap": map[string]any{"name": secretStoreMigration, "items": items}},
			"interval": "1h",
			"policy": map[string]any{
				"apply": "OnApproval",
				"driftCheck": map[string]any{"shadow": map[string]any{
					"urlFromSecretProviderClass": map[string]any{"name": secretStoreShadowClass, "objectName": secretStoreShadowObject},
				}},
			},
			"execution": map[string]any{
				"serviceAccountName": secretStoreAccount, "activeDeadlineSeconds": int64(600), "failureRetryInterval": "5s",
			},
		},
	}
	return source, migration
}

// writeClassObject makes a class write its URL as the object a resource
// reads: an edit to the class, and none to the resource. The driver reads the
// class when a Pod mounts it, so the next attempt's Pod finds the file.
func (d *dataPlane) writeClassObject(name, object, path string) {
	d.t.Helper()
	class := &unstructured.Unstructured{}
	class.SetAPIVersion("secrets-store.csi.x-k8s.io/v1")
	class.SetKind("SecretProviderClass")
	class.SetNamespace(d.in.TestNamespace)
	class.SetName(name)
	d.check(d.mergePatch(class, map[string]any{"spec": map[string]any{"parameters": map[string]any{
		"objects": secretStoreObjects(object, path),
	}}}), "make SecretProviderClass %s write its URL as object %s", name, object)
}

// secretStoreClassDocument is a SecretProviderClass of the Vault provider
// that writes the url key at a KV version 2 path as one object.
func secretStoreClassDocument(namespace, name, object, path string) map[string]any {
	return map[string]any{
		"apiVersion": "secrets-store.csi.x-k8s.io/v1", "kind": "SecretProviderClass",
		"metadata": map[string]any{"namespace": namespace, "name": name},
		"spec": map[string]any{
			"provider": "vault",
			"parameters": map[string]any{
				"vaultAddress": secretStoreVaultAddr, "roleName": secretStoreRole, "audience": secretStoreAudience,
				"objects": secretStoreObjects(object, path),
			},
		},
	}
}

// secretStoreObjects is the Vault provider's objects parameter for one key.
func secretStoreObjects(object, path string) string {
	return "- objectName: " + object + "\n  secretPath: " + path + "\n  secretKey: url\n"
}

// secretStoreSchemaDocument is the row's schema: the target and the
// development database name a class and its object each, and the execution
// names the ServiceAccount the Vault role is about to bind. It runs under no
// RuntimeClass: the admission fixture that class carries holds a Pod to the
// namespace's default ServiceAccount. A failed operation is retried after the
// shortest interval the API takes, since the row lifts each refusal at once.
func (d *dataPlane) secretStoreSchemaDocument(reference, devClass string) map[string]any {
	return map[string]any{
		"apiVersion": ptahSchemaAPIVersion, "kind": "PtahSchema",
		"metadata": map[string]any{"namespace": d.in.TestNamespace, "name": secretStoreSchema},
		"spec": map[string]any{
			"target": map[string]any{
				"engine": "PostgreSQL", "coordinationKey": secretStoreKey,
				"urlFromSecretProviderClass": map[string]any{"name": secretStoreClass, "objectName": secretStoreObject},
			},
			"dev": map[string]any{
				"urlFromSecretProviderClass": map[string]any{"name": devClass, "objectName": secretStoreDevObject},
			},
			"desired": map[string]any{
				"ociRef": reference,
				"registryAuthFrom": map[string]any{
					"name": registryAuthSecret, "mode": "Environment", "usernameKey": "username", "passwordKey": "password",
				},
				"verificationPolicyFrom": map[string]any{"name": verificationPolicyName, "key": verificationPolicyKey},
				"transport":              map[string]any{"plainHTTP": true},
			},
			"policy": map[string]any{
				"apply": "OnApproval", "driftSeverity": "all", "lockTimeout": "30s", "transactionMode": "file",
			},
			"interval": approvalInterval,
			"execution": map[string]any{
				"serviceAccountName": secretStoreAccount, "activeDeadlineSeconds": int64(900),
				"failureRetryInterval": "5s", "connectTimeout": "30s",
			},
		},
	}
}

// installSecretStore installs the Secrets Store CSI driver and a dev-mode
// Vault with its CSI provider from the charts the driver pinned, each in a
// namespace of its own that holds the registry's pull Secret.
func (d *dataPlane) installSecretStore(inputs secretStoreInputs) {
	d.t.Helper()
	pull := &corev1.Secret{}
	d.mustGet(registryPullSecret, pull)
	driverValues, err := secretsStoreDriverValues(inputs, registryPullSecret, secretStoreAudience)
	d.check(err, "build the driver chart's values")
	vault, err := vaultValues(inputs, registryPullSecret)
	d.check(err, "build the Vault chart's values")
	for _, install := range []struct {
		release, namespace, chart string
		values                    map[string]any
	}{
		{"secrets-store", secretStoreDriverNamespace, inputs.DriverChart, driverValues},
		{"vault", secretStoreVaultNamespace, inputs.VaultChart, vault},
	} {
		d.check(d.cluster.Client.Create(d.ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: install.namespace}}),
			"create namespace %s", install.namespace)
		d.check(d.cluster.Client.Create(d.ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: install.namespace, Name: registryPullSecret},
			Type:       pull.Type, Data: pull.Data,
		}), "copy the pull Secret into %s", install.namespace)
		encoded, err := json.Marshal(install.values)
		d.check(err, "encode the %s values", install.release)
		values := filepath.Join(d.workDir, install.release+"-values.json")
		d.check(os.WriteFile(values, encoded, 0o600), "write the %s values", install.release)
		_, err = d.cluster.Helm(d.ctx, "install", install.release, install.chart, "--namespace", install.namespace,
			"--values", values, "--wait", "--timeout", "5m")
		d.check(err, "install the %s chart", install.release)
	}
}

// removeSecretStore uninstalls both charts and deletes their namespaces. The
// CSI CRDs stay, as Helm leaves what it installed from crds/.
func (d *dataPlane) removeSecretStore() {
	d.t.Helper()
	for _, install := range []struct{ release, namespace string }{
		{"vault", secretStoreVaultNamespace}, {"secrets-store", secretStoreDriverNamespace},
	} {
		_, err := d.cluster.Helm(d.ctx, "uninstall", install.release, "--namespace", install.namespace, "--wait", "--timeout", "5m")
		d.check(err, "uninstall the %s chart", install.release)
		namespace := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: install.namespace}}
		if err := d.cluster.Client.Delete(d.ctx, namespace); err != nil && !apierrors.IsNotFound(err) {
			d.fatalf("delete namespace %s: %v", install.namespace, err)
		}
	}
	for _, object := range []client.Object{
		&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: d.in.TestNamespace, Name: secretStoreAccount}},
		&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: d.in.TestNamespace, Name: secretStoreOther}},
	} {
		d.check(d.cluster.Client.Delete(d.ctx, object), "delete %T %s", object, object.GetName())
	}
	d.check(d.cluster.Client.Delete(d.ctx, &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Namespace: d.in.TestNamespace, Name: secretStoreMigration},
	}), "delete ConfigMap %s", secretStoreMigration)
	for _, name := range []string{secretStoreClass, secretStoreDevClass, secretStoreShadowClass} {
		class := &unstructured.Unstructured{}
		class.SetAPIVersion("secrets-store.csi.x-k8s.io/v1")
		class.SetKind("SecretProviderClass")
		class.SetNamespace(d.in.TestNamespace)
		class.SetName(name)
		d.check(d.cluster.Client.Delete(d.ctx, class), "delete SecretProviderClass %s", name)
	}
}

// waitForClassVolumesGone waits for every Pod of the test namespace that
// mounts a Secrets Store CSI volume to be gone. The kubelet unmounts such a
// volume through the driver, so a Pod the garbage collector is still removing
// when the driver goes stays Terminating.
func (d *dataPlane) waitForClassVolumesGone(bound time.Duration) {
	d.t.Helper()
	deadline := time.Now().Add(bound)
	for {
		pods := &corev1.PodList{}
		d.mustList(pods)
		var mounting []string
		for _, pod := range pods.Items {
			for _, volume := range pod.Spec.Volumes {
				if volume.CSI != nil && volume.CSI.Driver == "secrets-store.csi.k8s.io" {
					mounting = append(mounting, pod.Name)
					break
				}
			}
		}
		if len(mounting) == 0 {
			return
		}
		if time.Now().After(deadline) {
			d.fatalf("Pods %s still mount a Secrets Store CSI volume %s after their schema was deleted",
				strings.Join(mounting, ", "), bound)
		}
		d.sleep(2 * time.Second)
	}
}

// bindSecretStoreRole writes the row's Vault role for one ServiceAccount of
// the test namespace and the store's audience.
func (d *dataPlane) bindSecretStoreRole(account string) {
	d.t.Helper()
	d.vaultMust(nil, "write", "auth/kubernetes/role/"+secretStoreRole,
		"bound_service_account_names="+account, "bound_service_account_namespaces="+d.in.TestNamespace,
		"audience="+secretStoreAudience, "token_policies="+secretStoreRole, "token_ttl=10m")
}

// assertSecretStoreLogin logs in to the role with a token of the row's
// ServiceAccount for one audience, and holds the answer to the one expected.
func (d *dataPlane) assertSecretStoreLogin(audience string, admitted bool) {
	d.t.Helper()
	expiration := int64(600)
	request := &authenticationv1.TokenRequest{Spec: authenticationv1.TokenRequestSpec{
		Audiences: []string{audience}, ExpirationSeconds: &expiration,
	}}
	token, err := d.cluster.Clientset.CoreV1().ServiceAccounts(d.in.TestNamespace).
		CreateToken(d.ctx, secretStoreAccount, request, metav1.CreateOptions{})
	d.check(err, "request a token of %s for audience %s", secretStoreAccount, audience)
	output, err := d.vault([]byte(token.Status.Token), "write", "-field=token_policies",
		"auth/kubernetes/login", "role="+secretStoreRole, "jwt=-")
	switch {
	case admitted && err != nil:
		d.fatalf("the role refused a token of %s for audience %s: %v", secretStoreAccount, audience, err)
	case admitted && !strings.Contains(output, secretStoreRole):
		d.fatalf("a login with a token for audience %s holds policies %q", audience, strings.TrimSpace(output))
	case !admitted && err == nil:
		d.fatalf("the role logged in a token of %s for audience %s", secretStoreAccount, audience)
	case !admitted && !strings.Contains(err.Error(), "invalid audience"):
		d.fatalf("the role refused a token for audience %s for another reason: %v", audience, err)
	}
}

// vault runs the Vault CLI in the dev server's Pod against that server, with
// input on standard input: a value Vault reads with "-" never reaches the
// command line.
func (d *dataPlane) vault(input []byte, arguments ...string) (string, error) {
	command := append([]string{"-n", secretStoreVaultNamespace, "exec", "-i", secretStoreVaultPod, "-c", "vault", "--",
		"env", "VAULT_ADDR=http://127.0.0.1:8200", "VAULT_TOKEN=" + secretStoreVaultToken, "vault"}, arguments...)
	stdout, stderr, err := d.cluster.KubectlInput(d.ctx, input, command...)
	if err != nil {
		return string(stdout), fmt.Errorf("vault %s: %w: %s", strings.Join(arguments, " "), err, strings.TrimSpace(string(stderr)))
	}
	return string(stdout), nil
}

func (d *dataPlane) vaultMust(input []byte, arguments ...string) {
	d.t.Helper()
	_, err := d.vault(input, arguments...)
	d.check(err, "run vault %s", arguments[0])
}
