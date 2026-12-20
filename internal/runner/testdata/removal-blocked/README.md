# A drop the selection blocks

The database `postgres` held two tables, created as its superuser, and
`desired.sql` declares only the first:

```sql
CREATE TABLE kept (id integer PRIMARY KEY);
CREATE TABLE legacy (id integer PRIMARY KEY, note text);
```

Every file here was printed by the Ptah v0.44.0 release image that
`support/ptah.json` pins,
`ghcr.io/stokaro/ptah@sha256:492b2374825a4fee7dbb06846bcac4ce9c40861f793d377950424aa613dff674`,
against
`postgres:17-alpine@sha256:18cfe3ef5e6815560c98237d6216d1e5119702fb0f3894c8785dd58b8bbe5d73`,
PostgreSQL 17.11, as its superuser, on an arm64 host, on December 19, 2026.

`schema-drift-postgres-17.json` is what
`ptah schema drift --schema-file desired.sql --format json --exclude legacy.note`
printed on standard output, stored byte for byte but for the `sources` and
`database_url` lines, which are removed as they are from the other drift
fixtures. It exited 1, drift found, with nothing on standard error. Dropping
`legacy` would remove the excluded column `note`, so Ptah keeps the table and
reports the drop under `removals_blocked`. The same command without
`--exclude` reported `tables_removed` and `constraints_removed` instead.

`schema-plan-postgres-17.json` and `schema-plan-postgres-17.stderr` are what
`ptah schema plan --schema-file desired.sql --output /tmp/plan.json --json --exclude=legacy.note`
printed on standard output and standard error against the same server, stored
byte for byte. It exited 2 with the outcome `failed` and no refusal code, and
saved no plan.

These files are not under `internal/dataplane/testdata`, because every file
there is a document a runner harness row prints, and
`TestCommittedCapturesHaveNoStrayFile` refuses any other. Observe reads drift
with no selection, so no harness row prints this report.
