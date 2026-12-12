package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/migrationview"
	"github.com/stokaro/ptah-operator/pkg/planread/planreadtest"
)

// The run the fixture holds unresolved, one a later Apply recorded in its
// place, and the database its plan was computed against.
var (
	heldOperation  = "sha256:" + strings.Repeat("d", 64)
	laterOperation = "sha256:" + strings.Repeat("e", 64)
	heldTarget     = "sha256:" + strings.Repeat("f", 64)
	heldAt         = time.Date(2026, 10, 1, 8, 30, 0, 0, time.UTC)
	stampedAt      = time.Date(2026, 10, 1, 9, 30, 0, 0, time.UTC)
	answeredAt     = time.Date(2026, 10, 1, 9, 31, 0, 0, time.UTC)
)

// held is the migration storefront holding a run that ended Unknown.
func held(change ...func(*operatorv1alpha1.PtahMigration)) *operatorv1alpha1.PtahMigration {
	migration := resting("migration").(*operatorv1alpha1.PtahMigration)
	migration.Spec.Policy.Apply = operatorv1alpha1.ApplyPolicyOnApproval
	migration.Status.Phase = operatorv1alpha1.MigrationPhaseBlocked
	migration.Status.UnresolvedRun = &operatorv1alpha1.UnresolvedMigrationRunStatus{
		Outcome: operatorv1alpha1.MigrationRunOutcomeUnknown, OperationID: heldOperation,
		JobName: "ptah-m-apply-storefront-1", JobUID: "job-uid",
		PlanRef:              operatorv1alpha1.ImmutableObjectReference{Name: "ptah-mplan-1", UID: "plan-uid"},
		TargetIdentityDigest: heldTarget, RecordedAt: metav1.NewTime(heldAt),
	}
	for _, apply := range change {
		apply(migration)
	}
	return migration
}

// acknowledgments is the API server with the acknowledgment webhook and the
// operator around it. Admission stamps the identity and refuses an
// acknowledgment of anything but the run the migration records now, in the
// words internal/admission uses; the operator answers on a chosen read of the
// acknowledgment, the way its status write lands between two polls.
type acknowledgments struct {
	client.Client
	t *testing.T

	mu sync.Mutex
	// refuse answers the create in admission's place.
	refuse error
	// readErr answers every read of the migration.
	readErr error
	// beforeCreate runs between the command's read and its create.
	beforeCreate func(*acknowledgments)
	// answerOn is the read of the acknowledgment the operator answers before;
	// zero never answers.
	answerOn int
	answer   func(*acknowledgments, *operatorv1alpha1.PtahMigrationRunAcknowledgment)
	reads    int
	created  int
}

func newAcknowledgments(t *testing.T, objects ...client.Object) *acknowledgments {
	t.Helper()
	api := fake.NewClientBuilder().WithScheme(planreadtest.Scheme(t)).
		WithStatusSubresource(&operatorv1alpha1.PtahMigration{}, &operatorv1alpha1.PtahMigrationRunAcknowledgment{}).
		WithObjects(objects...).Build()
	return &acknowledgments{Client: api, t: t}
}

func (a *acknowledgments) Get(ctx context.Context, key client.ObjectKey, object client.Object, options ...client.GetOption) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	a.mu.Lock()
	readErr, answer := a.readErr, a.answer
	_, isAcknowledgment := object.(*operatorv1alpha1.PtahMigrationRunAcknowledgment)
	if isAcknowledgment {
		a.reads++
		if a.answerOn == 0 || a.reads != a.answerOn {
			answer = nil
		}
	}
	a.mu.Unlock()
	if _, isMigration := object.(*operatorv1alpha1.PtahMigration); isMigration && readErr != nil {
		return readErr
	}
	if isAcknowledgment && answer != nil {
		stored := &operatorv1alpha1.PtahMigrationRunAcknowledgment{}
		if err := a.Client.Get(ctx, key, stored); err != nil {
			a.t.Fatalf("read the acknowledgment to answer it: %v", err)
		}
		answer(a, stored)
	}
	return a.Client.Get(ctx, key, object, options...)
}

func (a *acknowledgments) Create(ctx context.Context, object client.Object, options ...client.CreateOption) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	a.mu.Lock()
	a.created++
	refuse, before := a.refuse, a.beforeCreate
	a.mu.Unlock()
	if before != nil {
		before(a)
	}
	if refuse != nil {
		return refuse
	}
	acknowledgment, ok := object.(*operatorv1alpha1.PtahMigrationRunAcknowledgment)
	if !ok {
		a.t.Fatalf("acknowledge created a %T", object)
	}
	if why := a.admits(ctx, acknowledgment); why != "" {
		return &apierrors.StatusError{ErrStatus: metav1.Status{Status: metav1.StatusFailure, Code: http.StatusForbidden,
			Reason:  metav1.StatusReasonForbidden,
			Message: `admission webhook "mmigrationrunacknowledgment.operator.ptah.run" denied the request: ` + why}}
	}
	acknowledgment.Spec.AcknowledgedBy = operatorv1alpha1.ApprovalIdentity{Username: "alice@example.com", Groups: []string{"dba"}}
	acknowledgment.Spec.AcknowledgedAt = metav1.NewTime(stampedAt)
	acknowledgment.Spec.MutationRequestUID = "request-uid"
	acknowledgment.UID = "acknowledgment-uid"
	return a.Client.Create(ctx, object, options...)
}

// admits is internal/admission's binding check, in its words.
func (a *acknowledgments) admits(ctx context.Context, acknowledgment *operatorv1alpha1.PtahMigrationRunAcknowledgment) string {
	migration := &operatorv1alpha1.PtahMigration{}
	key := client.ObjectKey{Namespace: acknowledgment.Namespace, Name: acknowledgment.Spec.MigrationRef.Name}
	if err := a.Client.Get(ctx, key, migration); err != nil {
		return "read referenced migration: " + err.Error()
	}
	switch run := migration.Status.UnresolvedRun; {
	case migration.UID != acknowledgment.Spec.MigrationRef.UID:
		return "referenced migration UID does not match; the migration was replaced"
	case run == nil:
		return "referenced migration records no unresolved run"
	case run.OperationID != acknowledgment.Spec.OperationID:
		return fmt.Sprintf("referenced migration's unresolved run is operation %s, not the one this acknowledgment names", run.OperationID)
	}
	return ""
}

func (a *acknowledgments) createCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.created
}

// migration is the migration as stored.
func (a *acknowledgments) migration() *operatorv1alpha1.PtahMigration {
	a.t.Helper()
	migration := &operatorv1alpha1.PtahMigration{}
	if err := a.Client.Get(context.Background(), client.ObjectKey{Namespace: demo, Name: "storefront"}, migration); err != nil {
		a.t.Fatalf("read the migration: %v", err)
	}
	return migration
}

// writeMigration stores the migration's status, as the operator writes it.
func (a *acknowledgments) writeMigration(change func(*operatorv1alpha1.PtahMigrationStatus)) {
	a.t.Helper()
	migration := a.migration()
	change(&migration.Status)
	if err := a.Client.Status().Update(context.Background(), migration); err != nil {
		a.t.Fatalf("write the migration status: %v", err)
	}
}

// stored is the one acknowledgment the command wrote.
func (a *acknowledgments) stored() *operatorv1alpha1.PtahMigrationRunAcknowledgment {
	a.t.Helper()
	list := &operatorv1alpha1.PtahMigrationRunAcknowledgmentList{}
	if err := a.Client.List(context.Background(), list); err != nil {
		a.t.Fatalf("list the acknowledgments: %v", err)
	}
	if len(list.Items) != 1 {
		a.t.Fatalf("%d acknowledgments are stored, not one", len(list.Items))
	}
	return &list.Items[0]
}

// answerWith writes the operator's answer onto the acknowledgment.
func (a *acknowledgments) answerWith(acknowledgment *operatorv1alpha1.PtahMigrationRunAcknowledgment, condition metav1.Condition) {
	a.t.Helper()
	condition.Status, condition.ObservedGeneration = metav1.ConditionTrue, acknowledgment.Generation
	condition.LastTransitionTime = metav1.NewTime(answeredAt)
	meta.SetStatusCondition(&acknowledgment.Status.Conditions, condition)
	if err := a.Client.Status().Update(context.Background(), acknowledgment); err != nil {
		a.t.Fatalf("answer the acknowledgment: %v", err)
	}
}

// consume is the operator settling the run in the acknowledger's name, then
// answering the acknowledgment, in the controller's order.
func consume(a *acknowledgments, acknowledgment *operatorv1alpha1.PtahMigrationRunAcknowledgment) {
	a.writeMigration(func(status *operatorv1alpha1.PtahMigrationStatus) {
		run := status.UnresolvedRun
		status.UnresolvedRun = nil
		status.ResolvedRun = &operatorv1alpha1.ResolvedMigrationRunStatus{
			OperationID: run.OperationID, Outcome: run.Outcome,
			Resolution:        operatorv1alpha1.MigrationRunResolvedByAcknowledgment,
			AcknowledgmentRef: &operatorv1alpha1.ImmutableObjectReference{Name: acknowledgment.Name, UID: acknowledgment.UID},
			AcknowledgedBy:    acknowledgment.Spec.AcknowledgedBy.DeepCopy(),
			ResolvedAt:        metav1.NewTime(answeredAt),
		}
	})
	a.answerWith(acknowledgment, metav1.Condition{Type: operatorv1alpha1.ConditionAcknowledgmentConsumed,
		Reason: string(operatorv1alpha1.ReasonRunAcknowledged), Message: "The acknowledgment settled the unresolved run it names"})
}

// readFirst is a history read that settled the run before the operator
// reached the acknowledgment, which it then answers Stale.
func readFirst(a *acknowledgments, acknowledgment *operatorv1alpha1.PtahMigrationRunAcknowledgment) {
	a.writeMigration(func(status *operatorv1alpha1.PtahMigrationStatus) {
		run := status.UnresolvedRun
		status.UnresolvedRun = nil
		status.ResolvedRun = &operatorv1alpha1.ResolvedMigrationRunStatus{OperationID: run.OperationID, Outcome: run.Outcome,
			Resolution: operatorv1alpha1.MigrationRunResolvedByHistoryRead, ResolvedAt: metav1.NewTime(answeredAt)}
	})
	a.answerWith(acknowledgment, metav1.Condition{Type: operatorv1alpha1.ConditionAcknowledgmentStale,
		Reason: string(operatorv1alpha1.ReasonRunNotUnresolved), Message: "The run was already settled (HistoryRead)"})
}

// The commands share the package-level connector, so these tests do not run
// in parallel.

// acknowledge prints the run it read before it writes, and writes the
// migration and the run from that status and nothing else; admission stamps
// who.
func TestAcknowledgeWritesTheRunItReadAndSaysWhatItMeans(t *testing.T) {
	for _, test := range []struct {
		name      string
		arguments []string
		says      string
	}{
		{"unbound", nil, "It is the run the migration records now. --operation binds the write to the run you investigated, " +
			"and writes nothing when the record names another."},
		{"bound to the run investigated", []string{"--operation", heldOperation}, "It is the run --operation names."},
	} {
		t.Run(test.name, func(t *testing.T) {
			api := newAcknowledgments(t, held())

			code, stdout, stderr := runCommand(t, api, append([]string{"acknowledge", "migration/storefront"}, test.arguments...)...)

			if code != exitOK || stderr != "" {
				t.Fatalf("acknowledge = %d, stdout %q, stderr %q", code, stdout, stderr)
			}
			stored := api.stored()
			requireSays(t, "acknowledge's report", stdout,
				"Acknowledging the unresolved run of ptahmigration/storefront in namespace demo.\n"+
					"  Outcome:   Unknown, recorded 2026-10-01T08:30:00Z\n"+
					"  Operation: "+heldOperation+"\n"+
					"  Job:       ptah-m-apply-storefront-1, UID job-uid\n"+
					"  Plan:      ptah-mplan-1, UID plan-uid\n"+
					"  Database:  "+heldTarget+" (target identity digest)\n",
				test.says,
				"It is a statement, not proof that the data is correct: it repairs nothing and approves no plan. "+
					"The operator reads the database again before it plans anything, and plans what is still pending.",
				"Under spec.policy.apply OnApproval that plan waits for an approval: kubectl ptah approve migration/storefront -n demo reviews it.",
				"Acknowledged: PtahMigrationRunAcknowledgment demo/"+stored.Name+", recorded by admission as alice@example.com "+
					"at 2026-10-01T09:30:00Z.\nIt names operation "+heldOperation+" of migration storefront, UID uid-storefront.\n",
				"kubectl ptah migration storefront -n demo shows the answer; acknowledge --wait waits for it in the same command.")
			// The decision is the two identifiers the status carried, under a
			// name the API server generated from the migration's.
			want := operatorv1alpha1.PtahMigrationRunAcknowledgmentSpec{
				MigrationRef:   operatorv1alpha1.ImmutableObjectReference{Name: "storefront", UID: "uid-storefront"},
				OperationID:    heldOperation,
				AcknowledgedBy: operatorv1alpha1.ApprovalIdentity{Username: "alice@example.com", Groups: []string{"dba"}},
				AcknowledgedAt: metav1.NewTime(stampedAt), MutationRequestUID: "request-uid",
			}
			if got, _ := json.Marshal(stored.Spec); string(got) != mustJSON(t, want) {
				t.Fatalf("the acknowledgment carries %s, not %s", got, mustJSON(t, want))
			}
			if !strings.HasPrefix(stored.Name, "storefront-") || stored.Name == "storefront-" || api.createCount() != 1 {
				t.Fatalf("acknowledge wrote %q in %d creates", stored.Name, api.createCount())
			}
			if strings.Contains(stdout, "Waiting") {
				t.Fatalf("acknowledge without --wait says it waits:\n%s", stdout)
			}
		})
	}
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	content, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

// A migration that records no unresolved run has nothing to acknowledge, and
// the refusal names the resource, writes nothing and says how the last one
// was settled.
func TestAcknowledgeWritesNothingWhenNoRunWaits(t *testing.T) {
	for _, test := range []struct {
		name      string
		migration *operatorv1alpha1.PtahMigration
		says      []string
		unsaid    string
	}{
		{"none ever", resting("migration").(*operatorv1alpha1.PtahMigration), nil, "The last one"},
		{"one a read settled", held(func(migration *operatorv1alpha1.PtahMigration) {
			migration.Status.UnresolvedRun = nil
			migration.Status.ResolvedRun = &operatorv1alpha1.ResolvedMigrationRunStatus{OperationID: heldOperation,
				Outcome: operatorv1alpha1.MigrationRunOutcomeUnknown, Resolution: operatorv1alpha1.MigrationRunResolvedByHistoryRead,
				ResolvedAt: metav1.NewTime(answeredAt)}
		}), []string{"The last one was settled: Unknown run " + heldOperation + ", by a history read at 2026-10-01T09:31:00Z."}, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			api := newAcknowledgments(t, test.migration)

			code, stdout, stderr := runCommand(t, api, "acknowledge", "migration/storefront", "--operation", heldOperation)

			if code != exitAbsent || stdout != "" || api.createCount() != 0 {
				t.Fatalf("acknowledge = %d after %d creates, stdout %q, stderr %q", code, api.createCount(), stdout, stderr)
			}
			requireSays(t, "acknowledge's refusal", stderr, append([]string{
				"ptahmigration/storefront in namespace demo records no unresolved run: no run is waiting to be settled. Nothing was written.",
			}, test.says...)...)
			if test.unsaid != "" && strings.Contains(stderr, test.unsaid) {
				t.Fatalf("the refusal says %q of a migration that settled none:\n%s", test.unsaid, stderr)
			}
		})
	}
}

// --operation binds the write to the run the person investigated: a record
// that names another run is answered before anything is printed or sent.
func TestAcknowledgeWritesNothingForAnotherRunThanTheOneBound(t *testing.T) {
	api := newAcknowledgments(t, held(func(migration *operatorv1alpha1.PtahMigration) {
		migration.Status.UnresolvedRun.OperationID = laterOperation
	}))

	code, stdout, stderr := runCommand(t, api, "acknowledge", "migration/storefront", "--operation", heldOperation)

	if code != exitNotDone || stdout != "" || api.createCount() != 0 {
		t.Fatalf("acknowledge = %d after %d creates, stdout %q, stderr %q", code, api.createCount(), stdout, stderr)
	}
	requireSays(t, "acknowledge's refusal", stderr,
		"ptahmigration/storefront in namespace demo is waiting on operation "+laterOperation+", not the "+heldOperation+
			" given. Nothing was written.",
		"kubectl ptah migration storefront -n demo shows the run it records; establish what that run did before you acknowledge it.")
}

// What the API server answers the create decides the exit status, and its own
// words reach the person.
func TestAcknowledgeExitsByWhatTheAPIServerSaid(t *testing.T) {
	forbidden := func(message string) error {
		return &apierrors.StatusError{ErrStatus: metav1.Status{Status: metav1.StatusFailure, Code: http.StatusForbidden,
			Reason: metav1.StatusReasonForbidden, Message: message}}
	}
	migrations := operatorv1alpha1.GroupVersion.WithResource("ptahmigrations").GroupResource()
	named := func(operation string) *operatorv1alpha1.PtahMigrationRunAcknowledgment {
		return &operatorv1alpha1.PtahMigrationRunAcknowledgment{
			ObjectMeta: metav1.ObjectMeta{Namespace: demo, Name: "mine"},
			Spec: operatorv1alpha1.PtahMigrationRunAcknowledgmentSpec{
				MigrationRef: operatorv1alpha1.ImmutableObjectReference{Name: "storefront", UID: "uid-storefront"},
				OperationID:  operation, AcknowledgedBy: operatorv1alpha1.ApprovalIdentity{Username: "bob@example.com"},
			},
		}
	}
	for _, test := range []struct {
		name         string
		migration    *operatorv1alpha1.PtahMigration
		existing     client.Object
		refuse       error
		readErr      error
		beforeCreate func(*acknowledgments)
		code         int
		says         []string
		sent         int
	}{
		{
			// Admission reads the migration live: a run recorded after the
			// command read the status is refused there, and nothing is stored.
			name: "admission, the record moved since the read",
			beforeCreate: func(a *acknowledgments) {
				a.writeMigration(func(status *operatorv1alpha1.PtahMigrationStatus) { status.UnresolvedRun.OperationID = laterOperation })
			},
			code: exitRefused, sent: 1,
			says: []string{`admission webhook "mmigrationrunacknowledgment.operator.ptah.run" denied the request: referenced ` +
				`migration's unresolved run is operation ` + laterOperation + `, not the one this acknowledgment names`,
				"Nothing was written. kubectl ptah migration storefront -n demo shows the run the migration records now."},
		},
		{
			name: "admission, the migration replaced since the read",
			beforeCreate: func(a *acknowledgments) {
				migration := a.migration()
				if err := a.Client.Delete(context.Background(), migration); err != nil {
					a.t.Fatal(err)
				}
				migration.ResourceVersion, migration.UID = "", "uid-another"
				if err := a.Client.Create(context.Background(), migration); err != nil {
					a.t.Fatal(err)
				}
			},
			code: exitRefused, sent: 1, says: []string{"referenced migration UID does not match; the migration was replaced", "Nothing was written."},
		},
		{
			name: "RBAC", sent: 1, code: exitRefused,
			refuse: forbidden(`ptahmigrationrunacknowledgments.operator.ptah.run is forbidden: User "bob" cannot create resource "ptahmigrationrunacknowledgments" in API group "operator.ptah.run" in the namespace "demo"`),
			says: []string{`User "bob" cannot create`, "Nothing was written.",
				"acknowledge needs get on ptahmigrations and create on ptahmigrationrunacknowledgments in namespace demo."},
		},
		{
			name: "the name holds an acknowledgment of this run", existing: named(heldOperation), code: exitRefused, sent: 1,
			says: []string{"already exists", "PtahMigrationRunAcknowledgment mine already acknowledges operation " + heldOperation +
				", from bob@example.com, and this request stored nothing."},
		},
		{
			name: "the name holds an acknowledgment of another run", existing: named(laterOperation), code: exitRefused, sent: 1,
			says: []string{"PtahMigrationRunAcknowledgment mine names another run. Nothing was written; pass another --name."},
		},
		{name: "unauthorized", refuse: apierrors.NewUnauthorized("Unauthorized"), code: exitRefused, sent: 1,
			says: []string{"did not accept your credentials. Nothing was written."}},
		{name: "too many requests", refuse: apierrors.NewTooManyRequests("the server has received too many requests", 1),
			code: exitRefused, sent: 1, says: []string{"Run the command again"}},
		{name: "no answer", refuse: context.DeadlineExceeded, code: exitUnknown, sent: 1,
			says: []string{"The API server did not answer in time. The acknowledgment may have been stored; kubectl ptah migration " +
				"storefront -n demo lists the acknowledgments that name storefront before you acknowledge again."}},
		{name: "a server error", refuse: apierrors.NewInternalError(errors.New("etcd")), code: exitUnknown, sent: 1,
			says: []string{"may have been stored"}},
		// Nothing was sent: the read is refused, not the create.
		{name: "RBAC refuses the read", code: exitFailed,
			readErr: forbidden(`ptahmigrations.operator.ptah.run "storefront" is forbidden: User "bob" cannot get resource "ptahmigrations" in API group "operator.ptah.run" in the namespace "demo"`),
			says:    []string{`cannot get resource "ptahmigrations"`, "Nothing was written. acknowledge needs get on ptahmigrations"}},
		{name: "the migration is not there", readErr: apierrors.NewNotFound(migrations, "storefront"), code: exitAbsent,
			says: []string{`"storefront" not found`}},
		{name: "the migration is being deleted", code: exitNotDone,
			migration: held(func(migration *operatorv1alpha1.PtahMigration) {
				migration.DeletionTimestamp = &metav1.Time{Time: answeredAt}
				migration.Finalizers = []string{"operator.ptah.run/test"}
			}),
			says: []string{"the migration is being deleted. Nothing was written: admission takes no acknowledgment of a migration being deleted."}},
	} {
		t.Run(test.name, func(t *testing.T) {
			migration := test.migration
			if migration == nil {
				migration = held()
			}
			objects := []client.Object{migration}
			if test.existing != nil {
				objects = append(objects, test.existing)
			}
			api := newAcknowledgments(t, objects...)
			api.refuse, api.readErr, api.beforeCreate = test.refuse, test.readErr, test.beforeCreate

			code, _, stderr := runCommand(t, api, "acknowledge", "migration/storefront", "--name", "mine")

			if code != test.code || api.createCount() != test.sent {
				t.Fatalf("acknowledge = %d after %d creates, stderr %q; want %d after %d", code, api.createCount(), stderr, test.code, test.sent)
			}
			requireSays(t, "acknowledge's stderr", stderr, test.says...)
		})
	}
}

// --wait ends on the operator's answer and says which one it gave: Consumed,
// with the run it settled in the acknowledger's name, or Stale, which settled
// nothing.
func TestAcknowledgeWaitReportsTheAnswer(t *testing.T) {
	for _, test := range []struct {
		name   string
		answer func(*acknowledgments, *operatorv1alpha1.PtahMigrationRunAcknowledgment)
		code   int
		stdout []string
		stderr []string
	}{
		{
			name: "Consumed", answer: consume, code: exitOK,
			stdout: []string{
				": Consumed=True (RunAcknowledged): The acknowledgment settled the unresolved run it names.\n" +
					"  Settled run: Unknown run " + heldOperation + ", by acknowledgment ",
				" from alice@example.com at 2026-10-01T09:31:00Z\n" +
					"It reads the database again before it plans anything. kubectl ptah migration storefront -n demo shows what it plans next.\n",
			},
		},
		{
			name: "Stale", answer: readFirst, code: exitWillNotReach,
			stderr: []string{" settled nothing: Stale=True (RunNotUnresolved): The run was already settled (HistoryRead).\n" +
				"kubectl ptah migration storefront -n demo shows what the migration records now.\n"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				api := newAcknowledgments(t, held())
				// Two reads find no answer, as two polls land before the
				// operator's next pass.
				api.answerOn, api.answer = 3, test.answer

				code, stdout, stderr := runCommand(t, api, "acknowledge", "migration/storefront", "--operation", heldOperation, "--wait")

				if code != test.code {
					t.Fatalf("acknowledge --wait = %d, stdout %q, stderr %q", code, stdout, stderr)
				}
				name := api.stored().Name
				requireSays(t, "acknowledge --wait's stderr", stderr,
					"Waiting up to 5m0s for the operator to answer acknowledgment "+name+".\n")
				requireSays(t, "acknowledge --wait's stdout", stdout, test.stdout...)
				requireSays(t, "acknowledge --wait's stderr", stderr, test.stderr...)
				if test.code == exitOK && !strings.Contains(stdout, "The operator took acknowledgment "+name+":") {
					t.Fatalf("the report does not name the acknowledgment:\n%s", stdout)
				}
				if strings.Contains(stdout, "acknowledge --wait waits for it") {
					t.Fatalf("acknowledge --wait points at the wait it ran:\n%s", stdout)
				}
			})
		})
	}
}

// acknowledgeGolden is what acknowledge --wait prints when the operator takes
// the acknowledgment. The acceptance row's reading of that report in test/e2e
// is held to this file, so the report it reads is the one the command prints.
var acknowledgeGolden = filepath.Join("testdata", "acknowledge", "consumed.txt")

func TestAcknowledgeReportMatchesTheGoldenFile(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := newAcknowledgments(t, held())
		api.answerOn, api.answer = 2, consume

		code, stdout, stderr := runCommand(t, api, "acknowledge", "migration/storefront", "--operation", heldOperation,
			"--name", "storefront-accounted-for", "--wait")

		if code != exitOK {
			t.Fatalf("acknowledge --wait = %d, stdout %q, stderr %q", code, stdout, stderr)
		}
		if *updateGolden {
			if err := os.MkdirAll(filepath.Dir(acknowledgeGolden), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(acknowledgeGolden, []byte(stdout), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		golden, err := os.ReadFile(acknowledgeGolden)
		if err != nil {
			t.Fatalf("read the golden report (run go test -update to write it): %v", err)
		}
		if stdout != string(golden) {
			t.Fatalf("acknowledge --wait printed what %s does not hold:\n%s", acknowledgeGolden, stdout)
		}
	})
}

// A wait nothing answers ends at its timeout, or at once when the migration
// the operator would answer from is gone, and says what it last saw.
func TestAcknowledgeWaitEndsWithoutAnAnswer(t *testing.T) {
	for _, test := range []struct {
		name    string
		prepare func(*acknowledgments)
		code    int
		says    []string
	}{
		{
			name: "the timeout", code: exitTimedOut,
			prepare: func(a *acknowledgments) {
				a.answerOn, a.answer = 2, func(a *acknowledgments, _ *operatorv1alpha1.PtahMigrationRunAcknowledgment) {
					a.writeMigration(func(status *operatorv1alpha1.PtahMigrationStatus) {
						status.ActiveOperation = &operatorv1alpha1.MigrationOperationStatus{Type: operatorv1alpha1.MigrationOperationHistory}
					})
				}
			},
			says: []string{"the operator did not answer acknowledgment ", " within 10s.\n",
				"  Conditions:  none written yet\n", "  Migration:   phase Blocked, History operation in flight\n",
				"The operator answers an acknowledgment between operations, so one in flight delays it."},
		},
		{
			name: "the migration deleted", code: exitWillNotReach,
			prepare: func(a *acknowledgments) {
				a.answerOn, a.answer = 2, func(a *acknowledgments, _ *operatorv1alpha1.PtahMigrationRunAcknowledgment) {
					if err := a.Client.Delete(context.Background(), a.migration()); err != nil {
						a.t.Fatal(err)
					}
				}
			},
			says: []string{"kubectl-ptah: nothing will answer acknowledgment ", ": ptahmigration/storefront was deleted.\n"},
		},
		{
			name: "the acknowledgment deleted", code: exitWillNotReach,
			prepare: func(a *acknowledgments) {
				a.answerOn, a.answer = 2, func(a *acknowledgments, acknowledgment *operatorv1alpha1.PtahMigrationRunAcknowledgment) {
					if err := a.Client.Delete(context.Background(), acknowledgment); err != nil {
						a.t.Fatal(err)
					}
				}
			},
			says: []string{"kubectl-ptah: nothing will answer acknowledgment ", ": it was deleted.\n"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				api := newAcknowledgments(t, held())
				test.prepare(api)

				code, _, stderr := runCommand(t, api, "acknowledge", "migration/storefront", "--wait", "--wait-timeout", "10s")

				if code != test.code {
					t.Fatalf("acknowledge --wait = %d, stderr %q; want %d", code, stderr, test.code)
				}
				requireSays(t, "acknowledge --wait's stderr", stderr, test.says...)
			})
		})
	}
}

// In JSON stdout is the acknowledgment alone: as admission stored it, or with
// --wait as the operator answered it Consumed. A wait that ends any other way
// prints nothing there, as a wait does. The run it names goes to stderr.
func TestAcknowledgePrintsTheAcknowledgmentAsJSON(t *testing.T) {
	for _, test := range []struct {
		name      string
		arguments []string
		answer    func(*acknowledgments, *operatorv1alpha1.PtahMigrationRunAcknowledgment)
		code      int
		condition string
	}{
		{name: "as stored", answer: consume, code: exitOK},
		{name: "as answered", arguments: []string{"--wait"}, answer: consume, code: exitOK,
			condition: operatorv1alpha1.ConditionAcknowledgmentConsumed},
		{name: "answered Stale", arguments: []string{"--wait"}, answer: readFirst, code: exitWillNotReach},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				api := newAcknowledgments(t, held())
				api.answerOn, api.answer = 1, test.answer

				code, stdout, stderr := runCommand(t, api, append([]string{"acknowledge", "migration/storefront", "-o", "json"}, test.arguments...)...)

				if code != test.code {
					t.Fatalf("acknowledge -o json = %d, stdout %q, stderr %q", code, stdout, stderr)
				}
				requireSays(t, "acknowledge -o json's stderr", stderr, "Acknowledging the unresolved run of ptahmigration/storefront",
					"  Operation: "+heldOperation+"\n")
				if strings.Contains(stderr, "Waiting up to") {
					t.Fatalf("acknowledge -o json --wait writes a progress line:\n%s", stderr)
				}
				if test.code != exitOK {
					if stdout != "" {
						t.Fatalf("a wait that ended %d printed %q", code, stdout)
					}
					return
				}
				printed := &operatorv1alpha1.PtahMigrationRunAcknowledgment{}
				if err := json.Unmarshal([]byte(stdout), printed); err != nil {
					t.Fatalf("stdout is not one acknowledgment: %v\n%s", err, stdout)
				}
				if printed.Kind != "PtahMigrationRunAcknowledgment" || printed.APIVersion != operatorv1alpha1.GroupVersion.String() ||
					printed.Spec.OperationID != heldOperation || printed.Spec.AcknowledgedBy.Username != "alice@example.com" {
					t.Fatalf("stdout printed %s", stdout)
				}
				if got := len(printed.Status.Conditions); (test.condition == "") != (got == 0) ||
					test.condition != "" && printed.Status.Conditions[0].Type != test.condition {
					t.Fatalf("the printed acknowledgment carries %v, want %q", printed.Status.Conditions, test.condition)
				}
			})
		})
	}
}

// The command the migration view prints under Unresolved run is one that
// acknowledges the run the view shows: copied as it is, it parses, binds that
// operation, and writes it.
func TestTheViewPrintsAnAcknowledgeCommandThatWritesTheRunItShows(t *testing.T) {
	api := newAcknowledgments(t, held())
	view, err := migrationview.Load(context.Background(), api, demo, "storefront")
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	if err := migrationview.Render(&text, view, migrationview.Text); err != nil {
		t.Fatal(err)
	}
	command, err := printedCommand(text.String())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(command, "--operation "+heldOperation) {
		t.Fatalf("the view prints %q, which does not bind the run it shows", command)
	}

	code, stdout, stderr := runCommand(t, api, strings.Fields(strings.TrimPrefix(command, "kubectl ptah "))...)

	if code != exitOK || api.stored().Spec.OperationID != heldOperation {
		t.Fatalf("%s = %d, stdout %q, stderr %q", command, code, stdout, stderr)
	}
	// Once the record names another run, the same command writes nothing.
	later := newAcknowledgments(t, held(func(migration *operatorv1alpha1.PtahMigration) {
		migration.Status.UnresolvedRun.OperationID = laterOperation
	}))
	if code, _, _ := runCommand(t, later, strings.Fields(strings.TrimPrefix(command, "kubectl ptah "))...); code != exitNotDone ||
		later.createCount() != 0 {
		t.Fatalf("%s against another run = %d after %d creates", command, code, later.createCount())
	}
}

// printedCommand reads the acknowledge command a view printed, joining the
// line its backslash continues.
func printedCommand(text string) (string, error) {
	lines := strings.Split(text, "\n")
	for index, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "kubectl ptah acknowledge ") {
			continue
		}
		next := ""
		if index+1 < len(lines) {
			next = strings.TrimSpace(lines[index+1])
		}
		if !strings.HasSuffix(trimmed, `\`) || !strings.HasPrefix(next, "--") {
			return "", fmt.Errorf("the command is not continued onto a second line: %q", line)
		}
		return strings.TrimSuffix(trimmed, `\`) + next, nil
	}
	return "", fmt.Errorf("the view prints no acknowledge command:\n%s", text)
}

// The reading of a printed command refuses a view that prints none, and one
// whose command breaks off, and joins one that holds.
func TestPrintedCommandRefuses(t *testing.T) {
	t.Parallel()
	for name, text := range map[string]string{
		"no command":    "Unresolved run:  Unknown\n  settle it with a PtahMigrationRunAcknowledgment\n",
		"no line after": "    kubectl ptah acknowledge migration/storefront -n demo \\",
		"not continued": "    kubectl ptah acknowledge migration/storefront -n demo\n      --operation sha256:00\n",
	} {
		if command, err := printedCommand(text); err == nil {
			t.Errorf("%s: printedCommand read %q from %q", name, command, text)
		}
	}
	command, err := printedCommand("x\n    kubectl ptah acknowledge migration/storefront -n demo \\\n      --operation sha256:00\n")
	if err != nil || command != "kubectl ptah acknowledge migration/storefront -n demo --operation sha256:00" {
		t.Fatalf("printedCommand = %q, %v", command, err)
	}
}

// What acknowledge refuses before it reaches a cluster.
func TestAcknowledgeRefusesACommandLineItCannotActOn(t *testing.T) {
	api := newAcknowledgments(t, held())
	for _, test := range []struct {
		arguments []string
		says      string
	}{
		{[]string{"acknowledge", "schema/storefront"}, "acknowledge takes a PtahMigration, as migration/NAME."},
		{[]string{"acknowledge", "storefront"}, "does not name a resource"},
		{[]string{"acknowledge", "migration/storefront", "--operation", "9d8a95eb"}, `--operation "9d8a95eb" is not an operation ID.`},
		{[]string{"acknowledge", "migration/storefront", "--operation", strings.ToUpper(heldOperation)}, "is not an operation ID"},
		{[]string{"acknowledge", "migration/storefront", "--wait", "--wait-timeout", "0s"}, "--wait-timeout has to be longer than zero"},
		{[]string{"acknowledge", "migration/storefront", "-o", "wide"}, `unknown output format "wide"`},
	} {
		code, stdout, stderr := runCommand(t, api, test.arguments...)
		if code != exitUsage || stdout != "" || !strings.Contains(stderr, test.says) {
			t.Fatalf("%q = %d, stdout %q, stderr %q; want usage naming %q", test.arguments, code, stdout, stderr, test.says)
		}
	}
	if api.createCount() != 0 {
		t.Fatalf("%d acknowledgments were sent for command lines acknowledge refuses", api.createCount())
	}
}
