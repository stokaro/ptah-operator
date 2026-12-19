## Examples

These examples cover approved changes, unattended operation, shared databases,
and workload admission. Every field not named here takes the default the table
below records.

### The smallest resource that runs

A target, a desired-state artifact, and the policy the artifact must satisfy.
Nothing applies by itself: `spec.policy.apply` defaults to `OnApproval`, so
this resource plans, reports the drift it found, and waits for a
`PtahSchemaApproval` naming that plan.

`engine` names the database family: `PostgreSQL`, which may also be spelled
`postgres`, `postgresql` or `pgx`, or `MySQL`, which may also be spelled
`mysql` or `mariadb`, in any letter case. Every spelling runs as its family,
and `status.target.engine` reports the family as `PostgreSQL` or `MySQL`.

```yaml
apiVersion: operator.ptah.run/v1alpha1
kind: PtahSchema
metadata:
  name: application
  namespace: application
spec:
  target:
    engine: PostgreSQL
    # Every resource in this namespace that can write to this physical
    # database must use this exact key, whatever DNS alias, proxy or credential
    # it reaches it through. The key reaches no further than the namespace.
    coordinationKey: production/application-primary
    urlFrom:
      name: application-database
      key: url
  desired:
    ociRef: oci://ghcr.io/example/application-schema:1.4.0
    verificationPolicyFrom:
      name: ptah-verification-policy
      key: policy.yaml
```

### From a ConfigMap, with no registry

The desired schema is one file in a ConfigMap in the same namespace, and its
extension tells Ptah the format. There is no registry and no verification
policy: the manager copies the selected file into an immutable snapshot, and
every operation reads that snapshot after checking it against its content
digest. An edit to the selected key is read at once and plans again; an edit
to another key of the ConfigMap changes nothing. Whoever may write the
ConfigMap may change the desired state, so grant it as you grant this
resource.

```yaml
apiVersion: operator.ptah.run/v1alpha1
kind: PtahSchema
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
  desired:
    configMap:
      name: inventory-schema
      items:
        - key: schema.sql
          path: schema.sql
```

### From a branch of a Git repository

The desired schema is one file of a Git repository, read at the commit
`main` points at and again at every interval. A Resolve Job fetches it
through Ptah and records the commit and the content digest of the file; every
later operation fetches that commit again and refuses any other content. A
commit that leaves the file as it was keeps the plan. There is no
verification policy.

The credential Secret `inventory-git` holds `password` (a token here) and
`host: git.example.com`, the only host the fetch sends it to, and
`caSHA256`, the digest of the CA bundle it may be sent under. The manager
never reads the Secret or the repository.

The team's source policy `team-source-policy`, an immutable ConfigMap, allows
only `git.example.com` and at most 1 MiB of selected files; another host is
refused before a Job is made, and a plan binds the policy, so replacing it
retires the plan.

```yaml
apiVersion: operator.ptah.run/v1alpha1
kind: PtahSchema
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
  desired:
    git:
      url: https://git.example.com/acme/inventory.git
      ref:
        branch: main
      path: db/schema.sql
      authFrom:
        name: inventory-git
      transport:
        caFrom:
          name: git-example-ca
          key: ca.pem
    sourcePolicyFrom:
      name: team-source-policy
      key: policy.yaml
  interval: 5m
```

### From a file served over HTTPS

The desired schema is one file an artifact server serves, pinned by the
SHA-256 of its exact bytes. With `format: File` the download is the schema
itself, and `path` is the name it is given: its extension tells Ptah the
schema's format. A Resolve Job downloads it through Ptah, refuses other bytes,
and records the content digest of the file; every later operation downloads it
again and is held to both digests. Nothing is stored in the cluster.

The credential Secret `inventory-artifacts` holds `username` and `password`
for Basic authentication (or `token` for Bearer), `host:
artifacts.example.com`, the only host the fetch sends it to, and `caSHA256`,
the digest of the CA bundle it may be sent under. The manager never reads the
Secret or the download. Publishing the next version means writing its digest
here; a URL that serves other bytes fails the next operation and keeps what
was applied.

```yaml
apiVersion: operator.ptah.run/v1alpha1
kind: PtahSchema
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
  desired:
    https:
      url: https://artifacts.example.com/inventory/1.4.0/schema.hcl
      digest: sha256:5f3c8b2e1d0a9f8e7d6c5b4a39281706f5e4d3c2b1a09f8e7d6c5b4a39281706
      format: File
      path: schema.hcl
      authFrom:
        name: inventory-artifacts
      transport:
        caFrom:
          name: artifacts-ca
          key: ca.pem
  interval: 30m
```

### From a file in an S3 bucket

The desired schema is one object in an S3-compatible bucket, pinned by the
SHA-256 of the exact bytes GetObject returns: the number `sha256sum` prints
for the file that was uploaded, not the ETag or a checksum the bucket stores.
With `format: File` the object is the schema itself, and `path` is the name it
is given. A Resolve Job reads the object, refuses other bytes, and records the
content digest of the file and the version the bucket served; every later
operation reads that version again and is held to both digests. The request
is path-style, `https://objects.example.com:9000/inventory-schemas/<key>`.

The credential Secret `inventory-objects` holds `accessKeyID` and
`secretAccessKey` (and `sessionToken` for a temporary key),
`host: objects.example.com:9000`, the only endpoint the fetch signs for,
`bucket: inventory-schemas`, the only bucket, and `caSHA256`, the digest of
the CA bundle it may be sent under. The manager never reads the Secret or the
object. An unsigned request, for a public bucket, leaves `authFrom` out.

```yaml
apiVersion: operator.ptah.run/v1alpha1
kind: PtahSchema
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
  desired:
    s3:
      endpoint: https://objects.example.com:9000
      region: us-east-1
      bucket: inventory-schemas
      key: inventory/1.4.0/schema.hcl
      digest: sha256:5f3c8b2e1d0a9f8e7d6c5b4a39281706f5e4d3c2b1a09f8e7d6c5b4a39281706
      format: File
      path: schema.hcl
      authFrom:
        name: inventory-objects
      transport:
        caFrom:
          name: objects-ca
          key: ca.pem
  interval: 30m
```

### The URL from a secret store, through a SecretProviderClass

The URL comes from a store the Secrets Store CSI driver has a provider for,
such as Vault, and no Kubernetes Secret holds it. `urlFromSecretProviderClass`
names a `SecretProviderClass` in the same namespace and the object it writes
the URL as. Each operation Pod mounts the class as its database URL volume, and
the driver reads the store when the Pod starts, with the Pod's ServiceAccount
token. The manager reads neither the class nor the store, and the class is
yours to create.

The store trusts the account the operation Pods run as, so
`execution.serviceAccountName` names one, and not `default`. Bind the store's
role to that account and to an audience that no token in the Pod carries:
[Credentials from a SecretProviderClass](../credentials-and-admission/#secret-provider-class)
says why, and what the class has to hold.

```yaml
apiVersion: operator.ptah.run/v1alpha1
kind: PtahSchema
metadata:
  name: orders
  namespace: application
spec:
  target:
    engine: PostgreSQL
    coordinationKey: production/orders-primary
    urlFromSecretProviderClass:
      name: orders-database
      # The objectName the class gives the URL, or its objectAlias.
      objectName: url
  desired:
    ociRef: oci://ghcr.io/example/orders-schema:1.4.0
    verificationPolicyFrom:
      name: ptah-verification-policy
      key: policy.yaml
  execution:
    # The account the store's role is bound to. Only the operation Pods run as it.
    serviceAccountName: orders-operations
```

### An approved change on MySQL

Publish the desired schema with `ptah schema push --dialect mysql` and use
the resulting artifact digest. The Secret must name the MySQL database; the
operator account needs the [database-scoped privileges](../../support/databases/#mysql-authority)
for the objects the schema manages. The plan review and `PtahSchemaApproval`
flow are the same as for PostgreSQL.

MySQL DDL can commit before a later statement fails. An approved plan can
therefore leave partial effects; inspect the recorded outcome and the actual
database before authorizing recovery. Approval does not make DDL atomic.

```yaml
apiVersion: operator.ptah.run/v1alpha1
kind: PtahSchema
metadata:
  name: application-mysql
  namespace: application
spec:
  target:
    engine: MySQL
    coordinationKey: production/application-mysql-primary
    urlFrom:
      name: application-mysql-database
      key: url
  desired:
    ociRef: oci://ghcr.io/example/application-schema-mysql@sha256:3f79bb7b435b05321651daefd374cdc681dc06faa65e374e38337b88ca046dea
    verificationPolicyFrom:
      name: ptah-verification-policy
      key: policy.yaml
  policy:
    apply: OnApproval
    allowDestructive: false
```

### Unattended, where nobody is waiting to approve

`apply: Always` skips the approval and applies what it planned. It stays safe
to leave running because the fences below it hold: a destructive change is
refused rather than applied, a table named in `protectedTables` is refused even
when it is not, and a plan that changes privileges -- a grant, a role, an owner,
a row-security policy, a `SECURITY DEFINER` function -- waits for an approval
the way it would under `OnApproval`.

Suitable for a development or staging database. On a production database it
means an artifact push is a schema change with no person between the two.

```yaml
apiVersion: operator.ptah.run/v1alpha1
kind: PtahSchema
metadata:
  name: application
  namespace: staging
spec:
  target:
    engine: PostgreSQL
    coordinationKey: staging/application-primary
    urlFrom:
      name: application-database
      key: url
  desired:
    ociRef: oci://ghcr.io/example/application-schema:main
    verificationPolicyFrom:
      name: ptah-verification-policy
      key: policy.yaml
  interval: 2m
  policy:
    apply: Always
    # A plan that drops or rewrites anything is refused, not applied.
    allowDestructive: false
    # Report drift only where it destroys something, so an unattended resource
    # is not noisy about additions it is about to make anyway.
    driftSeverity: destructive
    # Tables the declaration does not own. Anything else changes them.
    exclude:
      - schema_migrations
```

With nobody waiting, a refusal is seen only if something reports it. A refused
plan leaves the resource `Blocked`, and `status.blockedSince` records when it
stopped. The read every `interval` repeats leaves the date alone, so
[the chart's `blockedAfterSeconds` rule](../../use/operations/#blocked-resources)
can page once the block has lasted too long. A destructive plan the policy
disallows, a protected table and a refused artifact also set the `Blocked`
condition, with the refusal's reason, and that read leaves it alone as well:
it turns false only when a later answer ends the refusal.

### A database more than one resource manages

`sharedRealm` is the declaration that taking turns is intended. Every claimant
of the same `coordinationKey` in this namespace has to set it: with one left
`false`, all of them are refused rather than allowed to undo each other's work.
When the other claimant lives in another namespace, the database is named by a
[PtahRealm](../ptahrealm/) instead, and the realm has to allow the sharing too.

`protectedTables` is a fence with no override. A plan that would touch one of
these leaves the resource `Blocked` with reason `ProtectedTable`, and no
approval and no policy lifts it.

```yaml
apiVersion: operator.ptah.run/v1alpha1
kind: PtahSchema
metadata:
  name: application
  namespace: application
spec:
  target:
    engine: PostgreSQL
    coordinationKey: production/application-primary
    # The PtahMigration over the same database says this too.
    sharedRealm: true
    urlFrom:
      name: application-database
      key: url
  desired:
    # A digest pins the artifact for good; a tag is resolved to one per cycle.
    ociRef: oci://ghcr.io/example/application-schema@sha256:3f79bb7b435b05321651daefd374cdc681dc06faa65e374e38337b88ca046dea
    verificationPolicyFrom:
      name: ptah-verification-policy
      key: policy.yaml
  policy:
    apply: OnApproval
    allowDestructive: false
    protectedTables:
      - billing_ledger
      - audit_log
  interval: 10m
  execution:
    activeDeadlineSeconds: 900
    # The identity the operation Jobs run as, which is never the controller's
    # own: a Job that could act as the controller could write the status that
    # judges it.
    serviceAccountName: ptah-execution
```

### In a namespace with a service mesh or a policy engine

Every operation Pod is held to exactly what its Job template carries, so a
sidecar a mesh injects, or a label a policy engine requires, would otherwise
refuse the Pod before it runs. `podMetadata` is what the Pods carry beside the
operator's own labels: the annotation that opts them out of injection, and
the label the policy wants to see. A Pod refused anyway is reported as
`Ready=False` with reason `PodAdmissionRefused`, with the API server's
refusal in the message. Keys under `ptah.run`, `kubernetes.io` and `k8s.io`
are refused, which keeps the operator's own metadata and the chart's
selectors out of reach. [Execution](../execution/#meshes-and-policy-engines)
has the contract.

```yaml
apiVersion: operator.ptah.run/v1alpha1
kind: PtahSchema
metadata:
  name: application
  namespace: application
spec:
  target:
    engine: PostgreSQL
    coordinationKey: production/application-primary
    urlFrom:
      name: application-database
      key: url
  desired:
    ociRef: oci://ghcr.io/example/application-schema:1.4.0
    verificationPolicyFrom:
      name: ptah-verification-policy
      key: policy.yaml
  execution:
    podMetadata:
      labels:
        # A policy engine that requires every Pod to name its owner.
        acme.example/team: platform
      annotations:
        # Istio's per-Pod opt-out: nothing runs beside the credential.
        sidecar.istio.io/inject: "false"
```
