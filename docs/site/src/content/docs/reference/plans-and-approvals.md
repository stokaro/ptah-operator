---
title: Plans and approvals
description: What a plan binds itself to, how its bytes are stored, and what an approval authorizes.
---

A plan is the only thing an Apply may execute, and it is immutable in every
sense the operator can enforce. This page says what it binds, where its bytes
live, and what a decision about it covers. Reading a published plan is
[Read a plan](../../use/read-a-plan/).

## Immutable bindings

A plan is controller-created and immutable. Its fingerprint is what an approval
names, and what the controller recomputes from live inputs before an Apply may
run: a changed input produces a different plan rather than a changed one.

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
  accTitle: What a plan fingerprint binds
  accDescr: An OCI tag resolves to a digest, which a verification policy verifies. The plan fingerprint covers that policy and the inputs its box lists. An approval names the fingerprint, and Apply reconstructs and rehashes it.
  tag["OCI tag"] -->|resolve| digest["artifact digest"]
  digest -->|verify| policy["verification policy<br/>UID and digest"]
  policy --> plan["<b>plan fingerprint</b>, also over<br/>observed and desired state,<br/>spec.policy, coordination digest,<br/>route identity digest, execution<br/>binding epoch, controller-state<br/>version, Ptah version, executor,<br/>runner protocol, plan content digest"]
  plan --> approval["approval names the fingerprint"]
  approval --> apply["Apply reconstructs and rehashes"]
```

A schema plan fingerprint binds the plan contract version, the schema UID, the
plan content digest, the artifact digest, the coordination digest, the
credential-free route identity, the observed and desired state fingerprints,
the reconciliation policy, the verification policy UID and digest, the
execution binding epoch, the controller-state version, the Ptah version and
executor image, and the runner protocol version. It also binds what the
manager read out of the plan bytes: whether they are destructive, which kinds
of privilege they change, and how many statements they hold. The bytes alone
do not fix those -- a manager whose classifier reads a statement differently
derives different values from the same content -- and the approval and the
apply policy were decided on them. The schema *name* is not in it — a name can
be reused, so the UID is what identifies the resource.

A plan computed from a ConfigMap, Git, HTTPS or S3 source binds `spec.source`
in place of the artifact digest: the kind, a revision, the content digest of
the selected files, and the source policy they were checked against. The
revision is the ConfigMap's UID, for Git and HTTPS the SHA-256 of the URL and
the selected path, and for S3 the SHA-256 of the endpoint's authority, the
bucket, the key and the selected path, joined by newlines. An HTTPS plan does
not bind the download digest, so an archive published again as other bytes,
with the same selected files, keeps its plan and its approval once the spec
names the new digest; another URL, another path or other files make another
plan. An S3 plan binds neither the object digest, the version, the region nor
the credential Secret, and keeps its plan and approval the same way; another
endpoint, bucket, key or path, or other files, make another plan.

The manager that published the plan is not in it either. The plan records the
manager's image and revision and the runner image beside it, and a later
release of the manager computing the same plan finds the same fingerprint and
the same object. An approval names none of the three. So a manager release that
changes only them -- a patch or a security fix -- keeps every published plan
and every pending approval, and applies them, as long as it reads the plan bytes
the same way. Before it dispatches an Apply the manager decodes the stored plan
again with its own classifier, and a plan it reads differently is retired and
planned again under the new reading, which is a different fingerprint and
needs its own approval where the policy asks for one. What the runner enforces
is bound through the protocol version, which changes whenever that enforcement
does.

A migration plan fingerprint binds the same execution and target identity, and
instead of observed and desired state it binds the ordered sequence, each
migration's version, version key, checksum, checkpoint flag and transaction
mode, the history fingerprint it was computed against, and the version the
history stood at.

A migration plan may also carry `spec.driftAdvice`, the result of the drift
check its read ran for the reviewer. The fingerprint leaves it out, and no
approval or Apply reads it. It records what one dry run without the lock saw,
so it cannot stand for the schema at Apply time. The Apply runs its own check
under the migration lock. A later read that finds the same plan keeps its own
check in the PtahMigration's `status.latestDriftAdvice`, since the plan does
not change. The
[migrations guide](../../use/migrations/#drift-advice) describes each outcome.

Those two transaction modes are different statements and both are bound. The
one inside the sequence is what each file declares; the one inside the apply
policy is what `spec.policy.transactionMode` asks Ptah to do, and unset is its
own value there. Editing the second retires the plan and its approval, because
a sequence approved under one wrapping is a different execution under another.

Plan bytes are split into immutable `PtahSchemaPlanChunk` objects the plan
owns: at most sixteen chunks of at most 512 KiB, for a plan of at most 8 MiB,
with the chunk count derived from those two limits so storage cannot advertise
more capacity than the runner can execute. The plan status commits the
concrete chunk UIDs only after every chunk has been read back and verified,
and Apply checks names, UIDs, ordering, sizes, per-chunk hashes and the
complete hash before dispatching. Reading a plan takes one RBAC rule, `get` on
`ptahschemaplanchunks`, in the plan's namespace.

An Apply Pod holds no Kubernetes credential, and the kubelet mounts no custom
resource, so the Pod reads the plan through ConfigMaps instead. Just before it
creates the Apply Job, the operator writes one immutable ConfigMap per chunk,
under the chunk's name and owned by the plan, holding the bytes it has just
verified; the controller-write webhook admits one only while that Apply can
still be dispatched, and only with exactly the bytes the plan records. The
runner checks the whole document against `spec.contentDigest` before it runs
anything. A plan that never reaches an Apply is never written to a ConfigMap.

An approval names the plan by UID and by this fingerprint and repeats none of
the bindings: the fingerprint already names every one of them, and a plan is
immutable. Mutating admission stamps it with the authenticated username, UID,
groups, request UID and time — whatever a client writes in those fields is
replaced. Validating admission then reads the current schema, plan and
verification policy directly from the API server, and the controller performs
the same checks again before Apply.

## Declarative reference data

A declaration can name rows as well as tables. A plan for such a change
declares the row sets it touched in `managed_rows` and a `rows_fingerprint` --
schema, table, keys and column names, plus a digest, and no value. That summary
is what lets the operator bind a row-only change and report on it without
learning any of the data.

The statements in the same plan are a different matter. A plan carries the SQL
it would execute, and the SQL for a data change carries literal values, so the
plan bytes are data. They are stored in immutable `PtahSchemaPlanChunk` objects
and reconstructed by `kubectl ptah plan`: whoever may read a plan's chunks may
read the rows in it, and that is the access decision to make. A plan that was
applied is also in the ConfigMaps its Apply mounted, so read access to
ConfigMaps in the namespace is read access to the rows its applied plans
wrote. Nothing else carries a value: status, Events and the controller's log
never do, and neither does the Plan Pod's log any more. The runner seals the plan to the manager's own key before writing
that log, so what it carries on its way to the controller is ciphertext, not
the plan
([Pod logs carry a sealed plan](../../use/security/#pod-logs-carry-plans)).

Status carries counts by category — rows inserted, updated, deleted — with no
key, no column name and no value. A row-only change still retires a waiting
plan, because the row fingerprint is inside the bytes the content digest
covers.

`spec.policy.protectedTables` names tables the declarative path may not change.
A plan that would change a listed table is refused rather than rated, and the
refusal has no override: an approval, `allowDestructive` and a permissive
severity are all answers to "how risky is this", and naming a table here says
that no such answer exists for it. The resource goes to `Blocked` with
reason `ProtectedTable` on `PlanReady`, `InSync` and `Ready`, no failure is
recorded, no plan is published, and the operation ends rather than re-planning
within the second. Where the change is wanted, the entry goes, or the rows are
written as a migration.

## Plans that change privileges {#privilege-changes}

`destructive` answers whether a plan can lose data. A plan that grants a role
access to a table, makes a function run with its owner's rights or opens a
table's rows to everyone loses nothing, and Ptah rates those statements `safe`.
Read alone, that rating would let `apply: Always` apply them with nobody
looking.

So the operator reads every statement itself and records the kinds of authority
the plan changes in `spec.privilegeChanges`, which `status.plan.privilegeChanges`
repeats. A plan that lists any kind needs an approval naming its exact bytes,
whatever `spec.policy.apply` says. Under `Always` the schema waits in
`AwaitingApproval` with `ApprovalRequired=True` and reason `PrivilegeChanges`,
and the condition message names the kinds. Under `OnApproval` it waits as it
always did, and under `Never` nothing runs. No field turns this off: an
approval is how a person agrees to a change of authority, and a switch that
waived it would be the same `Always` again.

| Kind | Raised by |
| --- | --- |
| `Grant` | `GRANT` of a privilege on an object, including `ALTER DEFAULT PRIVILEGES ... GRANT` |
| `Revoke` | `REVOKE` of a privilege, including `ALTER DEFAULT PRIVILEGES ... REVOKE`, and `DROP OWNED` |
| `RoleMembership` | `GRANT role TO role`, `REVOKE role FROM role`, `ALTER GROUP ... ADD USER` or `DROP USER`, MySQL `SET DEFAULT ROLE` |
| `Role` | `CREATE`, `ALTER` or `DROP` of a `ROLE`, `USER` or `GROUP`: attributes such as `SUPERUSER`, and per-role settings; `SET ROLE` and `SET SESSION AUTHORIZATION`, which change who the rest of the Apply runs as |
| `Ownership` | `OWNER TO`, `REASSIGN OWNED`, `CREATE SCHEMA ... AUTHORIZATION` |
| `RowSecurityPolicy` | `CREATE`, `ALTER` or `DROP POLICY`, and `DISABLE` or `NO FORCE ROW LEVEL SECURITY` |
| `SecurityDefiner` | `SECURITY DEFINER` on a function or procedure; MySQL `SQL SECURITY DEFINER`, a MySQL or MariaDB `CREATE FUNCTION` or `PROCEDURE` that does not say `SQL SECURITY INVOKER`, and every MySQL or MariaDB `CREATE OR REPLACE VIEW` and `ALTER VIEW` except one that states `SQL SECURITY INVOKER` over a view whose `sql_security` effect is `INVOKER` before and after; a PostgreSQL view's `security_invoker`, read from the effect Ptah records for the statement: changed on a view that existed or that the plan dropped and makes again, or on for a new one; and any view the plan makes after a drop that may have taken it and recorded nothing for it. A statement with no effect is read from its SQL: the option named by `ALTER VIEW`, `ALTER TABLE` or `CREATE OR REPLACE VIEW`, whatever its value, or reset, and set to `false` or `off` by `CREATE VIEW` |
| `Definer` | a MySQL `DEFINER =` clause on a view, routine, trigger or event |
| `FunctionReplacement` | `CREATE OR REPLACE FUNCTION` or `PROCEDURE` |

The classifier reads keywords. It does not parse SQL the way the server does
and does not evaluate anything, so it is a filter in front of an approval rather
than a boundary. What an Apply can do is bounded by the database login it runs
as: a login with no right to grant, create roles or own other roles' objects
cannot do any of those things, whatever a plan says and whatever this reading
misses. Keep that login to what the artifact manages --
[Databases and privileges](../../support/databases/#postgresql-authority) says
what that is for each engine, and
[Does the login need superuser?](../../faq/#least-privilege-login) says why the
answer is no.

The reading errs the same way the destructive one does. It reads keywords,
never what a clause evaluates to, so it raises every policy: `USING (true)` and
a tenant filter look alike to it, and so does `USING (tenant_id = tenant_id)`,
which opens the table as surely as `true` does. It raises every
`CREATE OR REPLACE FUNCTION`, because a plan does not say whether the function
existed, and the reading cannot tell a rewrite of code other things already
call from a definition nothing yet calls. Ptah writes a PostgreSQL function
that way only when it is replacing one that already exists; a routine created
for the first time, including the function a new trigger runs, renders as a
plain `CREATE FUNCTION` and raises no `FunctionReplacement`. So under `Always`,
a plan that only adds a routine waits for an approval when the routine is
`SECURITY DEFINER` or changes some other kind of authority, not for being new;
a plan that replaces an existing routine waits regardless of the rights it
declares. It reads function bodies, so a `GRANT` that only runs when the
function is called is raised as well. And it reads each statement under both
string-escaping modes the server might be in, and reads dollar-quoted bodies,
`E''` strings and nested comments the way PostgreSQL does, so a quote cannot
hide a clause from it.

Every `OWNER TO` raises `Ownership`, the one a declaration asks for and the
one Ptah writes itself. Since v0.30.0 a PostgreSQL plan that drops and makes
again a view or a materialized view another role owns ends with
`ALTER VIEW ... OWNER TO` or `ALTER MATERIALIZED VIEW ... OWNER TO` that role,
since the `CREATE` makes the login its owner. Ptah v0.29.2 left the login
the owner. The two statements read alike, and the operator does not read Ptah's
reason, so a rebuild of a view another role owns waits for an approval as
`Ownership` under `Always` too. Since v0.30.1 Ptah's `schema apply` refuses such a plan,
before any statement runs, when the login may not give the view to that role;
`schema plan` does not check owners, so the Plan meets the refusal in the
`schema apply` dry run it runs on the saved plan.
[A Plan that stops without saying why](../../troubleshoot/condition-reasons/#a-plan-that-stops-without-saying-why)
lists the codes.

MySQL and MariaDB run a stored routine with its definer's rights unless it says
`SQL SECURITY INVOKER`, so a routine that names no mode is raised as
`SecurityDefiner` whether or not the statement says so. Anyone with `EXECUTE`
on it runs its body with the rights of the login that created it. To keep a
plan that creates a routine unattended, declare the routine with invoker rights
(`security = "INVOKER"`), and the plan carries `SQL SECURITY INVOKER`.

A PostgreSQL view's `security_invoker` is raised in either direction on a view
that may already have readers. With the owner's rights they read what the owner
can; with invoker rights each of them needs rights of their own on the tables
the view reads, so a read that worked can start failing.

Since v0.26.0 Ptah records what each view statement does to the view's security
options, as an `effects` list on the statement in the saved plan: the value
before the statement and after it, read from the database the plan was computed
against ([statement effects](https://github.com/stokaro/ptah/blob/1cf0563c0951fbf67f13f9b4ca7f9b49bbe2f3a3/docs/site/src/content/docs/reference/statement-effects.md)).
Where a statement carries one, the operator reads `security_invoker` from it
and not from the SQL:

- On a view that existed before the statement, a change in either direction is
  raised, and an option that keeps its value raises nothing. Ptah writes a view
  whose definition changed as `CREATE OR REPLACE VIEW` with every option the
  declaration states, so this is what lets a body change of a view with invoker
  rights run under `Always`.
- A view the plan drops and makes again is read against the value the drop's
  effect recorded, and raised when the new value differs, in either direction.
  Ptah rebuilds a view it cannot change in place with `DROP VIEW` and then
  `CREATE VIEW`, and the create's effect records the option as absent before,
  as it does for a view that never existed.
- A view the plan makes after a statement that may have dropped it without
  such an effect is raised whatever it states. That is a view a `DROP VIEW`
  with no effect named, and any view the plan makes after a drop with
  `CASCADE`, a `DROP OWNED`, or a `DROP VIEW` whose names the operator cannot
  read, which can take views they do not name. The plan does not say whose
  rights the dropped view read with, and one made again with no option reads
  with its owner's, so a person decides. This covers `CREATE VIEW`, a
  `CREATE OR REPLACE VIEW` whose effect records no value before, and either
  statement with no effect, which is how Ptah writes a `CREATE OR REPLACE VIEW`
  of a view a `CASCADE` may have taken. Since v0.29.3 each view effect also
  records, as `before_plan`, whether the view existed when the plan started and
  the options it held then
  ([stokaro/ptah#6099](https://github.com/stokaro/ptah/pull/6099)). The operator
  does not read it yet, so the hold cannot tell a view the statement took from
  one it left or one that never existed, and covers them all. A `CREATE VIEW`
  with no such statement before it is read as below.
- A view a drop with an effect took, made again by a statement with no effect,
  is raised when the statement states `security_invoker` or the dropped view
  read with invoker rights. Ptah v0.30.1 records an effect on the `CREATE VIEW`
  of a rebuild that gives the view back to its owner
  ([stokaro/ptah#6198](https://github.com/stokaro/ptah/pull/6198)), so the
  view made again with the value it had raises nothing more.
- Any other view the statement creates is raised when it reads with invoker
  rights. One with its owner's rights is raised no more than a view that
  states no option.

The effect is read only where it plainly describes its statement: every effect
on the statement is one the operator reads, at version 1, exactly one of them
is a view's with a `security_invoker`, and that one names the view the SQL
names, with the statement's own verb and values that agree with each other.
Anything else is read from the SQL, and so is every statement of a plan from an
earlier Ptah. The SQL reading takes no value from `ALTER VIEW`, `ALTER TABLE` or
`CREATE OR REPLACE VIEW`, so `0`, `no` or a quoted `'false'` is raised the same
as `true`, and a restated option reads like a changed one. A view `CREATE VIEW` makes is raised there only when it states
`false` or `off`. The plan's source fingerprint covers the database the effects
were read from, so an Apply refuses the plan as stale if that database moved.

A MySQL or MariaDB view runs with its definer's rights unless it says
`SQL SECURITY INVOKER`, and `CREATE OR REPLACE VIEW` and `ALTER VIEW` set the
mode afresh, to `DEFINER` where they name none, and make the login that runs
them the view's definer. Since v0.26.0 Ptah reads a view's mode and plans the
one the declaration states
([stokaro/ptah#5902](https://github.com/stokaro/ptah/pull/5902)). Since v0.29.3
it refuses to plan a view the database holds as `INVOKER` and the declaration
leaves without a mode, with the code `view-security-option`
([stokaro/ptah#6105](https://github.com/stokaro/ptah/pull/6105)), where v0.26.0
to v0.29.2 replaced it as a `DEFINER` view.
[A Plan that stops without saying why](../../troubleshoot/condition-reasons/#a-plan-that-stops-without-saying-why)
says what to declare. Since v0.29.4 a view that runs as its definer before and
after the change keeps its definer: a plan read as that definer names it,
``CREATE OR REPLACE DEFINER=`ptah`@`%` VIEW``, and a plan read as another account
is refused with the code `view-definer`
([stokaro/ptah#6109](https://github.com/stokaro/ptah/pull/6109),
[stokaro/ptah#6124](https://github.com/stokaro/ptah/pull/6124)). The clause is
raised as `Definer`. Since v0.29.3 each MySQL view statement also records its
mode before and after the statement, as an `sql_security` effect. A view that
runs with its reader's rights checks each reader's own rights, whoever defined
it. So a statement that states `SQL SECURITY INVOKER` over a view whose effect
records `INVOKER` before and after changes no rights and is not raised, and a
change to the body of such a view does not wait for an approval under
`Always`. Every other MySQL or MariaDB `CREATE OR REPLACE VIEW` and
`ALTER VIEW` is raised as `SecurityDefiner`: one over a view that runs as its
definer, which a replacement can give another definer, one that names no mode
or `DEFINER`, and one whose effect is missing or does not plainly describe it.
The effect is read under the same conditions as a PostgreSQL view's, with the
view named as the SQL names it, the database included where the SQL names one.
A new view is raised only when it states `SQL SECURITY DEFINER`. Declare the mode a view should keep, `CREATE SQL SECURITY INVOKER
VIEW` in a SQL schema file or `security="INVOKER"` on a view annotation, so that
a plan does not change it.

The class only adds. Ptah's plan document has no field for it and a document
that tried to supply one is refused, a statement Ptah rated `safe` is raised all
the same, and nothing about it lowers `destructive`. What Ptah already rates
destructive stays destructive -- `DROP ROLE`, `DROP POLICY`, `DROP FUNCTION`,
and switching row security off or unforcing it -- and such a plan still needs
`allowDestructive` as well; the kinds say what else it changes. Status carries
the kinds and nothing else: no object, no role and no statement text.

What it cannot see:

- Rights that come from an engine default on an object other than a routine. A
  view in either engine reads its tables with its owner's rights unless it says
  otherwise, and a MySQL trigger runs as its definer. A new MySQL view that
  names no `SQL SECURITY` is not raised, although it runs as its definer.
- SQL built at run time, such as a `DO` block that `EXECUTE`s a string.
- In a statement with no effect, a `CREATE OR REPLACE VIEW` that leaves
  `security_invoker` out, which clears it, and a `CREATE VIEW` of a view an
  earlier statement dropped, which the SQL reads as a new view. Ptah refuses
  the first unless the schema states the option, so the reading does not look
  for it. Where the statement has an effect, the values it records are read
  instead.
- `CREATE EXTENSION`, whose install script runs with whatever rights the
  extension asks for.
- A `PtahMigration`. Its plan is a sequence of files the operator does not
  read, so `Always` applies it as published, which is why `OnApproval` is its
  default.
