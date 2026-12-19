package controller

import (
	"context"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/dataplane"
	"github.com/stokaro/ptah-operator/internal/fingerprint"
	"github.com/stokaro/ptah-operator/internal/runner"
)

// keptBlocked fails unless schema still carries the Blocked condition held:
// the same status, reason, words, generation and transition time.
func keptBlocked(t *testing.T, step string, schema *operatorv1alpha1.PtahSchema, held metav1.Condition) {
	t.Helper()
	blocked := meta.FindStatusCondition(schema.Status.Conditions, operatorv1alpha1.ConditionBlocked)
	if blocked == nil || blocked.Status != held.Status || blocked.Reason != held.Reason || blocked.Message != held.Message ||
		blocked.ObservedGeneration != held.ObservedGeneration || !blocked.LastTransitionTime.Equal(&held.LastTransitionTime) {
		t.Fatalf("%s: Blocked = %+v, want %+v kept", step, blocked, held)
	}
}

// heldBlocked is a schema's Blocked condition, which the row needs to exist.
func heldBlocked(t *testing.T, schema *operatorv1alpha1.PtahSchema) metav1.Condition {
	t.Helper()
	blocked := meta.FindStatusCondition(schema.Status.Conditions, operatorv1alpha1.ConditionBlocked)
	if blocked == nil {
		t.Fatalf("no Blocked condition in %+v", schema.Status.Conditions)
	}
	return *blocked
}

// A plan the destructive-change policy refuses holds the schema Blocked, and
// the read at the next interval leaves Blocked alone at every step: the claim
// and the harvest of the Resolve, the Verify and the Observe, which clears the
// plan, and the claim of the Plan. Only the Plan's outcome answers the refusal.
// The same refusal keeps the time Blocked turned True; a plan nothing refuses,
// or no change at all, turns it False with the reason Ready gives.
//
// The Verify here passes, which ends a verification refusal: the step shows
// that ending one refusal leaves another standing.
func TestARefusedPlanHoldsBlockedThroughTheReadThatRefreshesIt(t *testing.T) {
	t.Parallel()

	for _, row := range []struct {
		name string
		// planned is what the Plan at the end of the read finds: a plan
		// document, or none for a database with no changes.
		planned     func(t *testing.T) []byte
		wantStatus  metav1.ConditionStatus
		wantReason  operatorv1alpha1.ConditionReason
		wantMessage string
	}{
		{
			name:        "the same destructive plan",
			planned:     func(t *testing.T) []byte { return safetyPlanDocument(t, "observed-state", true) },
			wantStatus:  metav1.ConditionTrue,
			wantReason:  operatorv1alpha1.ReasonDestructiveChangesDisabled,
			wantMessage: schemaDestructiveRefusalText,
		},
		{
			name:        "a plan nothing refuses",
			planned:     func(t *testing.T) []byte { return safetyPlanDocument(t, "observed-state") },
			wantStatus:  metav1.ConditionFalse,
			wantReason:  operatorv1alpha1.ReasonAwaitingApproval,
			wantMessage: schemaPlannedAgainMessage,
		},
		{
			name:        "no changes",
			planned:     func(*testing.T) []byte { return nil },
			wantStatus:  metav1.ConditionFalse,
			wantReason:  operatorv1alpha1.ReasonInSync,
			wantMessage: schemaPlannedAgainMessage,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			w := newScheduledWalk(t)

			refused := w.publish("refused-plan", safetyPlanDocument(t, "observed-state", true))
			if refused.Status.Phase != operatorv1alpha1.PhaseBlocked ||
				!conditionMatches(refused.Status.Conditions, operatorv1alpha1.ConditionApprovalRequired, metav1.ConditionFalse,
					operatorv1alpha1.ReasonDestructiveChangesDisabled) {
				t.Fatalf("the destructive plan left phase %s and %+v, want it refused", refused.Status.Phase, refused.Status.Conditions)
			}
			held := heldBlocked(t, refused)
			if held.Status != metav1.ConditionTrue || held.Reason != string(operatorv1alpha1.ReasonDestructiveChangesDisabled) ||
				held.Message != schemaDestructiveRefusalText {
				t.Fatalf("Blocked = %+v, want True with the refusal's reason and words", held)
			}

			w.clock.now = refused.Status.NextReconciliationTime.Add(time.Second)
			keptBlocked(t, "the Resolve claim", w.claimed(operatorv1alpha1.OperationResolve), held)
			if _, err := w.reconciler.consumeResult(ctx, w.stored(), nil, runner.Result{
				Operation: runner.OperationResolve, ResolvedDigest: testDigest,
				ResolvedReference: "oci://registry.example/team/schema@" + testDigest,
				ResolvedMediaType: "application/vnd.oci.image.manifest.v1+json", ResolvedSize: 321,
			}, nil, 0); err != nil {
				t.Fatalf("harvest Resolve: %v", err)
			}
			keptBlocked(t, "the Resolve harvest", w.stored(), held)
			verify := w.claimed(operatorv1alpha1.OperationVerify)
			keptBlocked(t, "the Verify claim", verify, held)
			if _, err := w.reconciler.consumeResult(ctx, verify, nil, runner.Result{
				Operation: runner.OperationVerify, ResolvedDigest: testDigest, ObservedArtifactType: dataplane.SchemaArtifactType,
				VerificationPolicyDigest: verify.Status.ActiveOperation.VerificationPolicyDigest,
			}, nil, 0); err != nil {
				t.Fatalf("harvest Verify: %v", err)
			}
			keptBlocked(t, "the Verify harvest", w.stored(), held)
			observe := w.claimed(operatorv1alpha1.OperationObserve)
			keptBlocked(t, "the Observe claim", observe, held)
			if _, err := w.reconciler.consumeResult(ctx, observe, nil, runner.Result{
				Operation: runner.OperationObserve, CoordinationDigest: testCoordinationDigest,
				TargetIdentityDigest: testDigest, DriftReportDigest: testDigest, ObservedDialect: "postgresql",
				ObservedDrift: true, HighestDriftSeverity: "safe", DriftFindingCount: 1,
				DriftFindings: []runner.DriftFindingSummary{{Category: "tables_added", Count: 1, Severity: "safe"}},
			}, nil, 0); err != nil {
				t.Fatalf("harvest Observe: %v", err)
			}
			observed := w.stored()
			if observed.Status.Plan != nil {
				t.Fatalf("the Observe left plan %s, so the refusal outlived nothing", observed.Status.Plan.Name)
			}
			keptBlocked(t, "the Observe harvest", observed, held)
			planning := w.claimed(operatorv1alpha1.OperationPlan)
			keptBlocked(t, "the Plan claim", planning, held)

			document := row.planned(t)
			result := runner.Result{
				Operation: runner.OperationPlan, CoordinationDigest: testCoordinationDigest, TargetIdentityDigest: testDigest,
				PlanOutcome: runner.PlanOutcomeNoChanges,
			}
			if document != nil {
				result.Stdout, result.PlanContentDigest, result.PlanOutcome =
					string(document), fingerprint.DigestBytes(document), runner.PlanOutcomeChanges
			}
			if _, err := w.reconciler.consumeResultWithTransport(ctx, planning, nil, result, nil, 0, true); err != nil {
				t.Fatalf("harvest Plan: %v", err)
			}
			planned := w.stored()
			blocked := heldBlocked(t, planned)
			if blocked.Status != row.wantStatus || blocked.Reason != string(row.wantReason) || blocked.Message != row.wantMessage ||
				blocked.ObservedGeneration != planned.Generation {
				t.Fatalf("Blocked after the Plan = %+v, want %s %s %q", blocked, row.wantStatus, row.wantReason, row.wantMessage)
			}
			if row.wantStatus == metav1.ConditionTrue && !blocked.LastTransitionTime.Equal(&held.LastTransitionTime) {
				t.Fatalf("the same refusal moved Blocked's transition from %v to %v", held.LastTransitionTime, blocked.LastTransitionTime)
			}
			ready := meta.FindStatusCondition(planned.Status.Conditions, operatorv1alpha1.ConditionReady)
			if row.wantStatus == metav1.ConditionFalse && (ready == nil || ready.Reason != string(row.wantReason)) {
				t.Fatalf("Ready = %+v, want the reason Blocked took, %s", ready, row.wantReason)
			}
		})
	}
}

// What a plan comes to decides Blocked for the refusals of a plan and for
// nothing else. Each row starts from the Blocked the row holds, or none, and
// gives the outcome a Plan harvest records.
func TestAPlanOutcomeEndsOnlyARefusalOfAPlan(t *testing.T) {
	t.Parallel()

	destructive := &operatorv1alpha1.PtahSchemaPlan{Spec: operatorv1alpha1.PtahSchemaPlanSpec{Destructive: true}}
	safe := &operatorv1alpha1.PtahSchemaPlan{}
	policyPlan := func(plan *operatorv1alpha1.PtahSchemaPlan, apply operatorv1alpha1.ApplyPolicy) func(*operatorv1alpha1.PtahSchema) {
		return func(schema *operatorv1alpha1.PtahSchema) {
			schema.Spec.Policy.Apply = apply
			setPlanPolicyStatus(schema, plan)
		}
	}
	ended := func(end planEnd) func(*operatorv1alpha1.PtahSchema) {
		return func(schema *operatorv1alpha1.PtahSchema) {
			setCondition(schema, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, end.reason, end.ready)
			setPlanEndBlocked(schema, end)
		}
	}
	for _, row := range []struct {
		name string
		// held is the reason of a Blocked True the schema carries, or empty
		// for none.
		held        operatorv1alpha1.ConditionReason
		outcome     func(*operatorv1alpha1.PtahSchema)
		wantStatus  metav1.ConditionStatus
		wantReason  operatorv1alpha1.ConditionReason
		wantMessage string
	}{
		{
			name:    "a destructive plan the policy disallows, over no refusal",
			outcome: policyPlan(destructive, operatorv1alpha1.ApplyPolicyAlways), wantStatus: metav1.ConditionTrue,
			wantReason: operatorv1alpha1.ReasonDestructiveChangesDisabled, wantMessage: schemaDestructiveRefusalText,
		},
		{
			name: "a destructive plan, over a fence refusal", held: operatorv1alpha1.ReasonProtectedTable,
			outcome: policyPlan(destructive, operatorv1alpha1.ApplyPolicyAlways), wantStatus: metav1.ConditionTrue,
			wantReason: operatorv1alpha1.ReasonDestructiveChangesDisabled, wantMessage: schemaDestructiveRefusalText,
		},
		{
			name: "a plan applied automatically, over a fence refusal", held: operatorv1alpha1.ReasonProtectedTable,
			outcome: policyPlan(safe, operatorv1alpha1.ApplyPolicyAlways), wantStatus: metav1.ConditionFalse,
			wantReason: operatorv1alpha1.ReasonApplyPending, wantMessage: schemaPlannedAgainMessage,
		},
		{
			name: "a plan apply policy Never records, over a destructive refusal", held: operatorv1alpha1.ReasonDestructiveChangesDisabled,
			outcome: policyPlan(safe, operatorv1alpha1.ApplyPolicyNever), wantStatus: metav1.ConditionFalse,
			wantReason: operatorv1alpha1.ReasonApplyDisabled, wantMessage: schemaPlannedAgainMessage,
		},
		{
			name: "a fenced table, over a destructive refusal", held: operatorv1alpha1.ReasonDestructiveChangesDisabled,
			outcome: ended(protectedTableEnd("refusing to change protected table(s) countries")), wantStatus: metav1.ConditionTrue,
			wantReason: operatorv1alpha1.ReasonProtectedTable, wantMessage: protectedTableEnd("").blocked,
		},
		{
			name: "a plan of notes, over a fence refusal", held: operatorv1alpha1.ReasonProtectedTable,
			outcome: ended(unplannableDifferenceEnd("generated column expression changed")), wantStatus: metav1.ConditionFalse,
			wantReason: operatorv1alpha1.ReasonDifferenceNotPlannable, wantMessage: schemaPlannedAgainMessage,
		},
		{
			// The verification refusal is answered by Verify, not by a plan.
			name: "a plan applied automatically, over a verification refusal", held: operatorv1alpha1.ReasonPolicyRefused,
			outcome: policyPlan(safe, operatorv1alpha1.ApplyPolicyAlways), wantStatus: metav1.ConditionTrue,
			wantReason: operatorv1alpha1.ReasonPolicyRefused, wantMessage: "held",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			schema := schemaFixture()
			if row.held != "" {
				setCondition(schema, operatorv1alpha1.ConditionBlocked, metav1.ConditionTrue, row.held, "held")
			}
			row.outcome(schema)
			blocked := heldBlocked(t, schema)
			if blocked.Status != row.wantStatus || blocked.Reason != string(row.wantReason) || blocked.Message != row.wantMessage {
				t.Fatalf("Blocked = %+v, want %s %s %q", blocked, row.wantStatus, row.wantReason, row.wantMessage)
			}
		})
	}

	// A schema nothing refused gets no Blocked from a plan that refuses
	// nothing: False would date a refusal that never was.
	for name, outcome := range map[string]func(*operatorv1alpha1.PtahSchema){
		"a plan applied automatically": policyPlan(safe, operatorv1alpha1.ApplyPolicyAlways),
		"a plan of notes":              ended(unplannableDifferenceEnd("generated column expression changed")),
	} {
		t.Run(name+", over no refusal", func(t *testing.T) {
			t.Parallel()
			schema := schemaFixture()
			outcome(schema)
			if blocked := meta.FindStatusCondition(schema.Status.Conditions, operatorv1alpha1.ConditionBlocked); blocked != nil {
				t.Fatalf("Blocked = %+v, want none", blocked)
			}
		})
	}
}

// A verification refusal is an answer about one artifact, so it holds through
// a Resolve that finds the same digest and ends at a Verify that passes or at a
// Resolve that finds another digest. A refusal of a plan is no answer about the
// artifact, so the digest that moves leaves it standing.
func TestAVerificationRefusalHoldsUntilAnArtifactAnswersIt(t *testing.T) {
	t.Parallel()

	resolve := func(t *testing.T, w *planWalk, digest string) *operatorv1alpha1.PtahSchema {
		t.Helper()
		if _, err := w.reconciler.consumeResult(context.Background(), w.claim(operatorv1alpha1.OperationResolve, "resolve"), nil, runner.Result{
			Operation: runner.OperationResolve, ResolvedDigest: digest,
			ResolvedReference: "oci://registry.example/team/schema@" + digest,
			ResolvedMediaType: "application/vnd.oci.image.manifest.v1+json", ResolvedSize: 321,
		}, nil, 0); err != nil {
			t.Fatalf("harvest Resolve: %v", err)
		}
		return w.stored()
	}
	refusedWalk := func(t *testing.T, reason operatorv1alpha1.ConditionReason) (*planWalk, metav1.Condition) {
		t.Helper()
		w := newPlanWalk(t, operatorv1alpha1.ApplyPolicyOnApproval)
		stored := w.stored()
		stored.Status.Source.RequestedReference = stored.Spec.Desired.OCIRef
		setCondition(stored, operatorv1alpha1.ConditionBlocked, metav1.ConditionTrue, reason, "refused")
		if err := w.api.Status().Update(context.Background(), stored); err != nil {
			t.Fatal(err)
		}
		return w, heldBlocked(t, w.stored())
	}

	t.Run("the same digest, then a Verify that passes", func(t *testing.T) {
		t.Parallel()
		w, held := refusedWalk(t, operatorv1alpha1.ReasonPolicyRefused)
		keptBlocked(t, "the Resolve of the same digest", resolve(t, w, testDigest), held)
		// The claim names the policy planHarvestFixture stores, as the claim
		// the controller makes does.
		policyDigest := fingerprint.DigestBytes([]byte("policy"))
		verify := w.stored()
		verify.Status.ActiveOperation = &operatorv1alpha1.ActiveOperationStatus{
			Type: operatorv1alpha1.OperationVerify, ID: "verify", JobName: "verify-job", JobUID: "job-uid",
			StartedAt: metav1.Now(), Attempt: 1, VerificationPolicyUID: testPolicyUID, VerificationPolicyDigest: policyDigest,
		}
		bindActiveInput(t, verify)
		if err := w.api.Status().Update(context.Background(), verify); err != nil {
			t.Fatal(err)
		}
		if _, err := w.reconciler.consumeResult(context.Background(), w.stored(), nil, runner.Result{
			Operation: runner.OperationVerify, ResolvedDigest: testDigest, ObservedArtifactType: dataplane.SchemaArtifactType,
			VerificationPolicyDigest: policyDigest,
		}, nil, 0); err != nil {
			t.Fatalf("harvest Verify: %v", err)
		}
		verified := w.stored()
		if !verified.Status.Source.Verified {
			t.Fatalf("the Verify did not pass, so nothing answered the refusal: %+v", verified.Status.Source)
		}
		if !conditionMatches(verified.Status.Conditions, operatorv1alpha1.ConditionBlocked, metav1.ConditionFalse, operatorv1alpha1.ReasonPolicySatisfied) ||
			heldBlocked(t, verified).Message != schemaVerifiedMessage {
			t.Fatalf("Blocked after the Verify = %+v, want False PolicySatisfied", heldBlocked(t, verified))
		}
	})
	t.Run("another digest", func(t *testing.T) {
		t.Parallel()
		w, _ := refusedWalk(t, operatorv1alpha1.ReasonPolicyRefused)
		moved := resolve(t, w, safetyOtherDigest)
		if !conditionMatches(moved.Status.Conditions, operatorv1alpha1.ConditionBlocked, metav1.ConditionFalse, operatorv1alpha1.ReasonDigestPinned) ||
			heldBlocked(t, moved).Message != schemaDigestMovedMessage {
			t.Fatalf("Blocked after another digest = %+v, want False DigestPinned", heldBlocked(t, moved))
		}
	})
	t.Run("the same digest under another reference", func(t *testing.T) {
		t.Parallel()
		w, _ := refusedWalk(t, operatorv1alpha1.ReasonPolicyRefused)
		stored := w.stored()
		stored.Status.Source.RequestedReference = "oci://registry.example/team/schema:previous"
		if err := w.api.Status().Update(context.Background(), stored); err != nil {
			t.Fatal(err)
		}
		held := heldBlocked(t, w.stored())
		resolved := resolve(t, w, testDigest)
		if resolved.Status.Source.RequestedReference != resolved.Spec.Desired.OCIRef {
			t.Fatalf("the Resolve recorded reference %q, so no other reference was read", resolved.Status.Source.RequestedReference)
		}
		keptBlocked(t, "the Resolve of the same digest under another reference", resolved, held)
	})
	t.Run("another digest, over a refusal of a plan", func(t *testing.T) {
		t.Parallel()
		w, held := refusedWalk(t, operatorv1alpha1.ReasonDestructiveChangesDisabled)
		keptBlocked(t, "the Resolve of another digest", resolve(t, w, safetyOtherDigest), held)
	})
}

// A source with no verification policy has nothing to refuse it, so reading
// one ends a verification refusal the artifact before it left: a Git commit, an
// HTTPS download, an S3 object and a ConfigMap copied into a snapshot. A
// refusal of a plan stays: the next plan answers it.
func TestASourceWithNoVerificationPolicyEndsAVerificationRefusal(t *testing.T) {
	t.Parallel()

	sources := []struct {
		name   string
		reason operatorv1alpha1.ConditionReason
		read   func(t *testing.T, held operatorv1alpha1.ConditionReason) *operatorv1alpha1.PtahSchema
	}{
		{
			name: "a Git commit", reason: operatorv1alpha1.ReasonCommitResolved,
			read: func(t *testing.T, held operatorv1alpha1.ConditionReason) *operatorv1alpha1.PtahSchema {
				schema := gitResolvingSchema(t, nil)
				setCondition(schema, operatorv1alpha1.ConditionBlocked, metav1.ConditionTrue, held, "refused")
				return reconcileGitResolve(t, schema, gitResolveFrame(t, testDigest, gitCommitA, gitContentOne))
			},
		},
		{
			name: "an HTTPS download", reason: operatorv1alpha1.ReasonDownloadVerified,
			read: func(t *testing.T, held operatorv1alpha1.ConditionReason) *operatorv1alpha1.PtahSchema {
				schema := httpsResolvingSchema(t, httpsSourceSpec(), nil)
				setCondition(schema, operatorv1alpha1.ConditionBlocked, metav1.ConditionTrue, held, "refused")
				return reconcileGitResolve(t, schema, httpsResolveFrame(t, testDigest, httpsDownloadA, gitContentOne, 0))
			},
		},
		{
			name: "an S3 object", reason: operatorv1alpha1.ReasonDownloadVerified,
			read: func(t *testing.T, held operatorv1alpha1.ConditionReason) *operatorv1alpha1.PtahSchema {
				schema := s3ResolvingSchema(t, s3SourceSpec(), nil)
				setCondition(schema, operatorv1alpha1.ConditionBlocked, metav1.ConditionTrue, held, "refused")
				return reconcileGitResolve(t, schema, s3ResolveFrame(t, testDigest, httpsDownloadA, s3VersionA, gitContentOne, 0))
			},
		},
		{
			name: "a ConfigMap", reason: operatorv1alpha1.ReasonSnapshotTaken,
			read: func(t *testing.T, held operatorv1alpha1.ConditionReason) *operatorv1alpha1.PtahSchema {
				schema := configMapSchemaFixture()
				setCondition(schema, operatorv1alpha1.ConditionBlocked, metav1.ConditionTrue, held, "refused")
				reconciler, api := fakeReconciler(t, staticLogs{}, schema, sourceConfigMap("CREATE TABLE orders (id int);\n"))
				return reconcileSchema(t, reconciler, api, schema)
			},
		},
	}
	for _, source := range sources {
		t.Run(source.name, func(t *testing.T) {
			t.Parallel()
			read := source.read(t, operatorv1alpha1.ReasonPolicyRefused)
			if read.Status.Phase != operatorv1alpha1.PhaseObserving {
				t.Fatalf("the read left phase %s, want the source resolved", read.Status.Phase)
			}
			blocked := heldBlocked(t, read)
			if blocked.Status != metav1.ConditionFalse || blocked.Reason != string(source.reason) ||
				blocked.Message != schemaSourceResolvedMessage {
				t.Fatalf("Blocked = %+v, want False %s", blocked, source.reason)
			}
		})
		t.Run(source.name+", over a refusal of a plan", func(t *testing.T) {
			t.Parallel()
			read := source.read(t, operatorv1alpha1.ReasonProtectedTable)
			if read.Status.Phase != operatorv1alpha1.PhaseObserving {
				t.Fatalf("the read left phase %s, want the source resolved", read.Status.Phase)
			}
			if !conditionMatches(read.Status.Conditions, operatorv1alpha1.ConditionBlocked, metav1.ConditionTrue, operatorv1alpha1.ReasonProtectedTable) {
				t.Fatalf("Blocked = %+v, want the fence refusal kept", heldBlocked(t, read))
			}
		})
	}
}
