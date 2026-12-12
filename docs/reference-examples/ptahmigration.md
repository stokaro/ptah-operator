## Examples

A `PtahMigration` runs an ordered sequence and records what it ran. Where a
`PtahSchema` compares a declaration against the database, this one asks the
database which versions it already has and applies the rest in order.

### The smallest resource that runs

An artifact holding the sequence, the policy it must satisfy, and the database
to run it against. `spec.policy.apply` defaults to `OnApproval`: the resource
reads the history, plans the versions that are missing, and waits.

`engine` names the database family: `PostgreSQL`, which may also be spelled
`postgres`, `postgresql` or `pgx`, or `MySQL`, which may also be spelled
`mysql` or `mariadb`, in any letter case. Every spelling runs as its family,
and the history read is held to that family's URLs.

```yaml
apiVersion: operator.ptah.run/v1alpha1
kind: PtahMigration
metadata:
  name: orders
  namespace: application
spec:
  target:
    engine: PostgreSQL
    coordinationKey: production/application-primary
    urlFrom:
      name: application-database
      key: url
  artifact:
    ociRef: oci://ghcr.io/example/orders-migrations:1.4.0
    verificationPolicyFrom:
      name: ptah-migration-verification-policy
      key: policy.yaml
```

### From a ConfigMap, with no registry

The migration directory is a set of keys in a ConfigMap in the same
namespace. A key cannot hold "/", so `items` names the file each key becomes,
and a key the list leaves out is not part of the sequence. The manager copies
the selected files into an immutable snapshot that the history read and the
Apply both check against its content digest; there is no verification policy.
Whoever may write the ConfigMap may change what runs, so grant it as you grant
this resource.

```yaml
apiVersion: operator.ptah.run/v1alpha1
kind: PtahMigration
metadata:
  name: inventory
  namespace: application
spec:
  target:
    engine: PostgreSQL
    coordinationKey: production/inventory-primary
    urlFrom:
      name: inventory-database
      key: url
  artifact:
    configMap:
      name: inventory-migrations
      items:
        - key: 0000000001-up
          path: 0000000001_create_items.up.sql
        - key: 0000000001-down
          path: 0000000001_create_items.down.sql
        - key: 0000000002-up
          path: 0000000002_add_item_sku.up.sql
        - key: 0000000002-down
          path: 0000000002_add_item_sku.down.sql
```

### From a tag of a Git repository, over SSH

The migration directory is a directory of a Git repository at the commit a
tag names. The fetch never trusts a host key on first use, so an `ssh://`
repository names its known hosts. The Secret `inventory-deploy-key` holds
`sshPrivateKey`, `host: git.example.com` and `knownHostsSHA256`, the digest
of the known-hosts file the key may be used with.

```yaml
apiVersion: operator.ptah.run/v1alpha1
kind: PtahMigration
metadata:
  name: inventory
  namespace: application
spec:
  target:
    engine: PostgreSQL
    coordinationKey: production/inventory-primary
    urlFrom:
      name: inventory-database
      key: url
  artifact:
    git:
      url: ssh://git@git.example.com/acme/inventory.git
      ref:
        tag: v1.4.0
      path: db/migrations
      authFrom:
        name: inventory-deploy-key
      transport:
        knownHostsFrom:
          name: git-example-known-hosts
          key: known_hosts
```

### From an archive served over HTTPS

The migration directory is a directory inside a `tar.gz` archive an artifact
server serves, pinned by the SHA-256 of the archive's exact bytes. Every
operation downloads the archive again, holds it to that digest before reading
any entry, and refuses selected files other than the ones Resolve recorded. A
build that publishes the archive can print the digest with `shasum -a 256`
and write it into the manifest.

The Secret `orders-artifacts` holds `token`, sent as a Bearer token, and
`host: artifacts.example.com`. The team's source policy allows only that
host for an HTTPS source.

```yaml
apiVersion: operator.ptah.run/v1alpha1
kind: PtahMigration
metadata:
  name: orders
  namespace: application
spec:
  target:
    engine: PostgreSQL
    coordinationKey: production/orders-primary
    urlFrom:
      name: orders-database
      key: url
  artifact:
    https:
      url: https://artifacts.example.com/orders/orders-1.4.0.tar.gz
      digest: sha256:9b71d224bd62f3785d96d46ad3ea3d73319bfbc2890caadae2dff72519673ca7
      format: TarGzip
      path: orders-1.4.0/db/migrations
      authFrom:
        name: orders-artifacts
    sourcePolicyFrom:
      name: team-source-policy
      key: policy.yaml
```

### From one version of an archive in an S3 bucket

The migration directory is a directory inside a `tar.gz` object in a
versioned bucket, pinned by the SHA-256 of the object's bytes and by the
version that holds them. Every operation reads that version, holds it to the
digest before reading any entry, and refuses selected files other than the
ones Resolve recorded, so a later upload under the same key changes nothing
until the manifest names it. Without `versionId`, Resolve records the
version the bucket served and every later operation reads that one.

The Secret `orders-objects` holds `accessKeyID`, `secretAccessKey` and
`host: objects.example.com`. The team's source policy allows only the bucket
`objects.example.com/orders-releases` for an S3 source.

```yaml
apiVersion: operator.ptah.run/v1alpha1
kind: PtahMigration
metadata:
  name: orders
  namespace: application
spec:
  target:
    engine: PostgreSQL
    coordinationKey: production/orders-primary
    urlFrom:
      name: orders-database
      key: url
  artifact:
    s3:
      endpoint: https://objects.example.com
      region: eu-central-1
      bucket: orders-releases
      key: orders/1.4.0/orders-1.4.0.tar.gz
      versionId: 3HL4kqtJlcpXroDTDmJ+rmSpXd3dIbrHY
      digest: sha256:9b71d224bd62f3785d96d46ad3ea3d73319bfbc2890caadae2dff72519673ca7
      format: TarGzip
      path: orders-1.4.0/db/migrations
      authFrom:
        name: orders-objects
    sourcePolicyFrom:
      name: team-source-policy
      key: policy.yaml
```

### Beside a PtahSchema, over one database

Both resources live in one namespace, name the same `coordinationKey` and set
`sharedRealm`, so they take turns under one lease rather than running at once.
The operator checks that a person decided to share; it cannot check that the
areas they write to are really disjoint.

```yaml
apiVersion: operator.ptah.run/v1alpha1
kind: PtahMigration
metadata:
  name: orders
  namespace: application
spec:
  target:
    engine: PostgreSQL
    coordinationKey: production/application-primary
    sharedRealm: true
    urlFrom:
      name: application-database
      key: url
  artifact:
    ociRef: oci://ghcr.io/example/orders-migrations@sha256:2c26b46b68ffc68ff99b453c1d30413413422d706483bfa0f98a5e886266e7ae
    verificationPolicyFrom:
      name: ptah-migration-verification-policy
      key: policy.yaml
  policy:
    # A migration artifact carries arbitrary SQL, and no analyzer calls
    # arbitrary SQL safe, so the conservative setting is also the default.
    apply: OnApproval
    # The wait for the database's own migration lock. This is not the
    # Kubernetes Lease: two controllers that never run at the same time still
    # need the database to serialize them.
    lockTimeout: 5m
  interval: 10m
  execution:
    activeDeadlineSeconds: 900
    serviceAccountName: ptah-execution
```

### An engine that will not run DDL inside a transaction

MySQL commits implicitly on DDL, so a file that fails halfway leaves what ran
in place. `transactionMode: none` says that plainly instead of promising a
rollback the engine will not perform.

There is no setting that makes such a failure recover on its own. The operator
records what it cannot account for in `status.unresolvedRun` and stops, and a
person decides what the interrupted file did before anything runs against that
database again, then says so with a `PtahMigrationRunAcknowledgment`;
[Operations](../../use/operations/) has the procedure. A checkpoint
is not that answer either -- it decides where a new database starts, not what
an interrupted one has run.

```yaml
apiVersion: operator.ptah.run/v1alpha1
kind: PtahMigration
metadata:
  name: orders
  namespace: application
spec:
  target:
    engine: MySQL
    coordinationKey: production/orders-primary
    urlFrom:
      name: orders-database
      key: url
  artifact:
    ociRef: oci://ghcr.io/example/orders-migrations:1.4.0
    verificationPolicyFrom:
      name: ptah-migration-verification-policy
      key: policy.yaml
  policy:
    apply: OnApproval
    transactionMode: none
  suspend: false
```

### Checked against its own history before each run

Checksums prove the files are the ones the database ran, and say nothing about
a column added by hand. `policy.driftCheck` has every Apply ask Ptah first:
under the migration lock, before any pending migration, Ptah replays the
applied ones into the shadow database and compares the result with the target.
A target that differs stops the run with reason `SchemaDrifted`, and nothing
pending runs.

The shadow is a database of its own that Ptah empties after each check, and
must be empty before one: never the target, and never a shadow another
resource checks with. Its URL is read in the Job's Pod alone, as the target's
is, from a Secret key other than `target.urlFrom`.

The comparison covers the whole schema the target's URL reaches. Here the same
database also holds the tables a `PtahSchema` manages under `reporting` and a
queue table another tool creates, which no migration declares: `exclude` leaves
them out of both sides, as `ptah schema diff --exclude` selects them. The URL
sets no `search_path`, so Ptah reads every schema and a selector starts with
the schema's name.

```yaml
apiVersion: operator.ptah.run/v1alpha1
kind: PtahMigration
metadata:
  name: orders
  namespace: application
spec:
  target:
    engine: PostgreSQL
    coordinationKey: production/application-primary
    urlFrom:
      name: application-database
      key: url
  artifact:
    ociRef: oci://ghcr.io/example/orders-migrations:1.4.0
    verificationPolicyFrom:
      name: ptah-migration-verification-policy
      key: policy.yaml
  policy:
    driftCheck:
      shadow:
        urlFrom:
          name: orders-shadow-database
          key: url
      exclude:
        - reporting.*
        - public.job_queue
```

### The URLs from a secret store, through SecretProviderClasses

The target's URL and the drift check's shadow URL come from a store the
Secrets Store CSI driver has a provider for, such as Vault. Each names a
`SecretProviderClass` in the same namespace and the object it writes the URL
as, and the History and Apply Pods mount both as their URL volumes. The shadow
has a class of its own: the driver writes every object a class lists into
every volume that mounts it, so a class that listed both URLs would put both
files in each of those volumes.

As for a `PtahSchema`, `execution.serviceAccountName` names the account the
store's role is bound to, and not `default`;
[Credentials from a SecretProviderClass](../credentials-and-admission/#secret-provider-class)
says what the role and the class have to hold.

```yaml
apiVersion: operator.ptah.run/v1alpha1
kind: PtahMigration
metadata:
  name: orders
  namespace: application
spec:
  target:
    engine: PostgreSQL
    coordinationKey: production/orders-primary
    urlFromSecretProviderClass:
      name: orders-database
      objectName: url
  artifact:
    ociRef: oci://ghcr.io/example/orders-migrations:1.4.0
    verificationPolicyFrom:
      name: ptah-migration-verification-policy
      key: policy.yaml
  policy:
    driftCheck:
      shadow:
        urlFromSecretProviderClass:
          name: orders-shadow-database
          objectName: url
  execution:
    serviceAccountName: orders-operations
```

### A database another namespace manages too

A key reaches no further than its namespace, so a database that resources in
two namespaces manage is named by a [PtahRealm](../ptahrealm/) an
administrator created instead. `realmRef` replaces `coordinationKey`; a target
names one or the other. The realm has to list this resource's namespace, or the
resource is refused with reason `RealmNotAuthorized` and runs nothing, and a
realm that allows sharing still needs `sharedRealm` from every claimant.

```yaml
apiVersion: operator.ptah.run/v1alpha1
kind: PtahMigration
metadata:
  name: reporting-views
  namespace: reporting
spec:
  target:
    engine: PostgreSQL
    realmRef:
      name: production-application-primary
    sharedRealm: true
    urlFrom:
      name: application-database-reporting
      key: url
  artifact:
    ociRef: oci://ghcr.io/example/reporting-migrations:2.0.1
    verificationPolicyFrom:
      name: ptah-migration-verification-policy
      key: policy.yaml
```

### In a namespace with a service mesh or a policy engine

A migration's Pods are held to their Job template the way a schema's are, and
`podMetadata` is the same declaration: the annotation that opts the Pods out
of sidecar injection, and the label a policy engine requires. A Pod refused
anyway is reported as `Progressing=False` with reason `PodAdmissionRefused`.
[Execution](../execution/#meshes-and-policy-engines) has the contract.

```yaml
apiVersion: operator.ptah.run/v1alpha1
kind: PtahMigration
metadata:
  name: orders
  namespace: application
spec:
  target:
    engine: PostgreSQL
    coordinationKey: production/application-primary
    urlFrom:
      name: application-database
      key: url
  artifact:
    ociRef: oci://ghcr.io/example/orders-migrations:1.4.0
    verificationPolicyFrom:
      name: ptah-migration-verification-policy
      key: policy.yaml
  execution:
    podMetadata:
      labels:
        acme.example/team: platform
      annotations:
        sidecar.istio.io/inject: "false"
```
