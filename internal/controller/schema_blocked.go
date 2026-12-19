package controller

import (
	"slices"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
)

// schemaPlanRefusals are the refusals of a plan: Ptah planned a change the
// policy does not let run. Only the next plan answers them, so the read that
// leads to it leaves them standing.
var schemaPlanRefusals = []operatorv1alpha1.ConditionReason{
	operatorv1alpha1.ReasonDestructiveChangesDisabled,
	operatorv1alpha1.ReasonProtectedTable,
}

// schemaVerificationRefusals is the verification policy's refusal of the
// artifact. Verify answers it, and so does a source with no policy to refuse
// it, or another digest under the reference.
var schemaVerificationRefusals = []operatorv1alpha1.ConditionReason{operatorv1alpha1.ReasonPolicyRefused}

// Blocked's words where a refusal stopped holding.
const (
	schemaPlannedAgainMessage    = "Ptah planned the managed scope again, and nothing refuses what it found"
	schemaVerifiedMessage        = "The artifact satisfied its verification policy, and nothing refuses it"
	schemaSourceResolvedMessage  = "The source was read, and it has no verification policy to refuse it"
	schemaDigestMovedMessage     = "The reference resolved to another digest, and nothing has refused that artifact"
	schemaDestructiveRefusalText = "Plan contains destructive changes and policy disallows them; read them with kubectl ptah plan, " +
		"then either narrow the desired schema or set spec.policy.allowDestructive"
)

// blockSchema records a refusal on Blocked, with the reason the refusal's
// other conditions carry. A refusal that replaces another keeps the time
// Blocked turned True: the schema has been held since then.
func blockSchema(schema *operatorv1alpha1.PtahSchema, reason operatorv1alpha1.ConditionReason, message string) {
	setCondition(schema, operatorv1alpha1.ConditionBlocked, metav1.ConditionTrue, reason, message)
}

// liftSchemaRefusal sets Blocked False where it carries one of the refusals,
// with the reason and words of the answer that ended it. Blocked with any
// other reason is left as it is: another refusal still holds. A schema no
// refusal ever held has no Blocked to lift, and gets none.
func liftSchemaRefusal(
	schema *operatorv1alpha1.PtahSchema,
	refusals []operatorv1alpha1.ConditionReason,
	reason operatorv1alpha1.ConditionReason,
	message string,
) {
	blocked := meta.FindStatusCondition(schema.Status.Conditions, operatorv1alpha1.ConditionBlocked)
	if blocked == nil || blocked.Status != metav1.ConditionTrue ||
		!slices.Contains(refusals, operatorv1alpha1.ConditionReason(blocked.Reason)) {
		return
	}
	setCondition(schema, operatorv1alpha1.ConditionBlocked, metav1.ConditionFalse, reason, message)
}

// liftSchemaPlanRefusal ends a plan's refusal once Ptah planned again and the
// outcome is not one. Blocked takes the reason Ready carries, which the same
// harvest just wrote and which says what the plan came to.
func liftSchemaPlanRefusal(schema *operatorv1alpha1.PtahSchema) {
	reason := operatorv1alpha1.ReasonPublished
	if ready := meta.FindStatusCondition(schema.Status.Conditions, operatorv1alpha1.ConditionReady); ready != nil {
		reason = operatorv1alpha1.ConditionReason(ready.Reason)
	}
	liftSchemaRefusal(schema, schemaPlanRefusals, reason, schemaPlannedAgainMessage)
}
