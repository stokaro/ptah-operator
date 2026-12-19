---
title: PtahMigrationPlan
description: Every field of the PtahMigrationPlan resource, generated from the API types.
---

`PtahMigrationPlan` is a namespaced resource in `operator.ptah.run`, served as `v1alpha1`. `kubectl` knows it as `ptahmigrationplans`, or `ptahmplan` for short.

This page is generated from the API types by `make docs-reference`. The shipped CRDs carry no descriptions, so this is where the field documentation lives.

## Examples

Nobody writes a `PtahMigrationPlan`. The operator publishes one when it has
read the database's history and worked out which versions are missing, and the
object is immutable afterwards.

A migration plan names versions rather than carrying SQL: the statements stay
in the artifact, and the plan records which versions run, in which order, and
what each one's checksum was when the plan was computed. Read it with the
plugin:

```sh
kubectl ptah migration orders -n application
```

### Two versions to apply

`currentVersion` is where the database was, and `migrations` is what would run.
`historyFingerprint` binds the history the plan was computed against, so a
version applied by anything else in the meantime retires this plan instead of
letting it run against a database it no longer describes.

```yaml
apiVersion: operator.ptah.run/v1alpha1
kind: PtahMigrationPlan
metadata:
  name: ptah-mplan-19581e27de7ced00ff1ce50b
  namespace: application
  ownerReferences:
    - apiVersion: operator.ptah.run/v1alpha1
      kind: PtahMigration
      name: orders
      uid: 8d3f6c2b-1a4e-4f90-b7c5-2e6a8d0b3f41
      controller: true
spec:
  migrationRef:
    name: orders
    uid: 8d3f6c2b-1a4e-4f90-b7c5-2e6a8d0b3f41
  fingerprint: sha256:19581e27de7ced00ff1ce50b2047e7a567c76b1cbaebabe5ef03f7c3017bb5b7
  createdAt: "2026-09-20T09:12:44Z"
  currentVersion: 12
  historyFingerprint: sha256:4a44dc15364204a80fe80e9039455cc1608281820fe2b24f1e5233ade6af1dd5
  migrations:
    - version: 13
      versionKey: "0013"
      description: add order status index
      checksum: sha256:3f79bb7b435b05321651daefd374cdc681dc06faa65e374e38337b88ca046dea
      transactionMode: file
    - version: 14
      versionKey: "0014"
      description: backfill order status
      checksum: sha256:2c26b46b68ffc68ff99b453c1d30413413422d706483bfa0f98a5e886266e7ae
      transactionMode: file
  contractVersion: 1
  artifactDigest: sha256:d4735e3a265e16eee03f59718b9b5d03019c07d8b6c51f90da3a666eec13ab35
  verificationPolicyUID: 7c9e6679-7425-40de-944b-e07fc1f90ae7
  verificationPolicyDigest: sha256:084fed08b978af4d7d196a7446a86b58009e636b611db16211b65a9aadff29c5
  coordinationDigest: sha256:e7f6c011776e8db7cd330b54174fd76f7d0216b612387a5ffcfb81e6f0919683
  targetIdentityDigest: sha256:67586e98fad27da0b9968bc039a1ef34c939b9b8e523a8bef89d478608c5ecf6
  policyFingerprint: sha256:fcde2b2edba56bf408601fb721fe9b5c338d10ee429ea04fae5511b68fbf8fb9
  ptahVersion: v0.44.0
  executorImage: ghcr.io/stokaro/ptah@sha256:1b4f0e9851971998e732078544c96b36c3d01cedf7caa332359d6f1d83567014
  runnerImage: ghcr.io/stokaro/ptah-runner@sha256:60303ae22b998861bce3b28f33eec1be758a213c86c93c076dbe9f558c11c752
  runnerProtocolVersion: 1
  controllerImage: ghcr.io/stokaro/ptah-operator@sha256:fd61a03af4f77d870fc21e05e7e80678095c92d808cfb3b5c279ee04c74aca13
  controllerStateVersion: 2
```

### A fresh database, bootstrapped from a checkpoint

A migration file marked `checkpoint: true` carries the whole schema up to its
version. A database created after it starts there instead of replaying
everything before it, so the plan for an empty database names the checkpoint
and the versions after it, and nothing below it. `status.history` on the
resource reports those lower versions as applied and names the checkpoint that
covers them.

A checkpoint changes where a new database starts and nothing else. A database
already at version 10 or beyond when this checkpoint arrived ignores it and
goes on from whatever it has run. It does not undo statements a failed migration
committed, clear a dirty revision, or make a backfill safe to run twice; those
are answered by the revision table and by the recovery a person performs
against it, which [Operations](../../use/operations/) describes.

```yaml
apiVersion: operator.ptah.run/v1alpha1
kind: PtahMigrationPlan
metadata:
  name: ptah-mplan-ef2d127de37b942baad06145
  namespace: application
  ownerReferences:
    - apiVersion: operator.ptah.run/v1alpha1
      kind: PtahMigration
      name: orders
      uid: 8d3f6c2b-1a4e-4f90-b7c5-2e6a8d0b3f41
      controller: true
spec:
  migrationRef:
    name: orders
    uid: 8d3f6c2b-1a4e-4f90-b7c5-2e6a8d0b3f41
  fingerprint: sha256:ef2d127de37b942baad06145e54b0c619a1f22327b2ebbcfbec78f5564afe39d
  createdAt: "2026-09-20T08:40:12Z"
  # Nothing has run here yet.
  currentVersion: 0
  historyFingerprint: sha256:e7f6c011776e8db7cd330b54174fd76f7d0216b612387a5ffcfb81e6f0919683
  migrations:
    # The cumulative schema through version 10, and the plan runs it: a
    # checkpoint covers the versions below itself, not itself. Versions 1 to 9
    # are absent, because this file is what puts them in place.
    - version: 10
      versionKey: "0010"
      description: cumulative schema through version 10
      checksum: sha256:7902699be42c8a8e46fbbb4501726517e86b22c56a189f7625a6da49081b2451
      transactionMode: file
      checkpoint: true
    - version: 13
      versionKey: "0013"
      description: add order status index
      checksum: sha256:3f79bb7b435b05321651daefd374cdc681dc06faa65e374e38337b88ca046dea
      transactionMode: file
    - version: 14
      versionKey: "0014"
      description: backfill order status
      checksum: sha256:2c26b46b68ffc68ff99b453c1d30413413422d706483bfa0f98a5e886266e7ae
      transactionMode: file
  contractVersion: 1
  artifactDigest: sha256:d4735e3a265e16eee03f59718b9b5d03019c07d8b6c51f90da3a666eec13ab35
  verificationPolicyUID: 7c9e6679-7425-40de-944b-e07fc1f90ae7
  verificationPolicyDigest: sha256:084fed08b978af4d7d196a7446a86b58009e636b611db16211b65a9aadff29c5
  coordinationDigest: sha256:e7f6c011776e8db7cd330b54174fd76f7d0216b612387a5ffcfb81e6f0919683
  targetIdentityDigest: sha256:67586e98fad27da0b9968bc039a1ef34c939b9b8e523a8bef89d478608c5ecf6
  policyFingerprint: sha256:fcde2b2edba56bf408601fb721fe9b5c338d10ee429ea04fae5511b68fbf8fb9
  ptahVersion: v0.44.0
  executorImage: ghcr.io/stokaro/ptah@sha256:1b4f0e9851971998e732078544c96b36c3d01cedf7caa332359d6f1d83567014
  runnerImage: ghcr.io/stokaro/ptah-runner@sha256:60303ae22b998861bce3b28f33eec1be758a213c86c93c076dbe9f558c11c752
  runnerProtocolVersion: 1
  controllerImage: ghcr.io/stokaro/ptah-operator@sha256:fd61a03af4f77d870fc21e05e7e80678095c92d808cfb3b5c279ee04c74aca13
  controllerStateVersion: 2
```

### One version, on an engine with no DDL transaction

`transactionMode: none` is the artifact's own declaration for that file. It
says a failure partway through leaves what already ran in place, because the
engine will not roll DDL back. The operator records the version as uncertain
rather than claiming either outcome.

```yaml
apiVersion: operator.ptah.run/v1alpha1
kind: PtahMigrationPlan
metadata:
  name: ptah-mplan-6b51d431df5d7f141cbececc
  namespace: application
spec:
  migrationRef:
    name: orders
    uid: 8d3f6c2b-1a4e-4f90-b7c5-2e6a8d0b3f41
  fingerprint: sha256:6b51d431df5d7f141cbececcf79edf3dd861c3b4069f0b11661a3eefacbba918
  createdAt: "2026-09-20T10:03:51Z"
  currentVersion: 14
  historyFingerprint: sha256:9c56cc51b374c3ba189210d5b6d4bf57790d351c96c47c02190ecf1e430635ab
  migrations:
    - version: 15
      versionKey: "0015"
      description: widen order reference column
      checksum: sha256:4e07408562bedb8b60ce05c1decfe3ad16b72230967de01f640b7e4729b49fce
      transactionMode: none
  contractVersion: 1
  artifactDigest: sha256:d4735e3a265e16eee03f59718b9b5d03019c07d8b6c51f90da3a666eec13ab35
  verificationPolicyUID: 7c9e6679-7425-40de-944b-e07fc1f90ae7
  verificationPolicyDigest: sha256:084fed08b978af4d7d196a7446a86b58009e636b611db16211b65a9aadff29c5
  coordinationDigest: sha256:e7f6c011776e8db7cd330b54174fd76f7d0216b612387a5ffcfb81e6f0919683
  targetIdentityDigest: sha256:67586e98fad27da0b9968bc039a1ef34c939b9b8e523a8bef89d478608c5ecf6
  policyFingerprint: sha256:fcde2b2edba56bf408601fb721fe9b5c338d10ee429ea04fae5511b68fbf8fb9
  ptahVersion: v0.44.0
  executorImage: ghcr.io/stokaro/ptah@sha256:1b4f0e9851971998e732078544c96b36c3d01cedf7caa332359d6f1d83567014
  runnerImage: ghcr.io/stokaro/ptah-runner@sha256:60303ae22b998861bce3b28f33eec1be758a213c86c93c076dbe9f558c11c752
  runnerProtocolVersion: 1
  controllerImage: ghcr.io/stokaro/ptah-operator@sha256:fd61a03af4f77d870fc21e05e7e80678095c92d808cfb3b5c279ee04c74aca13
  controllerStateVersion: 2
```

### A version, then two repeatable migrations

An `R__<identity>.sql` file is a repeatable migration. Ptah runs it again
whenever its content differs from the content it last ran with, after the
versions of the same run, so the plan lists it under `repeatables`, after
`migrations`, in the order Ptah runs them. `checksum` is the content the plan
runs. `appliedChecksum` is the content it last ran with, and a file that never
ran has none. An approval of the plan approves both lists, and an edit to the
file after it retires the plan the way a new version does. A plan may carry
repeatable migrations alone, with no `migrations`.

```yaml
apiVersion: operator.ptah.run/v1alpha1
kind: PtahMigrationPlan
metadata:
  name: ptah-mplan-31d2a6e0c4b85f9e7a01d3c6
  namespace: application
spec:
  migrationRef:
    name: orders
    uid: 8d3f6c2b-1a4e-4f90-b7c5-2e6a8d0b3f41
  fingerprint: sha256:31d2a6e0c4b85f9e7a01d3c6b7e2f4a9d8c1b0e3f6a5d4c7b2e1f0a9d8c3b6e5
  createdAt: "2026-11-20T09:30:02Z"
  currentVersion: 15
  historyFingerprint: sha256:5c2f8e1a9d4b7c6e3f0a2d5b8c1e4f7a0d3b6c9e2f5a8d1b4c7e0f3a6d9b2c5e
  migrations:
    - version: 16
      versionKey: "0016"
      description: add item name column
      checksum: sha256:8f14e45fceea167a5a36dedd4bea2543d1d3b0e8b4e5f6a7c8d9e0f1a2b3c4d5
      transactionMode: file
  repeatables:
    # R__item_names.sql has never run on this database.
    - identity: item_names
      checksum: h1:1NfVTZugkzEdI/ikpPK6+pKCWh3zLAJgxxggyD8osHI=
    # R__order_totals.sql ran with other content, and runs again.
    - identity: order_totals
      checksum: h1:FU7p+6z+V3a0y+pZ6vfvyrDzbENut72b0BFOtjHZ/QE=
      appliedChecksum: h1:4a4Ki6w7/BQvGcK9m10gvDDPC6Oq3pbC6ozeIXyoLRo=
  contractVersion: 1
  artifactDigest: sha256:d4735e3a265e16eee03f59718b9b5d03019c07d8b6c51f90da3a666eec13ab35
  verificationPolicyUID: 7c9e6679-7425-40de-944b-e07fc1f90ae7
  verificationPolicyDigest: sha256:084fed08b978af4d7d196a7446a86b58009e636b611db16211b65a9aadff29c5
  coordinationDigest: sha256:e7f6c011776e8db7cd330b54174fd76f7d0216b612387a5ffcfb81e6f0919683
  targetIdentityDigest: sha256:67586e98fad27da0b9968bc039a1ef34c939b9b8e523a8bef89d478608c5ecf6
  policyFingerprint: sha256:fcde2b2edba56bf408601fb721fe9b5c338d10ee429ea04fae5511b68fbf8fb9
  ptahVersion: v0.44.0
  executorImage: ghcr.io/stokaro/ptah@sha256:1b4f0e9851971998e732078544c96b36c3d01cedf7caa332359d6f1d83567014
  runnerImage: ghcr.io/stokaro/ptah-runner@sha256:60303ae22b998861bce3b28f33eec1be758a213c86c93c076dbe9f558c11c752
  runnerProtocolVersion: 1
  controllerImage: ghcr.io/stokaro/ptah-operator@sha256:fd61a03af4f77d870fc21e05e7e80678095c92d808cfb3b5c279ee04c74aca13
  controllerStateVersion: 2
```

### A plan whose read found drift

A migration that declares `spec.policy.driftCheck` binds its shadow database by
`shadowIdentityDigest`, and the read that published the plan ran the drift
check for the reviewer against that shadow. Here it found one difference
between the database and the schema its twelve applied migrations produce.
The advice authorizes nothing and the fingerprint leaves it out: the Apply runs
the check again under the migration lock and stops with `SchemaDrifted` if the
difference is still there.

```yaml
apiVersion: operator.ptah.run/v1alpha1
kind: PtahMigrationPlan
metadata:
  name: ptah-mplan-7d1e9c4b2a5f8e3d6c0b9a14
  namespace: application
  ownerReferences:
    - apiVersion: operator.ptah.run/v1alpha1
      kind: PtahMigration
      name: orders
      uid: 8d3f6c2b-1a4e-4f90-b7c5-2e6a8d0b3f41
      controller: true
spec:
  migrationRef:
    name: orders
    uid: 8d3f6c2b-1a4e-4f90-b7c5-2e6a8d0b3f41
  fingerprint: sha256:7d1e9c4b2a5f8e3d6c0b9a1427e5f3c8d6b0a9e2f4c7d1b8a5e3f6c0d9b2a7e4
  createdAt: "2026-09-21T08:40:12Z"
  currentVersion: 12
  historyFingerprint: sha256:4a44dc15364204a80fe80e9039455cc1608281820fe2b24f1e5233ade6af1dd5
  migrations:
    - version: 13
      versionKey: "0013"
      description: add order status index
      checksum: sha256:3f79bb7b435b05321651daefd374cdc681dc06faa65e374e38337b88ca046dea
      transactionMode: file
  shadowIdentityDigest: sha256:9f2b6c4e1d8a7f3b5e0c2d9a6b4f8e1c3d7a5b9f0e2c4d6a8b1f3e5c7d9a0b2e
  driftAdvice:
    outcome: Drifted
    findings: 1
    replayed: 12
  contractVersion: 1
  artifactDigest: sha256:d4735e3a265e16eee03f59718b9b5d03019c07d8b6c51f90da3a666eec13ab35
  verificationPolicyUID: 7c9e6679-7425-40de-944b-e07fc1f90ae7
  verificationPolicyDigest: sha256:084fed08b978af4d7d196a7446a86b58009e636b611db16211b65a9aadff29c5
  coordinationDigest: sha256:e7f6c011776e8db7cd330b54174fd76f7d0216b612387a5ffcfb81e6f0919683
  targetIdentityDigest: sha256:67586e98fad27da0b9968bc039a1ef34c939b9b8e523a8bef89d478608c5ecf6
  policyFingerprint: sha256:fcde2b2edba56bf408601fb721fe9b5c338d10ee429ea04fae5511b68fbf8fb9
  ptahVersion: v0.44.0
  executorImage: ghcr.io/stokaro/ptah@sha256:1b4f0e9851971998e732078544c96b36c3d01cedf7caa332359d6f1d83567014
  runnerImage: ghcr.io/stokaro/ptah-runner@sha256:60303ae22b998861bce3b28f33eec1be758a213c86c93c076dbe9f558c11c752
  runnerProtocolVersion: 1
  controllerImage: ghcr.io/stokaro/ptah-operator@sha256:fd61a03af4f77d870fc21e05e7e80678095c92d808cfb3b5c279ee04c74aca13
  controllerStateVersion: 2
```

`kubectl ptah migration` and `kubectl ptah approve` print the advice in a
sentence. Another outcome reads `Clean`, or `NotChecked` with a `reason`. The
[migrations guide](../../use/migrations/#drift-advice) lists each reason.

## spec

| Field | Type | What it does |
| --- | --- | --- |
| `spec.artifactDigest` | `string` | This resource requires: contract version 1 binds artifactDigest and a verification policy; contract version 2 binds source. ArtifactDigest is the OCI migration artifact this plan reads its files from, pinned to content rather than to the tag it was resolved through. |
| `spec.contractVersion` | `integer`, required | This resource requires: contract version 1 binds artifactDigest and a verification policy; contract version 2 binds source. ContractVersion versions plan publication separately from the Kubernetes API version. Version 1 is a plan computed from an OCI artifact, and binds artifactDigest and the verification policy. Version 2 is a plan computed from a ConfigMap, a Git commit, an HTTPS download or an S3 object, and binds source instead. A manager that knows only version 1 refuses a version 2 plan. |
| `spec.controllerImage` | `string`, required | ControllerImage is the digest-pinned manager that published this plan. It is a record, not a binding: the fingerprint leaves it out, and a later manager may apply the plan. |
| `spec.controllerRevision` | `string`, required | ControllerRevision is that manager's revision, recorded the same way. |
| `spec.controllerStateVersion` | `integer`, required | ControllerStateVersion is the state semantics that manager writes. |
| `spec.coordinationDigest` | `string`, required | CoordinationDigest is the database realm this plan takes its turn in. |
| `spec.createdAt` | `string`, required | CreatedAt is when the controller published this plan. |
| `spec.currentVersion` | `integer`, required | CurrentVersion is the version the history stood at when the plan was made, published so an operator can read the plan's premise. |
| `spec.driftAdvice` | `object` | This resource requires: where `driftAdvice` is set, driftAdvice needs the shadowIdentityDigest of the shadow database the check replayed into. DriftAdvice is what the drift check found when the history read that published this plan ran it for the reviewer, against the shadow ShadowIdentityDigest names, or why that read reports no finding. It describes that read and nothing later: the schema can change after it. It is advice. It authorizes nothing and an approval does not depend on it; the Apply runs its own check under the migration lock. The fingerprint leaves it out. Absent on a plan whose migration declares no drift check, and on a plan a release without the field published. |
| `spec.driftAdvice.checkReason` | `string` | CheckReason is Ptah's reason code beside CheckStage, in snake case, such as "not_clean". Ptah treats its reasons as an open set. |
| `spec.driftAdvice.checkStage` | `string` | CheckStage is the stage at which Ptah could not decide the check, in kebab case, such as "claim" or "schema-match". It is set exactly when Reason is ShadowDatabaseUnavailable or DriftCheckUnsupported. Ptah treats its stages as an open set. |
| `spec.driftAdvice.findings` | `integer` | Findings counts the differences a Drifted check found, or the objects a check Ptah could not decide could not compare. |
| `spec.driftAdvice.outcome` | `string`, required, one of `Clean`, `Drifted`, `NotChecked` | Outcome is what the check concluded. |
| `spec.driftAdvice.reason` | `string`, one of `NotRequested`, `TimedOut`, `CheckFailed`, `HistoryMoved`, `ShadowDatabaseUnavailable`, `DriftCheckUnsupported` | Reason says why the read reports no finding. It is set exactly when Outcome is NotChecked. |
| `spec.driftAdvice.replayed` | `integer` | Replayed counts the applied migrations the check replayed into the shadow. |
| `spec.driftAdvice.replayedRepeatables` | `integer` | ReplayedRepeatables counts the applied repeatable migrations the check replayed after the versions. |
| `spec.driftAdvice.unmatchedExclude` | `[]string` | UnmatchedExclude names the policy.driftCheck.exclude selectors that matched no object in the check, in the order Ptah listed them; Ptah splits a comma-separated value into its parts and lists each part. A selector that matches nothing leaves nothing out of the comparison. A selector the spec no longer holds is left out. At most 128 selectors. Absent when every selector matched something. |
| `spec.executionBindingID` | `string`, required | ExecutionBindingID is the execution epoch the plan was computed under. It changes whenever a component that decides what the run means changes -- the controller-state version, the Ptah version, the executor image or the runner protocol -- even when a rollout returns to byte-identical versions. A manager upgrade that changes none of them keeps it. |
| `spec.executorImage` | `string`, required | ExecutorImage is the digest-pinned image that ran Ptah. |
| `spec.fingerprint` | `string`, required | Fingerprint binds this plan to everything that decided it. An approval names it, and a changed input produces a different plan rather than a changed one. |
| `spec.historyFingerprint` | `string`, required | HistoryFingerprint is the history this plan was computed against. A history that changed between planning and execution invalidates the plan rather than being applied to. |
| `spec.migrationRef` | `object`, required | MigrationRef is the PtahMigration this plan was computed for. |
| `spec.migrationRef.name` | `string`, required | Name of the referenced object in the same namespace. |
| `spec.migrationRef.uid` | `string`, required | UID the object had when the reference was written. An object deleted and recreated under the same name is a different object, and this says so. |
| `spec.migrations` | `[]object` | This resource requires: a plan carries at least one migration or repeatable migration. Migrations is the exact sequence, in execution order, and the order is the content: a plan that applies the same migrations in another order is a different plan. So the list is atomic rather than a map keyed by version -- a map declares the order insignificant, and it would also require the version to be unique, which is the thing VersionKey exists to say it is not. It is absent from a plan of repeatable migrations alone. |
| `spec.migrations[].checkpoint` | `boolean` | Checkpoint marks a migration whose up body is the cumulative schema at its version. |
| `spec.migrations[].checksum` | `string`, required | Checksum is what the file hashes to under the rule that decides what a revision row records. It is what makes a plan refuse an artifact whose bytes changed after the plan was published. |
| `spec.migrations[].description` | `string` | Description is the migration's own description, as the artifact spells it. |
| `spec.migrations[].transactionMode` | `string`, one of `file`, `none` | TransactionMode is the file's declared mode, resolved for this dialect: "file", "none", or empty where the file declares none and the engine's own mode decides. A run that stops halfway is read differently depending on it, so the plan records what was true when it was made. |
| `spec.migrations[].version` | `integer`, required | Version is the migration's numeric version. |
| `spec.migrations[].versionKey` | `string` | VersionKey is the exact revision identity. A version does not identify a row on its own: an Atlas repeatable migration carries an opaque token rather than a decimal spelling. |
| `spec.policyFingerprint` | `string`, required | PolicyFingerprint is the spec.policy the plan was computed under, so an edited policy retires a plan waiting for a person. |
| `spec.ptahVersion` | `string`, required | PtahVersion is the Ptah build that computed the sequence. |
| `spec.repeatables` | `[]object` | This resource requires: a plan carries at least one migration or repeatable migration. Repeatables are the repeatable migrations the run executes after every migration above has applied, in the order Ptah runs them: the byte order of their identities. The order is the content, as it is for Migrations, so the list is atomic. It is absent when no repeatable migration is new or changed. |
| `spec.repeatables[].appliedChecksum` | `string` | AppliedChecksum is the digest of the content that last applied. It is absent for a repeatable migration the database has never run, and present for one whose file changed since. The fingerprint binds it and the approver reads it, but no run checks it: Ptah compares only the identity and Checksum with what it selects. |
| `spec.repeatables[].checksum` | `string`, required | Checksum is the h1 digest of the content the run executes, the value ptah.sum records for the file. Ptah runs nothing when the file it selects under the migration lock hashes to anything else. |
| `spec.repeatables[].identity` | `string`, required | Identity names the repeatable migration: the part of its file name between R__ and .sql. The database records it under this name, so a renamed file is a different repeatable migration. |
| `spec.runnerImage` | `string`, required | RunnerImage is the digest-pinned runner image of the manager that published this plan, recorded and not bound. |
| `spec.runnerProtocolVersion` | `integer`, required | RunnerProtocolVersion is the runner protocol the plan binds: what the runner enforces inside the Pod and the result frame it returns. |
| `spec.shadowIdentityDigest` | `string` | This resource requires: where `driftAdvice` is set, driftAdvice needs the shadowIdentityDigest of the shadow database the check replayed into. ShadowIdentityDigest identifies the shadow database the drift check replays into, when the policy asks for one. The Apply refuses to run against another. |
| `spec.source` | `object` | This resource requires: contract version 1 binds artifactDigest and a verification policy; contract version 2 binds source. Source is the ConfigMap, Git, HTTPS or S3 source this plan reads its files from: its revision and the content digest of the selected files. |
| `spec.source.contentDigest` | `string`, required | ContentDigest is the content digest of the files the plan was computed from. |
| `spec.source.kind` | `string`, required, one of `ConfigMap`, `Git`, `HTTPS`, `S3` | Kind of source the plan was computed from. |
| `spec.source.policy` | `object` | Policy is the source policy the source was checked against, when the resource names one. |
| `spec.source.policy.digest` | `string`, required | Digest is "sha256:" and the SHA-256 of the policy document. |
| `spec.source.policy.uid` | `string`, required | UID of the policy ConfigMap. Another ConfigMap under the same name is another policy. |
| `spec.source.revision` | `string`, required | Revision is the source object the files were read from. For a ConfigMap it is the ConfigMap's UID: an edit to a key the source does not select keeps the plan, while another ConfigMap, or the same name deleted and created again, retires it even when the files match. For Git it is "sha256:" and the SHA-256 of the repository URL and the selected path, joined by a newline: another repository or another path retires the plan even when the files match, while a commit that leaves the selected files as they were keeps it, as an edit to an unselected key keeps a ConfigMap's. For HTTPS it is "sha256:" and the SHA-256 of the URL and the selected path, joined by a newline, and never the download digest: an archive published again as other bytes keeps the plan once the spec names its digest, if the selected files did not change. For S3 it is "sha256:" and the SHA-256 of the endpoint's authority, the bucket, the key and the selected path, joined by newlines, and never the object digest, the version or the region. |
| `spec.targetIdentityDigest` | `string`, required | TargetIdentityDigest identifies the database it was computed against without carrying anything that could reach it. |
| `spec.verificationPolicyDigest` | `string` | This resource requires: contract version 1 binds artifactDigest and a verification policy; contract version 2 binds source. VerificationPolicyDigest is that policy's content at the time. |
| `spec.verificationPolicyUID` | `string` | This resource requires: contract version 1 binds artifactDigest and a verification policy; contract version 2 binds source. VerificationPolicyUID is the policy object that accepted the artifact. |

## status

| Field | Type | What it does |
| --- | --- | --- |
| `status.conditions` | `[]object` | Conditions is empty. The operator publishes no Condition on a migration plan: a plan is an immutable artifact, and whether it is still the one to apply is a fact about the PtahMigration, which reports it there. The field stays so a later Condition about the plan itself has somewhere to go. |
| `status.conditions[].lastTransitionTime` | `string`, required | lastTransitionTime is the last time the condition transitioned from one status to another. This should be when the underlying condition changed. If that is not known, then using the time when the API field changed is acceptable. |
| `status.conditions[].message` | `string`, required | message is a human readable message indicating details about the transition. This may be an empty string. |
| `status.conditions[].observedGeneration` | `integer` | observedGeneration represents the .metadata.generation that the condition was set based upon. For instance, if .metadata.generation is currently 12, but the .status.conditions[x].observedGeneration is 9, the condition is out of date with respect to the current state of the instance. |
| `status.conditions[].reason` | `string`, required | reason contains a programmatic identifier indicating the reason for the condition's last transition. Producers of specific condition types may define expected values and meanings for this field, and whether the values are considered a guaranteed API. The value should be a CamelCase string. This field may not be empty. |
| `status.conditions[].status` | `string`, required, one of `True`, `False`, `Unknown` | status of the condition, one of True, False, Unknown. |
| `status.conditions[].type` | `string`, required | type of condition in CamelCase or in foo.example.com/CamelCase. |
| `status.observedGeneration` | `integer` | ObservedGeneration is the plan generation this status was written for. |

