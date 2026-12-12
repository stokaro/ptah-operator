# AGENTS.md

Repository-local guidance for coding agents working in `ptah-operator`.

## What this is

A Kubernetes operator for Ptah, scaffolded with Kubebuilder v4 under the group
`ptah.run`. The API is `api/v1alpha1`, and it serves two families:
`PtahSchema`, `PtahSchemaPlan` and `PtahSchemaApproval` for a declared schema,
and `PtahMigration`, `PtahMigrationPlan`, `PtahMigrationApproval` and
`PtahMigrationRunAcknowledgment` for a versioned sequence. Beside them sit
`PtahSchemaPlanChunk`, the immutable pieces a schema plan's SQL is stored in,
`PtahRealm`, the cluster-scoped grant that lets more than one namespace manage a
database, and `PtahResultRecord`, the immutable records an operation Pod
delivers its result through. The work happens in `internal/`, which holds the
controllers, admission, certificate rotation, the CRD upgrade path, the plan
store and the runner. `pkg/planread` is the one package meant for other
modules: it reads a stored plan through the store's checks, for `kubectl ptah`
and for the optional console in stokaro/ptah-console.
Five programs ship from `cmd/`: the manager, the certificate rotator, the CRD
manager, the runner and the `kubectl ptah` plugin.

[The architecture page](docs/site/src/content/docs/reference/architecture.md)
says how those pieces fit together and which invariant each one holds.

Read the versions out of `go.mod` rather than out of prose here: a number
written down here goes stale the next time a dependency moves, and nothing
would catch it.

## PR and issue writing

- Write PR and issue titles in plain American English. Name the concrete
  problem or intended result using familiar words. Follow the repository's
  title convention, but do not make readers decode internal component
  names, unexplained acronyms, or abstract architecture terms to understand
  the purpose. Do not add tool signatures or generated-with footers.
- Start every PR with the template's `Summary`, before `Goal and motivation`.
  In a short paragraph, usually two to four sentences, explain who or what
  is affected, what is wrong, missing, or unnecessarily difficult, and why
  it matters.
  Assume the reader knows what the project does but has not followed this
  work. Keep architecture and implementation details in later sections.
- Start every issue with the same kind of plain-English introduction,
  including issues created through a CLI or API. With an issue form, put
  this explanation in the first description field. Follow it with the
  evidence, reproduction steps, expected behavior, constraints, or proposal
  relevant to that issue.
- For maintenance, documentation, and internal changes, explain the
  concrete problem for contributors or maintainers. Do not invent an
  effect on end users, an incident, or a benefit that the evidence does
  not establish.
- Before publishing, read the title and opening without the rest of the
  description. They must explain the problem and why it matters without
  requiring the reader to inspect code, follow links, or reconstruct the
  investigation. Explain unfamiliar terms where they first appear.
- When updating a PR or issue, read its current title and description
  first. Keep the title and introduction accurate as the scope changes.

## Pull request descriptions

### Purpose and scope

- Read and follow `.github/pull_request_template.md`, including when
  creating or updating a PR through a CLI or API. Keep its headings and
  remove drafting comments and unused optional content.
- Establish the problem, motivation, goal, and observable conditions for
  success from the request, issue, discussion, and supporting evidence.
  Do not invent user impact, urgency, performance gains, or security
  benefits. Ask for clarification when missing information materially
  changes the goal, scope, acceptable risk, or completion criteria.
- Use `Summary` for the plain-English problem and its consequence,
  `Goal and motivation` for the intended improvement and its supported
  rationale, and `Expected outcome` for observable success conditions,
  scope, and limitations. Add information in each section instead of
  retelling the same explanation.
- For a bug fix, explain the established cause. Distinguish observations,
  conclusions drawn from code, and hypotheses.
- Distinguish delivered outcomes from proposals and deferred work, and
  expected benefits from measured results. Explain non-obvious decisions
  and include implementation details when they help assess correctness,
  risk, or use. Avoid file inventories, commit histories, and repeated
  summaries.
- Keep the essential explanation in the PR. Link issues that define its
  scope, required companion changes, and relevant remaining work.
  Use closing keywords only when the PR fully resolves an issue.

### Evidence and maintenance

- Connect validation to the expected outcomes and material risks. Report
  the observed results and which success conditions remain unverified.
  Do not present lint, compilation, skipped checks, or planned work as
  proof of behavior they do not verify.
- State the engines, versions, platforms, or component combinations
  actually exercised when they affect the claim. Provide manual steps
  only where they add useful verification.
- Before publishing, inspect the complete diff from the actual base
  branch to the current head.
- After substantive changes, revise the description for the complete
  current PR. Update the goal, outcomes, scope, risks, dependencies, and
  validation claims; replace stale text instead of appending a development
  diary.
- Keep the description proportional to the change. Put essential results,
  material risks, and remaining uncertainty in the main text. Link or
  collapse lengthy supporting evidence.
- Follow all repository-specific testing, documentation, safety, and
  compatibility requirements alongside this description standard.

The shared wording of these sections and the PR template is maintained in
[`stokaro/ptah`](https://github.com/stokaro/ptah). Keep copies aligned across
Ptah repositories; put repository-specific additions in a separate section.

## Operator-specific PR details

For changes to the API, stored state, or approvals, describe the effect on
existing resources, work already in progress, upgrades, and recovery where
relevant. Name affected contracts and required Ptah or Console versions.
Put these details in the applicable template sections.

Distinguish unit tests, envtest, the runner harness, and installed Kubernetes
lifecycle checks in the verification evidence. State which changed behavior
the check reached; envtest does not prove the work of built-in controllers.
The API, controller, admission, and proof requirements below still apply.

## Skills

`.agents/skills/` holds instructions to load when the task calls for them, and
[`.agents/skills/README.md`](.agents/skills/README.md) says where each came from
and what was rejected. Three are vendored from upstream at a pinned commit; one
is written here.

`.claude/skills` is a relative symlink to that directory, so an agent that
discovers skills under `.claude/` finds the same four without a second copy.
There is one set of files; the link is the only thing that knows about both
paths.

| Working on | Read |
| --- | --- |
| Go API types, `+kubebuilder` markers, generation | `.agents/skills/kubebuilder-api-design/SKILL.md` |
| A generated CRD as an API contract: compatibility, CEL, list semantics, versioning | `.agents/skills/k8s-crd-design-review/SKILL.md` |
| Reconcilers, webhooks, finalizers, ownership, controller tests | `.agents/skills/operator-correctness/SKILL.md` |
| `charts/`, `config/`, RBAC, anything a cluster applies | `.agents/skills/kubernetes-skill/SKILL.md` |

An API change is two reviews, not one: the Go types, and then the CRD the
generator emitted from them. The first skill hands the second its output on
purpose.

## Building and testing

```bash
make build          # the five binaries
make test           # unit contour
make test-envtest   # CRDs, admission policies and webhooks against a real API server
make runner-harness # the runner against the pinned Ptah image, in Docker, without a cluster
make generate       # deepcopy
make manifests      # CRDs and RBAC from the markers
make chart-policies # the chart's admission policy templates, from the Go definitions
make verify         # the checks CI runs, including the CRD schema history
make e2e            # the suite against kind
```

`make verify` is the one that refuses a change the generators did not produce:
`verify-source`, `verify-crd-schema-history` and `verify-kubernetes-support` are
separate targets under it, so run it after touching `api/`, any marker, or an
admission policy definition.

## Releasing

[Make a release](docs/site/src/content/docs/support/releases.md#make-a-release)
is the procedure, in order, from the pull request that prepares a version to
the catalog row that declares it. Follow it as written rather than from
memory: the order of the tag and the draft decides how many approvals a
release takes and whether a defect costs the version number, and the steps
after publication are what CI does not check.

## The envtest suites

`make test-envtest` runs the packages under `test/envtest` against a real
kube-apiserver and etcd, one control plane per package, in a few minutes. No
controller runs there, so what they prove is the API server's own verdict:

- `crd` installs `config/crd/bases` and stores every example in
  `docs/reference-examples`, then sends each kind the objects its schema and
  CEL rules must refuse. A refusal counts only if it names the field and the
  rule's message. One row has the authorizer judge `kubectl ptah`'s reads: a
  reader granted only the documented get loads the schema and migration views,
  the migration's plan included, and is refused only the optional lists of
  approvals and acknowledgments. Others drive `suspend`, `resume`, `refresh`,
  `set-source` and `wait` as a person granted get and patch and a watcher
  granted get; where they wait, they write the status a controller would
  between the wait's reads.
- `admissionpolicy` renders the chart and installs what a completed install
  leaves bound: every ValidatingAdmissionPolicy with its binding, none of them
  a hook. It sends each policy the request it exists to refuse and the write it
  must admit, as the identity that makes it -- the manager's ServiceAccount with
  a Pod-bound token, or an ordinary user. Then it weakens each policy the way a
  regression would, dropping its binding, widening its match, replacing its
  validations or rewriting the release values it carries as literals, and
  requires the rows that name the policy to fail and recover. A rewritten
  literal has to do more than fail its row: the row has to be admitted, since a
  policy the rewrite broke would refuse it too. A policy the chart installs
  without a refusal row and a mutation fails the suite.
- `webhook` serves the manager's admission handlers in-process behind the
  chart's own webhook configurations, which envtest points at this process.
  One row sends `kubectl ptah approve`'s submission as the person: bound to the
  chart's approver ClusterRole it is admitted and stamped, without create it is
  refused by the authorizer, a server dry run is named and not stored, and a
  schema that moves after the last read is admission's refusal. Its API server
  writes an audit log at `Metadata` for the creates the stamping webhooks
  answer, and one row reads each create's event for the `mutationRequestUID`
  and username the webhook named in its annotations.
- `resultstore` publishes immutable `PtahResultRecord` objects against the API
  server and tests interrupted writes, concurrent redelivery, payload limits,
  readback after explicit Job/Pod deletion, and the API server's preconditions
  on the collector's deletions. Those tests run as the test administrator, so
  they prove storage semantics. `TestPublicationWithNoSecretReadPermission`
  publishes and reads as a user granted only get and create on result records,
  and `TestPodBoundReceiverTokenCannotAuthenticateToAPI` verifies a Pod-bound
  token as a user granted only TokenReview create and Pod get. Both hold the
  grants they name, and neither proves the chart's RBAC. No receiver, controller
  or garbage collector runs here. The manager starts the collector in both
  delivery modes, which a unit test in `cmd/manager` holds, and the receiver
  only when `--result-endpoint` is set, which the chart does while
  `resultDelivery.enabled` holds its default. Delivery through the installed
  receiver is proven in `test/e2e`. The `hung-schema-result-read` scenario of
  `schema-faults`, and the hung result-read row of `migrations-postgresql` and
  `migrations-mysql`, hold the Apply Pod's log unfinished for the whole run and
  require the resource to settle on that Job's result anyway. The `dataplane`
  phase reads every completed operation Job's result back from the stored
  records, bound to the exact Job and Pod. No acceptance row runs the collector
  with delivery off.

The API server reports only the first policy that refused a request, in no
fixed order, so a refusal row is shaped so that one policy refuses it.

The Makefile pins setup-envtest, the Kubernetes release, and the index of
archive digests by commit; `hack/verify-kubernetes-support.go` holds the release
inside the support window. The target sets `PTAH_REQUIRE_ENVTEST=1`, so a
missing control plane fails it. A plain `go test ./...` without
`KUBEBUILDER_ASSETS` skips these packages and says why. CI runs the target inside
`make verify-source`, with the binaries cached.

## The runner harness

`make runner-harness` runs the runner against the image `support/ptah.json` pins,
without a cluster. CI runs it once on every pull request and push to `master`, on
the runner's own Docker, in a few minutes; `DOCKER_CONTEXT` names the daemon
anywhere else, and the variable has no default. Over SSH every container costs
connections of its own, so a run from a loaded machine takes over twenty minutes
and `RUNNER_HARNESS_TIMEOUT` is an hour unless set. It lives in `test/runnerharness`:

- `Translate` turns the Job `internal/workload` builds for an operation into
  `docker run`: the user, the read-only root file system, the dropped capabilities,
  the environment and the mounts come from the Job, and a field it does not know
  how to reproduce is refused rather than ignored. No value is written twice.
- `recorder` is the runner from this commit at the path the Job installs it to,
  calling `runner.Run` and `runner.FetchGitSource` with a recording `Executor`
  that keeps each child's arguments, output, exit status and peak memory.
- `Declared` is the set of operations and commands a run is counted against. A
  command added to the runner without a row fails `TestDeclaredCommandsAreTheOnesInTheSource`
  offline, and a row that reaches one fails the run.
- `CompareCaptures` and `Masker` in `shape.go` and `store.go` say what a change of
  shape is and which values are volatile. A rule that masked nothing in a complete
  run fails it.
- `differingRows` are databases that differ from their declaration, since a
  comparison a release adds never fires on a converged one. A run records whatever
  they answer, so a moved outcome reaches a repin's diff, and
  `TestDifferingRowsReachTheirShape` holds the committed readings, and the manager's
  rating of each plan, offline.

Every document is decoded with `internal/dataplane`, every result is framed and
parsed back with the manager's parser, and everything is compared with the
captures under `internal/dataplane/testdata`. `make runner-harness-write`
regenerates them, and [the Ptah compatibility page](docs/site/src/content/docs/support/ptah.md#repinning-ptah)
has the procedure. `PTAH_REQUIRE_RUNNER_HARNESS=1`, which both targets set, makes a
missing daemon or image a failure; a plain `go test ./...` skips the run and says
why, and still holds the committed captures to the pin, the decoders and the
declared set.

A run removes what it made when it ends. A run that passes its timeout panics and
a killed one stops where it stands, so neither runs a cleanup. Each run therefore
starts a janitor: the test binary again, holding a pipe to the run, in a session
of its own and adopted by init, so that killing the run's process group or its
whole process tree leaves it running. If the pipe closes before the run says it
cleared up, the janitor
removes the run's containers, volumes and images and its local build directory.
It keeps looking for as long as a docker client may live, since the clients a run
started outlive it, and removes the run's network last. That network carries the
`operator.ptah.run/runner-harness` label, whose value records the run and when it
expires, and a later run on the same daemon clears any expired record it finds,
along with the run's build directory when it runs on the same machine.
Names start with `RUNNER_HARNESS_PREFIX`, or `ptah-runner-harness`, then a random
part, so a run touches nothing of another run that is still alive.

## What a green master says

CI runs the complete set on every push to `master`: no job is skipped because
the commit is on `master`. A newer run cancels the older one on every ref,
`master` included, and this is the intended policy. Do not narrow
`cancel-in-progress` back to pull requests; `hack/verify-kubernetes-support.go`
accepts `true` and nothing else.

The run that counts is the one for the newest commit. The tip is what the next
change builds on and what a release is cut from, and an older run proves a tree
nobody builds on again. A run costs hours of runner time and over an hour of
wall clock, so letting a superseded one finish only holds the newer one behind
it -- and a queue of superseded runs holds the commit that fixes a failure
behind runs that re-prove it. `hack/e2etiming` reports what any given run
actually spent, which is where to look rather than at a number written here.

The cost is taken on purpose. A commit followed by another merge before its run
finishes carries no verdict of its own, and a commit with no check reads exactly
like one nothing objected to. So "master is green" is a statement about the tip
whose run finished, a bisect cannot assume a commit it lands on was ever built,
and a change that needs its own verdict — a release candidate, or a change to
the lifecycle path itself — goes through a pull request and is merged after its
run finishes. The pull request fans out over the same three minors and the same
fourteen suites.

## The acceptance suites

Acceptance runs as one job per Kubernetes minor and suite.
[`support/e2e-suites.json`](support/e2e-suites.json) is where the suites and
their phases live, and it is the only place they are written down:
`hack/verify-kubernetes-support.go` builds the CI matrix from it and refuses it
unless every phase the driver runs belongs to exactly one suite or line smoke.
Only the added database lines run the line smokes declared there, and a push
never does; [The added database lines](#the-added-database-lines) says what they
run.

```bash
make e2e                                   # every phase, in the driver's order, as before
E2E_SUITE=data-plane make e2e              # one suite, against a cluster of its own
E2E_SUITE=migrations-postgresql make e2e   # one engine's migration lifecycle
```

Phases that share mutable state stay together: the CRD upgrade and the uninstall
that follows it and the schema faults and their shared watches. MySQL and external PostgreSQL
stay with schema faults because their closing assertions must still hold after
fault injection. They run in `schema-faults`. The data-plane job runs the ordinary
PostgreSQL lifecycle, plan-size boundaries and admission rows. PostgreSQL
reference data and the ConfigMap, Git and HTTPS sources read their own
databases and run in `sources`. Certificate rotation, MySQL reference
data, plan-storage alerts, and certificate-expiry alerts share `certificates`. The reference-data rows use
separate databases and need no migration acceptance. Alerting runs in lifecycle
before the final next-release upgrade and uninstall. It publishes and plans its own schema and migration
producers, then suspends them; it does not wait for either engine's migration
or reference-data acceptance. Operation incidents run in `alerting-operations`;
scrape/admission loss, manager loss, and interrupted upgrades stay
in `lifecycle`. Separate clusters let those groups overlap without global faults
contaminating another incident's history. Each group owns its producer identities
and monitoring namespace, so the unpartitioned driver also runs them safely.
The matrix has fourteen suites. Each has to finish inside the 90-minute job
timeout with room for a slow runner, so a suite that comes near it splits where
its rows own their state, and a phase split off that way publishes every
artifact it reads. `test/e2e/phases` declares the migration artifacts a
phase's rows read without publishing them, and `go test ./hack/...` holds each
declaration to those rows and to a publish the phase itself runs.

The independent schema approval rows run in `schema-approvals`. The executor
and runtime rows roll the manager and run in `schema-runtime`, which stands up
its own fixtures and watches. The S3 source rows run there after them rather
than in `sources`, which already takes most of the job timeout. They read
databases of their own and serve their objects from MinIO, which the fixture
image builds from a pinned source commit. Deadline, restart, deletion, and
shared-realm histories stay together in `schema-faults`. Migration approval and
executor/runner changes own their artifacts and databases, so each engine runs
in a suite of its own, `migration-authority-postgresql` and
`migration-authority-mysql`. Their Secret names include the resource family to
prevent collisions. Neither runtime phase repeats the migration lifecycle.

The two migration engines run in separate suites, and each engine's rows in
two. `migrations-<engine>` takes the engine's own migration through its
lifecycle and the refusals that read its history. `migration-faults-<engine>`
runs the rows that create a migration of their own, from late dispatch to the
rebuild drill, against artifacts its phase publishes. Reference-data acceptance
runs outside those suites, so it adds no serial work to any migration suite.
The engine is a phase input rather than a default: the driver names it,
and a phase asked to run with none refuses instead of covering one engine and
reporting two.

Every suite but `data-plane` needs the namespace the data plane stands
up — its registry Service, its databases, its admission fixtures — so those suites run
the data-plane phase in preparation mode (`E2E_DATAPLANE_MODE=prepare`), which
creates those prerequisites and executes none of its own acceptance. Preparation
is not coverage: a phase counts as covered only where a suite lists it under
`phases`, and the catalog check counts it there and nowhere else.

`hack/e2e-suites-selftest.sh` measures the selection — that a suite runs the
phases it claims and no other suite's phase — and `make e2e-static` runs it.
Where preparation stops is declared with the data-plane phase in
`test/e2e/phases`, a unit test there holds it before the phase's own
acceptance, and the harness fails a run that stops anywhere else.

Every phase is a Go test under `test/e2e`: one test function in a file built
only with the `e2e` tag, so `go test ./...` never reaches for a cluster; `make
vet` compiles it with the tag. `test/e2e/phases` declares each one: the name
the driver and the catalog know it by, the test that is the phase, the
environment it reads as a struct, the scenarios it records, and its bound. The
driver keeps the whole bootstrap, builds one test binary from the snapshot
before the cluster exists, and runs a Go phase as `run_recorded_phase <phase>
run_go_phase <phase>`. The binary runs that phase's test and nothing else,
fails a run in which the test did not reach its end, and writes the completion
record the driver passes the phase on. `hack/verify-kubernetes-support.go`
holds the call's bindings to the declared inputs and refuses a phase the driver
runs as a script, and `test/e2e/harness` writes each scenario into the timing
ledger beside the driver's own rows.

What that partition covers is a table rather than a paragraph, and
`make acceptance-coverage` prints it: every supported minor against every
suite, the phases each cell runs, the engine the driver hands them, the
scenarios they mark, and the CI job whose success is that cell's evidence. It
reads the two support catalogs and the driver, so the only thing written down
beside them is which resource family each phase proves — and `go test
./hack/...` fails on a phase the driver runs that nothing declares, and on a
declaration for a phase the driver stopped running.

## The added database lines

[`support/databases.json`](support/databases.json) declares the database release
lines: the baseline every CI run proves, and the added lines that cost too much
to run on every push. `hack/verify-kubernetes-support.go` holds the baseline to
the images the driver defaults to, and the table on the databases page to the
baseline plus the supported added lines, row for row.

`.github/workflows/database-lines.yml` calls `ci.yml` with `database_lines: true`,
which swaps the acceptance matrix for `-output=database-lines` and changes
nothing else, on a schedule, on request, and on a pull request that changes that
workflow or the catalog. That matrix is one job per added line: the line smoke
of its engine, on the newest supported minor. A called run belongs to its
caller, so a release never reads one as a CI run. A line stays `pending` until a
run is green on it; then it is `supported`, names that run in `evidenceRun`, and
takes its row in the table. A pull request's run is not evidence: it is recorded
at the pull request's head, and the `ci.yml` it calls runs at the merge commit
GitHub makes with the base. Dispatch the workflow on a branch or on `master` for
a run a line can name.

The baseline carries the complete lifecycle on every minor on every push, so a
line has to show that its server answers the same paths the same way, and a
smoke is enough for that. `lineSmokes` in `support/e2e-suites.json` declares one
per engine. It prepares the data plane, then runs the baseline's own helpers on
the line: a schema planned, approved, applied and `InSync`; a column dropped
behind the operator's back, found on a requested read and planned, with nothing
applied; and a migration's history read, approved and applied.
`test/e2e/line_smoke_wiring_test.go` holds the smoke to the lifecycle's helpers,
so the two cannot drift apart. A smoke's phase belongs to no suite, and the
acceptance matrix never runs it.

The release preflight reads each supported line's `evidenceRun` through
`hack/releaseverify`: that line's smoke job on this commit's newest minor and
the jobs every line shares, not the run's conclusion, because a failed smoke on
another line fails the run's gate. The `ci.yml` the run called has to have run
at the run's commit, and that commit has to name the same image and pin this
commit's Ptah executor digest. The job has to carry this commit's newest minor,
so a re-pin of either, or a new minor, needs a new run.

The tag of a line's image has to name its major version: the driver and the
data plane hold both PostgreSQL servers to it, so a run cannot report a line it
did not reach.

A line of a server other than its engine's own names it in `server`: MariaDB,
under engine `mysql`. The smoke of its engine runs on it, and its jobs,
artifacts and readings are named after the server, so MariaDB 12.3 and a MySQL
12.3 would be two lines.

A new line can send SQL the audits have not seen. Run
`support/qualification/probes/schema_sql_readings.py --postgresql-line <major>`,
`--mysql-line` or `--mariadb-line` and regenerate the contract, as
[the readings](testdata/e2e/readings/schema-diagnostics.md#postgresql-18) describe.

## Where the task images come from

The three images a run builds — the operator under test, the synthetic next
release and the isolated fixture — depend on one commit and on no Kubernetes
minor. CI builds them once:

```bash
E2E_STOP_AFTER=images E2E_IMAGE_EXPORT_DIR=/tmp/task-images make e2e
```

That is the same driver a lifecycle runs, stopped where the images exist and no
cluster does. Beside them it writes `images.json`: the commit they were built
from and each image's own identity. A lifecycle reads them back:

```bash
E2E_PREBUILT_IMAGE_DIR=/tmp/task-images make e2e
```

and refuses anything that is not its own inputs — a manifest from another
commit, an image whose identity or role label disagrees with the manifest it
travelled with. The
content audits still run over whatever was loaded. `make e2e` on its own builds
for itself, so there is one build path rather than a CI-only one, and
`hack/e2e-shared-images-selftest.sh` measures
every refusal.

A change that only has to see a cluster created needs none of them:

```bash
E2E_STOP_AFTER=cluster E2E_SUITE=data-plane make e2e
```

creates the suite's cluster, runs the bootstrap's checks of it, removes it and
exits 0. It builds no task image, because the images reach the cluster only in
the registry stage after the stop, and no Go phase binary.

The executor is not built at all. It is Ptah's own release image, which
[`support/ptah.json`](support/ptah.json) pins by digest beside its commit and
version, and every run copies it into the task registry unchanged.

A run can install a prepared release instead of its own build:

```bash
E2E_RELEASE_MANIFEST=/tmp/release-manifest.txt make e2e
```

The manifest is the `release-manifest.txt` a Release `prepare` run attached to
its draft. The candidate operator and its runner become the release's digest,
and the executor is the Ptah image the release names, which must be the one the
catalog pins; both are copied into the task registry by `hack/imagecopy`
without changing a byte, so a Pod runs the digest that was released. The harness
refuses a chart that is not the release's chart asset and a harness commit that
changes any runtime source of the release commit; the fixture and the synthetic
next release stay this run's own builds. CI takes the same manifest as the
base64 `release_manifest` dispatch input and verifies the operator image's
build attestation against the manifest's source first.
`hack/e2e-release-images-selftest.sh` measures those refusals.

## Where a run's time went

A lifecycle records one row per stage: the bootstrap steps, each phase, and
the scenarios every Go phase declares. The rows land in the ledger
`E2E_TIMING_LEDGER` names, the run's identity in `E2E_TIMING_CONTEXT`, and
`hack/e2etiming` joins them into a report and a Markdown summary:

```bash
go run ./hack/e2etiming \
  -ledger "$WORK_DIR/timings.jsonl" \
  -context "$WORK_DIR/timing-context.json" \
  -summary -
```

CI names both files outside the work directory, so a run that passed keeps its
measurements; it publishes the summary on the job, and uploads the pair together
with the samples `hack/e2e-resource-samples.sh` took while the lifecycle ran.
The samples are what separate a stage that was slow from one that was starved,
and the job records are what separate waiting for a runner from working on it.

Nothing in the stopwatch can decide a run: the outcome comes from the caller
that already knows it, and the call that closes a stage returns the status it
was given. `hack/e2e-timing-selftest.sh` is what keeps that true, and
`make e2e-static` runs it.

## What a change to the API owes

- Regenerate. `make generate manifests`, and commit what they wrote — a
  hand-edited CRD is a contract nothing reproduces.
- Review the generated schema, not only the Go type. An `+optional` that does not
  reach the CRD, a list that lost its `listType`, a validation that silently
  widened: each is invisible in the Go diff and plain in the YAML one.
- Treat an existing object as a user. A field that goes from optional to
  required, a new field that arrives already required, an enum that lost a
  value, a tightened bound or pattern, a default that changed, a new CEL rule
  an existing object can fail, a changed list-type or map-type — every one of
  them is a stored object that stops validating, or starts reading back or
  merging differently, on its next write. A field the schema drops is not:
  apiextensions-apiserver prunes an undeclared field from a stored object on
  the read that decodes it, required or not, so removing one reaches nothing
  already stored.
- Give the field a caller before it ships. A setting nothing exercises is found
  first by whoever needs it, which is the worst place to find it. Unit tests are
  not that caller: they measure the plumbing, and the question is whether the
  path works. One row that sets the field and reaches the state it is for is
  enough, and it has to reach that state — a resource that stops at the gate
  proves the value was carried and says nothing about what it did.
- Give the reference an example. `docs/reference-examples/<kind>.md` is spliced
  into the generated page ahead of the field tables, and `make docs-reference`
  refuses a kind that has none. `hack/reference_examples_test.go` validates
  every example in them against the CRD the API server enforces, so an example
  cannot quietly go on naming a field the API dropped or a value it stopped
  accepting, and `test/envtest/crd` stores every one on a real API server.
- Give a new rule a refusal. A CEL rule or a bound nothing sends a violating
  object to is a rule nobody has seen the API server enforce; `test/envtest/crd`
  holds each one to an object it refuses, by field and message.
- Prefer no default to a plausible one. An unset field that changes nothing
  keeps every stored object running exactly as it ran, and leaves the choice
  with whoever knows their database. A default is a silent edit to every
  resource already in a cluster, and it pins this API to a value the thing it
  configures is free to move.
- Move a contract counter only when something a tagged release could have
  stored or spoken changes. The counters -- the CRD schema version, the
  controller-state version, the plan contracts, the runner protocol and the
  rest -- all read 1 in the 0.2.0 development tree, and
  [the API compatibility page](docs/site/src/content/docs/support/api-compatibility.md#contract-counters)
  lists where each is declared and what holds it.

## What a change to a controller owes

`.agents/skills/operator-correctness/SKILL.md` carries the detail; the two rules
worth stating here because no gate catches them:

- **A non-nil error requeues by itself.** `return ctrl.Result{}, err` is the
  shape. `Requeue` is deprecated in the pinned controller-runtime and the error
  branch ignores `Result` beyond logging a warning, so pairing them is dead code
  that reads as intent.
- **envtest runs no built-in controllers.** Nothing there reconciles a
  Deployment into Pods or garbage-collects by owner reference, so a green
  envtest is evidence about this controller and about the API contract, and
  about nothing Kubernetes would have done. That belongs in `test/e2e`, against
  kind.

## What a change to an admission policy owes

The chart's ValidatingAdmissionPolicies are written once, in Go:
`internal/crdupgrade/controller_object_guard.go` and
`controller_write_guard.go` hold the seven guards on the manager's own writes,
`manager_state_guard.go` the two that keep status and a migration's
unresolved-run copy the manager's alone, `orphan_deletion_guard.go` the one
that refuses a deletion that would orphan a `PtahSchema`'s or a
`PtahMigration`'s dependents, `job_orphan_deletion_guard.go` the one that
refuses a deletion that would orphan an operation Job's Pods, and
`internal/certrotation/secret_create_guard.go` the certificate rotator's Secret
CREATE guard. `hack/chartpolicies` generates the chart templates from them,
with the release values left as Helm expressions, and `verify-source` refuses
a template the generator did not write, the way it refuses a hand-edited CRD.
Edit the Go definition, run `make chart-policies`, and commit the template it
wrote. The one policy the chart writes by hand is
`templates/apply-policy-guard.yaml`: it has no Go definition, and its
exempt-groups loop is Helm logic over a value.

The generated template is what `test/envtest/admissionpolicy` installs, so a
changed definition still owes that suite a row the policy refuses and a
mutation that shows a row depends on it; `hack/e2e-static.sh` reads the render
for the release values it has to carry.

## What a proof owes

A lifecycle costs about ninety minutes on each of three Kubernetes minors, and
the migration phase stops at its first failure, so a proof that measures the
wrong thing hides every proof behind it and costs a day to find out. Each rule
below was paid for that way:

- **Assert the condition, never the phase it passes through.** A resource that
  has stopped still resolves, verifies and reads at its interval, so it is
  legitimately out of `Blocked` for part of every cycle while the refusal stays
  true throughout. A proof that demands the phase on every poll fails on the
  poll that lands mid-cycle, and reports the harness rather than the operator.
- **Assert your claim, not everything the status happened to say.** A count, a
  version or a reason that is true when the proof is written but belongs to
  something else's bookkeeping makes the proof fail on a change that never
  touched what it measures. `pendingCount` moved when the operator started
  reading Ptah's own selection; the row that had pinned it broke, and it was not
  about pending work at all.
- **If a phase has to be asserted, assert the document that matched it.** A
  loop that polls until a phase appears already holds the status that satisfied
  it; asserting against that document has no window at all, while re-reading
  afterwards reopens one. The window is usually small -- a resource waiting for
  a person sits there for a whole interval -- but it is the difference between
  a proof that cannot race and one that merely usually does not.
- **A filter has to be shown to refuse something.** Reading it again catches a
  reasoning error and misses the one that matters: a filter that passes its
  author's intent and measures something else reads correctly. The filters are
  Go predicates in `test/e2e`, and a unit test holds each one to a reading it
  must accept and to the mistakes that were actually made, which it must
  refuse. Where the operator produced the reading, the test reads that document
  from `testdata/e2e/readings/` rather than one written by hand.
- **A fixed clock makes a comparison between two instants vacuous.** The unit
  suites run on one, so a value stamped by the code under test and a value the
  fixture stamped are the same instant, and a check that one is strictly after
  the other is false whatever the code does -- or true whatever it does, if the
  sense is reversed. Both have shipped here. Date the fixture's side of the
  comparison distinctly before asserting on it: backdate the run before
  asserting a reading followed it, backdate the transition before asserting a
  condition was rewritten. A row that passes without that is a row that would
  pass against the defect.
- **A bound has to be measured against the thing it bounds.** An acceptance row
  that holds for a fixed share of an interval, or that dates an event by the
  poll that noticed it, proves a fraction of what it claims: a controller
  honoring half the interval, or dispatching between two polls, passes it.
  Derive the hold from the deadline the resource persisted, and date what
  happened from the object's own timestamp rather than from when the loop
  looked.
- **A row that reports every member has to prove it read one.** A check that
  walks a collection and reports each member breaking a rule passes two ways:
  every member held, or the collection was empty, and nothing in the output
  separates them. Five rows under `hack/` were one rename from the second --
  the acceptance record's requirement rows found by a `| **PA-` prefix, the
  operations routing table's targets by a link regexp, the getting-started
  namespaces by a `kubectl` regexp, the egress policies by their name prefix,
  the retired certificate Role by its namespace and name. Count what was
  examined and refuse to pass on nothing; where a declared number exists, hold
  the count to that number rather than to more than zero.
- **A row cannot prove a code path that cannot be reached.** The runner returns
  `execution_deadline_expired` at two sites and neither can fire: the dispatch
  check runs first, and the guard beside it refuses an execution deadline
  behind the dispatch one, so passing the execution deadline means having
  passed the dispatch one. A row named for that refusal asserted the dispatch
  one instead and read as its proof. Walk the input space and fail if the code
  appears, so the day the inputs are decoupled the row says the code became
  reachable and wants a proof of its own.
- **A row that skips is not a row that passes.** The row that proved the
  packager refuses a file which is neither a directory, a regular file nor a
  symlink built one with a Unix socket, whose path is bounded at about a
  hundred bytes -- which a macOS temporary directory exceeds before the name
  is added. It skipped on every developer machine and measured the refusal in
  CI alone, while reading as a passing test everywhere. Prefer a mechanism
  with no such bound, and read what the suite actually skips with `go test -v`
  rather than what merely contains a conditional skip.

## Language

American English in code, comments, documentation, issue and PR text, and
program output. Plain international English: short sentences, concrete nouns,
active voice. Say what changed and why, once.

Cut the preamble. A clause that labels a statement instead of making one --
"and that is the current position rather than an omission", "it is worth
noting that", "the important thing here is" -- gives a reader nothing they did
not already have. Delete it and start at the statement.

Do not open a passage by counting what follows. "Two things this page does not
claim", "Three reasons this fails", "Two more contracts": the number is noise
when the items are right there, it is wrong the moment one is added, and the
shape reads as filler. Name the first thing and carry on. Where the count is
itself the point -- a fixed set, a number a reader will check against
something -- say it inside a sentence that also says something else.

`README.ja.md`, `README.de.md` and `README.fr.md` translate `README.md`.
`docs/site/scripts/check-translations.mjs` compares fenced blocks and link,
image and badge addresses in order. Every file links to all other languages
near the top. Japanese gives the reading `Ptah（プタハ）` once, then uses
`Ptah`; German and French use `Ptah` throughout. Translate prose and
accessibility text; keep commands and addresses byte for byte. Use concise
translated link labels without parenthetical language notices. Review meaning
against the English source; the gate checks structure and preserved bytes. stokaro/ptah carries the same
gate, so change a shared rule in both copies.

No AI attribution anywhere in git or on the forge — no co-author trailer, no
generated-with footer, no session or transcript reference.
