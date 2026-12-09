---
title: Kubernetes support
description: The supported minor window, how it is declared, and how it moves.
---

Ptah Operator supports the three minor Kubernetes release branches that the Kubernetes project currently maintains. Every pull request and every push to `master` execute the same complete PostgreSQL and MySQL reconciliation lifecycle against a real cluster for each supported minor; a version is not part of the supported window unless its matrix job is required and green. Every matrix cluster has three control-plane nodes and one worker. The schema-faults suite and the migration and migration-faults suites add a second worker that carries a label and a taint of its own, so the only thing on it is the operation a proof cuts off from the API server or whose log it holds.

The current window is:

<!-- BEGIN GENERATED KUBERNETES SUPPORT -->
| Kubernetes minor | CI node image |
| --- | --- |
| 1.35 | `kindest/node:v1.35.8@sha256:07b2536e30b803ed61d1677a79df6115f798ce64c80f9e22f6ed45afd09323c0` |
| 1.36 | `kindest/node:v1.36.4@sha256:099e049362a1526b2db71494e1947aae99bd16290d7c895f2b7ea312e3cbfaed` |
| 1.37 | `kindest/node:v1.37.0@sha256:a1ed56cfb0e7b93589bdf97c8cd566405a265939e3620fc4f5de89adff580ae5` |
<!-- END GENERATED KUBERNETES SUPPORT -->

The exact patch versions in this table are test environments, not a restriction to those patches. The compatibility contract covers every supported minor at a currently available patch level. Production clusters should run a patch release still maintained by the Kubernetes project.

## Source of truth

`support/kubernetes.json` is the machine-readable source of truth. It records the ordered minor window, the kind version, digest-pinned multi-architecture node images, and the UTC date of the last persisted upstream-verification checkpoint. CI builds its matrix directly from this file; it does not maintain a second version list.

It also pins the image kind runs the load balancer of a cluster with more than one control plane from, as `kindLoadBalancer`: the name kind spells in `pkg/cluster/internal/loadbalancer` for the pinned kind version, its digest, and that kind version. kind leaves that pull to `docker run`, which tries once, so the acceptance harness pulls the image itself by digest, with the retries it gives the node image, and gives it the name kind runs. A name the Docker host already has is used only when it is the pinned image, and the harness removes the image afterwards only when it pulled it.

The Helm `kubeVersion` range is a derived, packaged value because a chart cannot read a repository file after publication. Run this guard after changing support metadata:

```sh
go run ./hack/verify-kubernetes-support.go
```

The command performs no network requests. It fails when the manifest is malformed, minors are not consecutive, an image is not digest-pinned to the matching minor, the load balancer pin was not read from `kindVersion`, the chart range differs, automation no longer consumes the generated matrix, the compiled Kubernetes API boundary has not been reviewed for the complete window, or `lastVerified` is in the future or more than 35 UTC days old. The frozen API digest includes every Kubernetes Job and Pod spec field reachable by the hook workloads plus the Job and Pod status graphs relied on by protected progress reporting. A new field therefore requires an explicit guard review before the support window can advance. The updater runs weekly. It proposes any support-bundle change immediately and records a date-only verification checkpoint after 21 days, leaving three weekly opportunities to merge that checkpoint before the next day after the 35-day limit becomes stale. The 0.2.0 qualification freeze pins this file by a digest that leaves out `lastVerified`, so a date-only checkpoint needs no freeze revision; a change to any other field still does. Tests inject a fixed validation date with `-now YYYY-MM-DD`; ordinary CI always uses the current UTC date.

Live discovery is deliberately separate:

```sh
make update-kubernetes-support
```

That command reads the official Kubernetes stable release, derives the consecutive three-minor maintained window, and selects a single stable official kind release containing digest-pinned node images for the entire window. When that release is not the kind version `kindLoadBalancer` was read from, it also reads `pkg/cluster/internal/loadbalancer/const.go` at the release's tag from the kind repository's raw files and resolves the image named there to its multi-platform index digest, anonymously, from the image's registry. It updates only the support manifest, the Helm `kubeVersion` range, and the generated table above, and it writes none of them until every read has succeeded.

## Moving the window

The weekly `.github/workflows/update-kubernetes-support.yml` workflow performs live discovery with read-only permissions and exports only a size-limited, digest-bound patch over the three generated support files. Its `-output=proposal` validation mode accepts either the already reviewed profile or exactly the immediate next supported minor while requiring the compiled dependency and reachable Job/Pod API digest to remain at the frozen reviewed boundary. This mode authorizes publishing discovery evidence only; it cannot produce a CI matrix or release evidence. A separate job applies that patch and opens or updates the `automation/kubernetes-support-window` pull request as the `ptah-automation` GitHub App, because the organization does not let the workflow token open a pull request and a pull request that token opened would start no workflow. The job mints an installation token from the `CAPABILITY_MATRIX_APP_ID` organization variable and the `CAPABILITY_MATRIX_APP_KEY` organization secret, limited to this repository and to content and pull-request write access. Only the step that pushes the branch and reads, opens or edits the pull request receives it, and the job's own token can only read. If the variable or the secret is missing, the job's first step fails and names both, and no pull request is opened. The job replaces an existing automation branch only when the remote head is already an ancestor of the validated base or is exactly one untouched bot-authored support commit over such an ancestor, with no mode changes or paths outside the generated support bundle; any unmerged human review commit makes the refresh fail closed instead of overwriting that work. A pull request the App opens or updates starts the CI and Release workflows on `pull_request`, as a human-authored one does, so the update receives the same source verification, complete three-minor cluster matrix, and release-package smoke checks. Nothing dispatches those workflows separately: a dispatched run would repeat the whole matrix on another concurrency group.

When Kubernetes publishes a new minor release, the automation follows this policy:

1. Read the official stable release and derive the current and previous two consecutive minors.
2. Select one stable official kind release containing digest-pinned node images for all three minors. This keeps the kind binary and node-image set tied to one published compatibility bundle.
3. Replace the oldest entry in `support/kubernetes.json`, keeping exactly three consecutive, ascending minors.
4. Update the derived `kubeVersion` field in `charts/ptah-operator/Chart.yaml` to the exact range represented by the proposed manifest.
5. If the maximum minor changed, review and update the compiled Kubernetes dependencies, the reachable Job/Pod API boundary, the structural admission guard, and their frozen digests in the proposed branch. Ordinary verification deliberately remains red until this review is explicit.
6. Merge the window change only after all three cluster jobs pass. The merge makes adding the new minor and removing the old minor one atomic support-policy change.

If no reproducible cluster image exists yet, the window does not move on an untested assumption. Prepare and verify a reproducible image first, then use its immutable reference in the manifest.

If live discovery or parsing fails, the workflow makes no support claim and opens no partial update. The deterministic 35-day freshness gate eventually fails normal verification, making a broken updater or an unreviewed support lag visible.

## Patch refreshes

Patch-level image refreshes are independent from minor-window changes. The same scheduled updater inspects official kind releases, opens or refreshes a pull request changing `kindVersion`, `lastVerified`, and affected `nodeImage` values, and lets the full matrix validate the update. A tag alone is not accepted: the manifest requires the registry digest so a later tag mutation cannot change CI silently.

A proposal that moves `kindVersion` also moves `kindLoadBalancer`: the image the new kind version spells in `pkg/cluster/internal/loadbalancer/const.go`, pinned by the digest of the index its registry serves for that tag, and that kind version. The updater refuses, naming `kindLoadBalancer` and the file it could not use, when the file is missing at the tag, does not declare exactly one string constant `Image` with a registry, repository and tag, or when the registry does not serve an index listing `linux/amd64` and `linux/arm64` whose bytes match the digest the registry reports. The workflow then fails and proposes nothing. A proposal that keeps `kindVersion` carries `kindLoadBalancer` unchanged and reads neither.

The matrix installs the chart, serves the CRDs, and exercises OCI resolution and verification, observation, planning, approval, application, failure recovery, and post-apply convergence. It also verifies the exact topology, three control planes and one worker, with the isolation worker present exactly where the suite declares it, requires every control-plane component to run once on every control-plane node, and configures the isolated registry on every node. The suite must consume the generated matrix and must not introduce a private list of Kubernetes versions.

Local lifecycle runs use the same manifest: `K8S_VERSION` must select an exact
patch entry, and any explicit `KIND_NODE_IMAGE` must match that entry's digest.
Before creating Docker resources, the harness archives the selected Git commit
into an isolated directory. Chart packaging, image builds, and child test scripts
consume that snapshot. Ignored files or later edits in the original checkout
therefore cannot change the artifacts attributed to the tested commit.

## Result delivery {#result-log-retention}

The default installation sends runner results over TLS with a receiver-audience Pod token to the manager's
result Service. It acknowledges only after validating and storing the complete
result in immutable `PtahResultRecord` objects. Container logs are diagnostic
output; rotating or deleting them cannot remove an acknowledged result.

No operator-specific kubelet log-size setting is required. The acceptance
cluster leaves `containerLogMaxSize` unset and verifies the effective standard
`10Mi` value on every node. The executable-plan limit remains 8 MiB; it is not
reduced to fit a container log.

Allow operation Pods to reach the result Service on port 443 (manager port
9444), including any namespace egress restrictions. Durable delivery requires
the chart's built-in certificate rotator and generated webhook trust. See
[Result confidentiality](../../use/security/#pod-logs-carry-plans) and
[Backup and recovery](../../use/recovery/#what-to-preserve) for the stored
records and keys.

Explicitly setting `resultDelivery.enabled=false` selects the legacy log
transport for new Jobs. That mode still needs `containerLogMaxSize: 64Mi` or
larger and intact logs until collection. It does not provide the default
installation's acknowledged-result durability and is outside the stable 0.2.0
qualification profile. Records an earlier setting wrote are
[retired and collected the same way](../../use/operations/#delivery-off).
