# A type change that can round a value

The database `postgres` held the table below, created as its superuser, with
the rows `(1, 1.25)` and `(2, 3.5)`, and `desired.sql` declares the column
with two digits after the point instead of four:

```sql
CREATE TABLE prices (id integer PRIMARY KEY, amount numeric(10,4) NOT NULL);
```

Every file here was printed or saved by the Ptah v0.44.0 release image that
`support/ptah.json` pins,
`ghcr.io/stokaro/ptah@sha256:492b2374825a4fee7dbb06846bcac4ce9c40861f793d377950424aa613dff674`,
against
`postgres:17-alpine@sha256:18cfe3ef5e6815560c98237d6216d1e5119702fb0f3894c8785dd58b8bbe5d73`,
PostgreSQL 17.11, as its superuser, on an arm64 host, on December 19, 2026,
and is stored byte for byte.

`saved-plan-postgres-17.json` is the plan
`ptah schema plan --schema-file desired.sql --output /tmp/plan.json --json`
saved. The command exited 0 with the outcome `changes`. No row held a value
with more than two digits after the point, so the plan records the change
under `roundings` for `schema apply --plan` to read again.
`schema-apply-dry-run-postgres-17.json` is what
`ptah schema apply --plan /tmp/plan.json --auto-approve --json --dry-run`
printed for that plan against the same server. It exited 0.

The server then took the row `(3, 1.2345)`. The same dry run of the same plan
printed `schema-apply-dry-run-rounded-postgres-17.json` on standard output and
`schema-apply-dry-run-rounded-postgres-17.stderr` on standard error, and
exited 2 with the code `rounded-values`. The same plan command printed
`schema-plan-rounded-postgres-17.json` and
`schema-plan-rounded-postgres-17.stderr`, and exited 2 with the same code.

`saved-plan-allowed-postgres-17.json` is the plan the same command saved with
`--allow-value-rounding` against a fresh server of the same image that held the
three rows. It exited 0 and warned on standard error that the change runs
without a scan of the values. The plan records `value_rounding_allowed` and no
`roundings`. The runner never passes the flag.

These files are not under `internal/dataplane/testdata`, because every file
there is a document a runner harness row prints, and
`TestCommittedCapturesHaveNoStrayFile` refuses any other. No harness row
narrows a column type.
