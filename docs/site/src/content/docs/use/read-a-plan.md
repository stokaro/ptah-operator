---
title: Read a plan
description: See the SQL the operator would run, or the SQL the last apply ran, with a read-only command.
---

The SQL the operator applies is not in a status field or the manager's log. It
is a document the operator publishes into immutable `PtahSchemaPlanChunk` objects, bound to a
`PtahSchemaPlan` by index, key, size and digest, and read back only after every
one of those bindings has held. The Plan runner first delivers the result over
TLS to the receiver, which persists it in confidential `PtahResultRecord`
objects before acknowledging it. The controller validates that stored result
before publishing the plan chunks. [Plan results stay out of logs](../security/#pod-logs-carry-plans)
describes this default delivery path and the separate legacy log transport. An
Apply projects the verified chunks into immutable ConfigMaps for its Pod to
mount. Those projections are created only when the Apply is dispatched.

`kubectl ptah` is how you read it. Its read commands read Kubernetes objects
and never create or change a resource, start a Job, or connect to your
database. The commands that write do so as you, and none of them connects to a
database either: `kubectl ptah approve` creates the approval of a plan you
reviewed, which [Exact-plan approvals](../approvals/) describes;
`suspend`, `resume` and `refresh` set one field or annotation of a schema or a
migration, which [Operations](../operations/#suspension-and-deletion)
describes; `set-source` points one at another artifact pinned by digest,
which [Moving to a new artifact](../operations/#set-source) describes;
`settle` gives up the proof a schema owes its last Apply when its URL Secret
moved to another target, which [Settle from the command line](../recovery/#settle)
describes; and `acknowledge` creates the acknowledgment of a migration run
nobody accounted for, which [Settling it by hand](../operations/#clear-unresolved-run)
describes.
`kubectl ptah wait` reads a resource until the operator has done what you are
waiting for; [Waiting for the operator](../operations/#wait) has the targets.

```sh
kubectl ptah plan storefront -n application
```

`plan` reads the SQL a stored plan holds, `schema` reads where a `PtahSchema`
stands, what holds it and who approved what, and `migration` reads the same for
a `PtahMigration`. [`history`](#history) reads what either one kept of its past:
the lifecycle journal in its status, and every approval and run acknowledgment
that names it.

[From source to verified change](../../reference/reconciliation/#from-source-to-verified-change)
shows where each command fits in a change's life: these read stages 2, 5 and 6,
`approve` records stage 3, and `wait` watches stages 2 and 4.
[The lifecycle explorer](../../reference/reconciliation/#lifecycle-explorer)
steps through one schema change and one migration run, and gives the command
for each stage.
[Ptah Console](https://github.com/stokaro/ptah-console) is an optional interface
to the same resources, and nothing on this page needs it.

## Install it {#install}

`kubectl` runs any executable named `kubectl-<verb>` on your `PATH` as
`kubectl <verb>`, so installing the plugin is putting one file there.

Each release publishes a binary for the supported client platforms and a
`SHA256SUMS` beside them:

```sh
version=<release tag>
platform=darwin-arm64   # or linux-amd64, linux-arm64, darwin-amd64
base=https://github.com/stokaro/ptah-operator/releases/download/$version

curl -fsSLO "$base/kubectl-ptah-$platform"
curl -fsSLO "$base/SHA256SUMS"
shasum -a 256 --check --ignore-missing SHA256SUMS

install -m 0755 "kubectl-ptah-$platform" /usr/local/bin/kubectl-ptah
kubectl ptah --version
```

`kubectl plugin list` shows it once it is on `PATH`. It needs nothing else: no
checkout of this repository, no Helm release on your machine, and no files
beside it. `kubectl ptah install`, which installs the operator, is the one
command that runs Helm 4, as [Install](../../start/install/#choose-a-version-once)
shows.

## Which plan

Current and applied are two different plans, and neither stands in for the
other.

| Flag | What it reads |
| --- | --- |
| `--current` (the default) | the plan the operator would run next, which is what `status.plan` names |
| `--applied` | the plan the last confirmed apply ran, which is what `status.applied` records |

A converged schema usually has no current plan, because there is nothing left
to do; a schema that has never applied anything has no applied plan. Either way
the command says so and exits with status 3 rather than printing empty SQL.

`--applied` shows the plan that ran. It is not a log of what each statement did
in the database, and it does not read the database again.

## What comes out

Without `-o` you get what the plan is and what it was computed from, and then
each statement it holds, under a line that says where it sits in the plan and
how it was rated:

```sh
kubectl ptah plan storefront --applied -n application
```

```text
Schema:         application/storefront
Plan:           applied (ptah-plan-4b44084123f0958600629632)
Fingerprint:    sha256:4b44084123f095860062963255f9f84c2921946524e187186eca71ca88cc366e
Content digest: sha256:99a821c0f52b1eb6d643633d40a7db7467b81e10a3be16982626807ef6c692ad
Dialect:        postgres
Source:         OCI artifact
Artifact:       sha256:dd419e4c5e671e66a62f179cd46cdbd2a46a7bf5655100d45762195496fe4747
Statements:     1
Destructive:    false
Privileges:     none
Stored:         2026-09-13T08:04:05Z
Applied:        2026-09-13T08:04:24Z

Statement 1 of 1: safe (does not remove data or tighten constraints)
CREATE TABLE "public"."customers" (
  "id" bigint PRIMARY KEY NOT NULL,
  "email" text NOT NULL
);
```

`Source` says what the plan was computed from, as the plan object records it,
so you can see which files the SQL came from before you approve it. A plan
computed from an OCI artifact prints `Source: OCI artifact` and `Artifact`, the
artifact's digest. A plan computed from a ConfigMap, a Git repository, an HTTPS
download or an S3 object prints the kind instead:

```text
Source:         Git
Revision:       sha256:e9d73228a4577745bdb062d980fbe1702743476e1969509e17e7ebd81e9e1d44
Content:        sha256:6b66422ad46eaf04a5bcfdbea80931669bcda887bbfe00360d5d0336d696d7e8
Source policy:  sha256:74a17f6288de046a845cadae7742c875fe1d4948a4386a30008b15fbd437d360
```

`Revision` is the source object the files were read from: the ConfigMap's UID,
or for Git, HTTPS and S3 a digest of where they were read from, which the
[PtahSchemaPlan reference](../../reference/ptahschemaplan/) spells out for each
kind. `Content` is the digest of the files the plan was computed from; while the
source still resolves to those files, [`kubectl ptah schema`](#schema) prints the
same digest on its own `Content` line. `Content digest`, earlier in the output,
is a different digest: the plan document's own. `Source policy` appears only
when the resource names a source policy. The API server holds every plan to an
artifact or a source, and a plan object that records neither prints
`Source: none recorded` rather than nothing.

The statements come out as the planner wrote them. Since v0.30.0 Ptah names a
PostgreSQL object with its schema, as `"public"."customers"`, where earlier
releases wrote the name alone. The line above each one is not SQL. It gives the statement's severity, which
`Destructive` summarizes for the whole plan, and the reason Ptah gave for it.
Statements that do different things read differently:

```text
Statement 1 of 2: safe (does not remove data or tighten constraints)
ALTER TABLE "public"."e2e_widgets" ADD COLUMN "fault_token" text;

Statement 2 of 2: destructive (DROP TABLE removes the table and all rows)
DROP TABLE "public"."e2e_excluded_policy_keep";
```

The plugin also reads each statement, by the rules the manager reads a plan
with, and rates destructive any that has a `DROP` or a `TRUNCATE` in it, an
`ALTER COLUMN ... TYPE`, a MySQL `MODIFY COLUMN` or `CHANGE COLUMN` whatever it
changes, a MySQL statement that rewrites a table's partitioning (`REMOVE
PARTITIONING`, `PARTITION BY` in an `ALTER TABLE`, `REORGANIZE` or `COALESCE
PARTITION`, `ADD PARTITION PARTITIONS`), a `DISABLE ROW LEVEL SECURITY` or a
`DELETE FROM pg_enum`, whatever Ptah said. It rates a PostgreSQL `DETACH PARTITION` destructive too, unless the
next statement that moves the same table attaches it to the same parent, as a
bound change does: a detached partition keeps its rows, and the parent stops
returning them. Since v0.26.0 Ptah rates that statement destructive too
([stokaro/ptah#5741](https://github.com/stokaro/ptah/pull/5741)); earlier
releases rate it a warning. A bound change stays
a warning because both statements run in one transaction, and an `ATTACH` the
bound refuses rolls the `DETACH` back. Under `transactionMode: none` they commit
one at a time, and a refused `ATTACH` leaves the partition detached. On MySQL,
Ptah replaces the index that backs a foreign key with one statement,
``ALTER TABLE `c` DROP INDEX `c_fk`, ADD CONSTRAINT `u` UNIQUE (`pid`)``, and
rates it safe, at v0.26.0 as at v0.23.0; its `DROP` makes it destructive here, so `apply: Always` asks for
`allowDestructive` and an approval. Where that
rating is higher than Ptah's, the line says whose each one is, because Ptah's
reason still explains the lower one. It names this
plugin rather than the operator for the reason the `Privileges` line does: the
plugin and the manager that published the plan are separate builds.

```text
Statement 1 of 1: destructive as this plugin reads it; Ptah rated it safe (does not remove data or tighten constraints)
ALTER TABLE "public"."customers" ALTER COLUMN "email" DROP NOT NULL;
```

Since v0.30.0 Ptah can write a note into a plan, about something it found and
did not plan, such as a change it leaves to a person
([stokaro/ptah#6165](https://github.com/stokaro/ptah/pull/6165)). A plan with
notes adds a `Notes:` line that counts them, and prints each one on a line of
its own, before the statement Ptah placed it in front of, or after the last.
A note is not SQL, and `-o sql` leaves it out; it is part of the plan's bytes,
which the content digest and an approval cover.

```text
Note: WARNING: Generated column public.tasks.code changed, but ALTER COLUMN SET EXPRESSION requires target capability alter_generated_column_expression, unavailable on this target (PostgreSQL added it in 17); manual migration required.
```

A type change that keeps fewer digits after the point, or less of a time, or
that converts a value another way, is listed under `roundings` in the plan:
Ptah read the table's rows when it planned the change and found no value it
would alter. A plan with roundings adds a `Roundings:` line that counts them,
and prints each one on a line of its own before the statements, with the table,
the column, the type the database held and the type the plan converts it to.
The Apply reads those rows again and refuses with `rounded-values` while one
holds a value the change would alter. A rounding is not SQL, and `-o sql`
leaves it out.

```text
Rounding 1 of 1: table public.events, column happened_at, from timestamp(6) without time zone to timestamp(0) without time zone
```

A plan of notes and no statement is never published: the schema reads
`DifferenceNotPlannable`, as
[A difference Ptah cannot plan](../../troubleshoot/condition-reasons/#a-difference-ptah-cannot-plan)
says.

`Privileges` names the kinds of authority the plan records, or says `none`. A
plan that records any waited for an approval even under `apply: Always`, and
[Plans that change privileges](../../reference/plans-and-approvals/#privilege-changes)
says what each kind covers. A kind the plugin reads in the SQL that the plan
does not record is listed after them, marked `(read by this plugin, not
recorded)`: the plugin and the manager that published the plan are different
builds, and the manager did not hold the plan for it.

`-o sql` prints the statements of a plan this plugin reads whole, in the order
the plan holds them, each terminated once, with no line above them: it is the
format a script reads and a reviewer diffs. Nothing is re-split on a semicolon: a statement may carry one
inside a string, a comment or a function body.

`-o json` prints the stored plan document byte for byte, so what you save still
matches the content digest printed above it. It is the executable plan, not the
Kubernetes object, so it carries no `Source` line: the source is recorded on the
plan object, in `spec.source` or `spec.artifactDigest`:

```sh
kubectl ptah plan storefront --applied -n application -o json > plan.json
```

A plan a newer Ptah wrote can carry fields this plugin does not read. `kubectl
ptah plan` still shows it, under a line that names them, and prints no value of
theirs:

```text
Unread fields:  provider_options, statements[].inputs (a newer Ptah wrote them and this plugin does not read them; read this plan with a plugin at the operator's version before you approve it)
```

`-o sql` and `-o json` exit `1` on such a plan and print nothing. A program takes
what they print for the whole plan, and a plan with an unread field can run
differently from what its statements suggest, so a pipe into a database must not
get them. `kubectl ptah approve` exits `1` too and approves nothing: an approval is
a decision about the whole document, so move the plugin to the operator's version
to approve this plan.
[API compatibility](../../support/api-compatibility/#what-a-display-read-of-a-stored-plan-covers)
says what this covers.

Diagnostics go to standard error. Nothing reaches standard output until every
check has held, so a plan whose last chunk is corrupt leaves you with an error
rather than half its SQL.

Exit status: `0` printed, approved, changed, reached or installed, `1` could not
read or verify, or Helm did not install or render, `2` the command line, `3`
nothing stored to print, approve, change, acknowledge or wait on, or no such
realm (`kubectl ptah realm` still prints the resources that name it). The commands
that write add `4` nothing approved or changed (the plan or the spec changed,
the operator would not admit an approval now, the fingerprint given is not the
current plan's, you declined, the resource was deleted and created again,
set-source met a source that is not an OCI artifact, an Apply running, or a
source another writer changed after it was read, settle met a schema that has
not stopped on a moved target, a stop that prints no value, or a value that no
longer matches, or acknowledge met a run other than the one `--operation` names
or a migration being deleted), `5` refused by RBAC or the API server, and `6`
sent with no answer: the approval, the acknowledgment or the change may have
been stored. A wait adds `7` timed out and `8` the resource will not reach the
target, the read `refresh --wait` asked for ended at `Blocked`, or the operator
answered an acknowledgment `Stale`.

## Where a schema stands {#schema}

A plan is what the operator would run. It does not say what the operator saw,
and a converged schema has no plan at all, which is exactly when you want to
know what the last reading found.

```sh
kubectl ptah schema storefront -n application
```

```text
Schema:               application/storefront
Phase:                AwaitingApproval
Ready:                False, AwaitingApproval: Plan is waiting for approval
Policy:               apply OnApproval, allowDestructive true, driftSeverity all
Source:               OCI oci://registry.example/acme/storefront:v2
Artifact:             oci://registry.example/acme/storefront@sha256:...
Verified:             true
Observed:             2026-09-16T06:00:00Z
Drift:                6 in 3 categories, highest destructive
Reference data:       2 to insert, 1 to update, 3 to delete
  data_rows_deleted                       3  destructive
  data_rows_inserted                      2  safe
  data_rows_updated                       1  destructive

Plan ptah-plan-4b44084123f0958600629632, 4 statements, stored 2026-09-16T06:01:00Z
  computed from the content resolved now
  destructive
  not approved
  ApprovalRequired: True, Waiting: Create an approval bound to the current plan fingerprint

Approvals, newest first:
  storefront-v2
    approved by alice@example.com at 2026-09-15T17:02:00Z
    plan ptah-plan-0f6e1d2c3b4a59687706f5e4, not the current plan
    TYPE      STATUS  REASON               SINCE                 MESSAGE
    Accepted  False   PlanNoLongerCurrent  2026-09-16T06:00:00Z  The approved plan no longer matches the current database state
    Stale     True    PlanNoLongerCurrent  2026-09-16T06:00:00Z  The approved plan no longer matches the current database state

Conditions:
  TYPE                  STATUS  REASON            SINCE                 MESSAGE
  EngineSupported       True    SupportedEngine   2026-09-16T06:00:00Z  Database engine "PostgreSQL" is supported
  Ready                 False   AwaitingApproval  2026-09-16T06:01:00Z  Plan is waiting for approval
  ReconciliationFailed  False   Succeeded         2026-09-16T06:00:00Z  The latest operation completed
  ArtifactResolved      True    DigestPinned      2026-09-16T06:00:00Z  Desired OCI reference resolved to immutable content
  ArtifactVerified      True    PolicySatisfied   2026-09-16T06:00:00Z  Artifact type and verification policy were satisfied
  DatabaseReachable     True    Observed          2026-09-16T06:00:00Z  Database schema was observed
  DriftDetected         True    ScopedChanges     2026-09-16T06:00:00Z  Managed scope requires 4 schema statements; highest severity destructive
  InSync                False   ScopedChanges     2026-09-16T06:00:00Z  The authoritative managed scope differs from the verified artifact
  ApprovalRequired      True    Waiting           2026-09-16T06:01:00Z  Create an approval bound to the current plan fingerprint
  PlanReady             True    Published         2026-09-16T06:01:00Z  Exact plan bytes are stored in immutable chunks
  Suspended             False   Active            2026-09-16T06:00:00Z  Reconciliation is active
  Applying              False   JobCompleted      2026-09-16T06:00:00Z  Apply Job completed; convergence observation is pending (written for generation 1)

kubectl ptah plan storefront -n application prints the SQL this plan holds.
kubectl events -n application --for ptahschema/storefront prints its Events.
```

The lines under `Phase` say why the schema is where it is, in the controller's
own words. `Ready` comes first, whatever its status, because its reason is the
one that names what holds the schema; a `Blocked`, `Suspended` or
`ReconciliationFailed` condition that is `True` follows it. `Policy` is what
`spec.policy` asks for now, by the names of the fields you would edit, and
`Protected tables` follows it when the spec fences any. `Suspend: requested`
appears when `spec.suspend` is set, apart from the `Suspended` condition that
says whether the controller has acted on it. `Status for` appears when the
status was written for an older generation of the spec than the one stored.

Under the plan, `ApprovalRequired` is the controller's verdict on that plan, in
either status: `True` waits for an approval and its message says what to
create, and `False` needs none or is refused by the policy. A destructive plan
under `allowDestructive: false` reads:

```text
Phase:                Blocked
Ready:                False, PolicyBlocked: Plan is blocked by destructive-change policy
Policy:               apply OnApproval, allowDestructive false, driftSeverity all
...
Plan ptah-plan-4b44084123f0958600629632, 4 statements, stored 2026-09-16T06:01:00Z
  destructive
  not approved
  ApprovalRequired: False, DestructiveChangesDisabled: Plan contains destructive changes and policy disallows them; read them with kubectl ptah plan, then either narrow the desired schema or set spec.policy.allowDestructive
```

`Approvals` lists the `PtahSchemaApproval` objects that name this schema by
name and UID, newest first. It shows the five newest and, when there are more,
how many, and the [`kubectl ptah history`](#history) command that lists them all.
Each shows the identity admission stamped on it, the plan it names and whether
that is the current plan or the one the last confirmed apply ran, and every
condition the controller wrote on it -- `Accepted`, `Consumed` and `Stale`,
with the reason and the message. An approval of an earlier plan stays
listed, so why it was not used, or what it was used for, is still there to read
after the plan changed. `kubectl describe ptahschemaapproval <name>` shows one
approval whole.

`Conditions` is every condition the status carries, with the time its status
last changed and its message, including the ones that report nothing wrong:
`Suspended False Active` is a schema nobody suspended, and
`Applying False JobCompleted` is an Apply that finished and is waiting for the
observation that proves it. A condition written for an older generation of the
spec says so after its message.

The last lines name the commands for what this one does not print: the plan's
SQL, and the schema's Events, which `kubectl events` reads and follows with
`--watch`.

`Observed: not yet` and `Drift: none` are different answers. The first is a
schema nothing has read; the second is a database that matches its declaration
as far as the login can read it, which on MySQL
[leaves some objects out](../../support/databases/#what-the-login-cannot-see).

A read that found no drift and could not decide some declared objects prints
`Drift: none found; 1 declared object undecided`, then the `undecided`
finding. Ptah did not look at those objects, so the line does not say the
database matches; the `Ready` condition names each object and Ptah's reason
([`DriftUndecided`](../../troubleshoot/condition-reasons/#a-declared-object-ptah-could-not-decide)).

A change the drift report has no category for prints
`Drift: found, in no category the report counts; the plan says what changes`.
The report saw a difference and counted nothing, so there is no count and no
severity to show; the plan below names the privilege kinds it changes.

### Where the content came from {#source}

The source lines say where the schema's content came from: the kind of
source and where it is, what was asked of it, what it resolved to, and the
digest of the files read. An OCI source prints `Source: OCI` with the
reference the resolution answered, a tag or a digest, then `Artifact`, the
reference pinned to the digest it resolved to, and `Verified` once its
verification policy accepted it. Every address on these lines is printed
without user information, a query or a fragment, so a line can be pasted into
a ticket. An OCI reference that does not parse once those are left out is not
printed, and `Source: OCI` then names the repository the artifact is in. A
schema read from a ConfigMap, a Git repository, an HTTPS download or an S3
object prints its source in place of the `Artifact` line:

```text
Source:               Git https://git.example.com/acme/storefront.git
Ref:                  branch main
Path:                 db/schema.sql
Commit:               3f1c2b0a9d8e7f6a5b4c3d2e1f0a9b8c7d6e5f4a
Content:              sha256:...
Source policy:        sha256:...
```

`Content` is the digest of the selected files, the content a plan computed
from them is bound to. A ConfigMap source prints `Source: ConfigMap` with the
ConfigMap's name, then `Revision`, the UID and `resourceVersion` of the object
that was read, `File`, the one file the schema reads, and `Snapshot`, the copy
every operation reads. A ConfigMap deleted and created again under the same
name has another UID, and a plan bound to the first one is not a plan of the
second. An HTTPS source prints `Source: HTTPS` with the URL, then `Format`,
`Path` and `Download`, the digest the bytes were held to. An S3 source prints
`Source: S3 s3://<bucket>/<key>`, then `Endpoint`, `Region`, `Version`, the
version every operation reads and empty for a bucket that keeps none,
`Format`, `Path` and `Object`, the digest the object's bytes were held to.
`Source policy` appears only when the resource names one.

The plan's first line under its name says which content it was computed from,
measured the way the operator measures the source before it runs the plan: the
kind of source, the object read, the content digest and the source policy.
`computed from the content resolved now` is the content the source lines
above name. For an OCI artifact the operator also compares the verification
policy, which this line does not, so after that policy changes a plan can read
`computed from the content resolved now` and still be refused an approval.
Anything else names the first difference:

```text
  computed from other content of the same Git source, sha256:...
  computed from the same content, read from another repository or path
  computed from another OCI artifact, sha256:...
  computed from the content resolved now, checked against another source policy
```

`Applied source` says the same of the plan the last confirmed apply ran, so
`Applied source: another OCI artifact, sha256:...` is a database that holds
content the source no longer resolves to. It is absent when the status records
neither an artifact nor a source for that apply.

When the last read or verification of the source failed, `Source failure`
says why, after the source lines:

```text
Source failure:       ResolveFailed: source refused: the source policy refuses this source: allowedGitHosts does not name git.example.com
```

It reads the conditions. A Resolve that failed sets `ArtifactResolved` to
`ResolveFailed` when nothing was resolved before, or to `RefreshFailed` when
the source lines still show the content resolved before it, whatever stopped
the Resolve. The line prints that reason with the message of
`ReconciliationFailed` when its reason is `OperationFailed` or
`ConfigurationError` and the message names no init container, or names one
that reads the source. A Resolve stopped by the step that installs the runner,
or refused by a runner of another protocol (`RunnerProtocolMismatch`), prints
no such line. While `ReconciliationFailed` does not hold, the line prints
`ArtifactResolved`'s own message.

An Observe or a Plan fetches the resolved content again in an init container,
and one that stopped there prints `OperationFailed` with the message that
names the step. An Apply stopped there prints no such line: it ends
uncertain, with `ApplyOutcomeUnknown` and a message that starts `apply result
is uncertain:`, and the read that settles it meets the same step and prints
it. An OCI artifact a verification policy refused prints `PolicyRefused` with
the refusal. A failure of anything else, a database that refused the login for
instance, prints no such line.
[Condition reasons](../../troubleshoot/condition-reasons/#a-source-access-refused-before-the-fetch)
lists the messages a refused fetch writes.

`-o json` carries the same under `source`, `sourceFailure`, and `origin` on
`plan` and `applied`, with `resolved` true where the content is the content
resolved now.

### The reference-data line {#reference-data}

`Reference data` is how far the declared rows sit from the database, in counts:
how many rows the declaration has and the database is missing, how many the
database holds with a different value in a managed column, and how many it
holds that the declaration no longer has.

It carries no key, no column name and no value. Which rows those are is in the
plan, and a data plan contains values, so reading one is data access.

The line appears only when the observation carried a reference-data category. A
schema that declares no rows says nothing here, rather than reporting three
zeroes about a comparison that never ran.

`-o json` prints the same view as a document, including `referenceData`,
`policy`, `approvals` and every condition with its `observedGeneration` and
`lastTransitionTime`, for a script that wants them without parsing text.

Reading a schema needs `get` on `ptahschemas` in the namespace and nothing
else: no plan object, no ConfigMap, and no Secret. Listing its approvals needs
`list` on `ptahschemaapprovals` as well, and that is optional. Without it the
command still prints the schema, says in one line that the approvals are not
shown because listing them is forbidden, and exits 0; `-o json` carries the
same answer as `approvalsUnreadable`, in place of `approvals`.

### Every status field the plugin knows {#details}

```sh
kubectl ptah schema storefront -n application --details
kubectl ptah migration orders -n application --details
```

`--details` prints the view and then every record of the status the view
summarizes or leaves out, each with every field it holds, labeled by the name
the [API reference](../../reference/ptahschema/) lists it under, in words:
`jobUID` reads `Job UID`. A field the record leaves unset is not printed. It
reads the same object as the view and nothing more, so it needs the same `get`.
The plugin decodes the status into the API version it was built with, so these
are the fields that version knows: a field a newer operator added to the
stored object is not printed, and `kubectl get -o yaml` shows it.

`Status` is the status's own fields: the generation it was written for, the
phase, when it reads next, and for a schema when it last attempted a read and
last succeeded. `Read requested` says whether the read `kubectl ptah refresh` asked for
has been answered.

`Active operation` is the operation the resource has claimed. A claim names its
Job before it creates it, and the details say what the claim knows of that Job.
A claim that records the Job's UID has confirmed it; a Job of that name with
another UID is not this one. An Apply, a Plan, and an Observe that proves an
Apply mark the claim before their one create, so with no UID they say whether
that create was attempted or the Job is not created yet. A claim of any other
kind (a Resolve, a Verify, an ordinary Observe, a migration's History) has no
such mark, and with no UID its Job may exist, created by a pass that could not
read it back, so the details say only that it is not confirmed yet. A
migration's attempt that has not dispatched names the time it is not
dispatched before, the delay the attempt before it asked for.
`Active operation: none` is a resource that has claimed nothing.

A schema's `Pending proof` is an Apply that ended and the reading of the
database that proves it, still owed. It keeps the Apply's own result,
`ApplySucceeded` or `OutcomeUnknown`, apart from that verdict, names the time
the database is not read for it before, while the Apply's Pod could still run,
and on a suspended schema says that suspension does not end it. `Lock release` is a database
Lease the operation held that is still to be handed back, and
`Binding retirement` the cleanup an execution-binding change still owes.

A migration's details add `History read`, the revision table as the operator
last read it with its newest rows, which is the database's record and not the
operator's journal, and `Last run`, `Unresolved run` and `Settled run` each
whole. A settled run says whether a reading of the database settled it or a
person's acknowledgment did, which is a statement that the run is accounted for
and not proof that the data is correct.

With `-o json`, `--details` adds `details.status`, the status as the plugin
decodes it, field for field, and `details.readRequested`, the annotation it
answers. Without the flag neither the text nor the JSON changes.

## A migration, not a plan {#migration}

A `PtahMigration` runs SQL that is already written. There is no generated plan
to print: the statements live in the artifact, and what the operator publishes
is which versions it would run, against which reading of the database's own
history.

```sh
kubectl ptah migration orders -n application
```

```text
Migration:            application/orders
Phase:                AwaitingApproval
Ready:                False, AwaitingApproval: The plan is waiting for the approval its policy requires
Policy:               apply OnApproval
Source:               OCI oci://registry.example/acme/orders-migrations
Artifact:             oci://registry.example/acme/orders-migrations@sha256:...
Spec reference:       oci://registry.example/acme/orders-migrations:v3
History read:         2026-08-30T12:00:00Z
Current version:      2
Applied:              2
Pending:              1

Last run:             Applied, started 2026-08-28T12:00:00Z, finished 2026-08-28T12:01:00Z
  Job:                ptah-m-apply-orders-6f1c2d3e4a5b6c7d, UID 0b7e6c1a-9d2f-4e3b-8a5c-1f2e3d4c5b6a
  Operation:          sha256:...
  Plan:               ptah-mplan-fedcba9876543210fedcba98, fingerprint sha256:...
  Source:             another OCI artifact, sha256:...
  Authorized:         approval orders-approve-2 (UID 7c1d2e3f-4a5b-4c6d-8e7f-0a1b2c3d4e5f) by alice@example.com at 2026-08-28T11:59:00Z
  Read back:          InSync at version 2, 2026-08-28T12:01:20Z
  Versions:           2

Plan ptah-mplan-0123456789abcdef01234567, 1 migration from version 2:
  3                    add the orders index
  computed from the content resolved now
  ApprovalRequired: True, AwaitingApproval: 1 planned migration needs an approval naming this plan

Approvals: none

Run acknowledgments: none

Conditions:
  TYPE              STATUS  REASON            SINCE                 MESSAGE
  Progressing       False   AwaitingApproval  2026-08-30T12:00:00Z  Nothing runs until a person writes the approval
  ArtifactVerified  True    PolicySatisfied   2026-08-30T12:00:00Z  The resolved artifact satisfied its verification policy
  Blocked           False   HistoryMatched    2026-08-30T12:00:00Z  The history continues this artifact
  Ready             False   AwaitingApproval  2026-08-30T12:00:00Z  The plan is waiting for the approval its policy requires
  ApprovalRequired  True    AwaitingApproval  2026-08-30T12:00:00Z  1 planned migration needs an approval naming this plan

kubectl events -n application --for ptahmigration/orders prints its Events.
```

The lines under `Phase` and the plan's `ApprovalRequired` line read as they do
for a schema. `Policy` is `spec.policy.apply`.

The source lines, the plan's `computed from` line and `Source failure` read as
they do [for a schema](#source), with two differences. A migration's status
records no requested reference, so `Source: OCI` names the repository the
artifact is in, and `Spec reference` the reference the spec asks for now,
when it is not the artifact's own. Nothing records which reference the
artifact answered: after the spec moves to another reference, `Artifact` and
a plan `computed from the content resolved now` stay the earlier reference's
until a Resolve of the new one succeeds, and `Status for` need not say so,
since the claim of that Resolve records the new generation. `Source failure`
says when that Resolve failed.

And a migration has no `ArtifactResolved` condition. `Source failure` reads
`Progressing` with `OperationFailed`: while a Resolve that failed is tried
again, unless the step that installs the runner stopped it; while a Verify or
a History read that stopped in a step that fetches or checks the source is;
and when the controller refused the source before it started an operation,
such as a missing ConfigMap or a source a source policy refuses. An Apply
stopped in such a step ends as a run nobody accounted for, and prints no such
line. It also appears when a verification policy refused the artifact.

The `Source` line under `Last run` says which content the run carried out,
measured against the source resolved now, so a run of an earlier release
reads `another OCI artifact`. `-o json` carries these as
`artifact.specReference`, `sourceFailure`, and as `origin` on `plan` and
`lastRun`.

`Last run` is the most recent execution: its outcome, when it started and
finished, the Job it ran as by name and UID, the Apply claim it ran under, the
plan it carried out, the approval or the policy that allowed it, what the first
reading after it found, the versions it applied, where it stopped when a statement
failed there, and its message. The UID is what tells a later Job under the same
name apart from this one. A run an operator older than 0.2.10 recorded names none
of the claim, the plan, the authorization or the reading, and a run dispatched by
one and recorded after an upgrade names its approval without the approver: the
view leaves out what the record does not hold.

`-o json` also carries the database under `targetIdentityDigest`, as the run's result
named it. A run that left no result names none, since it may have run nowhere, or
against what its Secret held by then. No reading is recorded on such a run, so it has
no `Read back` line.

A run that ended `Partial` or `Unknown` is also recorded as unresolved, and the
view prints that record as a block of its own, because it is a hold and not an
outcome: while it stands no plan is published and no Apply is dispatched,
whatever the last run and the conditions say, and the reads that could clear it
go on. Here the dispatched Job went missing:

```text
Last run:             Unknown, started 2026-09-30T06:30:36Z, finished 2026-09-30T06:30:43Z
  Job:                ptah-m-apply-orders-04d370d4ccc65a4c, UID 2cde010b-1e46-46af-a3fb-35a75edacc7f
  Message:            the dispatched Apply Job is missing and will not be recreated

Unresolved run:       Unknown, recorded 2026-09-30T06:30:43Z
  Operation:          sha256:9d8a95ebef8319572f9c4f38853a5a4815316e07f83f56865f9f7cab742dcded
  Job:                ptah-m-apply-orders-04d370d4ccc65a4c, UID 2cde010b-1e46-46af-a3fb-35a75edacc7f
  Plan:               ptah-mplan-8f517ba4f0200f2a4e095b65, UID 04800e23-c41a-40ff-9745-c77de45237b1
  Database:           sha256:dd3598d94799d326af49fb6f455ea24c3959af067ca4cff5219f1987480e4abd (target identity digest)
  While this record stands no plan is published and no Apply is dispatched;
  resolve, verify and the history read go on.
  The database is the one the run named or, where it named none, the one its
  plan was computed against. The runner starts nothing against a database
  other than its plan's, so the run changed this one or none. A reader who
  inspects another database, such as a replica or a restored copy, finds
  nothing wrong and settles a record that was telling the truth.
  Establish what the run did there first. A history read of that database that
  finds nothing of the artifact left to apply clears the record by itself. If
  the database is accounted for and still has work pending, acknowledge the
  operation above as yourself:
    kubectl ptah acknowledge migration/orders -n application \
      --operation sha256:9d8a95ebef8319572f9c4f38853a5a4815316e07f83f56865f9f7cab742dcded
  The operations guide has the procedure, under "A migration run nobody
  accounted for".
```

It names the attempt, the Job, the plan the run was carrying out and the
database it addressed. That database is the one the run named or, where it
named none, the one its plan was computed against. It is the only database the
run can have changed, because the runner refuses an Apply whose URL names
another target before Ptah starts. The `Database` line says `of its plan`
where the record of that same run names none. A resource that is suspended,
or refused for its engine or its realm, never reaches the history read that
would clear the record, and the block says so; an acknowledgment still settles
it. The block ends with the command that acknowledges the run, bound to the
operation printed here and printed whole so it can be copied, and with where
the operations guide has the procedure:
[A migration run nobody accounted for](../operations/#a-migration-run-nobody-accounted-for).
[`kubectl ptah acknowledge`](../operations/#clear-unresolved-run) reads the
migration UID itself, and writes nothing if the resource records another run
by then. Nothing in the view offers a retry, because the operator never makes
one. Once the record is settled,
`Settled run` says by what and, for an acknowledgment, by whom.

`Approvals` lists the `PtahMigrationApproval` objects that name this migration,
the way the schema view lists its approvals. A migration approval carries only
`Consumed`, written when its plan is dispatched, or `Stale`, written when a read
ended anywhere but that plan, so one with no condition says just that; whether
the plan it names is the current one is printed beside it,
and whether it matches that plan is the migration's own `ApprovalRequired`.
`Run acknowledgments` lists the `PtahMigrationRunAcknowledgment` objects, each
with the operation it names, marked when that is the unresolved run, and its
`Consumed` or `Stale` condition.

A ConfigMap, Git, HTTPS or S3 source prints the same lines as
[`kubectl ptah schema`](#schema) in place of `Artifact`.

`-o json` prints the same view as a document, for a script that wants the
pending count, the last run's outcome and Job, or the unresolved run without
parsing text. `--details` adds every status field the plugin knows, the
operation claimed and the revision rows among them: [Every status field the
plugin knows](#details).

What it never prints is SQL or a table row. A migration plan records versions,
repeatable migrations, descriptions and checksums; reading the statements means
reading the artifact, which this command does not fetch. The same is true of reference data: a row
this operator writes is never printed back to you here, in the status, or in an
Event.

Three states are worth recognizing in the output:

- **Dirty** -- a failed or interrupted run left a revision row behind. Nothing
  applies while one exists, and the operator never removes it.
- **Modified** -- an applied migration's file no longer accounts for it, and the
  versions are listed. This is the refusal a versioned workflow exists to make.
- **Last run: Partial** -- a migration committed some of its statements and not
  the rest. Retrying the file would run them twice, so the operator stops,
  records the run under **Unresolved run**, and the recovery is yours to
  choose.

Reading a migration needs `get` on `ptahmigrations` and `ptahmigrationplans` in
the namespace, and nothing else -- no chunk, because a migration plan stores no
SQL of its own. Listing its approvals and run acknowledgments needs `list` on
`ptahmigrationapprovals` and `ptahmigrationrunacknowledgments`, optional the
same way as for a schema: a list the reader may not read is one line saying so,
and the command still exits 0.

## What a resource kept of its past {#history}

```sh
kubectl ptah history schema/storefront -n application
kubectl ptah history migration/orders -n application
```

`history` prints the lifecycle journal the resource's status keeps, in the
order the operator recorded it, then every approval and, for a migration, every
run acknowledgment that names the resource by name and UID, oldest first. It
takes the same `-n`, `--context`, `--kubeconfig` and `--timeout` as the views,
and `-o json` prints the same view as a document: each entry as the status holds
it, with what the command found beside it.

A migration whose second run ended `Partial`, read three times without reaching
its database, and was then acknowledged reads, in part:

```text
History of:           ptahmigration/orders in namespace application
UID:                  orders-uid
Created:              2026-11-10T08:59:55Z
Journal:              9 entries, complete since 2026-11-10T09:00:00Z
...
2026-11-10T09:12:00Z  RunFinished, Partial
  Started:            2026-11-10T09:11:00Z, 1m before it ended
  Operation:          sha256:2222222222222222222222222222222222222222222222222222222222222222
  Plan:               ptah-mplan-orders-2, UID plan-2-uid, fingerprint sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb (stored)
  Authorized:         an approval
  Approval:           orders-approval-2, UID approval-2-uid (no longer stored)
  Approver:           bob@example.com
  Job:                ptah-m-apply-orders-2, UID job-2-uid
  Versions applied:   1
  Stopped at:         version 5, statement 2 of 3, SQLSTATE 23505
2026-11-10T09:15:00Z  OperationFailed, History, DatabaseUnreachable
  Attempts:           3 in a row, the last at 2026-11-10T09:25:00Z
2026-11-10T09:40:00Z  RunAcknowledged, Partial
  Operation:          sha256:2222222222222222222222222222222222222222222222222222222222222222
  Plan:               ptah-mplan-orders-2, UID plan-2-uid (stored)
  Job:                ptah-m-apply-orders-2, UID job-2-uid
  Acknowledgment:     orders-run-2-accounted (stored)
  Acknowledged by:    carol@example.com
  Settled:            by a person's statement that the run is accounted for, not by a reading of the database
...
```

`Journal` says how many entries the status holds and from when the journal is
complete, its `coveredSince`. The journal is bounded, and
[the lifecycle journal](../../reference/reconciliation/#the-lifecycle-journal)
says by what. An event before `coveredSince` may be missing. Entries dated
before it are ones the bounds keep, the plan nothing has carried out yet and its
newest approval, or ones dated by a time their status carried from before the
journal began, as the first journal written after an upgrade from a release
before 0.2.7 can be; such an entry is marked
`(dated before the journal's coverage begins)`. `Journal: none` is a status with
no journal at all, as a manager before 0.2.7 wrote it or as one nobody has
written yet, and `Journal: no entries` is a journal that has recorded nothing.

The heading of an entry is its time, its type and how it ended, or for
`OperationFailed` which operation failed and the condition reason. Failures with
the same operation and reason in a row are one entry, and `Attempts` says how
many and when the last one was. On a migration, `Operation` is the Apply claim:
the `RunFinished`, `Verified` and `RunAcknowledged` entries of one run carry the
same one. On a schema it is the Apply claim too, on `ApplyFinished` and on the
`Verified` entry of the reading after it. `Job: none confirmed` on either end of
an execution says its claim named a Job the API server never confirmed it
created, and `Stopped at` on a schema's `ApplyFinished` names the statement the
Apply stopped at, out of how many, and the code the database answered with.

Every entry is printed as it was recorded. The command does not merge two
entries that record the same event, and does not fill in what an entry lacks.
An entry a release before 0.2.10 wrote names no approval UID and no operation,
and says that it is therefore joined to nothing that holds the name today. A
schema's `ApplyFinished` or `Verified` that a release before 0.2.11 wrote names
no operation and prints no `Operation` line.

`(stored)` and `(no longer stored)` say whether the plan, approval or
acknowledgment an entry names is still in the namespace. A plan counts only if
this resource, by its UID, owns it; an approval only by the UID the entry
recorded; an acknowledgment only by its name and the run's operation. An entry
that recorded too little to tell carries no mark, and neither does one whose
list you may not read or that failed: a line under the header, or in place of
the decisions, says which list and why, and the rest still prints.

`Settled` on a `RunAcknowledged` entry, and the line under each acknowledgment,
say what an acknowledgment is: a person's statement that the run is accounted
for. It is not a reading of the database, and not proof that the data is
correct.

`Proof` on a schema's `ApplyFinished` entry says where the verdict on that Apply
is, since the Apply's own outcome is not it: the `Verified` entry of its plan
that follows it, with how that reading ended; `still owed` where none follows
and `status.pendingObservation` still owes the reading; or `not in the journal`
where neither holds, as when the journal began between the Apply and its proof.
Where both the Apply and the reading name an operation, they join only under the
same one, and so does the reading `status.pendingObservation` still owes.
The JSON carries the same as `proof`.

The decisions after the journal are every approval and acknowledgment the
namespace still stores for this resource, with what admission stamped on each
and every condition the controller wrote on it. One of a resource that was
deleted and created again under the same name is not listed: it names the
predecessor's UID.

What `history` does not print is the database's revision table, which
[`kubectl ptah migration`](#migration) summarizes as its history read, or the
resource's Events, which `kubectl events` prints for about an hour. The journal
is the operator's own record and not an audit archive: a record that has to
outlive its bounds, or the cluster, is the API server's audit log kept outside
it, if its audit policy records writes to these kinds.

## What it needs to be allowed to do

Reading a plan is reading three kinds of object in one namespace, all of them
this operator's, through one rule. No Secret, no ConfigMap, no Pod log, no
`pods/exec`, no Job, and nothing cluster-wide:

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: ptah-plan-reader
  namespace: application
rules:
  - apiGroups: [operator.ptah.run]
    resources: [ptahschemas, ptahschemaplans, ptahschemaplanchunks]
    verbs: [get]
```

The rule names no object, so it reads the next plan as well as this one.
`examples/approver-plan-reader-role.yaml` is the same Role with a binding, and
the chart's approver ClusterRole carries the same read.

`kubectl ptah schema`, `migration` and `history` also list the approvals and
run acknowledgments that name a resource, when the reader may. That is one more
rule, and an optional one; a reader without it gets everything else:

```yaml
  - apiGroups: [operator.ptah.run]
    resources: [ptahschemaapprovals, ptahmigrationapprovals, ptahmigrationrunacknowledgments]
    verbs: [list]
```

The chart's approver ClusterRole and `examples/diagnostic-reader-role.yaml`
carry it.

`kubectl ptah history` needs `get` on the resource and nothing else. It also
lists the plans of the resource's kind, to say whether each plan an entry names
is still stored; that is `list`, optional the same way, and it reads no chunk:

```yaml
  - apiGroups: [operator.ptah.run]
    resources: [ptahschemaplans, ptahmigrationplans]
    verbs: [list]
```

The chart's approver ClusterRole and `examples/diagnostic-reader-role.yaml`
carry this one too.

`kubectl ptah approve` reads the resource and its current plan with `get`,
and for a schema the plan's chunks too, to show the SQL. It lists no
approvals, and gets one only to say what holds a name `--name` asked for that
is already taken. It creates the approval as you, so it needs `create` on
`ptahschemaapprovals` or `ptahmigrationapprovals` as well. The chart's approver
ClusterRole carries both.

:::caution
The command reads the plan chunks as you, so granting it means granting
`get` on `ptahschemaplanchunks`. The chunks are not secret and base64 is not
protection: anyone who can read them can read the SQL, with or without this
plugin. That is why the database URL is in a Secret and the plan is not.
:::

`kubectl ptah acknowledge` reads the migration with `get` and creates the
acknowledgment of its unresolved run as you, so it needs `get` on
`ptahmigrations` and `create` on `ptahmigrationrunacknowledgments`. With
`--wait` it reads the acknowledgment it created, with `get` on
`ptahmigrationrunacknowledgments`, and the migration again. It gets an existing
acknowledgment only to say what holds a name `--name` asked for that is already
taken. The chart's approver ClusterRole carries all of it:

```yaml
  - apiGroups: [operator.ptah.run]
    resources: [ptahmigrations, ptahmigrationrunacknowledgments]
    verbs: [get]
  - apiGroups: [operator.ptah.run]
    resources: [ptahmigrationrunacknowledgments]
    verbs: [create]
```

`kubectl ptah suspend`, `resume`, `refresh`, `set-source` and `settle` read
the resource and patch it as you, so they need `get` and `patch` on
`ptahschemas` or `ptahmigrations`, and `settle` takes a schema only:

```yaml
  - apiGroups: [operator.ptah.run]
    resources: [ptahschemas, ptahmigrations]
    verbs: [get, patch]
```

RBAC grants `patch` on the whole object, not on one field: whoever may suspend
a resource or change its artifact may also edit the rest of its spec, with
`kubectl edit` or any other client. `examples/desired-state-author-role.yaml`
carries these verbs for the people who own desired state. The chart's approver ClusterRole does not, and
the read commands do not need them. `kubectl ptah wait` needs `get` on the
resource and nothing else. `approve --wait` reads the resource with the same
`get` approve already has, and for a migration the approval it stored, with the
`get` on `ptahmigrationapprovals` the approver ClusterRole grants; without that,
it waits on the resource alone.

`kubectl ptah realm` is an administrator's read. For a `PtahRealm` it needs
`get` on `ptahrealms`, which `examples/realm-administrator-role.yaml` grants,
and `list` on `ptahschemas` and `ptahmigrations` in each namespace the realm
lists, which is the whole census. `examples/realm-census-reader-role.yaml` is a
Role that grants that list; bind it in each of those namespaces:

```yaml
  - apiGroups: [operator.ptah.run]
    resources: [ptahschemas, ptahmigrations]
    verbs: [get, list]
```

A `list` across all namespaces is needed only to see the resources the realm
refuses outside the namespaces it lists, which count against nothing. Without
it, the plugin says such a resource may be missing. A namespace it cannot list
is named and the census is marked incomplete, and an incomplete census says
`Contested: yes` or `unknown`, never `no`, since a claimant it missed may
contest the realm. For a coordination key it needs `list` in the key's
namespace only. See
[A database more than one namespace manages](../operations/#a-database-more-than-one-namespace-manages).

`kubectl ptah install` creates CRDs, ClusterRoles, admission policies and the
release namespace through Helm, as you, so it needs cluster-admin. With
`--yaml` it reads no cluster and needs nothing.

## How the plan is stored

Worth knowing when you are diagnosing the store rather than reading a plan.

A plan document is split into 512 KiB chunks by bytes, up to 8 MiB in total.
The split is of the serialized document, so a boundary falls wherever 512 KiB
falls -- possibly inside a SQL string, inside a JSON escape, or inside a
multi-byte character. Each chunk is an immutable `PtahSchemaPlanChunk` the plan
owns; the plan's `spec.chunks` binds every one by name, index, size and digest,
`status.publishedChunks` by UID, and `spec.contentDigest` binds the whole
document.

A plan that was applied is also in the ConfigMaps its Apply Pod mounted: the
operator copies the chunks into immutable ConfigMaps of the same names just
before it creates the Apply Job, because the Pod holds no Kubernetes
credential and the kubelet mounts no custom resource. Those copies are
transport, not a second place to read a plan from, and a plan that was never
applied has none.

Reading one chunk on its own is therefore not reading a plan, and decoding
chunks by hand is reproducing bindings that already exist. The command does
what the operator does: read every chunk, check each against its binding,
concatenate in index order, check the whole against the content digest, and
only then parse.
