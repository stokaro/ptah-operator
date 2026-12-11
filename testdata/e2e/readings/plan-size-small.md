The two small plan documents were generated on 2026-11-14 by the Ptah
v0.28.0 release image
`ghcr.io/stokaro/ptah@sha256:34356290733b9c7ce526312b8ce89f753c85a04c9c187d71b4cbd63af0080977`
(commit `2ee460a688d63f34e853b1eee4228a2463a6baa8`), for arm64. On 2026-11-15
the v0.29.0 release image
`ghcr.io/stokaro/ptah@sha256:1a33d8ef8b6f06226d6ebd202b8ef8620227d7d3346b66a5991afd04844e17e8`
(commit `75fa9991177e9049b66fe2e37abec0db40f47568`), run the same way, wrote
both documents byte for byte, so they stay. Later that day the v0.29.2 release
image
`ghcr.io/stokaro/ptah@sha256:f3272308b3d28008f9d574690fe1543637c3f4c09f60028437ae27780d719d2a`
(commit `ba500e11b2536ad7dad1720e5cbd9bf7292dba8b`) ran the same command through
the lab of `support/qualification/probes/schema_sql_readings.py` rather than the
setup these were written in. It wrote the PostgreSQL document
byte for byte, and the MySQL one with only the plan name and the
`from_fingerprint` changed, which identify the database the plan read. The
v0.29.0 image, run through the same lab, wrote both documents byte for byte as
v0.29.2 did. On 2026-11-16 the v0.29.3 release image
`ghcr.io/stokaro/ptah@sha256:094035745e808214833f5984363f0f36c50db1d3eccb978d6eeeeaaf98512d96`
(commit `dfbda1b29a7e4591a41334c6949dddac3a6bd69d`), run through the same lab,
wrote the PostgreSQL document byte for byte and the MySQL one with only the plan
name and the `from_fingerprint` changed, as v0.29.2 did, so both stay. Later
that day the v0.29.4 release image
`ghcr.io/stokaro/ptah@sha256:3b9f644a08221cdcde9062c6d23c55b6fbcccaaa9d4edc2aec10dd80f0f448f1`
(commit `1f1ff93c5ac8fe34f80845bb1600ac6a3bcee788`) did the same again, and so
did the v0.29.5 release image
`ghcr.io/stokaro/ptah@sha256:98874de7994f2314d3acb699430ca5b21025792c44ff8c17086a222226ae1aae`
(commit `8a634c0574427e313392f1131382cf4346d05b0d`) on 2026-11-17. On
2026-11-18 the v0.30.1 release image
`ghcr.io/stokaro/ptah@sha256:dad67242b23d6ffbd0c0ec43b91aefab5a43cbdea1dca3e6361df6ebca631e3f`
(commit `c5fba763a6fb346fc8a35d2f336d75a91385e3b9`), run through the same lab,
wrote the MySQL document with only the plan name and the `from_fingerprint`
changed, so it stays. The PostgreSQL document here is v0.30.1's: its statement
names the table's schema, as `CREATE TABLE "public"."e2e_plan_size_limit"`, and
the plan records that schema as `placed_schema`
([stokaro/ptah#6132](https://github.com/stokaro/ptah/pull/6132)), so it
measures 819 bytes where v0.29.5's measured 779. Later that day the v0.31.0
release image
`ghcr.io/stokaro/ptah@sha256:ffd3bdc6e81e3875df4b7784eaf6cf6732834c70eeef2776edec47caea97a7e2`
(commit `dc2decdee2617a350475d0f17347c7fb09dbce97`), run through the same lab,
wrote both documents with only the plan name and the fingerprints changed, both
of them on PostgreSQL and the `from_fingerprint` on MySQL, so both stay. The
same day the v0.32.0 release image
`ghcr.io/stokaro/ptah@sha256:0d4ae16df66558f7710ce968d930c1e7b337f9ac93309e36412841cbdf1bc8fc`
(commit `da2df4a5e7088e3efcdec6b8f08110c23572bb74`) wrote both byte for byte as
v0.31.0 did. On November 19, 2026 the v0.33.0 release image
`ghcr.io/stokaro/ptah@sha256:933cc38f93375e0a83ff49db0cfdcee301ab328e95d13496fb2b2be82be1f906`
(commit `37c98b0024b136dd5079f42dd705d49ab24aeb52`) wrote both with the same
statements and size, 819 and 23,373 bytes. Only the plan name and the
fingerprints moved, both on PostgreSQL and the `from_fingerprint` on MySQL, so
both stay. Later that day the v0.33.1 release image
`ghcr.io/stokaro/ptah@sha256:37c16165f4184ddfd80cf61da9a366fe13ab950830b095f401e91de2c2f4383c`
(commit `f7c85bdc579c9e5939108a892f11e3d6d0974248`) wrote both byte for byte as
v0.33.0 did. On November 20, 2026 the v0.34.0 release image
`ghcr.io/stokaro/ptah@sha256:8be4bebe660fcc427028ce854f815f5e5ae24854134d80d6ed9f00ab3aaaa1dc`
(commit `90e98f6ca0b3d77e66b0d5e72a6a9e22da20653a`), run against disposable PostgreSQL 17.11 and MySQL 8.4.11
servers as their superusers rather than through the lab, wrote the MySQL
document byte for byte and the PostgreSQL one with the same statement and size
and only the plan name and the fingerprints changed, so both stay. On November
22, 2026 the v0.35.0 release image
`ghcr.io/stokaro/ptah@sha256:f76221499b83c232d737894daea53f8c3e1ebad20d6602f05b88ffae1134913a`
(commit `1ec0b95eea95afce6f50b5912311ce4822f0636b`), run the same way against
PostgreSQL 17.11 and MySQL 8.4.11, wrote both with the same statements and size.
Only the plan name and the fingerprints moved, both on PostgreSQL and the
`to_fingerprint` on MySQL, so both stay. On November 24, 2026 the v0.35.1
release image
`ghcr.io/stokaro/ptah@sha256:4b66856f2d0780ff697155575c97e900b7b7654d8141c6368ee77f79db2c90d5`
(commit `ff4a4368f96968e6f43322e3e5dd27f2415e0013`) and the v0.35.0 one, run the same way
against PostgreSQL 17.11 and MySQL 8.4.11, wrote both documents byte for byte as
each other. Against the files here only the plan name and the fingerprints
moved, both on PostgreSQL and the `to_fingerprint` on MySQL, so both stay. On
December 11, 2026 the v0.35.2 release image
`ghcr.io/stokaro/ptah@sha256:07e0762196743804f28dfb98a327990ad6614b5a4ce7f958ad5f55911f6fb0b9`
(commit `878d9d13e6dbbaf09dbade392ece89bacdc660d8`) and the v0.35.1 one, run the same way, wrote
both documents byte for byte as each other, and against the files here moved the
same fields. Each run was
`ptah schema plan --schema-file <source> --output <plan> --json` against empty
PostgreSQL 17.11 and MySQL 8.4.11 databases named `plan_size`, from the images
`support/databases.json` pins for those lines, and the source is what
`e2e-handcraft-oci plan-size-schema <engine> 32 0` writes
(`test/e2e/handcraftoci`). These are standalone native CLI fixture
measurements; they do not supply Kubernetes or production acceptance.

The first fixtures came from an executor built from Ptah commit
`f6e562c5b0986cd29a53a5cc01938827336b780a` with this repository's
`Dockerfile.executor`. The v0.16.0 release image, run the same way, reproduced
their statements and byte sizes exactly; only the plan name and the
fingerprints, which identify the database the plan read, differed. v0.17.0 no
longer writes the `-- POSTGRES TABLE: <name> --` or `-- MYSQL TABLE: <name> --`
line in front of each `CREATE TABLE`, so its documents are shorter: 741 bytes
instead of 784 on PostgreSQL, and 23,309 instead of 27,709 on MySQL. On
2026-11-04 the v0.18.0 release image
`ghcr.io/stokaro/ptah@sha256:9f8797986124add44d0232a17cd17e6f03cfec76b1711efc53c169483b7b4303`
(commit `6e1d430e51312de325a8f0238e601547a6c473d5`), run the same way against
PostgreSQL 17.11 and MySQL 8.4.13, reproduced both documents' statements and
byte sizes exactly; only the plan name and the fingerprints differed. The v0.22.0
image reproduces both documents' statements and adds the `scope` Ptah has recorded
since v0.19.0, so they measure 779 bytes on PostgreSQL and 23,373 on MySQL, where
the 64 bytes the MySQL document gains include the name of the database it read,
`plan_size`. A longer name is a longer plan, so the cluster scenario gives its five
databases names of one length (`planSizeDatabase`); a name one byte shorter than
the first measured a repeated byte at 5 bytes instead of 6, and stopped the row.
The v0.23.0 image reproduces both documents' statements and byte sizes exactly.
The MySQL document is byte-identical to the v0.22.0 one; the PostgreSQL one
differs only in the plan name and the fingerprints. The v0.28.0 image does the
same again: its MySQL document is byte-identical to the v0.23.0 one, and its
PostgreSQL one differs only in the plan name and the fingerprints.

The SQL source contains 32 `<` bytes in defaults. PostgreSQL uses one TEXT
column. MySQL distributes the total over 100 VARCHAR(16000) columns in a fixed
table set: the pinned source parser cannot accept the expression required by
a MySQL TEXT default. All native plans are non-destructive CREATE TABLE
statements, with no padding or edited plan bytes in the CLI probes.

Adding one `<` byte increases the saved native JSON by six bytes; adding one
`x` increases it by one. With v0.30.1 and v0.31.0 the PostgreSQL envelope is 627 bytes and
the MySQL envelope is 23,181 bytes. With v0.22.0, v0.23.0, v0.28.0, v0.29.0,
v0.29.2, v0.29.3, v0.29.4 and v0.29.5 they were 587 and 23,181; with v0.17.0
549 and 23,117, and before it 592 and 27,517. At v0.23.0 the cluster scenario, which
calibrates from real plans, passed its exact 8 MiB and 8 MiB + 1 byte rows on
both engines on Kubernetes 1.35, 1.36 and 1.37 in CI run 43241757619. Full plans
generated from those envelopes measured exactly 8,388,608 and 8,388,609 bytes
on both engines, and each 8,388,608-byte plan applied from its saved file on a
fresh database. With the `f6e562c5` executor, native OCI-layout publication and
pull also preserved those sizes after canonical HCL conversion, publication ran
with a 256 MiB memory limit and native Plan and Apply with 512 MiB, PostgreSQL
executed its default in an inserted row, and MySQL retained all 100 exact
defaults. Those were not measured again with v0.17.0; the cluster scenario
covers them.

The predicate unit tests expand only these fixtures' default literals while
preserving the other native bytes. The predicate finds each table's statement
by the `CREATE TABLE` that opens it, quoted as the dialect quotes it, and not
by a comment line the planner may write or drop. The cluster scenario
calibrates with real operator-produced plans, publishes generated SQL, and
requires actual native Plan, storage, approval, projection and Apply evidence.
Its oversized refusal must report a saved file of exactly 8,388,609 bytes and
no executable storage, unauthorized SQL or Apply.
