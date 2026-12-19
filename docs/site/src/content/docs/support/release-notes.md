---
title: Release notes
description: What a cluster already running the previous version has to change before it moves to the next one.
---

One entry per version, newest first, answering one question: what a cluster
already running the version before it has to change before it moves.

This is not a commit log. What a release publishes and how to verify it before
you install it is [Releases and provenance](../releases/). What the API holds
to between versions, and what it does not, is
[API compatibility](../api-compatibility/).

Before `v1` there are no deprecations: a field that has to go, goes, in the
release that says so, and this is where it is said. A version that asks
nothing of you says so in as many words, rather than leaving you to read it
out of silence.

## 0.2.22

**Before you upgrade.** If a PostgreSQL target sits behind PgBouncer, or
behind another pooler that refuses startup parameters it does not track, add
`tcp_keepalives_idle`, `tcp_keepalives_interval`, `tcp_keepalives_count`,
`tcp_user_timeout` and `client_connection_check_interval` to its
`ignore_startup_parameters` first. The runner sends them on every connection to
the target, and until the pooler accepts them every operation on that target
fails with an error that names the parameter. A PostgreSQL server that cannot
report a closed socket, such as one on Windows, refuses the connection until
the target URL sets `client_connection_check_interval=0`. A script or alert
that finds a failing schema read by `status.phase` `Failed` has to read the
`ReconciliationFailed` condition or `status.activeOperation.attempt` instead:
a read that is tried again keeps the phase of its claim.
A migration plan may carry drift advice, a schema's drift summary takes
the categories Ptah v0.44.0 adds, and four resources gain a list of exclude
selectors that matched nothing, so the CRD schema version moves from 28 to
31. Once this release's hook has updated the
CRDs, 0.2.21's CRD hook refuses [a rollback](../../use/operations/#rollback)
to 0.2.21, since they are newer than 0.2.21 reads. The controller-state
version and the runner protocol are those of 0.2.21. A history read that
0.2.21 dispatched asks for no check, and this release rebuilds the same Job for
it. The executor moves to Ptah v0.44.0, which retires the execution binding:
approve again whatever was waiting, after the resource has read its database
with v0.44.0 and planned. An Apply whose Job 0.2.21 created is waited for under
the v0.35.2 binding it was dispatched under, as [0.2.20](#0220) describes. A
migration directory that holds a file named like a migration in another
format, such as `seed/0000000003_users.up.csv`, or a near miss at its top
level, such as `0000000002_b.UP.json` or `1_seed.up.csv`, fails every History
and Apply from this release on: rename such a file to `.sql` if it is a
migration, or move it out of the directory, first. Grant `LOCK TABLES` on the
managed database to a MySQL or MariaDB login
([MySQL authority](../databases/#mysql-authority)): Ptah v0.44.0 locks a table
it narrows while it reads the rows again, and an Apply or a migration that
narrows a column fails without it. A MySQL or MariaDB table the database holds
partitioned while the schema declares it without partitions reads as drift,
and the plan removes the partitioning, which rewrites the table: declare the
partitioning, or exclude the table, first. The operator rates that plan
destructive, so `apply: Always` waits for `allowDestructive` and an approval
rather than running it.

- **A migration plan shows drift before anyone approves it.** Under
  `spec.policy.driftCheck`, a history read that can publish a new plan runs
  `ptah migrations up --dry-run --check-drift` against the same shadow and
  `exclude` list. The dry run takes no migration lock and runs no migration.
  The plan records the result in `spec.driftAdvice`: `Clean`, `Drifted` with
  a count of differences, or `NotChecked` with a reason. The advice authorizes
  nothing, and the Apply still checks under the lock. A check that fails or
  runs out of its bound never fails the read. A check stopped at its bound is
  killed only 45 seconds later, after Ptah's own 30-second cleanup of the
  shadow, and is over by half the read's Job deadline. A large shadow can
  still hold its replay then, and the Apply's check refuses that shadow until
  a person empties it; the `TimedOut` advice says so. A later read that finds
  the same plan keeps its own check in the PtahMigration's
  `status.latestDriftAdvice`, and `kubectl ptah migration` and
  `kubectl ptah approve` print the plan's advice with the plan's `createdAt`
  and, when it is newer, that later check with its time.
  `kubectl get ptahmigrationplans` shows the plan's outcome in the `Drift`
  column. Such a read replays the applied history into the shadow once more,
  so it takes longer than a read without one. A read of a resource that
  carries an unresolved run, or whose earlier History Job a suspension left
  running, does not check. See
  [What the reviewer sees before approving](../../use/migrations/#drift-advice).
- **The runner bounds its sessions to the target.** On PostgreSQL it sets TCP
  keepalives, `tcp_user_timeout` and `client_connection_check_interval`, so a
  session whose peer is gone ends instead of holding its locks; a value the
  target URL sets wins. On MySQL and MariaDB it sets `wait_timeout` to 300
  seconds, so a session that waits longer for its next command ends. Ptah
  pings its lock sessions every second, so a running migration keeps its lock.
  See [Session bounds](../databases/#session-bounds).
- **An Apply Pod that stops reporting is named.** An Apply whose Pod has not
  been Ready for five minutes is reported `ApplyUnaccounted`. The Lease stays
  held, because the Pod may still write. A Pod that says why it cannot start
  keeps that reason however long it waits. See
  [An Apply whose node stopped reporting](../../use/recovery/#apply-unaccounted).
- **A Pod that cannot start says why.** A Pod that cannot pull its image is
  reported `PodImagePullError`, and one whose container cannot be created
  `PodContainerCreateError`, each with a Warning Event of the same name. The
  message names the Pod and the container, never the kubelet's text, and
  `kubectl ptah` waits name the same blocker.
- **A `PtahSchema` held by a refusal is `Blocked`.** A plan its policy
  disallows (`DestructiveChangesDisabled`), one that would change a fenced
  table (`ProtectedTable`) and an artifact its verification policy refused
  (`PolicyRefused`) set the new `Blocked` condition. A schema already held by
  one of them gains it at its next Plan or Verify.
- **A MySQL view that keeps its invoker's rights needs no approval.** A
  statement that states `SQL SECURITY INVOKER` over a view whose effect records
  `INVOKER` before and after is not raised as `SecurityDefiner`, so a change to
  the body of such a view does not wait for an approval under `Always`. A plan
  published before the upgrade that raised such a statement is planned again
  before its Apply. See
  [Plans that change privileges](../../reference/plans-and-approvals/#privilege-changes).
- **Ptah v0.44.0 refuses a type change that would round stored values.** A
  type change that keeps fewer digits after the point, or less of a time, or
  that converts text to a number, stops the Plan with `PlanRefused` and the
  code `rounded-values` while a row holds a value the new type would round or
  cut. The saved plan lists such changes under `roundings`, which
  `kubectl ptah plan` prints with the table, the column and both types
  ([Read a plan](../../use/read-a-plan/)); for a program that reads plans
  through `pkg/planread`, `Plan` and `DisplayPlan` gain `Roundings`. The Apply
  reads the rows again and refuses with the same code when such a value
  arrived after the plan. On PostgreSQL that refusal comes before any
  statement. On MySQL and MariaDB, where each statement commits as it runs, a
  refusal after an earlier statement of the plan ran is reported with its
  outcome unknown, so the operator records `ApplyOutcomeUnknown` and reads the
  database before it plans again. The read holds the table: PostgreSQL takes
  `SHARE ROW EXCLUSIVE` on each narrowed table from the start of the Apply's
  transaction for a full read of it, so writers wait; MySQL and MariaDB take
  `LOCK TABLES ... WRITE`, so readers wait as well, through the read and the
  conversion. A Plan reads each narrowed table in full three times: its two
  plan runs and the dry run of the saved plan. The runner never asks Ptah to
  round the values, and a saved plan that records `value_rounding_allowed` is
  refused as `invalid_plan_output`.
  See
  [A Plan that stops without saying why](../../troubleshoot/condition-reasons/#a-plan-that-stops-without-saying-why).
- **A plan that would lose a moved table is refused.** A plan that drops a
  table and creates one of the same name in another schema, or one whose name
  differs only in letter case, or does the same to a column, stops with
  `PlanRefused` and the code `moved-table`. Ptah's sentence in the Pod log names
  the statement that keeps the data.
- **An exclusion that names part of an undeclared table fails the Plan.**
  Ptah keeps such a table rather than dropping it without the part. The Plan
  reads `invalid_plan_output`, with Ptah's sentence in the Pod log, which
  names the selector to use instead, such as `public.legacy`. Ptah's drift
  report names such a table under the destructive category `removals_blocked`;
  an Observe reads drift with no selection, so it reports the table under
  `tables_removed`.
- **An exclude selector that matches nothing is recorded.** Ptah v0.44.0
  splits each exclude value on commas and lists each part that matched no
  object, and a selector like that excludes nothing. A `PtahSchema` records
  the list of the latest Plan that finished in
  `status.target.unmatchedExclude`, less any selector the spec no longer holds.
  A plan it publishes records the list of the read that published it in
  `spec.unmatchedExclude`, outside the fingerprint, and a later read that
  computes the same plan leaves that list as it is. A `PtahMigration` records
  its drift check's list in `status.lastRun.unmatchedDriftExclude`, and the
  check a history read runs for the reviewer in `driftAdvice.unmatchedExclude`.
  A list holds at most 128 selectors. A Warning Event with reason
  `ExcludeMatchedNothing` names a list when it differs from the one the
  resource shows, and counts the selectors it does not name, as `up to` a
  number where the spec has dropped a selector the read was given. The list is
  a record: a migration run and the reviewer's check keep their outcome
  whatever it says.
- **The drift summary takes four more categories.** `removals_blocked`,
  `constraints_disabled`, `denies_added` and `denies_removed` are published in
  `status.target.driftFindings`. The last three come from engines outside the
  operator's support window. See [Ptah compatibility](../ptah/).
- **MySQL partitioning is planned.** A MySQL or MariaDB schema that declares
  `PARTITION BY RANGE`, `LIST`, `HASH` or `KEY` is read, compared and planned,
  and a plan that drops a partition is destructive. A table the database holds
  partitioned while the schema declares none is drift, and the plan removes the
  partitioning with `ALTER TABLE ... REMOVE PARTITIONING`, which rewrites the
  table and keeps its rows. Ptah rates it a warning; the operator rates it, and
  every other statement that rewrites a table's partitioning (`PARTITION BY` in
  an `ALTER TABLE`, `REORGANIZE` or `COALESCE PARTITION`, and `ADD PARTITION
  PARTITIONS`), destructive, since each holds writes to the table while it runs
  and fails part way on a row no new partition takes. Such a plan needs
  `allowDestructive` and an approval. Subpartitions, MariaDB's
  `SYSTEM_TIME` partitioning, `KEY ALGORITHM` and partition options still stop
  the schema with `SchemaSourceUnreadable`. See
  [A desired file Ptah could not read](../../troubleshoot/condition-reasons/#a-desired-file-ptah-could-not-read).
- **The migration drift check replays in the run's transaction mode.** A MySQL
  or MariaDB migration whose statements run outside a transaction, such as a
  `CREATE VIEW`, replays under `spec.transactionMode: none` without
  `-- +ptah no_transaction` in the file. With v0.35.2 the next drift-checked
  Apply stopped with `DriftCheckUnsupported` at stage `replay`. See
  [the drift check](../../use/migrations/#drift-check).
- **The leader's state reading is timed.**
  `ptah_operator_unresolved_view_list_duration_seconds{kind}` records each of
  its four Lists, and a reading that misses its budget logs the List that ran
  out of time.
- **`kubectl ptah` says where a resource's content came from.**
  `kubectl ptah schema` and `kubectl ptah migration` print the kind of source,
  its address without user information, query or fragment, the reference a
  schema's OCI source asked for or a migration's spec asks for, and the UID,
  `resourceVersion` and file of a ConfigMap source. The plan, a schema's applied plan and a migration's last
  run say whether they were computed from the content resolved now, and
  `Source failure` says why the last read, fetch or verification of the
  source failed. `-o json` carries the same. See
  [Where the content came from](../../use/read-a-plan/#source).

## 0.2.21

**Before you upgrade.** Check that every `PtahMigration`'s
`spec.target.engine` names the engine of the URL its target holds. One that
does not stops `Blocked` with `TargetEngineMismatch` at its next history read
and plans nothing until it does. Suspend any resource that is `Blocked` with
`UnsupportedEngine` on an engine spelled `postgres`, `postgresql`, `pgx`,
`mysql` or `mariadb` if it should not run: it starts after the upgrade. A
rollback below 0.2.21 stops such a resource `Blocked` with `UnsupportedEngine`
again, so suspend it before rolling back: an Apply of it that is running at
that moment cannot deliver its result to the older release and ends
`ApplyOutcomeUnknown`.
A migration Apply from a Git source that is running when the manager is
upgraded settles as outcome unknown, and the migration reads its history
again: the Git fetch volumes changed size, so the new manager cannot confirm a
Job the older one dispatched. Let such an Apply finish first.

- **`kubectl ptah acknowledge` settles a migration's unresolved run.** It
  reads the migration, prints the run and what an acknowledgment does not
  mean, and creates the `PtahMigrationRunAcknowledgment` from the status it
  read, so nobody copies a UID or an operation ID by hand. `--operation` binds
  the write to the run the person investigated, and `--wait` waits until the
  operator consumes the acknowledgment or finds it stale. The migration view
  ends its unresolved-run block with the command. See
  [Settling it by hand](../../use/operations/#clear-unresolved-run).
- **`kubectl ptah realm` reads a database realm's census.** It prints the
  realm's engine, namespaces and sharing, whether it is contested, and every
  resource that names it, counted or refused with the reason. The census is the
  one the operator takes. A census that could not read a namespace the realm
  lists says `Contested: unknown`, unless what it read already contests the
  realm.
  `examples/realm-census-reader-role.yaml` grants what the whole census needs
  in each listed namespace. See
  [Who claims a realm](../../reference/ptahrealm/#who-claims-a-realm).
- **A Git fetch has room for everything Ptah's pull admits.** The fetch
  volumes are sized from Ptah's bounds, 64 MiB of selected files in up to
  1,000 files, plus the trust files. A Git source of many small files inside
  both bounds could fail its fetch for lack of space before.
- **A fetch holds less in memory.** The runner writes each selected file to
  the source volume as it reads it, instead of holding the whole selection.
  The smallest memory limit a fetch at the 64 MiB bound passes under fell for
  S3 and HTTPS. `spec.execution.resources` bounds the fetch steps as it bounds
  the step that runs SQL, and the operations guide gives the measured minimums.
  See
  [Fetching a Git, HTTPS or S3 source](../../use/operations/#fetch-memory).
- **A migration's history read is held to its engine.** The runner refuses a
  database URL of another engine than `spec.target.engine` names before Ptah
  connects: a MySQL or MariaDB URL under `PostgreSQL`, or a PostgreSQL URL
  under `MySQL`. Until now Ptah followed the URL while the realm and the
  database Lease were keyed by the engine the spec named, so a resource on the
  same database under the right engine did not share its Lease. A MariaDB URL
  is accepted under `MySQL`, as a schema's read accepts a MariaDB server. The check reads the URL's scheme, so a server
  of another product behind a URL of the right scheme, such as CockroachDB
  behind a `postgres://` URL, is not refused: Ptah v0.35.2 names no dialect in
  what a migration read returns. See
  [A database URL of another engine](../../troubleshoot/condition-reasons/#a-database-url-of-another-engine).
- **An engine spelled `postgres`, `postgresql`, `pgx`, `mysql` or `mariadb`
  runs.** A resource spelled so stopped `Blocked` with `UnsupportedEngine`,
  while the realm census and the database Lease already counted it as
  PostgreSQL or MySQL. After the upgrade a schema starts at Resolve, and a
  migration at its next reading. The spelling may be in any letter case. Every check reads the family: the runner's URL check,
  the dialect a read reports, the plan decoder and the result authority.
  `status.target.engine`, the `EngineSupported` message and the
  `target_engine_mismatch` message name it as `PostgreSQL` or `MySQL`, and the
  metrics' `engine` label stays `postgresql` or `mysql`. Any other engine still
  stops with `UnsupportedEngine`.
- **MariaDB 12.3.x LTS joins the supported release lines, under engine
  `mysql`.**
  Run 48820110015 of the Added database lines workflow passed it on every
  supported Kubernetes minor at Ptah v0.35.2. A cluster on MySQL has nothing to
  change.
- **MySQL 26.10 leaves the database catalog.** It was a pending line and never
  in the support table. MySQL takes LTS lines only, so an innovation release is
  best effort: no CI run tests it, and the operator does not refuse it.
- **MariaDB 11.8.x LTS joins the supported release lines, under engine
  `mysql`.** MariaDB takes LTS lines only, as MySQL does. Run 48972359936 of
  the Added database lines workflow passed its line smoke on Kubernetes 1.37 at
  Ptah v0.35.2. A cluster on MySQL has nothing to change.
- **An added release line is proven by a smoke on the newest supported
  Kubernetes minor.** PostgreSQL 17.x and MySQL 8.4.x LTS keep the complete
  lifecycle on every supported minor on every push. Each other line in the
  table runs one job: a schema planned, approved, applied and in sync, a
  column dropped behind the operator found and planned with nothing applied,
  and a migration's history read, approved and applied. Run 48963848509 of the
  Added database lines workflow passed that smoke on every supported added
  line, on Kubernetes 1.37 at Ptah v0.35.2.

## 0.2.20

**Before you upgrade.** The manager image is new, so keep `--force-conflicts`
on the upgrade. The CRD schema version, the controller-state version and the
runner protocol are those of 0.2.19. The executor moves to Ptah v0.35.2, which
retires the execution binding: approve again whatever was waiting, after the
resource has read its database with v0.35.2 and planned. A read still running
when the new manager starts runs again. An Apply whose Job 0.2.19 created is
waited for rather than retired: the new manager reads its result under the
v0.35.1 binding it was dispatched under, records the outcome it reported, and
moves the binding on the next pass, so the upgrade needs no pause for Applies to
end. Such an Apply can still be recorded `Unknown` in the cases
[0.2.16](#0216) names.

- **The operator and its executor are built with Go 1.27.5.** It and
  `golang.org/x/net` v0.64.0 fix six vulnerabilities that 0.2.19 is built with.
  `govulncheck` finds that the manager and the Ptah v0.35.1 executor reach all
  six: GO-2026-7037, GO-2026-7038, GO-2026-7039, GO-2026-7049, GO-2026-7051 and
  GO-2026-7052. The runner, the certificate rotator, the CRD manager and
  `kubectl ptah` reach four of them, all but GO-2026-7037 and GO-2026-7039. It
  finds none in this release.
- **Ptah v0.35.2 plans and applies what v0.35.1 did.** It is the same Go source
  built with the fixed versions, so nothing a newer Ptah changed comes with this
  release.

## 0.2.19

**Before you upgrade.** The manager image is new, so keep `--force-conflicts`
on the upgrade, and let every Apply finish first. A database URL can now come
from a SecretProviderClass and a source can be an S3 object, so the CRD schema
version moves from 26 to 28 and the controller-state version from 1 to 2. Once
this release's hook has updated the CRDs, 0.2.18's CRD hook refuses
[a rollback](../../use/operations/#rollback) to 0.2.18, since they are newer
than 0.2.18 reads. The executor moves to Ptah v0.35.1. It and the
controller-state version are both part of the execution binding, so the
upgrade retires the binding: approve again whatever was waiting, after the
resource has read its database with v0.35.1 and planned. A read still running
when the new manager starts runs again.

An Apply whose Job 0.2.18 created is not waited for: its claim was recorded
under the earlier controller state, so the new manager records it with outcome
`Unknown`, whatever it did. Then a `PtahSchema` reads its database before it
runs anything else, and a `PtahMigration` waits for a history read or a
`PtahMigrationRunAcknowledgment` to account for
[the run](../../use/operations/#a-migration-run-nobody-accounted-for) before
it claims another Apply. To keep that from happening, start the upgrade when
this prints no `Apply`:

```sh
kubectl get ptahschema,ptahmigration -A \
  -o custom-columns=KIND:.kind,NAMESPACE:.metadata.namespace,NAME:.metadata.name,OPERATION:.status.activeOperation.type
```

The runner protocol is that of 0.2.18.

If you use Ptah Console, move it to 0.4.1 with this release. Console 0.4.0
cannot review most PostgreSQL plans, and some MySQL ones,
[since 0.2.15](#0215).

- **A database URL can come from a SecretProviderClass.**
  `spec.target.urlFromSecretProviderClass` names a `SecretProviderClass` of
  the Secrets Store CSI driver in the resource's namespace and the object it
  writes the URL as, in place of `urlFrom`. A `PtahSchema`'s `spec.dev` and a
  `PtahMigration`'s `spec.policy.driftCheck.shadow` take it too. The
  operation Pod mounts the class as its URL volume, so the URL comes from the
  store with no Kubernetes Secret in between, and the manager reads neither
  the class nor the store. A resource that sets it has to name
  `spec.execution.serviceAccountName`, and not `default`, since the store
  trusts that account; bind the store's role to an audience no token in the
  Pod carries. A development database or a shadow from a class names another
  class than the target's. An object the class does not write, or writes
  empty, stops the operation that reads it, and the status names the class and
  the object.
  [Credentials from a SecretProviderClass](../../reference/credentials-and-admission/#secret-provider-class)
  has the contract. A resource that keeps `urlFrom` needs no change to its
  spec.
- **A schema or a migration can be read from an S3-compatible bucket.**
  `spec.desired.s3` and `spec.artifact.s3` name an endpoint, a region, a
  bucket, a key and the SHA-256 of the object's bytes, and the runner reads the
  object with one path-style GetObject request, unsigned or signed with a key
  pair from a Secret whose `host` and optional `bucket` keys the fetch is held
  to. A versioned bucket's version is recorded at Resolve and read by every
  later operation. A source policy bounds it with `allowedS3Buckets`. No AWS
  credential chain or workload identity is read, and no redirect is followed.
  [From S3](../../use/sources/#from-s3) has the fields.
- **PostgreSQL 15.x joins the supported release lines.** Run 45153382451 of
  the Added database lines workflow passed the whole lifecycle on it on every
  supported Kubernetes minor at Ptah v0.35.0. A cluster on 16.x, 17.x or 18.x
  has nothing to change for that.
- **MySQL 9.7.x LTS joins the supported release lines.** Run 45223146080 of
  the same workflow passed the whole lifecycle on it on every supported
  Kubernetes minor at Ptah v0.35.0. A cluster on MySQL 8.4.x has nothing to
  change.
- **A Plan no longer runs without the development database it names.** A
  `PtahSchema` Plan whose `spec.dev` Secret key held an empty URL ran, and
  Ptah planned without a development database. The runner now refuses such a
  Plan with `missing_dev` before Ptah starts, as it refuses one whose class
  writes no URL, and the message names the Secret key or the class object to
  fix.
- **An HTTPS fetch has room for what Ptah's pull admits.** Its work volume held
  64 MiB, which is also Ptah's download bound, so a download of that size
  under `transport.caFrom` failed for lack of space beside the runner's copy of
  the CA, a larger one served without a length failed the same way rather than
  as too large, and so could 64 MiB selected in many small files. The
  `fetch-https-source` step's volumes are now sized from those bounds.
- **A Plan that Ptah fails without a refusal code logs Ptah's sentence.** The
  Plan Pod's log has one line, `ptah-runner: ptah reported:`, with the first
  line of what Ptah said, as a failed Apply already logged. The runner removes
  the password from a database URL in it; the host and the login can remain.
  A log collector that keeps operation Pod logs keeps that line too.
- **A MySQL revoke on one table that a database grant keeps stops the
  schema.** A `REVOKE` on one table cannot take a privilege the role holds on
  the whole database: MySQL answers it with `ERROR 1147` and the role keeps
  reading the table. Ptah v0.35.0 planned nothing for such a revoke and read the
  schema as in sync. v0.35.1 refuses it
  ([stokaro/ptah#6492](https://github.com/stokaro/ptah/pull/6492),
  [#6512](https://github.com/stokaro/ptah/pull/6512)), and the `PtahSchema`
  stops `Blocked` with
  [`PlanRefused`](../../troubleshoot/condition-reasons/#a-plan-that-stops-without-saying-why)
  and `plan_refused: ptah refused to plan the change (declaration-refused)`.
  The Plan Pod's log names the grant, as in `role "wide_reader" holds SELECT ON
  wide.*, which covers table t3, so a revoke on the table cannot take it`.
  Measured on MySQL 8.4.11 with a SQL schema that revokes `SELECT` on one table
  from a role granted `SELECT ON wide.*`. Revoke the privilege where it was
  granted, or grant it on each table that needs it.
- **A MySQL `GRANT ALL` on a table no longer plans changes every time.**
  v0.35.0 read `ALL` as PostgreSQL's list on every engine
  ([stokaro/ptah#6491](https://github.com/stokaro/ptah/pull/6491)). Measured on
  MySQL 8.4.11, a schema that declares `GRANT ALL ON t1` to a role holding
  exactly that planned six revokes, `ALTER`, `CREATE`, `CREATE VIEW`, `DROP`,
  `INDEX` and `SHOW VIEW`, and `GRANT ALL` again, which leaves the role where it
  was, so every Plan of such a schema had changes. v0.35.1 plans none.
- **A revoke of `ALL PRIVILEGES` in a YAML or HCL schema revokes.** Ptah
  v0.35.1 reads it as `ALL`
  ([stokaro/ptah#6486](https://github.com/stokaro/ptah/pull/6486)), where
  v0.35.0 revoked nothing for it and read the schema as in sync, so the first
  Plan after the upgrade can hold revokes the schema always declared. The
  operator did not measure this one.

## 0.2.18

**Before you upgrade.** The manager image is new, so keep `--force-conflicts`
on the upgrade. A schema's drift summary takes the category Ptah v0.35.0 adds,
so the CRD schema version moves from 25 to 26. Once this release's hook has
updated the CRDs, 0.2.17's CRD hook refuses
[a rollback](../../use/operations/#rollback) to 0.2.17, since they are newer
than 0.2.17 reads. The executor moves to Ptah v0.35.0, which retires the execution
binding: approve again whatever was waiting, after the resource has read its
database with v0.35.0 and planned. A read still running when the new manager
starts runs again. An Apply whose Job 0.2.17 created is waited for rather than
retired: the new manager reads its result under the v0.34.0 binding it was
dispatched under, records the outcome it reported, and moves the binding on the
next pass, so the upgrade needs no pause for Applies to end. [0.2.16](#0216)
lists when such an Apply is still recorded `Unknown`.

- **A generated column's kind stops the schema instead of failing every
  Plan.** PostgreSQL 18 makes `GENERATED ALWAYS AS (...)` without `STORED` a
  `VIRTUAL` column, and Ptah reads the same declaration in a schema file as
  `STORED`, so a column created that way by hand or by a migration cannot be
  planned. Under 0.2.17 the Plan failed as `invalid_plan_output` and was tried
  again at every failure retry, with a Job and the database Lease each time.
  Ptah v0.35.0 refuses it under the code `generated-kind`
  ([stokaro/ptah#6466](https://github.com/stokaro/ptah/pull/6466)), and the
  `PtahSchema` stops `Blocked` with
  [`PlanRefused`](../../troubleshoot/condition-reasons/#a-plan-that-stops-without-saying-why)
  and waits for `spec.interval` or `kubectl ptah refresh`. The message names
  the table, the column, the kind the database holds and the kind the schema
  declares, as in
  `generated-kind: public.items column total held VIRTUAL declared STORED`.
  Declare the column `VIRTUAL`, or drop it and add it back. An alert that
  watched for `OperationFailed` on such a schema sees `Blocked` instead.
- **A MySQL drift check no longer reads a view the migrations created as
  drift.** Ptah v0.34.0 compared a view, a stored function and a MariaDB
  sequence by their database-qualified name when `spec.policy.driftCheck`
  replayed the history into a shadow, so each one an applied migration created
  read as `missing_view <shadow>.<view>` beside `extra_view <target>.<view>`,
  and every later Apply stopped with `SchemaDrifted` and applied nothing.
  v0.35.0 compares them under the target's database
  ([stokaro/ptah#6416](https://github.com/stokaro/ptah/pull/6416)), and the
  next Apply runs. A view listed under `spec.policy.driftCheck.exclude` only to
  get past that can come off the list, so the check compares it again.
- **A role membership whose options differ reads as drift.** v0.35.0 compares
  the `ADMIN`, `INHERIT` and `SET` options of each membership a role declares
  with `member_of`, and reports one that differs under the new category
  `role_memberships_modified`
  ([stokaro/ptah#6424](https://github.com/stokaro/ptah/pull/6424)), as a
  warning, in `status.target.driftFindings`. An option the declaration leaves
  out means its default. Measured on PostgreSQL 17 with a YAML schema whose
  role states `member_of: [harness_readers]`, against a membership granted
  `WITH ADMIN OPTION`, `schema drift` reports the category and the plan is
  `GRANT "harness_readers" TO "harness_vault" WITH ADMIN FALSE`. 0.2.17 refuses
  such a report, so with v0.35.0 its Observe of that schema would fail.

## 0.2.17

**Before you upgrade.** The manager image is new, so keep `--force-conflicts`
on the upgrade. The CRDs do not change, and the executor stays at Ptah v0.34.0,
so the execution binding does not move and nothing waiting for an approval has
to be approved again. Nothing else.

- **An Event of one reason no longer crowds out another.** The manager's
  recorder lets 25 Events of each reason through for each resource and then one
  every five minutes. In 0.2.16 and earlier all the Normal Events of a resource
  shared that budget, and each read records eight, `OperationStarted` and
  `OperationCompleted` for Resolve, Verify, Observe and Plan. After its first
  few reads, a resource's `ReadRequested`, `ApprovalAccepted` or another Event
  it records once reached the API server only when it came while the budget had
  room ([#1176](https://github.com/stokaro/ptah-operator/issues/1176)). A tool
  that counts a resource's Events now sees up to 25 of each reason where it saw
  25 of each type. An Event can still be lost, and status is still the record:
  [An Event can be lost](../../troubleshoot/events/#an-event-can-be-lost).

## 0.2.16

**Before you upgrade.** A schema whose desired file Ptah cannot read, whose
desired schema Ptah refuses as a whole, or whose Plan Ptah refuses under a
code, no longer reports `OperationFailed` and no longer counts in
`ptah_operator_failures_total`: an alert or a script that watched for any of
them sees `Blocked` with `SchemaSourceUnreadable`, `SchemaInvalid` or
`PlanRefused` instead. The executor moves to Ptah v0.34.0, which
retires the execution binding: approve again whatever was waiting, after the
resource has read its database with v0.34.0 and planned. A read still running
when the new manager starts runs again. An Apply whose Job 0.2.15 created is
waited for rather than retired: the new manager reads its result under the
v0.33.1 binding it was dispatched under, records the outcome it reported, and
moves the binding on the next pass, so the upgrade needs no pause for Applies to
end. The runner protocol and the controller-state version stay at 1, and
0.2.16 passes `--skip-validation` only to a Ptah that has it, so the Job it
rebuilds under the v0.33.1 binding is the one 0.2.15 created. The Apply is still
recorded with outcome `Unknown`, whatever it did, when its resource is
suspended or its spec changes while it runs, since the spec is one of the inputs
it was claimed from; when its Job is still running at the end of the claim's
database Lease term; and when its Job is gone, or the Job, its Pod or its result
is not what the claim dispatched. A `PtahSchema` then reads its database before
anything else runs, and a `PtahMigration` claims no further Apply until a
history read or a `PtahMigrationRunAcknowledgment` accounts for
[the run](../../use/operations/#a-migration-run-nobody-accounted-for). So do not
suspend a resource or edit its spec while its Apply runs to hold work back
across the upgrade. Suspending a resource with no Apply in flight, as for the
repeatable migrations below, records nothing.

A migration directory of Ptah's `NNNNNNNNNN_<name>.up.sql` and `.down.sql`
files that holds two files for one direction of a version now stops the history
read ([stokaro/ptah#6388](https://github.com/stokaro/ptah/pull/6388)). Under
v0.33.1 Ptah treated them as one migration, ran the file that loaded last, and
never ran the other. Now it refuses the directory and names both files, and the
`PtahMigration` is `Blocked` with
[`MigrationDirectoryUnreadable`](../../troubleshoot/condition-reasons/#a-desired-file-ptah-could-not-read),
whatever versions the database already records. This lists such versions in a
directory, each with the direction that has two files:

```sh
ls migrations | sed -nE 's/^([0-9]{10})_.*\.(up|down)\.sql$/\1 \2/p' | sort | uniq -d
```

Find which of the two files the database ran by its revision row, give the other
the next free version with a `.down.sql` beside it if it should run, or remove
it, and rebuild the source.

A MySQL schema file that partitions a table, with `PARTITION BY`, now stops the
schema at `Blocked` with `SchemaSourceUnreadable`
([stokaro/ptah#6375](https://github.com/stokaro/ptah/pull/6375)). Ptah does not
model MySQL or MariaDB partitioning, and v0.33.1 planned such a table without
its partitions, or read an existing one as in sync. Take the partitioning out of
the declaration and manage the partitions outside Ptah. A table partitioned
outside Ptah still reads in sync: Ptah lists it as not compared, and the operator
does not say so. Two more PostgreSQL relative time defaults are refused the
same way
([stokaro/ptah#6386](https://github.com/stokaro/ptah/pull/6386)): one on a
quoted type, as `"pg_catalog"."timestamptz" DEFAULT 'now'`, and one on an
array, as `date[] DEFAULT '{now}'`. So is a MySQL table that declares two
`CHECK` constraints of one name
([stokaro/ptah#6390](https://github.com/stokaro/ptah/pull/6390)). Ptah also
refuses a domain's own relative time default, as `CREATE DOMAIN moment AS
timestamp DEFAULT 'now'`, as a fault of the schema rather than of the file, and
such a schema stops at `Blocked` with `SchemaInvalid`, as the next list says.
Measured with `schema validate`, v0.33.1 accepted all of them.

A PostgreSQL column default whose cast changes its value, as `DEFAULT
(1.5::integer)` on a `numeric` column, which stores 2, now reads as drift where
the database holds another default
([stokaro/ptah#6353](https://github.com/stokaro/ptah/pull/6353)). Measured on
PostgreSQL 17, v0.33.1 read such a column in sync, so a schema that read
`InSync` can report `columns_modified` after the upgrade.

A `PtahMigration` that 0.2.15 stopped with `RepeatableMigrationsUnsupported`
plans its repeatable migrations on its first history read after the upgrade,
and under `apply: Always` runs them without a person. Find such resources
first, and suspend the ones whose plan you want to read before it runs:

```sh
kubectl get ptahmigrations -A \
  -o custom-columns='NAMESPACE:.metadata.namespace,NAME:.metadata.name,REASON:.status.conditions[?(@.type=="Blocked")].reason' \
  | grep RepeatableMigrationsUnsupported
```

`kubectl ptah refresh --wait` and `kubectl ptah wait` now exit with status 8
on a resource at rest in `Blocked` for something a person has to change, where
they exited 0 or ran to the timeout with 7; the wait entry below lists each
case. A script that runs a plain `wait` right after a fix outside the resource,
such as a Git push or `ptah migrations repair`, now gets 8 from the `Blocked`
before the fix. Run `kubectl ptah refresh <kind>/<name> --wait` there instead.

The CRD schema version moves from 23 to 25: a `PtahMigrationPlan` may carry
repeatable migrations, the migration status gains fields that name them, and
both families' status gains `blockedSince`. A 0.2.15 replica that still leads
during the rollout writes status by merge patch and leaves
`status.blockedSince` as it finds it, so a resource it moves on from `Blocked`
keeps the date until a pass under this release's manager ends somewhere other
than `Blocked`. The blocked gauge does not count a date on a status that has
settled, such as one 0.2.15 moved to `InSync` or to an approval; it counts one on
a resource 0.2.15 left in a read or an Apply, or back at `Blocked`. Once this
release's hook has updated the CRDs, 0.2.15's CRD hook refuses
[a rollback](../../use/operations/#rollback) to 0.2.15. Nothing else.

- **A schema file Ptah cannot read stops the schema at `Blocked`.** An Observe
  or a Plan that Ptah answers with `desired_source_unreadable` named a file it
  cannot parse, a row file outside its working directory, or, since Ptah
  v0.33.1, a relative time string as a date or time column's default. The
  operator retried it at every failure retry, with a Job each time, and each
  attempt got the same answer. The schema now stops at `Blocked` with
  [`SchemaSourceUnreadable`](../../troubleshoot/condition-reasons/#a-desired-file-ptah-could-not-read)
  and Ptah's sentence, publishes no plan, marks the recorded approval stale,
  and emits a `SchemaSourceUnreadable` Warning Event. It reads the file again
  at its interval, at once when a ConfigMap source or the spec changes, or when
  `kubectl ptah refresh` asks. Any other failed read is still retried, and
  these refusals no longer count toward `PtahOperatorOperationsFailing`.
- **The read after an Apply that meets such a file ends the proof.** It reads
  the files the Apply ran from, so another attempt would get the same answer
  while holding the database-realm Lease. The proof ends, records no Apply as
  converged, and releases the Lease. After a Ptah upgrade between the Apply and
  that read, the usual way here, the proof ends `Superseded` under the new
  execution binding and the Warning Event names the file; the next pass reads
  the source at once. Where the binding did not move, the journal records the
  proof `Verified` with outcome `Unknown` and reason `SchemaSourceUnreadable`,
  the first `Verified` entry to carry a `reason`, and `kubectl ptah wait --for
  applied` and `kubectl ptah settle --wait` stop and say Ptah could not read
  the desired schema.
- **A schema Ptah refuses as a whole stops at `Blocked` too.** An Observe or a
  Plan that ends with `desired_schema_invalid` stopped on a fault of the schema
  Ptah read: a foreign key into a table it does not declare, an index on a
  column its table does not declare, or, since Ptah v0.34.0, a domain whose own
  default is a relative time string. The operator retried it at every failure
  retry, reported `OperationFailed`, and each attempt got the same answer. The
  schema now stops at `Blocked` with
  [`SchemaInvalid`](../../troubleshoot/condition-reasons/#a-desired-schema-ptah-refuses)
  and the fault, and does everything else the stop on a file Ptah cannot read
  does, the proof after an Apply included, whose `Verified` entry carries the
  reason `SchemaInvalid`. `DatabaseReachable` is true, since Ptah opened the
  database before it read the file. Drift and plan name a domain the file
  declares without a schema in the schema they placed it in, as
  `domain "public.moment"`, and a column it types by that schema, as
  `on a public.moment column`, where `schema validate` names them as the file
  does, and the runner allows for both as it does for a table. So the refusal
  of a domain's relative time default names the domain and the file, and so
  does the refusal of a relative time default on a column such a domain types,
  which Ptah v0.33.1 already made and 0.2.15 read as `child_exit` from an
  Observe and as `plan_refused` from a Plan, tried again at every failure
  retry.
- **A Plan Ptah refuses stops at `Blocked` too.** A Plan that ends with
  `plan_refused` met a refusal Ptah names by a code: a view whose security
  option or definer the schema does not state, a drop something else depends
  on, a declaration the target cannot host, or, in the dry run of the saved
  plan, an owner the server would refuse or a backslash its `sql_mode` reads
  another way. The operator reported `OperationFailed` and planned again at
  every failure retry, which met the same refusal each time. The schema now
  stops at `Blocked` with
  [`PlanRefused`](../../troubleshoot/condition-reasons/#a-plan-that-stops-without-saying-why)
  and the code, for every code, one this release does not know included, and
  does what the stop on a schema Ptah refuses does. A proof after an Apply that
  meets such a refusal ends, and its `Verified` entry carries the reason
  `PlanRefused`. A refusal the server decides, such as a role it does not
  hold, lifts only on the server, and nothing the operator watches says when:
  run `kubectl ptah refresh` once it is fixed, or the schema reads again at its
  interval. After an Apply that succeeded, `kubectl ptah wait --for applied`
  and `kubectl ptah settle --wait` stop on such a proof and say Ptah refused
  to plan the desired schema; after an Apply Ptah refused, they stop first on
  the Apply's outcome, as before. A stale plan or a lock timeout refuses
  nothing about the plan, in the plan or in its dry run, and reads
  `invalid_plan_output` and is tried again. A dry run refused under any other
  code stops the schema too, one this release does not know included. So a
  transient code a later Ptah adds stops it as well, and waits for the
  interval or `kubectl ptah refresh` rather than being tried again at every
  failure retry. Ptah's sentence, which names the objects, is now in the Plan
  Pod's log for every `plan_refused`; a refusal of the plan itself, rather
  than of its dry run, left it nowhere.
- **An OCI migration artifact Ptah cannot read stops at the history read.** The
  `fetch-migrations` step now runs `ptah migrations pull --skip-validation`
  under Ptah v0.34.0 or later, the first release that has it
  ([stokaro/ptah#6406](https://github.com/stokaro/ptah/pull/6406)), which checks
  the artifact and each file's name and path and writes the directory without
  reading it as migrations. An artifact that holds a file Ptah refuses, such as
  a `seed.sql` an earlier Ptah pushed, reaches the history read, which names the
  file, and the `PtahMigration` stops `Blocked` with
  [`MigrationDirectoryUnreadable`](../../troubleshoot/condition-reasons/#a-desired-file-ptah-could-not-read).
  What 0.2.15's notes say of such an artifact, that it fails at the
  `fetch-migrations` step and is tried again with only that step's log naming
  the file, no longer holds. An artifact that holds no SQL file at all still
  fails at that step with `the fetch-migrations step exited 2, so the run never
  started` and is tried again, and only `kubectl logs job/<job> -c
  fetch-migrations` says `migration artifact contains no migration files`. That
  container holds the registry credentials, so nothing it writes reaches status
  or an Event. The argument follows the Ptah version a Job is built for: a
  manager installed with an earlier Ptah fetches as 0.2.15 did, and so does the
  Job it rebuilds for an Apply a claim dispatched under such a version.
- **A Plan on a server with `NO_BACKSLASH_ESCAPES` says why it stops.** Since
  Ptah v0.34.0 `schema apply --plan` names its refusal of a plan with a
  backslash in a literal, on a session whose `sql_mode` names
  `NO_BACKSLASH_ESCAPES`, as `backslash-mode`
  ([stokaro/ptah#6400](https://github.com/stokaro/ptah/pull/6400)). The Plan now
  reads `plan_refused: ptah refused to plan the change (backslash-mode)` and
  stops with `PlanRefused`, as above, and Ptah's sentence is in the Pod log,
  where 0.2.15's notes say it fails with `invalid_plan_output` and nothing says
  why. An approved plan whose Apply meets
  a server that took the mode after the Plan fails with `apply_refused: ptah
  refused the approved plan (backslash-mode)` before any statement.
  [A Plan that stops without saying why](../../troubleshoot/condition-reasons/#a-plan-that-stops-without-saying-why)
  says what to change.
- **A `PtahMigration` runs repeatable migrations.** An `R__<identity>.sql` file
  of the artifact that is new, or whose content changed since it last applied,
  is planned after the pending versions, in Ptah's order, in the plan's
  `spec.repeatables` with its content digest. The plan's fingerprint covers
  them, so an approval names them as it names versions, `apply: Always` runs
  them without one, and the Apply passes them to Ptah in `--expect-sequence`.
  A plan may carry repeatable migrations and no version. The history counts
  them in `pendingRepeatableCount`, which `kubectl get -o wide` prints, a run
  names those it applied in `status.lastRun.appliedRepeatables` and the
  journal counts them, a drift check replays the applied ones, and
  `kubectl ptah approve` and `kubectl ptah migration` list them.
  [Repeatable migrations](../../use/migrations/#repeatable-migrations) says
  how a run reports one that failed.
- **An unfinished repeatable migration stops the resource.** A record whose
  last attempt failed or recorded no outcome reads `Blocked` with
  `RepeatableMigrationUnfinished`, names the record and Ptah's repair command,
  with `--force` where Ptah requires it, and publishes no plan. An Apply
  that meets such a record ran nothing and reads `Failed`, with no unresolved
  run, though Ptah may report it `unknown`.
  [Repeatable migrations](../../troubleshoot/condition-reasons/#repeatable-migrations)
  says how to clear it. `RepeatableMigrationsUnsupported` no longer exists.
- **An applied record no file carries stops nothing.** A repeatable migration
  whose file was deleted or renamed leaves its record, which Ptah leaves alone,
  and the resource converges as it would without it.
  `status.history.orphanedRepeatables` names the record, and the first history
  read that lists it sends one `RepeatableMigrationOrphaned` Warning with the
  command that deletes the record. The Warning
  [can be lost](../../troubleshoot/events/#an-event-can-be-lost), so the status
  list is the record.
- **A wait stops on every `Blocked` a person ends.** `kubectl ptah refresh
  --wait` and `kubectl ptah wait` stop with exit status 8 and the reason
  `Blocked` on a resource at rest in `Blocked` for the generation it has now,
  whatever the reason, a reason a later release adds included, and name the
  reason, the words status carries for it and what ends it. A database realm's
  refusal and a plan recorded under apply `Never` wait for no person and stop no
  wait, as before. A run nobody accounted for (`ApplyOutcomeUnknown`) stops a
  wait only once a reading after the run has left it standing: the operator's
  own next reading settles the run when nothing is pending, so until then a
  wait keeps running. The exit status of `refresh --wait` changes by case. A
  read that ended in `RepeatableMigrationUnfinished`, in a history verdict
  (`HistoryDirty`, `HistoryModified`, `HistoryOutOfOrder`, `HistoryAhead`,
  `ApplyOutcomeUnknown`), or in a schema's refusal at the Plan beside the
  reading its Observe recorded (`SchemaSourceUnreadable` or `SchemaInvalid`
  there, `DifferenceNotPlannable`, `DriftUndecided`, `ProtectedTable`, or a
  destructive plan `spec.policy.allowDestructive` does not allow) exited 0 and
  now exits 8, so `kubectl ptah refresh --wait && next-step` stops there. A
  read that ended in `SchemaSourceUnreadable` or `SchemaInvalid` at the
  Observe, or in `MigrationDirectoryUnreadable`, ran to its timeout with exit
  status 7 and now exits 8, and an engine the operator does not run now exits 8
  at once instead of at the timeout. `refresh --wait` stops only on the
  `Blocked` the read it asked for ended in, dated by `status.lastAttemptTime` on
  a schema and by the `lastTransitionTime` of `Progressing` on a migration, and
  says `the read ended Blocked`, as a read the verification policy refused now
  does too (`the read ended Blocked: PolicyRefused`, where it said
  `will not reach read: PolicyRefused`). A wait for `in-sync`, `approval`,
  `applied` or a source that ran to its timeout on such a resource now exits 8
  when two polls in a row find it, a destructive plan from before the wait
  included, which stops with `Blocked` rather than `PolicyBlocked`. A plain
  wait started after a fix outside the resource, such as a Git push or
  `ptah migrations repair`, stops on the `Blocked` from before the fix: run
  `kubectl ptah refresh <kind>/<name> --wait` instead, which waits for a read
  that begins after it. [Waiting for the operator](../../use/operations/#wait)
  has the rules.
- **`kubectl get ptahmigrationplans` no longer shows a `Steps` column.** Its
  path, `.spec.migrations.length()`, is not one the API server's JSONPath can
  evaluate, so it printed `<none>` for every plan. `kubectl ptah migration`
  lists the planned versions and repeatable migrations.
- **An upgrade that moves the executor no longer makes a running Apply
  unknown.** A release that moved the executor image or the Ptah version while
  an Apply's Job ran recorded that Apply `Unknown` at once, and a migration
  then waited for a person to establish what it did. The execution binding now
  waits for the Apply: its result is read under the binding it was dispatched
  under, the run is recorded with the outcome it reported, and the binding
  moves on the next pass. A Job that has stopped is read however late it is
  seen; a running one is waited for until the claim's database Lease term
  ends. A Job still running then, a Job that is gone, a Job, Pod or result
  that is not what the claim dispatched under the old binding, or a release
  that also moves the runner protocol or the controller-state version still
  records the Apply `Unknown`. While the binding waits, a migration's
  `Progressing` and a schema's `Applying` say it moves once the Apply's
  result is read. The upgrade to 0.2.16 is the first that waits, for an Apply
  whose Job matches the Job its recorded binding builds.
- **A block carries the date it began.** `status.blockedSince` on a
  `PtahSchema` and a `PtahMigration` records when a pass first stopped at
  `Blocked` for something a person has to change. It stays through the reads
  the interval repeats, a failed read waiting for its retry, a restart, a
  leader change and a spec edit, until a pass ends anywhere else. A schema under
  `apply: Never` that is `Blocked` by that policy carries none: with
  `ApplyDisabled`, or with `PolicyBlocked` or `DestructiveChangesDisabled` for a
  destructive plan its policy refuses. A migration's history read that finds
  nothing blocking clears the date, so an Apply carries none.
  `ptah_operator_blocked_seconds{family}` is the age of the oldest date, and the
  chart value `monitoring.prometheusRule.blockedAfterSeconds`, unset by default,
  renders `PtahOperatorResourceBlocked` over it. A duration over the phase could
  not do this, since the phase leaves `Blocked` at every read. A resource
  already `Blocked` at the upgrade gets its date at the end of its next pass,
  and its age counts from then.
  [Blocked resources](../../use/operations/#blocked-resources) says how to set
  the threshold and find what it counts.
- **Executor.** The verified executor is now Ptah v0.34.0, and the runner
  harness, the schema SQL readings, both History readings and the capacity
  calibration were measured with it. Each MySQL schema read also asks
  `information_schema.PARTITIONS` which tables are partitioned. A saved plan
  records under `omissions` each declaration its statements leave out, such as
  a MySQL table option in a schema planned for PostgreSQL
  ([stokaro/ptah#6395](https://github.com/stokaro/ptah/pull/6395)); the
  operator keeps them in the stored plan and shows none of them. A MySQL or
  MariaDB `CHECK`, generated column or expression default that held a quote or
  a character beyond ASCII and was planned again at every Plan now reads in
  sync ([stokaro/ptah#6381](https://github.com/stokaro/ptah/pull/6381)), and a
  view that reads a view whose name sorts after its own is created after it
  ([stokaro/ptah#6382](https://github.com/stokaro/ptah/pull/6382)), where
  v0.33.1's Apply failed with error 1146.

## 0.2.15

**Before you upgrade.** The manager image is new, so keep `--force-conflicts`
on the upgrade. The journal of a schema and a migration gains the outcome
`Undecided`, and a schema's drift summary takes the two categories Ptah
v0.33.1 adds, so the CRD schema version moves from 21 to 23. Once this
release's hook has updated the CRDs, 0.2.14's CRD hook refuses
[a rollback](../../use/operations/#rollback) to 0.2.14: a release's hook
refuses CRD schemas newer than the release reads. The executor moves to Ptah
v0.33.1, which retires the execution binding: approve again whatever was
waiting, after the resource has read its database with v0.33.1 and planned. Measured on
PostgreSQL 17, v0.29.4 reports a plan v0.29.3 saved against a table with rows
as stale, with nothing written in between, because the fingerprint keeps less
of a table's rows
([stokaro/ptah#6119](https://github.com/stokaro/ptah/pull/6119)). The binding
retires every such plan before an Apply could use it, so the approval you give
is for a plan v0.33.1 made.

Ptah Console 0.4.0 cannot review a plan that carries a field its plan reader
does not know. From this release on, a PostgreSQL plan records
`placed_schema` unless the connection URL pins a `search_path`, and from 0.2.16
on a PostgreSQL or MySQL plan records `omissions` when its statements leave a
declaration out. The console shows no SQL for such a plan and refuses to approve
it. Approve with `kubectl ptah` of the operator's version. Console 0.4.1 reads
both fields, and it is built for operator 0.2.19.

A `PtahMigration` whose artifact holds an `R__<identity>.sql` file now stops at
its history read. Since v0.30.0 Ptah reads such a file as a repeatable
migration, and the operator runs a versioned sequence only, so the resource is
`Blocked` with `RepeatableMigrationsUnsupported`, names the files, and
publishes no plan. Under v0.29.2 Ptah did not read the files at all: the
versioned migrations beside them ran, and the files never did. List them in the
directory each artifact is built from before you upgrade:

```sh
find migrations -name 'R__*.sql'
```

Remove them, and write what they did as versioned migrations.
[Repeatable migrations](../../troubleshoot/condition-reasons/#repeatable-migrations)
says what the refusal names. In a directory Ptah reads as Atlas migrations, the
next paragraph applies instead: v0.29.2 ran such a file as the next versioned
migration, and v0.33.1 refuses the directory.

Any other SQL file in a migration directory that Ptah does not read as a
migration now stops the history read as well
([stokaro/ptah#6313](https://github.com/stokaro/ptah/pull/6313)). Under v0.29.2
Ptah left such a file out and ran the migrations beside it, so the file never
ran. Now Ptah refuses the whole directory and names the file, and the
`PtahMigration` is `Blocked` with
[`MigrationDirectoryUnreadable`](../../troubleshoot/condition-reasons/#a-desired-file-ptah-could-not-read),
publishes no plan, and reads the directory again at its interval, at once when a
ConfigMap source changes, or when `kubectl ptah refresh` asks. Before, the
operator retried a history read that failed this way at every failure retry. In
a directory of Ptah's `NNNNNNNNNN_<name>.up.sql` and `.down.sql` files, the new
refusal covers every other `.sql` file at its top level: a `seed.sql` or
`notes.sql`, a name written with `.UP.sql`, `.DOWN.sql` or `.SQL`, a version of
fewer than ten digits, and the `._` files macOS `tar` adds to an archive. In a
directory Ptah reads as Atlas migrations it covers a `.sql` file whose name
starts with no version, and an `R__` file. A file that does not end in `.sql`,
such as a `README.md`, and a file in a subdirectory are still left out, and a
down file without its up file is refused as before. Measured with the v0.29.2,
v0.33.0 and v0.33.1 images on twenty directories, v0.33.1 refused exactly these.
For a directory of Ptah's files, this lists what it refuses:

```sh
find migrations -maxdepth 1 -type f -iname '*.sql' | grep -Ev '/[0-9]{10}_[^/]*\.(up|down)\.sql$|/R__[^/]+\.sql$'
```

For a directory of Atlas files, or to be sure, have the v0.33.1 image read the
directory the way a history read does, against an in-memory database, and name
what it refuses:

```sh
docker run --rm -v "$PWD/migrations:/m:ro" ghcr.io/stokaro/ptah:0.33.1 migrations status --db-url=sqlite:///:memory: --migrations-dir /m
```

Move a file that is not a migration out of the directory. To run it as one,
rename it to the next free version, as `NNNNNNNNNN_<name>.up.sql` with a
`.down.sql` beside it: the file never ran, so it is pending under its new name,
and the next Apply the migration's approval allows runs it. Then rebuild the
source. An OCI artifact pushed with an earlier Ptah can hold such a file, and
v0.33.1 refuses it before the history read: `ptah migrations pull`, which the
Job's `fetch-migrations` step runs, validates the artifact, so the operation
fails with `the fetch-migrations step exited 2, so the run never started` and is
tried again at each failure retry. Only `kubectl logs job/<job> -c
fetch-migrations` names the file, since the operator does not carry that step's
output, which can hold registry credentials. Check each directory and push the
artifact again with v0.33.1, whose `ptah migrations push` refuses such a
directory, before you upgrade.

A migration file whose first bytes are a UTF-8 byte order mark now runs, and
its revision row records the checksum of the file without the mark
([stokaro/ptah#6223](https://github.com/stokaro/ptah/pull/6223)). Under v0.29.2
the mark reached the server, PostgreSQL and MySQL refused the first statement,
and the resource stopped `Blocked` with `HistoryDirty`. That row still reads
dirty after the upgrade; remove it as
[Run it](../../use/recovery/#retry-failed-run) says, and the file applies. If
someone ran such a file by hand and recorded it with `ptah migrations repair
--version N --force`, the row holds the checksum with the mark, and after the
upgrade the resource stops `Blocked` with `HistoryModified`. Run the same repair
once more with v0.33.1 to record the checksum without the mark. List the files
in the directory each artifact is built from:

```sh
find migrations -name '*.sql' -exec sh -c 'for f; do [ "$(head -c 3 "$f" | od -An -tx1 | tr -d " \n")" = efbbbf ] && printf "%s\n" "$f"; done' sh {} +
```

A PostgreSQL schema that gives a column a collation, as `name text COLLATE "C"`,
now reads drift and plans that collation
([stokaro/ptah#6266](https://github.com/stokaro/ptah/pull/6266)). Every earlier
executor created such a column without its collation and read no difference.
Measured on PostgreSQL 17 against a schema v0.32.0 applied, v0.33.0 and
v0.33.1 report `columns_modified` and plans `ALTER TABLE ... ALTER COLUMN ... TYPE ... COLLATE`,
which rebuilds the indexes on the column. A column that holds a collation the
schema does not state is planned back to the database default the same way. The
operator rates `ALTER COLUMN ... TYPE` destructive, so the resource stops
`Blocked` with `DestructiveChangesDisabled` until `spec.policy.allowDestructive`
is set, and then waits for an approval, under `apply: Always` too. A MySQL
column Ptah created already had the collation it declares, and reads no new
drift. One whose collation differs from the declared one, because the column
was changed by hand or the schema gained a `COLLATE` later, now reads drift and
plans `MODIFY COLUMN`, which the operator rates destructive as well
([stokaro/ptah#6277](https://github.com/stokaro/ptah/pull/6277)). A database or
table whose default collation differs from the server's reads no drift on
either engine. To find the columns before you upgrade, search the schema files for
`COLLATE` and run this as the schema's login, with `public` replaced by each
schema the resource manages:

```sql
SELECT c.oid::regclass AS table_name, a.attname AS column_name, co.collname AS collation
FROM pg_attribute a
JOIN pg_class c ON c.oid = a.attrelid
JOIN pg_namespace n ON n.oid = c.relnamespace
JOIN pg_collation co ON co.oid = a.attcollation
WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p') AND a.attnum > 0
  AND NOT a.attisdropped AND co.collname <> 'default';
```

A column the query lists that the schema writes without `COLLATE` is planned
back to the default, and a column the schema gives a `COLLATE` that the query
does not list is planned to it. Write the collation the column should keep into
the schema, or plan the rebuild for a quiet hour.

On MySQL, v0.33.1 also compares a table's default character set and collation
where the schema declares them, and reports two new drift categories
([stokaro/ptah#6291](https://github.com/stokaro/ptah/pull/6291)):
`table_collations_changed` for a table whose default collation differs from the
declared one, and `column_charsets_converted` for a column whose character set
would convert. Both appear in `status.target.driftFindings`. Measured on MySQL
8.4, a plan that changes only a table's default, where every column states its
own collation, is `ALTER TABLE ... COLLATE` and converts no stored value: Ptah
rates it a warning, and the operator lets it run under `apply: Always`. Where a
column takes the table's collation, the same plan also resets the column with
`MODIFY COLUMN`, and a character set change converts the column's values; the
operator rates both destructive.

A PostgreSQL plan that drops and makes again a view or a materialized view
another role owns now ends with `ALTER VIEW ... OWNER TO` that role, or
`ALTER MATERIALIZED VIEW ... OWNER TO` for a materialized view
([stokaro/ptah#6166](https://github.com/stokaro/ptah/pull/6166)), and waits
for an approval as `Ownership`, under `apply: Always` too. Under v0.29.2 the
rebuild left the login as the view's owner. Since v0.30.1 Ptah's `schema
apply` refuses such a plan before any statement runs when the login may not
give the view back: it needs `SET` on the role on PostgreSQL 16 and later, membership in
it before 16, and the role needs `CREATE` on the view's schema
([stokaro/ptah#6196](https://github.com/stokaro/ptah/pull/6196)). `schema plan`
does not check owners, so the Plan meets the refusal in the `schema apply` dry
run it runs on the saved plan, and fails with `plan_refused: ptah refused to
plan the change (owner-transfer: ...)` or `(owner-schema-privilege: ...)`,
naming the statement and the role. To list
the views a rebuild would give back, run as the schema's login:

```sql
SELECT c.oid::regclass AS view, pg_get_userbyid(c.relowner) AS owner
FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE c.relkind IN ('v', 'm') AND n.nspname = 'public'
  AND c.relowner <> (SELECT oid FROM pg_roles WHERE rolname = current_user);
```

[PostgreSQL authority](../databases/#postgresql-authority) gives the grants.

A PostgreSQL schema before 17 whose generated column has a new expression now
reads `DifferenceNotPlannable`, with `InSync` and `Ready` false and Ptah's note
in `Ready`, where under v0.29.2 it read `InSync` with the old expression in
place. Such a server cannot change the expression in place, and Ptah plans no
statement for it ([stokaro/ptah#6165](https://github.com/stokaro/ptah/pull/6165)).
Make the change by hand or with a migration, or change the artifact back.
[A difference Ptah cannot plan](../../troubleshoot/condition-reasons/#a-difference-ptah-cannot-plan)
says what the resource does meanwhile.

A PostgreSQL generated column whose expression the server stores in its own
spelling, with parentheses or casts the schema does not write, now reads in sync
([stokaro/ptah#6312](https://github.com/stokaro/ptah/pull/6312)). Measured on
PostgreSQL 17, v0.29.2 read a stored generated column it had created from
`qty * price + 1` or `lower('L-' || id::text)` as drift and planned `ALTER
COLUMN ... SET EXPRESSION` at every Plan, which rewrites the table. The
operator does not rate that statement destructive, so under `apply: Always` the
schema applied it again every interval. v0.33.1 plans nothing for such a column
on PostgreSQL 16, 17 and 18. On PostgreSQL 18 a schema may now declare a
`VIRTUAL` generated column
([stokaro/ptah#6341](https://github.com/stokaro/ptah/pull/6341)). Ptah reads a
generated column the schema declares without a kind as `STORED`, and PostgreSQL
18 makes a `VIRTUAL` one of `GENERATED ALWAYS AS (...)` without `STORED`, so a
column created that way by hand or by a migration fails every Plan with
`invalid_plan_output` until the schema declares it `VIRTUAL`. Running `ptah
schema plan` against the database prints Ptah's sentence, which names the
column and both kinds. A column Ptah creates from such a declaration is
`STORED`.

A PostgreSQL schema file that gives a date or time column a relative time
literal for its default, as `created_at timestamptz DEFAULT 'now'`, or
`'today'`, `'tomorrow'` or `'yesterday'`, is now refused as a fault of the file
([stokaro/ptah#6299](https://github.com/stokaro/ptah/pull/6299),
[stokaro/ptah#6345](https://github.com/stokaro/ptah/pull/6345)). PostgreSQL
reads such a literal once, when it creates the table, so every row got that
moment. Measured on PostgreSQL 17, v0.29.2 created the column that way, read
drift on it, and planned `ALTER COLUMN ... SET DEFAULT 'now'` at every Plan,
which under `apply: Always` the schema applied again every interval. Under
v0.33.1 every Observe and Plan fails with `desired_source_unreadable` and Ptah's
sentence, which names the line and the column, and is tried again. Write a
function the server calls for each row, as `DEFAULT now()` or `DEFAULT
CURRENT_DATE`: the next Plan sets that default, and the schema then reads in
sync. To find them in the schema files:

```sh
grep -rniE "default[[:space:]]*\(?[[:space:]]*'(now|today|tomorrow|yesterday)'" schema/
```

The search also lists a text or enum column with such a default, which Ptah
accepts: only a date or time column, or a domain over one, is refused.

A MySQL or MariaDB view the database holds as `SQL SECURITY INVOKER` and the
schema declares with no mode now stops the schema's Plan
([stokaro/ptah#6105](https://github.com/stokaro/ptah/pull/6105)). An Observe
reports `views_modified`, as before, and the Plan fails at every retry with
`plan_refused: ptah refused to plan the change (view-security-option: <view>
sql_security)`, naming each such view. Under v0.29.2 such a plan replaced the
view as `SQL SECURITY DEFINER`, with the login the Apply ran as for its definer,
and waited for an approval as `SecurityDefiner`. A view that runs as its
definer, where the definer is another account than the schema's login, now
stops the Plan too when the plan would replace it
([stokaro/ptah#6109](https://github.com/stokaro/ptah/pull/6109)). The Plan
fails with `plan_refused: ptah refused to plan the change (view-definer: <view>
definer <account> account <login>)`. Under v0.29.3 the replacement made the
login the view's definer, so the view ran with the login's privileges. To find
both before you upgrade, list the views that could stop as the schema's login:

```sql
SELECT TABLE_NAME, SECURITY_TYPE, DEFINER FROM information_schema.VIEWS
WHERE TABLE_SCHEMA = DATABASE()
  AND (SECURITY_TYPE = 'INVOKER' OR DEFINER <> CURRENT_USER());
```

For an `INVOKER` view the schema declares without a mode, declare `INVOKER` to
keep it, `CREATE SQL SECURITY INVOKER VIEW` in a SQL schema file or
`security = INVOKER` in HCL, or `DEFINER` to change it. For a `DEFINER` view of
another account, point the schema's Secret at that account, or declare the view
`INVOKER`, which makes the login its definer. Either view can instead be listed
in `spec.policy.exclude`. A view only stops a Plan that would replace it.

A MySQL or MariaDB migration file that writes `DEFINER=` for another account
now stops its run before the first file when the login's grants show that it
may not name that account
([stokaro/ptah#6124](https://github.com/stokaro/ptah/pull/6124)). Where the
grants do not decide it, as for a MariaDB login that holds only `SUPER`, the run
goes ahead and the server answers as before. Under v0.29.3 the files before it
ran and the server refused the statement with error 1227. A definer inside a
mysqldump `/*!50013 DEFINER=... */` comment stops the run the same way
([stokaro/ptah#6126](https://github.com/stokaro/ptah/pull/6126)). Grant the
privilege the Pod log names, or have the file name the login.

A MySQL column comment with a backslash now reads in sync. Measured on MySQL
8.4, v0.29.2 wrote a comment the schema gives as `COMMENT 'a\\b'` with one
backslash, which MySQL reads as an escape, so the column held another comment
and read as drift at every Plan. v0.33.1 writes the backslash as declared
([stokaro/ptah#6356](https://github.com/stokaro/ptah/pull/6356)), so its first
plan against such a column is a `MODIFY COLUMN`, which the operator rates
destructive: the schema stops `Blocked` with `DestructiveChangesDisabled`
unless `spec.policy.allowDestructive` is set, and then waits for an approval.
After that Apply the column reads in sync.

On a MySQL server whose global `sql_mode` names `NO_BACKSLASH_ESCAPES`, a schema
with a backslash in a default, a comment or an enum value now fails every Plan
([stokaro/ptah#6342](https://github.com/stokaro/ptah/pull/6342),
[stokaro/ptah#6370](https://github.com/stokaro/ptah/pull/6370)). A saved plan
is written for the default `sql_mode`, and `schema apply --plan` refuses it on
such a session before any statement. Ptah reads the session's `sql_mode` and
does not set it, and the operator refuses a `sql_mode` parameter in the URL, so
the Plan's dry run fails with `invalid_plan_output: plan validation reported
failed rather than a dry run` at every retry, and neither the condition nor the
Pod log says why. Measured on MySQL 8.4, v0.29.2 stored `DEFAULT 'C:\\temp'` on such a
server with its backslash doubled. `SELECT @@GLOBAL.sql_mode` shows the
setting. Take `NO_BACKSLASH_ESCAPES` out of it, or keep backslashes out of the
schema's literals.

A client other than `kubectl` that deletes a Job the operator runs and names no
propagation is refused from this release: have it name
`propagationPolicy: Background`, as `kubectl delete` does. Nothing else.

- **Executor.** The verified executor is now Ptah v0.33.1, and the runner
  harness, the schema SQL readings, both History readings and the capacity
  calibration were measured with it. A migration's status and run now ask
  whether `schema_migrations_repeatable` exists, with the query that asks for
  `schema_migrations`, and a run adds the nullable `repeatable` column to
  `schema_migrations_log` where the log lacks it, as it added `run_reference`
  and `actor_origin`. Since v0.29.3 each view statement of a
  saved plan also records what the view held when the plan started, as
  `before_plan` ([stokaro/ptah#6099](https://github.com/stokaro/ptah/pull/6099)),
  and each MySQL view statement its `SQL SECURITY` mode before and after, as
  `sql_security`
  ([stokaro/ptah#6098](https://github.com/stokaro/ptah/pull/6098)). The
  operator reads neither, so a plan raises the privilege changes it raised
  under v0.29.2, as
  [Plans that change privileges](../../reference/plans-and-approvals/#privilege-changes)
  describes. A MySQL view the login defines is now replaced with
  ``CREATE OR REPLACE DEFINER=`<login>`@`<host>` VIEW``, which also raises
  `Definer`.
- **An exclude entry keeps the constraint it names.** Since v0.33.0 a
  `spec.policy.exclude` entry that names a constraint through its table keeps
  it out of the plan under every spelling: `t.c` or `t.c[type=constraint]`,
  `t.c[type=index]` for a primary key or a `UNIQUE` constraint, and
  `t.c[type=check]` for a `CHECK`
  ([stokaro/ptah#6256](https://github.com/stokaro/ptah/pull/6256),
  [stokaro/ptah#6264](https://github.com/stokaro/ptah/pull/6264)), and on
  PostgreSQL an `EXCLUDE` constraint
  ([stokaro/ptah#6247](https://github.com/stokaro/ptah/pull/6247)). Measured on
  PostgreSQL 17 and MySQL 8.4, v0.32.0 planned to drop a primary key or a
  `UNIQUE` constraint under `[type=index]`, the index of a `UNIQUE` constraint
  under `[type=constraint]`, a `CHECK` under `[type=check]` and an `EXCLUDE`
  constraint under every selector, and on MySQL a `MODIFY COLUMN` on the
  columns of an excluded key. Each of those plans was destructive, so it
  stopped the resource unless `allowDestructive` was set. A database a plan
  like that was applied to has lost the constraint; check it.
- **A MySQL temporal default converges.** Measured on MySQL 8.4, v0.32.0 read a
  `datetime` column it created with `DEFAULT CURRENT_TIMESTAMP` or `DEFAULT
  now()` as drift and planned `MODIFY COLUMN` at every Plan, which the operator
  rates destructive. v0.33.0 compares expression defaults by the server's
  operator precedence
  ([stokaro/ptah#6284](https://github.com/stokaro/ptah/pull/6284)) and reads
  the same table as in sync. A default in parentheses, as `DEFAULT (1 + 2)`,
  which v0.32.0 refused as a fault of the schema file on either engine, is now
  read ([stokaro/ptah#6248](https://github.com/stokaro/ptah/pull/6248)).
- **A type change under a generated column.** A PostgreSQL plan that changes
  the type of a column a stored generated column reads now drops the generated
  column, changes the type and adds the column back with its indexes, after a
  check that fails when the drop would take something the plan does not
  restate ([stokaro/ptah#6250](https://github.com/stokaro/ptah/pull/6250)).
  Measured on PostgreSQL 17, v0.32.0 planned the type change alone, and the
  server refused it with SQLSTATE 0A000. The `DROP COLUMN` makes the plan
  destructive.
- **The retry names the forced repair.** `ptah migrations up --allow-dirty`
  refuses a revision whose statement outcome is unknown, or whose file has
  another statement count than the run recorded, and since v0.33.0 its message
  names `ptah migrations repair --version N --force`, where it named the
  repair without the flag, which refuses that row
  ([stokaro/ptah#6232](https://github.com/stokaro/ptah/pull/6232)).
  [A row in `state=pending`](../../use/recovery/#failed-pending-row) quotes it.
- **The revision table is created only when it is missing.** A migration
  Apply now asks whether `schema_migrations` exists and sends `CREATE TABLE IF
  NOT EXISTS` only for a table the catalog does not show
  ([stokaro/ptah#6234](https://github.com/stokaro/ptah/pull/6234)). PostgreSQL
  and MySQL check the privilege to create before the name, so a login with
  only DML on a revision table someone else created was refused before. The
  restored-history readings show the question where the `CREATE` was, and the
  acceptance audits already admitted it, since History asks the same.
- **A foreign key to columns no key covers.** Ptah's sentence for it now goes
  on to say that a primary key, `UNIQUE` constraint or unique index must key
  exactly those columns
  ([stokaro/ptah#6233](https://github.com/stokaro/ptah/pull/6233)), and the
  `desired_schema_invalid` message carries the longer sentence.
- **A refused view is named.** When Ptah refuses a plan with
  `view-security-option` or `view-definer`, the `ReconciliationFailed` message
  now names each view Ptah's report lists, with the option, or with its definer
  and the login, as in `plan_refused: ptah refused to plan the change
  (view-security-option: orders_view sql_security)` and `plan_refused: ptah
  refused to plan the change (view-definer: orders_view definer owner@%
  account ptah@%)`, where it named the code alone. It names the first eight
  that fit in 512 bytes and counts the rest. A refusal whose report lists no
  view reads as before.
  [A Plan that stops without saying why](../../troubleshoot/condition-reasons/#a-plan-that-stops-without-saying-why)
  says what the message carries. Since v0.30.0 a PostgreSQL view is named with
  its schema, as `public.orders_view security_invoker`.
- **A view owner the server would refuse.** Since v0.30.1 Ptah's `schema apply`
  refuses a PostgreSQL plan that gives a view or a materialized view to a role
  the server lacks, to one the login may not give it to, or to one without
  `CREATE` on the view's schema, before any statement runs
  ([stokaro/ptah#6196](https://github.com/stokaro/ptah/pull/6196),
  [stokaro/ptah#6199](https://github.com/stokaro/ptah/pull/6199)). `schema plan`
  does not check owners: the operator reads the code from the `schema apply` dry
  run its Plan runs on the saved plan, and an approved plan's Apply meets the
  same check before its first statement. The message
  names the code, the statement, the role and what is missing, as in
  `plan_refused: ptah refused to plan the change (owner-transfer: ALTER VIEW
  "public"."my_docs" OWNER TO "reporting" role reporting connected ptah lacks
  SET)`. A schema can now declare a view's owner
  ([stokaro/ptah#6166](https://github.com/stokaro/ptah/pull/6166)), and every
  `OWNER TO` raises `Ownership`.
  [A Plan that stops without saying why](../../troubleshoot/condition-reasons/#a-plan-that-stops-without-saying-why)
  lists the codes.
- **PostgreSQL names carry their schema.** On a PostgreSQL URL every statement
  of a plan now names the object's schema, as `CREATE TABLE
  "public"."customers"`, where v0.29.2 wrote the name alone
  ([stokaro/ptah#6132](https://github.com/stokaro/ptah/pull/6132)). A name the
  schema writes without one is placed where the dev database resolves it, or,
  with no dev database, in the login's current schema, and the saved plan records that
  schema as `placed_schema`, which the operator reads. A review that compares a
  plan's SQL across the upgrade sees every PostgreSQL statement change. Since
  v0.30.1 `schema drift` names objects the same way
  ([stokaro/ptah#6204](https://github.com/stokaro/ptah/pull/6204)).
  `driftFindings` counts kinds of difference and does not change, and a fault
  of the schema file that an Observe or a Plan stops on still reads as `schema
  validate` prints it, without the schema.
- **A plan can carry notes.** Since v0.30.0 Ptah can write a note into a plan
  about a change it found and did not plan. `kubectl ptah plan` prints each note
  where Ptah placed it, and `-o sql` leaves them out. A plan of notes and no
  statement is not published, and the schema reads `DifferenceNotPlannable`, as
  above. For a program that reads plans through `pkg/planread`, `Plan` and
  `DisplayPlan` gain `Notes`, and `annotations` is no longer an unread field.
- **New columns keep their declared order.** A plan that adds columns to a
  table now adds them in the order the schema declares them, where v0.29.2
  sorted them by name
  ([stokaro/ptah#6158](https://github.com/stokaro/ptah/pull/6158)), so a table
  that gains columns holds them in the order one created from the schema does.
- **PostgreSQL publications.** Since v0.31.0 a PostgreSQL schema may declare a
  logical replication publication with `CREATE PUBLICATION`
  ([stokaro/ptah#6216](https://github.com/stokaro/ptah/pull/6216)), where
  v0.29.2 refused the schema file. A schema that declares none leaves the
  publications the database holds alone, as before. Once it declares one, its
  plan drops each publication it does not declare, which makes the plan
  destructive, and creates the ones it declares, which raises no privilege
  change. [PostgreSQL authority](../databases/#postgresql-authority) says what
  the login needs. Ptah reads publications only when the read covers every
  schema of the database: under a URL that pins `search_path` in a database
  with another schema, a declared publication is never created, and the schema
  reads `DriftUndecided`, as below.
- **A declared object Ptah could not decide is not in sync.** Where Ptah's
  read cannot decide whether a declared object exists, its drift check fails
  without finding drift and lists the object as `undecided`
  ([stokaro/ptah#3850](https://github.com/stokaro/ptah/pull/3850)). The
  operator refused that report, and every Observe failed with
  `invalid_observed_state`. A plan that changes nothing and lists undecided
  objects now sets
  [`DriftUndecided`](../../troubleshoot/condition-reasons/#a-declared-object-ptah-could-not-decide):
  `DriftDetected` is unknown, `InSync` and `Ready` are false, nothing is
  published, and `Ready` and a Warning Event name each object and Ptah's
  reason. Such a plan used to read as in sync where an exclusion removed the
  rest of the drift, and the read after an Apply that left an undecided object
  failed at every attempt; it now ends the proof without recording the Apply as
  converged, and the journal records `Verified` with the new outcome
  `Undecided`. `kubectl ptah wait --for applied` and `settle --wait` stop on it
  and say that Ptah could not decide some declared objects.
- **A proof that meets a fence ends.** When Ptah refused the read after an
  Apply because the plan would change a protected table, the proof stayed
  owed: the resource held the database realm and its finalizer, the next pass
  claimed the same read again, and the journal recorded nothing. The read now
  ends the proof `Blocked` with `ProtectedTable`, records no Apply as
  converged, and releases the realm, and the journal records `Verified`
  `DriftRemains`, so `kubectl ptah wait --for applied`, `approve --wait` and
  `settle --wait` stop on it. A read after an Apply that finds only a
  difference Ptah cannot plan ends the proof the same way, with
  `DifferenceNotPlannable`. A fence refusal, in a proof or not, now also sets
  `DriftDetected` true with `ProtectedTable`, where it kept the value the
  Observe before it wrote.
- **A refused re-plan stops asking for an approval.** Under `apply:
  OnApproval`, a plan waiting for an approval whose next Plan Ptah refused for
  a protected table left `ApprovalRequired` true beside `Blocked`, with no plan
  in status to approve. The condition now turns false with
  `PlanNoLongerCurrent`. The same holds when the next Plan finds only a
  difference Ptah cannot plan.
- **A plan stays valid while rows are written.** A saved plan's fingerprint now
  records only whether each table holds rows
  ([stokaro/ptah#6119](https://github.com/stokaro/ptah/pull/6119)). Measured on
  PostgreSQL 17, a v0.29.4 plan still applied after 2,000 rows and an `ANALYZE`
  on a table that held rows, where v0.29.3 refused its own plan as stale, so a
  busy database no longer sends a waiting plan back to be planned and approved
  again. The first row of an empty table still makes the plan stale.
- **A removed table's policy and a rebuilt view.** A PostgreSQL plan that
  removes a table whose row-level security policy reads a view the plan
  rebuilds now drops the policy first, and the rebuild's drops carry no
  `CASCADE` ([stokaro/ptah#6118](https://github.com/stokaro/ptah/pull/6118),
  [stokaro/ptah#6123](https://github.com/stokaro/ptah/pull/6123)). Under v0.29.3
  the `CASCADE` took the policy and the Apply stopped at its `DROP POLICY` with
  SQLSTATE 42704 and rolled back; both were measured on PostgreSQL 17. Each
  rebuilt view's drop now records the `security_invoker` the view held, so a
  view made again with the same value is no longer raised as `SecurityDefiner`,
  while the policy the plan drops still raises `RowSecurityPolicy`.
- **A PostgreSQL trigger whose function lives in another schema.** Ptah's read
  now also selects the schema of the function each trigger runs, and names the
  function with that schema when it is not the schema the read resolves names
  in ([stokaro/ptah#6129](https://github.com/stokaro/ptah/pull/6129)), where
  v0.29.4 read the name alone. A schema that names such a function without its
  schema still matches what the database holds. The function Ptah generates for
  a trigger is recognized as the trigger's own in whatever schema holds it: a
  plan that removes the trigger drops the function there, and one that replaces
  the trigger keeps the function where it is rather than creating a second one
  ([stokaro/ptah#6131](https://github.com/stokaro/ptah/pull/6131),
  [stokaro/ptah#6136](https://github.com/stokaro/ptah/pull/6136)). The
  acceptance suites hold no trigger whose function is outside the read's
  schema, so this is Ptah's measurement.
- **A definer a migration's login may not name.** The run is refused before its
  first file, as `Failed` with nothing committed, and the Pod log names the
  file, the definer, the login and the privilege.
  [A definer the login may not name](../../troubleshoot/condition-reasons/#a-definer-the-login-may-not-name)
  says what to grant. Since v0.29.5 the check reads a definer inside a
  mysqldump `/*!50013 ... */` comment as the server does, and refuses it before
  the first file
  ([stokaro/ptah#6126](https://github.com/stokaro/ptah/pull/6126)). Where a
  file of the run creates or renames an account or a role, the check does not
  ask whether a definer exists, so a MySQL login that holds `SET_ANY_DEFINER`
  without `ALLOW_NONEXISTENT_DEFINER` is not refused a definer an earlier file
  of the same run creates, and the server decides. On MariaDB it leaves
  `DEFINER=CURRENT_ROLE` and a host-less definer, which may name a role, to the
  server. Measured on MySQL 8.4 with v0.29.5's `migrations up --tx-mode none`,
  the command a run under `spec.policy.transactionMode: none` runs, a run whose
  first file creates the definer a later view names applied in full, and a run
  whose view names its definer inside `/*!50013 ... */` was refused before its
  first file.
- **A refused Apply says why in its Pod log.** When Ptah refuses the plan an
  Apply was given, the runner now writes Ptah's sentence to the operation Pod's
  log, as it does for a failed Apply, and `Applying` ends with the command that
  reads it. Status still names the refusal by its code, as in
  `apply_refused: ptah refused the approved plan (definer-privilege)`, so the
  log is where such a refusal names the privilege to grant.
  [What a failed Apply leaves in its Pod log](../../use/operations/#failed-apply-log)
  says what the line carries.
- **A field Ptah adds to an effect.** `kubectl ptah plan` and
  `planread.LoadForDisplay` no longer name one under `Unread fields:`, and
  `planread.Load` no longer lists one when it refuses a plan for another field.
  An effect record ignores the fields it does not declare, so such a field never
  stopped either read, and naming it beside a field that did pointed at the
  wrong one.
- **A PostgreSQL dev database an ordinary role owns.** Ptah used to list a dev
  database's user mappings from `pg_user_mapping`, which only a superuser may
  read, so a Plan whose `spec.dev` connected as an ordinary role failed before
  it compared anything, with `permission denied for table pg_user_mapping`.
  v0.29.3 reads `pg_user_mappings` instead
  ([stokaro/ptah#6095](https://github.com/stokaro/ptah/pull/6095)). The
  acceptance suites run no dev database, so this is Ptah's measurement.
- **An unqualified table and a login's own schema.** On a PostgreSQL URL that
  pins no `search_path`, a login whose current schema is not `public`, such as
  a role that owns a schema of its own name, resolves an unqualified table name
  to that schema. A plan that would create such a table there and drop the
  table of that name from another schema, with its rows, is now refused, and
  the Plan fails with
  `plan_refused: ptah refused to plan the change (declaration-refused)`
  ([stokaro/ptah#6097](https://github.com/stokaro/ptah/pull/6097)). Ptah's
  sentence in the Pod log names the qualified spelling that keeps the table
  where it is; write the table that way, or pin `search_path` in the URL.
- **An orphaning deletion of an operation Job is refused.** `kubectl delete job
  --cascade=orphan`, `orphanDependents: true`, and a deletion that names no
  propagation, which `batch/v1` orphans by default, would leave an operation
  Job `Terminating`: the garbage collector has to take the Job's owner
  reference off each Pod, and the Pod-intent webhook refuses that. A new
  admission policy refuses such a deletion of a Job the operator labels as its
  own, for every caller, and its message names `Background`.
  [Suspension and deletion](../../use/operations/#suspension-and-deletion) says
  how to keep an Apply's log without orphaning its Pods, and how to release a
  Job an orphaning deletion left `Terminating`.
- **An orphaning deletion of a Job only named like an operation Job
  finishes.** The Pod-intent webhook refused to let the garbage collector take
  the owner reference off a Pod of any Job whose name starts the way an
  operation Job's does, such as `ptah-apply-nightly`, so
  `kubectl delete job --cascade=orphan` of such a Job of your own left it
  `Terminating`. It now admits that change when neither the Pod, nor the Job's
  Pod template, nor the Job carries the operator's labels. It still refuses it
  when it cannot read the Job, when the Job is gone, and when another Job now
  holds its name. An update that moves a Pod to another Job is decided the
  same way, by the Job it leaves; one that moved a Pod without the operator's
  labels off an operation Job was admitted before.
- **A source access refused at fetch time says why.** Before an Observe, a
  Plan, or a migration's History or Apply fetches a credentialed source, a step
  of the operation Job checks the access again: `validate-source-authority`
  for an OCI source, and the fetch step itself for Git and HTTPS. A refusal
  there used to read only that the step exited 2. The message now names the
  step and then says what a Resolve says of the same grants, code and
  sentence, which names the grant, key, field or host that refused it and
  never a credential's value.
  [A source access refused before the fetch](../../troubleshoot/condition-reasons/#a-source-access-refused-before-the-fetch)
  shows the message.

## 0.2.14

**Before you upgrade.** The manager image is new, so keep `--force-conflicts`
on the upgrade. The CRDs do not change. The executor moves to Ptah v0.29.2,
which retires the execution binding: approve again whatever was waiting, after
the resource has read its database with v0.29.2 and planned. An `exclude`
entry that names a PostgreSQL row-level security policy by its schema and its
own name, such as `public.notes_owner[type=policy]`, names nothing under
v0.29.2, and `notes.notes_owner[type=policy]`, which names it through its
table, names nothing under v0.29.0
([stokaro/ptah#6070](https://github.com/stokaro/ptah/pull/6070)). Change such
an entry in a `PtahSchema`'s `spec.policy.exclude` or a `PtahMigration`'s
`spec.policy.driftCheck.exclude` once the operator runs v0.29.2. Between the
upgrade and that change, a schema plans a `DROP POLICY` for a policy it does
not declare: a destructive
plan, which no apply policy runs without an approval, so do not approve it. A
drift check reads the policy as drift unless the migrations create it as the
target holds it. Nothing else.

- **Executor.** The verified executor is now Ptah v0.29.2. The runner harness,
  the schema SQL readings, both History readings and the capacity calibration
  were taken again with it: the SQL each read sends, the plans and the frames
  the runner returns are the ones v0.29.0 gave. A plan of a PostgreSQL schema
  file `pg_dump` wrote no longer renames each primary key whose name it quotes,
  such as `"Order_pkey"`, to itself, so such a schema can converge where every
  plan used to carry the renames, and `CREATE SEQUENCE ... OWNED BY
  public.t.id` in a schema file now names the column `id` of `public.t`
  ([stokaro/ptah#6066](https://github.com/stokaro/ptah/pull/6066)).
- **A selector that matches nothing is still silent.** Since v0.29.2 a drift
  check warns on standard error about an `exclude` selector that matched no
  object ([stokaro/ptah#6069](https://github.com/stokaro/ptah/pull/6069)), as
  a schema plan already did. The runner reads no standard error of either
  command, so neither warning reaches the resource or the Pod log. Read each
  selector against the scope
  [Check the schema against its history](../../use/migrations/#drift-check)
  describes.

## 0.2.13

**Before you upgrade.** The manager image is new, so keep `--force-conflicts`
on the upgrade. The CRD schemas gain a migration's drift check, so the CRD
schema version moves from 20 to 21. Once this release's hook has updated the
CRDs, 0.2.12's CRD hook refuses [a rollback](../../use/operations/#rollback)
to 0.2.12: a release's hook refuses CRD schemas newer than the release reads,
and 0.2.12 reads none of the new fields. The executor moves to Ptah
v0.29.0, which retires the execution binding: approve again whatever was
waiting, after the resource has read its database with v0.29.0 and planned.
A schema Apply that sends a statement now creates the table
`ptah_schema_apply_log` in the target database, as the login in the schema's
Secret, and writes a row to it before its first statement and one when it ends. A tool that lists the tables a
database should hold, or an audit that alerts on `CREATE TABLE`, has to expect
that table. Under the MySQL and MariaDB grant
[MySQL authority](../databases/#mysql-authority) documents, the login can create
the table and not insert into it, so both rows are lost while the Apply ends as
before. Where you want the rows, grant `INSERT` on the table once an Apply has
created it. A MySQL or MariaDB migration login without `ALTER` on
`schema_migrations_log` loses that log's rows from its first run under v0.29.0,
and `RunLogged` goes `False` with `LogEntriesLost`; add the two columns
[Who the database's log names](../../use/migrations/#who-the-databases-log-names)
shows before the upgrade. A database audit that lists what the executor sends
has to expect the statements the executor bullet names. A schema Apply now
writes its approver's username to `ptah_schema_apply_log`, so a privacy review
that covers `schema_migrations_log` has a second table to cover.
An installation that renders the chart's rules needs
Prometheus 2.42 or later, and a `PrometheusRule` CRD from Prometheus Operator
0.66 or later: an older CRD does not declare `keep_firing_for`, so the API
server drops it with a warning, or refuses the object under strict field
validation. `PtahOperatorUnresolvedApply`, `PtahOperatorResourceOverdue`,
`PtahOperatorOperationStalled` and `PtahOperatorLockReleaseOwed` now clear 30
seconds after the reading that clears them, so anything that waits for their
resolution waits that much longer. Nothing else.

- **A migration can check its schema against its history.**
  `spec.policy.driftCheck` names a shadow database by a Secret key, and every
  Apply then asks Ptah to replay the applied migrations into it and compare the
  result with the target before any pending migration runs
  ([#1054](https://github.com/stokaro/ptah-operator/issues/1054)). A target
  that differs stops the run with reason `SchemaDrifted`, a check that cannot
  decide stops it with `DriftCheckUnsupported`, and a shadow it cannot use
  with `ShadowDatabaseUnavailable`; nothing pending runs, and the revision
  table is as it was. The plan binds the shadow's identity, so an approval
  does not carry over to another shadow. `exclude` names objects the
  comparison leaves out, such as the tables a `PtahSchema` manages in the same
  database ([#1093](https://github.com/stokaro/ptah-operator/issues/1093)),
  and the plan binds the list too. A resource without the field runs as
  before.
  [Check the schema against its history](../../use/migrations/#drift-check)
  says what the shadow needs.
- **A schema Apply leaves a record in the database.** Since v0.28.0 Ptah keeps
  a log of each schema Apply that sends a statement
  ([stokaro/ptah#6014](https://github.com/stokaro/ptah/pull/6014)): a `started`
  row before the first statement, and one when the Apply ends with its outcome
  and the statement it stopped at, both naming the plan and its digest. A write
  the database refuses changes neither the outcome nor the exit status, and of
  what Ptah reports about those writes the operator reads only the run
  reference, so a lost row shows nowhere in the resource. Nothing is written for
  a dry run, a stale plan Ptah refuses, or a plan with no changes.
  [What the operator records](../../use/audit/#coverage) lists the table.
- **The migration log gains two columns.** Since v0.28.0 Ptah adds
  `run_reference` and `actor_origin` to `schema_migrations_log`, nullable, and adds them to a
  log an earlier build created on the first run that writes to it.
- **Both logs name the approver and the run**
  ([#1062](https://github.com/stokaro/ptah-operator/issues/1062)). A schema
  Apply now passes Ptah the username admission stamped on the approval it
  consumed, percent-encoded as a migration's is, or
  `system:ptah-operator:apply-always:<namespace>/<name>` under `apply: Always`.
  An Apply of either family also passes where that name came from, `admission`
  or `policy`, which Ptah stores in `actor_origin`, and the claim's
  `operationID` as the run reference, which Ptah stores in `run_reference` on
  every row, so a journal entry finds the rows of its run. The runner refuses a
  result whose rows Ptah reports under another reference, or under none, and
  the operation ends uncertain, as for a result it cannot read. Rows an
  earlier release wrote keep both columns empty.
  [Joining one change across the record](../../use/audit/#joins) says how to
  read them.
- **A `$` in a resource reaches the runner as written.** The kubelet expands
  `$(VAR)` and reduces `$$` to `$` in each literal value of a container's
  environment, and the operator passed what a resource names to the runner in
  such values, so a schema's `exclude` or `protectedTables` entry `public.a$$b`
  reached Ptah as `public.a$b`, and one naming `$(HOME)` reached it with that
  variable's value in its place. A Git source's address, path, branch and tag,
  and an HTTPS source's address and path, were read the same way. The Job now
  doubles each `$`, so the process reads the value the resource holds.
- **Executor.** The verified executor is now Ptah v0.29.0. Each schema read of
  both engines leaves `ptah_schema_apply_log` out of its catalog queries, beside
  the migration tables it already left out, and sends nothing else new. The
  Apply adds `CREATE TABLE IF NOT EXISTS ptah_schema_apply_log` and an `INSERT`
  for each row, and on PostgreSQL a read of the table's owner before and after
  the `CREATE`. A migration run adds an `ALTER TABLE` of
  `schema_migrations_log` once, where the log lacks the new columns.
  `migrations up` can now check drift against the applied history
  ([stokaro/ptah#5994](https://github.com/stokaro/ptah/pull/5994)), and the
  operator asks it to for a migration whose policy names a drift check. A
  migration run now asks every file it selected what the file's transaction or
  its own text refuses before the first one runs
  ([stokaro/ptah#6052](https://github.com/stokaro/ptah/pull/6052),
  [#6055](https://github.com/stokaro/ptah/pull/6055)), such as a
  `CREATE INDEX CONCURRENTLY` inside the transaction the file runs in, and a
  refusal there applies none of them and writes no revision row. Under v0.26.0
  the files ahead of the refused one ran first.
- **A run refused before its first file names a migration only when it
  selected one.** Such a run's document does not say which file Ptah refused,
  so the `lastRun` message of a run of several files names none, and the Pod
  log holds Ptah's sentence, which names the file.
  [A migration that failed and committed nothing](../../troubleshoot/condition-reasons/#a-migration-that-failed-and-committed-nothing)
  shows both messages.
- **The state alerts hold through a failed read.** A scrape whose state read
  fails publishes none of the gauges these four alerts read, so a firing alert
  resolved on that scrape and fired again on the next one that read, and a
  receiver was told an incident nobody touched had ended and begun again. Each
  now carries `keep_firing_for: 30s`, which holds it, with the instant it
  began, through five failed reads in a row at a five-second scrape interval
  and one at fifteen seconds.
  [The chart's rules](../../use/operations/#unresolved-rules) says where the
  hold stops covering a gap.

## 0.2.12

**Before you upgrade.** The manager image is new, so keep `--force-conflicts`
on the upgrade. The CRD schemas gain the record of a migration run's
`schema_migrations_log` writes and the HTTPS source, so the CRD schema version
moves from 18 to 20. Once this release's hook has updated the CRDs, 0.2.11's
CRD hook refuses [a rollback](../../use/operations/#rollback) to 0.2.11: a
release's hook refuses CRD schemas newer than the release reads, and 0.2.11
reads neither field.
An installation that renders
the chart's rules gains `PtahOperatorJournalLinesDropped`. Set
`monitoring.prometheusRule.journalLinesDroppedWithin` to `""` to leave it out.
The executor moves to Ptah v0.26.0, which retires the execution binding:
approve again whatever was waiting, after the resource has read its database
with v0.26.0 and planned. Move `kubectl ptah` with the operator. A plan with a PostgreSQL view statement
now carries the `effects` Ptah records for it, and a plugin from an earlier
release names that field as one it does not read and refuses to approve the
plan or print it with `-o sql` or `-o json`. Ptah Console 0.3.2 still holds
approval for every plan, as the 0.2.10 notes say, so approve with
`kubectl ptah` from this release. On MySQL and MariaDB, declare the security
mode of every view the schema manages before the upgrade, with
`CREATE SQL SECURITY INVOKER VIEW` in a SQL schema file or
`security="INVOKER"` on a view annotation where the view reads with its
readers' rights. Ptah v0.26.0 reads a view's mode, and a view the database
holds as `INVOKER` that the declaration leaves without one is replaced as a
`DEFINER` view, whose definer is the login the Apply runs as. Under
`apply: Always`, a plan that replaces or alters a MySQL or MariaDB view now
waits for an approval. An alert or a script that matches `child_exit` or
`invalid_plan_output` to find an index on a table no declaration defines has to
match `desired_schema_invalid`, and an index on a column its table does not
declare now stops the Observe and the Plan with that reason rather than
reaching the database at Apply. A database audit that lists what the executor
sends has to expect the reads the executor bullet names. A consumer that reads
every condition of a `PtahMigration` has to expect `RunLogged`. A Git source
whose URL host, or whose credential Secret's `host`, holds a character outside
printable ASCII now stops before Ptah runs, and `allowedGitHosts` no longer
admits such a host: write an internationalized name in its `xn--` form in all
three places. A Git source over `https://` that selects no `transport.caFrom`
under a credential Secret holding `caSHA256` now stops before Ptah runs too,
where it sent the credential under the system roots: select the CA the Secret
pins, or remove `caSHA256` from the Secret if the system roots are what its
owner grants. Either refusal fails a Resolve with `invalid_git_access`; an
Observe, a Plan or an Apply that meets it in its fetch step stops with
`git_source_refused` in that step's termination message. An OCI source with
`registryAuthFrom` over HTTPS that selects no `transport.caFrom` under a
registry Secret holding `caSHA256` now stops before Ptah runs as well, where it
pulled under the system roots, and has the same two ways out. A Resolve or a
Verify fails with `invalid_oci_access`, and in an Observe, a Plan, or a
migration's History or Apply the `validate-source-authority` step exits with
status 2 before the fetch starts. A source over plain HTTP does not read the
pin. A database URL whose host holds a character outside printable ASCII,
written directly or percent-escaped, now stops every operation that reads the
database with `invalid_target` before the runner connects: write an
internationalized name in its `xn--` form. Nothing else.

- **A migration run says when the database lost its log entries.** Ptah
  writes an entry to `schema_migrations_log` before and after each migration,
  and a write the database refuses does not stop the run. Since v0.23.0 Ptah
  reports each entry it lost
  ([stokaro/ptah#5541](https://github.com/stokaro/ptah/pull/5541)), and the
  operator now records it: `status.lastRun.migrationLog` and the run's
  `RunFinished` journal entry count the entries the database accepted and
  refused, and name the first sixteen refused by version, state, SQLSTATE and
  MySQL error number. The new `RunLogged` condition is `False` with
  `LogEntriesLost` until a later run writes all of its entries, and `True` with
  `LogWritten` then. Neither carries Ptah's message, which can quote the value
  refused. The run's outcome does not change. `kubectl ptah migration` and
  `kubectl ptah history` print the record. The runner carries it as an
  optional field of the run it already reports, so the runner protocol stays 1.
  [A run whose log entries the database refused](../../troubleshoot/condition-reasons/#a-run-whose-log-entries-the-database-refused)
  says what to check.
- **A source can be an HTTPS download pinned by its digest.**
  `spec.desired.https` and `spec.artifact.https` name a URL, the SHA-256 of
  the bytes it serves, a format (`File`, `TarGzip` or `Zip`) and the path the
  resource reads, with an optional Basic or Bearer credential and a private CA.
  Every operation downloads the URL again and refuses other bytes, and nothing
  is stored in the cluster. A plan binds the URL, the path and the selected
  files, not the download digest, so an archive published again with the same
  files keeps its plan once the spec names the new digest.
  `ArtifactResolved` says `DownloadVerified`, and a source policy gains
  `allowedHTTPSHosts`. [From HTTPS](../../use/sources/#from-https) has the
  fields and what each interval costs in downloads.
- **Source hosts compare as ASCII.** The credential grant and a source policy
  compared a Git host with Unicode case folding, so a URL whose host held
  U+0130, which folds to `i`, matched a grant for the ASCII name while the
  transport dialed its IDNA form, another host. The runner and the source
  policy now refuse a host with any byte outside printable ASCII, written
  directly or percent-escaped, and compare the rest without ASCII case.
- **A database host compares as ASCII.** The target identity that binds a
  plan, an approval and a proof to a database lowercased the URL's host with
  Unicode case folding, so `db.İnternal` gave the identity of `db.internal`
  (the Kelvin sign read as `k` the same way), and an approval for one name
  held for the other. The runner now refuses such a host in the URL, the
  PostgreSQL `host` parameter or a MySQL `tcp(...)` address as
  `invalid_target`, and folds only ASCII case. Every other host, socket path
  and port gives the identity it gave before, so a stored plan or approval
  still names its database.
- **Executor.** The verified executor is now Ptah v0.26.0. Each PostgreSQL
  schema read now also reads the inherit and set options of a role membership,
  whether the role it runs as is a superuser, the foreign tables that keep an
  extension's foreign-data wrapper in use, the aggregates, collations, foreign
  tables, event triggers and publications it does not compare, and each
  trigger's arguments, all from `pg_catalog`. Each MySQL view read selects
  `SECURITY_TYPE`. A MySQL revision table Ptah creates is now
  `ENGINE=InnoDB DEFAULT CHARSET=utf8mb4`; one that exists keeps its own.
  Ptah now rates a partition `DETACH` that leaves its parent destructive
  itself, which the operator already did, so such a plan is held as before.
- **A view's invoker rights are read from what the plan does.** 0.2.11 raised
  `security_invoker` named by `CREATE OR REPLACE VIEW` whatever its value, so a
  plan that changed the body of a view stating the option waited for an
  approval under `apply: Always` even where the option kept its value. Ptah
  v0.26.0 records what each PostgreSQL view statement does to the view's
  security options, before and after, read from the database the plan was
  computed against, and the operator reads `security_invoker` from that record.
  A change on a view that existed is raised in either direction, and an option
  that keeps its value raises nothing, so such a body change now runs
  unattended. A view the plan drops and creates again, as Ptah rebuilds one it
  cannot change in place, is read the same way against the value its drop
  recorded. A new view is raised when it reads with its readers' rights. One
  that states `security_invoker=false` is no longer raised, as one that states
  nothing is not. A view the plan makes after a drop that may have taken it
  without a record of what it held, through a `CASCADE`, `DROP OWNED` or a
  `DROP VIEW` Ptah records nothing for, is raised whatever it states: before,
  one made again with no option took its owner's rights unapproved. A
  statement Ptah records nothing for is otherwise read from its SQL as before.
  [Plans that change privileges](../../reference/plans-and-approvals/#privilege-changes)
  has the rule.
- **Every MySQL view a plan replaces waits under `apply: Always`.** A MySQL or
  MariaDB view runs with its definer's rights unless it says
  `SQL SECURITY INVOKER`, and `CREATE OR REPLACE VIEW` and `ALTER VIEW` set the
  mode afresh. Ptah records no effect for a MySQL view, and the statement does
  not say what the view held, so the operator now records `SecurityDefiner` for
  every such statement. A new view is raised only when it states
  `SQL SECURITY DEFINER`. Before, no MySQL view was raised.
- **An index fault is `desired_schema_invalid`.** Ptah v0.26.0 checks every
  index of the desired schema before drift and plan compare anything, and stops
  on the first one it refuses
  ([stokaro/ptah#5845](https://github.com/stokaro/ptah/pull/5845)). The
  Observe or the Plan fails with `desired_schema_invalid` and validate's line,
  such as
  `schema.sql: index "i": names table "nowhere", which no declaration defines`,
  on the same retry as any other fault of the file.
- **A refused MySQL index build ends `Failed`.** A MySQL migration whose
  `CREATE INDEX` or `CREATE UNIQUE INDEX` the server refuses on an InnoDB table
  now ends `Failed` rather than `Unknown`
  ([stokaro/ptah#5838](https://github.com/stokaro/ptah/pull/5838)): it leaves no
  `status.unresolvedRun` and takes no acknowledgment, and the revision row
  reads `state=failed`. That row's `error` quotes the database, and MySQL's
  answer to a duplicate key names the duplicate value; the runner keeps it out
  of the run's record and message, but a person or a tool that reads the
  revision table reads it. Any other DDL statement the server refuses, and an
  index build whose answer was lost, still end `Unknown`.
  [A row in `state=pending`](../../use/recovery/#failed-pending-row) has both.
- **A plan that would drop an extension under a foreign table is refused.**
  Where the database holds a foreign table on an extension's foreign-data
  wrapper and the declaration drops the extension, the Plan fails with
  `invalid_plan_output` and Ptah's sentence, which names the extension and the
  foreign table and says to drop the foreign table first
  ([stokaro/ptah#5898](https://github.com/stokaro/ptah/pull/5898)). Before, the
  plan held `DROP EXTENSION` and the server refused it at Apply.
- **A PostgreSQL Apply the database rolled back still reads `Unknown`.** Ptah
  v0.26.0 reports a schema Apply as `failed` once the database confirmed it
  rolled back every statement it sent
  ([stokaro/ptah#5737](https://github.com/stokaro/ptah/pull/5737)). The runner
  passes that on as `apply_failed` where it said `apply_outcome_unknown`, and
  the journal, the `ApplyOutcomeUnknown` Event and the observation that follows
  are as before: Kubernetes can start more than one Pod for a Job, and one
  Pod's report does not speak for the others.
- **An alert for dropped journal lines.** `PtahOperatorJournalLinesDropped`
  fires when any manager replica dropped a journal line within
  `monitoring.prometheusRule.journalLinesDroppedWithin`, 10 minutes by default.
  A dropped line reached no collector, so any drop counts, and the alert renders
  with the rules rather than waiting for a threshold.
  [Dropped journal lines](../../use/operations/#journal-lines-dropped) says what
  to check.

## 0.2.11

**Before you upgrade.** The manager image is new, so keep `--force-conflicts`
on the upgrade. The CRD schemas gain the fields a schema's Apply journals, so
the CRD schema version moves and [a rollback](../../use/operations/#rollback)
to 0.2.10 is refused once this release has updated the CRDs. Under `apply: Always`, a plan that changes an existing
PostgreSQL view's `security_invoker`, or changes the definition of a view that
states it, now waits for an approval bound to it. A plan published before the
upgrade that holds such a statement and waits for an approval is planned again
and asks for a new one. A dashboard or an alert that reads
`ptah_operator_plans_total` or
`ptah_operator_approvals_total{outcome="required"}` for `family="schema"`, or a
script that counts `ApprovalRequired` Events, has to expect one count for each
plan rather than one for each read of a plan waiting for approval. A script or
an alert that matches the text of a `MigrationJobCleanupDeferred` Event has to
match `has no cleanup scheduled, so it stays until it is deleted by hand or
with its owner` in place of `keeps its own deadline because its cleanup could
not be scheduled`, and has to expect no such Event for a Job its claim names by
UID while that Job is still running. A claim that never recorded its Job's UID
now records it before the TTL is asked for, so such a Job gets no such Event
either where admission admits the TTL. A dashboard or an alert on
`ptah_operator_applies_total{family="migration",outcome="started"}` has to expect
a count for an Apply whose Job's UID is recorded only as its run goes `Unknown`,
once for each such run. A migration Job an earlier release left
without a TTL stays until you delete it. A script that runs `kubectl ptah
refresh --wait` or `kubectl ptah wait --for read` on a resource whose read ends
in the verification policy's refusal of the artifact now gets exit status 8
with `PolicyRefused`, where it ran to the timeout and exited 7. The resource
may have been refused already, or in sync until a tag moved. A refusal from
before the request does not stop the wait; only the refusal the requested read
ends in does. A script that approves a schema plan again once its approval goes
`Stale`, or an alert on
`ptah_operator_approvals_total{family="schema",outcome="stale"}`, has to expect
an approval recorded before the interval ended to be consumed by an Apply and
then marked `Stale` by the proof after it, as every applied approval is, rather
than marked `Stale` before any Apply. Read `Consumed` to tell the two apart. A
plan approved just before its interval ended now takes one approval and counts
one `stale` outcome, where it took two of each. A Plan retried after a failure
no longer counts a `stale` outcome or records a `LeaseContinuityLost` Warning
Event. A script that acts on the exit
status of a `kubectl ptah` wait on a migration run has to expect the statuses
the bullet on waits under two managers' clocks lists. A namespace with a
ResourceQuota on `count/ptahresultrecords.operator.ptah.run` should leave room
in it for one `retired` record per operation, as [A quota on result
records](../../use/operations/#result-record-quota) says.
The manager Pod now asks for a 60-second termination grace period, so a policy
that refuses or lowers `terminationGracePeriodSeconds` has to allow 60 seconds.
An alert on `MigrationJobCleanupDeferred` can now fire for a read-only
migration Job too, including one a suspension leaves running. A `PtahSchema`
records the same Warning under the new reason `SchemaJobCleanupDeferred`.
Either Warning can now also name a finished Job its claim harvests, a
succeeded, failed or uncertain Apply's included, where admission answers the
Job's TTL with Forbidden or Invalid. A
script that reads the `kubectl logs` command out of the
`MigrationRunUncertain` Event of a `PtahMigration` deleted with the default
propagation finds none there now. A script or an alert that matches the whole
text of a `PtahSchema`'s `ApplyOutcomeUnknown` Event has to expect
`; last reported before that:` and what the schema last reported after it, on
an Apply whose Pod never ran, and on a deleted schema
`the PtahSchema is being deleted, so nothing will observe the database:` and
how the Apply ended in place of `observing database state`. A deleted schema
whose Apply's executor ran and stopped now records that Apply: an alert on
`ptah_operator_applies_total{family="schema",outcome="uncertain"}` or on
`ptah_operator_failures_total{family="schema",stage="apply"}` counts it once,
and `ptah_operator_operation_duration_seconds` records it with
`outcome="uncertain"` where it recorded `canceled`. Such records count in
`ptah_operator_unresolved_attempts` until the deleted schema goes, so
`PtahOperatorUnresolvedApply`, which is critical and has no pending period, can
fire for a schema deleted while its Apply runs: for about 30 seconds past the
Apply's deadline when its Pod never started, and for a pass when its executor
ran and stopped. `kubectl ptah suspend --wait` on a `PtahSchema` no longer
waits for the Job of a read that an execution-binding change retired or whose
database lock epoch moved, unless the read serves a post-apply proof: the
resource reports `Suspended` while that Job may still run, and a
`SchemaJobCleanupDeferred` Warning names the Job. On a schema whose proof read
runs a Job this release cannot confirm, it now waits for that Job to stop, up
to 60 seconds past the Job's deadline, which can outlast the five-minute
default of `--wait-timeout`. 0.2.10 retried such a read at once without waiting
for its Job. A script or a GitOps tool that deletes a `PtahSchema` or a
`PtahMigration` with `--cascade=orphan`, `propagationPolicy: Orphan` or
`orphanDependents: true`, or deletes one that carries the `orphan` finalizer
without naming a propagation, is now refused and has to name `Background`, the
default. A live `PtahSchema` whose Apply's executor the kubelet ended with
reason `ContainerStatusUnknown` now counts in
`ptah_operator_unresolved_attempts`, and can fire `PtahOperatorUnresolvedApply`,
until the Apply's execution deadline and grace period have passed and a reading
follows. With `resultDelivery.enabled=false`, the failure either family records
for such an executor still says `the result log is gone:`, now followed by the
container and the Pod the kubelet lost rather than the refusal of a
log read. A script that reads the `kubectl logs` command out of an
`ApplyOutcomeUnknown`, `MigrationRunUncertain` or `MigrationRunFinished` Event,
`Applying` or `status.lastRun.message` finds none where every executor of the Job
ended that way, or where every Pod of the Job ended with no status for its
executor or with its executor last reported waiting, and an alert on Warning
Events can see the new reasons `PodStuckTerminating`, on a `PtahMigration` and
on a live `PtahSchema` as well, `ReadJobOverdue`, and `ApplyPodGone`, on a
`PtahMigration` and on a deleted `PtahSchema`. Where a Job's cleanup TTL could not
be set, as for a Job the deletion of a `PtahMigration` orphaned, that pointer is
no longer left out: it says the log is there `until the Job is deleted`, with
the same `kubectl logs` command. A deleted `PtahSchema` whose Plan, or whose
read that proves an Apply, runs past its Job's deadline, the grace of its Pods
and 30 seconds no longer waits for that Job: it hands the database Lease back
and goes while the Pod may still read, and records the proof `Unknown`. A
script that waits for a `PtahMigration` to be deleted, for an acknowledgment of
its run to be taken, or for its database to be free, after its Apply Pod was
deleted with `--force` or its Apply Job was deleted, or after PodGC marked its
Apply Pod `Failed` over an executor it had not seen stop, has to allow until
the end of the Apply's term, the time the `ApplyPodGone` Warning names. A script
that reads a `PtahSchema`'s `Ready` while its claim waits for the database lock
sees reason `WaitingForDatabaseLock` where it saw `OperationInProgress`, or,
for a read tried again after a failure, the failure's reason, which
`ReconciliationFailed` still carries.
A script or an alert that reads `child_exit` from an Observe or
`invalid_plan_output` from a Plan of a schema whose row file Ptah refuses as
outside its working directory reads `desired_source_unreadable` now.
A script that reads the text of `kubectl ptah schema` or `migration`, rather
than `-o json`, finds the `kubectl ptah history` command where it found a
`kubectl get` of the namespace, when more than five approvals or acknowledgments
name the resource, and one more line before the closing `kubectl events` line.
Operation Pods now read every credential from a file in a Secret volume, so a
policy that refuses a Secret volume in a Pod, or admits only the volumes it
knows, has to admit `database-url`, `development-database-url`,
`registry-credentials` and `git-credentials`, each of them keys of a Secret the
resource already names. A script or an alert that matches the text of a
`PodConfigurationError` Event or condition has to match
`MountVolume.SetUp failed for volume "database-url" : secret "<name>" not found`
in place of `secret "<name>" not found`, and
`references non-existent secret key: url (volume database-url reads Secret <namespace>/<name>)`
in place of `couldn't find key url in Secret <namespace>/<name>`. A missing
database Secret or key now stops the Pod before its init containers run, where it
stopped only the operation container once the source was fetched. A Job 0.2.10
dispatched is adopted and supervised as before.

Every read-only Job, a `PtahSchema`'s Observe, Plan, Verify and Resolve and a
`PtahMigration`'s Resolve, Verify and History read, is now created with
`ttlSecondsAfterFinished: 300`. An admission policy of your own that refuses a
Job created with a TTL has to admit it on those Jobs. A script that reads a
finished read Job or its Pod log has to expect both gone five minutes after the
Job finished, whether or not the operator had read it. An alert on
`SchemaJobCleanupDeferred` or `MigrationJobCleanupDeferred` no longer fires for
a read-only Job this release creates.

The manager now writes each journal entry it stores as one JSON line on its
standard output; its diagnostic log stays on standard error. A pipeline that
collects the manager's container log receives these lines too, and they name
approvers and acknowledgment authors by username, as the journal does. A parser
that reads every line of that log as a diagnostic record has to skip the lines
whose `logger` is `journal`.

PostgreSQL 16.x joins the supported release lines. Run 43292445627 of the
Added database lines workflow passed the whole lifecycle on it on every
supported Kubernetes minor at the pinned Ptah build. A cluster on 17.x or 18.x
has nothing to change for that.

A MySQL account made from [MySQL authority](../databases/#mysql-authority) as
0.2.10 showed it can hold more than its one database. The page named the
database bare, in `GRANT ... ON app.* TO 'ptah'@'%'`, and while
`partial_revokes` is off, MySQL's default, such a grant reads `_` and `%` in the
name as wildcards: a grant on `my_app` also covers `myXapp` and every other
database the pattern matches on that server. On MySQL 8.4.13 an account granted
that way created a table in `myXapp`. The page now writes the name in backquotes
with both escaped. Where the managed database's name holds `_` or `%`, read what
the account holds:

```sql
SHOW GRANTS FOR 'ptah'@'%';
```

A line that names the database with no backslash before each `_` or `%`, such
as `` ON `my_app`.* ``, is the pattern. Revoke it as it is spelled there, and
grant the same privileges on the escaped name:

```sql
REVOKE SELECT, CREATE, ALTER, DROP, INDEX, REFERENCES, TRIGGER, EXECUTE, SHOW VIEW ON `my_app`.* FROM 'ptah'@'%';
GRANT SELECT, CREATE, ALTER, DROP, INDEX, REFERENCES, TRIGGER, EXECUTE, SHOW VIEW ON `my\_app`.* TO 'ptah'@'%';
```

`SHOW GRANTS` then names `` `my\_app`.* ``, and the account is refused in
`myXapp`.

[PostgreSQL authority](../databases/#postgresql-authority) now lists
`TEMPORARY` on the database beside `CONNECT`. Ptah reads a declared column's
type and default back from a temporary table, and without the privilege a
column can read as changed on every plan. A new database grants `TEMPORARY` to
`PUBLIC`, so a login has it unless that grant was revoked. If it was:

```sql
GRANT TEMPORARY ON DATABASE app TO ptah;
```

- **`kubectl ptah history`.** `kubectl ptah history schema/NAME` or
  `migration/NAME` prints the lifecycle journal the resource's status keeps, in
  the order the operator recorded it and from when it is complete, then every
  approval and run acknowledgment that names the resource by name and UID,
  oldest first. Reading the journal needed `jsonpath` and `jq`, and a resource
  with more than five decisions sent the reader to a list of the whole
  namespace. Each entry shows its plan, decision, Job and outcome, folded
  failures show their count and the last time, a schema's Apply names the
  `Verified` entry that proved it or says the proof is still owed, and each
  plan and decision an entry names is marked as still stored or not. An entry
  an earlier release wrote without the UIDs that would join it says so, and a
  status with no journal reads differently from an empty one. `-o json`
  carries every field of every entry. It needs `get` on the resource; listing
  plans and decisions is optional.
  [What a resource kept of its past](../../use/read-a-plan/#history) has the
  rest.
- **`kubectl ptah schema --details` and `migration --details`.** The views
  printed none of the operation a resource has claimed, a schema's proof still
  owed after an Apply, a Lease release or binding retirement still owed, or a
  migration's revision rows, and `-o json` carried only the view. `--details`
  prints every status field the plugin's API version knows after the view,
  each labeled by its API name, with a line that says what a claim knows of its
  Job (confirmed by UID, a create attempted, not created yet, or not confirmed
  for a claim that marks nothing before its create), that an Apply's own result
  is not the reading that proves it, and that an acknowledgment is a statement
  rather than proof. With `-o json` it adds `details.status`, the status as the
  plugin decodes it. Without the flag neither output changes. [Every status
  field the plugin knows](../../use/read-a-plan/#details) has the rest.
- **`kubectl ptah settle` gives up a proof whose target moved.** A schema whose
  URL Secret names another target than the plan its Apply ran from stops with a
  `kubectl annotate` command in its message, and the value had to be copied out
  of it. `kubectl ptah settle schema/NAME` reads the value from the message and
  writes the same annotation, and nothing else. It prints how the journal
  records the Apply's end and what the operator gives up when it takes the
  statement, and changes nothing, with exit status 4, on a schema that has not
  stopped there or a value that no longer matches it. `--expect` names the
  value you read, so a stop that moved to another target since is refused
  rather than settled. `--wait` waits until the operator has taken the
  statement.
  [Settle from the command line](../../use/recovery/#settle) has the details.
- **A view's invoker rights wait for an approval.** `ALTER VIEW ... SET
  (security_invoker=true)` ran unattended under `apply: Always`, and the view's
  readers then needed rights of their own on the tables it reads, so a read that
  worked could start failing. The operator now records `SecurityDefiner` for
  `security_invoker` set to any value or reset by `ALTER VIEW` or
  `CREATE OR REPLACE VIEW`. It read only `false` and `off` before, so a value
  Ptah wrote as `0` or `no` ran unattended as well. Ptah restates a view's
  options when its definition changes, so such a change waits too, as a
  `CREATE OR REPLACE FUNCTION` does. `CREATE VIEW` is read as before. A
  `CREATE SCHEMA` for a schema the URL leaves out still runs unattended;
  [Databases and privileges](../databases/#postgresql) says what it does under
  the documented login.
- **A waiting plan counted once.** A scheduled read of a schema clears the plan
  it waits on and publishes the same plan again when the database has not
  changed. The plan counter, the required-approval counter and the
  `ApprovalRequired` Event took that plan for a new one, so a plan waiting for a
  day under a short interval was counted, and announced, once for each read.
  They now follow the plan's `PlanPublished` entry in `status.journal`. A plan
  already published still records an `ApprovalRequired` Event, and counts as
  `required`, each time it starts asking: after something withdrew its
  requirement, or after an edit of `spec.policy.apply` such as `Never` to
  `OnApproval`. [Events](../../troubleshoot/events/) lists the cases. Migrations
  keep the plan they wait on in status through a read, so their counters did not
  move.
- **A migration Job left running by an unknown run is collected.** A migration
  Apply whose outcome went `Unknown` while its Job was still running, as when a
  release changed the executor or the Job under it, kept its Job until the
  resource was deleted, and the Job held a place in a `count/jobs.batch` quota.
  So did a Job that had finished when the database lock changed hands under its
  run. Where the claim recorded the Job's UID, the Job now takes its cleanup TTL
  by the rule every migration run keeps its Pod log by, once it stops, and the
  Warning that said a running Job's cleanup could not be scheduled is gone.
- **A migration Job its claim never recorded is collected too.** A migration
  Apply claim that never recorded its Job's UID, as when the manager stopped
  between creating the Job and recording it, left the Job without a cleanup TTL
  once its run went `Unknown`, because admission admits that TTL only on the Job
  a claim names by UID. The claim now records the UID of the Job under the name
  it reserved, where the resource owns that Job and the Job is the one the claim
  fixes, before the TTL is asked for, and the Job takes its TTL by the same rule.
  A run recorded `Unknown` before the claim could read that name names the Job
  when the claim records it. A Job the claim does not fix, such as one under
  another execution epoch, is never recorded, and a `MigrationJobCleanupDeferred`
  Warning names it when the claim goes. A TTL write that meets a newer version of
  the Job, as when the Job controller has just written its status, keeps the
  claim for the next pass, which asks again, where it used to leave the Job with
  no TTL.
- **A recorded approval wins over a due read.** An approval the operator had
  recorded in `status.plan.approval` when the interval ended was spent by the
  read that followed: the read's observation marked it `Stale` although the
  plan did not change, and the same plan waited for a second approval. The
  Apply it authorizes now runs first, and the read-only proof after the Apply
  reads the database. An automatic Apply under `apply: Always` and an approval
  not yet recorded still wait for the read. A read requested on a schema with
  a recorded approval follows its Apply too, and the `ReadRequested` Event now
  says so.
- **Waits under two managers' clocks.** After a leader failover the manager that
  writes a resource's status can run a clock behind or ahead of the one before
  it, and some waits put times the two had written in order. A wait now counts a
  reading by a new stamp and decides a migration run by the reading the operator
  records on it, `status.lastRun.verification`. So
  `kubectl ptah wait migration/... --for applied` now exits 8 with
  `CompletionNotProved` when the reading after the run was of another database,
  where it exited 0, or 7 at its timeout under skew. It also ends at the
  read-back itself, which is in `Planning` when the read-back found more
  migrations pending. Under skew it keeps waiting where it exited 0 on a
  migration suspended before the history was read back, or 8 with
  `NotConverged` on one its realm blocked, and exits 0 where it timed out with 7
  on a read-back dated before the run's end.
  `kubectl ptah approve migration/... --wait` and `wait --for applied --plan`
  keep waiting under skew where they exited 8 with `CompletionNotProved` on a
  migration suspended or blocked by its realm before the read-back, and exit 8 with
  `CompletionNotProved` where they timed out after a reading of another database
  dated before the run's end. A wait for `in-sync`, `approval` or `read`, and the
  `--wait` of `refresh`, `resume` and `set-source`, exits 0 under skew where it
  timed out on a reading dated before the one before it. With one clock as
  well, `wait --for applied` now goes by the run's record when the resource
  moves on before the next poll: it exits 0 where it exited 8 with
  `NotConverged` on a resource blocked after a read-back that found it in sync
  or pending, and 8 with `NotConverged` where it exited 0 after a read-back that
  was blocked. A run that an operator older than 0.2.10 recorded carries no
  verification, so `wait --for applied` still dates its reading by the run's
  end.
- **The receiver says why it could not verify a runner's token.** A result
  receiver that could not complete a TokenReview, or read the Pod a token is
  bound to, answered the runner 503 and logged nothing, so nothing told a
  receiver denied `tokenreviews` from one the API server answered slowly. The
  manager now logs a `result-receiver` line for each with the namespace and Pod
  the request names, and the API server's `code` and `reason`, such as `403`
  and `Forbidden`, or `deadlineExceeded` where no status came back. It never
  logs the token or the text of an answer: a review that returns an error says
  so without its text. An authority check that reached no verdict after the
  runner authenticated, with either Pod tokens or client certificates, answered
  503 silently as well, and now logs `result authorization reached no verdict`
  the same way, or that it is waiting for the Job's adoption or the Pod's pin.
- **Result cleanup under a full quota.** A quota that refused the `retired` record
  stopped cleanup in a live namespace: the collector asked again every 30 seconds,
  nothing started the retention window, and the operation's records stayed. Once the
  operation's Job is gone, the collector now starts the window with a foreground
  deletion of the result and credential records, as it already did in a terminating
  namespace, and the records go an hour after it. A `ResultRetirementQuotaExceeded`
  Warning Event on the `PtahSchema` or `PtahMigration` names the quota. While the
  Job exists, the collector retries with backoff up to every 5 minutes.
- **The kubelet's words stay on an Apply whose Pod never started.** An Apply
  whose Secret or key is missing reports the kubelet's words while it waits. A
  `PtahMigration` Apply past its Job's deadline then recorded only `result frame
  not found`, and an Apply that ended another way before its result was read
  recorded only how it ended: its inputs changed, as when `urlFrom` is pointed at
  the Secret that exists, its Job was deleted, replaced or left without its
  owner, a release changed an execution component under it, or, on a
  `PtahMigration`, its database Lease changed hands or the resource was deleted.
  Those records now carry the words after that sentence, as what was last
  reported: `status.lastRun` and `Blocked` on a `PtahMigration`, and
  `ReconciliationFailed` on a `PtahSchema`. A deleted `PtahMigration` keeps them
  in its `MigrationRunUncertain` Warning Event, and now looks at the Pod while
  it waits for it, so a Pod that starts in that wait takes them off. Nothing is
  added when the claim's own Job reports a Pod that succeeded.
  [Before the Secret exists](../../reference/credentials-and-admission/#external-secret-stores-not-synced)
  has the messages.
- **A deleted schema's Apply is never discarded in silence.** A `PtahSchema`
  deleted while its Apply ran discarded the claim with no record and no Event
  when the Job's one Pod showed its executor terminated. That included an
  executor that never started: at the Job's deadline the kubelet stops a Pod
  whose container still waits on a missing Secret and marks the container
  terminated with reason `ContainerStatusUnknown`, so the case where why the Pod
  never ran matters most left nothing. A `ContainerStatusUnknown` termination now
  proves nothing: the deletion records the outcome as unknown, keeps the last
  report, and holds the database until the Apply's execution deadline and its
  grace period have passed. An executor that ran and stopped is recorded as well,
  since nothing read its result, and the database goes back without that wait.
  Every Apply ending of a deleted schema, including a database Lease that changed
  hands while it waited, leaves an `ApplyOutcomeUnknown` Warning Event that says
  the schema is being deleted and how the Apply ended, as a deleted
  `PtahMigration` leaves `MigrationRunUncertain`. A Pod that started since the
  last look leaves the last report out of the Lease and lost-Job endings too.
- **More endings keep why the Pod never ran.** The same words now follow an Apply
  whose Job stopped being its claim's after the inputs moved, whose claim could not
  build its Job again because its plan was deleted, whose Job a newer release
  builds differently, whose Job left more than one Pod, or whose Pod does not match
  what its claim built. On the last two, a Pod that shows its executor started
  leaves the words out. A Pod the API server refused to create is covered as well:
  an Apply or a read still refused at its Job's deadline recorded only `result
  frame not found`, and now carries the refusal after it and points at no Pod log;
  a refusal the Job got past by creating a Pod is left out. A `PtahSchema` Apply
  keeps the words when its database Lease changed hands, where the write that
  records the lost Lease used to replace them, and when the schema is deleted while
  its Apply runs. Its `ApplyOutcomeUnknown` Event now carries
  them, which is what stays of a deleted schema, and a deleted schema looks at the
  Pod while it waits for it, as a deleted `PtahMigration` does.
  [Before the Secret exists](../../reference/credentials-and-admission/#external-secret-stores-not-synced)
  lists each of these endings, and
  [Execution](../../reference/execution/#meshes-and-policy-engines) says what a
  refused Job records.
- **A slow Job-write webhook no longer spends an approval.** A dispatch gave
  its mark, create, read-back and record 15 seconds, while the chart gives the
  manager's Job-write webhook 30. A webhook slower than 15 seconds made the
  manager give up on its own create, which reads as an outcome nobody
  established, so a single manager retired the Apply as `Unknown` and the
  approval was spent. The dispatch now waits 40 seconds, so the API server
  answers first: the Job is created, or the create is refused and the
  dispatch is withdrawn with the approval kept. The write that withdraws or
  retires the claim no longer runs on the ended context, so it lands at once
  instead of on a later pass. A stopping manager now takes up to 50 seconds to
  finish such a dispatch, and its Pod's termination grace period is 60
  seconds, up from Kubernetes' default 30. `webhook.controllerWriteTimeoutSeconds`
  is unchanged. While the webhook does not answer, each attempt holds the
  family's one reconcile worker for those 30 seconds, and the family's other
  resources wait behind it. A refused create is now withdrawn when something
  wrote the resource while admission ran, such as an annotation, a label or
  `kubectl ptah refresh`: the write made the withdrawal conflict, and the Apply
  ended `Unknown` with its approval spent.
- **A webhook's 500 denial keeps the approval.** The manager's Job-write
  webhook answers a read it could not make with code 500, and the API server
  keeps that code on the webhook's denial. The dispatcher read every 500 other
  than a failed webhook call as an outcome nobody established, so it retired
  the Apply as `Unknown` with its approval spent, although nothing had been
  stored. An answer that reads `admission webhook "..." denied the request` is
  now a refusal whatever its code: the dispatch is withdrawn and the next pass
  makes the create again.
- **A Job another manager is still creating is waited for.** After a node
  pause two managers act at once until the old leader's lease runs out, and one
  of them could read the other's dispatch mark before that manager's Job create
  landed. It found no Job and retired the Apply as `Unknown` at once, with the
  approval spent. A manager that finds a mutating claim marked, with no Job UID
  recorded and no Job, now writes nothing for 55 seconds from the first time it
  saw it so, and calls the Job lost only after that. An Apply whose manager
  died between its mark and its create therefore goes `Unknown` up to a minute
  later than before, and a manager that restarts in that time waits again. A
  claim that recorded its Job's UID, and a resource being deleted, do not
  wait.
- **A refused read-only migration Job is collected.** A read-only migration
  claim that could not confirm the Job under its name, as after a release that
  changed the Job, ran again under a new attempt and left that Job with no TTL,
  so the Job and its Pod stayed until the resource was deleted, and nothing named
  them. Admission admits the TTL only on a finished Job the active claim names by
  UID. Where the Job is the one the claim fixes, the claim now waits for the Job
  to stop, as it waits for a Job it supervises, and gives it the five minutes a
  harvested Job gets before it runs again, recording the Job's UID first if it
  never did. It waits at most the Job's `spec.execution.activeDeadlineSeconds`, 15
  minutes by default, plus the termination grace its Pods are given and 30
  seconds, and `Progressing` names the Job meanwhile. A Job admission would
  refuse, such as one under another execution epoch, is left at once, and so is
  one that has not finished by then.
  A `MigrationJobCleanupDeferred` Warning Event names the Job it leaves.
- **A read-only migration claim over another Job runs again.** A read-only
  migration claim whose Job under its reserved name had been replaced, or was no
  longer owned by the resource, asked for that Job's cleanup TTL before it moved
  to a new attempt. Admission refuses that TTL on a Job the claim does not name
  by UID or does not own, so every pass failed on the refusal, and the read never
  ran again. The claim now moves to a new attempt at once, as a schema claim
  does, and writes nothing to that Job.
- **A deleted migration no longer points at a log it takes with it.** A
  `PtahMigration` deleted while its Apply waited records the run `Unknown`, and
  its `MigrationRunUncertain` Warning Event said the Pod log stayed for 24 hours
  and gave the `kubectl logs` command. The next pass releases the resource, and
  the garbage collector deletes the Job and its Pod with it, so the command found
  nothing. The Event now names the Job and says the Job and its Pod are deleted
  with the resource, and `UnresolvedRunDiscarded` says the same while the Job
  stands. A `FailedApplyLogShortened` Event no longer fires for such a Job. To keep
  the log, follow it with `kubectl logs -f` from before the delete, as
  [Suspension and deletion](../../use/operations/#suspension-and-deletion) says.
- **More read-only Jobs are collected when their claim lets go.** Several
  read-only claims let go of the Job under their name and left it with no TTL:
  a `PtahSchema` claim that could not confirm its Job, as after a release that
  changed the Job, a claim of either family discarded because its resource was
  suspended, and a migration claim retired because an execution component
  changed. Admission admits the TTL only on a finished Job the active claim
  names by UID, so the Job and its Pod stayed until the resource was deleted,
  and nothing named them. A `PtahSchema` claim that could not confirm its Job,
  and a migration claim a rotation retires, now wait for a Job they can confirm
  to stop, by the bound the entry on a refused read-only migration Job gives,
  and give it the five minutes a harvested Job gets. `Ready` names the Job while
  a `PtahSchema` claim waits.
  A claim that never recorded the Job's UID records it first. Suspension
  prevents new operations but does not stop one already running, and a TTL only
  removes a Job that has finished, so a suspended claim does not wait, including
  one a migration rotation was holding: a Job that has finished gets its TTL as
  the claim goes, and a Warning names one still running, which stays until it is
  deleted. A TTL write that fails for any reason but a refusal fails the pass
  and keeps the claim, so the next pass asks again. A new
  `SchemaJobCleanupDeferred` Warning Event names a Job a `PtahSchema` claim
  leaves with no TTL. A `PtahSchema` claim a binding change retires already
  waited for its Job; a TTL write admission refuses there no longer fails the
  pass, and a Warning names the Job. A `PtahSchema` Plan whose database lock
  epoch moved while its Job ran waited for that Job with no bound, renewing the
  Lease, and failed every pass on a refused TTL write. It now waits by the same
  bound, and a Warning names a Job it leaves. A migration being deleted records
  the UID of an Apply Job its claim never recorded before it asks for that
  Job's TTL, and a Job deleted before that TTL was asked for is no longer named
  by a Warning.
- **A read-only wait ends at the Job's stop bound and gives way to suspension.**
  A `PtahSchema` claim a binding change retired waited for its read-only Job
  with no bound, and the resource ran nothing else until the Job stopped, which
  a Job that carries only `FailureTarget` never does. It now waits no longer
  than the Job's deadline, the grace of its Pods and 30 seconds, and a
  `SchemaJobCleanupDeferred` Warning names a Job still running then. That
  claim, and a Plan whose database lock epoch moved while its Job ran, waited
  for the Job under `spec.suspend` too. Neither waits once the resource is
  suspended, and the Warning names a Job they leave running; a deletion still
  waits for the Plan's Job, by the same bound. The retired claim also renews
  the Lease it holds while it waits. It let the Lease run out before, so a Job
  that outlasted the Lease could let another claimant take the realm, and a
  proof whose Lease changed hands is recorded `Unknown`. A suspended
  `PtahSchema` claim that serves a post-apply proof is the exception, here and
  in the entry above: the proof keeps its Lease and runs to its end under
  suspension, so a proof read whose Job this release cannot confirm waits for
  that Job by the same bound and gives it its TTL before it reads again.
  [Suspended, and losing a lock](../../reference/reconciliation/#suspended-and-losing-a-lock)
  says what a suspended resource still waits for.
- **An orphaning deletion is refused.** `kubectl delete --cascade=orphan` on a
  `PtahSchema` or a `PtahMigration` left the resource `Terminating`: the garbage
  collector has to take the resource's owner reference off each dependent before
  the orphan finalizer comes off, and the controller-write webhook refuses that
  change to the `PtahResultRecord` objects the resource owns. A new admission
  policy refuses such a deletion instead, `propagationPolicy: Orphan` and
  `orphanDependents: true` alike, and a deletion that names no propagation of a
  resource that carries the `orphan` finalizer, which the API server would
  honor. Its message names `Background`, the default propagation. It runs in the
  API server, so it refuses no deletion because the manager is down, and the
  namespace controller, which names `Background`, is not refused. A resource an
  orphaning deletion left `Terminating` before the upgrade stays so until it is
  deleted again with `kubectl delete`, or its namespace is deleted, either of
  which takes the `orphan` finalizer off. The dependents that deletion already
  freed stay behind, as
  [Suspension and deletion](../../use/operations/#suspension-and-deletion) says.
- **A lost executor proves no stop on a live schema either.** The kubelet gives
  an executor it has no status for the reason `ContainerStatusUnknown`: one that
  never started, when the Job's deadline stops its Pod, and one the container
  runtime stopped reporting while it ran. A live `PtahSchema` took that for a
  stop: it recorded the outcome as unknown and read the database at once, while
  the container could still be running. It now reads the database only once the
  Apply's execution deadline and its grace period have passed, as a deleted
  schema does. With `resultDelivery.enabled=false`, neither family asks for such
  an executor's log, which the kubelet refuses; the log is taken as gone, so no
  pass waits for a frame to arrive in it. Neither family points at the Pod log of
  a Job whose every executor ended that way, since `kubectl logs` cannot read
  one, even where a delivered result says what Ptah wrote there. The live
  endings for a missing Job and for inputs that changed while the Job ran leave
  out the last report when a Pod of the Job shows its executor started, and a
  deleted schema whose claim never recorded its Job's UID reads that Job's Pods
  when its Lease changes hands. A deleted `PtahSchema` that waits on a Pod stuck
  terminating on a node that is gone said nothing about it. A
  `PodStuckTerminating` Warning Event now names the Pod, its node and the forced
  delete that ends the wait once the Pod's own grace period has run out,
  whether the deletion waits for its claim's Job or for the Pod of an Apply that
  has already ended, and
  [Suspension and deletion](../../use/operations/#suspension-and-deletion) says
  when to run it.
- **A refused cleanup of a harvested Job no longer stops the resource.** A
  claim asks for its finished Job's cleanup TTL as it harvests the Job: before
  it consumes the result or records a migration run, retries, or is discarded
  because its inputs changed. A failed or uncertain Apply asks for the TTL its
  log is kept by, 24 hours or the five-minute fallback, before its run or its
  unknown outcome is recorded. A refusal of that write, Forbidden from the
  controller-write webhook or Invalid from a ValidatingAdmissionPolicy such as
  one of your own or the guard of another manager version during an upgrade,
  failed every pass. The result was never consumed, a migration Apply's run was
  never recorded and its Lease stayed held, and the resource did not move
  again. Such a refusal now lets the pass go on, and a
  `SchemaJobCleanupDeferred` or `MigrationJobCleanupDeferred` Warning names the
  Job, which stays until it is deleted by hand or with its owner. Admission
  reads the claim as stored, so the pass goes on only where the stored claim
  still names the Job. Where another manager has moved the claim, the pass
  fails and the next one reads the claim again. A TTL write that fails for any
  reason but a refusal still fails the pass. Under a policy that refuses the
  manager's TTL patch, every harvested Job now stays instead, about 430 a day
  for each resource at the default 10-minute interval, until a
  `count/jobs.batch` quota refuses the next Job. Admit the patch. A schema pass
  that retries a result it cannot take asks for the TTL once, where it asked a
  second time and named the Job in a second Warning. A run or an unknown
  outcome recorded under such a refusal points at its Pod log until the Job is
  deleted, rather than at no log, since the log stays longest then.
- **A read is not waited for past its Job's stop bound.** A read Job whose Pod
  sits on a node that is gone carries only `FailureTarget` and never finishes. A
  deleted `PtahSchema` waited for such a Plan, or for the read that proves an
  Apply, with no bound and renewed the database Lease all along, so neither the
  resource nor the realm was let go. It now waits no longer than the Job's
  deadline, the grace of its Pods and 30 seconds, and then discards the claim,
  records the proof `Unknown` and goes. A Plan hands the Lease back without
  renewing it past the bound. A proof's Lease is the Apply's: deletion renews
  it once more and hands it back on the same pass. A live read in either kind
  that supervised a running Job, or waited for the Pods of a recorded Job that
  is gone, had no bound either; it now runs again under a new Job at that
  bound, whether or not the Job controller marked the Job `FailureTarget`. A
  Job controller that is down marks nothing, and a Plan's Lease was renewed for
  as long as it stayed down. A Plan whose database lock epoch moved checks the
  bound before it asks for the Lease, and once it waits no longer it is
  discarded on that pass, where it waited first for a Lease another resource
  had taken meanwhile. Each records a `ReadJobOverdue` Warning Event that names
  the Job, the Pod that may still read, its node and the forced delete. Nothing
  uses what such a Pod reads, and
  [What a read does to the database](../../reference/execution/#what-a-read-does-to-the-database)
  says what it can still hold. An Apply is still waited for until its Job
  stops.
- **A retried Plan runs again.** A Plan that failed handed its database Lease
  back and moved to its next attempt, as one past its Job's stop bound now does
  too. When that attempt took the Lease again, the operator read the new epoch
  as lost continuity: it recorded a `LeaseContinuityLost` Warning Event and
  `Ready=False` with that reason, cleared `status.plan` and started over with an
  Observe. The next attempt now takes the epoch as its own and runs the Plan
  again. A proof keeps the Apply's Lease across its attempts and was not
  affected, and a claim whose Lease went while its Job could run still reports
  the loss.
- **Every wait on a stuck Apply Pod names it.** A Pod on a node that is gone
  keeps an Apply's Job from stopping. A deleted `PtahMigration` waiting for its
  Apply, a live `PtahSchema` or `PtahMigration` supervising its own, a live
  `PtahSchema` waiting to prove an Apply that ended, and a live or deleted
  `PtahMigration` that keeps its claim after recording its Apply as an
  `Unknown` run, waited for such a Pod in silence and renewed the database
  Lease all along. All of them now record the
  `PodStuckTerminating` Warning Event a deleted `PtahSchema` records, with the
  same backoff, once the Job is past its deadline, the grace of its Pods and 30
  seconds. A live resource's message starts `The Apply waits for`, and a
  proof's `The Apply's proof waits for`. A deletion, or a migration holding a
  run it recorded `Unknown`, whose Job was deleted by hand or replaced by
  another Job under its name, and a schema waiting for an Apply that ended
  still find the Pods by the Job's UID and name a Pod once it
  is past its own deadline or deletion grace and 30 seconds. The message names
  the Job's UID beside its name, since another Job can hold the name by then,
  and each wait keeps its own backoff, so a deletion names a Pod at once
  although its live Apply named it a moment before. The waits themselves are
  unchanged but one: a deleted `PtahSchema` whose claim never recorded its
  Job's UID, and whose Lease changed hands, now records the UID of the Job
  whose Pods it listed, and waits for those Pods as it waits for a recorded
  Job's.
- **A migration keeps its database while a gone Pod may still write.** A
  `PtahMigration` Apply whose Job had finished and whose Pod object was gone,
  deleted with `--force` or with its Job, handed the database Lease back at
  once, although its container could still be running on a node the API server
  cannot reach. It now keeps the Lease, renewing it, until the end of the term
  the Apply took it for: the claim's `startedAt` plus `leaseDurationSeconds`,
  which is `spec.execution.activeDeadlineSeconds` and 2 minutes. That holds for
  a deleted resource waiting for its Apply, for a live one recording its run
  `Unknown`, and for an Apply whose recorded Job is gone or whose name another
  Job holds. An `ApplyPodGone` Warning Event names the Job, its UID and when
  the wait ends, with the backoff `PodStuckTerminating` has, kept for each
  wait, so a deletion says so at once although its live Apply said so a moment
  before. A Job that finished with no
  Pod counted failed, as one whose Pod the API server refused, had no Pod to
  lose and hands the Lease back at once, as before. A `PtahSchema` already held
  the Lease there, until its pending observation's `observeAfter`.
- **A Pod PodGC marked Failed no longer frees the database.** PodGC marks a Pod
  `Failed` when its Node object is gone, or when it is terminating on a node
  tainted `node.kubernetes.io/out-of-service`, keeping the executor status the
  kubelet last reported, and force-deletes it. Where the delete failed, or
  another finalizer held the Pod, the Pod stood `Failed` with its executor still
  reading running, and a `PtahMigration` Apply read the phase alone and handed
  the database Lease back while the executor could still be running on that
  machine. A `Failed` Pod whose executor reads
  running, or one with PodGC's `DisruptionTarget` condition, reason
  `DeletionByPodGC`, whose executor never read terminated, now counts as gone:
  the Apply keeps the Lease until the end of its term, and the `ApplyPodGone`
  Warning names the Pod. A Pod the kubelet ended, by an eviction, a deadline or
  an `OutOfcpu` refusal, or whose executor reads `ContainerStatusUnknown`, still
  hands the Lease back at once. A `PtahSchema` already held the Lease there.
- **A deleted schema says why it waits after its Apply Pod is gone or
  stopped.** A `PtahSchema` deleted while its Apply ran keeps the database
  Lease until its pending observation's `observeAfter`, the Apply's execution
  deadline and its Pod's termination grace, since a container on a node the
  API server cannot reach can outlive its Pod object. Once no Pod of the Job
  was left, as after a forced delete, or once the Pods left had all stopped, as
  one PodGC marked `Failed` whose delete did not succeed, it stayed
  `Terminating` with no word about it. An `ApplyPodGone` Warning Event now
  names the Job, its UID, when the wait ends and a Pod that still stands, with
  its phase. It repeats with the backoff `PodStuckTerminating` has. The wait
  itself is unchanged.
- **A Pod log is pointed at only where the Pod shows an executor ran.** A Pod
  that ended with no status for its executor, as one the kubelet refused at
  admission, had no log for `kubectl logs` to read, yet the record of its Apply
  said `Anything the run wrote is in the Pod log`. So had one PodGC marked
  `Failed` after its node went, over an executor the kubelet last reported
  waiting. Neither family points at a log there now. A schema Apply whose Pod
  started after the last look and then failed without a result no longer
  repeats the report that the Pod could not start, and neither does a
  `PtahMigration` Apply whose result was not read, nor a schema Apply that a
  changed execution component ended. A read still does.
- **A schema waiting for the database lock says so.** A `PtahSchema` Apply, a
  Plan or the Observe that proves an Apply that found another operation holding
  the realm's Lease asked for it every five seconds, and its `Ready` went on
  reading `OperationInProgress`, as it does over a Job at work, with no Event.
  `Ready=False` now reads reason `WaitingForDatabaseLock` and names the Lease
  while the claim waits, as a `PtahMigration`'s `Progressing` does, and names
  the Job where the claim started one before it lost the Lease, since an
  Apply's SQL may still be running then. A read that proves an Apply names the
  Apply's Job until it starts one of its own. A read tried again after a
  failure says so in place of the failure, and `Ready` reads the failure again
  once the read holds the Lease. A report that the claim's Pod cannot start
  stays on `Ready` instead. The wait itself is unchanged.
- **A stop says when the annotation already settles it.** A statement in the
  `operator.ptah.run/settled-apply` annotation holds until the proof ends, so a
  store that flips from the first target to another and back, A, B, A, B, stops
  on B a second time with the value already written, and the next read gives the
  proof up with no new write. That stop printed the command as if a person still
  had to run it. It now says `the annotation already holds this value, so the
  next read of this target gives the proof up`, and never together with the
  clause for another value.
  [A schema whose target moved](../../use/recovery/#a-schema-whose-target-moved)
  says how to take the statement back.
- **A log on a node that is gone names no command.** A Pod PodGC marked
  `Failed` after its node went, over an executor the kubelet last reported
  running, shows a run, and the record of its Apply still pointed at the log
  with a `kubectl logs` command. The API server answers that command with
  NotFound for the node, since no kubelet is left to serve the log. Where the
  Pod carries PodGC's `DisruptionTarget` condition, reason `DeletionByPodGC`,
  both families now say instead that the log was on a node that is gone, so it
  can be read only from that node or from a log shipper. That holds for the
  `Applying` condition and the `ApplyOutcomeUnknown` and `RetiredApplyLogKept`
  Events of a `PtahSchema`, and for `status.lastRun.message` and the
  `MigrationRunUncertain` Event of a `PtahMigration`, whatever the Job's TTL. A
  script that matches `is in the Pod log` there has to match `was in the Pod
  log of Job` as well.
- **A refused row file is named.** Ptah reads a row file that a `data` block
  names only inside its working directory, `/work`, and a schema from a
  ConfigMap or Git source arrives as one file under `/source`, so its row files
  are refused wherever they sit. The Observe failed with `child_exit: ptah exited
  with code 2` and the Plan with `invalid_plan_output`, and neither said which
  file. Both now fail with `desired_source_unreadable` and Ptah's sentence
  behind the schema's file name, such as `schema.hcl: managed data file
  "regions.yaml" for table public.regions: "/source/schema/regions.yaml" is
  outside allowed root "/work"`. The runner copies that sentence only whole and
  in the form Ptah's guard writes it, which holds nothing the database answered;
  any other failure keeps the code it had
  ([#939](https://github.com/stokaro/ptah-operator/issues/939)). Row files work
  only from an artifact that `ptah schema push` built, which carries its rows
  and reads no row file
  ([#1044](https://github.com/stokaro/ptah-operator/issues/1044)).
- **Credentials reach the Pod as files.** Every operation Pod read its database
  URL, and a registry or Git credential, from a `secretKeyRef` in its container's
  environment, and the container runtime keeps a container's environment on the
  node until the Pod is removed, which for a failed Apply is a day. Each
  credential is now a file in a read-only Secret volume mounted in the one
  container that needs it, mode `0440` for the Pod's `fsGroup`, and the
  container's environment names the file. The runner reads it and gives the value
  to Ptah's environment alone, since Ptah `v0.23.0` takes a database URL and a
  registry or Git credential from nowhere else, and the OCI fetch init container
  now runs Ptah's pull through the runner for the same reason. The kubelet
  unmounts the volumes once the Pod's containers stop. The registry and Git
  grants stay `secretKeyRef` variables, since they hold no credential. The Job
  admission guard refuses a credential variable on a Job the manager creates,
  and still admits the cleanup TTL of a Job 0.2.10 created.
  [Credentials are files](../../reference/credentials-and-admission/#credential-files)
  has the detail.
- **`kubectl ptah install`.** The plugin installs the chart a release published
  to `oci://ghcr.io/stokaro/charts/ptah-operator` with Helm 4 and no image
  value, by default at the plugin's own version, and waits for the release to
  be ready. `--yaml` prints what it would apply instead, and `--out-dir` writes
  it to files. [Install](../../start/install/#choose-a-version-once) now opens
  with it. A release before v0.2.10 has no chart there, and the plugin says so.
- **Approvers at install.** The new chart value `approverClusterRole.subjects`
  binds the approver ClusterRole in every namespace, and `kubectl ptah install
  --approver` fills it. It is empty by default, so an installation that does not
  set it binds nobody, as before. A chart from v0.2.10 or earlier refuses the
  value.
- **Read-only Jobs are created with their cleanup TTL.** A read-only Job got its
  TTL only from a claim that harvested it, and admission admits that TTL only on
  a finished Job the active claim names by UID. A claim that let go of a read
  without harvesting it, under suspension, after a refusal or a retirement, had
  to wait for the Job or leave it behind, and the entries above are the cases
  that left Jobs behind. Every read-only Job is now created with the five-minute
  TTL a harvested one got. Kubernetes counts it from when the Job finishes, so
  it removes nothing still running, and removes a finished read whether or not
  the manager has read it. A read whose Job is gone before the manager read it
  runs again under a new Job. A claim that lets go of such a Job writes nothing
  to it and names it in no Warning: a suspended or refused read-only claim moves
  on at once, a retired read-only claim that holds no database lock is retired
  at once, and a `PtahSchema` Plan that cannot confirm its Job runs again
  without waiting for that Job to stop. A Plan or a proof read that a binding
  change retires, and a Plan whose database lock epoch moved, still wait for
  their Job by its stop bound, since the database Lease they hold depends on the
  Job having stopped. An Apply's Job is still created with no TTL and gets the
  one its outcome decides. The waits, TTL writes and Warnings the entries above
  describe for read-only Jobs serve the read-only Jobs 0.2.10 created, which
  carry no TTL. A `ReadJobOverdue` Warning on a read that runs again now says
  what becomes of its Job: it `is deleted 300 seconds after it finishes`, or,
  for a Job 0.2.10 created, it `stays until it is deleted by hand or with its
  owner`.
- **An approval's audit event names its stamp.** The webhooks that stamp a
  `PtahSchemaApproval`, a `PtahMigrationApproval` and a
  `PtahMigrationRunAcknowledgment` answer with the `mutationRequestUID` and the
  username they stamped as audit annotations. The API server records them on
  the create's audit event at `Metadata` and above, under the webhook's name,
  such as `mapproval.operator.ptah.run/mutationRequestUID`. At `Metadata` an
  approval met its audit event only by namespace, name and time.
  [Joining one change across the record](../../use/audit/#joins) lists the keys.
- **The journal in the manager's log.** After a status write that adds or
  changes a journal entry is stored, the manager writes the entry as one JSON
  line on its standard output, with the resource's kind, namespace, name and
  UID, read from the object the write returned. A folded failure writes a
  line each time its count moves. The lines never hold up a status write: a
  line that finds the queue full, or whose write fails, is dropped and counted
  in `ptah_operator_journal_lines_dropped_total`. A collector that keeps them
  keeps the journal after the resource and the cluster are gone, and whoever
  controls the manager's output can drop or forge them.
  [The journal in the manager's log](../../use/audit/#journal-lines) says how to
  read them and when one can be missing.
- **A schema's Apply names what ran and where it stopped.** A schema's
  `ApplyFinished` entry held the outcome, the plan and when the Apply started,
  so it could not be joined to the approval it consumed, the Job that ran it or
  the reading that proved it, and said nothing of where a refused Apply
  stopped. It now carries the claim's `operationID`, the plan's UID and
  fingerprint, the approval's name and UID and its approver, and the Job's name
  and UID once the API server confirmed the Job, as a migration's `RunFinished`
  does, and the `Verified` entry after it carries the same `operationID`.
  Where the run names the statement it stopped at, `applyFailure` on the entry
  and on `status.pendingObservation` records its position and the SQLSTATE and
  MySQL error number the database answered with, never the database's
  message. Ptah v0.23.0 reports such an Apply as `unknown`, and the entry still
  reads `Unknown`.
  `kubectl ptah history` prints the new fields and joins a proof to its Apply
  by the operation where both name one. Every field is optional, so a stored
  object validates as before, and an entry an earlier release wrote reads as it
  did. [The lifecycle journal](../../reference/reconciliation/#the-lifecycle-journal)
  has the rest.

## 0.2.10

**Before you upgrade.** The manager image is new, so keep `--force-conflicts`
on the upgrade. This operator needs Ptah v0.23.0 or later as its executor: it
fetches an OCI schema with `--skip-parse`, which an older executor does not know,
so every OCI Observe and Plan would fail at `fetch-schema`. A MySQL account that holds only `SELECT`, `CREATE`, `ALTER`,
`DROP`, `INDEX` and `REFERENCES` on its database, the login these pages
documented until now, fails every Observe and Plan once the executor moves to
Ptah v0.23.0, so grant it `TRIGGER`, `EXECUTE` and `SHOW VIEW` on the database
first, and `SHOW_ROUTINE` globally where the database holds a routine another
account defined ([MySQL authority](../databases/#mysql-authority)). An alert or
a script that matches `child_exit: ptah exited with code 2` to find a database
the operator could not open has to match the kind of failure instead, and one
that matches it or `invalid_plan_output` to find a desired file Ptah could not
read has to match
`desired_source_unreadable`, or `desired_schema_invalid` for a schema it read and
refuses. A pipeline that ships Pod logs now receives what the
database answered when an Apply fails, row values included, so decide what it may
store first. A plan waiting for approval has to be approved again
once the executor moves to Ptah v0.23.0, a database audit that lists what the
executor sends to PostgreSQL has to expect reads of `pg_catalog` in place of
`information_schema`, and `kubectl ptah` and Ptah Console have to move with the
operator. Every plan this release publishes carries `scope`, which Ptah Console 0.3.2 does not
read yet, so it holds approval for each of them: approve with `kubectl ptah` from this
release until the console release that moves to it
([ptah-console#167](https://github.com/stokaro/ptah-console/issues/167)). Do not use
Ptah Console 0.3.1 with this release, because it shows such a plan as unsupported and
still offers Approve. A script that matches a sentence about a count of migrations in a
status message has to expect the singular for one: `1 migration is pending`, not
`1 migrations are pending`. A script that passes the output of `kubectl ptah approve --dry-run
client` to `kubectl apply` has to pass `--name`, since the printed approval now
carries a `generateName`. A script that matches the whole text
of `result publication retention has not authorized deletion` has to match its
start, and one that matches `immutable operation binding` to find a refused
deletion has to match that text too: a credential record now says it, and that
sentence is left to an update. A script that matches `invalid_verification_output`
to find an artifact the verification policy refused has to match the reason
`PolicyRefused`, and one that waits on a `PtahMigration` so refused has to expect
`Blocked` at its interval rather than a retry. A `PtahMigrationApproval` now goes
`Stale` when a read ends anywhere but its plan or the verification policy refuses
the artifact, and a plan that comes back needs a new one, so a workflow that applies
an approval under a fixed name has to change the name. `ptah_operator_approvals_total`
with `family="migration"` and `outcome="stale"` now counts those approvals, and no
longer a plan discarded with nobody having approved it. A run that spends one
approval of a plan marks the plan's other approvals `Stale` too, and
`kubectl ptah approve migration/... --wait` reads the approval it stored and ends
with `PlanSuperseded` or `OtherApprovalConsumed` once it is stale, where it used to
run to its timeout. `ApprovalRequired` on a migration goes `False` when a reading
publishes no plan, with the reason that reading wrote on `Ready`. A script that reads
`status.target.inventory` has
to expect a kind that is not a stem. Ptah Console up to 0.3.x misstates such a kind until
[ptah-console#166](https://github.com/stokaro/ptah-console/issues/166) is fixed:
it says a dropped extension's counts and findings disagree, and shows a changed
policy at 100% coverage with its finding under other findings. It also titles a
migration's `Verified` entry with the outcome `Blocked` or `Pending` as "Verified"
until it ships a fix, so read a blocked reading from `status.journal` or
`kubectl ptah migration`. `kubectl ptah wait
--for approval` now ends on a plan already waiting, so a script that used it to
wait for a newer reading has to run `kubectl ptah refresh --wait`. `kubectl ptah
wait --for in-sync`, `approval` or `applied`, `approve --wait`, `set-source --wait`
and `resume --wait` now exit 8 with `PolicyRefused` on an artifact the verification
policy refuses, where they ran to the timeout and exited 7. A wait for a migration
run that applied before the refusal exits 8 with `CompletionNotProved` and names the
run, so a script that reads exit status 8 as a plan that did not run has to read the
reason as well.
A migration Apply
now writes the approver's username to the target database, so check what that
means for the retention of its backups and dumps if the name is an email address.
A script that reads `ApprovalAccepted` entries in `status.journal` has to tell
decisions apart by `approvalUID`, since an approval that reuses a name now writes
an entry of its own, and has to treat an entry with no `approvalUID` as evidence
of a name and not of an object.
A script that counts `RunFinished` entries in `status.journal` as runs now gets
one entry per run, on its plan, where a `Partial` or `Unknown` run used to write
a second `Unknown` entry; entries already stored stay as they are until the
journal's bounds drop them.
`status.lastRun` and `status.journal` of a migration now carry the same username, and
the identity admission stamped, so treat them as you treat a schema's `status.plan.approval`.
`kubectl ptah approve migration/... --wait` now waits for the run of the plan it
approved under the approval it stored, and exits 8 where it used to report success
for another run: a script has to expect `PlanSuperseded`, `OtherPlanApplied` and
`OtherApprovalConsumed`. It also exits 8 with `CompletionNotProved` against an operator
that records no plan on a run, so upgrade the operator first.
`kubectl ptah plan` now prints a plan a newer Ptah added a field to and exits 0,
naming the field, where it used to exit 1. A script that takes that exit status to
mean nobody may approve the plan has to ask `kubectl ptah approve`, which still
refuses it, as `plan -o sql` and `plan -o json` do.
A migration's journal now has `Verified` entries, for the first reading after a run,
and a `RunAcknowledged` entry now carries `outcome`, so a script that filters
`status.journal` on `.outcome` alone has to filter on `.type` as well.
`status.lastRun.planRef` is a new pin on a stored plan, so add it to a pruning script
written from an earlier copy of [the guide](../../use/operations/#prune-run): a plan
such a script deletes leaves the field naming nothing, which the retention audit in
`hack/capacity` refuses.
`status.lastRun.targetIdentityDigest` is the database a run's result named, and it is
absent on a run that left no result.
After a manual `kubectl rollout undo` to an earlier manager, a run keeps the attribution
of the run before it, because [its merge patch leaves the fields it does not
know](../../use/operations/#rollback-stop).
An installation with `resultDelivery.enabled=false` that still holds result records
starts losing them at the upgrade, so copy any you want first. Records whose attempt
was retired while delivery was on go as soon as the collector reaches them, once that
retirement is an hour old. The collector retires any other attempt once no resource
pins it, and its records go about an hour later. Either way they also wait for their
Job to be gone. The manager's ClusterRole there gains `get`, `list`, `create` and
`delete` on `ptahresultrecords`, so check that against whatever audits the role.
The move to Ptah v0.23.0 can also change what a running schema reports and plans,
which the paragraphs after the next one cover. Nothing else.

The manager now retires and collects result records whether delivery is on or off,
because a record outlives the setting that wrote it. With delivery off they used to
stay for good, and a namespace holding them stayed `Terminating` until delivery came
back or the release was uninstalled, and an installation with `webhook.existingSecret`
could turn delivery on only by giving up its own webhook trust. The window stays one
hour. A `credential` record now keeps it too: with delivery off it used to be deleted
at once. Admission lets a delivery-off manager create a retirement and no other record,
and the collector adds a metadata list of records every 5 seconds to that installation,
with or without records to find.
[While result delivery is off](../../use/operations/#delivery-off) has what was measured.
A rollback to 0.2.9 with delivery off can leave `retired` records this release wrote,
and 0.2.9 never deletes them: it runs no collector with delivery off, and its webhook
refuses to delete any record but a `credential` one, so a namespace holding one stays
`Terminating`. The collector writes one for every attempt nothing pins on its first
pass after the upgrade, and each stays at least an hour, so roll back only once
`kubectl get ptahresultrecords -A -l operator.ptah.run/result-record=retired` lists
nothing. Where a namespace is already stuck, upgrade to 0.2.10 again, whose collector
removes those records once they are an hour old, or turn delivery on in 0.2.9 as
[that section](../../use/operations/#delivery-off) says, where the 0.2.9 chart allows it.

PostgreSQL 18.x joins the supported release lines, and a cluster on 17.x has
nothing to change for that. Its official image keeps its data under
`/var/lib/postgresql`, not `/var/lib/postgresql/data`, which matters only to a
manifest of your own.

Ptah v0.22.0 compares more than the executor before it, so a database nobody
touched can leave `InSync` on its first read after the upgrade if it differs from
its declaration, as an adopted one or one with a hand change can. It now finds a
column's fractional-seconds precision on PostgreSQL and MySQL
([stokaro/ptah#5405](https://github.com/stokaro/ptah/pull/5405)), an identity or a
`serial` default the declaration does not match
([#5448](https://github.com/stokaro/ptah/pull/5448),
[#5424](https://github.com/stokaro/ptah/pull/5424),
[#5454](https://github.com/stokaro/ptah/pull/5454)), and a schema the artifact
declares and the database lacks
([#5402](https://github.com/stokaro/ptah/pull/5402)). Ptah rates those statements
safe. The operator reads a retyped column and any `DROP` as destructive itself, so
`ALTER COLUMN ... TYPE timestamp(0)`, MySQL `MODIFY COLUMN`, `DROP IDENTITY` and
`DROP DEFAULT` stop at `allowDestructive` and then wait for an approval under every
policy. Read them before you approve: the first two lose a column's fractional
seconds. What only adds is not stopped: under `apply: Always` an identity or a
sequence default the declaration asks for runs with nobody looking, and so does
`CREATE SCHEMA`, which under the documented login fails with `permission denied for
database` and an unknown outcome. Set `apply: OnApproval` until you have read the
first report after the upgrade. `spec.suspend: true` holds a resource too, but it
starts no read, so run `ptah schema drift` at the new digest yourself to see what
it would report.

Ptah v0.23.0 refuses a MySQL read that cannot see every trigger, routine or view
definition in the database, where the executor before it reported what it could
not see as absent ([stokaro/ptah#5545](https://github.com/stokaro/ptah/pull/5545)).
The Observe or the Plan fails with `permission_denied`, and the message says which
kinds of object the account cannot see, with no database or object name. The grants
above end it. A Git or ConfigMap schema in SQL can now move a PostgreSQL partition:
it plans `DETACH PARTITION` and `ATTACH PARTITION` where the executor before it
could not parse `PARTITION OF` or read the database as converged. Ptah rates those
statements a warning. The operator holds a `DETACH` that leaves the partition out of
its parent, or attaches it to another parent, as destructive, because the parent
stops returning those rows; a bound change and a plain `ATTACH` run under
`apply: Always` with nobody approving them. On MySQL, Ptah replaces the index behind a foreign key
with `DROP INDEX ..., ADD ...` in one statement and rates it safe, and the operator
holds it as destructive for its `DROP`, so a plan that adds a unique key or an index
on such a column now asks for `allowDestructive` and an approval. A MySQL migration
whose DDL statement the server refuses now ends `Unknown` rather than `Failed`.
The statement did not commit, but Ptah keeps its in-flight mark on a DDL statement
the server refused, and v0.23.0 reports the run unknown over that mark
([stokaro/ptah#5661](https://github.com/stokaro/ptah/issues/5661)), so the run
leaves `status.unresolvedRun`, the resource reads `Blocked` with reason
`ApplyOutcomeUnknown`, and the retry needs an acknowledgment
([A row in `state=pending`](../../use/recovery/#failed-pending-row)). A later Ptah
release is expected to read it as `Failed`.
A migration run whose Pod is stopped, by a node drain, an eviction or its deadline,
inside a statement that commits on its own also ends `Unknown` rather than `Failed`
or `Partial`, and needs the same acknowledgment: a statement outside a transaction
(`-- +ptah no_transaction`, or `spec.transactionMode: none`) on either engine, or a
DDL statement on MySQL, so a drain during a long MySQL `ALTER TABLE` is one. Ptah
always left an in-flight mark on such a statement, since it cannot tell whether the
server applied it, and reported the run failed over it; v0.23.0 reports it unknown
([stokaro/ptah#5569](https://github.com/stokaro/ptah/pull/5569)). This one is Ptah's
intent, so no later release is expected to change it. A PostgreSQL migration that
runs in a transaction rolls back and still ends `Failed`.
A PostgreSQL migration whose commit fails, such as one a deferred foreign key stops,
reads `Failed` with a message that names the migration and says nothing committed.
A narrowed column type and a dropped identity now carry `column_types_narrowed` and
`column_identities_removed` in `status.target.driftFindings` beside
`columns_modified`, so a script that matches the categories has to expect them.
A Plan that Ptah refuses as `declaration-refused` for a reason the file alone does
not show, such as a foreign key into a schema only the database holds, reads
`plan_refused` where it read `invalid_plan_output`.

- **One command to install.** A release now publishes its chart to
  `oci://ghcr.io/stokaro/charts/ptah-operator` with its images stamped in, signed
  and attested, so `helm upgrade --install ptah-operator
  oci://ghcr.io/stokaro/charts/ptah-operator --version 0.2.10` needs no values.
  [Install](../../start/install/#choose-a-version-once) has the command beside its
  verification. A chart from the source tree and the `.tgz` asset still refuse to
  install without the four values, and they now say so in the chart's own message
  rather than a schema error.
- **A namespace waiting on result retention.** The refusal now says when: it
  names the record and the time it can be deleted, as `record <name> cannot be
  deleted before <time>`, wherever time is the reason, credential records
  included. A refusal for any other reason names no time. The window itself has
  not changed.
  [Deleting a namespace](../../use/operations/#delete-namespace) says how to read
  it, why the wait exists, and how to tear down a test namespace.
- **A database the operation could not open.** When Ptah cannot open the
  target database, the condition message and the Warning Event start with
  the kind of failure: `database_unreachable`, `authentication_failed`,
  `database_not_found`, `permission_denied` or `tls_failed`. A fixed sentence
  follows that says what the kind means and names the Secret and key in
  `spec.target.urlFrom` to check. Before, the same failure read
  `child_exit: ptah exited with code 2`. Nothing Ptah or the database wrote
  reaches status or Events.
  [A database the operation could not open](../../troubleshoot/condition-reasons/#a-database-the-operation-could-not-open)
  lists the kinds and where each stage shows them.
- **A desired file Ptah could not read.** When a desired schema or a migration
  directory does not load, the condition message and the Warning Event carry
  Ptah's reason under the code `desired_source_unreadable`, naming a schema's file
  and a migration's file or version. Before, the same failure read `child_exit: ptah
  exited with code 2`, or `invalid_plan_output` from a Plan. The reason comes
  from a second run of Ptah with no database URL and no credential, and it can
  quote a fragment of the file, which status readers then see:
  [Output handling](../../use/security/#output-handling) says who that reaches.
  [A desired file Ptah could not read](../../troubleshoot/condition-reasons/#a-desired-file-ptah-could-not-read)
  says how to read the reason and how to make the resource read the repaired
  file. An OCI schema the executor cannot parse reads the same way: the
  `fetch-schema` step checks the artifact and leaves the schema unparsed, and
  the operation container names the fault. What that step refuses itself, such
  as a layer of another media type, names the step and its exit status and gives
  no reason: that page says how to get one.
- **A schema Ptah read and refuses.** When drift or a Plan stops on a fault of the
  schema as a whole, such as a foreign key into a table it does not declare, the
  condition message and the Warning Event carry that fault under the code
  `desired_schema_invalid`. Such a schema used to read as the two codes above, with
  no reason. The words come from the same second run of Ptah. A fault that run finds
  and the failed command did not stop on keeps the code it had, and
  [the same page](../../troubleshoot/condition-reasons/#a-desired-file-ptah-could-not-read)
  lists those.
- **A read that keeps failing reads the repaired source.** A read-only operation
  that keeps failing used to hold its snapshot, commit or digest until a spec edit
  or a suspension ended it, and `kubectl ptah refresh` got no answer meanwhile. It
  now [gives way](../../reference/reconciliation/#a-read-that-keeps-failing) to an
  edited ConfigMap or source policy at once, and to a read request or a passed
  `spec.interval` when its retry delay ends. An Apply and the read that proves it
  keep their binding. A dashboard that reads `status.activeOperation.attempt`
  sees it restart from 1.
- **A schema whose target moved after approval.** A login, host, port, database or
  URL parameter that changes in the URL Secret after a plan was approved, or while
  its Apply ran, used to leave the resource `Failed` for good, retrying `post-apply
  observation target does not match the applied plan`. It now stops `Blocked` with
  reason `TargetIdentityChanged` and says how to end it: put the first URL back, or
  run the command it prints, which writes the `operator.ptah.run/settled-apply`
  annotation. Under `apply: Always` the next plan then applies with no approval
  unless it is destructive or changes privileges, and `patch` on the resource is
  enough to do this.
  [A schema whose target moved](../../use/recovery/#a-schema-whose-target-moved) says
  what settling means. An alert or a script that matches that sentence has to match
  the reason instead. A `Verified` journal entry can now read `Unknown`.
- **`DatabaseReachable` says which kind it was.** `DatabaseReachable` is `False`
  when an operation's result names a kind, with a reason for each:
  `DatabaseUnreachable`, `AuthenticationFailed`, `DatabaseNotFound`,
  `PermissionDenied` or `TLSFailed`. `PtahMigration` now publishes the condition
  too. A successful Plan or Apply sets `True` as an Observe does, so a Plan
  retried after the database came back does not leave it `False` for a whole
  `spec.interval`, and so does a Plan that failed after a read came back from the
  target. It means the target answered the last time an operation opened it, and a
  failure with no kind leaves it as it was. An alert can key on the
  reason instead of the start of the message. `ReconciliationFailed`, `Ready` and
  `Progressing` keep their reasons. After a rollback, an earlier manager leaves a
  migration's `DatabaseReachable` as this one last wrote it, and reads nothing
  from it.
- **An Apply that could not open its database says so in the Event.** The
  `ApplyOutcomeUnknown` Event carries the sentence for the kind when the Apply's
  result named one; any other Apply error keeps the fixed text. The outcome, the
  unresolved count and `PtahOperatorUnresolvedApply` do not change: a database
  that goes away between the Plan and the Apply keeps paging until it answers and
  the read-only proof completes. `DatabaseReachable=False` says the target cannot
  be opened now, not that nothing ran; only the completed proof settles the record.
- **A statement the database refused.** When an Apply fails, the operation Pod's
  log holds one line with what the database said, and the `Applying` condition of
  a schema, `status.lastRun.message` of a migration and the Warning Event say how
  to read it. That line can carry a role, a host, a database name and values read
  from a row, and it stays out of status, Events and the result frame. Text the failed
  statement also holds is replaced with `[in the statement]`.
  [What a failed Apply leaves in its Pod log](../../use/operations/#failed-apply-log)
  says who can read it. The operator's handling of the failure does not change.
- **A failed Apply a person approved keeps its Job 24 hours, and so does a migration
  run that stops its resource.** The Pod log stays for 24 hours after the Job finishes,
  in both families, when a person approved the Apply, and under `apply: Always` when a
  migration run stops the resource: it reported `Partial` or `Unknown`, or nothing, or
  it failed at a statement and left a dirty revision row, because no other Apply runs
  until the run is settled or a person repairs the row. Every other finished Job keeps
  five minutes. That includes a schema Apply under `Always`, whose proof can lead to the
  next Apply, and a migration run under it that reported `Failed` and left no row, as
  one that stopped before it selected a migration does, because that run comes around
  again.
  [Which run keeps what](../../use/operations/#failed-apply-log) says why. A retained
  Job counts toward a `count/jobs.batch` quota, and one Kubernetes marked `Failed`
  keeps a `KubeJobFailed` alert firing until it is gone. A Job the previous release
  harvested keeps the TTL it has. While an upgrade leaves the previous release's
  webhook or guard answering, a run it refuses the 24 hours keeps five minutes, and a
  `FailedApplyLogShortened` Warning Event says so. After a rollback a Job that holds 24
  hours is collected on that time with nothing further from the manager.
- **A migration run that never started.** A migration Apply that Ptah stopped
  before it selected any migration, as on a database it could not open, is
  now `Failed`. After `spec.execution.failureRetryInterval` the resource reads
  its history and plans again. Under `apply: Always` the new plan runs; under
  `OnApproval` it waits for an approval, because the run consumed the one it
  carried. Before, it was `Unknown` and stopped the migration until a person
  accounted for the run.
- **Who approved a migration.** A `PtahMigration` Apply now names its approver
  in the database's own `schema_migrations_log`, so an audit can read who approved
  a run after the approval or the cluster is gone. Before, `actor` was empty and
  `actor_source` read `unknown`. The source now reads `provided`, Ptah's word for
  a name it took on trust. A name outside printable ASCII is percent-encoded so
  that every character set can store it, and so are `%` and `$`: `oidc:José
  García` reads `oidc:Jos%C3%A9 Garc%C3%ADa`, and a percent decoder that leaves
  `+` alone reads it back. Under `apply: Always` the name is
  `system:ptah-operator:apply-always:<namespace>/<name>`, and admission now
  refuses a migration approval from a username under `system:ptah-operator:`. The
  name is personal data; [the security
  model](../../use/security/#approver-in-the-database) says what it is worth and
  when a row is lost. A `PtahSchema` has no such log, and
  [What survives a lost cluster](../../use/recovery/#what-survives-a-lost-cluster)
  lists what each resource leaves. Rows already written stay as they are.
- **A run dispatched across this upgrade.** The executor moves in this release, so
  the execution binding changes under a dispatched Apply. It is recorded `Unknown`
  and blocks the resource until a History reading or an acknowledgment settles it,
  and its rows carry no name.
- **A login that owns its tables, and a row file outside the schema.** Earlier
  executors planned to revoke a login's own privileges on a table it owns when the
  desired schema declared that login, and an approved Apply left it with
  `permission denied` on its own table
  ([stokaro/ptah#5508](https://github.com/stokaro/ptah/issues/5508)). Ptah v0.23.0
  leaves what an owner holds out of the comparison, so the workaround of leaving
  the login role out of the desired schema can go. It gives nothing back: on a
  database where such an Apply ran, the owner's missing privileges read `InSync`
  and the next plan is empty. Run, as the login, a `GRANT` for each `REVOKE` that
  Apply ran, such as `GRANT ALL ON TABLE t TO shop`; the plan after it stays empty.
  `schema drift` also read a row file that a `data` block names outside the
  schema's directory. Ptah v0.23.0 refuses that file in drift and plan alike
  ([stokaro/ptah#5560](https://github.com/stokaro/ptah/pull/5560)), and the Observe
  fails with `child_exit` and the Plan with `invalid_plan_output`, not
  `desired_source_unreadable`, with no reason that names the file;
  [#939](https://github.com/stokaro/ptah-operator/issues/939) tracks naming it.
- **A withdrawn migration approval.** Deleting or replacing a
  `PtahMigrationApproval` after the Apply is claimed and before its Job exists now
  retires the claim, and no Job runs. Before, the run went ahead under the
  withdrawn approval. Once the Job exists, deleting the approval changes nothing
  about the run.
- **Executor.** The verified executor is now Ptah v0.23.0. A new executor
  retires the execution binding, as in 0.2.9: approve again whatever was
  waiting, after the resource has read its database with v0.23.0 and planned.
  Applied state is not touched. Ptah v0.18.0 names its command in every document
  and moves the plan, apply and migration document versions; this operator
  reads them and refuses the old ones, so the operator and the executor move
  together. On PostgreSQL, drift now reads every schema the URL covers, as
  planning already did: with a URL that pins no `search_path`, the tables of a
  schema the desired schema declares nothing in count as drift, the same
  tables a plan already proposed to drop. Plans are written in Ptah's exact
  statement style ([stokaro/ptah#5341](https://github.com/stokaro/ptah/pull/5341)):
  most comment lines in front of a statement are gone, though a `-- POSTGRES: ...`
  warning stays where a statement can fail on the rows it meets, and Ptah v0.23.0
  adds one before a `NOT NULL` `ADD COLUMN` with no default
  ([stokaro/ptah#5526](https://github.com/stokaro/ptah/pull/5526)). A drop reads `DROP TABLE
  "name"` where it read `DROP TABLE IF EXISTS "name" CASCADE`, so `kubectl ptah plan
  -o sql` and a database audit show different text. Ptah now rates a view rebuilt for
  a changed column list `warning`. The operator still reads its `DROP VIEW` as
  destructive, so that plan is held as it was.
- **A drop stops at what depends on it.** A table or column with a dependent the
  plan does not name, such as a view or a foreign key in a schema the URL leaves out
  or an object under `spec.policy.exclude`, used to go, and `CASCADE` took the view
  or the key with it without a word. That Apply now fails with `cannot drop table
  parent because other objects depend on it` (`2BP01`), an unknown outcome, and
  nothing dropped. The next plan holds the same statement, so approving it again
  fails the same way. Change or remove the dependent first, or keep the table or
  column in the declaration.
- **A view with a security option the artifact does not state.** A view holding
  `security_invoker=true` or `security_barrier=true` that the artifact leaves out
  read as converged. Now an Observe reports `views_modified`, and the Plan stops with
  `plan_refused: ptah refused to plan the change (view-security-option)`, because the plan
  that removed the option would widen what readers see
  ([stokaro/ptah#5361](https://github.com/stokaro/ptah/pull/5361)). The resource does
  not converge until you state the option in an artifact pushed with a v0.22.0 CLI,
  or list the view in `spec.policy.exclude`.
  [A Plan that stops without saying why](../../troubleshoot/condition-reasons/#a-plan-that-stops-without-saying-why)
  has what to do.
- **A plan's scope.** Since v0.19.0 Ptah records in each plan what the URL
  covered, and this release reads that field. `kubectl ptah` and any Ptah Console
  built on an earlier operator refuse such a plan as unsupported, so move them
  with the operator.
- **A table the login cannot read.** The executor reads a PostgreSQL schema
  through `pg_catalog` for every role, so
  [the login these pages describe](../databases/#what-the-login-cannot-see) now
  reports a table another role added, and its primary key, as a superuser would.
  A schema that read `InSync` because its login could not see such a table reports
  it after its next read, though the database has not changed, and the plan drops
  it. That plan is destructive, so it stays blocked unless `allowDestructive` is
  set, and until someone acts every later release of that resource plans the same
  `DROP` beside its own change and stops with it. With `allowDestructive` and an
  approval the Apply fails with `must be owner of table`, unless the login owns the
  database or the schema: then the table and its rows are gone, whatever privilege
  the login holds on the table. For a table that should stay, such as a monitoring
  agent's, list it in `spec.policy.exclude`. A table the desired schema declares no
  longer reads as missing when the login holds nothing on it. A MySQL read that
  cannot see every object is refused rather than short, as the paragraphs above
  say.
- **Extensions and policies in the inventory.** `status.target.inventory` now
  counts what a feature owner compares, which Ptah v0.18.0 reports. An entry
  `ptah.run/pgextension/extension-change` with `desired: 1` and `observed: 0`
  says the database holds none of the one extension the schema declares. A kind
  like this joins `feature_changes:<kind>` and `feature_access_*:<kind>`, where
  a stem such as `tables` joins `tables_added` and `tables_removed`.
  [Operations](../../use/operations/) shows one. The kind may now be 128 bytes
  long, so the CRD schema version moves, and
  [a rollback](../../use/operations/#rollback) to an earlier version is refused
  once this one has updated the CRDs.
- **`PlanStale` means a plan was replaced.** The Warning fired on every scheduled
  read of a waiting plan and after every Apply, though the plan had not changed.
  It now fires once, when another plan takes the place of one a person could
  approve or had approved, and its message names both. A plan discarded before it
  was published, because the database target moved during the read, records
  `PlanTargetChanged` instead. A script that counts `PlanStale` to see reads has to
  read `status.target.lastObservedAt`. An Event can be lost, so the `PlanPublished`
  entry in `status.journal` now records `replaced` and `approvalRequired`, which
  moves the CRD schema version. That entry and the newest approval of a plan nothing
  has carried out stay past the journal's bounds, so a script that reads the journal
  can meet an entry older than `coveredSince`. `ApprovalRequired` reads `False` with
  reason `NoChanges` once the database converges on its own, where it stayed `True`.
- **A Secret that does not exist yet.** An operation whose Pod the kubelet cannot
  configure reported only that it was in progress, and past the Job's deadline read
  `ptah runner result frame not found`. Its condition now reads
  `PodConfigurationError` and carries the kubelet's words, such as `secret
  "application-database" not found`, with a Warning Event of the same name, and the
  failure past the deadline carries them as what the resource last reported. A Secret
  that arrives still lets the operation go on by itself. An external secret store that has not synced yet looks
  like this: [Before the Secret exists](../../reference/credentials-and-admission/#external-secret-stores-not-synced).
  A script that reads `Ready` or `Progressing` while a Secret is missing sees the new
  reason, and on a `PtahMigration` `Progressing` is `False` meanwhile.
- **A migration Apply that lost the lock.** It waited for all the time the Lease
  had left, about five minutes, though the holder usually finished in seconds, and
  it said nothing while it did. It now asks every five seconds, as a schema always
  has, and `Progressing` reads reason `WaitingForDatabaseLock` and names the Lease
  while it waits, and the Job when the Apply had started one before it lost the Lease.

## 0.2.9

**Before you upgrade.** The manager image is new, so keep `--force-conflicts`
on the upgrade. A script that reads the text of `kubectl ptah` has to move to
`-o json`. A plan waiting for approval has to be approved again once the
executor moves to Ptah v0.17.0, and a database audit that lists what the
executor sends to PostgreSQL has to expect one more read. Nothing else.

- **Executor.** The verified executor is now Ptah v0.17.0. A new executor
  retires the execution binding, as in 0.2.8: approve again whatever was
  waiting, after the resource has read its database with v0.17.0 and planned.
  Applied state is not touched. v0.17.0 adds no drift category, and the plan,
  apply, drift and migration documents the operator reads keep their shape.
  A plan no longer carries the `-- POSTGRES TABLE`, `-- MYSQL TABLE` and
  `-- ALTER statements: --` comment lines, so `kubectl ptah plan -o sql` shows
  only the comments that describe a change. Every operation that connects to
  PostgreSQL now also reads the session's search path when it connects;
  Resolve, Verify and the artifact fetch connect to no database.
- **Pushing a pinned reference.** Ptah v0.17.0 is also the first Ptah release
  whose `ptah schema push` and `ptah migrations push` take
  `--format reference`, which prints the pinned reference
  `kubectl ptah set-source` takes, and `--format json`. That is the Ptah CLI
  you build artifacts with, not the executor the operator runs, so upgrading
  the operator does not bring it: install Ptah v0.17.0 where you push.
- **`kubectl ptah` output.** The text `kubectl ptah schema`, `migration` and
  `plan` print is for people, and its layout changed: wider label columns, the
  conditions as a table with their messages, approvals and acknowledgments,
  and a severity line above each plan statement. `-o json` kept every field it
  had and only gained new ones, and `kubectl ptah plan -o sql` is unchanged.
  [Read a plan](../../use/read-a-plan/) shows the new output.
- **`kubectl ptah approve`.** `kubectl ptah approve schema/NAME` or
  `migration/NAME` shows the current plan with the identities an approval
  binds, asks for a decision, and creates the approval as you, so approving
  no longer means writing a manifest by hand. It reads the resource again
  before it sends anything and approves nothing if the plan changed, or the
  spec changed other than by a suspend or a resume. An answer given while the
  operator reads the resource again at its interval is sent when that read
  ends, if the same plan is waiting again; approve waits up to five minutes
  for that, and `--timeout` bounds each request rather than the wait.
  `--plan-fingerprint` approves from a script and `--dry-run client` prints the
  manifest instead, which the person who decided creates: a GitOps controller
  that applies it is recorded as the approver. It needs `create` on the
  approval kind besides the plan reads, which the chart's approver
  ClusterRole carries.
  [Exact-plan approvals](../../use/approvals/) shows it.
- **`kubectl ptah suspend`, `resume`, `refresh` and `wait`.** suspend and
  resume set `spec.suspend` and nothing else, and report what they asked for
  beside what the operator had observed. refresh writes the read-request
  annotation and says that the read has not happened yet. wait reads a schema
  or a migration until it is in sync, waits for an approval, has applied, is
  suspended, or has ended the read a refresh asked for, and never counts what
  was already true when it began. A plan the resource's own policy holds, a
  schema plan that is destructive while `allowDestructive` is false or any
  plan under apply `Never`, stops a wait for in-sync, approval or applied once
  the operator has planned it again after the wait began. The three
  that write need `get` and `patch` on the resource, `wait` needs `get`. The
  changes, `approve` included, take `--wait`. [Waiting for the
  operator](../../use/operations/#wait) has the targets.
- **`kubectl ptah set-source`.** `kubectl ptah set-source schema/NAME --oci
  REF` or `migration/NAME` points a resource at another artifact, given as a
  reference pinned by digest, which `ptah schema push --format reference` and
  `ptah migrations push --format reference` print. It changes the reference
  and nothing else, keeps the verification policy, the registry credential, the
  transport and the apply policy, and refuses a tag, a ConfigMap or Git source,
  and a resource with an Apply already running. With `--wait` it stays until a
  plan from the new artifact waits for a decision or the resource is in sync
  from it, and stops when the policy refuses that plan. It needs `get` and
  `patch`, like suspend. [Moving to a new artifact](../../use/operations/#set-source)
  has the rest.
- **Exit statuses.** A write the plugin sends exits 4 when nothing was
  approved or changed, 5 when RBAC or the API server refused it, and 6 when it
  was sent without an answer and may have been stored. A wait exits 7 when it
  timed out, naming what holds the resource, and 8 when the resource can no
  longer reach the target. An unknown flag is named on stderr instead of
  exiting 2 in silence.
- **Four-eyes approvals.** With `approvals.requireDistinctApprover` on,
  suspending or resuming a schema or a migration no longer records whoever did
  it as the last spec writer. Before, a colleague who paused and resumed a
  resource became the recorded writer, and the author of the change could then
  approve it. A spec edit other than `spec.suspend` records its writer as
  before. A record that a toggle moved before the upgrade stays as it is until
  the spec is next changed.

## 0.2.8

**Before you upgrade.** The manager image is new, so keep `--force-conflicts`
on the upgrade. Resources need nothing else.

- **Approvals.** The executor is now Ptah v0.16.0, which retires the
  execution binding as every new executor does: approve again whatever was
  waiting, after the resource has read its database with v0.16.0 and planned.
  Applied state is not touched.

Ptah v0.16.0 compares more kinds of object, and a drift report can now name
grants and grant options, sequences, views, materialized views, triggers,
role memberships, comments, index visibility and renames, and validated
constraints. A grant the database lacks used to be drift in no category; it is
now one `grants_added`. Tooling that reads `status.target.driftFindings`
should expect these categories.

A `PtahSchema` now counts each kind of object its last observation compared,
in `status.target.inventory`: how many the desired schema declares and how
many the database holds, by the stem of the kind's drift categories, such as
`tables` or `rls_policies`. [Operations](../../use/operations/) shows one.

A `PtahMigration`'s `status.history.revisions` now carries each row's
`appliedAt` and `executionMillis`. The fields came in 0.2.7 and stayed absent,
because its executor did not report them; Ptah v0.16.0 does.

## 0.2.7

**Before you upgrade.** The manager image is new, so keep `--force-conflicts`
on the upgrade. Resources with an OCI source need nothing else.

- **Approvals.** The executor is now Ptah v0.15.0. As in 0.2.6, a new
  executor retires the execution binding: a plan waiting for approval is
  planned again and needs a new approval, and each resource reads its database
  again with the new executor before it plans. Applied state is not touched.

A schema or a migration sequence can now come from a ConfigMap in the
resource's namespace or from a Git repository, beside an OCI artifact, and
neither needs a registry. [Deliver from a ConfigMap or Git](../../use/sources/)
shows both, with Kustomize and Helm. A namespace that uses one of them sees
the following.

- A ConfigMap source is copied into an immutable snapshot ConfigMap the
  resource owns, named `ptah-src-<hash>`, which a ResourceQuota on
  `count/configmaps` counts. The manager can now delete ConfigMaps for these,
  and a new admission policy refuses it the deletion of any other ConfigMap.
- A Git source is fetched by the Resolve Job and by an init container in every
  later operation Pod, and only those containers hold the Git credential.
  `examples/networkpolicy-egress.yaml` allows DNS, the registry and the
  database, so a namespace that applies it has to allow the Git host as well.
- A Git source pinned to a commit id is fetched by that id only from a server
  that says it gives reachable commits by id, as GitHub, GitLab and Codeberg
  do. Elsewhere it is refused once a push moves the branch past the commit; pin
  a tag there. [Reconciliation](../../reference/reconciliation/) has the
  details.
- `sourcePolicyFrom` names an immutable ConfigMap that limits the ConfigMaps,
  Git hosts and content size a resource's source may use.
- A plan computed from a ConfigMap or a Git commit is written under plan
  contract version 2, which a 0.2.6 manager refuses. Once a resource uses
  either source, do not roll the manager back to 0.2.6.
- `kubectl ptah schema` and `kubectl ptah migration` from this release show a
  ConfigMap or Git source. The 0.2.6 plugin shows no source for them.

Each `PtahSchema` and `PtahMigration` now keeps a bounded journal of its
lifecycle in `status.journal`: plans published, approvals accepted, Applies
and runs with their start and end, verifications, acknowledgments, and failed
attempts by reason, at most 64 entries and none more than 30 days older than
the newest. `coveredSince` says from when it is complete, which on an upgraded
resource is the manager's first status write after the upgrade.
[Reconciliation](../../reference/reconciliation/#the-lifecycle-journal) lists
each entry. A failed migration run now also names, in `status.lastRun.failure`,
the version it stopped in, the statement's position and the engine's SQLSTATE
or error number, never the engine's message.

After a person changes the database outside the operator, such as clearing a
dirty revision row with `ptah migrations repair`, the annotation
`operator.ptah.run/read-requested-at`, set to an RFC 3339 instant, asks the
resource to read it now instead of at `nextReconciliationTime`. It is answered
once per value, when no operation is running, recorded in
`status.lastReadRequest`, and never starts a mutating operation;
[Reconciliation](../../reference/reconciliation/#reading-again-on-request) says
in which phases and how.

A `PtahMigration` now lists the newest rows of its revision table in
`status.history.revisions`: the version, the description, the checksum the row
recorded, its state, when it was written and how long the migration ran, at
most 64 rows. [Migrations](../../use/migrations/#what-the-history-says) shows
one. The executor this release pins does not report the time and the duration
yet, so the rows carry neither until it does.

A Plan whose publication the API server refuses, by admission, quota, RBAC or
size, now fails with the reason `PlanPublicationRefused` and the refusal in its
message. 0.2.6 retried it until the Plan Job was gone and then reported the Job
missing.

The operator image is built on ca-certificates 20250419+deb13u1, without the
roots Debian distrusted in DSA-6572-1.

## 0.2.6

**Before you upgrade.** The manager image is new, so keep `--force-conflicts`
on the upgrade, and check the following.

- **Operation Pod memory.** The executor is now Ptah v0.14.0, which needs
  about twice the memory v0.13.0 did. The runner and Ptah share the operation
  container, and a 64Mi limit that 0.2.5 fit in gets Observe and Plan Pods
  OOM-killed; the resource then reports that the runner's result frame was not
  found. If `spec.execution.resources`, or the LimitRange default where it is
  unset, gives the container less than 128Mi, raise it to 128Mi, which is what
  the acceptance suite runs with.
- **Drift categories.** `status.target.driftFindings[].category` now holds the
  category exactly as Ptah reports it. Ptah v0.14.0 hands PostgreSQL extensions
  and the YDB objects to feature owners and counts a change to one under
  `feature_changes` followed by the type of object, as in
  `feature_changes:ptah.run/pgextension/extension-change`, and an owner's
  access verdict under `feature_access_widened`, `feature_access_narrowed`,
  `feature_access_unchanged` or `feature_access_unknown`. Thirty-one
  per-object categories, such as `extensions_added`, are no longer written. An
  alert rule, dashboard or script that matches those names stops matching.
  Objects the comparison could not decide are counted under `undecided`; 0.2.5
  refused a report that held it, and the Observe failed.
- **Approvals.** A new executor retires the execution binding, so a plan
  waiting for approval is planned again and needs a new approval. Applied
  state is not touched.

A failed or partial migration run now also says where in the migration it
stopped and what the database answered, without the database's text:

```text
Migration 2 (Read Ledger) failed at statement 2 of 3 with SQLSTATE 42P01 and committed nothing; ...
Migration 2 (Fill Ledger) committed 2 of its 4 statements, then failed with SQLSTATE 23000 (error 1062); ...
```

Each manager process now paces its requests to the Kubernetes API server:
80 a second with a burst of 40, shared by every client in the process, so one
process sends at most 4,840 in any minute. After a controller-manager leader
change, the Job controller can hold back Job completions for minutes and then
report them at once; the work they wake is now spread over the following
minutes instead of sent in one. An installation larger than the 0.2.0 profile
can raise `apiRequests.perSecond` and `apiRequests.burst`.

The binaries are built with Go 1.27.3, which fixes GO-2026-6809 in
`crypto/x509`, a path the manager reaches.

## 0.2.5

**Before you upgrade.** Nothing has to change. The manager image is new, so
keep `--force-conflicts` on the upgrade.

The chart's ServiceMonitor now selects the metrics Service. In 0.2.4 it
selected Services by a label only the manager Pods carry, so
`monitoring.serviceMonitor.enabled` gave Prometheus no target and every alert
rule read an absent series. The metrics Service now carries
`app.kubernetes.io/component: metrics`, and the ServiceMonitor selects that.
A ServiceMonitor you wrote yourself to work around it keeps working; remove it
once the chart's own one is scraped, so the managers are not scraped twice.

A failed or partial migration run now names the migration it stopped in, in
`status.lastRun.message` and in its `MigrationRunFinished` Event: its version,
the description Ptah reads from its file name, and for a partial run how many
of its statements it committed. The message still carries nothing the
database said.

`pkg/planread` is new. It reads a stored schema plan through the same checks
`kubectl ptah plan` makes, for a Go program that shows plans, such as the
optional console in stokaro/ptah-console. Nothing in the operator's own
behavior changes with it.

## 0.2.4

**Before you upgrade.** Nothing has to change. This upgrade swaps the manager
image as well, and `--force-conflicts` stays on the command.

Schemas and migrations that share an interval no longer refresh at the same
moment. Each Resolve set the next refresh exactly one interval after it
started, so resources created together stayed in step for as long as they
lived, and every interval began with the whole fleet's API traffic at once.
Each of them now takes an evenly spaced slot in its interval, in UID order,
and a refresh that started well past its slot sets the next one later onto it.
The next refresh is never earlier than one interval after the last; aligning
can lengthen one or two cycles by at most half an interval, after a resource
joins or leaves the fleet or drifts from its slot. A resource alone in its
interval keeps the plain cadence.

## 0.2.3

**Before you upgrade.** Nothing has to change. The manager image is new again,
so keep `--force-conflicts` on the upgrade.

Replacing every manager at once while an approval arrives no longer blocks the
migration or schema. Deleting all manager Pods removes the endpoints of the
manager's own Job-write webhook before either process is told to stop, so a
leader still dispatching had its Job create refused and left an approved Apply
that only a person could acknowledge. A create the API server refused before
storing it proves no Job exists, so the dispatch is now withdrawn and made
again by the next leader under the same approval. A create whose outcome is
uncertain, such as a timeout, still blocks for a person, as before.

## 0.2.2

**Before you upgrade.** Nothing has to change. As from 0.2.0, the manager image
changes, so the upgrade needs `--force-conflicts`.

A manager that is stopping no longer starts a Job, and one whose dispatch had
already begun finishes creating it. Before, an approval that arrived while the
managers were being replaced could be taken by the stopping manager, whose
interrupted create left an outcome nobody established, and a migration then
blocked until a person acknowledged the run. The manager now finishes stopping
within 20 seconds, inside the Pod's grace period, so it releases its leader
Lease before it is killed and the next manager takes over at once.

## 0.2.1

**Before you upgrade.** Nothing has to change. The upgrade replaces the
manager image, so run it as
[Upgrade to a new release](../../use/operations/#upgrade) says, with
`--force-conflicts`. One behavior changes:
`spec.interval` now runs from the start of one refresh to the start of the
next, as the API describes it. 0.2.0 waited one interval after each refresh
finished, so the refresh's own Jobs lengthened every period.

At the same interval a converged resource now refreshes more often. With the
default 10m and a refresh of about a minute, that is about one Job in ten more.
Raise `spec.interval` if that load matters. A published plan still waits a full
interval for its approval, and a refresh that takes longer than its interval
waits one interval after it ends rather than starting the next at once.

The manager's leader Lease now lasts 60 seconds and is renewed within 45, up
from 15 and 10, and a manager that stops releases it. An API server stall
shorter than 45 seconds no longer restarts the leader, and a restart or an
upgrade hands over without waiting out the Lease. A manager that dies without
stopping is replaced after about a minute instead of 15 seconds.

## 0.2.0

**Before you upgrade.** There is no earlier published release to upgrade from.

0.2.0 is the first published release. Its images, chart and clients were
qualified on their own digests across Kubernetes 1.35, 1.36 and 1.37 on amd64
and arm64, and published as an immutable release; see
[Releases and provenance](../releases/) to verify them.

Installing it is [Install](../../start/install/), and the database privileges
it needs before the first schema converges are
[Databases and privileges](../databases/).
