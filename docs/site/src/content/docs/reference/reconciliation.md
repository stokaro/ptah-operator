---
title: Reconciliation
description: What each resource family does from one reconciliation to the next, and what its phases and conditions mean.
---

Both families converge a database towards what a resource declares, and they
do it differently enough that the two lifecycles are described side by side
rather than merged. What the operator is put together from is
[Architecture](../architecture/); what enforces each promise, per family, is
[Execution guarantees](../guarantees/).

## Follow one change {#follow-one-schema-change}

The explorer below walks one change from `kubectl apply` to `InSync`, for a
schema or for versioned migrations: who acts at each stage, which objects it
touches, how they relate, and the command that shows it. Choose the family,
then a path to follow the change where it turns. A schema change can meet a
source that is refused, a database that already matches, a plan Ptah refuses,
`apply: Never` or `Always`, a plan replaced before anyone approved it, a
suspend while its Apply runs, or an Apply nobody can account for. A migration
can find nothing pending, meet `apply: Never` or `Always`, a plan replaced
before anyone approved it or a suspend while its run goes on, fail at a
statement, or end a run `Partial` or `Unknown` that a reading or a person's
acknowledgment settles.
Select a stage, or an object, to follow it. Choose **Audit** to read the same
record by evidence source instead: what each source can and cannot establish,
what reads it, and what is left of it after a deletion or the loss of the
cluster. Choose **Object map** to read it by object: who writes each one, what
it holds, what owns it and what it only names, whether it can change, and what
deleting it does. Choose **Composed workflow** to follow a schema and a
migration through one change to one database: expand the schema, backfill the
data with a migration, wait for checks outside the operator, then contract.
Each stage says what the operator ships and what a pipeline around it would
have to add, because nothing in the operator sequences the stages. Choose a
depth to read less of each entry in every view: **Overview** says who acts,
what a step, an object or a source is for, and how you know a step is done;
**Product** adds the state to expect, the commands, the decisions and what a
step does not prove; **Implementation**, the default, adds what Kubernetes, the
operator and the executor do underneath and where each object lives. The
depth stays chosen from view to view and is kept in the address, and the text
version follows it without JavaScript. A related object is a link, so a stage,
a source or an object can be shared or opened in a page of its own. Each move
is an entry in the browser's history: Back returns to the stage, the object and
the depth you came from, and a reload keeps them. Point at an object, or move
the focus to it, for a one-line hint of what it is, or of how it relates to
the object selected; the panel a click or a tap opens says the rest. The
glossary under the explorer defines the words it uses, UID, generation,
fingerprint, claim, realm, proof and `Unknown` among them. The sections after
it are the precise reference the journey is taken from, and
[Audit a database change](../../use/audit/) is the one for the audit view.

<div data-lifecycle-explorer></div>

## From source to verified change {#from-source-to-verified-change}

A change reaches a database along one path, whichever resource carries it. You
declare what you want, the operator plans it and holds it to your policy, a
Ptah executor runs it in a Job, and a later read proves what happened. The
[schema](#the-schema-lifecycle) and [migration](#the-migration-lifecycle)
lifecycles below are the precise reference. To walk the path with commands, use
[First schema](../../start/first-schema/#stage-by-stage) or
[Run versioned migrations](../../use/migrations/#stage-by-stage).

`kubectl` and the [`kubectl ptah` plugin](../../use/read-a-plan/) cover every
stage. [Ptah Console](https://github.com/stokaro/ptah-console) is optional: it
is another interface to the same Kubernetes resources, under the same RBAC and
admission rules, and it runs no database change itself. Running the standalone
Ptah CLI directly against a database is a different path. No plan, approval or
journal entry records it, and the operator finds the result at its next read.

```mermaid
---
config:
  look: classic
  themeVariables:
    fontSize: 14px
  flowchart:
    wrappingWidth: 340
    nodeSpacing: 16
    rankSpacing: 26
---
flowchart TD
  accTitle: The path of a database change, in six numbered stages
  accDescr: The table after this diagram gives each stage and who does what in it. Ptah Console is optional, and no stage needs it.
  subgraph you["You act through either, at any stage"]
    direction LR
    cli(["kubectl, kubectl ptah"])
    console(["Optional: Ptah Console"])
  end
  source["<b>1 Source</b><br/>You: apply the resource, or change its source<br/>Kubernetes: PtahSchema or PtahMigration<br/>Operator: pins a snapshot, commit or digest<br/>Executor: fetches a Git or OCI source"]
  plan["<b>2 Plan</b><br/>You: read the plan and its findings<br/>Kubernetes: an immutable plan<br/>Operator: publishes it<br/>Executor: reads the database or its history"]
  decision["<b>3 Decision</b><br/>You: approve that exact plan, if policy asks<br/>Kubernetes: an approval bound to it<br/>Operator: refuses, waits or proceeds, by policy<br/>Executor: runs nothing"]
  execution["<b>4 Execution</b><br/>You: watch status<br/>Kubernetes: one Job, one Lease<br/>Operator: starts the Job once its gates hold<br/>Executor: runs the plan or the sequence"]
  verification["<b>5 Verification</b><br/>You: read the verdict<br/>Kubernetes: status conditions<br/>Operator: believes this read, not the Job's exit<br/>Executor: reads the database or history again"]
  insync(["In sync, until the next read"])
  history["<b>6 History</b>, at any stage<br/>You: read it; reading changes nothing<br/>Kubernetes: status and Events, all bounded<br/>Operator: keeps the record<br/>Executor: runs nothing"]
  you -->|"the same resources, RBAC and admission"| source
  source --> plan --> decision --> execution --> verification --> insync
  insync -.- history
  classDef optional stroke-dasharray: 5 4
  class console,history optional
```

The same path, with where to read about each stage. The executor is Ptah
itself, run by the operator in a Job.

| Stage | You | Kubernetes resources | Operator | Ptah executor |
| --- | --- | --- | --- | --- |
| [1 Source](../../use/sources/) | `kubectl apply`, or `kubectl ptah set-source` for another OCI artifact | `PtahSchema` or `PtahMigration`, and the source it names | Pins the content: a [ConfigMap snapshot](#a-configmap-source), a [Git commit](#a-git-source), an [HTTPS download](#an-https-source) held to its digest, or an OCI digest its verification policy accepts | Runs a Resolve Job for Git, HTTPS and OCI, and a Verify Job for OCI. A ConfigMap needs neither |
| [2 Plan](../../use/read-a-plan/) | `kubectl ptah plan`, `schema` or `migration` shows the plan's identity, contents and findings | `PtahSchemaPlan` and its chunks, or `PtahMigrationPlan` | Publishes a plan bound to what was read | Observes the database and plans, or reads the revision table |
| [3 Decision](../../use/approvals/) | `kubectl ptah approve`, when the policy asks | `PtahSchemaApproval` or `PtahMigrationApproval`, stamped by admission | Applies `spec.policy`: refuses, waits for an approval of this exact plan, or proceeds | Runs nothing |
| [4 Execution](../../use/operations/#wait) | `kubectl ptah wait`, or `approve --wait`; `schema --details` or `migration --details` shows the operation claimed and its Job | An Apply Job and the database-realm Lease | Creates the Job once every gate holds | Runs the plan or the approved sequence |
| [5 Verification](../../use/operations/#normal-status-progression) | `kubectl ptah schema` or `migration`, and `--details` for the proof a schema still owes | Status conditions | Takes this read as the proof, not the Job's exit | Reads the database or the revision table again |
| [6 History](#the-lifecycle-journal) | `kubectl ptah history`, `kubectl ptah plan --applied`, `kubectl events` | Status, stored plans and approvals, Events | Writes the record in the status writes it already makes | Runs nothing |

History is not a step after verification, and reading it changes nothing.
`status.journal` records when a plan was published, approved and applied and
how each attempt ended. [The lifecycle journal](#the-lifecycle-journal) says how
far back it reaches, and how much sooner Events and finished Jobs go.
[`kubectl ptah history`](../../use/read-a-plan/#history) prints it with every
approval and run acknowledgment that names the resource. A migration
also keeps the newest rows of its revision table in `status.history.revisions`,
and its last run in `status.lastRun`. A schema keeps what its last confirmed
Apply ran in `status.applied`, and `kubectl ptah plan --applied` prints that
plan. None of this is an unlimited audit log, and what a resource holds depends
on the version that wrote it: `coveredSince` says when its journal began, and a
revision table too old to record a duration leaves a row's `executionMillis`
absent.

### Where the path turns {#where-the-path-turns}

```mermaid
---
config:
  look: classic
  themeVariables:
    fontSize: 14px
  flowchart:
    wrappingWidth: 260
    nodeSpacing: 12
    rankSpacing: 10
    padding: 4
    diagramPadding: 6
---
flowchart LR
  accTitle: Where the path of a database change turns
  accDescr: The list after this diagram gives each branch and what follows it.
  before["2 Plan,<br/>3 Decision"]
  execution["4 Execution"]
  verification["5 Verification"]
  reads["1, 2, 5"]
  before --> nochange["<b>No change, nothing pending</b><br/>In sync. No Apply, no approval."]
  before --> refused["<b>Refused</b><br/>Blocked: no Apply. Reads again<br/>at its interval until an input<br/>changes."]
  before --> stale["<b>Plan went stale</b><br/>Back to 2 from a fresh read. An<br/>approval must name the new plan."]
  execution --> unknown["<b>Schema: Apply uncertain</b><br/>Any Apply error counts. On to 5,<br/>a fresh observation. Never<br/>replayed."]
  execution --> failed["<b>Migration: Failed</b><br/>No rollback. A revision row the<br/>run left holds it Blocked until a<br/>person repairs it. A later plan<br/>needs a new approval, if asked."]
  execution --> unresolved["<b>Migration: Partial or Unknown</b><br/>No further Apply until a read with<br/>nothing pending, or a person's<br/>acknowledgment, settles it."]
  verification --> remain["<b>Changes remain</b><br/>Back to 2. A new plan and, if<br/>policy asks, a new approval."]
  reads --> retry["<b>A read fails</b><br/>Changed nothing. Retried after<br/>failureRetryInterval."]
```

The operator rolls nothing back. Each branch has its own recovery, and
[Failure recovery](../../use/operations/#failure-recovery) has the detail.

- **No change, nothing pending.** A no-change plan or a history with nothing
  pending needs no Apply and no approval, and the resource reports `InSync`.
- **Refused.** [`Blocked`](#blocked-is-a-refusal-not-a-fault) does not proceed
  to Apply. It keeps reading at its interval, so a changed input is noticed
  without anybody touching the resource. A migration's history refuses at stage
  2 when it is dirty, modified, out of order or ahead. A migration under
  `apply: Never` rests in `Planning` instead, with `Ready=False`, reason
  `ApplyDisabled`.
- **Plan went stale.** A changed input retires the plan before Apply. The
  resource reads the database or the history again and plans again, and an
  approval of the old plan does not carry over. `kubectl ptah approve` approves
  nothing if the plan it showed was replaced. Read the replacement, then approve
  that.
- **Schema, Apply uncertain.** Once its Job may exist, every Apply error is
  reported as `ApplyOutcomeUnknown`, and the plan is never replayed: a schema
  Apply has no `Failed` outcome. A fresh read-only observation comes before
  anything else. If it finds no change the schema is
  `InSync`, with reason `ConvergedAfterUnknownOutcome`; otherwise it plans
  again. That observation is bound to the plan's target: one whose URL names
  another is refused before it connects, and the resource stops, `Blocked`,
  until [a person ends it](../../use/recovery/#a-schema-whose-target-moved).
- **Migration, `Failed`.** [`status.lastRun`](../../use/migrations/#what-the-run-reports)
  says how far the run got. A migration that failed at a statement leaves a
  dirty revision row, and the history read that follows holds the resource
  `Blocked`, reason `HistoryDirty`, until a person
  [clears it with Ptah](../../use/recovery/#failed-statement). A run
  that stopped before it selected a migration leaves no row, and the resource
  starts again after `spec.execution.failureRetryInterval`. Either way a later
  plan needs its own approval under `apply: OnApproval`, because the run spent
  the one it carried.
- **Migration, `Partial` or `Unknown`.** The run stays in
  `status.unresolvedRun`, and the resource [publishes no plan and dispatches no
  Apply](../../use/operations/#a-migration-run-nobody-accounted-for) until it is
  settled. [A history read of that database with nothing pending](../../use/operations/#how-it-clears)
  settles it. So does a [`PtahMigrationRunAcknowledgment` bound to that
  run](../../use/operations/#clear-unresolved-run), which a person creates after
  establishing what the run did.
- **Changes remain.** A proof that still finds changes publishes a new plan.
  One whose plan Ptah could not make, because it would change a protected
  table or holds only notes, publishes none: the proof ends `Blocked` with
  `ProtectedTable` or `DifferenceNotPlannable`, as a Plan outside a proof does,
  records no Apply as converged, and hands the database realm back. The next
  read is a whole interval away.
- **A read fails.** Resolve, Verify, Observe, Plan and a history read change
  nothing, so they retry after `spec.execution.failureRetryInterval`. A desired
  file Ptah cannot read, a schema it refuses as a whole, or a Plan it refuses
  under a code, is not retried: another read of the same file against the same
  server gets the same answer, so the resource stops at
  [`Blocked`](#blocked-is-a-refusal-not-a-fault) and reads it again at its
  interval, or on `kubectl ptah refresh` after the server changed.

### What differs between a schema and a migration {#schema-and-migration}

| | `PtahSchema` | `PtahMigration` |
| --- | --- | --- |
| The plan holds | The generated SQL, which `kubectl ptah plan` prints | The prepared versions and checksums. `kubectl ptah migration` and `approve` print no SQL: it stays in the source |
| The proof is | A fresh observation and a no-change plan: `InSync=True`, reason `ScopedConverged` | A fresh history read: phase `InSync`, `Ready=True`, reason `HistoryMatched` |
| An Apply nobody can account for | Goes straight to a fresh observation, which can settle it | Stops every later Apply until a read or a person settles it |
| Walk it with | [First schema](../../start/first-schema/#stage-by-stage) | [Run versioned migrations](../../use/migrations/#stage-by-stage) |

## The schema lifecycle

`status.phase` says where a schema is. The diagrams below give the moves between
phases. Each reads the same way: a phase on the left, and on the right the phase
it moves to and what moves it. A claim is the operation in flight, held in
`status.activeOperation`.

From the source to a plan's verdict:

```mermaid
---
config:
  look: classic
  themeVariables:
    fontSize: 14px
  flowchart:
    wrappingWidth: 260
    nodeSpacing: 12
    rankSpacing: 10
    padding: 4
    diagramPadding: 6
---
flowchart LR
  %% status.phase
  accTitle: A schema's phases from its source to a plan's verdict
  accDescr: Resolving, Verifying, Observing and Planning lead to InSync, ReadyToApply, AwaitingApproval or Blocked. Each box on the right names the next phase and what moves the resource there.
  due(["New, or a<br/>read is due"])
  resolving["Resolving"]
  verifying["Verifying"]
  observing["Observing"]
  planning["Planning"]
  due --> dueOci["<b>Resolving</b><br/>OCI or Git: a Job reads it"]
  due --> dueConfigMap["<b>Observing</b><br/>ConfigMap: the manager<br/>takes the snapshot, no Job"]
  resolving --> resolvedOci["<b>Verifying</b><br/>OCI digest pinned"]
  resolving --> resolvedGit["<b>Observing</b><br/>Git commit resolved"]
  verifying --> verified["<b>Observing</b><br/>Policy satisfied"]
  verifying --> refused["<b>Blocked</b><br/>Policy refused the artifact"]
  observing --> observed["<b>Planning</b><br/>Drift read"]
  observing --> unreadable["<b>Blocked</b><br/>Ptah could not read the<br/>desired schema"]
  planning --> noChange["<b>InSync</b><br/>No change"]
  planning --> automatic["<b>ReadyToApply</b><br/>Changes under Always,<br/>nothing destructive, no<br/>privilege change"]
  planning --> needsApproval["<b>AwaitingApproval</b><br/>Any other change the<br/>policy allows"]
  planning --> planRefused["<b>Blocked</b><br/>A protected table, a<br/>destructive plan the policy<br/>disallows, apply: Never, a<br/>desired schema Ptah could<br/>not read, or a plan Ptah<br/>refused"]
  planning --> replans["<b>Observing</b><br/>The target moved, or the<br/>lock was lost, while it<br/>planned"]
```

From a plan to the proof that it worked:

```mermaid
---
config:
  look: classic
  themeVariables:
    fontSize: 14px
  flowchart:
    wrappingWidth: 260
    nodeSpacing: 12
    rankSpacing: 10
    padding: 4
    diagramPadding: 6
---
flowchart LR
  %% status.phase
  accTitle: A schema's phases from a plan to the proof
  accDescr: ReadyToApply and AwaitingApproval lead to Applying, and every Apply Job that ended leads to VerifyingConvergence, which leads to InSync or back to a plan's verdict. Each box on the right names the next phase and what moves the resource there.
  ready["ReadyToApply"]
  approval["AwaitingApproval"]
  applying["Applying"]
  proof["VerifyingConvergence"]
  insync["InSync"]
  ready --> readyApplies["<b>Applying</b><br/>Every gate holds"]
  ready --> readyRefreshes["<b>Resolving</b><br/>The interval ended first"]
  ready --> readyStale["<b>Observing</b><br/>The plan went stale"]
  approval --> approved["<b>Applying</b><br/>The exact approval exists"]
  approval --> approvalRefreshes["<b>Resolving</b><br/>The interval ended before<br/>an approval was recorded"]
  approval --> approvalStale["<b>Observing</b><br/>The plan went stale"]
  applying --> applyEnded["<b>VerifyingConvergence</b><br/>The Job ended or was lost,<br/>whatever it reported"]
  applying --> applyWithdrawn["<b>Observing, Verifying,</b><br/><b>AwaitingApproval,</b><br/><b>Pending or Suspended</b><br/>What the claim rests on<br/>moved before any Job<br/>existed, or the Job could<br/>not be built"]
  applying --> applyUnbuilt["<b>Failed</b><br/>The Job could not be held<br/>to its admission snapshot.<br/>None exists, and the claim<br/>tries again"]
  proof --> proved["<b>InSync</b><br/>A fresh no-change plan"]
  proof --> changesRemain["<b>ReadyToApply,</b><br/><b>AwaitingApproval</b><br/><b>or Blocked</b><br/>Changes remain: as from<br/>Planning"]
  proof --> superseded["<b>Pending or Verifying</b><br/>A newer generation, policy<br/>or execution binding took<br/>over"]
  proof --> targetMoved["<b>Blocked</b><br/>The proof read another<br/>target than the plan's.<br/>Claim and Lease stay"]
  proof --> proofUnreadable["<b>Blocked,</b><br/><b>Pending or Verifying</b><br/>Ptah could not read the<br/>desired schema the Apply<br/>ran from, or refused to<br/>plan it. The proof ends<br/>and the Lease goes back"]
  insync --> insyncReads["<b>Resolving</b><br/>The interval ended, or<br/>an input changed"]
```

What leaves that path, and how it comes back. A read is `Resolving`, `Verifying`,
`Observing`, `Planning` or `VerifyingConvergence`:

```mermaid
---
config:
  look: classic
  themeVariables:
    fontSize: 14px
  flowchart:
    wrappingWidth: 260
    nodeSpacing: 12
    rankSpacing: 10
    padding: 4
    diagramPadding: 6
---
flowchart LR
  %% status.phase
  accTitle: How a schema leaves the path and comes back
  accDescr: Any phase with no claim can move to Blocked, Suspended, Failed, Verifying or Pending. A read under way keeps its phase while it retries, and can move to Failed, Suspended or Pending. Each box on the right names the next phase and what moves the resource there.
  idle(["Any phase,<br/>no claim"])
  read(["Any read<br/>under way"])
  blocked["Blocked"]
  failed["Failed"]
  pending["Pending"]
  suspended["Suspended"]
  idle --> idleBlocked["<b>Blocked</b><br/>A realm conflict or<br/>refusal, or an unsupported<br/>engine"]
  idle --> idleSuspended["<b>Suspended</b><br/>spec.suspend"]
  idle --> idleFailed["<b>Failed</b><br/>Source refused before any<br/>Job, or a configuration<br/>error"]
  idle --> idleVerifying["<b>Verifying</b><br/>The verification policy<br/>changed"]
  idle --> idlePending["<b>Pending</b><br/>An execution component<br/>changed"]
  read --> readRetried["<b>The same phase</b><br/>Its Job failed. The same<br/>read, after<br/>failureRetryInterval"]
  read --> readFailed["<b>Failed</b><br/>Its Job could not be<br/>built. The claim stays<br/>for the next attempt"]
  read --> readSuspended["<b>Suspended</b><br/>spec.suspend drops the<br/>claim. A proof's Job runs<br/>to its end first"]
  read --> readPending["<b>Pending</b><br/>Inputs changed: result<br/>discarded"]
  blocked --> blockedReads["<b>Resolving</b><br/>The interval ended, or<br/>an input changed"]
  blocked --> targetBack["<b>What the proof's result</b><br/><b>says</b><br/>A proof holding its claim<br/>reads again after<br/>failureRetryInterval"]
  blocked --> settled["<b>Pending</b><br/>A person settled it with<br/>the settled-apply<br/>annotation"]
  failed --> retried["<b>What the read's result</b><br/><b>says</b><br/>A claim it kept builds its<br/>Job again after<br/>failureRetryInterval. The<br/>phase stays Failed while<br/>that Job runs"]
  failed --> gaveWay["<b>Pending</b><br/>The read gave way to a<br/>new Resolve"]
  failed --> noClaim["<b>Resolving</b><br/>No claim: after<br/>failureRetryInterval"]
  failed --> failedSuspended["<b>Suspended</b><br/>spec.suspend"]
  pending --> pendingReads["<b>Resolving</b><br/>The next pass"]
  pending --> pendingProof["<b>VerifyingConvergence</b><br/>The next pass, with a proof<br/>owed"]
  suspended --> resumed["<b>Resolving</b><br/>Resumed: the edit moved<br/>the generation"]
  suspended --> resumedProof["<b>VerifyingConvergence</b><br/>Resumed with a proof owed"]
```

Wherever a move says `Resolving`, a ConfigMap source goes straight to `Observing`:
the manager takes [its snapshot](#a-configmap-source) in one write, so `Resolving`
never shows. A new resource has no phase until its first read starts. `Pending` is
where a discarded claim leaves a resource for one pass, not where it begins.

A finished Apply Job never reaches `Failed`, whatever it reported. Every Apply
error is an outcome nobody established, so the read-only proof comes next.
Before a Job exists, an Apply Job that cannot be built retires the plan and the
schema observes again, and one that cannot be held to its admission snapshot
ends `Failed` with its claim kept.
An upgrade that moves only the executor image or the Ptah version while an
Apply runs leaves the resource in `Applying` until that Apply's result is read
under the binding it was dispatched under; the binding moves after, and the
proof runs under the new one
([Retire an execution binding](../mutation-lifecycle/#retire-an-execution-binding)).
`AwaitingApproval` goes straight to `Applying`: `ReadyToApply` is only for a plan
that needs no approval. With an approval the controller recorded for the
current plan, the resource goes to `Applying` even once the interval has ended,
and the proof after the Apply reads the database. An interval that ends before
an approval is recorded starts the read first. A read whose Job failed keeps its
phase while it waits for `spec.execution.failureRetryInterval` and while the next
attempt runs: `ReconciliationFailed=True` and `Ready` carry the failure, and
`status.activeOperation.attempt` counts the attempts. `Failed` is for an operation
nothing is trying again, and for a claim whose Job could not be built. A read
that failed [gives way](#a-read-that-keeps-failing) to a new `Resolve` in the
cases that section lists. A proof that read another
target [stops until a person ends it](../../use/recovery/#a-schema-whose-target-moved).

Five operations run as Jobs: `Resolve`, `Verify`, `Observe`, `Plan`, `Apply`.
Approval is not an operation — it is a phase in which nothing runs.

- **Resolve** records the immutable digest behind the requested OCI reference.
- **Verify** evaluates the selected policy and independently inspects the
  digest-pinned artifact type.
- **Observe** fetches the verified schema by digest and validates a raw,
  read-only drift report. The report's detail stays inside the runner: status
  receives a digest, a dialect, a total count, the highest severity, and
  bounded category-level aggregates. The report covers
  [what the login can see](../../support/databases/#what-the-login-cannot-see).
- **Plan** performs two independent native scoped plans while holding the
  database-realm Lease, accepts only byte-identical results, and then makes the
  native Apply path parse and dry-run those exact bytes. A no-change result is
  the authoritative statement that the database converged; changed bytes are
  published.
- **Apply** reconstructs and hashes the published bytes immediately before
  executing them.

### A ConfigMap source

A schema or a migration whose `configMap` names its files reaches no registry,
and two of the operations above change for it. Resolve is not a Job: the
manager reads the ConfigMap from the API server, takes the selected keys as
files, and copies them into an immutable snapshot ConfigMap named
`ptah-src-<hash>` that the resource owns, with a manifest of every file's path,
size and SHA-256 beside them. The content digest is the SHA-256 of that
manifest, so the same files give the same digest whatever key they came from.
There is no verification policy for such a source, so there is no Verify step
and no `ArtifactVerified` condition. A schema's `ArtifactResolved` says
`SnapshotTaken`. A migration has no `ArtifactResolved` condition: its
`Progressing` condition says `SnapshotTaken` until the history read starts.

Every later operation that reads the files mounts the snapshot, never the
source ConfigMap. An init container in the Pod checks the snapshot against the
content digest the operation was bound to, refuses one whose manifest or any
file no longer gives it, and only then copies the files where the operation
container reads them. A refusal stops the Pod before the container that holds
the database URL starts, and the init container's status says which file
failed.

An edit to the source ConfigMap is read at once rather than at the next
interval. An edit to a key the source does not select gives the same content
digest, keeps the snapshot and the plan, and plans nothing new; an edit to a
selected key gives a new snapshot and retires the plan. A plan binds the
ConfigMap's UID and the content digest in place of an artifact digest, under
plan contract version 2, so another ConfigMap with the same name retires it
too. The manager deletes a snapshot once nothing names it any more, checking
after each resolution is stored. A resource whose source moves to Git or OCI
loses its last snapshot with the first resolution of the new source.

If a snapshot is deleted or replaced while an operation still needs it, that
operation is refused rather than read from anywhere else. Putting back the
exact bytes, or editing the source so that it is read again once nothing is in
flight, lets it continue.

### A Git source

A schema or a migration whose `git` names a repository, a ref and a path
reaches it only from Jobs, through Ptah's pull. Resolve is a Job that fetches
the commit the ref names, a branch at its tip, a tag at the commit it names,
or a commit by its id, and reports that commit and the content digest of the
selected files, computed as for a ConfigMap source. The status records the
repository, ref and path it answered beside them. As with a ConfigMap source,
observation follows Resolve directly, with no verification policy to check;
`ArtifactResolved` says `CommitResolved` and names the commit.

Every later operation that reads the files fetches that commit again, in an
init container that holds the credential, and refuses content other than the
recorded digest: Ptah's pull is held to it, and the runner reads back what Ptah
wrote and checks it again before it copies the files where the operation
container reads them. The commit is fetched by the ref that named it while the
ref still points there. Afterwards it is fetched by its id where the server
allows that, and otherwise along the ref's history, deeper each time within the
fetch budget. A commit that is no longer reachable, because the branch was
force-pushed, is refused, and the next Resolve reads the ref again.

A resource pinned to a commit names no branch or tag to look along, so Ptah
asks the server for the commit by its id, and only when the server's
advertisement allows it: a branch or a lightweight tag points at the commit,
or the server says it gives any reachable commit by id (Git's
`uploadpack.allowReachableSHA1InWant` or `uploadpack.allowAnySHA1InWant`, both
off by default). Otherwise Resolve is refused before anything is fetched. On a
server that does not say so, an ordinary push on top of the pinned commit
refuses the next Resolve just as a force-push does, and a commit that is not
already at a branch tip is refused at the first one. The resource keeps what it
applied. A tag stays on one commit on every server: to hold a resource at one
commit there, name the tag.

A refused pull says why in a schema's `ReconciliationFailed` and a
migration's `Progressing`, with the last line Ptah wrote: a submodule or an
LFS pointer at the selected path, a host key the known hosts do not pin, a
commit no branch or tag names on a server that gives commits only at a branch
or tag.

A branch or a tag is read again at every interval. A commit that leaves the
selected files as they were keeps the plan; other files retire it. A plan
binds the SHA-256 of the repository URL and the path, with the content digest,
in place of an artifact digest, under plan contract version 2, so another
repository or path retires it even when the files match.

### An HTTPS source

A schema or a migration whose `https` names a URL, the SHA-256 of the bytes it
serves, a format and a path reaches the server only from Jobs, through Ptah's
pull. Resolve is a Job that downloads the URL, refuses bytes that do not give
the pinned digest, and reports the download digest and the content digest of
the selected files, computed as for a ConfigMap source. The status records the
URL, format, path and both digests. Observation follows Resolve directly, with
no verification policy to check; `ArtifactResolved` says `DownloadVerified` and
names both digests.

Every later operation that reads the files downloads the URL again, in an init
container named `fetch-https-source` that alone holds the credential and the
CA, and refuses any bytes other than the pinned download and any files other
than the recorded content: Ptah's pull is held to both digests, and the runner
reads back what Ptah wrote and checks the content again before it copies the
files where the operation container reads them. Nothing is cached or stored in
the cluster.

The pull follows a redirect on the same origin. With a credential set it
refuses a redirect to another origin, and it refuses any redirect to
`http://`. Before Ptah runs, the runner refuses a credential whose `host` is
not the URL's, a CA that does not give the `caSHA256` the credential's owner
granted, a `caSHA256` with no CA selected, and a credential that mixes a token
with a user name or a password.
For a download Ptah refuses, a schema's `ReconciliationFailed` and a
migration's `Progressing` carry the last line it wrote: a digest that differs
names the digest the server served and the one the spec pins, and an archive
entry outside the archive or a symbolic link in the selection names the entry.

The source is read again at every interval, by downloading it again. A
download that changed or disappeared fails the Resolve, keeps what was resolved
and applied, and plans nothing until its bytes are back or the spec pins new
ones. A plan binds the SHA-256 of the URL and the path, with the content
digest, under plan contract version 2, and does not bind the download digest:
new bytes whose selected files are the same keep the plan once the spec names
them, and another URL or path retires it.

### An S3 source

A schema or a migration whose `s3` names an endpoint, a region, a bucket, a
key, the SHA-256 of the object's bytes, a format and a path reaches the bucket
only from Jobs. Ptah has no S3 pull, so the runner reads the object itself:
one path-style GetObject request, signed with Signature Version 4 by the key
pair in `authFrom` or sent unsigned, downloaded to a private file and hashed as
it is written. Nothing is read as a file or an archive before the digest
matches, and the archive is then read by the rules Ptah's HTTPS pull applies,
which the runner carries a copy of. Resolve reports the object digest, the
content digest of the selected files and the version the endpoint served, if
it served one. The status records the endpoint, region, bucket, key, version,
format, path and both digests, and observation follows with no verification
policy to check; `ArtifactResolved` says `DownloadVerified`, names both
digests and says which version every operation reads.

Every later operation reads the recorded version again, in an init container
named `fetch-s3-source` that alone holds the key pair and the CA, held to both
digests, and copies the files where the operation container reads them. S3
authorizes a request for a version as `s3:GetObjectVersion`, which the key
pair or the bucket policy has to grant beside `s3:GetObject`. A
bucket that keeps no versions gives none to record, and the operation reads
the key's current bytes under the same two digests. Nothing is cached or stored
in the cluster.

Before any request, the runner refuses a key pair whose Secret's `host` is not
the endpoint's authority or whose `bucket` is not the source's, a CA that does
not give the `caSHA256` the owner granted, a `caSHA256` with no CA selected,
and half a key pair or a session token without one, as `invalid_s3_access`. A
redirect is refused, not followed. A refusal from the endpoint, a version other
than the one asked for, or bytes that do not give a digest end the operation as
`s3_source_refused`, whose message names the endpoint's code and message, the
versions, or both digests, and ends with a hint when the code names what to
change. A Resolve's refusal is the status's message. A later operation's
`fetch-s3-source` step is not a refused access, so the status names only the
step and its exit status, and the refusal is in that step's log.

The source is read again at every interval. A plan binds the SHA-256 of the
endpoint's authority, the bucket, the key and the path, joined by newlines,
with the content digest, under plan contract version 2, and binds neither the
object digest, the version, the region nor the Secret: an object written again,
or read from another version, whose selected files are the same keeps the plan
once the spec names its digest, and another endpoint, bucket, key or path
retires it.

### A source policy

A ConfigMap, Git, HTTPS or S3 source may name a source policy with
`sourcePolicyFrom`. Resolve checks the source against it: a ConfigMap's name
and size before a snapshot is written, a Git or HTTPS host, or an S3 endpoint
and bucket, before the Resolve Job is made, and the size of the selected files
before the commit, the download or the object is recorded. A refused source
fails with the rule named and plans nothing. The policy is recorded beside the
resolution and bound into every plan computed from it, and a policy replaced
in the cluster is read at once: the source is resolved again under it, and
the plan made under the old one retires.

After an Apply, `Observe` and `Plan` run again under the original Apply Lease.
Only a new, coherent no-change plan establishes convergence: a process exit
never establishes that the database changed the way the plan said it would.

### Blocked is a refusal, not a fault

`Blocked` means the answer will not change until somebody changes an input. It
is reached from a realm conflict, a `PtahRealm` that does not
admit the resource, an unsupported engine, a
verification policy that refused the artifact, a plan that would change a
protected table, a difference Ptah cannot plan, declared objects Ptah could not
decide, a destructive plan the policy disallows, [a desired schema Ptah could
not read](../../troubleshoot/condition-reasons/#a-desired-file-ptah-could-not-read)
or [refuses](../../troubleshoot/condition-reasons/#a-desired-schema-ptah-refuses),
[a plan Ptah refuses](../../troubleshoot/condition-reasons/#a-plan-that-stops-without-saying-why),
[a proof whose target
moved](../../use/recovery/#a-schema-whose-target-moved), and `apply: Never`,
which is not a problem at all — it is the policy that records plans and applies
none, and a resource can sit there for as long as somebody wants. `Failed` is
different again: something went wrong and a retry is reasonable.

A resource blocked by a policy, by what its plan would do, by a desired file
Ptah could not read or refuses, or by a plan Ptah refuses still refreshes on
its interval through the complete
Resolve → Verify → Observe → Plan pipeline, so a policy edit or a new artifact
is noticed without anybody touching the resource. An edit to a ConfigMap source
starts that pipeline at once.
A realm refusal is taken again at least once a minute instead, and the pipeline
starts once it ends. An unsupported engine waits for an edit, because the engine
is in the spec. A proof whose target moved keeps its claim: only its own read runs, at
`spec.execution.failureRetryInterval`, until the first target is back or a person
settles it. The runner refuses each of those reads before it connects to the moved
target.

A `PtahSchema` refused by its verification policy, by a destructive plan the
policy disallows or by a plan that would change a protected table also carries
the refusal on its `Blocked` condition, with the refusal's reason. The refresh
leaves the condition as it is, while the phase moves through the pipeline, so a
reader keeps the refusal for the whole read. It turns false when the answer
that ends the refusal arrives: a plan nothing refuses, or an artifact the
policy accepts or does not cover.

### Suspended, and losing a lock

`spec.suspend` prevents new Jobs. A Job already applying is still observed to a
terminal result, because abandoning it would leave the database in a state
nothing recorded. Its result is not read: setting `spec.suspend` moved the
generation, which is one of the inputs the Apply was claimed with, so the Apply
ends `Unknown` whatever it did. A schema then owes a proof, which waits for
resume and ends superseded, since the spec moved after the claim. A migration
records the run in `status.unresolvedRun`, which stays until a history read
after resume finds nothing pending or a person acknowledges the run. A read
that serves a proof is observed to its end too, and the proof keeps the Lease
until it ends. A proof read whose Job this release cannot confirm, and which
carries no cleanup TTL, waits for that Job to stop, as it would on a
resource that is not suspended, and gives it its cleanup TTL before it reads
again. Any other read under way is dropped, and the status write that drops it
stages the release of any Lease it holds. A read-only Job is created with its
cleanup TTL, which removes it once it has finished, so the claim writes nothing
to it. A read-only Job a release before 0.2.11 created carries none: it gets
its cleanup TTL first where it has finished, and a Warning Event names one
still running, which no claim can collect once this one is gone.

`leaseContinuityLost` is set before any result can be harvested when the
persisted epoch no longer owns an uninterrupted lock interval. A result
produced across an epoch change is discarded rather than read: the lock it held
was somebody else's by then. The read waits for its Job to stop first, renewing
the Lease, no longer than the Job's deadline, the grace of its Pods and 30
seconds, and not at all once the resource is suspended unless it serves a
proof or the resource is being deleted.

## The migration lifecycle

The diagrams read as a schema's do. Wherever a move says `Resolving`, a ConfigMap
source goes straight to `Reading`, for the same reason.

From the source to a plan:

```mermaid
---
config:
  look: classic
  themeVariables:
    fontSize: 14px
  flowchart:
    wrappingWidth: 260
    nodeSpacing: 12
    rankSpacing: 10
    padding: 4
    diagramPadding: 6
---
flowchart LR
  %% status.phase
  accTitle: A migration's phases from its source to a plan
  accDescr: Resolving, Verifying and Reading lead to InSync, Planning or Blocked, and Planning leads to AwaitingApproval or Applying. Each box on the right names the next phase and what moves the resource there.
  due(["New, or a<br/>read is due"])
  resolving["Resolving"]
  verifying["Verifying"]
  reading["Reading"]
  planning["Planning"]
  due --> dueOci["<b>Resolving</b><br/>OCI or Git: a Job reads it"]
  due --> dueConfigMap["<b>Reading</b><br/>ConfigMap: the manager<br/>takes the snapshot, no Job"]
  resolving --> resolvedOci["<b>Verifying</b><br/>OCI digest pinned"]
  resolving --> resolvedGit["<b>Reading</b><br/>Git commit resolved"]
  verifying --> verified["<b>Reading</b><br/>Policy satisfied"]
  verifying --> refusedArtifact["<b>Blocked</b><br/>Policy refused the artifact"]
  reading --> nothingPending["<b>InSync</b><br/>Nothing pending"]
  reading --> pendingVersions["<b>Planning</b><br/>Pending versions the history<br/>can continue"]
  reading --> refused["<b>Blocked</b><br/>Dirty, modified, out of order,<br/>ahead, or an unsettled run"]
  planning --> needsApproval["<b>AwaitingApproval</b><br/>Plan published, OnApproval"]
  planning --> automatic["<b>Applying</b><br/>Plan published, Always"]
  planning --> rests["<b>Planning</b>, and it stays<br/>Plan published, apply: Never"]
```

From a plan to the verdict on its run:

```mermaid
---
config:
  look: classic
  themeVariables:
    fontSize: 14px
  flowchart:
    wrappingWidth: 260
    nodeSpacing: 12
    rankSpacing: 10
    padding: 4
    diagramPadding: 6
---
flowchart LR
  %% status.phase
  accTitle: A migration's phases from a plan to the verdict on its run
  accDescr: AwaitingApproval leads to Applying. A run leads to VerifyingHistory, Failed or Blocked, and VerifyingHistory leads to Reading, whose result is the verdict. Each box on the right names the next phase and what moves the resource there.
  approval["AwaitingApproval"]
  waiting(["Planning or<br/>AwaitingApproval"])
  applying["Applying"]
  verifyingHistory["VerifyingHistory"]
  insync["InSync"]
  approval --> approved["<b>Applying</b><br/>The exact approval exists"]
  waiting --> refreshes["<b>Resolving</b><br/>The interval ended first"]
  waiting --> planStale["<b>Pending</b><br/>The plan no longer fits<br/>the history or the source"]
  applying --> reported["<b>VerifyingHistory</b><br/>The run applied, found<br/>nothing to do, or failed<br/>past its selection"]
  applying --> stopped["<b>Failed</b><br/>The run stopped before it<br/>selected a migration, and<br/>ran none"]
  applying --> unresolved["<b>Blocked</b><br/>Partial or Unknown, or a<br/>dispatched Job nobody<br/>can read"]
  applying --> withdrawn["<b>Pending</b><br/>What the claim rests on<br/>moved before any Job<br/>existed"]
  applying --> unbuilt["<b>Failed</b><br/>The Job could not be built,<br/>or held to its admission<br/>snapshot"]
  verifyingHistory --> reads["<b>Reading</b><br/>The next pass claims the<br/>read. Its result is the<br/>verdict"]
  insync --> insyncReads["<b>Resolving</b><br/>The interval ended, or<br/>an input changed"]
```

What leaves that path, and how it comes back. A read is `Resolving`, `Verifying` or
`Reading`:

```mermaid
---
config:
  look: classic
  themeVariables:
    fontSize: 14px
  flowchart:
    wrappingWidth: 260
    nodeSpacing: 12
    rankSpacing: 10
    padding: 4
    diagramPadding: 6
---
flowchart LR
  %% status.phase
  accTitle: How a migration leaves the path and comes back
  accDescr: Any phase with no claim can move to Blocked, Suspended or Failed. A read under way keeps its phase while it retries, and can move to Pending or Failed. Each box on the right names the next phase and what moves the resource there.
  idle(["Any phase,<br/>no claim"])
  read(["Any read<br/>under way"])
  blocked["Blocked"]
  failed["Failed"]
  pending["Pending"]
  suspended["Suspended"]
  idle --> idleBlocked["<b>Blocked</b><br/>A realm conflict or refusal,<br/>an unsupported engine, or a<br/>run's record put back from<br/>metadata"]
  idle --> idleSuspended["<b>Suspended</b><br/>spec.suspend"]
  idle --> idleFailed["<b>Failed</b><br/>Source refused before any<br/>Job, a configuration error,<br/>or a plan that could not be<br/>published"]
  read --> retried["<b>The same phase</b><br/>Its Job failed. The same<br/>read, after<br/>failureRetryInterval"]
  read --> readPending["<b>Pending</b><br/>Inputs or an execution<br/>component changed,<br/>spec.suspend, or the read<br/>gave way"]
  read --> readFailed["<b>Failed</b><br/>The Job could not be built,<br/>or held to its admission<br/>snapshot"]
  blocked --> blockedReads["<b>Resolving</b><br/>The interval ended, or<br/>an input changed"]
  failed --> failedReads["<b>Resolving</b><br/>After failureRetryInterval"]
  pending --> pendingReads["<b>Resolving</b><br/>The next pass"]
  suspended --> resumed["<b>Resolving</b><br/>Resumed: the edit moved<br/>the generation"]
```

Four operations run as Jobs: `Resolve`, `Verify`, `History`, `Apply`. Only
`Apply` takes the database-realm Lease; reading history does not, because it
mutates nothing. A migration directory held in a ConfigMap is resolved by the
manager into a snapshot, as [a schema's is](#a-configmap-source), and both
`History` and `Apply` read the checked snapshot. One held in Git is resolved by
a Job and fetched again by both, as [a schema's is](#a-git-source).

Reading the history produces one of six verdicts, and the operator never
guesses at any of them: the revision table is dirty; a recorded migration's
checksum no longer matches the artifact; a pending version sorts below one
already applied; the database is ahead of the artifact; nothing is pending; or
a sequence is ready to plan. Pending selection is Ptah's own list rather than a
subtraction of counts, because a checkpoint bootstrap makes those two answers
differ.

`Blocked` is a verdict about the database or the artifact that will not change
on its own. `Failed` is a configuration or dispatch failure, or a run that
stopped before it selected a migration, and the resource starts again from
resolution after `spec.execution.failureRetryInterval`. A read whose Job fails
does not show `Failed`, as a schema's read does not. It stays in its phase, with
`Progressing=True` and the reason, and runs again under the same claim. A read
whose Job could not be built differs: a schema keeps that claim and builds the
Job again, and a migration lets it go.

An outcome that is `Partial` or `Unknown` refuses every later Apply until it is
settled. The resource goes to `Blocked`, and a history reading that shows nothing
pending or a person's acknowledgment releases it. A retry never does, because
replaying a non-idempotent statement is exactly the damage the refusal exists to
prevent. Any other run that selected a migration is confirmed by reading the
history back. `VerifyingHistory` lasts one pass: the next pass claims that read,
and the phase shows `Reading` until its result is the verdict.

An `Apply` runs the approved sequence and nothing else. The Job carries the
sequence, and Ptah compares it with its own selection under the migration lock,
the moment every earlier check is behind it. Any difference refuses the run
before it changes anything, which `status.lastRun` records as outcome `Failed`
with nothing applied: a history restored backwards after the approval is caught
there rather than executed.

Adoption of an existing schema is deliberately not an operator feature: an
empty revision table reads as everything pending, and the answer is Ptah's own
`migrations baseline`, run by a person against a shadow database. The operator
never holds a shadow credential.

## Reading again on request

A resource reads its database again at `status.nextReconciliationTime`. After
a person changes the database outside the operator, such as clearing a dirty
revision row with `ptah migrations set`, the annotation
`operator.ptah.run/read-requested-at`, set to an RFC 3339 instant, asks for
that read now:

```bash
kubectl annotate ptahmigration orders \
  operator.ptah.run/read-requested-at="$(date -u +%Y-%m-%dT%H:%M:%SZ)" --overwrite
```

`kubectl ptah refresh migration/orders -n application` writes the same
annotation, with a value later than any the resource holds and than the last
one `status.lastReadRequest` answered, so a second request a moment after the
first is not taken for an answered one. With `--wait` it waits for the read
the request starts, under the rules below, and stops with `PolicyRefused` when
that read ends in the verification policy's refusal of the artifact, and with
`Blocked` when it ends at any other `Blocked` a person ends, which is every
reason but a database realm's and a plan recorded under apply `Never`
([Waiting for the operator](../../use/operations/#wait) has the rule). It knows
that read's reading by a new stamp in `status.history.observedAt` or
`status.target.lastObservedAt`, and does not order it against the reading before:
a manager whose clock is behind the previous one's dates a later reading earlier.

A value `status.lastReadRequest` does not record as answered is answered once
no operation is running. In `InSync`, `Blocked`, `ReadyToApply`,
`AwaitingApproval` and a migration's `Planning`, the answer records the value
in `status.lastReadRequest`, moves `nextReconciliationTime` to now and writes a
`ReadRequested` Event, and the next pass starts the read the interval would
have started: Resolve, then Observe for a schema or the history read for a
migration. A plan that waits for approval is kept unless the new reading
retires it, as at any interval. A schema plan whose approval the controller has
already recorded is applied first, as at the interval, and the proof after its
Apply is the read.

A resource `Blocked` because its engine is not supported (`UnsupportedEngine`)
or because its database realm does not admit it (`RealmConflict`,
`RealmNotAuthorized`) does not answer: the controller checks the engine and the
realm before it reaches the request, and the request waits until those checks
pass. A resource `Blocked` with `TargetIdentityChanged` does not answer either:
its proof comes first, and the request waits until the proof ends. `Blocked` for
any other reason, such as a policy that refuses the plan, answers as above.

The request never starts a mutating operation and does not shorten a retry
delay: a `Failed` resource answers it when its retry starts. A read already
under way when the request arrives does not answer it, because it may have read
the database before the change the request is about; the request waits for the
read that starts after it. An annotation does not change the generation, so
nothing else about the resource changes.

A read-only operation that failed gives way to the request when its retry delay
ends, rather than running again. [A read that keeps
failing](#a-read-that-keeps-failing) says when else it does. An Apply and the
read that proves it do not, so a request made during either waits until they
end.

## A read that keeps failing

A read-only operation that fails runs again under the same claim after
`spec.execution.failureRetryInterval`, on the snapshot, commit or digest it was
given. Between two attempts, with no Job of its own, it gives way to a new
`Resolve` in these cases:

| What happened | When it gives way |
| --- | --- |
| The source ConfigMap or the source policy changed | At once, as with no claim. The ConfigMap watch is what wakes the resource |
| A person asked for a read | When the retry delay ends |
| `spec.interval` has passed since an OCI or Git source was last read | When the retry delay ends. Only a read of the source can show a moved tag or branch, so this is what a healthy resource does on the same cadence |

Giving way retires the claim and writes a `ReadRestarted` Event. The phase goes
to `Pending` for the pass that starts the `Resolve`, and the failure stays on the
conditions until a later operation replaces it. A plan that waits for approval
stays, and the `Resolve` decides whether it still holds, as at any interval. A
`Resolve` that failed reads the source on every attempt, so only a read request
ends it.

A mutating claim never gives way: an Apply stays bound to the plan and the source
it was approved for. Neither does the read that proves an Apply, which stays
bound to what that Apply ran from. A Job under the claim's reserved name is an
attempt under way, and it is left to finish.

A value that is not an RFC 3339 instant starts nothing and ends nothing. It is
recorded as answered, with a `ReadRequestInvalid` Warning Event that names it,
so it is reported once rather than on every pass. A read-only operation between
failed attempts answers it the same way at once, inside its retry delay too, and
goes on retrying. That one Event [can be
lost](../../troubleshoot/events/#an-event-can-be-lost), and beside a read that
keeps failing it usually is, since each failed attempt sends a Warning of its own.
`status.lastReadRequest` is the record: a value there that is not an instant was
answered and started no read. A value longer than 64 bytes is recorded as its
SHA-256 digest, written `sha256:<hex>`.

## The lifecycle journal

Every `PtahSchema` and `PtahMigration` keeps a bounded journal of its
significant events in `status.journal`, so a reader can see when a change was
planned, approved and applied, how long it took and how it ended, and how
often something failed, after the Events Kubernetes keeps for about an hour
and the finished Jobs it keeps for five minutes, or 24 hours after
[a failed Apply that keeps its log](../../use/operations/#failed-apply-log), are gone.
[`kubectl ptah history`](../../use/read-a-plan/#history) prints it in the order it
was recorded, says from when it is complete, and marks whether each plan and
decision an entry names is still stored.

| Entry | Written when |
| --- | --- |
| `PlanPublished` | `status.plan` names a plan the journal does not already hold. A plan republished while the resource refreshes is the same plan and writes nothing. On a schema, `approvalRequired` says the plan asked for a person's approval when it was published, and `replaced` names the plan it took the place of, when a person could approve that plan or had approved it and it never ran. That is the record of what a [`PlanStale`](../../troubleshoot/events/) Warning reports, since the Event [can be lost](../../troubleshoot/events/#an-event-can-be-lost). A schema counts a plan in `ptah_operator_plans_total` on the write that records this entry, and a plan that asks for an approval when it is published has its `ApprovalRequired` Event in the same write. A plan that starts asking later, as after an edit of `spec.policy.apply`, has its Event with no entry, and `approvalRequired` keeps what the plan asked when it was published: [Events](../../troubleshoot/events/) lists when. |
| `ApprovalAccepted` | An Apply consumes an approval: the one a schema's plan records, or the one a migration's Apply claim names, with the approver admission stamped. `approvalUID` is what tells two decisions apart: a later approval may take the name of an earlier one, and writes its own entry. |
| `ApplyFinished` | A schema's Apply ends and its post-Apply observation takes its place: `Succeeded`, or `Unknown` when its outcome is unknown. It names the Apply claim, the plan, the approval and the Job, and the statement the Apply stopped at. An Apply withdrawn before dispatch changed nothing and writes nothing. |
| `Verified` | That observation settles: `InSync`, `DriftRemains` when it found changes to make, including a change to a protected table or one Ptah cannot plan, `Undecided` when its plan changed nothing because Ptah could not decide a declared object ([`DriftUndecided`](../../troubleshoot/condition-reasons/#a-declared-object-ptah-could-not-decide)), `Superseded` when a newer generation, policy or execution binding took over, or `Unknown` when a person [gave it up](../../use/recovery/#a-schema-whose-target-moved) because its target moved. `Unknown` with reason `SchemaSourceUnreadable` is a proof whose read [could not read the desired schema](../../troubleshoot/condition-reasons/#a-desired-file-ptah-could-not-read) the Apply ran from, under the binding the Apply ran under, with reason `SchemaInvalid` one whose read met a schema [Ptah refuses](../../troubleshoot/condition-reasons/#a-desired-schema-ptah-refuses), and with reason `PlanRefused` one whose read met a plan [Ptah refuses](../../troubleshoot/condition-reasons/#a-plan-that-stops-without-saying-why); after a Ptah upgrade the same read ends `Superseded`. For a migration, the first reading after the run of the database the run named: `InSync`, `Pending` when the source has more to apply, or `Blocked`. A run that named none writes no such entry. |
| `RunFinished` | A migration run ends, with its outcome, the plan it carried out, how many versions it applied, and where it stopped. One run writes one entry: a run that ends `Partial` or `Unknown` also holds the resource in `status.unresolvedRun`, which writes none of its own. A hold a restore brings back without status writes the entry the lost status held, with the outcome and time the hold recorded. |
| `RunAcknowledged` | A person acknowledges an unresolved run, named by its operation, its plan and its Job, with the `outcome` that run ended with. |
| `OperationFailed` | An attempt fails. Attempts that fail with the same operation and reason in a row are one entry with a `count` and the time of the last one. |

A cycle that reads the database and finds nothing to do writes no entry, unless it
is the first reading after a migration run, which writes that run's `Verified`. An
entry names objects in the resource's namespace and carries condition reasons,
never messages: a message can carry what status must not.

`outcome` means something different on each type of entry, so filter on `type` as
well: `Verified` and `RunAcknowledged` carry one too, and neither is the end of a run.

An `ApprovalAccepted` entry with no `approvalUID` was written by a release before
0.2.10. Its name says what the approval was called then and not which object it
was, so do not join it to an approval that holds the name today. It also does not
stop a later entry: an approval that was current across the upgrade and is
recorded again after it appears twice, once without its UID and once with it.

The journal holds at most 64 entries, none more than 30 days older than the
newest, and drops the oldest first. `coveredSince` is the instant from which it
is complete: the first status write a manager that keeps a journal made,
moved forward past the newest entry a bound dropped. A reader states the
period the journal covers from it rather than assuming a week or a month.

The plan nothing has carried out yet stays past the age and the count, because a
plan can wait for a person longer than they last and a later plan has to be able
to say what it replaced. The entry that published it and the newest approval of
it stay until an Apply or a run ends it or another plan is published, so those
two can be older than `coveredSince`. So can an entry dated by a time its status
carried from before the journal began: the first status write that starts a
journal, as after an upgrade from a release before 0.2.7, dates a plan by its
creation and a run by when its hold was recorded.

The journal is written in the status write that records the transition, so it
costs no request of its own. Its times come from that status, such as a plan's
creation or a run's end, or from the manager's clock when the transition
carries none, as conditions do. Once that write is stored, the manager also
writes each entry the write added or changed as one JSON line on its standard
output, read from the object the write returned.
[The journal in the manager's log](../../use/audit/#journal-lines) says what
those lines are worth.

A migration's `RunFinished`, `Verified` and `RunAcknowledged` entries carry
`operationID`, the Apply claim they belong to, so the run's end, the reading after
it and an acknowledgment of it are one execution by that value and not by their
order or their times. `RunFinished` also names the plan by name, UID and fingerprint,
the approval by name and UID, the approver, the Job by name and UID, and
`authorization`, which is `Approval` or `Policy`. `approvalUID` is what joins it to
its `ApprovalAccepted` entry: a claim withdrawn before dispatch leaves the approval
to the next one. An entry written before 0.2.10 names none of it, and nothing fills
it in.

A schema's `ApplyFinished` carries the same identity for an Apply: the claim's
`operationID`, the plan by name, UID and fingerprint, the approval by name and UID
and its approver when a person approved the plan, and the Job by name and UID once
the API server confirmed it created the Job. A claim names its Job before the
create, so a Job nobody confirmed is not named. The `Verified` entry of the
observation that follows carries the same `operationID`, and `kubectl ptah history`
joins the two by it. A schema records no `authorization`: an Apply under
`apply: Always` names no approval. An entry written before 0.2.11 names none of
this, and its proof is joined by plan alone, as it was.

`status.lastRun` carries the same identity, copied from the Apply claim when the
run ends, with the source, the database and the execution binding it ran under, and
`verification`, the first reading after it. The claim is written before the Job and
outlives the Job, the plan and the approval, so none of them has to exist for the
record to be true. A later run replaces `lastRun`, and the journal is what still
names the one before it. `verification` is written in the status write that
records the reading, so `kubectl ptah wait --for applied` and `approve --wait` go
by it rather than by comparing the reading's time with `finishedAt`, which two
managers' clocks may have written.

The database is the one thing the claim cannot vouch for, so `targetIdentityDigest`
is what the run's result named and nothing else. That is the database it opened,
unless it refused before its child started because its Secret had moved, and then it
is the one the Secret held, which the run did not touch. A run that left no result
names none, and its `status.unresolvedRun` names the planned database instead: the
runner starts nothing against another, so that is the only database the run can
have changed. A reading verifies only a run that named the database it read, so that run
gets no `verification` and no `Verified` entry. A clean reading of the planned
database still settles its hold.

`status.lastRun.failure` records where a failed or partial run stopped, when a
statement reached the database and failed there: the migration's version, the
statement's position, and the SQLSTATE and MySQL error number the database
answered with. It carries no text, for the reason the run's message carries
none. A run whose statements all ran and whose commit failed, as a deferred
constraint does, has no statement to point at, so the field stays unset and the
message names the migration and the database's answer. Since Ptah v0.23.0 a
MySQL DDL statement whose failure may still have committed makes the run
`unknown`; the field records that statement, and the message says it is not
recorded whether it committed. Since v0.26.0 a `CREATE INDEX` the server refused
on an InnoDB table is not one of them: the run is `Failed`
([stokaro/ptah#5838](https://github.com/stokaro/ptah/pull/5838)).

`status.lastRun.migrationLog` records what the run's writes to
`schema_migrations_log` came to: how many entries the database accepted, how
many it refused, and the first sixteen it refused by version, by the state the
entry would have recorded, and by the SQLSTATE and MySQL error number it
answered with. Ptah writes an entry before each migration and one after, and a
write the database refuses does not stop the migration, so the run's report is
the only witness to a lost entry and nothing writes it later. The run's outcome
does not change: Ptah reads it from the revision table. The `RunFinished` entry
carries the same record, and `RunLogged` says it until a later run writes all of
its entries. A run whose report carried no record names none: one that left no
readable report, one that stopped before it selected a migration, and one an
earlier release recorded. Ptah's message about the refusal can quote the value
refused, so neither carries it.

A schema's Apply records where it stopped the same way, in `applyFailure` on its
`ApplyFinished` entry and in `status.pendingObservation.applyFailure` until the
observation that follows settles: the position of the statement it stopped at,
how many statements the Apply held, and the SQLSTATE and MySQL error number the
database answered with, where it answered. It carries no text either. Since
v0.26.0 Ptah reports such an Apply on PostgreSQL as `failed` once the database
confirmed it rolled back every statement it sent, and as `unknown` otherwise
([stokaro/ptah#5737](https://github.com/stokaro/ptah/pull/5737)). The entry reads
`Unknown` either way, because Kubernetes can start more than one Pod for a Job
and no one Pod's report speaks for the others; the observation says what the
database kept. A commit that failed after every statement, and a run that names no statement,
record no `applyFailure`.
