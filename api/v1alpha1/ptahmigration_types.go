package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

// MigrationPhase is the coarse state of one PtahMigration, for a person
// reading `kubectl get`. Conditions carry the machine-readable account.
// +kubebuilder:validation:Enum=Pending;Resolving;Verifying;Reading;Planning;AwaitingApproval;Blocked;Applying;VerifyingHistory;InSync;Suspended;Failed
type MigrationPhase string

const (
	// MigrationPhasePending is a migration whose plan or operation claim the
	// controller discarded because its inputs changed. The next pass starts
	// the read-only chain again from the source. A new migration has no phase
	// until its first pass. An OCI, Git, HTTPS or S3 source moves it to
	// Resolving while a Resolve Job runs; a ConfigMap source, which the manager
	// reads itself, moves it straight to Reading.
	MigrationPhasePending MigrationPhase = "Pending"
	// MigrationPhaseResolving is resolving the artifact reference to a digest.
	MigrationPhaseResolving MigrationPhase = "Resolving"
	// MigrationPhaseVerifying is verifying the artifact against its policy.
	MigrationPhaseVerifying MigrationPhase = "Verifying"
	// MigrationPhaseReading is reading the database's own migration history.
	MigrationPhaseReading MigrationPhase = "Reading"
	// MigrationPhasePlanning is selecting the pending sequence.
	MigrationPhasePlanning MigrationPhase = "Planning"
	// MigrationPhaseAwaitingApproval is a published plan waiting for the exact
	// approval its policy requires.
	MigrationPhaseAwaitingApproval MigrationPhase = "AwaitingApproval"
	// MigrationPhaseBlocked is a resource the controller stopped: a history this
	// artifact cannot continue, such as a modified applied migration or a dirty
	// row, which it never resolves by writing to the database, a run nobody
	// accounted for, an unsupported engine, a realm that does not admit it, or
	// an artifact its verification policy refused, which it reads again at its
	// interval.
	MigrationPhaseBlocked MigrationPhase = "Blocked"
	// MigrationPhaseApplying is an execution Job in flight.
	MigrationPhaseApplying MigrationPhase = "Applying"
	// MigrationPhaseVerifyingHistory follows a run whose outcome a reading of
	// the history has to confirm. It lasts one pass: the next pass claims that
	// read, the phase shows Reading, and the read's result is the verdict.
	MigrationPhaseVerifyingHistory MigrationPhase = "VerifyingHistory"
	// MigrationPhaseInSync is a history that matches the artifact with nothing
	// pending.
	MigrationPhaseInSync MigrationPhase = "InSync"
	// MigrationPhaseSuspended is a resource whose spec asked for no new work.
	MigrationPhaseSuspended MigrationPhase = "Suspended"
	// MigrationPhaseFailed is a run that failed and may be retried once its
	// cause is fixed.
	MigrationPhaseFailed MigrationPhase = "Failed"
)

// MigrationRunOutcome is what a finished execution's own evidence said, read
// from the database rather than from the Job's exit status.
//
// The values are Ptah's, because the controller reports the verdict of the
// engine that was present for the run rather than deriving a second one.
// +kubebuilder:validation:Enum=UpToDate;Applied;Failed;Partial;Unknown
type MigrationRunOutcome string

const (
	// MigrationRunOutcomeUpToDate means the run selected nothing.
	MigrationRunOutcomeUpToDate MigrationRunOutcome = "UpToDate"
	// MigrationRunOutcomeApplied means every selected migration is recorded
	// applied and no revision row is dirty.
	MigrationRunOutcomeApplied MigrationRunOutcome = "Applied"
	// MigrationRunOutcomeFailed means the run stopped and the migration that
	// failed committed nothing. It may be retried once its cause is fixed.
	MigrationRunOutcomeFailed MigrationRunOutcome = "Failed"
	// MigrationRunOutcomePartial means the migration that failed committed some
	// of its statements and not the rest. Retrying the file would run them
	// twice, so recovery is Ptah's own resume path.
	MigrationRunOutcomePartial MigrationRunOutcome = "Partial"
	// MigrationRunOutcomeUnknown means the evidence could not be read, or a
	// dirty row does not say how far it got. Nothing may conclude from this
	// that the migration did or did not run.
	MigrationRunOutcomeUnknown MigrationRunOutcome = "Unknown"
)

// MigrationOperationType is one step of a migration lifecycle. Each one is a
// Job, and each Job belongs to exactly one claim.
// +kubebuilder:validation:Enum=Resolve;Verify;History;Apply
type MigrationOperationType string

const (
	// MigrationOperationResolve turns the artifact reference into a digest.
	MigrationOperationResolve MigrationOperationType = "Resolve"
	// MigrationOperationVerify checks the resolved artifact against its policy.
	MigrationOperationVerify MigrationOperationType = "Verify"
	// MigrationOperationHistory reads the database's own revision table against
	// the artifact and changes nothing.
	MigrationOperationHistory MigrationOperationType = "History"
	// MigrationOperationApply runs the planned sequence.
	MigrationOperationApply MigrationOperationType = "Apply"
)

// MigrationOperationStatus is one durable claim: the work the controller
// decided on, before the Job that carries it exists.
//
// It is durable because the Job is not the record. A claim written first, with
// the Job's deterministic name in it, is what lets a controller that restarts
// mid-dispatch tell the Job it created from one it has not created yet -- and
// what lets admission refuse a Job that no claim asked for.
type MigrationOperationStatus struct {
	// Type is the operation this claim authorizes.
	Type MigrationOperationType `json:"type"`

	// ID is this attempt's identity, distinct from every other attempt of the
	// same operation.
	// +kubebuilder:validation:Pattern=`^sha256:[0-9a-f]{64}$`
	ID string `json:"id"`

	// InputFingerprint is what the operation was decided from. An input that
	// changed while the Job ran is what makes its result stale rather than
	// wrong.
	// +kubebuilder:validation:Pattern=`^sha256:[0-9a-f]{64}$`
	InputFingerprint string `json:"inputFingerprint"`

	// JobName is the deterministic name this claim's Job takes. It is written
	// before the Job is created.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	JobName string `json:"jobName"`

	// JobUID is the exact Job the claim is bound to, once one exists. A Job
	// with the right name and another UID is a different Job.
	JobUID types.UID `json:"jobUID,omitempty"`

	// StartedAt is when the claim was written, which is before the Job exists.
	StartedAt metav1.Time `json:"startedAt"`

	// RetryNotBefore is when a retried attempt may be dispatched. A retry
	// carries the delay the resource asked for, and carrying it here rather
	// than in a requeue is what makes it survive a restart and an early Job or
	// watch event: those re-enter reconciliation at once, and a delay that
	// lived only in a requeue would be lost with the queue.
	//
	// Absent on a first attempt, which waits for nothing.
	RetryNotBefore *metav1.Time `json:"retryNotBefore,omitempty"`

	// Attempt counts this claim among the retries of the same operation.
	// +kubebuilder:validation:Minimum=1
	Attempt int32 `json:"attempt"`

	// ExecutionBindingID is the epoch this claim was authorized under. A
	// rollout that changes a bound execution component retires the claim
	// rather than letting its Job finish under new semantics.
	// +kubebuilder:validation:Pattern=`^v1-[0-9a-f]{32}$`
	ExecutionBindingID string `json:"executionBindingID"`

	// Source is the credential-free artifact binding this operation uses:
	// the resolved digest and the selectors needed to fetch it. Every operation
	// after Resolve carries one, so a newer generation cannot send newly
	// selected credentials to the old artifact's registry.
	Source *SourceAccessBinding `json:"source,omitempty"`

	// Target is the key-free database binding, and CoordinationDigest the realm
	// the operation serializes against.
	Target *DatabaseTargetBinding `json:"target,omitempty"`
	// CoordinationDigest is that realm, hashed.
	CoordinationDigest string `json:"coordinationDigest,omitempty"`

	// PlanRef is the immutable plan an Apply carries out.
	PlanRef *ImmutableObjectReference `json:"planRef,omitempty"`
	// PlanFingerprint is that plan's spec.fingerprint, copied when the claim is
	// written so the record of the run can name it after the plan is gone. A
	// claim written by a release without this field has none.
	// +kubebuilder:validation:MaxLength=128
	// +optional
	PlanFingerprint string `json:"planFingerprint,omitempty"`

	// DispatchStarted records that the one permitted Job create attempt was
	// made. An Apply that crossed this boundary is never recreated, because
	// whether it ran is a question for the database rather than for a retry.
	DispatchStarted bool `json:"dispatchStarted,omitempty"`

	// DispatchNotAfter and ExecutionNotAfter bound the claim in time.
	DispatchNotAfter *metav1.Time `json:"dispatchNotAfter,omitempty"`
	// ExecutionNotAfter is when the authorized run itself expires.
	ExecutionNotAfter *metav1.Time `json:"executionNotAfter,omitempty"`

	// LeaseEpoch is the database lock acquisition this claim was authorized
	// under, and LeaseDurationSeconds how long that acquisition was taken for.
	// A result produced across an epoch change is discarded rather than read:
	// the lock it held was somebody else's by then.
	// +kubebuilder:validation:Pattern=`^v1-[0-9a-f]{32}$`
	LeaseEpoch string `json:"leaseEpoch,omitempty"`
	// LeaseDurationSeconds is how long that acquisition was taken for.
	// +kubebuilder:validation:Minimum=1
	LeaseDurationSeconds int32 `json:"leaseDurationSeconds,omitempty"`
	// LeaseContinuityLost records that the epoch changed under this claim.
	LeaseContinuityLost bool `json:"leaseContinuityLost,omitempty"`

	// ApprovalRef is the approval that authorized this Apply, recorded before
	// dispatch so the run is attributable to the decision that permitted it.
	ApprovalRef *ImmutableObjectReference `json:"approvalRef,omitempty"`
	// ApprovedBy is the identity admission stamped on that approval, copied when
	// the claim is written so the record of the run can name it after the
	// approval is gone. A claim written by a release without this field has none.
	// +optional
	ApprovedBy *ApprovalIdentity `json:"approvedBy,omitempty"`
	// ApprovedAt is when admission stamped it.
	// +optional
	ApprovedAt *metav1.Time `json:"approvedAt,omitempty"`

	// DriftAdvice records that this History read runs the drift check for
	// the reviewer of the plan it may publish. The controller sets it on a
	// History claim of a migration that declares policy.driftCheck when no
	// plan the evidence still supports is published, so the read can publish
	// a new one. It does not set it while an unresolved run keeps the read
	// from planning, or while a History Job of this resource that an earlier
	// claim let go of may still be using the shadow. The claim keeps it so the
	// Job it builds stays the same.
	// +optional
	DriftAdvice bool `json:"driftAdvice,omitempty"`

	// Actor is the name this Apply writes to the database's own migration log:
	// the username admission stamped on the approval ApprovalRef names, or,
	// under apply: Always, a fixed name that says no person approved. The value
	// is personal data when it names a person, and the run writes it to the
	// target database.
	//
	// It is percent-encoded so that every character set stores it and the kubelet
	// expands nothing in it: each byte outside 0x20-0x7E, and % and $, are %XX,
	// and a name over the bound is cut between characters and ends in "...". The
	// rest of printable ASCII reads unchanged, and the schema refuses any other
	// form.
	//
	// The claim keeps its own copy so the Job it builds stays the same whatever
	// happens to the approval afterwards. A claim written by a release without
	// this field has none, and its Job sets no actor, so a later manager still
	// builds the Job that release dispatched and adopts it.
	// +kubebuilder:validation:MaxLength=256
	// +kubebuilder:validation:Pattern=`^([ -#&-~]|%([01][0-9A-F]|2[45]|7F|[89A-F][0-9A-F]))*$`
	Actor string `json:"actor,omitempty"`

	// AdmissionSnapshot is the Pod envelope resolved before dispatch and bound
	// into the Job and its Pod template. It is what lets Pod admission permit
	// the built-in mutations that are modeled and safe while refusing any other
	// change to what the Pod executes. A migration Pod is judged by the same
	// envelope as a schema Pod, because it is the same kind of Pod.
	AdmissionSnapshot *PodAdmissionSnapshot `json:"admissionSnapshot,omitempty"`
	// AdmissionSnapshotRefreshed records that this claim's admission snapshot
	// was resolved a second time, because the Job template this manager
	// builds differed from the one the snapshot recorded before anything was
	// dispatched. That happens once, when a manager release that shares the
	// execution binding takes over an undispatched claim. It happens at most
	// once per claim: a template that differs again comes from a builder that
	// does not build the same Job twice, and the claim is retired instead.
	AdmissionSnapshotRefreshed bool `json:"admissionSnapshotRefreshed,omitempty"`
}

// MigrationPolicy decides when a planned sequence may execute.
type MigrationPolicy struct {
	// Apply defaults to OnApproval. A migration artifact carries arbitrary SQL,
	// and no analyzer classifies arbitrary SQL as safe, so the conservative
	// setting is the default one rather than the one an operator opts into.
	// +kubebuilder:default=OnApproval
	Apply ApplyPolicy `json:"apply,omitempty"`

	// LockTimeout bounds the wait for the database's own migration lock. It is
	// the lock the engine takes, not the Kubernetes Lease: two controllers that
	// never run at the same time still need the database to serialize them.
	// +kubebuilder:default="5m"
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('1s') && duration(self) <= duration('1h')",message="policy.lockTimeout must be between 1s and 1h"
	LockTimeout metav1.Duration `json:"lockTimeout,omitempty"`

	// TransactionMode is how Ptah is asked to wrap the run: "file" for one
	// transaction per migration file, "none" to wrap nothing. The spellings are
	// Ptah's own.
	//
	// Unset passes no mode and Ptah chooses. There is no default here on
	// purpose: one would change how every stored resource already runs, and
	// would pin this API to a value Ptah is free to move.
	//
	// A MySQL-family database refuses "file" whenever an interceptor is
	// installed, so this is a requirement to check against the target rather
	// than a preference. The migration lifecycle section of the architecture
	// reference says what the operator does with the answer.
	// +kubebuilder:validation:Enum=file;none
	TransactionMode string `json:"transactionMode,omitempty"`

	// DriftCheck asks Ptah to compare the target's live schema with the schema
	// its applied history replays to, under the migration lock and before any
	// pending migration runs. An Apply whose check does not come back clean
	// runs nothing and leaves the history as it was. A history read that can
	// publish a new plan runs the same check as a dry run, without the lock,
	// and the plan records the result as its driftAdvice for the reviewer,
	// as status.latestDriftAdvice does. The advice authorizes nothing.
	//
	// Unset checks nothing, which is how every resource without it runs.
	// +optional
	DriftCheck *MigrationDriftCheck `json:"driftCheck,omitempty"`
}

// MigrationDriftAdviceRecord is the drift check one history read ran for the
// reviewer, and the plan it is about.
type MigrationDriftAdviceRecord struct {
	// CheckedAt is when the read recorded the history the check is about, the
	// same instant as that history's observedAt. Compared with a plan's
	// createdAt, it says whether this check is newer than the plan's own
	// advice.
	CheckedAt metav1.Time `json:"checkedAt"`

	// PlanName names the PtahMigrationPlan in this namespace that the read
	// published or found.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	PlanName string `json:"planName"`

	// Advice is what the check found, in the terms of a plan's driftAdvice.
	Advice MigrationDriftAdvice `json:"advice"`
}

// MigrationDriftCheck names the database Ptah replays the applied history into.
type MigrationDriftCheck struct {
	// Shadow names where the URL of an empty database of the target's engine
	// comes from: a Secret key or a SecretProviderClass object in this
	// namespace. Ptah replays the applied migrations into it, compares the
	// result with the target, and empties it again. It refuses a shadow that
	// holds anything, and one that is the target under another name. Only the
	// executor Pod reads the URL, the way it reads the target's.
	//
	// Give each resource its own shadow: two checks that share one at the same
	// time find each other's tables in it. Every Apply checks, and so does
	// every history read that can publish a new plan, so two resources that
	// share a shadow can each make the other's check refuse, or report a
	// reviewer's check as not done. A class shadow names a class other than
	// the target's, since each URL is its own volume and one Pod would mount
	// the class twice.
	Shadow DatabaseTargetRef `json:"shadow"`

	// Exclude names schema objects the comparison leaves out on both sides,
	// as `ptah schema diff --exclude` selects them: tables a PtahSchema or
	// another tool keeps in the same database, for example. Each entry
	// reaches Ptah as one --drift-exclude, and Ptah judges the selector
	// grammar when the check runs, refusing a selector it cannot honor. The
	// API holds each entry to the bounds a PtahSchema's exclude has: not
	// empty, no whitespace at either end, which Ptah would trim, and no
	// control character.
	//
	// The list is part of the policy a plan binds, so changing it publishes
	// a new plan; its order is not. Unset leaves nothing out.
	// +optional
	// +listType=set
	// +kubebuilder:validation:MaxItems=128
	// +kubebuilder:validation:items:MinLength=1
	// +kubebuilder:validation:items:MaxLength=256
	// +kubebuilder:validation:items:Pattern=`^[^\p{Z}\x00-\x20\x7f\x{0085}](?:[^\x00-\x1f\x7f]*[^\p{Z}\x00-\x20\x7f\x{0085}])?$`
	Exclude []string `json:"exclude,omitempty"`
}

// PtahMigrationSpec declares a database, a migration artifact, and the terms
// under which its pending migrations may run.
//
// It is deliberately not a mode of PtahSchema. A schema resource reconciles a
// desired structure; this one executes a prepared sequence and matches a
// history. The two have different state models, and a single resource carrying
// both would have fields that mean nothing in one of them.
// +kubebuilder:validation:XValidation:rule="!has(self.execution) || !has(self.execution.connectTimeout) || !has(self.execution.activeDeadlineSeconds) || duration(self.execution.connectTimeout).getMilliseconds() <= self.execution.activeDeadlineSeconds * 1000",message="execution.connectTimeout must not exceed execution.activeDeadlineSeconds"
// +kubebuilder:validation:XValidation:rule="!has(self.policy) || !has(self.policy.lockTimeout) || !has(self.execution) || !has(self.execution.activeDeadlineSeconds) || duration(self.policy.lockTimeout).getMilliseconds() <= self.execution.activeDeadlineSeconds * 1000",message="policy.lockTimeout must not exceed execution.activeDeadlineSeconds"
// +kubebuilder:validation:XValidation:rule="!has(self.target.urlFrom) || (self.target.urlFrom.name.size() > 0 && self.target.urlFrom.key.size() > 0 && (!has(self.target.urlFrom.optional) || !self.target.urlFrom.optional))",message="target.urlFrom must name a required Secret key"
// +kubebuilder:validation:XValidation:rule="!has(self.policy) || !has(self.policy.driftCheck) || !has(self.policy.driftCheck.shadow.urlFrom) || (self.policy.driftCheck.shadow.urlFrom.name.size() > 0 && self.policy.driftCheck.shadow.urlFrom.key.size() > 0 && (!has(self.policy.driftCheck.shadow.urlFrom.optional) || !self.policy.driftCheck.shadow.urlFrom.optional))",message="policy.driftCheck.shadow.urlFrom must name a required Secret key"
// +kubebuilder:validation:XValidation:rule="!has(self.policy) || !has(self.policy.driftCheck) || !has(self.policy.driftCheck.shadow.urlFrom) || !has(self.target.urlFrom) || self.policy.driftCheck.shadow.urlFrom.name != self.target.urlFrom.name || self.policy.driftCheck.shadow.urlFrom.key != self.target.urlFrom.key",message="policy.driftCheck.shadow.urlFrom must name another Secret key than target.urlFrom"
// +kubebuilder:validation:XValidation:rule="!has(self.policy) || !has(self.policy.driftCheck) || !has(self.policy.driftCheck.shadow.urlFromSecretProviderClass) || !has(self.target.urlFromSecretProviderClass) || self.policy.driftCheck.shadow.urlFromSecretProviderClass.name != self.target.urlFromSecretProviderClass.name",message="policy.driftCheck.shadow.urlFromSecretProviderClass must name another SecretProviderClass than target.urlFromSecretProviderClass"
// +kubebuilder:validation:XValidation:rule="(!has(self.target.urlFromSecretProviderClass) && (!has(self.policy) || !has(self.policy.driftCheck) || !has(self.policy.driftCheck.shadow.urlFromSecretProviderClass))) || (has(self.execution) && has(self.execution.serviceAccountName) && self.execution.serviceAccountName.size() > 0 && self.execution.serviceAccountName != 'default')",message="a URL from a SecretProviderClass needs execution.serviceAccountName to name an account other than default"
// +kubebuilder:validation:XValidation:rule="!has(self.artifact.verificationPolicyFrom) || (self.artifact.verificationPolicyFrom.name.size() > 0 && self.artifact.verificationPolicyFrom.key.size() > 0 && (!has(self.artifact.verificationPolicyFrom.optional) || !self.artifact.verificationPolicyFrom.optional))",message="artifact.verificationPolicyFrom must name a required ConfigMap key"
// +kubebuilder:validation:XValidation:rule="!has(self.artifact.transport) || !has(self.artifact.transport.caFrom) || (self.artifact.transport.caFrom.name.size() > 0 && self.artifact.transport.caFrom.key.size() > 0 && (!has(self.artifact.transport.caFrom.optional) || !self.artifact.transport.caFrom.optional))",message="artifact.transport.caFrom must name a required ConfigMap key"
// +kubebuilder:validation:XValidation:rule="!has(self.artifact.https) || self.artifact.https.format != 'File'",message="artifact.https.format is TarGzip or Zip: a migration directory comes in an archive"
// +kubebuilder:validation:XValidation:rule="!has(self.artifact.s3) || self.artifact.s3.format != 'File'",message="artifact.s3.format is TarGzip or Zip: a migration directory comes in an archive"
type PtahMigrationSpec struct {
	// Target is the database this sequence runs against, named through a Secret
	// or a SecretProviderClass the manager never reads.
	Target DatabaseTargetSpec `json:"target"`

	// Artifact is the migration directory this history is matched against:
	// an OCI artifact, a ConfigMap, a Git repository, an HTTPS archive or an
	// S3 object. It reuses the schema path's source contract: fetching it
	// never hands a registry, Git, HTTPS or S3 credential to the process that
	// runs SQL.
	Artifact SourceSpec `json:"artifact"`

	// Policy decides what may run without a person: the apply mode, the
	// approval requirement, and the locks a run takes.
	// +kubebuilder:default={}
	Policy MigrationPolicy `json:"policy,omitempty"`

	// Interval is the cadence for resolving a mutable tag and re-reading the
	// history.
	// +kubebuilder:default="10m"
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('10s') && duration(self) <= duration('24h')",message="interval must be between 10s and 24h"
	Interval metav1.Duration `json:"interval,omitempty"`

	// Execution shapes the Job a run happens in: its deadlines, its resources
	// and the scheduling it inherits.
	// +kubebuilder:default={}
	Execution ExecutionSpec `json:"execution,omitempty"`

	// Suspend prevents new Jobs. A Job already applying is observed to a
	// terminal result: a migration that is running is never abandoned, because
	// the database would be left in a state nothing recorded.
	// +kubebuilder:default=false
	Suspend bool `json:"suspend,omitempty"`
}

// MigrationHistoryStatus is what the database's own revision table said when
// the controller last read it.
//
// It is a summary of evidence, not a decision: the counts and flags let a
// reader see why the controller is planning, blocked, or idle without reading
// the database itself.
type MigrationHistoryStatus struct {
	// ObservedAt is when the history was read.
	ObservedAt metav1.Time `json:"observedAt"`

	// ContractVersion is the version of Ptah's status document this summary was
	// read from. A version the controller does not know is refused before the
	// database is touched rather than read as if it meant the same thing.
	// +kubebuilder:validation:Minimum=1
	ContractVersion int32 `json:"contractVersion"`

	// CurrentVersion is the highest version the revision table records.
	// +kubebuilder:validation:Minimum=0
	CurrentVersion int64 `json:"currentVersion"`

	// CheckpointVersion is the checkpoint covering the versions below it, and
	// zero where none applies. It stays set after the bootstrap has run: the
	// coverage is what keeps those versions applied rather than pending.
	// +kubebuilder:validation:Minimum=0
	CheckpointVersion int64 `json:"checkpointVersion,omitempty"`

	// AppliedCount and PendingCount describe the artifact against this history.
	// +kubebuilder:validation:Minimum=0
	AppliedCount int32 `json:"appliedCount"`
	// PendingCount is how many the artifact still has to apply, as Ptah selects
	// them rather than as a subtraction of the two counts.
	// +kubebuilder:validation:Minimum=0
	PendingCount int32 `json:"pendingCount"`

	// Fingerprint is this exact reading of the revision table. A plan names it
	// as its premise, and a history that moved between planning and execution
	// invalidates the plan rather than being applied to.
	// +kubebuilder:validation:Pattern=`^sha256:[0-9a-f]{64}$`
	Fingerprint string `json:"fingerprint"`

	// TargetIdentityDigest is the credential-free identity of the database this
	// history was read from, as the executor derived it. A plan that was made
	// against one database is never executed against another.
	// +kubebuilder:validation:Pattern=`^sha256:[0-9a-f]{64}$`
	TargetIdentityDigest string `json:"targetIdentityDigest"`

	// ShadowIdentityDigest is the credential-free identity of the shadow
	// database policy.driftCheck named when this history was read, as the
	// executor derived it. It is empty when the policy asks for no check. A
	// plan binds it, so an approval does not carry over to another shadow.
	// +optional
	// +kubebuilder:validation:Pattern=`^sha256:[0-9a-f]{64}$`
	ShadowIdentityDigest string `json:"shadowIdentityDigest,omitempty"`

	// Dirty reports a revision row a failed or interrupted run left behind.
	// Nothing applies while one exists.
	Dirty bool `json:"dirty,omitempty"`

	// PendingRepeatableCount is how many repeatable migrations the next run
	// would execute after the pending versioned ones: R__<identity>.sql files
	// the database has no record of, and files whose content changed since
	// they last applied.
	// +optional
	// +kubebuilder:validation:Minimum=0
	PendingRepeatableCount int32 `json:"pendingRepeatableCount,omitempty"`

	// UnfinishedRepeatables names the repeatable migrations whose last attempt
	// failed or recorded no outcome. Ptah runs nothing while one exists, and
	// the operator never removes the record: whether the attempt left part of
	// its work behind is a question for a person with the database in front of
	// them.
	// +optional
	// +listType=set
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:items:MaxLength=255
	UnfinishedRepeatables []string `json:"unfinishedRepeatables,omitempty"`

	// OrphanedRepeatables names the repeatable migrations the database records
	// as applied and no file of the artifact carries any more. Ptah leaves such
	// a record alone and so does the operator: it plans and runs nothing for
	// it, and the migration converges as it would without the record. A
	// Warning Event names each identity the first time a read lists it. A file
	// that carries the identity again is held to the content the record holds.
	// A database ahead of its artifact lists none, since the artifact is older
	// rather than the file gone.
	// +optional
	// +listType=set
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:items:MaxLength=255
	OrphanedRepeatables []string `json:"orphanedRepeatables,omitempty"`

	// ModifiedVersions names applied migrations whose files no longer account
	// for them. It is the refusal a versioned workflow exists to make, so the
	// versions are published rather than summarized.
	// +listType=set
	// +kubebuilder:validation:MaxItems=64
	ModifiedVersions []int64 `json:"modifiedVersions,omitempty"`

	// OutOfOrderVersions names migrations the artifact carries below a version
	// the database has already applied. Linear execution refuses them, so the
	// versions are published rather than counted: what a person decides here
	// depends on which migration arrived late.
	// +listType=set
	// +kubebuilder:validation:MaxItems=64
	OutOfOrderVersions []int64 `json:"outOfOrderVersions,omitempty"`

	// Revisions are the newest rows of the revision table, newest first: which
	// migration each records, the checksum it recorded, when it was written
	// and how long the migration ran. At most MaxMigrationRevisions are kept,
	// so a list that long may leave older rows out. No SQL and no error text
	// is read into them.
	// +optional
	// +listType=map
	// +listMapKey=version
	// +kubebuilder:validation:MaxItems=64
	Revisions []MigrationRevisionStatus `json:"revisions,omitempty"`
}

// MaxMigrationRevisions bounds status.history.revisions.
const MaxMigrationRevisions = 64

// MigrationRevisionState is Ptah's verdict on one revision row.
// +kubebuilder:validation:Enum=applied;modified;dirty
type MigrationRevisionState string

const (
	// MigrationRevisionApplied is a row whose file still accounts for it.
	MigrationRevisionApplied MigrationRevisionState = "applied"
	// MigrationRevisionModified is a row whose file no longer accounts for it.
	MigrationRevisionModified MigrationRevisionState = "modified"
	// MigrationRevisionDirty is the row a failed or interrupted run left.
	MigrationRevisionDirty MigrationRevisionState = "dirty"
)

// MigrationRevisionStatus is one row of the revision table, as the history
// read found it.
type MigrationRevisionStatus struct {
	// Version is the migration the row records.
	// +kubebuilder:validation:Minimum=1
	Version int64 `json:"version"`

	// Description is the migration's own, from its file name.
	// +optional
	// +kubebuilder:validation:MaxLength=255
	Description string `json:"description,omitempty"`

	// Checksum is what the row recorded when the migration ran. A dirty row
	// records none.
	// +optional
	// +kubebuilder:validation:MaxLength=128
	Checksum string `json:"checksum,omitempty"`

	// State is applied, modified when the file no longer accounts for the
	// row, or dirty when a run left it unfinished.
	State MigrationRevisionState `json:"state"`

	// AppliedAt is when the row was written.
	// +optional
	AppliedAt *metav1.Time `json:"appliedAt,omitempty"`

	// ExecutionMillis is how long the migration ran, in whole milliseconds.
	// A revision table too old to record a duration leaves it absent rather
	// than zero.
	// +optional
	// +kubebuilder:validation:Minimum=0
	ExecutionMillis *int64 `json:"executionMillis,omitempty"`
}

// MigrationRunStatus is the evidence of the last execution, as the database
// accounted for it.
type MigrationRunStatus struct {
	// Outcome is the verdict Ptah read from the revision table.
	Outcome MigrationRunOutcome `json:"outcome"`

	// JobName and JobUID identify the execution this evidence came from. The
	// UID is what makes a replacement Job with the same name a different run.
	JobName string `json:"jobName,omitempty"`
	// JobUID is that Job's UID.
	JobUID types.UID `json:"jobUID,omitempty"`

	// OperationID is the Apply claim that ran. It is what makes two executions
	// of a byte-identical plan two runs. A run a release without this field
	// recorded has none, and neither that nor anything else below is guessed
	// for it.
	// +kubebuilder:validation:Pattern=`^sha256:[0-9a-f]{64}$`
	// +optional
	OperationID string `json:"operationID,omitempty"`

	// PlanRef is the immutable plan the run carried out. The plan store reuses a
	// byte-identical plan, so it says what was planned and not which execution
	// this was: OperationID does. It pins the plan, as the pruning guide lists: it
	// outlives a plan somebody deleted, or a prune with a list of pins from before
	// this field, and then names bytes nothing holds, which a retention audit
	// reports as a missing plan.
	// +optional
	PlanRef *ImmutableObjectReference `json:"planRef,omitempty"`
	// PlanFingerprint is that plan's spec.fingerprint when the claim was written,
	// which binds the sequence, the history it was computed against, the source,
	// the policy, the target and the execution binding. It is absent for a claim
	// a release without the field wrote.
	// +kubebuilder:validation:MaxLength=128
	// +optional
	PlanFingerprint string `json:"planFingerprint,omitempty"`

	// Authorization is what allowed the run: a person's approval, or the
	// resource's own policy.
	// +optional
	Authorization *MigrationRunAuthorizationStatus `json:"authorization,omitempty"`

	// ArtifactDigest is the OCI artifact the run read its files from.
	// +optional
	ArtifactDigest string `json:"artifactDigest,omitempty"`
	// Source is the source the run read its files from, for a ConfigMap, a Git
	// commit, an HTTPS download or an S3 object.
	// +optional
	Source *PlanSourceBinding `json:"source,omitempty"`
	// TargetIdentityDigest is the credential-free identity of the database the
	// run's result named. That is the database it opened, unless it refused before
	// its child started because its Secret had moved: then it is the one the Secret
	// held, which the run did not touch. A run that left no result names none, since
	// it may have run nowhere, or against whatever its Secret held by then.
	// +kubebuilder:validation:Pattern=`^sha256:[0-9a-f]{64}$`
	// +optional
	TargetIdentityDigest string `json:"targetIdentityDigest,omitempty"`
	// ExecutionBindingID is the execution epoch the claim was authorized under.
	// +kubebuilder:validation:Pattern=`^v1-[0-9a-f]{32}$`
	// +optional
	ExecutionBindingID string `json:"executionBindingID,omitempty"`

	// Verification is the first reading of this run's database after the run
	// ended. What a run claims and what the revision table holds are two
	// statements, and this records the second. It is absent until that reading,
	// for a run that named no database, since no reading can then be said to be of
	// it, and for a run a release without this field recorded.
	// +optional
	Verification *MigrationRunVerificationStatus `json:"verification,omitempty"`

	// StartedAt is when the run began.
	StartedAt metav1.Time `json:"startedAt"`
	// FinishedAt is when its result was read. An unfinished run has none.
	FinishedAt *metav1.Time `json:"finishedAt,omitempty"`

	// AppliedVersions names the selected migrations the history recorded
	// afterwards, so a migration the history already held is not reported as
	// this run's work.
	// +listType=set
	// +kubebuilder:validation:MaxItems=256
	AppliedVersions []int64 `json:"appliedVersions,omitempty"`

	// AppliedRepeatables names the selected repeatable migrations whose record
	// says the planned content applied, in the order they ran. It is absent for
	// a run that selected none, and for one a release without this field
	// recorded.
	// +optional
	// +listType=set
	// +kubebuilder:validation:MaxItems=256
	// +kubebuilder:validation:items:MaxLength=255
	// +kubebuilder:validation:items:Pattern=`^[A-Za-z0-9_-]+$`
	AppliedRepeatables []string `json:"appliedRepeatables,omitempty"`

	// DispatchedBy is the manager that built and dispatched the run's Job,
	// read from the Job's Pod template when the run was harvested. The plan
	// the run carried out names the manager that published it, which a later
	// release sharing the execution binding need not be. It is absent when
	// the run was settled without its Job.
	// +optional
	DispatchedBy *ManagerRecord `json:"dispatchedBy,omitempty"`

	// Message is a safe explanation. It never carries database rows, and never
	// carries the SQL a migration ran.
	// +kubebuilder:validation:MaxLength=1024
	Message string `json:"message,omitempty"`

	// Failure is where a failed or partial run stopped, when a statement
	// reached the database and failed there. It is what Message says in words,
	// for a reader that should not depend on their wording.
	// +optional
	Failure *MigrationRunFailureStatus `json:"failure,omitempty"`

	// MigrationLog is what the run's writes to the database's own record of
	// migrations came to, when the run reported it. It is absent for a run
	// that left no readable report, for one that stopped before it selected
	// anything, and for one a release without this field recorded: none of
	// them says whether the record is complete.
	// +optional
	MigrationLog *MigrationLogStatus `json:"migrationLog,omitempty"`

	// UnmatchedDriftExclude names the policy.driftCheck.exclude selectors
	// that matched no object in the run's drift check, in the order Ptah
	// listed them; Ptah splits a comma-separated value into its parts and
	// lists each part. A selector that matches nothing leaves nothing out of
	// the comparison. A selector the spec no longer holds is left out, and
	// the list never changes the run's outcome. At most 128 selectors.
	// Absent for a run that ran no check, and when every selector matched
	// something.
	// +optional
	// +listType=set
	// +kubebuilder:validation:MaxItems=128
	// +kubebuilder:validation:items:MinLength=1
	// +kubebuilder:validation:items:MaxLength=256
	// +kubebuilder:validation:items:Pattern=`^[^\p{Z}\x00-\x20\x7f\x{0085}](?:[^\x00-\x1f\x7f]*[^\p{Z}\x00-\x20\x7f\x{0085}])?$`
	UnmatchedDriftExclude []string `json:"unmatchedDriftExclude,omitempty"`
}

// MigrationRunAuthorizationKind says what allowed a run.
// +kubebuilder:validation:Enum=Approval;Policy
type MigrationRunAuthorizationKind string

const (
	// MigrationRunAuthorizedByApproval is a run a person's approval allowed.
	MigrationRunAuthorizedByApproval MigrationRunAuthorizationKind = "Approval"
	// MigrationRunAuthorizedByPolicy is a run spec.policy.apply Always allowed,
	// with nobody's decision in it.
	MigrationRunAuthorizedByPolicy MigrationRunAuthorizationKind = "Policy"
)

// MigrationRunAuthorizationStatus is what allowed a run. An approval's name and
// UID are always known. The identity and time admission stamped on it are absent
// for a claim a release without those fields wrote: they stay unknown, since
// reading them back from an approval that holds the name today would be a guess.
// +kubebuilder:validation:XValidation:rule="self.kind == 'Approval' ? has(self.approvalRef) : !has(self.approvalRef) && !has(self.approver) && !has(self.approvedAt)",message="an approval authorization names its approval, and a policy authorization names no decision"
type MigrationRunAuthorizationStatus struct {
	// Kind is Approval or Policy.
	Kind MigrationRunAuthorizationKind `json:"kind"`
	// ApprovalRef is the approval the run consumed.
	// +optional
	ApprovalRef *ImmutableObjectReference `json:"approvalRef,omitempty"`
	// Approver is the identity admission stamped on it.
	// +optional
	Approver *ApprovalIdentity `json:"approver,omitempty"`
	// ApprovedAt is when admission stamped it.
	// +optional
	ApprovedAt *metav1.Time `json:"approvedAt,omitempty"`
}

// MigrationRunVerificationResult is what the reading after a run found.
// +kubebuilder:validation:Enum=InSync;Pending;Blocked
type MigrationRunVerificationResult string

const (
	// MigrationRunVerifiedInSync is a database with every migration the artifact
	// carries.
	MigrationRunVerifiedInSync MigrationRunVerificationResult = "InSync"
	// MigrationRunVerifiedPending is a database the artifact has more to apply
	// to, as when a source moved on while the run ran.
	MigrationRunVerifiedPending MigrationRunVerificationResult = "Pending"
	// MigrationRunVerifiedBlocked is a history nothing may run against.
	MigrationRunVerifiedBlocked MigrationRunVerificationResult = "Blocked"
)

// MigrationRunVerificationStatus is the first reading of a run's database after
// the run ended.
type MigrationRunVerificationStatus struct {
	// ObservedAt is when the history was read.
	ObservedAt metav1.Time `json:"observedAt"`
	// HistoryFingerprint is that reading of the revision table.
	// +kubebuilder:validation:Pattern=`^sha256:[0-9a-f]{64}$`
	HistoryFingerprint string `json:"historyFingerprint"`
	// CurrentVersion is the highest version that reading recorded.
	// +kubebuilder:validation:Minimum=0
	CurrentVersion int64 `json:"currentVersion"`
	// Result is what the reading found.
	Result MigrationRunVerificationResult `json:"result"`
}

// MigrationRunFailureStatus is the statement a run stopped at and the code the
// database answered with. Like the run report it comes from, it carries no
// text: the database's message can name a row.
type MigrationRunFailureStatus struct {
	// Version is the migration the run stopped in.
	// +kubebuilder:validation:Minimum=0
	Version int64 `json:"version"`
	// Statement is the position of the failed statement in that migration,
	// counting from one.
	// +kubebuilder:validation:Minimum=1
	Statement int32 `json:"statement"`
	// Statements is how many statements that migration has.
	// +kubebuilder:validation:Minimum=1
	Statements int32 `json:"statements"`
	// SQLState is the SQLSTATE the database answered with, empty when it gave
	// none.
	// +kubebuilder:validation:Pattern=`^[0-9A-Z]{5}$`
	// +optional
	SQLState string `json:"sqlState,omitempty"`
	// ErrorNumber is MySQL's own error number, zero on every other protocol.
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=65535
	// +optional
	ErrorNumber int32 `json:"errorNumber,omitempty"`
}

// MigrationLogStatus is what a run's writes to schema_migrations_log came to:
// the table Ptah keeps beside the revision table, with an entry before each
// migration a run starts and one after it applied or failed, naming the
// actor, the approver for a run a person approved. It is the record of the run
// that stays with the database after the cluster is gone.
//
// The database can refuse an entry and keep the migration, as MySQL refuses a
// value longer than the table's column holds. The run carries on, so its
// outcome, which Ptah reads from the revision table, is unchanged, and nothing
// writes the entry later. This says how many entries the record lacks and
// why, with the code the database answered and none of its message, which can
// quote the value it refused.
// +kubebuilder:validation:XValidation:rule="has(self.losses) ? size(self.losses) == (self.lost < 16 ? self.lost : 16) : self.lost == 0",message="losses lists the first lost entries, up to 16, and lost counts them all"
type MigrationLogStatus struct {
	// Written is how many of the run's entries the database accepted.
	// +kubebuilder:validation:Minimum=0
	Written int32 `json:"written"`
	// Lost is how many it refused. The record of the run is incomplete when
	// it is not zero.
	// +kubebuilder:validation:Minimum=0
	Lost int32 `json:"lost"`
	// Losses are the first sixteen entries the database refused, in the order
	// the run tried them.
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=16
	// +optional
	Losses []MigrationLogLossStatus `json:"losses,omitempty"`
}

// MigrationLogEntryState is what a migration log entry records.
// +kubebuilder:validation:Enum=Started;Applied;Failed
type MigrationLogEntryState string

const (
	// MigrationLogEntryStarted is the entry written before a migration runs.
	MigrationLogEntryStarted MigrationLogEntryState = "Started"
	// MigrationLogEntryApplied is the entry written after it applied.
	MigrationLogEntryApplied MigrationLogEntryState = "Applied"
	// MigrationLogEntryFailed is the entry written after it failed.
	MigrationLogEntryFailed MigrationLogEntryState = "Failed"
)

// MigrationLogLossStatus is one entry the database refused.
// +kubebuilder:validation:XValidation:rule="has(self.version) != has(self.repeatable)",message="a lost entry names a version or a repeatable migration, and not both"
type MigrationLogLossStatus struct {
	// Version is the versioned migration the entry is about, and absent for
	// an entry about a repeatable migration.
	// +kubebuilder:validation:Minimum=1
	// +optional
	Version int64 `json:"version,omitempty"`
	// Repeatable is the repeatable migration the entry is about, and absent
	// for an entry about a version.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=255
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9_-]+$`
	// +optional
	Repeatable string `json:"repeatable,omitempty"`
	// State is what the entry would have recorded.
	State MigrationLogEntryState `json:"state"`
	// SQLState is the SQLSTATE the database answered with, empty when it gave
	// none.
	// +kubebuilder:validation:Pattern=`^[0-9A-Z]{5}$`
	// +optional
	SQLState string `json:"sqlState,omitempty"`
	// ErrorNumber is MySQL's own error number, such as 1406 for a value too
	// long for its column, and zero on every other protocol.
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=65535
	// +optional
	ErrorNumber int32 `json:"errorNumber,omitempty"`
}

// UnresolvedMigrationRunStatus is the execution whose effect on the database
// nobody has established, and the evidence a person needs to go and establish
// it.
//
// It exists because a condition cannot hold this. A condition says why the
// resource is refused right now, and every later refusal -- a realm a second
// resource claimed, a dirty revision, an applied migration whose file moved --
// legitimately writes its own reason over it. Whether a mutation that may have
// run was ever accounted for is a different question, and no refusal answers
// it, so it is recorded rather than inferred.
type UnresolvedMigrationRunStatus struct {
	// An Enum marker here would not narrow anything: the one on
	// MigrationRunOutcome wins, and the generated schema keeps all five
	// values. The two this field carries are enforced by the controller that
	// writes it.

	// Outcome is what the run's own evidence said, and is always Partial or
	// Unknown: Partial committed some of a migration's statements and not the
	// rest, and Unknown could not be read at all. No other outcome leaves the
	// database in a state nobody can name, so no other outcome is recorded
	// here.
	Outcome MigrationRunOutcome `json:"outcome"`

	// OperationID is the Apply claim that ran, so this record names one attempt
	// rather than the resource in general.
	// +kubebuilder:validation:Pattern=`^sha256:[0-9a-f]{64}$`
	OperationID string `json:"operationID"`

	// JobName and JobUID identify the execution. The UID is what makes a
	// replacement Job with the same name a different run.
	// +kubebuilder:validation:MaxLength=253
	JobName string `json:"jobName,omitempty"`
	// JobUID is that Job's UID.
	JobUID types.UID `json:"jobUID,omitempty"`

	// PlanRef names the plan the run was carrying out, which is the work that
	// may have reached the database.
	PlanRef ImmutableObjectReference `json:"planRef"`

	// TargetIdentityDigest is the credential-free identity of the database this
	// run's result named. Where no result frame was read at all -- which is most
	// of the ways a run becomes unresolved -- it is the database its plan was
	// computed against instead. That is the only database the run can have
	// changed: the runner refuses an Apply whose URL names another target before
	// Ptah starts, so a result that names another one reports a run that
	// changed nothing.
	//
	// The reading that settles this record has to be of that database: a
	// history read somewhere else says nothing about what this run did.
	// +kubebuilder:validation:Pattern=`^sha256:[0-9a-f]{64}$`
	TargetIdentityDigest string `json:"targetIdentityDigest,omitempty"`

	// DispatchedBy is the manager that built and dispatched the run's Job, as
	// status.lastRun recorded it. It is absent when the run was settled
	// without its Job.
	// +optional
	DispatchedBy *ManagerRecord `json:"dispatchedBy,omitempty"`

	// RecordedAt is when the controller wrote this record.
	RecordedAt metav1.Time `json:"recordedAt"`
}

// UnresolvedRunAnnotation holds a copy of status.unresolvedRun, encoded as
// JSON, on the PtahMigration's own metadata.
//
// A restore that drops status -- Velero's default -- keeps annotations, and
// the record is what refuses to replay a migration that may already have run.
// The manager writes the copy before the status field and removes it after,
// and restores the status field from it when status comes back without it.
// Only the manager's ServiceAccount may add, change or remove it once the
// resource exists; the chart's admission policy refuses anyone else.
const UnresolvedRunAnnotation = "operator.ptah.run/unresolved-run"

// MigrationRunResolution is what settled an unresolved run.
// +kubebuilder:validation:Enum=HistoryRead;Acknowledged
type MigrationRunResolution string

const (
	// MigrationRunResolvedByHistoryRead means a read-only reading of the
	// database the run addressed found nothing of the artifact left to apply.
	MigrationRunResolvedByHistoryRead MigrationRunResolution = "HistoryRead"
	// MigrationRunResolvedByAcknowledgment means a person created a
	// PtahMigrationRunAcknowledgment naming the run.
	MigrationRunResolvedByAcknowledgment MigrationRunResolution = "Acknowledged"
)

// ResolvedMigrationRunStatus is how an unresolved run was settled.
//
// It is also what lets the manager tell a copy of the record left behind by
// an interrupted removal from a record a restore brought back: the first names
// a run this field says was settled, and the second names one status knows
// nothing about.
// +kubebuilder:validation:XValidation:rule="self.resolution == 'Acknowledged' ? has(self.acknowledgmentRef) && has(self.acknowledgedBy) : !has(self.acknowledgmentRef) && !has(self.acknowledgedBy)",message="an acknowledged resolution names its acknowledgment and the identity that made it, and a resolution by reading names neither"
type ResolvedMigrationRunStatus struct {
	// OperationID is the Apply attempt the settled record named.
	// +kubebuilder:validation:Pattern=`^sha256:[0-9a-f]{64}$`
	OperationID string `json:"operationID"`
	// Outcome is what that record said.
	Outcome MigrationRunOutcome `json:"outcome"`
	// Resolution is what settled it.
	Resolution MigrationRunResolution `json:"resolution"`
	// AcknowledgmentRef is the PtahMigrationRunAcknowledgment that settled it,
	// when a person did.
	// +optional
	AcknowledgmentRef *ImmutableObjectReference `json:"acknowledgmentRef,omitempty"`
	// AcknowledgedBy is the identity admission stamped on that
	// acknowledgment.
	// +optional
	AcknowledgedBy *ApprovalIdentity `json:"acknowledgedBy,omitempty"`
	// ResolvedAt is when the controller settled it.
	ResolvedAt metav1.Time `json:"resolvedAt"`
}

// PtahMigrationStatus is the controller's account of one migration resource.
type PtahMigrationStatus struct {
	// ObservedGeneration is the spec generation this status describes.
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// Phase is where the resource stands. It is a summary for a reader: the
	// conditions below are what a decision reads.
	Phase MigrationPhase `json:"phase,omitempty"`

	// Conditions are the readable verdicts: whether the artifact resolved and
	// verified, whether the database was reachable, whether a plan is ready,
	// whether an approval is required, and whether the sequence is in sync.
	// +listType=map
	// +listMapKey=type
	// +kubebuilder:validation:MaxItems=16
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// Artifact is the resolved, credential-free artifact binding every later
	// operation of this cycle uses. A tag resolves once; the digest is what
	// travels.
	Artifact *SourceAccessBinding `json:"artifact,omitempty"`

	// ConfigMap is the source ConfigMap status.artifact.snapshot was copied
	// from, for a ConfigMap source: its name, UID and the resourceVersion
	// that was read.
	// +optional
	ConfigMap *ConfigMapSourceRevision `json:"configMap,omitempty"`

	// SourcePolicy is the source policy the last resolution was checked
	// against, when the spec names one.
	// +optional
	SourcePolicy *SourcePolicyBinding `json:"sourcePolicy,omitempty"`

	// ExecutionBinding is what this resource's plans and approvals are bound
	// to: the components that decide what a run means. It is the same contract
	// the schema path publishes, because the question it answers is the same
	// one: a rollout that changed any of them has to invalidate a plan rather
	// than execute it under new semantics. A manager upgrade that changes none
	// of them leaves it, and every plan and approval, as they were.
	ExecutionBinding *ExecutionBindingStatus `json:"executionBinding,omitempty"`

	// ActiveOperation is the claim the controller is currently carrying out,
	// and nil when nothing is in flight.
	ActiveOperation *MigrationOperationStatus `json:"activeOperation,omitempty"`

	// History is the last reading of the database's own revision table.
	History *MigrationHistoryStatus `json:"history,omitempty"`

	// Plan names the immutable plan object the controller published for the
	// current pending sequence, and is cleared once that sequence is gone.
	Plan *ImmutableObjectReference `json:"plan,omitempty"`

	// LatestDriftAdvice is what the drift check found that the latest history
	// read to run one ran for the reviewer, with the plan that read published
	// or found. A plan is immutable, so a read that finds its plan already
	// published leaves that plan's driftAdvice as the read that published it
	// wrote it, and this is where its own check is kept. It authorizes nothing,
	// as the plan's advice authorizes nothing.
	// +optional
	LatestDriftAdvice *MigrationDriftAdviceRecord `json:"latestDriftAdvice,omitempty"`

	// LastRun is the evidence of the most recent execution, kept across later
	// reconciliations so an operator can see what happened without the Job.
	LastRun *MigrationRunStatus `json:"lastRun,omitempty"`

	// UnresolvedRun is the execution nobody could account for, and is absent
	// while there is none. It is written when a run ends Partial or Unknown,
	// and removed only when a read-only reading of the same database finds
	// nothing of this artifact left to apply, or when a
	// PtahMigrationRunAcknowledgment names its operationID. While it is here
	// nothing is planned and nothing runs, whatever the conditions happen to
	// say.
	//
	// The manager keeps a copy in the operator.ptah.run/unresolved-run
	// annotation, written before this field and removed after it, so a
	// restore that drops status restores the record from metadata.
	UnresolvedRun *UnresolvedMigrationRunStatus `json:"unresolvedRun,omitempty"`

	// ResolvedRun is how the most recent unresolved run was settled, and who
	// settled it when a person did. It stays until the next one is settled.
	ResolvedRun *ResolvedMigrationRunStatus `json:"resolvedRun,omitempty"`

	// Journal is the bounded record of this migration's significant lifecycle
	// events.
	// +optional
	Journal *LifecycleJournal `json:"journal,omitempty"`

	// PendingLockRelease is a database-realm Lease this resource still owes
	// back, kept whole so the release survives the process that owed it. The
	// release is written here in the same status patch that clears the claim
	// holding the Lease, and removed only once a release has succeeded, so a
	// manager that stops in between hands the realm back on its next pass
	// instead of leaving every other claimant to wait out the full lease.
	//
	// It is never written for a run that may still be executing. A Lease under
	// a live executor is the one thing the Lease exists to prevent, and such a
	// Lease is left to expire rather than recorded as owed.
	PendingLockRelease *TargetLockReleaseStatus `json:"pendingLockRelease,omitempty"`

	// NextReconciliationTime is when the controller intends to look again.
	NextReconciliationTime *metav1.Time `json:"nextReconciliationTime,omitempty"`

	// BlockedSince is when the migration stopped at Blocked for something a
	// person has to change. The read the controller repeats at its interval
	// moves the phase out of Blocked while it runs. This stays through that
	// read, through a failed read waiting for its retry, through a spec edit
	// and the pass it starts, and through a manager restart or a leader change,
	// as long as each pass ends at Blocked again, whatever reason it names. A
	// pass that ends anywhere else clears it, including the history read that
	// finds nothing blocking and writes Planning: an Apply that follows carries
	// none, and a block it ends in is dated from that block.
	// ptah_operator_blocked_seconds reports its age.
	// +optional
	BlockedSince *metav1.Time `json:"blockedSince,omitempty"`

	// LastReadRequest is the last value of the operator.ptah.run/read-requested-at
	// annotation the controller answered, so an answered request is not
	// answered again. A value longer than MaxReadRequestLength is recorded as
	// its SHA-256 digest, and a value that is not an RFC 3339 instant is
	// recorded with a Warning Event and starts nothing.
	// +optional
	// +kubebuilder:validation:MaxLength=71
	LastReadRequest string `json:"lastReadRequest,omitempty"`
}

// Condition types a PtahMigration publishes.
const (
	// ConditionMigrationReady reports that the history matches the artifact and
	// nothing is pending.
	ConditionMigrationReady = "Ready"
	// ConditionMigrationProgressing reports work in flight.
	ConditionMigrationProgressing = "Progressing"
	// ConditionMigrationBlocked reports what stopped the resource: a history
	// this artifact cannot continue, which the controller never resolves by
	// writing to the database, a run nobody accounted for, an unsupported engine,
	// a realm that does not admit it, or an artifact its verification policy
	// refused. The reason says which.
	ConditionMigrationBlocked = "Blocked"
	// ConditionMigrationApprovalRequired reports a plan waiting for the exact
	// approval its policy requires.
	ConditionMigrationApprovalRequired = "ApprovalRequired"
	// ConditionMigrationDatabaseReachable reports whether the target answered
	// the last operation that opened it, and why it did not.
	ConditionMigrationDatabaseReachable = "DatabaseReachable"
	// ConditionMigrationRunLogged reports whether the database accepted every
	// entry the last run that reported on schema_migrations_log wrote there.
	// It stays as it is until the next run that reports, so a run that left no
	// report does not clear a record another run left incomplete.
	ConditionMigrationRunLogged = "RunLogged"
)

// +kubebuilder:validation:XValidation:rule="oldSelf.hasValue() || self.metadata.name.size() <= 63",message="metadata.name must be at most 63 bytes, because it is carried whole in the labels of the Jobs this resource dispatches",optionalOldSelf=true
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=ptahm
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Current",type=integer,JSONPath=`.status.history.currentVersion`
// +kubebuilder:printcolumn:name="Pending",type=integer,JSONPath=`.status.history.pendingCount`
// +kubebuilder:printcolumn:name="Pending Repeatable",type=integer,JSONPath=`.status.history.pendingRepeatableCount`,priority=1
// +kubebuilder:printcolumn:name="Outcome",type=string,JSONPath=`.status.lastRun.outcome`
// +kubebuilder:printcolumn:name="Digest",type=string,JSONPath=`.status.artifact.digest`,priority=1
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
type PtahMigration struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   PtahMigrationSpec   `json:"spec"`
	Status PtahMigrationStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
type PtahMigrationList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []PtahMigration `json:"items"`
}

// Condition reasons a PtahMigration publishes in addition to the shared ones.
const (
	// ReasonHistoryMatched means the artifact and the revision table agree and
	// nothing is pending.
	ReasonHistoryMatched ConditionReason = "HistoryMatched"
	// ReasonMigrationsPending means the artifact has migrations the database
	// does not.
	ReasonMigrationsPending ConditionReason = "MigrationsPending"
	// ReasonHistoryDirty means a failed or interrupted run left a revision row
	// behind. Nothing applies while one exists, and the controller never
	// removes it: what a half-applied migration did is a question for a person
	// with the database in front of them.
	ReasonHistoryDirty ConditionReason = "HistoryDirty"
	// ReasonHistoryModified means an applied migration's file no longer
	// accounts for it. This is the refusal a versioned workflow exists to make.
	ReasonHistoryModified ConditionReason = "HistoryModified"
	// ReasonHistoryOutOfOrder means the artifact carries a migration below a
	// version the database has already applied. Linear execution refuses the
	// whole run, so the operator refuses before it publishes a plan nobody
	// could execute.
	ReasonHistoryOutOfOrder ConditionReason = "HistoryOutOfOrder"
	// ReasonHistoryAhead means the database records a migration this artifact
	// does not carry. Nothing about it is repairable from here: the operator
	// never rolls a database back to match an older artifact, and which of the
	// two is wrong is not a question a controller can answer.
	ReasonHistoryAhead ConditionReason = "HistoryAhead"
	// ReasonLogWritten means the database accepted every entry the last run
	// that reported on schema_migrations_log wrote there.
	ReasonLogWritten ConditionReason = "LogWritten"
	// ReasonLogEntriesLost means the database refused entries that run wrote
	// to schema_migrations_log, so its record of the run is incomplete. The
	// run's outcome is unchanged: the migrations it applied are applied.
	ReasonLogEntriesLost ConditionReason = "LogEntriesLost"
	// ReasonSchemaDrifted means policy.driftCheck found the target's live
	// schema differing from what its applied history replays to, so the Apply
	// ran nothing. Something changed the schema outside the migrations.
	ReasonSchemaDrifted ConditionReason = "SchemaDrifted"
	// ReasonDriftCheckUnsupported means Ptah could not decide the check: the
	// target's schema cannot be read, the applied history cannot be read or
	// replayed in order, the applied migrations failed when replayed on the
	// shadow, a selector in policy.driftCheck.exclude was refused, or the
	// comparison covers an object it cannot describe. The Apply ran nothing.
	ReasonDriftCheckUnsupported ConditionReason = "DriftCheckUnsupported"
	// ReasonRepeatableMigrationUnfinished means the database's record of a
	// repeatable migration says its last attempt failed or recorded no
	// outcome. Ptah runs nothing while one exists, and the operator never
	// removes the record: an attempt outside a transaction, or one that
	// stopped, may have left part of its work behind. A person reads the
	// database, then removes the record with ptah migrations repair
	// --repeatable, and the next run executes the file again.
	ReasonRepeatableMigrationUnfinished ConditionReason = "RepeatableMigrationUnfinished"
	// ReasonMigrationDirectoryUnreadable means Ptah could not read the
	// artifact's migration directory: a file it cannot load, a migration that
	// lacks its up or down file, since Ptah v0.33.1 a SQL file the directory's
	// format does not read, which Ptah refuses rather than run the files beside
	// it, and since v0.34.0 a second file for one direction of a version.
	// Another read of the same files gives the same answer, so
	// no plan is published and the directory is read again at the interval, or
	// at once when a ConfigMap source changes.
	ReasonMigrationDirectoryUnreadable ConditionReason = "MigrationDirectoryUnreadable"
	// ReasonTargetEngineMismatch means a history read refused the database
	// URL before Ptah ran: it reaches a server of another engine than
	// spec.target.engine names, such as a mysql URL under engine PostgreSQL.
	// A MySQL or MariaDB URL is accepted under engine MySQL. Another read of
	// the same URL gives the same answer, so no plan is published and the
	// target is read again at the interval, or at once after a spec edit.
	ReasonTargetEngineMismatch ConditionReason = "TargetEngineMismatch"
	// ReasonShadowDatabaseUnavailable means the shadow database could not be
	// used. A history read that cannot name it, because its Secret key holds
	// no URL, a URL the runner cannot identify, or the target's server and
	// database, publishes no plan and is read again. An Apply ran nothing: the
	// shadow was unreachable, held something, or was the target under another
	// name.
	ReasonShadowDatabaseUnavailable ConditionReason = "ShadowDatabaseUnavailable"
)

// ConditionMigrationArtifactVerified reports that the resolved artifact
// satisfied its verification policy.
const ConditionMigrationArtifactVerified = "ArtifactVerified"
