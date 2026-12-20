---
title: PtahSchema
description: Every field of the PtahSchema resource, generated from the API types.
---

`PtahSchema` is a namespaced resource in `operator.ptah.run`, served as `v1alpha1`. `kubectl` knows it as `ptahschemas`, or `ptahs` for short.

This page is generated from the API types by `make docs-reference`. The shipped CRDs carry no descriptions, so this is where the field documentation lives.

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

## spec

| Field | Type | What it does |
| --- | --- | --- |
| `spec.desired` | `object`, required | This resource requires: where `desired.verificationPolicyFrom` is set, desired.verificationPolicyFrom must name a required ConfigMap key; where `desired.configMap` is set, desired.configMap selects exactly one file for a schema; where `desired.git` is set, desired.git.path selects one file for a schema; where `desired.https` is set, desired.https.path selects one file for a schema; where `desired.s3` is set, desired.s3.path selects one file for a schema; where `desired.transport` and `desired.transport.caFrom` are set, desired.transport.caFrom must name a required ConfigMap key. Desired is the source that declares the schema, and the rows a declaration names, to converge it to: an OCI artifact, a ConfigMap, a Git repository, an HTTPS download or an S3 object. |
| `spec.desired.configMap` | `object` | This resource requires: where `desired.configMap` is set, desired.configMap selects exactly one file for a schema. ConfigMap selects files from a ConfigMap in this resource's namespace. Whoever may write that ConfigMap may change the desired state, exactly as whoever may write this resource can: Kubernetes RBAC on the namespace is what this source is trusted by. The manager copies the selected files into an immutable snapshot, and every operation reads the snapshot. |
| `spec.desired.configMap.items` | `[]object`, required | This resource requires: where `desired.configMap` is set, desired.configMap selects exactly one file for a schema. Items are the keys that become files, and the file each one becomes. A key cannot hold "/", so a nested directory is spelled out here. A key the list does not name is not part of the source, and editing it changes nothing. A schema selects exactly one file, whose extension tells Ptah its format; a migration directory selects up to 1,000. |
| `spec.desired.configMap.items[].key` | `string`, required | Key in the ConfigMap's data or binaryData. |
| `spec.desired.configMap.items[].path` | `string`, required | Path is the file the key becomes: relative, separated by "/", with no empty, "." or ".." element, no backslash and no control character. An element longer than 255 bytes, or a path that is a file and a directory at once, is refused when the source is read. |
| `spec.desired.configMap.name` | `string`, required | Name of the ConfigMap, in this resource's namespace. |
| `spec.desired.git` | `object` | This resource requires: where `desired.git` is set, desired.git.path selects one file for a schema. Git selects a file or a directory of one commit of a Git repository. The manager never reads the repository or its credential: a Job's fetch container fetches the commit through Ptah, and every later operation fetches the same commit again and refuses any other content. |
| `spec.desired.git.authFrom` | `object` | AuthFrom names the Secret the fetch container reads the credential from. The manager never reads it. |
| `spec.desired.git.authFrom.name` | `string`, required | Name of the Secret, in this resource's namespace. |
| `spec.desired.git.path` | `string`, required | This resource requires: where `desired.git` is set, desired.git.path selects one file for a schema. Path is what the commit's tree selects: the schema file, or the migration directory, where "." is the root. Relative, separated by "/", with no empty or ".." element, no backslash and no control character. |
| `spec.desired.git.ref` | `object`, required | Ref says which commit: a branch or a tag, polled at the resource's interval, or a commit. |
| `spec.desired.git.ref.branch` | `string` | Branch is read at its tip, again at every interval. |
| `spec.desired.git.ref.commit` | `string` | Commit is one commit, by its full 40-character id, which Ptah asks the server for by that id. Unless a branch or tag points at it, Ptah asks only a server that says it gives commits by id; on any other, Resolve refuses the commit once its branch moves past it. A tag holds one commit on every server. |
| `spec.desired.git.ref.tag` | `string` | Tag is read at the commit it names, again at every interval. |
| `spec.desired.git.transport` | `object` | Transport pins whom the fetch talks to: the CA an https:// server's certificate chains to, or the host keys an ssh:// server presents. |
| `spec.desired.git.transport.caFrom` | `object` | CAFrom selects the only roots an https:// server's certificate may chain to. With authFrom, its Secret must hold caSHA256 with the selected bytes' digest, and an https:// source whose Secret holds caSHA256 is refused without it. |
| `spec.desired.git.transport.caFrom.key` | `string`, required | The key to select from the ConfigMap's Data field. Keys in the BinaryData field are not currently propagated to container env vars. |
| `spec.desired.git.transport.caFrom.name` | `string`, default `` | Name of the referent. This field is effectively required, but due to backwards compatibility is allowed to be empty. Instances of this type with an empty value here are almost certainly wrong. More info: https://kubernetes.io/docs/concepts/overview/working-with-objects/names/#names |
| `spec.desired.git.transport.caFrom.optional` | `boolean` | Specify whether the ConfigMap or its key must be defined |
| `spec.desired.git.transport.knownHostsFrom` | `object` | KnownHostsFrom selects the host keys an ssh:// server may present; a fetch never trusts a key on first use. With authFrom, its Secret must hold knownHostsSHA256 with the selected bytes' digest. |
| `spec.desired.git.transport.knownHostsFrom.key` | `string`, required | The key to select from the ConfigMap's Data field. Keys in the BinaryData field are not currently propagated to container env vars. |
| `spec.desired.git.transport.knownHostsFrom.name` | `string`, default `` | Name of the referent. This field is effectively required, but due to backwards compatibility is allowed to be empty. Instances of this type with an empty value here are almost certainly wrong. More info: https://kubernetes.io/docs/concepts/overview/working-with-objects/names/#names |
| `spec.desired.git.transport.knownHostsFrom.optional` | `boolean` | Specify whether the ConfigMap or its key must be defined |
| `spec.desired.git.url` | `string`, required | URL of the repository: https:// or ssh://, with no credential, query or fragment. |
| `spec.desired.https` | `object` | This resource requires: where `desired.https` is set, desired.https.path selects one file for a schema. HTTPS selects a file or a directory of one download, pinned by the SHA-256 of the bytes the URL serves. The manager never reads the download or its credential: a Job's fetch container downloads it through Ptah, and every later operation downloads it again and refuses other bytes or other content. Nothing is stored in the cluster. |
| `spec.desired.https.authFrom` | `object` | AuthFrom names the Secret the fetch container reads the credential from. The manager never reads it. |
| `spec.desired.https.authFrom.name` | `string`, required | Name of the Secret, in this resource's namespace. |
| `spec.desired.https.digest` | `string`, required | Digest is "sha256:" and the SHA-256 of the exact bytes the URL serves, the number sha256sum prints for the file. Nothing in the download is read before it matches. It is not the content digest: an archive packed again with the same selected files has another digest and the same content. |
| `spec.desired.https.format` | `string`, required, one of `File`, `TarGzip`, `Zip` | Format says how the download carries the files: File, the schema file itself; TarGzip or Zip, an archive. |
| `spec.desired.https.path` | `string`, required | This resource requires: where `desired.https` is set, desired.https.path selects one file for a schema. Path is what the download selects. With File it is the one name the download is given, whose extension tells a schema's format. In an archive it is the schema file, or the migration directory, where "." is the root. Relative, separated by "/", with no empty or ".." element, no backslash and no control character. |
| `spec.desired.https.transport` | `object` | Transport pins the server: the CA its certificate chains to. |
| `spec.desired.https.transport.caFrom` | `object` | CAFrom selects the only roots the server's certificate may chain to. With authFrom, its Secret must hold caSHA256 with the selected bytes' digest, and a source whose Secret holds caSHA256 is refused without it. |
| `spec.desired.https.transport.caFrom.key` | `string`, required | The key to select from the ConfigMap's Data field. Keys in the BinaryData field are not currently propagated to container env vars. |
| `spec.desired.https.transport.caFrom.name` | `string`, default `` | Name of the referent. This field is effectively required, but due to backwards compatibility is allowed to be empty. Instances of this type with an empty value here are almost certainly wrong. More info: https://kubernetes.io/docs/concepts/overview/working-with-objects/names/#names |
| `spec.desired.https.transport.caFrom.optional` | `boolean` | Specify whether the ConfigMap or its key must be defined |
| `spec.desired.https.url` | `string`, required | URL of the download: https://, with no credential, query or fragment. The host is ASCII letters, digits, dots and hyphens, or an IPv6 address in brackets, with an optional port: write an internationalized name in its xn-- form. |
| `spec.desired.ociRef` | `string` | OCIRef is a desired-schema artifact reference. It may name a tag or a digest; every later operation receives only the resolved digest. |
| `spec.desired.registryAuthFrom` | `object` | RegistryAuthFrom names the Secret an operation Pod reads the registry credential from. The process that runs SQL never receives it. |
| `spec.desired.registryAuthFrom.dockerConfigJSONKey` | `string`, default `.dockerconfigjson` | DockerConfigJSONKey is the Secret key holding a Docker config document. |
| `spec.desired.registryAuthFrom.mode` | `string`, one of `Environment`, `DockerConfigJSON`, default `Environment` | Mode says how the credential reaches the executor: as environment variables, or as a Docker config file. |
| `spec.desired.registryAuthFrom.name` | `string`, required | Name of the Secret the registry credential is read from. The manager never reads it; the operation Pod does. |
| `spec.desired.registryAuthFrom.passwordKey` | `string`, default `password` | PasswordKey is the Secret key holding the password. |
| `spec.desired.registryAuthFrom.tokenKey` | `string`, default `token` | TokenKey is the Secret key holding a bearer token, where one is used instead of a username and password. |
| `spec.desired.registryAuthFrom.usernameKey` | `string`, default `username` | Environment mode supports username/password or an identity token. Keys are optional so a single Secret shape can use either credential form. UsernameKey is the Secret key holding the username. |
| `spec.desired.s3` | `object` | This resource requires: where `desired.s3` is set, desired.s3.path selects one file for a schema. S3 selects a file or a directory of one object in an S3-compatible bucket, pinned by the SHA-256 of the bytes GetObject returns. The manager never reads the object or its key pair: a Job's fetch container reads it, and every later operation reads the same version again and refuses other bytes or other content. Nothing is stored in the cluster. |
| `spec.desired.s3.authFrom` | `object` | AuthFrom names the Secret the fetch container reads the key pair from. The manager never reads it. Without it, the request is unsigned, as a public bucket takes. |
| `spec.desired.s3.authFrom.name` | `string`, required | Name of the Secret, in this resource's namespace. |
| `spec.desired.s3.bucket` | `string`, required | Bucket is the bucket's name. |
| `spec.desired.s3.digest` | `string`, required | Digest is "sha256:" and the SHA-256 of the exact bytes GetObject returns, the number sha256sum prints for the uploaded file. Nothing in the object is read before it matches. Neither the ETag nor a checksum the bucket stores is this number. |
| `spec.desired.s3.endpoint` | `string`, required | Endpoint is the S3 API's address: https:// and an authority, with no path, credential, query or fragment. The host is ASCII letters, digits, dots and hyphens, or an IPv6 address in brackets, with an optional port: write an internationalized name in its xn-- form. |
| `spec.desired.s3.format` | `string`, required, one of `File`, `TarGzip`, `Zip` | Format says how the object carries the files, as an HTTPS download does: File, the schema file itself; TarGzip or Zip, an archive. |
| `spec.desired.s3.key` | `string`, required | Key is the object's key: at most 1024 bytes, with no leading "/", no empty, "." or ".." element and no control character. |
| `spec.desired.s3.path` | `string`, required | This resource requires: where `desired.s3` is set, desired.s3.path selects one file for a schema. Path is what the object selects. With File it is the one name the object is given, whose extension tells a schema's format. In an archive it is the schema file, or the migration directory, where "." is the root. Relative, separated by "/", with no empty or ".." element, no backslash and no control character. |
| `spec.desired.s3.region` | `string`, required | Region is the region a request is signed for. It names nothing else: the endpoint says where the request goes. MinIO's default is us-east-1, and R2 and Google Cloud Storage take auto. |
| `spec.desired.s3.transport` | `object` | Transport pins the endpoint: the CA its certificate chains to. |
| `spec.desired.s3.transport.caFrom` | `object` | CAFrom selects the only roots the endpoint's certificate may chain to. With authFrom, its Secret must hold caSHA256 with the selected bytes' digest, and a source whose Secret holds caSHA256 is refused without it. |
| `spec.desired.s3.transport.caFrom.key` | `string`, required | The key to select from the ConfigMap's Data field. Keys in the BinaryData field are not currently propagated to container env vars. |
| `spec.desired.s3.transport.caFrom.name` | `string`, default `` | Name of the referent. This field is effectively required, but due to backwards compatibility is allowed to be empty. Instances of this type with an empty value here are almost certainly wrong. More info: https://kubernetes.io/docs/concepts/overview/working-with-objects/names/#names |
| `spec.desired.s3.transport.caFrom.optional` | `boolean` | Specify whether the ConfigMap or its key must be defined |
| `spec.desired.s3.versionId` | `string` | VersionID selects one version of the object in a versioned bucket. Without it, a resolution reads the current version and records the version the server says it served, and every later operation reads that version. It is an upstream revision, not an identity: the digest still decides. |
| `spec.desired.sourcePolicyFrom` | `object` | SourcePolicyFrom names the immutable ConfigMap holding what a team refuses for a ConfigMap, Git, HTTPS or S3 source: the hosts a Git or an HTTPS source may name, the endpoints and buckets an S3 source may name, the ConfigMaps a ConfigMap source may name, and the most the selected files may hold. A plan binds the policy's object and bytes, so another policy retires it. An OCI source has its verification policy instead, and the API refuses this beside ociRef. |
| `spec.desired.sourcePolicyFrom.key` | `string`, required | The key to select from the ConfigMap's Data field. Keys in the BinaryData field are not currently propagated to container env vars. |
| `spec.desired.sourcePolicyFrom.name` | `string`, default `` | Name of the referent. This field is effectively required, but due to backwards compatibility is allowed to be empty. Instances of this type with an empty value here are almost certainly wrong. More info: https://kubernetes.io/docs/concepts/overview/working-with-objects/names/#names |
| `spec.desired.sourcePolicyFrom.optional` | `boolean` | Specify whether the ConfigMap or its key must be defined |
| `spec.desired.transport` | `object` | This resource requires: where `desired.transport` and `desired.transport.caFrom` are set, desired.transport.caFrom must name a required ConfigMap key. Transport is how the registry is reached: plain HTTP, a custom CA. |
| `spec.desired.transport.caFrom` | `object` | This resource requires: where `desired.transport` and `desired.transport.caFrom` are set, desired.transport.caFrom must name a required ConfigMap key. CAFrom selects a custom CA bundle. When registryAuthFrom is present, that same Secret must contain caSHA256 with the exact lowercase SHA-256 digest of the selected bytes, and an HTTPS source whose Secret holds caSHA256 is refused without it. |
| `spec.desired.transport.caFrom.key` | `string`, required | This resource requires: where `desired.transport` and `desired.transport.caFrom` are set, desired.transport.caFrom must name a required ConfigMap key. The key to select from the ConfigMap's Data field. Keys in the BinaryData field are not currently propagated to container env vars. |
| `spec.desired.transport.caFrom.name` | `string`, default `` | This resource requires: where `desired.transport` and `desired.transport.caFrom` are set, desired.transport.caFrom must name a required ConfigMap key. Name of the referent. This field is effectively required, but due to backwards compatibility is allowed to be empty. Instances of this type with an empty value here are almost certainly wrong. More info: https://kubernetes.io/docs/concepts/overview/working-with-objects/names/#names |
| `spec.desired.transport.caFrom.optional` | `boolean` | This resource requires: where `desired.transport` and `desired.transport.caFrom` are set, desired.transport.caFrom must name a required ConfigMap key. Specify whether the ConfigMap or its key must be defined |
| `spec.desired.transport.plainHTTP` | `boolean`, default `false` | PlainHTTP is intended only for explicitly trusted test or air-gapped networks. HTTPS remains the default. When registryAuthFrom is present, its Secret must also contain allowPlainHTTP with the exact value "true". |
| `spec.desired.verificationPolicyFrom` | `object` | This resource requires: where `desired.verificationPolicyFrom` is set, desired.verificationPolicyFrom must name a required ConfigMap key. VerificationPolicyFrom names the immutable ConfigMap holding the policy the artifact must satisfy. Editing it retires the plans computed under the previous version rather than letting them apply. It is required with ociRef and refused with configMap, git, https and s3: its rules are about OCI artifacts, and a policy nothing evaluates would read as a gate. |
| `spec.desired.verificationPolicyFrom.key` | `string`, required | This resource requires: where `desired.verificationPolicyFrom` is set, desired.verificationPolicyFrom must name a required ConfigMap key. The key to select from the ConfigMap's Data field. Keys in the BinaryData field are not currently propagated to container env vars. |
| `spec.desired.verificationPolicyFrom.name` | `string`, default `` | This resource requires: where `desired.verificationPolicyFrom` is set, desired.verificationPolicyFrom must name a required ConfigMap key. Name of the referent. This field is effectively required, but due to backwards compatibility is allowed to be empty. Instances of this type with an empty value here are almost certainly wrong. More info: https://kubernetes.io/docs/concepts/overview/working-with-objects/names/#names |
| `spec.desired.verificationPolicyFrom.optional` | `boolean` | This resource requires: where `desired.verificationPolicyFrom` is set, desired.verificationPolicyFrom must name a required ConfigMap key. Specify whether the ConfigMap or its key must be defined |
| `spec.dev` | `object` | This resource requires: a URL from a SecretProviderClass needs execution.serviceAccountName to name an account other than default; where `dev`, `dev.urlFromSecretProviderClass` and `target.urlFromSecretProviderClass` are set, dev.urlFromSecretProviderClass must name another SecretProviderClass than target.urlFromSecretProviderClass; where `dev` and `dev.urlFrom` are set, dev.urlFrom must name a required Secret key. Dev is a scratch database Ptah may use where a comparison needs one. It is never the target, and nothing it holds is kept. A Plan whose development database file holds no URL stops before Ptah starts: a class object the class does not write, or a Secret key or class object that is empty. A class development database names a class other than the target's, since each URL is its own volume and one Pod would mount the class twice. |
| `spec.dev.urlFrom` | `object` | This resource requires: where `dev` and `dev.urlFrom` are set, dev.urlFrom must name a required Secret key. URLFrom names the Secret key holding this database's connection URL. Exactly one of urlFrom and urlFromSecretProviderClass is set. |
| `spec.dev.urlFrom.key` | `string`, required | This resource requires: where `dev` and `dev.urlFrom` are set, dev.urlFrom must name a required Secret key. The key of the secret to select from. Must be a valid secret key. |
| `spec.dev.urlFrom.name` | `string`, default `` | This resource requires: where `dev` and `dev.urlFrom` are set, dev.urlFrom must name a required Secret key. Name of the referent. This field is effectively required, but due to backwards compatibility is allowed to be empty. Instances of this type with an empty value here are almost certainly wrong. More info: https://kubernetes.io/docs/concepts/overview/working-with-objects/names/#names |
| `spec.dev.urlFrom.optional` | `boolean` | This resource requires: where `dev` and `dev.urlFrom` are set, dev.urlFrom must name a required Secret key. Specify whether the Secret or its key must be defined |
| `spec.dev.urlFromSecretProviderClass` | `object` | This resource requires: a URL from a SecretProviderClass needs execution.serviceAccountName to name an account other than default; where `dev`, `dev.urlFromSecretProviderClass` and `target.urlFromSecretProviderClass` are set, dev.urlFromSecretProviderClass must name another SecretProviderClass than target.urlFromSecretProviderClass. URLFromSecretProviderClass names the SecretProviderClass object holding this database's connection URL, as the target's urlFromSecretProviderClass does. Exactly one of urlFrom and urlFromSecretProviderClass is set. |
| `spec.dev.urlFromSecretProviderClass.name` | `string`, required | This resource requires: where `dev`, `dev.urlFromSecretProviderClass` and `target.urlFromSecretProviderClass` are set, dev.urlFromSecretProviderClass must name another SecretProviderClass than target.urlFromSecretProviderClass. Name is the SecretProviderClass, in this resource's namespace. |
| `spec.dev.urlFromSecretProviderClass.objectName` | `string`, required | ObjectName is the file the class writes the URL to: the objectName, or the alias, the class gives the object. It is one file name, of the characters a Secret key may hold, and not "." or "..", or starting with "..". A name the class does not write leaves no file, and the operation that reads the URL stops and names the class and the object. |
| `spec.execution` | `object`, default `{}` | This resource requires: where `execution`, `execution.connectTimeout` and `execution.activeDeadlineSeconds` are set, execution.connectTimeout must not exceed execution.activeDeadlineSeconds; where `policy`, `policy.lockTimeout`, `execution` and `execution.activeDeadlineSeconds` are set, policy.lockTimeout must not exceed execution.activeDeadlineSeconds; a URL from a SecretProviderClass needs execution.serviceAccountName to name an account other than default. Default the object itself so the API server also applies the nested execution defaults when a manifest omits the whole block. |
| `spec.execution.activeDeadlineSeconds` | `integer`, default `900` | This resource requires: where `execution`, `execution.connectTimeout` and `execution.activeDeadlineSeconds` are set, execution.connectTimeout must not exceed execution.activeDeadlineSeconds; where `policy`, `policy.lockTimeout`, `execution` and `execution.activeDeadlineSeconds` are set, policy.lockTimeout must not exceed execution.activeDeadlineSeconds. ActiveDeadlineSeconds is how long one operation Job may run before Kubernetes ends it. An apply that hits this leaves an uncertain outcome, which returns to observation rather than to a replay. |
| `spec.execution.affinity` | `object` | Affinity is scheduling affinity for those Pods. |
| `spec.execution.affinity.nodeAffinity` | `object` | Describes node affinity scheduling rules for the pod. |
| `spec.execution.affinity.nodeAffinity.preferredDuringSchedulingIgnoredDuringExecution` | `[]object` | The scheduler will prefer to schedule pods to nodes that satisfy the affinity expressions specified by this field, but it may choose a node that violates one or more of the expressions. The node that is most preferred is the one with the greatest sum of weights, i.e. for each node that meets all of the scheduling requirements (resource request, requiredDuringScheduling affinity expressions, etc.), compute a sum by iterating through the elements of this field and adding "weight" to the sum if the node matches the corresponding matchExpressions; the node(s) with the highest sum are the most preferred. |
| `spec.execution.affinity.nodeAffinity.preferredDuringSchedulingIgnoredDuringExecution[].preference` | `object`, required | A node selector term, associated with the corresponding weight. |
| `spec.execution.affinity.nodeAffinity.preferredDuringSchedulingIgnoredDuringExecution[].preference.matchExpressions` | `[]object` | A list of node selector requirements by node's labels. |
| `spec.execution.affinity.nodeAffinity.preferredDuringSchedulingIgnoredDuringExecution[].preference.matchExpressions[].key` | `string`, required | The label key that the selector applies to. |
| `spec.execution.affinity.nodeAffinity.preferredDuringSchedulingIgnoredDuringExecution[].preference.matchExpressions[].operator` | `string`, required | Represents a key's relationship to a set of values. Valid operators are In, NotIn, Exists, DoesNotExist. Gt, and Lt. |
| `spec.execution.affinity.nodeAffinity.preferredDuringSchedulingIgnoredDuringExecution[].preference.matchExpressions[].values` | `[]string` | An array of string values. If the operator is In or NotIn, the values array must be non-empty. If the operator is Exists or DoesNotExist, the values array must be empty. If the operator is Gt or Lt, the values array must have a single element, which will be interpreted as an integer. This array is replaced during a strategic merge patch. |
| `spec.execution.affinity.nodeAffinity.preferredDuringSchedulingIgnoredDuringExecution[].preference.matchFields` | `[]object` | A list of node selector requirements by node's fields. |
| `spec.execution.affinity.nodeAffinity.preferredDuringSchedulingIgnoredDuringExecution[].preference.matchFields[].key` | `string`, required | The label key that the selector applies to. |
| `spec.execution.affinity.nodeAffinity.preferredDuringSchedulingIgnoredDuringExecution[].preference.matchFields[].operator` | `string`, required | Represents a key's relationship to a set of values. Valid operators are In, NotIn, Exists, DoesNotExist. Gt, and Lt. |
| `spec.execution.affinity.nodeAffinity.preferredDuringSchedulingIgnoredDuringExecution[].preference.matchFields[].values` | `[]string` | An array of string values. If the operator is In or NotIn, the values array must be non-empty. If the operator is Exists or DoesNotExist, the values array must be empty. If the operator is Gt or Lt, the values array must have a single element, which will be interpreted as an integer. This array is replaced during a strategic merge patch. |
| `spec.execution.affinity.nodeAffinity.preferredDuringSchedulingIgnoredDuringExecution[].weight` | `integer`, required | Weight associated with matching the corresponding nodeSelectorTerm, in the range 1-100. |
| `spec.execution.affinity.nodeAffinity.requiredDuringSchedulingIgnoredDuringExecution` | `object` | If the affinity requirements specified by this field are not met at scheduling time, the pod will not be scheduled onto the node. If the affinity requirements specified by this field cease to be met at some point during pod execution (e.g. due to an update), the system may or may not try to eventually evict the pod from its node. |
| `spec.execution.affinity.nodeAffinity.requiredDuringSchedulingIgnoredDuringExecution.nodeSelectorTerms` | `[]object`, required | Required. A list of node selector terms. The terms are ORed. |
| `spec.execution.affinity.nodeAffinity.requiredDuringSchedulingIgnoredDuringExecution.nodeSelectorTerms[].matchExpressions` | `[]object` | A list of node selector requirements by node's labels. |
| `spec.execution.affinity.nodeAffinity.requiredDuringSchedulingIgnoredDuringExecution.nodeSelectorTerms[].matchExpressions[].key` | `string`, required | The label key that the selector applies to. |
| `spec.execution.affinity.nodeAffinity.requiredDuringSchedulingIgnoredDuringExecution.nodeSelectorTerms[].matchExpressions[].operator` | `string`, required | Represents a key's relationship to a set of values. Valid operators are In, NotIn, Exists, DoesNotExist. Gt, and Lt. |
| `spec.execution.affinity.nodeAffinity.requiredDuringSchedulingIgnoredDuringExecution.nodeSelectorTerms[].matchExpressions[].values` | `[]string` | An array of string values. If the operator is In or NotIn, the values array must be non-empty. If the operator is Exists or DoesNotExist, the values array must be empty. If the operator is Gt or Lt, the values array must have a single element, which will be interpreted as an integer. This array is replaced during a strategic merge patch. |
| `spec.execution.affinity.nodeAffinity.requiredDuringSchedulingIgnoredDuringExecution.nodeSelectorTerms[].matchFields` | `[]object` | A list of node selector requirements by node's fields. |
| `spec.execution.affinity.nodeAffinity.requiredDuringSchedulingIgnoredDuringExecution.nodeSelectorTerms[].matchFields[].key` | `string`, required | The label key that the selector applies to. |
| `spec.execution.affinity.nodeAffinity.requiredDuringSchedulingIgnoredDuringExecution.nodeSelectorTerms[].matchFields[].operator` | `string`, required | Represents a key's relationship to a set of values. Valid operators are In, NotIn, Exists, DoesNotExist. Gt, and Lt. |
| `spec.execution.affinity.nodeAffinity.requiredDuringSchedulingIgnoredDuringExecution.nodeSelectorTerms[].matchFields[].values` | `[]string` | An array of string values. If the operator is In or NotIn, the values array must be non-empty. If the operator is Exists or DoesNotExist, the values array must be empty. If the operator is Gt or Lt, the values array must have a single element, which will be interpreted as an integer. This array is replaced during a strategic merge patch. |
| `spec.execution.affinity.podAffinity` | `object` | Describes pod affinity scheduling rules (e.g. co-locate this pod in the same node, zone, etc. as some other pod(s)). |
| `spec.execution.affinity.podAffinity.preferredDuringSchedulingIgnoredDuringExecution` | `[]object` | The scheduler will prefer to schedule pods to nodes that satisfy the affinity expressions specified by this field, but it may choose a node that violates one or more of the expressions. The node that is most preferred is the one with the greatest sum of weights, i.e. for each node that meets all of the scheduling requirements (resource request, requiredDuringScheduling affinity expressions, etc.), compute a sum by iterating through the elements of this field and adding "weight" to the sum if the node has pods which matches the corresponding podAffinityTerm; the node(s) with the highest sum are the most preferred. |
| `spec.execution.affinity.podAffinity.preferredDuringSchedulingIgnoredDuringExecution[].podAffinityTerm` | `object`, required | Required. A pod affinity term, associated with the corresponding weight. |
| `spec.execution.affinity.podAffinity.preferredDuringSchedulingIgnoredDuringExecution[].podAffinityTerm.labelSelector` | `object` | A label query over a set of resources, in this case pods. If it's null, this PodAffinityTerm matches with no Pods. |
| `spec.execution.affinity.podAffinity.preferredDuringSchedulingIgnoredDuringExecution[].podAffinityTerm.labelSelector.matchExpressions` | `[]object` | matchExpressions is a list of label selector requirements. The requirements are ANDed. |
| `spec.execution.affinity.podAffinity.preferredDuringSchedulingIgnoredDuringExecution[].podAffinityTerm.labelSelector.matchExpressions[].key` | `string`, required | key is the label key that the selector applies to. |
| `spec.execution.affinity.podAffinity.preferredDuringSchedulingIgnoredDuringExecution[].podAffinityTerm.labelSelector.matchExpressions[].operator` | `string`, required | operator represents a key's relationship to a set of values. Valid operators are In, NotIn, Exists and DoesNotExist. |
| `spec.execution.affinity.podAffinity.preferredDuringSchedulingIgnoredDuringExecution[].podAffinityTerm.labelSelector.matchExpressions[].values` | `[]string` | values is an array of string values. If the operator is In or NotIn, the values array must be non-empty. If the operator is Exists or DoesNotExist, the values array must be empty. This array is replaced during a strategic merge patch. |
| `spec.execution.affinity.podAffinity.preferredDuringSchedulingIgnoredDuringExecution[].podAffinityTerm.labelSelector.matchLabels` | `object` | matchLabels is a map of {key,value} pairs. A single {key,value} in the matchLabels map is equivalent to an element of matchExpressions, whose key field is "key", the operator is "In", and the values array contains only "value". The requirements are ANDed. |
| `spec.execution.affinity.podAffinity.preferredDuringSchedulingIgnoredDuringExecution[].podAffinityTerm.matchLabelKeys` | `[]string` | MatchLabelKeys is a set of pod label keys to select which pods will be taken into consideration. The keys are used to lookup values from the incoming pod labels, those key-value labels are merged with `labelSelector` as `key in (value)` to select the group of existing pods which pods will be taken into consideration for the incoming pod's pod (anti) affinity. Keys that don't exist in the incoming pod labels will be ignored. The default value is empty. The same key is forbidden to exist in both matchLabelKeys and labelSelector. Also, matchLabelKeys cannot be set when labelSelector isn't set. |
| `spec.execution.affinity.podAffinity.preferredDuringSchedulingIgnoredDuringExecution[].podAffinityTerm.mismatchLabelKeys` | `[]string` | MismatchLabelKeys is a set of pod label keys to select which pods will be taken into consideration. The keys are used to lookup values from the incoming pod labels, those key-value labels are merged with `labelSelector` as `key notin (value)` to select the group of existing pods which pods will be taken into consideration for the incoming pod's pod (anti) affinity. Keys that don't exist in the incoming pod labels will be ignored. The default value is empty. The same key is forbidden to exist in both mismatchLabelKeys and labelSelector. Also, mismatchLabelKeys cannot be set when labelSelector isn't set. |
| `spec.execution.affinity.podAffinity.preferredDuringSchedulingIgnoredDuringExecution[].podAffinityTerm.namespaceSelector` | `object` | A label query over the set of namespaces that the term applies to. The term is applied to the union of the namespaces selected by this field and the ones listed in the namespaces field. null selector and null or empty namespaces list means "this pod's namespace". An empty selector ({}) matches all namespaces. |
| `spec.execution.affinity.podAffinity.preferredDuringSchedulingIgnoredDuringExecution[].podAffinityTerm.namespaceSelector.matchExpressions` | `[]object` | matchExpressions is a list of label selector requirements. The requirements are ANDed. |
| `spec.execution.affinity.podAffinity.preferredDuringSchedulingIgnoredDuringExecution[].podAffinityTerm.namespaceSelector.matchExpressions[].key` | `string`, required | key is the label key that the selector applies to. |
| `spec.execution.affinity.podAffinity.preferredDuringSchedulingIgnoredDuringExecution[].podAffinityTerm.namespaceSelector.matchExpressions[].operator` | `string`, required | operator represents a key's relationship to a set of values. Valid operators are In, NotIn, Exists and DoesNotExist. |
| `spec.execution.affinity.podAffinity.preferredDuringSchedulingIgnoredDuringExecution[].podAffinityTerm.namespaceSelector.matchExpressions[].values` | `[]string` | values is an array of string values. If the operator is In or NotIn, the values array must be non-empty. If the operator is Exists or DoesNotExist, the values array must be empty. This array is replaced during a strategic merge patch. |
| `spec.execution.affinity.podAffinity.preferredDuringSchedulingIgnoredDuringExecution[].podAffinityTerm.namespaceSelector.matchLabels` | `object` | matchLabels is a map of {key,value} pairs. A single {key,value} in the matchLabels map is equivalent to an element of matchExpressions, whose key field is "key", the operator is "In", and the values array contains only "value". The requirements are ANDed. |
| `spec.execution.affinity.podAffinity.preferredDuringSchedulingIgnoredDuringExecution[].podAffinityTerm.namespaces` | `[]string` | namespaces specifies a static list of namespace names that the term applies to. The term is applied to the union of the namespaces listed in this field and the ones selected by namespaceSelector. null or empty namespaces list and null namespaceSelector means "this pod's namespace". |
| `spec.execution.affinity.podAffinity.preferredDuringSchedulingIgnoredDuringExecution[].podAffinityTerm.topologyKey` | `string`, required | This pod should be co-located (affinity) or not co-located (anti-affinity) with the pods matching the labelSelector in the specified namespaces, where co-located is defined as running on a node whose value of the label with key topologyKey matches that of any node on which any of the selected pods is running. Empty topologyKey is not allowed. |
| `spec.execution.affinity.podAffinity.preferredDuringSchedulingIgnoredDuringExecution[].weight` | `integer`, required | weight associated with matching the corresponding podAffinityTerm, in the range 1-100. |
| `spec.execution.affinity.podAffinity.requiredDuringSchedulingIgnoredDuringExecution` | `[]object` | If the affinity requirements specified by this field are not met at scheduling time, the pod will not be scheduled onto the node. If the affinity requirements specified by this field cease to be met at some point during pod execution (e.g. due to a pod label update), the system may or may not try to eventually evict the pod from its node. When there are multiple elements, the lists of nodes corresponding to each podAffinityTerm are intersected, i.e. all terms must be satisfied. |
| `spec.execution.affinity.podAffinity.requiredDuringSchedulingIgnoredDuringExecution[].labelSelector` | `object` | A label query over a set of resources, in this case pods. If it's null, this PodAffinityTerm matches with no Pods. |
| `spec.execution.affinity.podAffinity.requiredDuringSchedulingIgnoredDuringExecution[].labelSelector.matchExpressions` | `[]object` | matchExpressions is a list of label selector requirements. The requirements are ANDed. |
| `spec.execution.affinity.podAffinity.requiredDuringSchedulingIgnoredDuringExecution[].labelSelector.matchExpressions[].key` | `string`, required | key is the label key that the selector applies to. |
| `spec.execution.affinity.podAffinity.requiredDuringSchedulingIgnoredDuringExecution[].labelSelector.matchExpressions[].operator` | `string`, required | operator represents a key's relationship to a set of values. Valid operators are In, NotIn, Exists and DoesNotExist. |
| `spec.execution.affinity.podAffinity.requiredDuringSchedulingIgnoredDuringExecution[].labelSelector.matchExpressions[].values` | `[]string` | values is an array of string values. If the operator is In or NotIn, the values array must be non-empty. If the operator is Exists or DoesNotExist, the values array must be empty. This array is replaced during a strategic merge patch. |
| `spec.execution.affinity.podAffinity.requiredDuringSchedulingIgnoredDuringExecution[].labelSelector.matchLabels` | `object` | matchLabels is a map of {key,value} pairs. A single {key,value} in the matchLabels map is equivalent to an element of matchExpressions, whose key field is "key", the operator is "In", and the values array contains only "value". The requirements are ANDed. |
| `spec.execution.affinity.podAffinity.requiredDuringSchedulingIgnoredDuringExecution[].matchLabelKeys` | `[]string` | MatchLabelKeys is a set of pod label keys to select which pods will be taken into consideration. The keys are used to lookup values from the incoming pod labels, those key-value labels are merged with `labelSelector` as `key in (value)` to select the group of existing pods which pods will be taken into consideration for the incoming pod's pod (anti) affinity. Keys that don't exist in the incoming pod labels will be ignored. The default value is empty. The same key is forbidden to exist in both matchLabelKeys and labelSelector. Also, matchLabelKeys cannot be set when labelSelector isn't set. |
| `spec.execution.affinity.podAffinity.requiredDuringSchedulingIgnoredDuringExecution[].mismatchLabelKeys` | `[]string` | MismatchLabelKeys is a set of pod label keys to select which pods will be taken into consideration. The keys are used to lookup values from the incoming pod labels, those key-value labels are merged with `labelSelector` as `key notin (value)` to select the group of existing pods which pods will be taken into consideration for the incoming pod's pod (anti) affinity. Keys that don't exist in the incoming pod labels will be ignored. The default value is empty. The same key is forbidden to exist in both mismatchLabelKeys and labelSelector. Also, mismatchLabelKeys cannot be set when labelSelector isn't set. |
| `spec.execution.affinity.podAffinity.requiredDuringSchedulingIgnoredDuringExecution[].namespaceSelector` | `object` | A label query over the set of namespaces that the term applies to. The term is applied to the union of the namespaces selected by this field and the ones listed in the namespaces field. null selector and null or empty namespaces list means "this pod's namespace". An empty selector ({}) matches all namespaces. |
| `spec.execution.affinity.podAffinity.requiredDuringSchedulingIgnoredDuringExecution[].namespaceSelector.matchExpressions` | `[]object` | matchExpressions is a list of label selector requirements. The requirements are ANDed. |
| `spec.execution.affinity.podAffinity.requiredDuringSchedulingIgnoredDuringExecution[].namespaceSelector.matchExpressions[].key` | `string`, required | key is the label key that the selector applies to. |
| `spec.execution.affinity.podAffinity.requiredDuringSchedulingIgnoredDuringExecution[].namespaceSelector.matchExpressions[].operator` | `string`, required | operator represents a key's relationship to a set of values. Valid operators are In, NotIn, Exists and DoesNotExist. |
| `spec.execution.affinity.podAffinity.requiredDuringSchedulingIgnoredDuringExecution[].namespaceSelector.matchExpressions[].values` | `[]string` | values is an array of string values. If the operator is In or NotIn, the values array must be non-empty. If the operator is Exists or DoesNotExist, the values array must be empty. This array is replaced during a strategic merge patch. |
| `spec.execution.affinity.podAffinity.requiredDuringSchedulingIgnoredDuringExecution[].namespaceSelector.matchLabels` | `object` | matchLabels is a map of {key,value} pairs. A single {key,value} in the matchLabels map is equivalent to an element of matchExpressions, whose key field is "key", the operator is "In", and the values array contains only "value". The requirements are ANDed. |
| `spec.execution.affinity.podAffinity.requiredDuringSchedulingIgnoredDuringExecution[].namespaces` | `[]string` | namespaces specifies a static list of namespace names that the term applies to. The term is applied to the union of the namespaces listed in this field and the ones selected by namespaceSelector. null or empty namespaces list and null namespaceSelector means "this pod's namespace". |
| `spec.execution.affinity.podAffinity.requiredDuringSchedulingIgnoredDuringExecution[].topologyKey` | `string`, required | This pod should be co-located (affinity) or not co-located (anti-affinity) with the pods matching the labelSelector in the specified namespaces, where co-located is defined as running on a node whose value of the label with key topologyKey matches that of any node on which any of the selected pods is running. Empty topologyKey is not allowed. |
| `spec.execution.affinity.podAntiAffinity` | `object` | Describes pod anti-affinity scheduling rules (e.g. avoid putting this pod in the same node, zone, etc. as some other pod(s)). |
| `spec.execution.affinity.podAntiAffinity.preferredDuringSchedulingIgnoredDuringExecution` | `[]object` | The scheduler will prefer to schedule pods to nodes that satisfy the anti-affinity expressions specified by this field, but it may choose a node that violates one or more of the expressions. The node that is most preferred is the one with the greatest sum of weights, i.e. for each node that meets all of the scheduling requirements (resource request, requiredDuringScheduling anti-affinity expressions, etc.), compute a sum by iterating through the elements of this field and subtracting "weight" from the sum if the node has pods which matches the corresponding podAffinityTerm; the node(s) with the highest sum are the most preferred. |
| `spec.execution.affinity.podAntiAffinity.preferredDuringSchedulingIgnoredDuringExecution[].podAffinityTerm` | `object`, required | Required. A pod affinity term, associated with the corresponding weight. |
| `spec.execution.affinity.podAntiAffinity.preferredDuringSchedulingIgnoredDuringExecution[].podAffinityTerm.labelSelector` | `object` | A label query over a set of resources, in this case pods. If it's null, this PodAffinityTerm matches with no Pods. |
| `spec.execution.affinity.podAntiAffinity.preferredDuringSchedulingIgnoredDuringExecution[].podAffinityTerm.labelSelector.matchExpressions` | `[]object` | matchExpressions is a list of label selector requirements. The requirements are ANDed. |
| `spec.execution.affinity.podAntiAffinity.preferredDuringSchedulingIgnoredDuringExecution[].podAffinityTerm.labelSelector.matchExpressions[].key` | `string`, required | key is the label key that the selector applies to. |
| `spec.execution.affinity.podAntiAffinity.preferredDuringSchedulingIgnoredDuringExecution[].podAffinityTerm.labelSelector.matchExpressions[].operator` | `string`, required | operator represents a key's relationship to a set of values. Valid operators are In, NotIn, Exists and DoesNotExist. |
| `spec.execution.affinity.podAntiAffinity.preferredDuringSchedulingIgnoredDuringExecution[].podAffinityTerm.labelSelector.matchExpressions[].values` | `[]string` | values is an array of string values. If the operator is In or NotIn, the values array must be non-empty. If the operator is Exists or DoesNotExist, the values array must be empty. This array is replaced during a strategic merge patch. |
| `spec.execution.affinity.podAntiAffinity.preferredDuringSchedulingIgnoredDuringExecution[].podAffinityTerm.labelSelector.matchLabels` | `object` | matchLabels is a map of {key,value} pairs. A single {key,value} in the matchLabels map is equivalent to an element of matchExpressions, whose key field is "key", the operator is "In", and the values array contains only "value". The requirements are ANDed. |
| `spec.execution.affinity.podAntiAffinity.preferredDuringSchedulingIgnoredDuringExecution[].podAffinityTerm.matchLabelKeys` | `[]string` | MatchLabelKeys is a set of pod label keys to select which pods will be taken into consideration. The keys are used to lookup values from the incoming pod labels, those key-value labels are merged with `labelSelector` as `key in (value)` to select the group of existing pods which pods will be taken into consideration for the incoming pod's pod (anti) affinity. Keys that don't exist in the incoming pod labels will be ignored. The default value is empty. The same key is forbidden to exist in both matchLabelKeys and labelSelector. Also, matchLabelKeys cannot be set when labelSelector isn't set. |
| `spec.execution.affinity.podAntiAffinity.preferredDuringSchedulingIgnoredDuringExecution[].podAffinityTerm.mismatchLabelKeys` | `[]string` | MismatchLabelKeys is a set of pod label keys to select which pods will be taken into consideration. The keys are used to lookup values from the incoming pod labels, those key-value labels are merged with `labelSelector` as `key notin (value)` to select the group of existing pods which pods will be taken into consideration for the incoming pod's pod (anti) affinity. Keys that don't exist in the incoming pod labels will be ignored. The default value is empty. The same key is forbidden to exist in both mismatchLabelKeys and labelSelector. Also, mismatchLabelKeys cannot be set when labelSelector isn't set. |
| `spec.execution.affinity.podAntiAffinity.preferredDuringSchedulingIgnoredDuringExecution[].podAffinityTerm.namespaceSelector` | `object` | A label query over the set of namespaces that the term applies to. The term is applied to the union of the namespaces selected by this field and the ones listed in the namespaces field. null selector and null or empty namespaces list means "this pod's namespace". An empty selector ({}) matches all namespaces. |
| `spec.execution.affinity.podAntiAffinity.preferredDuringSchedulingIgnoredDuringExecution[].podAffinityTerm.namespaceSelector.matchExpressions` | `[]object` | matchExpressions is a list of label selector requirements. The requirements are ANDed. |
| `spec.execution.affinity.podAntiAffinity.preferredDuringSchedulingIgnoredDuringExecution[].podAffinityTerm.namespaceSelector.matchExpressions[].key` | `string`, required | key is the label key that the selector applies to. |
| `spec.execution.affinity.podAntiAffinity.preferredDuringSchedulingIgnoredDuringExecution[].podAffinityTerm.namespaceSelector.matchExpressions[].operator` | `string`, required | operator represents a key's relationship to a set of values. Valid operators are In, NotIn, Exists and DoesNotExist. |
| `spec.execution.affinity.podAntiAffinity.preferredDuringSchedulingIgnoredDuringExecution[].podAffinityTerm.namespaceSelector.matchExpressions[].values` | `[]string` | values is an array of string values. If the operator is In or NotIn, the values array must be non-empty. If the operator is Exists or DoesNotExist, the values array must be empty. This array is replaced during a strategic merge patch. |
| `spec.execution.affinity.podAntiAffinity.preferredDuringSchedulingIgnoredDuringExecution[].podAffinityTerm.namespaceSelector.matchLabels` | `object` | matchLabels is a map of {key,value} pairs. A single {key,value} in the matchLabels map is equivalent to an element of matchExpressions, whose key field is "key", the operator is "In", and the values array contains only "value". The requirements are ANDed. |
| `spec.execution.affinity.podAntiAffinity.preferredDuringSchedulingIgnoredDuringExecution[].podAffinityTerm.namespaces` | `[]string` | namespaces specifies a static list of namespace names that the term applies to. The term is applied to the union of the namespaces listed in this field and the ones selected by namespaceSelector. null or empty namespaces list and null namespaceSelector means "this pod's namespace". |
| `spec.execution.affinity.podAntiAffinity.preferredDuringSchedulingIgnoredDuringExecution[].podAffinityTerm.topologyKey` | `string`, required | This pod should be co-located (affinity) or not co-located (anti-affinity) with the pods matching the labelSelector in the specified namespaces, where co-located is defined as running on a node whose value of the label with key topologyKey matches that of any node on which any of the selected pods is running. Empty topologyKey is not allowed. |
| `spec.execution.affinity.podAntiAffinity.preferredDuringSchedulingIgnoredDuringExecution[].weight` | `integer`, required | weight associated with matching the corresponding podAffinityTerm, in the range 1-100. |
| `spec.execution.affinity.podAntiAffinity.requiredDuringSchedulingIgnoredDuringExecution` | `[]object` | If the anti-affinity requirements specified by this field are not met at scheduling time, the pod will not be scheduled onto the node. If the anti-affinity requirements specified by this field cease to be met at some point during pod execution (e.g. due to a pod label update), the system may or may not try to eventually evict the pod from its node. When there are multiple elements, the lists of nodes corresponding to each podAffinityTerm are intersected, i.e. all terms must be satisfied. |
| `spec.execution.affinity.podAntiAffinity.requiredDuringSchedulingIgnoredDuringExecution[].labelSelector` | `object` | A label query over a set of resources, in this case pods. If it's null, this PodAffinityTerm matches with no Pods. |
| `spec.execution.affinity.podAntiAffinity.requiredDuringSchedulingIgnoredDuringExecution[].labelSelector.matchExpressions` | `[]object` | matchExpressions is a list of label selector requirements. The requirements are ANDed. |
| `spec.execution.affinity.podAntiAffinity.requiredDuringSchedulingIgnoredDuringExecution[].labelSelector.matchExpressions[].key` | `string`, required | key is the label key that the selector applies to. |
| `spec.execution.affinity.podAntiAffinity.requiredDuringSchedulingIgnoredDuringExecution[].labelSelector.matchExpressions[].operator` | `string`, required | operator represents a key's relationship to a set of values. Valid operators are In, NotIn, Exists and DoesNotExist. |
| `spec.execution.affinity.podAntiAffinity.requiredDuringSchedulingIgnoredDuringExecution[].labelSelector.matchExpressions[].values` | `[]string` | values is an array of string values. If the operator is In or NotIn, the values array must be non-empty. If the operator is Exists or DoesNotExist, the values array must be empty. This array is replaced during a strategic merge patch. |
| `spec.execution.affinity.podAntiAffinity.requiredDuringSchedulingIgnoredDuringExecution[].labelSelector.matchLabels` | `object` | matchLabels is a map of {key,value} pairs. A single {key,value} in the matchLabels map is equivalent to an element of matchExpressions, whose key field is "key", the operator is "In", and the values array contains only "value". The requirements are ANDed. |
| `spec.execution.affinity.podAntiAffinity.requiredDuringSchedulingIgnoredDuringExecution[].matchLabelKeys` | `[]string` | MatchLabelKeys is a set of pod label keys to select which pods will be taken into consideration. The keys are used to lookup values from the incoming pod labels, those key-value labels are merged with `labelSelector` as `key in (value)` to select the group of existing pods which pods will be taken into consideration for the incoming pod's pod (anti) affinity. Keys that don't exist in the incoming pod labels will be ignored. The default value is empty. The same key is forbidden to exist in both matchLabelKeys and labelSelector. Also, matchLabelKeys cannot be set when labelSelector isn't set. |
| `spec.execution.affinity.podAntiAffinity.requiredDuringSchedulingIgnoredDuringExecution[].mismatchLabelKeys` | `[]string` | MismatchLabelKeys is a set of pod label keys to select which pods will be taken into consideration. The keys are used to lookup values from the incoming pod labels, those key-value labels are merged with `labelSelector` as `key notin (value)` to select the group of existing pods which pods will be taken into consideration for the incoming pod's pod (anti) affinity. Keys that don't exist in the incoming pod labels will be ignored. The default value is empty. The same key is forbidden to exist in both mismatchLabelKeys and labelSelector. Also, mismatchLabelKeys cannot be set when labelSelector isn't set. |
| `spec.execution.affinity.podAntiAffinity.requiredDuringSchedulingIgnoredDuringExecution[].namespaceSelector` | `object` | A label query over the set of namespaces that the term applies to. The term is applied to the union of the namespaces selected by this field and the ones listed in the namespaces field. null selector and null or empty namespaces list means "this pod's namespace". An empty selector ({}) matches all namespaces. |
| `spec.execution.affinity.podAntiAffinity.requiredDuringSchedulingIgnoredDuringExecution[].namespaceSelector.matchExpressions` | `[]object` | matchExpressions is a list of label selector requirements. The requirements are ANDed. |
| `spec.execution.affinity.podAntiAffinity.requiredDuringSchedulingIgnoredDuringExecution[].namespaceSelector.matchExpressions[].key` | `string`, required | key is the label key that the selector applies to. |
| `spec.execution.affinity.podAntiAffinity.requiredDuringSchedulingIgnoredDuringExecution[].namespaceSelector.matchExpressions[].operator` | `string`, required | operator represents a key's relationship to a set of values. Valid operators are In, NotIn, Exists and DoesNotExist. |
| `spec.execution.affinity.podAntiAffinity.requiredDuringSchedulingIgnoredDuringExecution[].namespaceSelector.matchExpressions[].values` | `[]string` | values is an array of string values. If the operator is In or NotIn, the values array must be non-empty. If the operator is Exists or DoesNotExist, the values array must be empty. This array is replaced during a strategic merge patch. |
| `spec.execution.affinity.podAntiAffinity.requiredDuringSchedulingIgnoredDuringExecution[].namespaceSelector.matchLabels` | `object` | matchLabels is a map of {key,value} pairs. A single {key,value} in the matchLabels map is equivalent to an element of matchExpressions, whose key field is "key", the operator is "In", and the values array contains only "value". The requirements are ANDed. |
| `spec.execution.affinity.podAntiAffinity.requiredDuringSchedulingIgnoredDuringExecution[].namespaces` | `[]string` | namespaces specifies a static list of namespace names that the term applies to. The term is applied to the union of the namespaces listed in this field and the ones selected by namespaceSelector. null or empty namespaces list and null namespaceSelector means "this pod's namespace". |
| `spec.execution.affinity.podAntiAffinity.requiredDuringSchedulingIgnoredDuringExecution[].topologyKey` | `string`, required | This pod should be co-located (affinity) or not co-located (anti-affinity) with the pods matching the labelSelector in the specified namespaces, where co-located is defined as running on a node whose value of the label with key topologyKey matches that of any node on which any of the selected pods is running. Empty topologyKey is not allowed. |
| `spec.execution.connectTimeout` | `string`, default `10s` | This resource requires: where `execution`, `execution.connectTimeout` and `execution.activeDeadlineSeconds` are set, execution.connectTimeout must not exceed execution.activeDeadlineSeconds. ConnectTimeout bounds opening the database connection, so an unreachable database fails in seconds rather than holding the Job to its deadline. |
| `spec.execution.failureRetryInterval` | `string`, default `30s` | FailureRetryInterval is how long the controller waits after a failed operation before trying the same one again. |
| `spec.execution.imagePullSecrets` | `[]object` | ImagePullSecrets are the pull Secrets those Pods use. |
| `spec.execution.imagePullSecrets[].name` | `string`, default `` | Name of the referent. This field is effectively required, but due to backwards compatibility is allowed to be empty. Instances of this type with an empty value here are almost certainly wrong. More info: https://kubernetes.io/docs/concepts/overview/working-with-objects/names/#names |
| `spec.execution.nodeSelector` | `object` | NodeSelector restricts where operation Pods may be scheduled. |
| `spec.execution.podMetadata` | `object` | PodMetadata is what an operation Pod carries for the cluster around it: a service mesh's opt-out annotation, the label a policy engine requires, a team's own bookkeeping. Every operation Pod this resource dispatches carries exactly these labels and annotations beside the operator's own, and the admission snapshot binds them: a Pod that arrives with more, fewer or different metadata is refused, so nothing unplanned runs beside the database credential. Keys under ptah.run, kubernetes.io and k8s.io are refused, so the operator's own labels, the Job controller's and the built-in admission plugins' cannot be redeclared, and nothing here can select an operation Pod into an object the operator owns. Unset, nothing changes. |
| `spec.execution.podMetadata.annotations` | `object` | Annotations are added to every operation Pod beside the operator's own. |
| `spec.execution.podMetadata.labels` | `object` | Labels are added to every operation Pod beside the operator's own. |
| `spec.execution.priorityClassName` | `string` | PriorityClassName is the scheduling priority they run at. |
| `spec.execution.resources` | `object` | Resources are the requests and limits of every container in an operation Pod: the one that runs SQL, and the init containers before it, which install the runner and fetch or copy the source. A fetch writes the selected files to memory-backed volumes, and what it writes there counts against the memory limit of the container that fetches, beside the memory the fetch itself uses, so a source near its 64 MiB bound can need more than 128Mi. Unset, every container gets what the namespace's LimitRange gives one that asks for nothing. |
| `spec.execution.resources.claims` | `[]object` | Claims lists the names of resources, defined in spec.resourceClaims, that are used by this container. This field depends on the DynamicResourceAllocation feature gate. This field is immutable. It can only be set for containers. |
| `spec.execution.resources.claims[].name` | `string`, required | Name must match the name of one entry in pod.spec.resourceClaims of the Pod where this field is used. It makes that resource available inside a container. |
| `spec.execution.resources.claims[].request` | `string` | Request is the name chosen for a request in the referenced claim. If empty, everything from the claim is made available, otherwise only the result of this request. |
| `spec.execution.resources.limits` | `object` | Limits describes the maximum amount of compute resources allowed. More info: https://kubernetes.io/docs/concepts/configuration/manage-resources-containers/ |
| `spec.execution.resources.requests` | `object` | Requests describes the minimum amount of compute resources required. If Requests is omitted for a container, it defaults to Limits if that is explicitly specified, otherwise to an implementation-defined value. Requests cannot exceed Limits. More info: https://kubernetes.io/docs/concepts/configuration/manage-resources-containers/ |
| `spec.execution.runtimeClassName` | `string` | RuntimeClassName selects the container runtime they use. The admission snapshot records what the cluster resolved, so a class that changed under a claim is refused rather than run. |
| `spec.execution.serviceAccountName` | `string` | This resource requires: a URL from a SecretProviderClass needs execution.serviceAccountName to name an account other than default. ServiceAccountName is the identity operation Pods run as. It is theirs rather than the manager's, and it needs no Kubernetes permission at all. Unset, they run as the namespace's default account. A resource that reads a URL from a SecretProviderClass names an account other than default: the store trusts it. |
| `spec.execution.tolerations` | `[]object` | Tolerations are the taints those Pods tolerate. |
| `spec.execution.tolerations[].effect` | `string` | Effect indicates the taint effect to match. Empty means match all taint effects. When specified, allowed values are NoSchedule, PreferNoSchedule and NoExecute. |
| `spec.execution.tolerations[].key` | `string` | Key is the taint key that the toleration applies to. Empty means match all taint keys. If the key is empty, operator must be Exists; this combination means to match all values and all keys. |
| `spec.execution.tolerations[].operator` | `string` | Operator represents a key's relationship to the value. Valid operators are Exists, Equal, Lt, and Gt. Defaults to Equal. Exists is equivalent to wildcard for value, so that a pod can tolerate all taints of a particular category. Lt and Gt perform numeric comparisons (requires feature gate TaintTolerationComparisonOperators). |
| `spec.execution.tolerations[].tolerationSeconds` | `integer` | TolerationSeconds represents the period of time the toleration (which must be of effect NoExecute, otherwise this field is ignored) tolerates the taint. By default, it is not set, which means tolerate the taint forever (do not evict). Zero and negative values will be treated as 0 (evict immediately) by the system. |
| `spec.execution.tolerations[].value` | `string` | Value is the taint value the toleration matches to. If the operator is Exists, the value should be empty, otherwise just a regular string. |
| `spec.interval` | `string`, default `10m` | Interval is the cadence for resolving mutable tags and observing drift. |
| `spec.policy` | `object`, default `{}` | This resource requires: where `policy`, `policy.lockTimeout`, `execution` and `execution.activeDeadlineSeconds` are set, policy.lockTimeout must not exceed execution.activeDeadlineSeconds. Policy decides what may happen without a person: whether a plan applies itself, whether a destructive one is permitted at all, what counts as drift, and which tables are fenced off entirely. |
| `spec.policy.allowDestructive` | `boolean`, default `false` | AllowDestructive permits a plan that drops or rewrites something. It is permission for the category, not for a plan: a destructive plan still needs an approval where the apply policy asks for one. |
| `spec.policy.apply` | `string`, one of `Never`, `OnApproval`, `Always`, default `OnApproval` | Apply decides when a current plan may run: never, only with an approval naming its exact bytes, or as soon as it is ready. Always still waits for an approval when the plan is destructive or changes privileges: grants, role membership, owners, row-security policies or definer rights. |
| `spec.policy.driftSeverity` | `string`, one of `all`, `destructive`, default `all` | DriftSeverity decides which differences count as drift worth applying: every difference, or only the destructive ones. |
| `spec.policy.exclude` | `[]string` | Exclude defines the single authoritative managed scope. Raw drift is observed without exclusions, then a read-only plan classifies this exact scope as changed or converged. Exclude is the managed scope the apply was computed under. |
| `spec.policy.lockTimeout` | `string`, default `30s` | This resource requires: where `policy`, `policy.lockTimeout`, `execution` and `execution.activeDeadlineSeconds` are set, policy.lockTimeout must not exceed execution.activeDeadlineSeconds. LockTimeout is how long an operation waits for the database's own lock before giving up, so a busy database delays a run rather than stalling it for the Job's whole deadline. |
| `spec.policy.protectedTables` | `[]string` | ProtectedTables fences declared row sets off from the declarative path. A plan that would change a listed table is refused rather than rated, and there is no override: an approval, allowDestructive and a permissive severity are all answers to "how risky is this", and a fence is the statement that no such answer exists for these rows. Where the change is wanted, the entry goes, or the rows are written as a migration. An entry names a table, or a schema and a table, the way the declaration does. Matching is Ptah's, which is case-insensitive, and an entry on a table the artifact already agrees with refuses nothing -- which is what lets a fence sit in a policy permanently. |
| `spec.policy.transactionMode` | `string`, one of `all`, `file`, `none`, default `file` | TransactionMode is how the statements are wrapped: all in one transaction, one per file, or none at all. An engine that refuses a mode decides over this rather than around it. |
| `spec.suspend` | `boolean`, default `false` | Suspend prevents new Jobs. A Job already applying is observed to a terminal result and is never replaced by a destructive cleanup action. |
| `spec.target` | `object`, required | This resource requires: where `target.urlFrom` is set, target.urlFrom must name a required Secret key; a URL from a SecretProviderClass needs execution.serviceAccountName to name an account other than default; where `dev`, `dev.urlFromSecretProviderClass` and `target.urlFromSecretProviderClass` are set, dev.urlFromSecretProviderClass must name another SecretProviderClass than target.urlFromSecretProviderClass. Target is the database to converge, named through a Secret or a SecretProviderClass the manager itself has no permission to read. |
| `spec.target.coordinationKey` | `string` | CoordinationKey is a non-secret, stable identifier for the physical database, scoped to this resource's namespace. Every resource in the namespace that can reach the same database through an alias, proxy, or different credential must use exactly the same key. The same key in another namespace is another realm: a resource elsewhere can neither block this one nor take turns with it by choosing the same string. A database more than one namespace manages is named with realmRef instead, which an administrator has to grant. Exactly one of coordinationKey and realmRef is set. |
| `spec.target.engine` | `string`, required | Engine is the database this target speaks: PostgreSQL (also postgres, postgresql or pgx) or MySQL (also mysql or mariadb), in any letter case. A spelling runs as its family. An engine outside those is refused with a condition rather than attempted. |
| `spec.target.realmRef` | `object` | RealmRef names the cluster-scoped PtahRealm this database belongs to. The realm, not this resource, decides whether the claim is allowed: a resource whose namespace the realm does not list, or whose engine it does not name, is refused with reason RealmNotAuthorized and runs nothing, and it is not counted against the resources the realm does admit. Exactly one of coordinationKey and realmRef is set. |
| `spec.target.realmRef.name` | `string`, required | Name is the PtahRealm's name. |
| `spec.target.sharedRealm` | `boolean`, default `false` | SharedRealm declares that this resource manages only part of the database its realm names, and that every other resource managing that database has declared the same. It defaults to false. A realm more than one resource claims is refused while any claimant leaves it false -- including the resource that did declare it. A PtahRealm with sharing Exclusive refuses a second claimant whatever this says. Deleting a resource leaves the realm, and so does suspending it; resuming puts it back, and the conflict is refused then, before any Job. What is verified is the declaration, never the disjointness: nothing can tell whether two sets of arbitrary SQL touch the same rows. The concurrency section of the architecture reference says why taking turns is not enough. |
| `spec.target.urlFrom` | `object` | This resource requires: where `target.urlFrom` is set, target.urlFrom must name a required Secret key. URLFrom names the Secret key holding the connection URL. The manager has no permission to read it: the operation Pod resolves it, and the URL never reaches status, an Event or a command line. Exactly one of urlFrom and urlFromSecretProviderClass is set. |
| `spec.target.urlFrom.key` | `string`, required | This resource requires: where `target.urlFrom` is set, target.urlFrom must name a required Secret key. The key of the secret to select from. Must be a valid secret key. |
| `spec.target.urlFrom.name` | `string`, default `` | This resource requires: where `target.urlFrom` is set, target.urlFrom must name a required Secret key. Name of the referent. This field is effectively required, but due to backwards compatibility is allowed to be empty. Instances of this type with an empty value here are almost certainly wrong. More info: https://kubernetes.io/docs/concepts/overview/working-with-objects/names/#names |
| `spec.target.urlFrom.optional` | `boolean` | This resource requires: where `target.urlFrom` is set, target.urlFrom must name a required Secret key. Specify whether the Secret or its key must be defined |
| `spec.target.urlFromSecretProviderClass` | `object` | This resource requires: a URL from a SecretProviderClass needs execution.serviceAccountName to name an account other than default; where `dev`, `dev.urlFromSecretProviderClass` and `target.urlFromSecretProviderClass` are set, dev.urlFromSecretProviderClass must name another SecretProviderClass than target.urlFromSecretProviderClass. URLFromSecretProviderClass names a SecretProviderClass of the Secrets Store CSI driver in this namespace, and the object it writes the connection URL to. The operation Pod mounts the class as a CSI volume in the container that runs Ptah, and the driver fetches the URL from the store with that Pod's ServiceAccount token. The manager reads neither the class nor the URL, and the URL never reaches status, an Event or a command line. The store trusts the ServiceAccount the operation Pod runs as, so a resource that sets this names that account in execution.serviceAccountName, and not the namespace's default one. Exactly one of urlFrom and urlFromSecretProviderClass is set. |
| `spec.target.urlFromSecretProviderClass.name` | `string`, required | This resource requires: where `dev`, `dev.urlFromSecretProviderClass` and `target.urlFromSecretProviderClass` are set, dev.urlFromSecretProviderClass must name another SecretProviderClass than target.urlFromSecretProviderClass. Name is the SecretProviderClass, in this resource's namespace. |
| `spec.target.urlFromSecretProviderClass.objectName` | `string`, required | ObjectName is the file the class writes the URL to: the objectName, or the alias, the class gives the object. It is one file name, of the characters a Secret key may hold, and not "." or "..", or starting with "..". A name the class does not write leaves no file, and the operation that reads the URL stops and names the class and the object. |

## status

| Field | Type | What it does |
| --- | --- | --- |
| `status.activeOperation` | `object` | ActiveOperation is the claim for the operation in flight. It is written before the Job exists, which is what lets the controller tell a Job it created from one it has not created yet. |
| `status.activeOperation.admissionSnapshot` | `object` | AdmissionSnapshot is persisted before dispatch and is bound into the Job and Pod template annotations. It permits only modeled, safe built-in admission mutations while retaining exact validation for executable and security-sensitive Pod fields. |
| `status.activeOperation.admissionSnapshot.alwaysPullImagesEnabled` | `boolean`, required | AlwaysPullImagesEnabled records whether kube-apiserver runs the AlwaysPullImages admission plugin, which rewrites every imagePullPolicy to Always. |
| `status.activeOperation.admissionSnapshot.defaultNotReadyTolerationSeconds` | `integer`, required | DefaultNotReadyTolerationSeconds is that plugin's not-ready value. |
| `status.activeOperation.admissionSnapshot.defaultTolerationsEnabled` | `boolean`, required | DefaultTolerationsEnabled records whether kube-apiserver runs the DefaultTolerationSeconds admission plugin. It and the two values below say what that plugin does, so a toleration the Pod did not ask for is recognized rather than refused. |
| `status.activeOperation.admissionSnapshot.defaultUnreachableTolerationSeconds` | `integer`, required | DefaultUnreachableTolerationSeconds is that plugin's unreachable value. |
| `status.activeOperation.admissionSnapshot.digest` | `string`, required | Digest covers this whole snapshot, so a Pod can be checked against it without re-reading the cluster objects it describes. |
| `status.activeOperation.admissionSnapshot.extendedResourceTolerationEnabled` | `boolean`, required | ExtendedResourceTolerationEnabled records whether kube-apiserver runs the ExtendedResourceToleration admission plugin, which adds a toleration per extended resource a Pod requests. |
| `status.activeOperation.admissionSnapshot.limitRanges` | `[]object` | LimitRanges are the namespace defaults that would be applied to the Pod. |
| `status.activeOperation.admissionSnapshot.limitRanges[].defaultLimits` | `object` | DefaultLimits are the limits it would add. |
| `status.activeOperation.admissionSnapshot.limitRanges[].defaultRequests` | `object` | DefaultRequests are the requests it would add to a container that asks for none. |
| `status.activeOperation.admissionSnapshot.limitRanges[].object` | `object`, required | Object is the LimitRange this was read from. |
| `status.activeOperation.admissionSnapshot.limitRanges[].object.name` | `string`, required | Name of the cluster object this snapshot was read from. |
| `status.activeOperation.admissionSnapshot.limitRanges[].object.resourceVersion` | `string`, required | ResourceVersion is opaque, but bounded here so hostile metadata cannot make the status object grow without limit. |
| `status.activeOperation.admissionSnapshot.limitRanges[].object.uid` | `string`, required | UID it had, so a recreated object is a different one. |
| `status.activeOperation.admissionSnapshot.priorityClass` | `object`, required | PriorityClass is the scheduling priority it resolved to. |
| `status.activeOperation.admissionSnapshot.priorityClass.name` | `string` | Name is that class, as the Pod requests it. |
| `status.activeOperation.admissionSnapshot.priorityClass.object` | `object` | Object is the PriorityClass this was read from, where a class was named. |
| `status.activeOperation.admissionSnapshot.priorityClass.object.name` | `string`, required | Name of the cluster object this snapshot was read from. |
| `status.activeOperation.admissionSnapshot.priorityClass.object.resourceVersion` | `string`, required | ResourceVersion is opaque, but bounded here so hostile metadata cannot make the status object grow without limit. |
| `status.activeOperation.admissionSnapshot.priorityClass.object.uid` | `string`, required | UID it had, so a recreated object is a different one. |
| `status.activeOperation.admissionSnapshot.priorityClass.preemptionPolicy` | `string`, one of `Never`, `PreemptLowerPriority` | PreemptionPolicy is what that class says about preempting others. |
| `status.activeOperation.admissionSnapshot.priorityClass.value` | `integer`, required | Value is the priority it resolved to. |
| `status.activeOperation.admissionSnapshot.runtimeClass` | `object` | RuntimeClass is the container runtime it resolved to, where one is named. |
| `status.activeOperation.admissionSnapshot.runtimeClass.handler` | `string`, required | Handler is the runtime handler it names. |
| `status.activeOperation.admissionSnapshot.runtimeClass.nodeSelector` | `object` | NodeSelector is the scheduling the class forces. |
| `status.activeOperation.admissionSnapshot.runtimeClass.object` | `object`, required | Object is the RuntimeClass this was read from, by name and UID. |
| `status.activeOperation.admissionSnapshot.runtimeClass.object.name` | `string`, required | Name of the cluster object this snapshot was read from. |
| `status.activeOperation.admissionSnapshot.runtimeClass.object.resourceVersion` | `string`, required | ResourceVersion is opaque, but bounded here so hostile metadata cannot make the status object grow without limit. |
| `status.activeOperation.admissionSnapshot.runtimeClass.object.uid` | `string`, required | UID it had, so a recreated object is a different one. |
| `status.activeOperation.admissionSnapshot.runtimeClass.overhead` | `object` | Overhead is the per-Pod resource overhead the class adds. |
| `status.activeOperation.admissionSnapshot.runtimeClass.overheadDefined` | `boolean` | OverheadDefined distinguishes an absent RuntimeClass overhead stanza from a present but empty one; Kubernetes admission preserves that distinction. OverheadDefined separates a class with no overhead from one whose overhead is zero. |
| `status.activeOperation.admissionSnapshot.runtimeClass.tolerations` | `[]object` | Tolerations are the tolerations it adds. |
| `status.activeOperation.admissionSnapshot.runtimeClass.tolerations[].effect` | `string` | Effect indicates the taint effect to match. Empty means match all taint effects. When specified, allowed values are NoSchedule, PreferNoSchedule and NoExecute. |
| `status.activeOperation.admissionSnapshot.runtimeClass.tolerations[].key` | `string` | Key is the taint key that the toleration applies to. Empty means match all taint keys. If the key is empty, operator must be Exists; this combination means to match all values and all keys. |
| `status.activeOperation.admissionSnapshot.runtimeClass.tolerations[].operator` | `string` | Operator represents a key's relationship to the value. Valid operators are Exists, Equal, Lt, and Gt. Defaults to Equal. Exists is equivalent to wildcard for value, so that a pod can tolerate all taints of a particular category. Lt and Gt perform numeric comparisons (requires feature gate TaintTolerationComparisonOperators). |
| `status.activeOperation.admissionSnapshot.runtimeClass.tolerations[].tolerationSeconds` | `integer` | TolerationSeconds represents the period of time the toleration (which must be of effect NoExecute, otherwise this field is ignored) tolerates the taint. By default, it is not set, which means tolerate the taint forever (do not evict). Zero and negative values will be treated as 0 (evict immediately) by the system. |
| `status.activeOperation.admissionSnapshot.runtimeClass.tolerations[].value` | `string` | Value is the taint value the toleration matches to. If the operator is Exists, the value should be empty, otherwise just a regular string. |
| `status.activeOperation.admissionSnapshot.serviceAccount` | `object`, required | ServiceAccount is the identity the Pod runs as, as it resolved. |
| `status.activeOperation.admissionSnapshot.serviceAccount.imagePullSecrets` | `[]object` | ImagePullSecrets are the pull Secrets it contributes to the Pod. |
| `status.activeOperation.admissionSnapshot.serviceAccount.imagePullSecrets[].name` | `string`, default `` | Name of the referent. This field is effectively required, but due to backwards compatibility is allowed to be empty. Instances of this type with an empty value here are almost certainly wrong. More info: https://kubernetes.io/docs/concepts/overview/working-with-objects/names/#names |
| `status.activeOperation.admissionSnapshot.serviceAccount.object` | `object`, required | Object is the ServiceAccount the Pod runs as. |
| `status.activeOperation.admissionSnapshot.serviceAccount.object.name` | `string`, required | Name of the cluster object this snapshot was read from. |
| `status.activeOperation.admissionSnapshot.serviceAccount.object.resourceVersion` | `string`, required | ResourceVersion is opaque, but bounded here so hostile metadata cannot make the status object grow without limit. |
| `status.activeOperation.admissionSnapshot.serviceAccount.object.uid` | `string`, required | UID it had, so a recreated object is a different one. |
| `status.activeOperation.admissionSnapshot.templateDigest` | `string`, required | TemplateDigest binds the canonical, API-defaulted pre-admission Job Pod template. The self-referential snapshot annotation and four exact API-server-generated Job identity labels are omitted and validated separately against the current Job name and UID. TemplateDigest covers the Pod template the operator asked for, before the cluster's own admission had a chance to change it. |
| `status.activeOperation.admissionSnapshot.version` | `string`, required, one of `v1` | Version is the snapshot format this record was written in. |
| `status.activeOperation.admissionSnapshotRefreshed` | `boolean` | AdmissionSnapshotRefreshed records that this claim's admission snapshot was resolved a second time, because the Job template this manager builds differed from the one the snapshot recorded before anything was dispatched. That happens once, when a manager release that shares the execution binding takes over an undispatched claim. It happens at most once per claim: a template that differs again comes from a builder that does not build the same Job twice, and the claim is retired instead. |
| `status.activeOperation.attempt` | `integer`, required | Attempt counts this claim among the retries of the same operation. |
| `status.activeOperation.coordinationDigest` | `string` | Plan and Apply operations persist their credential-free lock binding so later spec changes cannot redirect or shorten protection for a running Job. |
| `status.activeOperation.dispatchNotAfter` | `string` | DispatchNotAfter is the immutable last instant at which the Apply runner may start its mutating child. Missing or untrusted terminal Pod evidence keeps proof behind the complete execution horizon below. |
| `status.activeOperation.dispatchStarted` | `boolean` | DispatchStarted is persisted immediately before the one permitted Job create attempt. A missing Apply Job after this boundary is outcome-unknown and must never be recreated. |
| `status.activeOperation.executionBindingID` | `string`, required | ExecutionBindingID binds every Job and result to the durable evidence epoch that authorized its claim. |
| `status.activeOperation.executionNotAfter` | `string` | ExecutionNotAfter is enforced by the runner as the mutating child context deadline, independently of relative Job and Pod deadlines. |
| `status.activeOperation.id` | `string`, required | ID is this attempt's identity, distinct from every other attempt. |
| `status.activeOperation.inputFingerprint` | `string`, required | InputFingerprint is everything the claim was computed from. A changed input produces a new claim rather than reusing this one. |
| `status.activeOperation.jobName` | `string`, required | JobName is the Job this claim authorizes, named before it is created. |
| `status.activeOperation.jobUID` | `string` | JobUID is that Job's UID once it exists. A Job with the right name and another UID is somebody else's. |
| `status.activeOperation.leaseContinuityLost` | `boolean` | LeaseContinuityLost is set before any result can be harvested when the persisted epoch no longer owns an uninterrupted lock interval. |
| `status.activeOperation.leaseDurationSeconds` | `integer` | LeaseDurationSeconds is how long the database lock was taken for. |
| `status.activeOperation.leaseEpoch` | `string` | LeaseEpoch is persisted before dispatch. A different epoch invalidates every result produced by this operation. |
| `status.activeOperation.observationConnectTimeout` | `string` | ObservationConnectTimeout is the connect timeout it was dispatched with. |
| `status.activeOperation.observationDev` | `object` | ObservationDev is the scratch database it may use, where one is configured. |
| `status.activeOperation.observationDev.urlFrom` | `object` | URLFrom names the Secret key holding this database's connection URL. Exactly one of urlFrom and urlFromSecretProviderClass is set. |
| `status.activeOperation.observationDev.urlFrom.key` | `string`, required | The key of the secret to select from. Must be a valid secret key. |
| `status.activeOperation.observationDev.urlFrom.name` | `string`, default `` | Name of the referent. This field is effectively required, but due to backwards compatibility is allowed to be empty. Instances of this type with an empty value here are almost certainly wrong. More info: https://kubernetes.io/docs/concepts/overview/working-with-objects/names/#names |
| `status.activeOperation.observationDev.urlFrom.optional` | `boolean` | Specify whether the Secret or its key must be defined |
| `status.activeOperation.observationDev.urlFromSecretProviderClass` | `object` | URLFromSecretProviderClass names the SecretProviderClass object holding this database's connection URL, as the target's urlFromSecretProviderClass does. Exactly one of urlFrom and urlFromSecretProviderClass is set. |
| `status.activeOperation.observationDev.urlFromSecretProviderClass.name` | `string`, required | Name is the SecretProviderClass, in this resource's namespace. |
| `status.activeOperation.observationDev.urlFromSecretProviderClass.objectName` | `string`, required | ObjectName is the file the class writes the URL to: the objectName, or the alias, the class gives the object. It is one file name, of the characters a Secret key may hold, and not "." or "..", or starting with "..". A name the class does not write leaves no file, and the operation that reads the URL stops and names the class and the object. |
| `status.activeOperation.observationExclude` | `[]string` | ObservationExclude is the managed scope the operation was given, copied so a later spec edit cannot change what a running Job was asked to read. |
| `status.activeOperation.observationLockTimeout` | `string` | ObservationLockTimeout is the database lock timeout it was dispatched with. |
| `status.activeOperation.observationProtectedTables` | `[]string` | ObservationProtectedTables is the fence the operation was dispatched under, so an edit to the policy cannot reach a Job already running. |
| `status.activeOperation.observationSeverity` | `string` | ObservationSeverity is the drift severity it was asked to report. |
| `status.activeOperation.planSealPublicKeyDigest` | `string` | PlanSealPublicKeyDigest is the digest of the manager public key a Plan Job's runner was given to seal its plan payload, persisted immediately before the Job is created. A manager whose own current key no longer matches this digest -- because it restarted and generated a new one -- cannot open that Job's result and retries instead of waiting: Plan is read-only, so a fresh attempt sealed to the current key costs nothing the first attempt did not already cost. Plan operations only. |
| `status.activeOperation.source` | `object` | Source snapshots artifact access for mandatory post-Apply observation. It contains Kubernetes selectors only, never Secret contents. |
| `status.activeOperation.source.digest` | `string` | Digest is that digest on its own. |
| `status.activeOperation.source.git` | `object` | Git is the commit a Git source resolved to, where to fetch it from, and the content it must give. |
| `status.activeOperation.source.git.authFrom` | `object` | AuthFrom names the credential Secret. It is a selector, never the credential. |
| `status.activeOperation.source.git.authFrom.name` | `string`, required | Name of the Secret, in this resource's namespace. |
| `status.activeOperation.source.git.commit` | `string`, required | Commit is the full id of the commit. |
| `status.activeOperation.source.git.contentDigest` | `string`, required | ContentDigest is the content digest of the selected files. |
| `status.activeOperation.source.git.path` | `string`, required | Path is what the commit's tree selects. |
| `status.activeOperation.source.git.ref` | `object`, required | Ref is the branch or tag that named the commit when it resolved, or the commit itself. A fetch reads the commit by the ref while the ref still points at it. |
| `status.activeOperation.source.git.ref.branch` | `string` | Branch is read at its tip, again at every interval. |
| `status.activeOperation.source.git.ref.commit` | `string` | Commit is one commit, by its full 40-character id, which Ptah asks the server for by that id. Unless a branch or tag points at it, Ptah asks only a server that says it gives commits by id; on any other, Resolve refuses the commit once its branch moves past it. A tag holds one commit on every server. |
| `status.activeOperation.source.git.ref.tag` | `string` | Tag is read at the commit it names, again at every interval. |
| `status.activeOperation.source.git.transport` | `object` | Transport pins the server. |
| `status.activeOperation.source.git.transport.caFrom` | `object` | CAFrom selects the only roots an https:// server's certificate may chain to. With authFrom, its Secret must hold caSHA256 with the selected bytes' digest, and an https:// source whose Secret holds caSHA256 is refused without it. |
| `status.activeOperation.source.git.transport.caFrom.key` | `string`, required | The key to select from the ConfigMap's Data field. Keys in the BinaryData field are not currently propagated to container env vars. |
| `status.activeOperation.source.git.transport.caFrom.name` | `string`, default `` | Name of the referent. This field is effectively required, but due to backwards compatibility is allowed to be empty. Instances of this type with an empty value here are almost certainly wrong. More info: https://kubernetes.io/docs/concepts/overview/working-with-objects/names/#names |
| `status.activeOperation.source.git.transport.caFrom.optional` | `boolean` | Specify whether the ConfigMap or its key must be defined |
| `status.activeOperation.source.git.transport.knownHostsFrom` | `object` | KnownHostsFrom selects the host keys an ssh:// server may present; a fetch never trusts a key on first use. With authFrom, its Secret must hold knownHostsSHA256 with the selected bytes' digest. |
| `status.activeOperation.source.git.transport.knownHostsFrom.key` | `string`, required | The key to select from the ConfigMap's Data field. Keys in the BinaryData field are not currently propagated to container env vars. |
| `status.activeOperation.source.git.transport.knownHostsFrom.name` | `string`, default `` | Name of the referent. This field is effectively required, but due to backwards compatibility is allowed to be empty. Instances of this type with an empty value here are almost certainly wrong. More info: https://kubernetes.io/docs/concepts/overview/working-with-objects/names/#names |
| `status.activeOperation.source.git.transport.knownHostsFrom.optional` | `boolean` | Specify whether the ConfigMap or its key must be defined |
| `status.activeOperation.source.git.url` | `string`, required | URL of the repository. |
| `status.activeOperation.source.https` | `object` | HTTPS is the download an HTTPS source resolved, where to fetch it from, and the content it must give. |
| `status.activeOperation.source.https.authFrom` | `object` | AuthFrom names the credential Secret. It is a selector, never the credential. |
| `status.activeOperation.source.https.authFrom.name` | `string`, required | Name of the Secret, in this resource's namespace. |
| `status.activeOperation.source.https.contentDigest` | `string`, required | ContentDigest is the content digest of the selected files. |
| `status.activeOperation.source.https.digest` | `string`, required | Digest is the SHA-256 of the bytes the URL served. |
| `status.activeOperation.source.https.format` | `string`, required, one of `File`, `TarGzip`, `Zip` | Format says how the download carries the files. |
| `status.activeOperation.source.https.path` | `string`, required | Path is what the download selects. |
| `status.activeOperation.source.https.transport` | `object` | Transport pins the server. |
| `status.activeOperation.source.https.transport.caFrom` | `object` | CAFrom selects the only roots the server's certificate may chain to. With authFrom, its Secret must hold caSHA256 with the selected bytes' digest, and a source whose Secret holds caSHA256 is refused without it. |
| `status.activeOperation.source.https.transport.caFrom.key` | `string`, required | The key to select from the ConfigMap's Data field. Keys in the BinaryData field are not currently propagated to container env vars. |
| `status.activeOperation.source.https.transport.caFrom.name` | `string`, default `` | Name of the referent. This field is effectively required, but due to backwards compatibility is allowed to be empty. Instances of this type with an empty value here are almost certainly wrong. More info: https://kubernetes.io/docs/concepts/overview/working-with-objects/names/#names |
| `status.activeOperation.source.https.transport.caFrom.optional` | `boolean` | Specify whether the ConfigMap or its key must be defined |
| `status.activeOperation.source.https.url` | `string`, required | URL of the download. |
| `status.activeOperation.source.registryAuthFrom` | `object` | RegistryAuthFrom names the Secret an operation Pod reads the registry credential from. It is a selector, never the credential. |
| `status.activeOperation.source.registryAuthFrom.dockerConfigJSONKey` | `string`, default `.dockerconfigjson` | DockerConfigJSONKey is the Secret key holding a Docker config document. |
| `status.activeOperation.source.registryAuthFrom.mode` | `string`, one of `Environment`, `DockerConfigJSON`, default `Environment` | Mode says how the credential reaches the executor: as environment variables, or as a Docker config file. |
| `status.activeOperation.source.registryAuthFrom.name` | `string`, required | Name of the Secret the registry credential is read from. The manager never reads it; the operation Pod does. |
| `status.activeOperation.source.registryAuthFrom.passwordKey` | `string`, default `password` | PasswordKey is the Secret key holding the password. |
| `status.activeOperation.source.registryAuthFrom.tokenKey` | `string`, default `token` | TokenKey is the Secret key holding a bearer token, where one is used instead of a username and password. |
| `status.activeOperation.source.registryAuthFrom.usernameKey` | `string`, default `username` | Environment mode supports username/password or an identity token. Keys are optional so a single Secret shape can use either credential form. UsernameKey is the Secret key holding the username. |
| `status.activeOperation.source.resolvedReference` | `string` | ResolvedReference is the artifact with its tag replaced by a digest. |
| `status.activeOperation.source.s3` | `object` | S3 is the object version an S3 source resolved, where to fetch it from, and the content it must give. |
| `status.activeOperation.source.s3.authFrom` | `object` | AuthFrom names the credential Secret. It is a selector, never the credential. |
| `status.activeOperation.source.s3.authFrom.name` | `string`, required | Name of the Secret, in this resource's namespace. |
| `status.activeOperation.source.s3.bucket` | `string`, required | Bucket is the bucket's name. |
| `status.activeOperation.source.s3.contentDigest` | `string`, required | ContentDigest is the content digest of the selected files. |
| `status.activeOperation.source.s3.digest` | `string`, required | Digest is the SHA-256 of the bytes GetObject returned. |
| `status.activeOperation.source.s3.endpoint` | `string`, required | Endpoint is the S3 API's address. |
| `status.activeOperation.source.s3.format` | `string`, required, one of `File`, `TarGzip`, `Zip` | Format says how the object carries the files. |
| `status.activeOperation.source.s3.key` | `string`, required | Key is the object's key. |
| `status.activeOperation.source.s3.path` | `string`, required | Path is what the object selects. |
| `status.activeOperation.source.s3.region` | `string`, required | Region is the region a request is signed for. |
| `status.activeOperation.source.s3.transport` | `object` | Transport pins the endpoint. |
| `status.activeOperation.source.s3.transport.caFrom` | `object` | CAFrom selects the only roots the endpoint's certificate may chain to. With authFrom, its Secret must hold caSHA256 with the selected bytes' digest, and a source whose Secret holds caSHA256 is refused without it. |
| `status.activeOperation.source.s3.transport.caFrom.key` | `string`, required | The key to select from the ConfigMap's Data field. Keys in the BinaryData field are not currently propagated to container env vars. |
| `status.activeOperation.source.s3.transport.caFrom.name` | `string`, default `` | Name of the referent. This field is effectively required, but due to backwards compatibility is allowed to be empty. Instances of this type with an empty value here are almost certainly wrong. More info: https://kubernetes.io/docs/concepts/overview/working-with-objects/names/#names |
| `status.activeOperation.source.s3.transport.caFrom.optional` | `boolean` | Specify whether the ConfigMap or its key must be defined |
| `status.activeOperation.source.s3.versionId` | `string` | VersionID is the version every operation reads: the one the spec named, or the one the server served the resolution. A bucket that keeps no versions leaves it empty. |
| `status.activeOperation.source.snapshot` | `object` | Snapshot is the immutable ConfigMap a ConfigMap source's files were copied into, and the content it must hold. |
| `status.activeOperation.source.snapshot.contentDigest` | `string`, required | ContentDigest is the content digest of the selected files: the SHA-256 of a manifest with one line per file, sorted by path, naming the file's SHA-256, its size and its path. |
| `status.activeOperation.source.snapshot.name` | `string`, required | Name of the snapshot ConfigMap, in the resource's namespace. |
| `status.activeOperation.source.snapshot.schemaFile` | `string` | SchemaFile is the path, inside the snapshot, of the one file a schema reads. A migration reads the whole directory and leaves it empty. |
| `status.activeOperation.source.snapshot.uid` | `string`, required | UID the snapshot had when it was bound. A snapshot deleted and written again under the same name is another object. |
| `status.activeOperation.source.transport` | `object` | Transport is how the registry is reached: plain HTTP, a custom CA. |
| `status.activeOperation.source.transport.caFrom` | `object` | CAFrom selects a custom CA bundle. When registryAuthFrom is present, that same Secret must contain caSHA256 with the exact lowercase SHA-256 digest of the selected bytes, and an HTTPS source whose Secret holds caSHA256 is refused without it. |
| `status.activeOperation.source.transport.caFrom.key` | `string`, required | The key to select from the ConfigMap's Data field. Keys in the BinaryData field are not currently propagated to container env vars. |
| `status.activeOperation.source.transport.caFrom.name` | `string`, default `` | Name of the referent. This field is effectively required, but due to backwards compatibility is allowed to be empty. Instances of this type with an empty value here are almost certainly wrong. More info: https://kubernetes.io/docs/concepts/overview/working-with-objects/names/#names |
| `status.activeOperation.source.transport.caFrom.optional` | `boolean` | Specify whether the ConfigMap or its key must be defined |
| `status.activeOperation.source.transport.plainHTTP` | `boolean`, default `false` | PlainHTTP is intended only for explicitly trusted test or air-gapped networks. HTTPS remains the default. When registryAuthFrom is present, its Secret must also contain allowPlainHTTP with the exact value "true". |
| `status.activeOperation.startedAt` | `string`, required | StartedAt is when the claim was written. |
| `status.activeOperation.target` | `object` | Target is the key-free binding the Job resolves its credential through. |
| `status.activeOperation.target.engine` | `string`, required | Engine is the database this binding speaks. |
| `status.activeOperation.target.urlFrom` | `object` | URLFrom is the Secret key the operation Pod reads the URL from, when the URL comes from a Secret. |
| `status.activeOperation.target.urlFrom.key` | `string`, required | The key of the secret to select from. Must be a valid secret key. |
| `status.activeOperation.target.urlFrom.name` | `string`, default `` | Name of the referent. This field is effectively required, but due to backwards compatibility is allowed to be empty. Instances of this type with an empty value here are almost certainly wrong. More info: https://kubernetes.io/docs/concepts/overview/working-with-objects/names/#names |
| `status.activeOperation.target.urlFrom.optional` | `boolean` | Specify whether the Secret or its key must be defined |
| `status.activeOperation.target.urlFromSecretProviderClass` | `object` | URLFromSecretProviderClass is the SecretProviderClass object the operation Pod reads the URL from, when the URL comes from one. |
| `status.activeOperation.target.urlFromSecretProviderClass.name` | `string`, required | Name is the SecretProviderClass, in this resource's namespace. |
| `status.activeOperation.target.urlFromSecretProviderClass.objectName` | `string`, required | ObjectName is the file the class writes the URL to: the objectName, or the alias, the class gives the object. It is one file name, of the characters a Secret key may hold, and not "." or "..", or starting with "..". A name the class does not write leaves no file, and the operation that reads the URL stops and names the class and the object. |
| `status.activeOperation.targetIdentityDigest` | `string` | TargetIdentityDigest is the database that claim is for. |
| `status.activeOperation.terminationGracePeriodSeconds` | `integer` | TerminationGracePeriodSeconds is how long the operation Pod is given to stop on its own before it is killed. |
| `status.activeOperation.type` | `string`, required, one of `Resolve`, `Verify`, `Observe`, `Plan`, `Apply` | Type is the operation this claim authorizes: resolving the artifact, verifying it, observing the database, planning, or applying. |
| `status.activeOperation.verificationPolicyDigest` | `string` | VerificationPolicyDigest is that ConfigMap's content at dispatch. |
| `status.activeOperation.verificationPolicyUID` | `string` | VerificationPolicyUID and VerificationPolicyDigest bind a Verify Job to the immutable ConfigMap version inspected before dispatch. |
| `status.applied` | `object` | Applied is the last apply that was independently observed to have converged, which is a different claim from a Job that exited zero. |
| `status.applied.artifactDigest` | `string` | ArtifactDigest is the OCI artifact that was applied. |
| `status.applied.completedAt` | `string`, required | CompletedAt is when convergence was independently observed, not when the Job exited. |
| `status.applied.controllerImage` | `string`, required | ControllerImage is the digest-pinned manager that published the plan this apply ran. The manager that dispatched the Job is DispatchedBy. |
| `status.applied.controllerRevision` | `string`, required | ControllerRevision is that manager's revision. |
| `status.applied.controllerStateVersion` | `integer`, required | ControllerStateVersion is the state semantics it wrote. |
| `status.applied.coordinationDigest` | `string`, required | CoordinationDigest is the realm the apply held while it ran. |
| `status.applied.dispatchedBy` | `object` | DispatchedBy is the manager that built and dispatched the Apply Job, read from the Job's Pod template when the Apply was harvested. It can differ from the publisher above: a later release of the manager that shares the execution binding applies the plans an earlier one published. It is absent when the Apply was settled without its Job. |
| `status.applied.dispatchedBy.controllerImage` | `string`, required | ControllerImage is the digest-pinned manager image. |
| `status.applied.dispatchedBy.controllerRevision` | `string`, required | ControllerRevision is the source revision the manager was built from. |
| `status.applied.dispatchedBy.runnerImage` | `string`, required | RunnerImage is the digest-pinned runner image the manager installed in the task Pod. |
| `status.applied.executionBindingID` | `string`, required | ExecutionBindingID is the epoch the apply ran under. |
| `status.applied.executorImage` | `string`, required | ExecutorImage is the digest-pinned image it ran in. |
| `status.applied.planFingerprint` | `string`, required | PlanFingerprint says whether the plan object read today is the one this record was written for. |
| `status.applied.planRef` | `object`, required | PlanRef names the stored plan this apply ran. It is what a reader addresses to see the SQL that was applied. It does not replace PlanFingerprint: the reference says which object to read and the fingerprint says whether the object read is the one this record was written for. |
| `status.applied.planRef.name` | `string`, required | Name of the referenced object in the same namespace. |
| `status.applied.planRef.uid` | `string`, required | UID the object had when the reference was written. An object deleted and recreated under the same name is a different object, and this says so. |
| `status.applied.ptahVersion` | `string`, required | PtahVersion is the Ptah build that executed the statements. |
| `status.applied.runnerImage` | `string`, required | RunnerImage is the runner image of the manager that published the plan. |
| `status.applied.runnerProtocolVersion` | `integer`, required | RunnerProtocolVersion is the runner protocol the apply ran under. |
| `status.applied.source` | `object` | Source is the source that was applied, for a plan computed from a ConfigMap, Git, HTTPS or S3 source. |
| `status.applied.source.contentDigest` | `string`, required | ContentDigest is the content digest of the files the plan was computed from. |
| `status.applied.source.kind` | `string`, required, one of `ConfigMap`, `Git`, `HTTPS`, `S3` | Kind of source the plan was computed from. |
| `status.applied.source.policy` | `object` | Policy is the source policy the source was checked against, when the resource names one. |
| `status.applied.source.policy.digest` | `string`, required | Digest is "sha256:" and the SHA-256 of the policy document. |
| `status.applied.source.policy.uid` | `string`, required | UID of the policy ConfigMap. Another ConfigMap under the same name is another policy. |
| `status.applied.source.revision` | `string`, required | Revision is the source object the files were read from. For a ConfigMap it is the ConfigMap's UID: an edit to a key the source does not select keeps the plan, while another ConfigMap, or the same name deleted and created again, retires it even when the files match. For Git it is "sha256:" and the SHA-256 of the repository URL and the selected path, joined by a newline: another repository or another path retires the plan even when the files match, while a commit that leaves the selected files as they were keeps it, as an edit to an unselected key keeps a ConfigMap's. For HTTPS it is "sha256:" and the SHA-256 of the URL and the selected path, joined by a newline, and never the download digest: an archive published again as other bytes keeps the plan once the spec names its digest, if the selected files did not change. For S3 it is "sha256:" and the SHA-256 of the endpoint's authority, the bucket, the key and the selected path, joined by newlines, and never the object digest, the version or the region. |
| `status.applied.targetIdentityDigest` | `string`, required | TargetIdentityDigest is the database it converged. |
| `status.blockedSince` | `string` | BlockedSince is when the schema stopped at Blocked for something a person has to change. The read the controller repeats at its interval moves the phase out of Blocked while it runs. This stays through that read, through a failed read waiting for its retry, through a spec edit and the pass it starts, and through a manager restart or a leader change, as long as each pass ends at Blocked again, whatever reason it names. A pass that ends anywhere else clears it. Under apply policy Never a schema Blocked by that policy carries none: reason ApplyDisabled for a plan it could apply, and PolicyBlocked or DestructiveChangesDisabled for a destructive plan its policy refuses. It records those plans on purpose and waits for nobody. ptah_operator_blocked_seconds reports its age. |
| `status.conditions` | `[]object` | Conditions are the readable verdicts: whether the engine is supported, the artifact resolved and verified, the database was reachable, drift was found, a plan is ready, an approval is required, a refusal blocks the schema, the schema is in sync, and whether the last reconciliation failed. |
| `status.conditions[].lastTransitionTime` | `string`, required | lastTransitionTime is the last time the condition transitioned from one status to another. This should be when the underlying condition changed. If that is not known, then using the time when the API field changed is acceptable. |
| `status.conditions[].message` | `string`, required | message is a human readable message indicating details about the transition. This may be an empty string. |
| `status.conditions[].observedGeneration` | `integer` | observedGeneration represents the .metadata.generation that the condition was set based upon. For instance, if .metadata.generation is currently 12, but the .status.conditions[x].observedGeneration is 9, the condition is out of date with respect to the current state of the instance. |
| `status.conditions[].reason` | `string`, required | reason contains a programmatic identifier indicating the reason for the condition's last transition. Producers of specific condition types may define expected values and meanings for this field, and whether the values are considered a guaranteed API. The value should be a CamelCase string. This field may not be empty. |
| `status.conditions[].status` | `string`, required, one of `True`, `False`, `Unknown` | status of the condition, one of True, False, Unknown. |
| `status.conditions[].type` | `string`, required | type of condition in CamelCase or in foo.example.com/CamelCase. |
| `status.executionBinding` | `object` | ExecutionBinding is the durable identity of the execution epoch authorized to produce new reconciliation evidence. Retained evidence stays historical until refreshed. Epoch changes whenever a bound component changes, including a rollback to identical values; a manager upgrade that changes no bound component keeps it. |
| `status.executionBinding.controllerStateVersion` | `integer`, required | ControllerStateVersion versions manager-side reconciliation semantics independently of the data-plane runner protocol. |
| `status.executionBinding.epoch` | `string`, required | Epoch is this binding's identity. It changes whenever a component below changes, a rollback to identical versions included, so evidence from before such a rollout is historical rather than current. |
| `status.executionBinding.executorImage` | `string`, required | ExecutorImage is the digest-pinned image carrying that build. |
| `status.executionBinding.ptahVersion` | `string`, required | PtahVersion is the Ptah build this epoch executes with. |
| `status.executionBinding.runnerProtocolVersion` | `integer`, required | RunnerProtocolVersion is the runner protocol this epoch binds: what the runner enforces inside the Pod and the result frame it returns. |
| `status.journal` | `object` | Journal is the bounded record of this schema's significant lifecycle events. |
| `status.journal.coveredSince` | `string`, required | CoveredSince is the instant from which the journal is complete: when a manager that keeps a journal first wrote this resource's status, moved forward past the newest entry a bound has since dropped. A reader states the period the journal covers from it and assumes nothing before, though the entries of a plan nothing has carried out yet can be older. |
| `status.journal.entries` | `[]object` | Entries are the events, oldest first. There are at most 64, and none is more than 30 days older than the newest, apart from the plan nothing has carried out yet: the entry that published it and the newest approval of it stay until something carries it out or another plan is published. |
| `status.journal.entries[].acknowledgedBy` | `string` | AcknowledgedBy is the user admission stamped on that acknowledgment, cut to the first 512 characters where the name is longer. |
| `status.journal.entries[].acknowledgment` | `string` | Acknowledgment names the acknowledgment that settled an unresolved run. |
| `status.journal.entries[].appliedRepeatables` | `integer` | AppliedRepeatables is how many repeatable migrations a run recorded applied, as status.lastRun.appliedRepeatables named them. A run may apply repeatable migrations and no version. |
| `status.journal.entries[].appliedVersions` | `integer` | AppliedVersions is how many migrations a run recorded applied. |
| `status.journal.entries[].applyFailure` | `object` | ApplyFailure is where a PtahSchema's Apply stopped, as status.pendingObservation.applyFailure said. An Apply that ends Unknown carries it when the run named the statement it stopped at. |
| `status.journal.entries[].applyFailure.errorNumber` | `integer` | ErrorNumber is MySQL's own error number, zero on every other protocol. |
| `status.journal.entries[].applyFailure.sqlState` | `string` | SQLState is the SQLSTATE the database answered with, empty when it gave none. |
| `status.journal.entries[].applyFailure.statement` | `integer`, required | Statement is the position of the failed statement in the plan, counting from one. |
| `status.journal.entries[].applyFailure.statements` | `integer`, required | Statements is how many statements the plan has. |
| `status.journal.entries[].approval` | `string` | Approval names the approval an Apply consumed. A name can be used again by a later decision, so it does not say which object it was: ApprovalUID does. |
| `status.journal.entries[].approvalRequired` | `boolean` | ApprovalRequired reports a published PtahSchema plan that asked for a person's approval when it was published. |
| `status.journal.entries[].approvalUID` | `string` | ApprovalUID is the UID of that approval. An entry a release before this field wrote has none: it is incomplete evidence, and is not to be joined to an object that holds the name today. |
| `status.journal.entries[].approver` | `string` | Approver is the user admission stamped on that approval, cut to the first 512 characters where the name is longer. |
| `status.journal.entries[].at` | `string`, required | At is when the event happened. For an Apply, a run or a failed attempt it is when that ended. |
| `status.journal.entries[].authorization` | `string`, one of `Approval`, `Policy` | Authorization is what allowed a PtahMigration's run. |
| `status.journal.entries[].count` | `integer` | Count is how many attempts an OperationFailed entry stands for. A single failure has none. |
| `status.journal.entries[].destructive` | `boolean` | Destructive reports a published PtahSchema plan that destroys data. |
| `status.journal.entries[].failure` | `object` | Failure is where a PtahMigration's run stopped, as status.lastRun.failure said. |
| `status.journal.entries[].failure.errorNumber` | `integer` | ErrorNumber is MySQL's own error number, zero on every other protocol. |
| `status.journal.entries[].failure.sqlState` | `string` | SQLState is the SQLSTATE the database answered with, empty when it gave none. |
| `status.journal.entries[].failure.statement` | `integer`, required | Statement is the position of the failed statement in that migration, counting from one. |
| `status.journal.entries[].failure.statements` | `integer`, required | Statements is how many statements that migration has. |
| `status.journal.entries[].failure.version` | `integer`, required | Version is the migration the run stopped in. |
| `status.journal.entries[].jobName` | `string` | JobName is the Job an Apply or a run ran as. It is absent when no Job was confirmed. |
| `status.journal.entries[].jobUID` | `string` | JobUID is that Job's UID, which outlives the Job and tells it from a later Job that takes the name. |
| `status.journal.entries[].lastAt` | `string` | LastAt is the latest attempt an OperationFailed entry folds. A single failure has none. |
| `status.journal.entries[].migrationLog` | `object` | MigrationLog is what a PtahMigration's run wrote to the database's own record of migrations, as status.lastRun.migrationLog said. A run whose lost count is not zero left that record incomplete. |
| `status.journal.entries[].migrationLog.losses` | `[]object` | Losses are the first sixteen entries the database refused, in the order the run tried them. |
| `status.journal.entries[].migrationLog.losses[].errorNumber` | `integer` | ErrorNumber is MySQL's own error number, such as 1406 for a value too long for its column, and zero on every other protocol. |
| `status.journal.entries[].migrationLog.losses[].repeatable` | `string` | Repeatable is the repeatable migration the entry is about, and absent for an entry about a version. |
| `status.journal.entries[].migrationLog.losses[].sqlState` | `string` | SQLState is the SQLSTATE the database answered with, empty when it gave none. |
| `status.journal.entries[].migrationLog.losses[].state` | `string`, required, one of `Started`, `Applied`, `Failed` | State is what the entry would have recorded. |
| `status.journal.entries[].migrationLog.losses[].version` | `integer` | Version is the versioned migration the entry is about, and absent for an entry about a repeatable migration. |
| `status.journal.entries[].migrationLog.lost` | `integer`, required | Lost is how many it refused. The record of the run is incomplete when it is not zero. |
| `status.journal.entries[].migrationLog.written` | `integer`, required | Written is how many of the run's entries the database accepted. |
| `status.journal.entries[].operation` | `string`, one of `Resolve`, `Verify`, `Observe`, `Plan`, `History`, `Apply` | Operation is the operation that failed, when one was claimed. |
| `status.journal.entries[].operationID` | `string` | OperationID is the Apply claim an entry concerns: a PtahSchema's ApplyFinished and the Verified entry of the proof after it, or a PtahMigration's RunFinished, Verified or RunAcknowledged. It is what joins them: entries of one execution carry the same one, and neither their order nor their times are the join. ApprovalUID is what joins an ApprovalAccepted entry to the Apply or the run that consumed it, since a claim withdrawn before dispatch leaves the approval to the next one. An entry a release before this field wrote has none. |
| `status.journal.entries[].outcome` | `string`, one of `Succeeded`, `Failed`, `Partial`, `Unknown`, `UpToDate`, `InSync`, `DriftRemains`, `Superseded`, `Pending`, `Blocked`, `Undecided` | Outcome is how an Apply, a proof or a run ended. On a PtahMigration's Verified entry it is what the reading after the run found, and on a RunAcknowledged entry how the run that person settled ended. |
| `status.journal.entries[].plan` | `string` | Plan names the plan the event concerns. |
| `status.journal.entries[].planFingerprint` | `string` | PlanFingerprint is the spec.fingerprint of the plan an Apply or a run carried out, when the claim recorded it. |
| `status.journal.entries[].planUID` | `string` | PlanUID is the UID of the plan an Apply or a run carried out, or of the plan a PtahMigration's approval was accepted for. |
| `status.journal.entries[].reason` | `string` | Reason is the condition reason the failure set, on an OperationFailed entry. On a PtahSchema's Verified entry it says why a proof ended with no verdict on the database: SchemaSourceUnreadable, where Ptah could not read the desired schema the Apply ran from, SchemaInvalid, where Ptah refused it as a whole, or PlanRefused, where Ptah refused to plan the change under a code. It is a code, never the message: a message can carry what status must not. |
| `status.journal.entries[].replaced` | `string` | Replaced names the plan a published PtahSchema plan took the place of: one a person could approve, or had approved, and that never ran. A PlanStale Warning reports the same replacement, and an Event can be lost. |
| `status.journal.entries[].startedAt` | `string` | StartedAt is when an Apply or a run began. |
| `status.journal.entries[].statements` | `integer` | Statements is how many statements a published PtahSchema plan holds. |
| `status.journal.entries[].type` | `string`, required, one of `PlanPublished`, `ApprovalAccepted`, `ApplyFinished`, `Verified`, `RunFinished`, `RunAcknowledged`, `OperationFailed` | Type is the kind of event. |
| `status.lastAttemptTime` | `string` | LastAttemptTime is when the controller last tried to do something. |
| `status.lastReadRequest` | `string` | LastReadRequest is the last value of the operator.ptah.run/read-requested-at annotation the controller answered, so an answered request is not answered again. A value longer than MaxReadRequestLength is recorded as its SHA-256 digest, and a value that is not an RFC 3339 instant is recorded with a Warning Event and starts nothing. |
| `status.lastSuccessfulReconciliation` | `string` | LastSuccessfulReconciliation is when it last completed a cycle with nothing left to do. |
| `status.nextReconciliationTime` | `string` | NextReconciliationTime is the durable earliest time for the next scheduled read-only reconciliation. Event-driven safety work may run sooner. |
| `status.observedGeneration` | `integer` | ObservedGeneration is the spec generation this status describes. |
| `status.pendingBindingRetirement` | `object` | PendingBindingRetirement is the cleanup an execution-binding rotation still owes the epoch it replaced. The status write that installs the new epoch writes it, and it is removed once nothing in it is left. Another rotation waits until it is gone. |
| `status.pendingBindingRetirement.job` | `object` | Job is the Job the retired epoch's claim dispatched, while its cleanup is still to be scheduled. |
| `status.pendingBindingRetirement.job.name` | `string`, required | Name is the Job's deterministic name. |
| `status.pendingBindingRetirement.job.operation` | `string`, required, one of `Resolve`, `Verify`, `Observe`, `Plan`, `Apply` | Operation is the claim that dispatched the Job. |
| `status.pendingBindingRetirement.job.uid` | `string` | UID is the Job's UID once it is known. It is absent while a create the retired claim started may still commit; the controller adopts it from a Job under Name that carries the claim's exact envelope. |
| `status.pendingBindingRetirement.plan` | `object` | Plan is the retired epoch's plan, while approvals that name it are still to be marked stale. |
| `status.pendingBindingRetirement.plan.fingerprint` | `string`, required | Fingerprint is its approval identity. |
| `status.pendingBindingRetirement.plan.name` | `string`, required | Name of the PtahSchemaPlan. |
| `status.pendingBindingRetirement.plan.uid` | `string`, required | UID it had. |
| `status.pendingBindingRetirement.retiredEpoch` | `string`, required | RetiredEpoch is the epoch the rotation replaced. The plan and the Job this record names belong to it, and the controller touches a Job only when the Job carries this epoch. |
| `status.pendingLockRelease` | `object` | PendingLockRelease keeps the exact Lease owner and epoch durable until an idempotent release succeeds. It closes the manager-crash window between a terminal status transition and clearing the owner-neutral Lease. |
| `status.pendingLockRelease.coordinationDigest` | `string`, required | CoordinationDigest is the realm whose lock is still to be released. |
| `status.pendingLockRelease.leaseDurationSeconds` | `integer`, required | LeaseDurationSeconds is how long it was taken for. |
| `status.pendingLockRelease.leaseEpoch` | `string`, required | LeaseEpoch identifies that acquisition, so a release cannot free a lock somebody else acquired in the meantime. |
| `status.pendingLockRelease.operationID` | `string`, required | OperationID is the operation that took it. |
| `status.pendingObservation` | `object` | PendingObservation is durable proof work created after an Apply Job may have mutated the database. It is independent of Phase so retries and suspension cannot accidentally permit another mutation first. |
| `status.pendingObservation.admissionSnapshot` | `object` | AdmissionSnapshot retains the exact pre-admission Pod template identity after ActiveOperation is cleared. Apply Job cleanup after an execution-binding change fails closed when this evidence is absent. |
| `status.pendingObservation.admissionSnapshot.alwaysPullImagesEnabled` | `boolean`, required | AlwaysPullImagesEnabled records whether kube-apiserver runs the AlwaysPullImages admission plugin, which rewrites every imagePullPolicy to Always. |
| `status.pendingObservation.admissionSnapshot.defaultNotReadyTolerationSeconds` | `integer`, required | DefaultNotReadyTolerationSeconds is that plugin's not-ready value. |
| `status.pendingObservation.admissionSnapshot.defaultTolerationsEnabled` | `boolean`, required | DefaultTolerationsEnabled records whether kube-apiserver runs the DefaultTolerationSeconds admission plugin. It and the two values below say what that plugin does, so a toleration the Pod did not ask for is recognized rather than refused. |
| `status.pendingObservation.admissionSnapshot.defaultUnreachableTolerationSeconds` | `integer`, required | DefaultUnreachableTolerationSeconds is that plugin's unreachable value. |
| `status.pendingObservation.admissionSnapshot.digest` | `string`, required | Digest covers this whole snapshot, so a Pod can be checked against it without re-reading the cluster objects it describes. |
| `status.pendingObservation.admissionSnapshot.extendedResourceTolerationEnabled` | `boolean`, required | ExtendedResourceTolerationEnabled records whether kube-apiserver runs the ExtendedResourceToleration admission plugin, which adds a toleration per extended resource a Pod requests. |
| `status.pendingObservation.admissionSnapshot.limitRanges` | `[]object` | LimitRanges are the namespace defaults that would be applied to the Pod. |
| `status.pendingObservation.admissionSnapshot.limitRanges[].defaultLimits` | `object` | DefaultLimits are the limits it would add. |
| `status.pendingObservation.admissionSnapshot.limitRanges[].defaultRequests` | `object` | DefaultRequests are the requests it would add to a container that asks for none. |
| `status.pendingObservation.admissionSnapshot.limitRanges[].object` | `object`, required | Object is the LimitRange this was read from. |
| `status.pendingObservation.admissionSnapshot.limitRanges[].object.name` | `string`, required | Name of the cluster object this snapshot was read from. |
| `status.pendingObservation.admissionSnapshot.limitRanges[].object.resourceVersion` | `string`, required | ResourceVersion is opaque, but bounded here so hostile metadata cannot make the status object grow without limit. |
| `status.pendingObservation.admissionSnapshot.limitRanges[].object.uid` | `string`, required | UID it had, so a recreated object is a different one. |
| `status.pendingObservation.admissionSnapshot.priorityClass` | `object`, required | PriorityClass is the scheduling priority it resolved to. |
| `status.pendingObservation.admissionSnapshot.priorityClass.name` | `string` | Name is that class, as the Pod requests it. |
| `status.pendingObservation.admissionSnapshot.priorityClass.object` | `object` | Object is the PriorityClass this was read from, where a class was named. |
| `status.pendingObservation.admissionSnapshot.priorityClass.object.name` | `string`, required | Name of the cluster object this snapshot was read from. |
| `status.pendingObservation.admissionSnapshot.priorityClass.object.resourceVersion` | `string`, required | ResourceVersion is opaque, but bounded here so hostile metadata cannot make the status object grow without limit. |
| `status.pendingObservation.admissionSnapshot.priorityClass.object.uid` | `string`, required | UID it had, so a recreated object is a different one. |
| `status.pendingObservation.admissionSnapshot.priorityClass.preemptionPolicy` | `string`, one of `Never`, `PreemptLowerPriority` | PreemptionPolicy is what that class says about preempting others. |
| `status.pendingObservation.admissionSnapshot.priorityClass.value` | `integer`, required | Value is the priority it resolved to. |
| `status.pendingObservation.admissionSnapshot.runtimeClass` | `object` | RuntimeClass is the container runtime it resolved to, where one is named. |
| `status.pendingObservation.admissionSnapshot.runtimeClass.handler` | `string`, required | Handler is the runtime handler it names. |
| `status.pendingObservation.admissionSnapshot.runtimeClass.nodeSelector` | `object` | NodeSelector is the scheduling the class forces. |
| `status.pendingObservation.admissionSnapshot.runtimeClass.object` | `object`, required | Object is the RuntimeClass this was read from, by name and UID. |
| `status.pendingObservation.admissionSnapshot.runtimeClass.object.name` | `string`, required | Name of the cluster object this snapshot was read from. |
| `status.pendingObservation.admissionSnapshot.runtimeClass.object.resourceVersion` | `string`, required | ResourceVersion is opaque, but bounded here so hostile metadata cannot make the status object grow without limit. |
| `status.pendingObservation.admissionSnapshot.runtimeClass.object.uid` | `string`, required | UID it had, so a recreated object is a different one. |
| `status.pendingObservation.admissionSnapshot.runtimeClass.overhead` | `object` | Overhead is the per-Pod resource overhead the class adds. |
| `status.pendingObservation.admissionSnapshot.runtimeClass.overheadDefined` | `boolean` | OverheadDefined distinguishes an absent RuntimeClass overhead stanza from a present but empty one; Kubernetes admission preserves that distinction. OverheadDefined separates a class with no overhead from one whose overhead is zero. |
| `status.pendingObservation.admissionSnapshot.runtimeClass.tolerations` | `[]object` | Tolerations are the tolerations it adds. |
| `status.pendingObservation.admissionSnapshot.runtimeClass.tolerations[].effect` | `string` | Effect indicates the taint effect to match. Empty means match all taint effects. When specified, allowed values are NoSchedule, PreferNoSchedule and NoExecute. |
| `status.pendingObservation.admissionSnapshot.runtimeClass.tolerations[].key` | `string` | Key is the taint key that the toleration applies to. Empty means match all taint keys. If the key is empty, operator must be Exists; this combination means to match all values and all keys. |
| `status.pendingObservation.admissionSnapshot.runtimeClass.tolerations[].operator` | `string` | Operator represents a key's relationship to the value. Valid operators are Exists, Equal, Lt, and Gt. Defaults to Equal. Exists is equivalent to wildcard for value, so that a pod can tolerate all taints of a particular category. Lt and Gt perform numeric comparisons (requires feature gate TaintTolerationComparisonOperators). |
| `status.pendingObservation.admissionSnapshot.runtimeClass.tolerations[].tolerationSeconds` | `integer` | TolerationSeconds represents the period of time the toleration (which must be of effect NoExecute, otherwise this field is ignored) tolerates the taint. By default, it is not set, which means tolerate the taint forever (do not evict). Zero and negative values will be treated as 0 (evict immediately) by the system. |
| `status.pendingObservation.admissionSnapshot.runtimeClass.tolerations[].value` | `string` | Value is the taint value the toleration matches to. If the operator is Exists, the value should be empty, otherwise just a regular string. |
| `status.pendingObservation.admissionSnapshot.serviceAccount` | `object`, required | ServiceAccount is the identity the Pod runs as, as it resolved. |
| `status.pendingObservation.admissionSnapshot.serviceAccount.imagePullSecrets` | `[]object` | ImagePullSecrets are the pull Secrets it contributes to the Pod. |
| `status.pendingObservation.admissionSnapshot.serviceAccount.imagePullSecrets[].name` | `string`, default `` | Name of the referent. This field is effectively required, but due to backwards compatibility is allowed to be empty. Instances of this type with an empty value here are almost certainly wrong. More info: https://kubernetes.io/docs/concepts/overview/working-with-objects/names/#names |
| `status.pendingObservation.admissionSnapshot.serviceAccount.object` | `object`, required | Object is the ServiceAccount the Pod runs as. |
| `status.pendingObservation.admissionSnapshot.serviceAccount.object.name` | `string`, required | Name of the cluster object this snapshot was read from. |
| `status.pendingObservation.admissionSnapshot.serviceAccount.object.resourceVersion` | `string`, required | ResourceVersion is opaque, but bounded here so hostile metadata cannot make the status object grow without limit. |
| `status.pendingObservation.admissionSnapshot.serviceAccount.object.uid` | `string`, required | UID it had, so a recreated object is a different one. |
| `status.pendingObservation.admissionSnapshot.templateDigest` | `string`, required | TemplateDigest binds the canonical, API-defaulted pre-admission Job Pod template. The self-referential snapshot annotation and four exact API-server-generated Job identity labels are omitted and validated separately against the current Job name and UID. TemplateDigest covers the Pod template the operator asked for, before the cluster's own admission had a chance to change it. |
| `status.pendingObservation.admissionSnapshot.version` | `string`, required, one of `v1` | Version is the snapshot format this record was written in. |
| `status.pendingObservation.applyFailure` | `object` | ApplyFailure is the statement the apply stopped at, as the run's own report named it. It is absent when the run named none: it succeeded, it stopped before a statement was sent or at the commit after them, or its report could not be read. An apply that names one is OutcomeUnknown all the same: where it stopped does not say what the database kept. |
| `status.pendingObservation.applyFailure.errorNumber` | `integer` | ErrorNumber is MySQL's own error number, zero on every other protocol. |
| `status.pendingObservation.applyFailure.sqlState` | `string` | SQLState is the SQLSTATE the database answered with, empty when it gave none. |
| `status.pendingObservation.applyFailure.statement` | `integer`, required | Statement is the position of the failed statement in the plan, counting from one. |
| `status.pendingObservation.applyFailure.statements` | `integer`, required | Statements is how many statements the plan has. |
| `status.pendingObservation.applyGeneration` | `integer`, required | ApplyGeneration is the spec generation the apply was dispatched for, so a newer desired state does not inherit this proof. |
| `status.pendingObservation.applyJobName` | `string` | ApplyJobName and ApplyJobUID identify the Kubernetes Job independently of mutable labels so every exact-owner Pod can be tracked until the immutable execution horizon has elapsed. |
| `status.pendingObservation.applyJobUID` | `string` | ApplyJobUID is that Job's UID. |
| `status.pendingObservation.applyOperationID` | `string`, required | ApplyOperationID is the apply attempt this proof belongs to. |
| `status.pendingObservation.applyPodCount` | `integer` | ApplyPodCount is how many of them there were. |
| `status.pendingObservation.applyPodUIDs` | `[]string` | ApplyPodUIDs and ApplyPodCount preserve the terminal Pod evidence seen at the mutation boundary. More than one Pod always forces outcome-unknown proof even for a one-shot Job. |
| `status.pendingObservation.connectTimeout` | `string` | ConnectTimeout is the connect timeout the proof is dispatched with. |
| `status.pendingObservation.coordinationDigest` | `string`, required | CoordinationDigest is the realm the apply held, kept so the proof runs under the same lock rather than racing somebody else's turn. |
| `status.pendingObservation.dev` | `object` | Dev is the scratch database the proof may use. |
| `status.pendingObservation.dev.urlFrom` | `object` | URLFrom names the Secret key holding this database's connection URL. Exactly one of urlFrom and urlFromSecretProviderClass is set. |
| `status.pendingObservation.dev.urlFrom.key` | `string`, required | The key of the secret to select from. Must be a valid secret key. |
| `status.pendingObservation.dev.urlFrom.name` | `string`, default `` | Name of the referent. This field is effectively required, but due to backwards compatibility is allowed to be empty. Instances of this type with an empty value here are almost certainly wrong. More info: https://kubernetes.io/docs/concepts/overview/working-with-objects/names/#names |
| `status.pendingObservation.dev.urlFrom.optional` | `boolean` | Specify whether the Secret or its key must be defined |
| `status.pendingObservation.dev.urlFromSecretProviderClass` | `object` | URLFromSecretProviderClass names the SecretProviderClass object holding this database's connection URL, as the target's urlFromSecretProviderClass does. Exactly one of urlFrom and urlFromSecretProviderClass is set. |
| `status.pendingObservation.dev.urlFromSecretProviderClass.name` | `string`, required | Name is the SecretProviderClass, in this resource's namespace. |
| `status.pendingObservation.dev.urlFromSecretProviderClass.objectName` | `string`, required | ObjectName is the file the class writes the URL to: the objectName, or the alias, the class gives the object. It is one file name, of the characters a Secret key may hold, and not "." or "..", or starting with "..". A name the class does not write leaves no file, and the operation that reads the URL stops and names the class and the object. |
| `status.pendingObservation.dispatchedBy` | `object` | DispatchedBy is the manager that built and dispatched the Apply Job, read from the Job's Pod template when the Apply was harvested, and carried into status.applied when the proof completes. It is absent when the Apply was settled without its Job. |
| `status.pendingObservation.dispatchedBy.controllerImage` | `string`, required | ControllerImage is the digest-pinned manager image. |
| `status.pendingObservation.dispatchedBy.controllerRevision` | `string`, required | ControllerRevision is the source revision the manager was built from. |
| `status.pendingObservation.dispatchedBy.runnerImage` | `string`, required | RunnerImage is the digest-pinned runner image the manager installed in the task Pod. |
| `status.pendingObservation.driftSeverity` | `string` | DriftSeverity is the severity the proof reads at. |
| `status.pendingObservation.exclude` | `[]string` | Exclude is the managed scope the apply was computed under. |
| `status.pendingObservation.leaseDurationSeconds` | `integer`, required | LeaseDurationSeconds is the immutable duration claimed for the Apply operation. The same holder remains active through convergence proof. |
| `status.pendingObservation.leaseEpoch` | `string` | LeaseEpoch identifies the uninterrupted database-realm lock acquisition carried from Apply through its complete read-only convergence proof. |
| `status.pendingObservation.lockTimeout` | `string` | LockTimeout is the database lock timeout it is dispatched with. |
| `status.pendingObservation.observeAfter` | `string` | ObserveAfter delays proof when the Kubernetes Job identity or create result is uncertain. Until this time, the original mutating Pod could still be within its immutable active deadline. |
| `status.pendingObservation.outcome` | `string`, required, one of `ApplySucceeded`, `OutcomeUnknown` | Outcome is what is known about the apply this proof is for: that it succeeded, or that nobody can say. |
| `status.pendingObservation.plan` | `object`, required | Plan is the plan the apply carried out, kept here after the active operation is cleared so the proof knows what it is proving. Its manager fields name the manager that published it. |
| `status.pendingObservation.plan.actualStateFingerprint` | `string`, required | ActualStateFingerprint is the observed state it was planned from. |
| `status.pendingObservation.plan.approval` | `object` | Approval is the decision that authorized this plan, where one was made. |
| `status.pendingObservation.plan.approval.approvedAt` | `string`, required | ApprovedAt is when the decision was stamped. |
| `status.pendingObservation.plan.approval.approver` | `object`, required | Approver is who the API server authenticated. |
| `status.pendingObservation.plan.approval.approver.groups` | `[]string` | Groups the authenticated user belonged to at that moment. |
| `status.pendingObservation.plan.approval.approver.uid` | `string` | UID of that user, where the authenticator provides one. |
| `status.pendingObservation.plan.approval.approver.username` | `string`, required | Username the API server authenticated the request as. |
| `status.pendingObservation.plan.approval.name` | `string`, required | Name of the approval that authorized the apply. |
| `status.pendingObservation.plan.approval.uid` | `string`, required | UID it had, so a recreated approval is not read as the same decision. |
| `status.pendingObservation.plan.artifactDigest` | `string` | ArtifactDigest is the OCI artifact the plan was computed from. A plan computed from another source binds source instead. |
| `status.pendingObservation.plan.contentDigest` | `string`, required | ContentDigest is the digest of the plan bytes. |
| `status.pendingObservation.plan.controllerImage` | `string`, required | ControllerImage is the digest-pinned manager that published it, recorded and not bound. |
| `status.pendingObservation.plan.controllerRevision` | `string`, required | ControllerRevision is that manager's revision. |
| `status.pendingObservation.plan.controllerStateVersion` | `integer`, required | ControllerStateVersion is the state semantics it writes. |
| `status.pendingObservation.plan.coordinationDigest` | `string`, required | CoordinationDigest is the database realm it takes its turn in. |
| `status.pendingObservation.plan.createdAt` | `string`, required | CreatedAt is the plan object's own creation time, copied like every other field here, so an audit of this record and of the plan it names cannot disagree about when the plan came into being. |
| `status.pendingObservation.plan.desiredStateFingerprint` | `string`, required | DesiredStateFingerprint is the state the artifact declared. |
| `status.pendingObservation.plan.destructive` | `boolean`, required | Destructive says the plan drops or rewrites something. |
| `status.pendingObservation.plan.executionBindingID` | `string`, required | ExecutionBindingID is the execution epoch it belongs to. |
| `status.pendingObservation.plan.executorImage` | `string`, required | ExecutorImage is the digest-pinned image that ran it. |
| `status.pendingObservation.plan.fingerprint` | `string`, required | Fingerprint is the plan's complete approval identity, and the fields below are that identity spelled out. They are copied here so a reader -- and an audit -- can see what is waiting without fetching the plan. |
| `status.pendingObservation.plan.name` | `string`, required | Name of the PtahSchemaPlan this record is about. |
| `status.pendingObservation.plan.policyFingerprint` | `string`, required | PolicyFingerprint is the spec.policy it was computed under. |
| `status.pendingObservation.plan.privilegeChanges` | `[]string` | PrivilegeChanges names the kinds of authority the plan changes, as the plan records them. Any entry means an approval is required even when spec.policy.apply is Always. |
| `status.pendingObservation.plan.ptahVersion` | `string`, required | PtahVersion is the Ptah build that computed the plan. |
| `status.pendingObservation.plan.runnerImage` | `string`, required | RunnerImage is the runner image of the manager that published it, recorded and not bound. |
| `status.pendingObservation.plan.runnerProtocolVersion` | `integer`, required | RunnerProtocolVersion is the runner protocol the plan binds. |
| `status.pendingObservation.plan.source` | `object` | Source is the source a plan computed from a ConfigMap, Git, HTTPS or S3 source binds in place of artifactDigest. |
| `status.pendingObservation.plan.source.contentDigest` | `string`, required | ContentDigest is the content digest of the files the plan was computed from. |
| `status.pendingObservation.plan.source.kind` | `string`, required, one of `ConfigMap`, `Git`, `HTTPS`, `S3` | Kind of source the plan was computed from. |
| `status.pendingObservation.plan.source.policy` | `object` | Policy is the source policy the source was checked against, when the resource names one. |
| `status.pendingObservation.plan.source.policy.digest` | `string`, required | Digest is "sha256:" and the SHA-256 of the policy document. |
| `status.pendingObservation.plan.source.policy.uid` | `string`, required | UID of the policy ConfigMap. Another ConfigMap under the same name is another policy. |
| `status.pendingObservation.plan.source.revision` | `string`, required | Revision is the source object the files were read from. For a ConfigMap it is the ConfigMap's UID: an edit to a key the source does not select keeps the plan, while another ConfigMap, or the same name deleted and created again, retires it even when the files match. For Git it is "sha256:" and the SHA-256 of the repository URL and the selected path, joined by a newline: another repository or another path retires the plan even when the files match, while a commit that leaves the selected files as they were keeps it, as an edit to an unselected key keeps a ConfigMap's. For HTTPS it is "sha256:" and the SHA-256 of the URL and the selected path, joined by a newline, and never the download digest: an archive published again as other bytes keeps the plan once the spec names its digest, if the selected files did not change. For S3 it is "sha256:" and the SHA-256 of the endpoint's authority, the bucket, the key and the selected path, joined by newlines, and never the object digest, the version or the region. |
| `status.pendingObservation.plan.statementCount` | `integer`, required | StatementCount is how many statements it holds. The statements themselves are not here: read them with kubectl ptah plan. |
| `status.pendingObservation.plan.targetIdentityDigest` | `string`, required | TargetIdentityDigest is the database it was computed against. |
| `status.pendingObservation.plan.uid` | `string`, required | UID it had when this record was written. |
| `status.pendingObservation.plan.verificationPolicyDigest` | `string` | VerificationPolicyDigest is that policy's content at the time. |
| `status.pendingObservation.plan.verificationPolicyUID` | `string` | VerificationPolicyUID is the policy object that accepted the artifact, for an OCI plan. |
| `status.pendingObservation.planRequired` | `boolean` | PlanRequired records that the raw drift read completed and the same immutable proof inputs now require authoritative managed-scope planning. |
| `status.pendingObservation.protectedTables` | `[]string` | ProtectedTables is the fence the in-flight plan was computed under. A policy edit while a plan is pending must not let it execute against a fence it never saw. |
| `status.pendingObservation.source` | `object`, required | Source is the artifact access the proof needs to re-read the desired state. It holds Kubernetes selectors, never Secret contents. |
| `status.pendingObservation.source.digest` | `string` | Digest is that digest on its own. |
| `status.pendingObservation.source.git` | `object` | Git is the commit a Git source resolved to, where to fetch it from, and the content it must give. |
| `status.pendingObservation.source.git.authFrom` | `object` | AuthFrom names the credential Secret. It is a selector, never the credential. |
| `status.pendingObservation.source.git.authFrom.name` | `string`, required | Name of the Secret, in this resource's namespace. |
| `status.pendingObservation.source.git.commit` | `string`, required | Commit is the full id of the commit. |
| `status.pendingObservation.source.git.contentDigest` | `string`, required | ContentDigest is the content digest of the selected files. |
| `status.pendingObservation.source.git.path` | `string`, required | Path is what the commit's tree selects. |
| `status.pendingObservation.source.git.ref` | `object`, required | Ref is the branch or tag that named the commit when it resolved, or the commit itself. A fetch reads the commit by the ref while the ref still points at it. |
| `status.pendingObservation.source.git.ref.branch` | `string` | Branch is read at its tip, again at every interval. |
| `status.pendingObservation.source.git.ref.commit` | `string` | Commit is one commit, by its full 40-character id, which Ptah asks the server for by that id. Unless a branch or tag points at it, Ptah asks only a server that says it gives commits by id; on any other, Resolve refuses the commit once its branch moves past it. A tag holds one commit on every server. |
| `status.pendingObservation.source.git.ref.tag` | `string` | Tag is read at the commit it names, again at every interval. |
| `status.pendingObservation.source.git.transport` | `object` | Transport pins the server. |
| `status.pendingObservation.source.git.transport.caFrom` | `object` | CAFrom selects the only roots an https:// server's certificate may chain to. With authFrom, its Secret must hold caSHA256 with the selected bytes' digest, and an https:// source whose Secret holds caSHA256 is refused without it. |
| `status.pendingObservation.source.git.transport.caFrom.key` | `string`, required | The key to select from the ConfigMap's Data field. Keys in the BinaryData field are not currently propagated to container env vars. |
| `status.pendingObservation.source.git.transport.caFrom.name` | `string`, default `` | Name of the referent. This field is effectively required, but due to backwards compatibility is allowed to be empty. Instances of this type with an empty value here are almost certainly wrong. More info: https://kubernetes.io/docs/concepts/overview/working-with-objects/names/#names |
| `status.pendingObservation.source.git.transport.caFrom.optional` | `boolean` | Specify whether the ConfigMap or its key must be defined |
| `status.pendingObservation.source.git.transport.knownHostsFrom` | `object` | KnownHostsFrom selects the host keys an ssh:// server may present; a fetch never trusts a key on first use. With authFrom, its Secret must hold knownHostsSHA256 with the selected bytes' digest. |
| `status.pendingObservation.source.git.transport.knownHostsFrom.key` | `string`, required | The key to select from the ConfigMap's Data field. Keys in the BinaryData field are not currently propagated to container env vars. |
| `status.pendingObservation.source.git.transport.knownHostsFrom.name` | `string`, default `` | Name of the referent. This field is effectively required, but due to backwards compatibility is allowed to be empty. Instances of this type with an empty value here are almost certainly wrong. More info: https://kubernetes.io/docs/concepts/overview/working-with-objects/names/#names |
| `status.pendingObservation.source.git.transport.knownHostsFrom.optional` | `boolean` | Specify whether the ConfigMap or its key must be defined |
| `status.pendingObservation.source.git.url` | `string`, required | URL of the repository. |
| `status.pendingObservation.source.https` | `object` | HTTPS is the download an HTTPS source resolved, where to fetch it from, and the content it must give. |
| `status.pendingObservation.source.https.authFrom` | `object` | AuthFrom names the credential Secret. It is a selector, never the credential. |
| `status.pendingObservation.source.https.authFrom.name` | `string`, required | Name of the Secret, in this resource's namespace. |
| `status.pendingObservation.source.https.contentDigest` | `string`, required | ContentDigest is the content digest of the selected files. |
| `status.pendingObservation.source.https.digest` | `string`, required | Digest is the SHA-256 of the bytes the URL served. |
| `status.pendingObservation.source.https.format` | `string`, required, one of `File`, `TarGzip`, `Zip` | Format says how the download carries the files. |
| `status.pendingObservation.source.https.path` | `string`, required | Path is what the download selects. |
| `status.pendingObservation.source.https.transport` | `object` | Transport pins the server. |
| `status.pendingObservation.source.https.transport.caFrom` | `object` | CAFrom selects the only roots the server's certificate may chain to. With authFrom, its Secret must hold caSHA256 with the selected bytes' digest, and a source whose Secret holds caSHA256 is refused without it. |
| `status.pendingObservation.source.https.transport.caFrom.key` | `string`, required | The key to select from the ConfigMap's Data field. Keys in the BinaryData field are not currently propagated to container env vars. |
| `status.pendingObservation.source.https.transport.caFrom.name` | `string`, default `` | Name of the referent. This field is effectively required, but due to backwards compatibility is allowed to be empty. Instances of this type with an empty value here are almost certainly wrong. More info: https://kubernetes.io/docs/concepts/overview/working-with-objects/names/#names |
| `status.pendingObservation.source.https.transport.caFrom.optional` | `boolean` | Specify whether the ConfigMap or its key must be defined |
| `status.pendingObservation.source.https.url` | `string`, required | URL of the download. |
| `status.pendingObservation.source.registryAuthFrom` | `object` | RegistryAuthFrom names the Secret an operation Pod reads the registry credential from. It is a selector, never the credential. |
| `status.pendingObservation.source.registryAuthFrom.dockerConfigJSONKey` | `string`, default `.dockerconfigjson` | DockerConfigJSONKey is the Secret key holding a Docker config document. |
| `status.pendingObservation.source.registryAuthFrom.mode` | `string`, one of `Environment`, `DockerConfigJSON`, default `Environment` | Mode says how the credential reaches the executor: as environment variables, or as a Docker config file. |
| `status.pendingObservation.source.registryAuthFrom.name` | `string`, required | Name of the Secret the registry credential is read from. The manager never reads it; the operation Pod does. |
| `status.pendingObservation.source.registryAuthFrom.passwordKey` | `string`, default `password` | PasswordKey is the Secret key holding the password. |
| `status.pendingObservation.source.registryAuthFrom.tokenKey` | `string`, default `token` | TokenKey is the Secret key holding a bearer token, where one is used instead of a username and password. |
| `status.pendingObservation.source.registryAuthFrom.usernameKey` | `string`, default `username` | Environment mode supports username/password or an identity token. Keys are optional so a single Secret shape can use either credential form. UsernameKey is the Secret key holding the username. |
| `status.pendingObservation.source.resolvedReference` | `string` | ResolvedReference is the artifact with its tag replaced by a digest. |
| `status.pendingObservation.source.s3` | `object` | S3 is the object version an S3 source resolved, where to fetch it from, and the content it must give. |
| `status.pendingObservation.source.s3.authFrom` | `object` | AuthFrom names the credential Secret. It is a selector, never the credential. |
| `status.pendingObservation.source.s3.authFrom.name` | `string`, required | Name of the Secret, in this resource's namespace. |
| `status.pendingObservation.source.s3.bucket` | `string`, required | Bucket is the bucket's name. |
| `status.pendingObservation.source.s3.contentDigest` | `string`, required | ContentDigest is the content digest of the selected files. |
| `status.pendingObservation.source.s3.digest` | `string`, required | Digest is the SHA-256 of the bytes GetObject returned. |
| `status.pendingObservation.source.s3.endpoint` | `string`, required | Endpoint is the S3 API's address. |
| `status.pendingObservation.source.s3.format` | `string`, required, one of `File`, `TarGzip`, `Zip` | Format says how the object carries the files. |
| `status.pendingObservation.source.s3.key` | `string`, required | Key is the object's key. |
| `status.pendingObservation.source.s3.path` | `string`, required | Path is what the object selects. |
| `status.pendingObservation.source.s3.region` | `string`, required | Region is the region a request is signed for. |
| `status.pendingObservation.source.s3.transport` | `object` | Transport pins the endpoint. |
| `status.pendingObservation.source.s3.transport.caFrom` | `object` | CAFrom selects the only roots the endpoint's certificate may chain to. With authFrom, its Secret must hold caSHA256 with the selected bytes' digest, and a source whose Secret holds caSHA256 is refused without it. |
| `status.pendingObservation.source.s3.transport.caFrom.key` | `string`, required | The key to select from the ConfigMap's Data field. Keys in the BinaryData field are not currently propagated to container env vars. |
| `status.pendingObservation.source.s3.transport.caFrom.name` | `string`, default `` | Name of the referent. This field is effectively required, but due to backwards compatibility is allowed to be empty. Instances of this type with an empty value here are almost certainly wrong. More info: https://kubernetes.io/docs/concepts/overview/working-with-objects/names/#names |
| `status.pendingObservation.source.s3.transport.caFrom.optional` | `boolean` | Specify whether the ConfigMap or its key must be defined |
| `status.pendingObservation.source.s3.versionId` | `string` | VersionID is the version every operation reads: the one the spec named, or the one the server served the resolution. A bucket that keeps no versions leaves it empty. |
| `status.pendingObservation.source.snapshot` | `object` | Snapshot is the immutable ConfigMap a ConfigMap source's files were copied into, and the content it must hold. |
| `status.pendingObservation.source.snapshot.contentDigest` | `string`, required | ContentDigest is the content digest of the selected files: the SHA-256 of a manifest with one line per file, sorted by path, naming the file's SHA-256, its size and its path. |
| `status.pendingObservation.source.snapshot.name` | `string`, required | Name of the snapshot ConfigMap, in the resource's namespace. |
| `status.pendingObservation.source.snapshot.schemaFile` | `string` | SchemaFile is the path, inside the snapshot, of the one file a schema reads. A migration reads the whole directory and leaves it empty. |
| `status.pendingObservation.source.snapshot.uid` | `string`, required | UID the snapshot had when it was bound. A snapshot deleted and written again under the same name is another object. |
| `status.pendingObservation.source.transport` | `object` | Transport is how the registry is reached: plain HTTP, a custom CA. |
| `status.pendingObservation.source.transport.caFrom` | `object` | CAFrom selects a custom CA bundle. When registryAuthFrom is present, that same Secret must contain caSHA256 with the exact lowercase SHA-256 digest of the selected bytes, and an HTTPS source whose Secret holds caSHA256 is refused without it. |
| `status.pendingObservation.source.transport.caFrom.key` | `string`, required | The key to select from the ConfigMap's Data field. Keys in the BinaryData field are not currently propagated to container env vars. |
| `status.pendingObservation.source.transport.caFrom.name` | `string`, default `` | Name of the referent. This field is effectively required, but due to backwards compatibility is allowed to be empty. Instances of this type with an empty value here are almost certainly wrong. More info: https://kubernetes.io/docs/concepts/overview/working-with-objects/names/#names |
| `status.pendingObservation.source.transport.caFrom.optional` | `boolean` | Specify whether the ConfigMap or its key must be defined |
| `status.pendingObservation.source.transport.plainHTTP` | `boolean`, default `false` | PlainHTTP is intended only for explicitly trusted test or air-gapped networks. HTTPS remains the default. When registryAuthFrom is present, its Secret must also contain allowPlainHTTP with the exact value "true". |
| `status.pendingObservation.target` | `object`, required | Target is the key-free binding the proof reads the database through. |
| `status.pendingObservation.target.engine` | `string`, required | Engine is the database this binding speaks. |
| `status.pendingObservation.target.urlFrom` | `object` | URLFrom is the Secret key the operation Pod reads the URL from, when the URL comes from a Secret. |
| `status.pendingObservation.target.urlFrom.key` | `string`, required | The key of the secret to select from. Must be a valid secret key. |
| `status.pendingObservation.target.urlFrom.name` | `string`, default `` | Name of the referent. This field is effectively required, but due to backwards compatibility is allowed to be empty. Instances of this type with an empty value here are almost certainly wrong. More info: https://kubernetes.io/docs/concepts/overview/working-with-objects/names/#names |
| `status.pendingObservation.target.urlFrom.optional` | `boolean` | Specify whether the Secret or its key must be defined |
| `status.pendingObservation.target.urlFromSecretProviderClass` | `object` | URLFromSecretProviderClass is the SecretProviderClass object the operation Pod reads the URL from, when the URL comes from one. |
| `status.pendingObservation.target.urlFromSecretProviderClass.name` | `string`, required | Name is the SecretProviderClass, in this resource's namespace. |
| `status.pendingObservation.target.urlFromSecretProviderClass.objectName` | `string`, required | ObjectName is the file the class writes the URL to: the objectName, or the alias, the class gives the object. It is one file name, of the characters a Secret key may hold, and not "." or "..", or starting with "..". A name the class does not write leaves no file, and the operation that reads the URL stops and names the class and the object. |
| `status.phase` | `string`, one of `Pending`, `Resolving`, `Verifying`, `Observing`, `Planning`, `ReadyToApply`, `AwaitingApproval`, `Blocked`, `Applying`, `VerifyingConvergence`, `InSync`, `Suspended`, `Failed` | Phase is where the resource stands, as one word for a reader. The conditions below are what a decision reads: a resource legitimately passes through several phases while one refusal stays true. |
| `status.plan` | `object` | Plan is the published plan waiting to run, where there is one. |
| `status.plan.actualStateFingerprint` | `string`, required | ActualStateFingerprint is the observed state it was planned from. |
| `status.plan.approval` | `object` | Approval is the decision that authorized this plan, where one was made. |
| `status.plan.approval.approvedAt` | `string`, required | ApprovedAt is when the decision was stamped. |
| `status.plan.approval.approver` | `object`, required | Approver is who the API server authenticated. |
| `status.plan.approval.approver.groups` | `[]string` | Groups the authenticated user belonged to at that moment. |
| `status.plan.approval.approver.uid` | `string` | UID of that user, where the authenticator provides one. |
| `status.plan.approval.approver.username` | `string`, required | Username the API server authenticated the request as. |
| `status.plan.approval.name` | `string`, required | Name of the approval that authorized the apply. |
| `status.plan.approval.uid` | `string`, required | UID it had, so a recreated approval is not read as the same decision. |
| `status.plan.artifactDigest` | `string` | ArtifactDigest is the OCI artifact the plan was computed from. A plan computed from another source binds source instead. |
| `status.plan.contentDigest` | `string`, required | ContentDigest is the digest of the plan bytes. |
| `status.plan.controllerImage` | `string`, required | ControllerImage is the digest-pinned manager that published it, recorded and not bound. |
| `status.plan.controllerRevision` | `string`, required | ControllerRevision is that manager's revision. |
| `status.plan.controllerStateVersion` | `integer`, required | ControllerStateVersion is the state semantics it writes. |
| `status.plan.coordinationDigest` | `string`, required | CoordinationDigest is the database realm it takes its turn in. |
| `status.plan.createdAt` | `string`, required | CreatedAt is the plan object's own creation time, copied like every other field here, so an audit of this record and of the plan it names cannot disagree about when the plan came into being. |
| `status.plan.desiredStateFingerprint` | `string`, required | DesiredStateFingerprint is the state the artifact declared. |
| `status.plan.destructive` | `boolean`, required | Destructive says the plan drops or rewrites something. |
| `status.plan.executionBindingID` | `string`, required | ExecutionBindingID is the execution epoch it belongs to. |
| `status.plan.executorImage` | `string`, required | ExecutorImage is the digest-pinned image that ran it. |
| `status.plan.fingerprint` | `string`, required | Fingerprint is the plan's complete approval identity, and the fields below are that identity spelled out. They are copied here so a reader -- and an audit -- can see what is waiting without fetching the plan. |
| `status.plan.name` | `string`, required | Name of the PtahSchemaPlan this record is about. |
| `status.plan.policyFingerprint` | `string`, required | PolicyFingerprint is the spec.policy it was computed under. |
| `status.plan.privilegeChanges` | `[]string` | PrivilegeChanges names the kinds of authority the plan changes, as the plan records them. Any entry means an approval is required even when spec.policy.apply is Always. |
| `status.plan.ptahVersion` | `string`, required | PtahVersion is the Ptah build that computed the plan. |
| `status.plan.runnerImage` | `string`, required | RunnerImage is the runner image of the manager that published it, recorded and not bound. |
| `status.plan.runnerProtocolVersion` | `integer`, required | RunnerProtocolVersion is the runner protocol the plan binds. |
| `status.plan.source` | `object` | Source is the source a plan computed from a ConfigMap, Git, HTTPS or S3 source binds in place of artifactDigest. |
| `status.plan.source.contentDigest` | `string`, required | ContentDigest is the content digest of the files the plan was computed from. |
| `status.plan.source.kind` | `string`, required, one of `ConfigMap`, `Git`, `HTTPS`, `S3` | Kind of source the plan was computed from. |
| `status.plan.source.policy` | `object` | Policy is the source policy the source was checked against, when the resource names one. |
| `status.plan.source.policy.digest` | `string`, required | Digest is "sha256:" and the SHA-256 of the policy document. |
| `status.plan.source.policy.uid` | `string`, required | UID of the policy ConfigMap. Another ConfigMap under the same name is another policy. |
| `status.plan.source.revision` | `string`, required | Revision is the source object the files were read from. For a ConfigMap it is the ConfigMap's UID: an edit to a key the source does not select keeps the plan, while another ConfigMap, or the same name deleted and created again, retires it even when the files match. For Git it is "sha256:" and the SHA-256 of the repository URL and the selected path, joined by a newline: another repository or another path retires the plan even when the files match, while a commit that leaves the selected files as they were keeps it, as an edit to an unselected key keeps a ConfigMap's. For HTTPS it is "sha256:" and the SHA-256 of the URL and the selected path, joined by a newline, and never the download digest: an archive published again as other bytes keeps the plan once the spec names its digest, if the selected files did not change. For S3 it is "sha256:" and the SHA-256 of the endpoint's authority, the bucket, the key and the selected path, joined by newlines, and never the object digest, the version or the region. |
| `status.plan.statementCount` | `integer`, required | StatementCount is how many statements it holds. The statements themselves are not here: read them with kubectl ptah plan. |
| `status.plan.targetIdentityDigest` | `string`, required | TargetIdentityDigest is the database it was computed against. |
| `status.plan.uid` | `string`, required | UID it had when this record was written. |
| `status.plan.verificationPolicyDigest` | `string` | VerificationPolicyDigest is that policy's content at the time. |
| `status.plan.verificationPolicyUID` | `string` | VerificationPolicyUID is the policy object that accepted the artifact, for an OCI plan. |
| `status.source` | `object` | Source is what the desired artifact resolved and verified to. |
| `status.source.artifactType` | `string` | ArtifactType says which format this is: a declared schema or a versioned migration directory. |
| `status.source.configMap` | `object` | ConfigMap is the source ConfigMap the files were last read from, for a ConfigMap source. A ConfigMap source has no verification policy, so verified stays false; the snapshot below is what later operations read. |
| `status.source.configMap.name` | `string`, required | Name of the ConfigMap. |
| `status.source.configMap.resourceVersion` | `string`, required | ResourceVersion is the version that was read. An edit to a key the source does not select moves it and changes no content. |
| `status.source.configMap.uid` | `string`, required | UID of the ConfigMap. Another ConfigMap under the same name is another source, and retires a plan computed from this one. |
| `status.source.digest` | `string` | Digest is that digest on its own. |
| `status.source.git` | `object` | Git is the commit a Git source last resolved to, and the content digest of the selected files there. A Git source has no verification policy, so verified stays false. |
| `status.source.git.commit` | `string`, required | Commit is the full id of the commit the ref named. |
| `status.source.git.contentDigest` | `string`, required | ContentDigest is the content digest of the selected files at that commit. |
| `status.source.git.path` | `string`, required | Path is what the commit's tree selects. |
| `status.source.git.ref` | `object`, required | Ref is the branch, tag or commit that was resolved. |
| `status.source.git.ref.branch` | `string` | Branch is read at its tip, again at every interval. |
| `status.source.git.ref.commit` | `string` | Commit is one commit, by its full 40-character id, which Ptah asks the server for by that id. Unless a branch or tag points at it, Ptah asks only a server that says it gives commits by id; on any other, Resolve refuses the commit once its branch moves past it. A tag holds one commit on every server. |
| `status.source.git.ref.tag` | `string` | Tag is read at the commit it names, again at every interval. |
| `status.source.git.url` | `string`, required | URL of the repository. |
| `status.source.https` | `object` | HTTPS is the download an HTTPS source last resolved, and the content digest of the selected files in it. An HTTPS source has no verification policy, so verified stays false. |
| `status.source.https.contentDigest` | `string`, required | ContentDigest is the content digest of the selected files. |
| `status.source.https.digest` | `string`, required | Digest is the SHA-256 of the bytes the URL served. |
| `status.source.https.format` | `string`, required, one of `File`, `TarGzip`, `Zip` | Format says how the download carries the files. |
| `status.source.https.path` | `string`, required | Path is what the download selects. |
| `status.source.https.url` | `string`, required | URL of the download. |
| `status.source.mediaType` | `string` | MediaType is the manifest's media type. |
| `status.source.requestedReference` | `string` | RequestedReference is what spec.desired asked for, tag and all. |
| `status.source.resolvedAt` | `string` | ResolvedAt is when the tag was last resolved. |
| `status.source.resolvedReference` | `string` | ResolvedReference is the same artifact with the tag replaced by the digest it resolved to. Every later read uses this. |
| `status.source.s3` | `object` | S3 is the object an S3 source last resolved, the version later operations read, and the content digest of the selected files in it. An S3 source has no verification policy, so verified stays false. |
| `status.source.s3.bucket` | `string`, required | Bucket is the bucket's name. |
| `status.source.s3.contentDigest` | `string`, required | ContentDigest is the content digest of the selected files. |
| `status.source.s3.digest` | `string`, required | Digest is the SHA-256 of the bytes GetObject returned. |
| `status.source.s3.endpoint` | `string`, required | Endpoint is the S3 API's address. |
| `status.source.s3.format` | `string`, required, one of `File`, `TarGzip`, `Zip` | Format says how the object carries the files. |
| `status.source.s3.key` | `string`, required | Key is the object's key. |
| `status.source.s3.path` | `string`, required | Path is what the object selects. |
| `status.source.s3.region` | `string`, required | Region is the region a request is signed for. |
| `status.source.s3.versionId` | `string` | VersionID is the version every later operation reads: the one the spec named, or the one the server served. A bucket that keeps no versions leaves it empty. |
| `status.source.size` | `integer` | Size is the manifest's size in bytes. |
| `status.source.snapshot` | `object` | Snapshot is the immutable copy of the selected files, and their content digest, for a ConfigMap source. |
| `status.source.snapshot.contentDigest` | `string`, required | ContentDigest is the content digest of the selected files: the SHA-256 of a manifest with one line per file, sorted by path, naming the file's SHA-256, its size and its path. |
| `status.source.snapshot.name` | `string`, required | Name of the snapshot ConfigMap, in the resource's namespace. |
| `status.source.snapshot.schemaFile` | `string` | SchemaFile is the path, inside the snapshot, of the one file a schema reads. A migration reads the whole directory and leaves it empty. |
| `status.source.snapshot.uid` | `string`, required | UID the snapshot had when it was bound. A snapshot deleted and written again under the same name is another object. |
| `status.source.sourcePolicy` | `object` | SourcePolicy is the source policy the last resolution was checked against, when the spec names one. |
| `status.source.sourcePolicy.digest` | `string`, required | Digest is "sha256:" and the SHA-256 of the policy document. |
| `status.source.sourcePolicy.uid` | `string`, required | UID of the policy ConfigMap. Another ConfigMap under the same name is another policy. |
| `status.source.verificationPolicyDigest` | `string` | VerificationPolicyDigest is that policy's content at the time. |
| `status.source.verificationPolicyUID` | `string` | VerificationPolicyUID is the policy object that accepted it. |
| `status.source.verified` | `boolean` | Verified says the verification policy accepted it. It goes false again when the policy changes, because the old answer was about the old rules. |
| `status.source.verifiedAt` | `string` | VerifiedAt is when the policy last accepted it. |
| `status.target` | `object` | Target is what the last observation found in the database. |
| `status.target.coordinationDigest` | `string` | CoordinationDigest is the realm this target serializes against, so two resources pointed at one database take turns. |
| `status.target.driftFindingCount` | `integer` | DriftFindingCount is how many findings the report held: the sum of the counts below. Drift in no category counts none. |
| `status.target.driftFindings` | `[]object` | DriftFindings contains only category-level aggregates, one per category the report found. The list is never truncated: it is keyed by category, and the bound holds every category in the vocabulary. |
| `status.target.driftFindings[].category` | `string`, required | Category is the kind of difference, never the object it was found in: a table name is part of the schema, and the status does not carry it. A feature category may name the type of object after a colon, as in feature_changes:ptah.run/pgextension/extension-change; a type is not an object either. The pattern admits every category an earlier release stored, so a summary written before an upgrade still validates. |
| `status.target.driftFindings[].count` | `integer`, required | Count is how many differences of that kind the report held. |
| `status.target.driftFindings[].severity` | `string`, required, one of `safe`, `info`, `warning`, `error`, `destructive` | Severity is how the category rates. |
| `status.target.driftReportDigest` | `string` | DriftReportDigest is the observed state the last plan was computed from. |
| `status.target.engine` | `string` | Engine is the family of the database engine this target speaks, PostgreSQL or MySQL, whichever spelling spec.target.engine uses. |
| `status.target.highestDriftSeverity` | `string` | HighestDriftSeverity is the worst category the report found. It is set whenever the report found drift and empty when it found none, so it also says which. Should a report find drift it lists under no category, that reads safe here, with no findings and a zero count; the plan says what it changes. |
| `status.target.identityDigest` | `string` | IdentityDigest identifies the database without carrying anything that could reach it. |
| `status.target.inventory` | `[]object` | Inventory counts each kind of object that observation compared: how many the desired schema declares and how many the comparison found in the database, in the compared scope. A kind names the findings it joins, so tables counts what tables_added and tables_removed are found among, and ptah.run/pgextension/extension-change what feature_changes:ptah.run/pgextension/extension-change is. A kind neither side holds is left out. Counts only, written and replaced with the findings. A Ptah that does not count leaves it absent. |
| `status.target.inventory[].desired` | `integer`, required | Desired is how many objects of the kind the desired schema declares. |
| `status.target.inventory[].kind` | `string`, required | Kind is the stem of the kind's fixed drift finding categories, such as tables or rls_policies, or the kind a feature owner's qualified categories carry after the colon, such as ptah.run/pgextension/extension-change. A stem joins `<stem>_added` and `<stem>_removed`, and a feature kind joins `feature_changes:<kind>` and `feature_access_*:<kind>`. Either names a type of object, never an object. |
| `status.target.inventory[].observed` | `integer`, required | Observed is how many the comparison found in the database. |
| `status.target.lastObservedAt` | `string` | LastObservedAt is when that observation ran. |
| `status.target.unmatchedExclude` | `[]string` | UnmatchedExclude names the spec.policy.exclude selectors that matched no object when the latest Plan that finished read the target, in the order Ptah listed them. A selector that matches nothing leaves nothing out, which is usually a name spelled another way than the database spells it. Ptah splits a comma-separated value into its parts and lists each part, so "legacy,archive" may be listed as "archive". The observation reads the raw target and passes no selector, so the Plan after it writes this list, with its verdict on drift, and an observation keeps it until then, less any selector the spec no longer holds. It holds at most 128 selectors; the Warning Event that names a new list says how many more there were. Absent when every selector matched something. |

