---
title: Databases and privileges
description: The supported engines and the least authority each one needs.
---

The initial operator support contract is deliberately narrower than every
database that the Ptah CLI can address. A database release line is supported by
the operator only when CI proves it. PostgreSQL 17.x and MySQL 8.4.x LTS run the
complete OCI, observation, planning, approval, Apply, failure-recovery, and
convergence lifecycle on every supported Kubernetes minor, on every push. Every
other line in the table runs a smoke of the same paths on the newest supported
minor.

| Engine | Supported release line | Matrix image |
| --- | --- | --- |
| PostgreSQL | 17.x | `postgres:17-alpine@sha256:18cfe3ef5e6815560c98237d6216d1e5119702fb0f3894c8785dd58b8bbe5d73` |
| MySQL | 8.4.x LTS | `mysql:8.4@sha256:b3b90af2a6552ae30c266fdb7d5dd55f3afb72404bb78d37fe8a23eb857fd3fb` |
| PostgreSQL | 18.x | `postgres:18-alpine@sha256:898c60cb390d1085bc97bdd6a1ae968757421df394b071848b52b1c09c89d6a5` |
| PostgreSQL | 16.x | `postgres:16-alpine@sha256:cbf42f0edc946c0bc1b8eeed62403734e1f25dc67a3491455d07a92fdb558b28` |
| PostgreSQL | 15.x | `postgres:15-alpine@sha256:1d4031d6ed0a9b774b365f99a3c16127217eb19f699d8d43fc43b732748601ef` |
| MySQL | 9.7.x LTS | `mysql:9.7@sha256:1954314de304d70fe85c67204d4676891ffa11dcd7caedaf5e9bc50b5f6be446` |
| MySQL | MariaDB 12.3.x LTS | `mariadb:12.3@sha256:71541e69e0a1fbec2fa57d6b3b30d751c7847ca77ce66f5af4ffff48060c37c8` |
| MySQL | MariaDB 11.8.x LTS | `mariadb:11.8@sha256:e1d5495f445654134f226f55a41ce0da227116f6f27f283101f405c794d841fc` |

The immutable references identify the current matrix environments; they do not
restrict production to one image vendor. A release line outside this table is
best effort: no CI run tests it, and the operator does not refuse it. For MySQL
and MariaDB the table takes LTS lines only, so an innovation release such as
MySQL 26.10 is best effort. `support/databases.json` declares a line that is
being added, and the `Added database lines` workflow runs the smoke on it, on a
schedule and before a release, on the newest supported Kubernetes minor. The
smoke plans, approves and applies a schema until it is `InSync`, drops a column
behind the operator's back and requires the drift to be found and planned with
nothing applied, and reads, approves and applies a migration's history, through
the same code that runs those steps in the full lifecycle. A line joins this
table only after that run is green on it. The CRD selects an engine but
intentionally does not trust a user-supplied server version. The executor
discovers server capabilities from the live connection and refuses unsupported
DDL instead of rendering for an asserted version.

Database support is also scoped to the Ptah executor build exercised by the
matrix. Installation requires both its digest-pinned image and a version
identity verified from that image's provenance: the chart a release publishes
carries that release's pair, and any other chart takes both as explicit values.
No chart can silently assign an unrelated version to a different digest; both
values remain part of every plan and applied binding.
Which build that is, and what has actually been run against it, is
[Ptah compatibility](../ptah/).

## PostgreSQL authority

Use a dedicated login that is the owner of the managed objects, or grant it
membership in a dedicated no-login owner role. PostgreSQL does not provide a
general `ALTER` privilege for objects owned by another role, so object
ownership is the reliable least-authority boundary.

The login needs only:

- `CONNECT` and `TEMPORARY` on the target database;
- `USAGE` on each managed schema;
- the ability to create objects in each managed schema;
- ownership of every object the desired schema may alter or drop.

Ptah creates a temporary table, and rolls it back, to read a declared column's
type and default in PostgreSQL's own spelling: `varchar(10)[]` comes back as
`character varying(10)[]`. Without `TEMPORARY` it compares such a column as
declared, and a column it created can read as changed on every plan. A new
database grants `TEMPORARY` to `PUBLIC`, so a login holds it there unless
someone revoked it.

For a database `app` whose managed schema is `public`, these statements create
that login. Run them as a superuser connected to `app`: a grant on a schema
applies in the database the session is connected to, so from another database
the last one grants on the wrong `public`. Create the managed objects as the
login, and it owns them:

```sql
CREATE ROLE ptah LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
GRANT CONNECT, TEMPORARY ON DATABASE app TO ptah;
GRANT USAGE, CREATE ON SCHEMA public TO ptah;
```

Set its password with `\password ptah` in `psql`. The client hashes the
password, so the server log never holds it.

Since Ptah v0.28.0 an Apply that sends a statement also writes Ptah's
[schema apply log](https://github.com/stokaro/ptah/blob/b61f27549bccb09ce59680a0656a09ef4a220c09/docs/site/src/content/docs/direct/apply-log.md),
the table `ptah_schema_apply_log`: one row before its first statement and one
after it. The first such Apply creates the table in `public`, and the `CREATE`
above is all it needs, so the login owns the table. Ptah refuses a table of that
name another role owns, and the Apply then goes on without its rows.

A view the schema gives to another role, by declaring its owner, needs more.
So does a view or a materialized view of another role that a plan drops and
makes again, which since Ptah v0.30.0 ends with `ALTER VIEW ... OWNER TO` that
role, or `ALTER MATERIALIZED VIEW ... OWNER TO`. The login has to be
allowed to give the view to that role: since PostgreSQL 16 it needs `SET` on
the role, granted by `GRANT reporting TO ptah WITH SET TRUE`, and before 16 it
needs membership in the role. The role needs `CREATE` on the view's schema.
Since Ptah v0.30.1 `schema apply` refuses a plan that misses either before any
statement runs, with the code `owner-transfer` or `owner-schema-privilege`, and
one that names a role the server lacks with `missing-owner-role`. `schema plan`
does not check owners, so a Plan meets the refusal in the `schema apply` dry run
it runs on the saved plan, and the operator reads the code from that dry run.
An approved plan's Apply meets the same check before its first statement, and
then sends nothing and writes no schema apply log entry, so a database that
never held the log does not gain the table
([stokaro/ptah#6201](https://github.com/stokaro/ptah/pull/6201)).
[A Plan that stops without saying why](../../troubleshoot/condition-reasons/#a-plan-that-stops-without-saying-why)
lists them. Every such plan waits for an approval as `Ownership`.

Since Ptah v0.31.0 the schema may declare a logical replication publication
([stokaro/ptah#6216](https://github.com/stokaro/ptah/pull/6216)). To create
one, PostgreSQL requires `CREATE` on the database and ownership of each table
it lists, and a superuser for `FOR ALL TABLES` or `FOR TABLES IN SCHEMA`. A
schema that declares no publication leaves every one the database holds alone.
Once it declares one, its plan drops each publication it does not declare,
which makes the plan destructive. A publication grants no role anything, so
the operator raises no privilege change for one.

Ptah reads publications only when the read covers every schema the database
holds. Under a URL that pins `search_path` in a database with another schema,
Ptah cannot decide whether a declared publication exists, so it never creates
one: the plan leaves it out, and the drift report counts it as `undecided` and
fails without finding drift. The schema reads
[`DriftUndecided`](../../troubleshoot/condition-reasons/#a-declared-object-ptah-could-not-decide):
it is not in sync, nothing is planned for the publication, and `Ready` names
it. Declare a publication only for a URL that reads the whole database.

That authority plans and applies what the login owns. It is enough to report what
another role added to the database, and not enough to change it. Owning the
database or a schema is more: PostgreSQL lets the owner drop what is in it, whoever
created that. [What the login cannot see](#what-the-login-cannot-see) says what
follows from each.

Grant extension, role, or cross-schema authority only when the desired artifact
actually manages those object kinds. Keep the login out of superuser and
cluster-wide administrative roles. Session advisory locking does not justify
broadening its DDL authority.

## MySQL authority

Use a dedicated account scoped to the one managed database. Grant the DDL verbs
the desired object kinds need, and the privileges that let the account see every
object a comparison reads. A typical table-and-index schema needs `SELECT`,
`CREATE`, `ALTER`, `DROP`, `INDEX`, and `REFERENCES` on that database, every
schema needs `TRIGGER`, `EXECUTE`, and `SHOW VIEW` there as well, and
`LOCK TABLES` lets a change run that keeps fewer digits of a value:

```sql
GRANT SELECT, CREATE, ALTER, DROP, INDEX, REFERENCES, TRIGGER, EXECUTE, SHOW VIEW, LOCK TABLES ON `app`.* TO 'ptah'@'%';
```

Ptah locks the table of such a change with `LOCK TABLES ... WRITE` while it
reads its rows again and converts the column, so no row written in between is
rounded unread. Readers of the table wait through the read and the conversion.
An Apply or a migration that makes such a change fails without the privilege.

Escape each `_` or `%` in the database name as `\_` or `\%`, inside the
backquotes. With `partial_revokes` off, MySQL's default, a database-level grant
reads both as wildcards, so a grant on `` `my_app`.* `` also covers a database
named `myXapp`. Write `` `my\_app`.* `` instead.

MySQL lists in `information_schema` only what an account holds a privilege on,
and a comparison reads an object it cannot see as absent. `TRIGGER` is the only
privilege that shows triggers, so it also lets the account create and drop them.
`EXECUTE` lets the read prove it listed every routine in the database; it also
lets the account call any routine there, including a `SQL SECURITY DEFINER` one
another account defines later. `SHOW VIEW` shows the definitions of views. Add
`CREATE VIEW`, `EVENT`, `CREATE ROUTINE`, or `ALTER ROUTINE` only if those
objects are managed.

A view runs as its definer unless it says `SQL SECURITY INVOKER`, and a plan
that replaces a view sets the mode again. A replacement that names no
`DEFINER` makes the account that runs it the view's definer. Since Ptah v0.29.3
a plan refuses to replace a view the database holds as `INVOKER` when the
declaration names no mode, and the Plan stops with `PlanRefused` and the code
`view-security-option`; from v0.26.0 to v0.29.2 such a plan switched the view
to `DEFINER`. Declare the mode each managed view should have.

Since Ptah v0.29.4 a view that runs as its definer, before and after the
change, keeps that definer. Where the login is the definer, the plan names it,
``CREATE OR REPLACE DEFINER=`ptah`@`%` VIEW``. Where another account is the
definer, the plan is refused with the code `view-definer`
([stokaro/ptah#6109](https://github.com/stokaro/ptah/pull/6109)): replacing the
view as the login would run it with the login's privileges. Manage such a view
as its definer, declare it `SQL SECURITY INVOKER`, or list it in
`spec.policy.exclude`. A view held or declared as `INVOKER` is still replaced,
and the login becomes its definer.

A schema plan names no definer but the account its read ran as, and an Apply
connects as the login its plan was read as, so a schema's login needs no global
privilege for its views while it matches the same MySQL account from every
Pod. A login that matches two, as `'ptah'@'%'` and `'ptah'@'10.244.1.%'` do,
can run an Apply as another account than its plan's read, and Ptah refuses
that Apply as `definer-privilege`. A migration file can name any account. A
statement that names another account as a definer needs the privilege the
server checks for it: `SET_ANY_DEFINER` on MySQL, with
`ALLOW_NONEXISTENT_DEFINER` as well for an account the server does not have,
and `SET USER` on MariaDB. Since v0.29.4 Ptah refuses a migration run before
the first file when the login's grants show that it may not name such an
account
([A definer the login may not name](../../troubleshoot/condition-reasons/#a-definer-the-login-may-not-name)).
Grant it only to the login of a migration whose files name another definer,
with `GRANT SET_ANY_DEFINER ON *.* TO 'ptah'@'%'` on MySQL or
`GRANT SET USER ON *.* TO 'ptah'@'%'` on MariaDB. `SET_ANY_DEFINER` lets the login create objects that run as any account on the
server, including an administrator, so it reaches past the managed database.
A migration file that `ptah migrations generate --replay` wrote names no
definer for a view it replaces, since the replay's definers are the dev
server's, and Ptah warns about each such view on standard error when it writes
the file. The migration's login becomes the definer of each such view when the
operator runs the file. Write `DEFINER=` into the file to keep another one.
[Plans that change privileges](../../reference/plans-and-approvals/#privilege-changes)
says why every MySQL view a plan replaces waits for an approval under
`apply: Always`.

Do not grant global administration, user-management, file, replication, or
grant-option privileges. `SHOW_ROUTINE` is the one global privilege a schema's
account may need, and a migration whose files name another definer adds the one
above. `EXECUTE` does not show the body of a routine another account defined,
so where the managed database holds one, the read fails at exit 2 and Ptah's
message names the routine and `SHOW_ROUTINE`. Grant it then, and only then:

```sql
GRANT SHOW_ROUTINE ON *.* TO 'ptah'@'%';
```

`SHOW_ROUTINE` reads routine definitions in every database on the server and
writes nothing.

An Apply writes the schema apply log on MySQL too, as
[PostgreSQL authority](#postgresql-authority) describes. The grant on
`` `app`.* `` lets the first Apply that sends a statement create
`ptah_schema_apply_log` and holds no `INSERT`, so both rows are lost, each with
error 1142. The Apply goes on and ends as it would have, and the operator does
not report the loss. To keep the rows, grant `INSERT` on that one table once an
Apply has created it. MySQL refuses the grant while the table does not exist:

```sql
GRANT INSERT ON `app`.`ptah_schema_apply_log` TO 'ptah'@'%';
```

A table grant reads the database name as written, so leave each `_` and `%`
unescaped here. `` `my\_app`.`ptah_schema_apply_log` `` names a database that
does not exist, and MySQL refuses it with the same error 1146 it gives before
the table exists.

The operator rejects credential-bearing principal DDL and MySQL connection
parameters that can inject session SQL. `multiStatements` is always rejected.
Conventional IPv6 MySQL URLs must include an explicit port; the network DSN form
remains supported without one.

The privileges above decide which object kinds the account can see, and the
executor refuses a read that cannot see one of them rather than report less:
[What the login cannot see](#what-the-login-cannot-see).

## Session bounds {#session-bounds}

A session keeps what Ptah took on it, such as the schema apply lock, the
migration lock, an open transaction or a statement still running, until the
server ends it. A Pod that stops closes its connections, and the server sees
that. A Pod on a node that is gone, or cut off from the database, closes
nothing, and the server keeps the session until it notices. So the runner adds
bounds to the URL each Ptah process connects with. The URL the Secret holds is
what the target identity is read from, so the bounds change no plan, approval
or proof binding. A setting the URL already makes keeps the URL's value.

### PostgreSQL bounds

The runner adds five startup parameters. Any role may set them.

| Parameter | Value | What it does |
| --- | --- | --- |
| `tcp_keepalives_idle` | `60` | Seconds without traffic before the server probes the connection. |
| `tcp_keepalives_interval` | `10` | Seconds between probes. |
| `tcp_keepalives_count` | `6` | Probes left unanswered before the server drops the connection. |
| `tcp_user_timeout` | `120000` | Milliseconds that data or a probe may stay unacknowledged before the server drops the connection. |
| `client_connection_check_interval` | `10000` | Milliseconds between checks, while a statement runs, that the client is still connected. |

A session cut off from its Pod ends about two minutes after the last thing the
Pod sent or acknowledged, whether the server was waiting for the next command
or sending. A statement still running on it is canceled within ten seconds
after that, and within ten seconds of a Pod that stopped and closed its
connection. Measured on PostgreSQL 17 with the pinned Ptah: a `migrations up`
cut off during a long statement lost its lock session 2 minutes after the cut,
and the statement before that. A `migrations up` that was killed lost its
statement within 15 seconds. Without the bounds, each statement ran on and the
cut-off sessions kept the lock.

A query parameter in any letter case sets a parameter, and so does a `-c` or
`--` switch in the URL's `options`. To give one another value, put it in the
URL. `0` leaves a keepalive setting to the operating system and turns
`client_connection_check_interval` off. A value in the server's configuration
does not count: the parameter the runner sends overrides it for the session.

The server applies these only where its operating system can. Where the
operating system cannot report a closed socket, as on Windows, the server
refuses `client_connection_check_interval` and the connection with it, so set
it to `0` in the URL. A setting the operating system lacks otherwise, such as
`tcp_user_timeout` on Windows, is written to the server log and not applied,
and that session goes without that bound. A server before PostgreSQL 14 does
not know `client_connection_check_interval` and refuses every connection that
sends it. No supported release line is older than 15.

A connection pooler receives these as startup parameters. PgBouncer refuses a
startup parameter it does not track, and Ptah's error then names it: the
database URL carries the startup parameter, which the server or the proxy in
front of it refuses. Listing the five in PgBouncer's
`ignore_startup_parameters` lets the connection through. The bounds then stop
at the pooler, and the pooler's own settings decide how long a session cut off
from its Pod lasts on the server.

### MySQL and MariaDB bounds

The runner adds `wait_timeout=300`, which the driver sets on each session as
it connects. The server ends a session that has waited five minutes for its
next command, and the locks it holds go with it. MySQL and MariaDB keep no
keepalive timing per session, so this is the one bound a session can set. The
operator refuses `wait_timeout` in the URL, as it refuses every session
variable there, so the bound always applies.
Measured on MySQL 8.4 with the pinned Ptah: a `migrations up` cut off during a
60-second statement lost `ptah_migrate` 5 minutes after the cut, and the
statement's session 5 minutes after the statement ended. Without the bound, the
lock was still held 6 minutes after the cut.

Ptah does not leave a session that holds one of its locks waiting that long
while it runs. It checks the session of the migration lock every second, and
an Apply and the dry run of a Plan work on the session that holds the schema
apply lock. A pooled session the server ends this way is replaced by the driver
when it is next used.

A statement that is running is not waiting, and nothing a session can set
stops a DDL statement. A Pod that stops or is cut off during one leaves the
statement running to its end, and the server ends the session five minutes
after that. The operator can hand the database Lease on before then: a
`PtahMigration` once its Pod has stopped, and a `PtahSchema` at the end of the
Apply's window and grace. Another resource's Apply can then start while the
statement still runs. The statement's metadata lock keeps the two off its
table, and the window stays open for every other table.

`lock_wait_timeout` bounds the part of a DDL statement that waits for a
metadata lock: a year by default on MySQL, and a day on MariaDB. A statement
cut off while it waits keeps its place in the table's lock queue, and every
later query on the table waits behind it. Set `lock_wait_timeout` for the
executor's account. The server keeps no system variable per account, and the
operator refuses one in the URL, so `init_connect` is where an account gets its
own:

```sql
SET GLOBAL init_connect = 'SET SESSION lock_wait_timeout = CAST(IF(CURRENT_USER() = ''ptah@%'', 60, @@GLOBAL.lock_wait_timeout) AS UNSIGNED)';
```

Measured on MySQL 8.4, the account named there reads 60 and every other
account the server's value. `init_connect` runs for every account without
`CONNECTION_ADMIN` or `SUPER`, and a statement in it that fails ends the
connection of each of them, so try it on a test server first. Where the server
already has an `init_connect`, add the statement to it rather than replace it,
and set it in the server's configuration file as well, so a restart keeps it.
Choose a timeout longer than the longest wait a migration needs behind your
applications' transactions. With it, a MySQL session cut off from
its Pod lasts for the rest of the statement it was running, or up to
`lock_wait_timeout` for a statement still waiting for its lock, and five
minutes after that.

## What the login cannot see

The executor reads the database as the login in the target URL, and a comparison
reads what that login cannot see as not there. An empty `driftFindings` list
says the login found no difference. It does not say that nobody added anything.

This section describes Ptah v0.44.0, the executor this operator build pins
([Ptah compatibility](../ptah/)), measured with `schema drift` and `schema plan`,
the commands an Observe and a Plan run, against PostgreSQL 17.11 and MySQL
8.4.11. The PostgreSQL table was measured at v0.22.0 and the MySQL one at
v0.23.0; the runner harness rows that hold the MySQL refusals pass unchanged at
v0.26.0, v0.28.0, v0.29.0, v0.29.2, v0.29.3, v0.29.4, v0.29.5, v0.30.1, v0.31.0, v0.32.0, v0.33.0, v0.33.1, v0.34.0, v0.35.0, v0.35.1, v0.35.2 and v0.44.0. The acceptance rows that
change a database by hand and read what the next Observe or Plan reports run at
the pinned build on PostgreSQL 15, 16, 17 and 18, on MySQL 8.4 and 9.7, and on MariaDB 12.3 and 11.8. They connect as
the login the statements above create, with `CREATE` on the database added only
where the artifact declares an extension, or as a MySQL account that holds the
grant above and nothing else. Another role or account makes each change they
read. The runner harness holds the MySQL refusals to the release image. Another
executor build can answer differently. Neither engine reads an object the login
cannot see as absent at this build: PostgreSQL shows the login every object, and
MySQL refuses the read
([stokaro/ptah#5545](https://github.com/stokaro/ptah/pull/5545)).

### PostgreSQL

The executor reads a schema from `pg_catalog`, which lists every object to every
role, so the report does not depend on what the login holds. Since Ptah v0.30.0
it also reads the settings of each role from `pg_db_role_setting`, and since
v0.31.0 the publications from `pg_publication`, `pg_publication_rel` and
`pg_publication_namespace`, which every role can read as well. The login this page
describes gets the report a superuser gets, and a login that owns through a
no-login owner role reads the same:

| Created by another role | The login | The login with `pg_read_all_data` | A superuser |
| --- | --- | --- | --- |
| A table | `tables_removed` | `tables_removed` | `tables_removed` |
| That table's primary key | `constraints_removed` | `constraints_removed` | `constraints_removed` |
| A view | `views_removed` | `views_removed` | `views_removed` |
| A function | `functions_removed` | `functions_removed` | `functions_removed` |
| An index on a table the login owns | `indexes_removed` | `indexes_removed` | `indexes_removed` |
| A column on a table the login owns | `columns_removed` | `columns_removed` | `columns_removed` |
| A table in a schema the login holds no `USAGE` on | `tables_removed` | `tables_removed` | `tables_removed` |

A table the desired schema declares reads as present whoever owns it: no finding,
and the plan answers `no-changes`. Do not grant `pg_read_all_data` for this. It
changes nothing in the report, and it lets the login read the data of every table
in every database it can connect to.

The report also covers every schema the URL covers. With a URL that pins no
`search_path` that is the whole database, so the table in the last row counts as
drift, and the command warns on standard error that the plan drops it. Pin
`search_path` in the URL to leave other schemas out.

A pinned `search_path` limits what is read, not what the declaration creates. An
artifact that declares a table in a schema the URL leaves out plans `CREATE
SCHEMA IF NOT EXISTS` for that schema. The statement only adds, so under `apply:
Always` it runs without an approval, and for the login this page describes it
fails with `permission denied for database` and an unknown outcome. Set `apply:
OnApproval` for an artifact that can name schemas of its own, or give it a login
that may create them.

The plan drops what the declaration leaves out, and reading an object does not
give the login the authority to do that. For the login this page describes, a `DROP`
of a table, a view or a function another role owns fails with `must be owner of
table`, or of `view` or `function`, and an unknown outcome. For a table in a schema
without `USAGE` it fails with `permission denied for schema`, the same way. A `DROP
INDEX` on a table the login owns runs.

A login that owns the database or the schema can run that `DROP`, whatever privilege
it holds on the table: `has_table_privilege` reads false, the Apply succeeds, and the
table and its rows are gone. It takes `allowDestructive: true` and an approval, so
read what the plan drops before you give either to such a login.

Such a plan does not go away by itself. It is destructive, so the resource stays
blocked, and every later release of it plans the same `DROP` beside its own change:
a new column reads `[ADD COLUMN, DROP TABLE]`, and the whole plan stops. Choose one:

- A table that should stay, such as a monitoring agent's: list it in
  `spec.policy.exclude`. It takes a table, a view, a function or a sequence by name,
  a table in another schema as `other.t`, and a whole schema as `other.*`. The plan
  leaves it alone and the rest of the schema converges. Since Ptah v0.33.0 an entry
  also keeps a constraint the desired schema leaves out, named through its table:
  `t.c` or `t.c[type=constraint]`, `t.c[type=index]` for a primary key or a `UNIQUE`
  constraint, and `t.c[type=check]` for a `CHECK`
  ([stokaro/ptah#6256](https://github.com/stokaro/ptah/pull/6256)), and on PostgreSQL
  an `EXCLUDE` constraint ([stokaro/ptah#6247](https://github.com/stokaro/ptah/pull/6247)).
  v0.32.0 planned to drop a primary key or a `UNIQUE` constraint under `[type=index]`,
  the index of a `UNIQUE` constraint under `[type=constraint]`, a `CHECK` under
  `[type=check]`, and an `EXCLUDE` constraint under every selector. `status.target.driftFindings`
  still counts it, because an Observe reads without exclusions.
- A table that should not exist: have its owner drop it.
- A table this schema should manage: suspend the resource, hand the table to the login
  with `ALTER TABLE ... OWNER TO`, and declare it before resuming.

A login with `USAGE` on no schema on its `search_path` has no current schema. The
read fails at exit 2 and says so, so an Observe fails rather than finding nothing.

### MySQL

MySQL has no catalog that lists every object to every account:
`information_schema` lists only what the account holds a privilege on. The
executor checks that the account could see every trigger, routine and view
definition in the database before it compares, and refuses the read when it
could not. `schema drift` and `schema plan` then exit 2 with
`permission_denied`, and Ptah's message names the privilege each kind needs. The
operator fails the Observe or the Plan with `permission_denied` and a sentence
that names the kinds of object the account cannot see, such as "the user cannot
see every trigger and routine in the database". Status carries no database or
object name.

| Account, on the managed database unless noted | Only the declared tables | A trigger and routines another account made | A view |
| --- | --- | --- | --- |
| `SELECT`, `CREATE`, `ALTER`, `DROP`, `INDEX`, `REFERENCES`, the login this page documented before this build | refused: triggers, routines | refused: triggers, routines | refused: views, triggers, routines |
| The above with `TRIGGER`, `EXECUTE`, `SHOW VIEW`, the login this page documents | read | refused: routines | read |
| The above without `SHOW VIEW` | read | refused: routines | refused: views |
| The login this page documents, and `SHOW_ROUTINE` on `*.*`, its only global grant | read | read: `triggers_removed`, `functions_removed` | read |

The login this page documented before this build fails every Observe and Plan,
on an empty database too, because it cannot show that it saw every trigger and
routine. `EXECUTE` lists the routines in the database and shows the body of the
routines the account defined itself. A routine another account defined stops the
read, and Ptah's message names it, until `SHOW_ROUTINE` is granted globally. An account with table-level grants does
not see a table it holds nothing on. A hand-made event is not reported under any
account, `root` included: the drift document lists events under `not_compared`,
which the operator does not read.

## Proving a custom privilege set

Privilege requirements depend on the exact desired object kinds. Validate a
custom role against a non-production database with the same engine release and
artifact before using it in production. The proof must include observation,
plan dry-run, one representative Apply, and a subsequent no-change plan. A
permission error after Apply dispatch is outcome-unknown and requires the
normal read-only convergence proof; it is not safe evidence that nothing
changed.
