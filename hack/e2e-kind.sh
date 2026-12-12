#!/bin/sh

set -eu

# A rerun with debug logging traces this phase without a source change. GitHub
# sets RUNNER_DEBUG=1 for "Re-run with debug logging", and E2E_TRACE=1 does the
# same locally. PS4 is single-quoted so each prefix is expanded at the traced
# command, not here.
#
# dash, which is /bin/sh on the runner, has no LINENO: the reference would stay
# literal in every prefix and, under set -u, print "LINENO: parameter not set"
# before each traced command. So ask the shell, and name the script alone when
# it cannot number the line.
if [ "${RUNNER_DEBUG:-0}" = 1 ] || [ "${E2E_TRACE:-0}" = 1 ]; then
	# shellcheck disable=SC3028 # Read only where the shell sets it; the else branch is the shell that does not.
	if [ -n "${LINENO:-}" ]; then
		PS4='+ ${0##*/}:${LINENO}: '
	else
		PS4='+ ${0##*/}: '
	fi
	set -x
fi

unset CDPATH
BOOTSTRAP_ROOT_DIR=$(cd "$(dirname -- "$0")/.." && pwd)
# The private re-entry argument only selects the verification phase. It never
# permits a caller-provided tree to bypass comparison with the committed source.
if [ "${1:-}" != --source-snapshot ]; then
	snapshot_fail() {
		printf 'e2e snapshot: %s\n' "$*" >&2
		exit 1
	}
	for snapshot_command in git grep mkdir mktemp rm tar; do
		command -v "$snapshot_command" >/dev/null 2>&1 ||
			snapshot_fail "required command is not installed: $snapshot_command"
	done
	SNAPSHOT_REVISION=$(git -C "$BOOTSTRAP_ROOT_DIR" rev-parse --verify 'HEAD^{commit}') ||
		snapshot_fail "could not resolve the operator source HEAD"
	printf '%s\n' "$SNAPSHOT_REVISION" | grep -Eq '^[0-9a-f]{40}$' ||
		snapshot_fail "operator source HEAD must resolve to an exact lowercase commit"
	E2E_SOURCE_STATUS=$(git -C "$BOOTSTRAP_ROOT_DIR" status --porcelain=v1 --untracked-files=all) ||
		snapshot_fail "could not inspect the operator source tree before snapshot creation"
	[ -z "$E2E_SOURCE_STATUS" ] ||
		snapshot_fail "operator source tree must exactly match HEAD before snapshot creation"
	SOURCE_SNAPSHOT_WORK_DIR=$(mktemp -d "${TMPDIR:-/tmp}/ptah-operator-e2e-source.XXXXXX")
	SOURCE_SNAPSHOT_ARCHIVE=$SOURCE_SNAPSHOT_WORK_DIR/source.tar
	SOURCE_SNAPSHOT_ROOT=$SOURCE_SNAPSHOT_WORK_DIR/source
	SNAPSHOT_BOOTSTRAP_COMPLETED=0
	# shellcheck disable=SC2317,SC2329 # Invoked by the EXIT trap installed below.
	snapshot_cleanup() {
		status=$?
		[ "$status" -ne 0 ] || [ "$SNAPSHOT_BOOTSTRAP_COMPLETED" -eq 1 ] || status=1
		trap - EXIT HUP INT TERM
		cleanup_failed=0
		case "$SOURCE_SNAPSHOT_WORK_DIR" in
			"${TMPDIR:-/tmp}"/ptah-operator-e2e-source.*)
				rm -rf -- "$SOURCE_SNAPSHOT_WORK_DIR"
				[ ! -e "$SOURCE_SNAPSHOT_WORK_DIR" ] || cleanup_failed=1
			;;
			*) cleanup_failed=1 ;;
		esac
		if [ "$cleanup_failed" -ne 0 ]; then
			printf 'e2e snapshot: could not remove exact-source snapshot %s\n' \
				"$SOURCE_SNAPSHOT_WORK_DIR" >&2
			[ "$status" -ne 0 ] || status=1
		fi
		exit "$status"
	}
	trap snapshot_cleanup EXIT
	trap 'exit 130' HUP INT TERM
	mkdir -p "$SOURCE_SNAPSHOT_ROOT"
	git -C "$BOOTSTRAP_ROOT_DIR" archive --format=tar \
		--output="$SOURCE_SNAPSHOT_ARCHIVE" "$SNAPSHOT_REVISION"
	tar -xf "$SOURCE_SNAPSHOT_ARCHIVE" -C "$SOURCE_SNAPSHOT_ROOT"
	[ -x "$SOURCE_SNAPSHOT_ROOT/hack/e2e-kind.sh" ] ||
		snapshot_fail "exact-source snapshot lacks an executable E2E entrypoint"
	E2E_SOURCE_REPOSITORY_ROOT=$BOOTSTRAP_ROOT_DIR
	E2E_CONTROLLER_REVISION=$SNAPSHOT_REVISION
	export E2E_SOURCE_REPOSITORY_ROOT
	export E2E_CONTROLLER_REVISION
	SNAPSHOT_BOOTSTRAP_COMPLETED=1
	"$SOURCE_SNAPSHOT_ROOT/hack/e2e-kind.sh" --source-snapshot "$@"
	exit $?
fi
shift

ROOT_DIR=$BOOTSTRAP_ROOT_DIR
SOURCE_REPOSITORY_ROOT=${E2E_SOURCE_REPOSITORY_ROOT:?E2E_SOURCE_REPOSITORY_ROOT is required inside the source snapshot}
CONTROLLER_REVISION=${E2E_CONTROLLER_REVISION:?E2E_CONTROLLER_REVISION is required inside the source snapshot}

DOCKER_CONTEXT=${DOCKER_CONTEXT:-remote-dev-container}
K8S_VERSION=${K8S_VERSION:-}
KIND_NODE_IMAGE=${KIND_NODE_IMAGE:-}
E2E_EXECUTOR_IMAGE=${E2E_EXECUTOR_IMAGE:-}
E2E_RUNNER_IMAGE=${E2E_RUNNER_IMAGE:-}
E2E_PTAH_VERSION=${E2E_PTAH_VERSION:-}
E2E_PTAH_REVISION=${E2E_PTAH_REVISION:-}
# E2E_STOP_AFTER=bootstrap brings the environment up, keeps it, and runs no
# phase. The demonstration lab uses it, so that one bootstrap serves both the
# suite and the recorded scenarios.
#
# E2E_STOP_AFTER=cluster checks cluster creation and nothing after it: the node
# image, the kind configuration, the topology and the checks the bootstrap makes
# of a new cluster. It creates the cluster E2E_SUITE would get, runs those
# checks, removes everything with the ordinary cleanup and exits 0. It builds
# neither the Go phase binary nor the three task images: the images reach the
# cluster only in the registry stage, after the stop, so building them would
# spend minutes on bytes the run never uses.
E2E_STOP_AFTER=${E2E_STOP_AFTER:-}
# Which acceptance suite this run is. The suites and their phases live in
# support/e2e-suites.json, which hack/verify-kubernetes-support.go builds the CI
# matrix from and refuses unless every phase below belongs to exactly one suite.
# all runs them in the order they appear here, which is what make e2e does.
E2E_SUITE=${E2E_SUITE:-all}
# E2E_STOP_AFTER=images builds the three task images, audits them, writes them
# and their provenance to E2E_IMAGE_EXPORT_DIR, and stops before the cluster
# exists. E2E_PREBUILT_IMAGE_DIR reads that directory back: the images are
# loaded and checked against this run's own commit instead of being built
# again. One driver, so a matrix that builds once and a local run that
# builds for itself execute the same code.
E2E_IMAGE_EXPORT_DIR=${E2E_IMAGE_EXPORT_DIR:-}
E2E_PREBUILT_IMAGE_DIR=${E2E_PREBUILT_IMAGE_DIR:-}
# E2E_RELEASE_MANIFEST names the release-manifest.txt a Release prepare run
# wrote. The candidate operator, its runner and the executor are then the
# prepared images, copied by digest into the task registry, and the chart this
# run packages must be the release's chart asset byte for byte. The fixture and
# the synthetic next release stay this run's own builds.
E2E_RELEASE_MANIFEST=${E2E_RELEASE_MANIFEST:-}
E2E_ENVIRONMENT_FILE=${E2E_ENVIRONMENT_FILE:-}
E2E_REGISTRY_IMAGE=${E2E_REGISTRY_IMAGE:-registry:3@sha256:1be55279f18a2fe1a74edf2664cac61c1bea305b7b4642dab412e7affdcb3e33}
E2E_POSTGRES_SOURCE_IMAGE=${E2E_POSTGRES_SOURCE_IMAGE:-postgres:17-alpine@sha256:18cfe3ef5e6815560c98237d6216d1e5119702fb0f3894c8785dd58b8bbe5d73}
E2E_MYSQL_SOURCE_IMAGE=${E2E_MYSQL_SOURCE_IMAGE:-mysql:8.4@sha256:b3b90af2a6552ae30c266fdb7d5dd55f3afb72404bb78d37fe8a23eb857fd3fb}
# The date support/databases.json says an added line's image was built. Nothing
# else names it, so a run of the default image compares nothing.
E2E_POSTGRES_IMAGE_CREATED=${E2E_POSTGRES_IMAGE_CREATED:-}
E2E_MYSQL_IMAGE_CREATED=${E2E_MYSQL_IMAGE_CREATED:-}
# The server E2E_MYSQL_SOURCE_IMAGE runs, mysql or mariadb. An added line of
# MariaDB names it; the image is held to the release this server declares, and
# every phase runs on it as engine MySQL. The schema phases read it too: Ptah
# names a MariaDB server's plans and Observe reports mariadb.
E2E_MYSQL_SERVER=${E2E_MYSQL_SERVER:-mysql}
# The alerting phase's Prometheus and Alertmanager. Prometheus is the release
# support/tools.json pins promtool from, so the rules run under the evaluator
# their unit tests ran under.
E2E_PROMETHEUS_SOURCE_IMAGE=${E2E_PROMETHEUS_SOURCE_IMAGE:-prom/prometheus:v3.15.0@sha256:efd719c99d83b060d9daefdcf00360461adf279f45ef5391f8d111892118753e}
E2E_ALERTMANAGER_SOURCE_IMAGE=${E2E_ALERTMANAGER_SOURCE_IMAGE:-prom/alertmanager:v0.34.1@sha256:e9733bafb1bdef9b00e25a21f8f99dc26a22224bf16641ad754d1649f4c3357a}
# The data plane's SecretProviderClass row: the Secrets Store CSI driver with
# its two sidecars, and a dev-mode Vault with Vault's CSI provider, installed
# from the two charts pinned by SHA-256 below. The images are the ones those
# chart versions name, pinned by index digest; the run copies the image each
# index names for the cluster's architecture.
E2E_SECRETS_STORE_DRIVER_SOURCE_IMAGE=${E2E_SECRETS_STORE_DRIVER_SOURCE_IMAGE:-registry.k8s.io/csi-secrets-store/driver:v1.6.2@sha256:939ef17f3840e0902fe5d6d16574bdc2e70636994ca0107f52bb3b9bc67df081}
E2E_CSI_NODE_DRIVER_REGISTRAR_SOURCE_IMAGE=${E2E_CSI_NODE_DRIVER_REGISTRAR_SOURCE_IMAGE:-registry.k8s.io/sig-storage/csi-node-driver-registrar:v2.16.0@sha256:ab482308a4921e28a6df09a16ab99a457e9af9641ff44fb1be1a690d07ce8b70}
E2E_CSI_LIVENESS_PROBE_SOURCE_IMAGE=${E2E_CSI_LIVENESS_PROBE_SOURCE_IMAGE:-registry.k8s.io/sig-storage/livenessprobe:v2.18.0@sha256:c4cc074199c045dd73ab85f28897e2a32f4d6f38ffdba4f3b13b8007ccbd3570}
E2E_VAULT_SOURCE_IMAGE=${E2E_VAULT_SOURCE_IMAGE:-docker.io/hashicorp/vault:2.0.4@sha256:5be49781ecf78bfe775c5309c6a4d9f4e9e040b6c885c99eb2b12fb69855e1a2}
E2E_VAULT_CSI_PROVIDER_SOURCE_IMAGE=${E2E_VAULT_CSI_PROVIDER_SOURCE_IMAGE:-docker.io/hashicorp/vault-csi-provider:1.7.4@sha256:6510bbc21b3e39e3f201b726b60bd25ed06fddfb7c6bc044ffff17c5e9958d3c}
E2E_SECRETS_STORE_CHART_URL=https://kubernetes-sigs.github.io/secrets-store-csi-driver/charts/secrets-store-csi-driver-1.6.2.tgz
E2E_SECRETS_STORE_CHART_SHA256=edd883f72bc915ca37c0cf0ca303de47ec15a13b281dd80282a2be271d322738
E2E_VAULT_CHART_URL=https://helm.releases.hashicorp.com/vault-0.34.1.tgz
E2E_VAULT_CHART_SHA256=df4c37fac32496892ff1e1d6fd7954d3a402cc7b1b2b4c2226af11b8a57564c4
E2E_RUN_ID=${E2E_RUN_ID:-}
E2E_API_SERVER_PORT=${E2E_API_SERVER_PORT:-}
E2E_REGISTRY_PORT=${E2E_REGISTRY_PORT:-}
E2E_SSH_TARGET=${E2E_SSH_TARGET:-}
E2E_SSH_PORT=${E2E_SSH_PORT:-}
E2E_DIRECT_HOST_ACCESS=${E2E_DIRECT_HOST_ACCESS:-0}
E2E_DEBUG_LOGS=${E2E_DEBUG_LOGS:-0}
DEBUG_LOG_FOLLOWER_PID=
E2E_RELEASE_CHART_OUTPUT=${E2E_RELEASE_CHART_OUTPUT:-}
# A diagnosis run may leave out the phases between the install and the one
# under investigation. Rebuilding an hour and three quarters of state to reach
# a failure that lives in the last phase is the wrong loop, and the phases in
# between are the bulk of that hour. Naming a phase here removes it from the
# run. A run that removed anything never prints the pass line: it prints its
# own, so neither a reader nor a grep can take it for a lifecycle result.
E2E_DIAGNOSIS_SKIP_PHASES=${E2E_DIAGNOSIS_SKIP_PHASES:-}
SKIPPED_PHASES=

# An imported variable retains its export attribute after reassignment in POSIX
# shells. Clear secret-bearing names before generating task credentials so no
# later host subprocess can inherit their values.
unset REGISTRY_PASSWORD EXTERNAL_PG_ADMIN_PASSWORD EXTERNAL_PG_PASSWORD EXTERNAL_PG_URL

# A command that fails outside a guard calling fail ends the shell with no
# reason printed, and the EXIT trap then dumps diagnostics that explain
# nothing. So fail records that it spoke, in a file rather than a variable
# so that a fail inside a subshell still counts, and the trap says so when
# nothing did.
PHASE_REASON_MARKER=${TMPDIR:-/tmp}/ptah-e2e-reason-kind.$$

fail() {
	printf 'e2e: %s\n' "$*" >&2
	# Tolerant of an unset marker: this function is also extracted and run on
	# its own by a test, and a reporting helper that
	# fails is worse than one that reports nothing.
	if [ -n "${PHASE_REASON_MARKER:-}" ]; then
		: >"$PHASE_REASON_MARKER" 2>/dev/null || true
	fi
	exit 1
}

# The stopwatch. It reads E2E_TIMING_LEDGER, which is named below once the work
# directory exists, and does nothing until then.
. "$ROOT_DIR/hack/e2e-timing.sh"

case "$E2E_STOP_AFTER" in
	'' | bootstrap | cluster | images) ;;
	*) fail "E2E_STOP_AFTER accepts bootstrap, cluster or images, got $E2E_STOP_AFTER" ;;
esac

# The controller-state version every phase asserts against is the one the chart
# it deploys was stamped with, so it is read out of the Makefile that stamps it
# rather than written here again. A second copy of the number agrees with the
# chart only until the contract moves, and the disagreement then surfaces as an
# admission guard refusing a Job an hour into a lifecycle.
CONTROLLER_STATE_VERSION=$(sed -n 's/^CONTROLLER_STATE_VERSION := //p' "$ROOT_DIR/Makefile")
printf '%s\n' "$CONTROLLER_STATE_VERSION" | grep -Eq '^[1-9][0-9]*$' ||
	fail "the Makefile must declare CONTROLLER_STATE_VERSION as a positive integer"

for requested_phase in $E2E_DIAGNOSIS_SKIP_PHASES; do
	case $requested_phase in
		upgrade | ha | assert | cert-rotation | dataplane | migrations | uninstall | reference-data-postgresql | reference-data-mysql) ;;
		*) fail "E2E_DIAGNOSIS_SKIP_PHASES names $requested_phase, which is not a lifecycle phase" ;;
	esac
done

require_command() {
	command -v "$1" >/dev/null 2>&1 || fail "required command is not installed: $1"
}

verify_snapshot_source() (
	# A separate extraction also validates direct private re-entry: ignored files,
	# changed executable modes, and symlinks must not change the tested inputs.
	verification_dir=$(mktemp -d "${TMPDIR:-/tmp}/ptah-operator-e2e-source-verification.XXXXXX")
	SNAPSHOT_VERIFICATION_COMPLETED=0
	# shellcheck disable=SC2317,SC2329 # Invoked by the EXIT trap installed below.
	snapshot_verification_cleanup() {
		status=$?
		[ "$status" -ne 0 ] || [ "$SNAPSHOT_VERIFICATION_COMPLETED" -eq 1 ] || status=1
		trap - EXIT HUP INT TERM
		case "$verification_dir" in
			"${TMPDIR:-/tmp}"/ptah-operator-e2e-source-verification.*)
				rm -rf -- "$verification_dir" || status=1
				;;
			*) status=1 ;;
		esac
		exit "$status"
	}
	trap snapshot_verification_cleanup EXIT
	trap 'exit 130' HUP INT TERM
	mkdir "$verification_dir/source"
	git -C "$SOURCE_REPOSITORY_ROOT" archive --format=tar \
		--output="$verification_dir/source.tar" "$CONTROLLER_REVISION"
	tar -xf "$verification_dir/source.tar" -C "$verification_dir/source"
	git -c core.filemode=true diff --no-index --quiet --no-ext-diff --no-textconv -- \
		"$verification_dir/source" "$ROOT_DIR" ||
		fail "E2E source snapshot differs from the exact operator commit"
	SNAPSHOT_VERIFICATION_COMPLETED=1
)

sha256() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum | awk '{print $1}'
		return
	fi
	shasum -a 256 | awk '{print $1}'
}

dns_name() {
	prefix=$1
	identity=$2
	max_length=${3:-63}
	stem_length=$((max_length - 11))
	slug=$(printf '%s' "$identity" |
		tr '[:upper:]' '[:lower:]' |
		sed -e 's/[^a-z0-9-]/-/g' -e 's/--*/-/g' -e 's/^-//' -e 's/-$//')
	[ -n "$slug" ] || slug=run
	suffix=$(printf '%s' "$identity" | sha256 | cut -c1-10)
	stem=$(printf '%s-%s' "$prefix" "$slug" | cut -c1-"$stem_length" | sed 's/-$//')
	printf '%s-%s\n' "$stem" "$suffix"
}

is_pinned_image() {
	printf '%s\n' "$1" | grep -Eq '^[^[:space:]@]+@sha256:[0-9a-f]{64}$'
}

# postgres_image_major prints the PostgreSQL major version a digest-pinned image
# names in its tag, and nothing for an image that names none. PostgresImageMajor
# in test/e2e/phases carries the same expression for the phases.
postgres_image_major() {
	printf '%s\n' "$1" | sed -nE 's/^[^@]*:([1-9][0-9]*)[^/:@]*@sha256:[0-9a-f]{64}$/\1/p'
}

# mysql_image_line prints the MySQL release line, major.minor, a digest-pinned
# image names in its tag, and nothing for an image that names none.
# MySQLImageLine in test/e2e/phases carries the same expression for the phases.
mysql_image_line() {
	printf '%s\n' "$1" | sed -nE 's/^[^@]*:([1-9][0-9]*\.[0-9]+)([.-][^/:@]*)?@sha256:[0-9a-f]{64}$/\1/p'
}

# mysql_version_line prints the release line, major.minor, of the version an
# official image declares: 26.10 for MySQL's MYSQL_VERSION=26.10.0-1.el9, 12.3
# for MariaDB's MARIADB_VERSION=1:12.3.3+maria~ubu2404, which is a Debian
# version with an epoch. It prints nothing for a value that names no version.
mysql_version_line() {
	printf '%s\n' "$1" | sed -nE 's/^([0-9]+:)?([1-9][0-9]*\.[0-9]+)\.[0-9]+([.+~-][^[:space:]]*)?$/\2/p'
}

# mysql_server_version_variable prints the variable the official image of a
# server declares the release it installs in: MYSQL_VERSION for mysql, and
# MARIADB_VERSION for mariadb. It prints nothing for any other server.
mysql_server_version_variable() {
	case $1 in
	mysql) printf '%s\n' MYSQL_VERSION ;;
	mariadb) printf '%s\n' MARIADB_VERSION ;;
	esac
}

# image_created_on reports whether Docker's created time for an image, the first
# argument, falls on the date the second names.
image_created_on() {
	case $1 in
		"$2"T*) return 0 ;;
	esac
	return 1
}

# postgres_data_directory prints the directory the official image of a major
# version declares as its volume. PostgreSQL 18's image moved it up one level, and
# a mount anywhere else leaves Docker an anonymous volume at the declared path.
postgres_data_directory() {
	if [ "$1" -ge 18 ]; then
		printf '%s\n' /var/lib/postgresql
	else
		printf '%s\n' /var/lib/postgresql/data
	fi
}

# The three images this task builds, each with the role it is loaded back as.
# The role is what keeps the synthetic next release from being taken for the
# candidate: they are built from the same commit and differ only in the manager
# image, so a transfer that mixed them up would install one as the other and
# prove the upgrade path against nothing. The executor is not among them: it is
# Ptah's own release image.
TASK_IMAGE_ROLES='operator next-operator fixture'

task_image_for_role() {
	case $1 in
		operator) printf '%s' "$OPERATOR_IMAGE" ;;
		next-operator) printf '%s' "$NEXT_OPERATOR_IMAGE" ;;
		fixture) printf '%s' "$FIXTURE_BUILD_IMAGE" ;;
		*) fail "no task image has the role $1" ;;
	esac
}


for command_name in docker kind kubectl helm jq ssh git go tar awk sed grep tr cut cksum cmp cp ln mktemp date sleep curl htpasswd openssl mv; do
	require_command "$command_name"
done

# The phases this run executes, and the phases it runs only to stand up what
# they need. A suite that prepares with a phase gets that phase's prerequisites
# and none of its acceptance: preparation is not coverage, and the catalog check
# counts a phase as covered only where it is listed under phases.
SUITE_CATALOG=$ROOT_DIR/support/e2e-suites.json
[ -f "$SUITE_CATALOG" ] || fail "the acceptance suite catalog $SUITE_CATALOG is missing"
if [ "$E2E_SUITE" = all ]; then
	SUITE_PHASES=$(jq -r '[.suites[].phases[]] | join(" ")' "$SUITE_CATALOG") ||
		fail "the acceptance suite catalog could not be read"
	SUITE_PREPARE_PHASES=
else
	# A line smoke is a suite too, one that all leaves out: only the Added
	# database lines workflow names one.
	jq -e --arg suite "$E2E_SUITE" 'any(.suites[], .lineSmokes[]?; .name == $suite)' "$SUITE_CATALOG" >/dev/null ||
		fail "E2E_SUITE names $E2E_SUITE, which is not a suite or a line smoke in $SUITE_CATALOG (or all)"
	SUITE_PHASES=$(jq -r --arg suite "$E2E_SUITE" \
		'.suites[], .lineSmokes[]? | select(.name == $suite) | .phases | join(" ")' "$SUITE_CATALOG")
	SUITE_PREPARE_PHASES=$(jq -r --arg suite "$E2E_SUITE" \
		'.suites[], .lineSmokes[]? | select(.name == $suite) | .prepare | join(" ")' "$SUITE_CATALOG")
fi
[ -n "$SUITE_PHASES" ] || fail "suite $E2E_SUITE runs no phase"
if [ -n "$SUITE_PREPARE_PHASES" ]; then
	printf 'e2e: suite %s runs phases: %s, preparing with %s\n' \
		"$E2E_SUITE" "$SUITE_PHASES" "$SUITE_PREPARE_PHASES"
else
	printf 'e2e: suite %s runs phases: %s\n' "$E2E_SUITE" "$SUITE_PHASES"
fi

# The data plane is the one phase with a preparation mode, because it is the one
# whose namespace other phases work in: it stands that namespace up and runs
# none of its own acceptance. Every other preparation phase runs in full, which
# is how a suite borrows what another phase's acceptance leaves behind. Either
# way it is not coverage: the catalog counts a phase as covered only in the
# suite that lists it under phases.
DATAPLANE_MODE=full
for prepare_phase in $SUITE_PREPARE_PHASES; do
	case $prepare_phase in
		dataplane) DATAPLANE_MODE=prepare ;;
	esac
done

# suite_runs_phase reports whether this run executes the named phase at all,
# either for its own acceptance or to prepare for another phase.
suite_runs_phase() {
	case " $SUITE_PHASES $SUITE_PREPARE_PHASES " in
		*" $1 "*) return 0 ;;
	esac
	return 1
}

# The isolation worker is a second worker node whose label and NoSchedule taint
# share this key, so it runs nothing but the Pods a proof places on it. The
# migration phase cuts it off from the API server during an Apply; the worker
# everything else runs on carries the manager, the databases and the registry,
# and cutting that one off would take all of them with it.
ISOLATION_NODE_KEY=operator.ptah.run/e2e-isolation

# suite_isolation_worker prints true when the cluster this run creates carries
# the isolation worker and false when it must not. A suite declares it in the
# catalog; running every phase in one cluster needs it whenever any suite does.
# A bootstrap that stops before its phases runs no row that isolates a node, so
# the lab it leaves is the four-node cluster the documentation describes.
suite_isolation_worker() {
	if [ "$E2E_STOP_AFTER" = bootstrap ]; then
		printf '%s\n' false
	elif [ "$E2E_SUITE" = all ]; then
		jq -r 'any(.suites[]; .isolationWorker == true)' "$SUITE_CATALOG"
	else
		jq -r --arg suite "$E2E_SUITE" \
			'any(.suites[], .lineSmokes[]?; .name == $suite and .isolationWorker == true)' "$SUITE_CATALOG"
	fi
}
ISOLATION_WORKER=$(suite_isolation_worker) ||
	fail "the acceptance suite catalog could not say whether $E2E_SUITE needs the isolation worker"
case "$ISOLATION_WORKER" in
	true)
		KIND_NODE_COUNT=5
		KIND_ISOLATION_TOPOLOGY='and the isolation worker'
		;;
	false)
		KIND_NODE_COUNT=4
		KIND_ISOLATION_TOPOLOGY='and no isolation worker'
		;;
	*) fail "the acceptance suite catalog answered $ISOLATION_WORKER for whether $E2E_SUITE needs the isolation worker" ;;
esac
printf 'e2e: the cluster has %s nodes, %s\n' "$KIND_NODE_COUNT" "$KIND_ISOLATION_TOPOLOGY"

if ! command -v sha256sum >/dev/null 2>&1 && ! command -v shasum >/dev/null 2>&1; then
	fail "sha256sum or shasum is required"
fi

# The suite runs against Helm 4, which applies server-side. Helm 3 patches
# client-side and leaves the release's objects with no server-side apply
# owner, so a proof that stops and restores a runtime Deployment cannot give
# it back the ownership it had. Refuse here rather than mid-run.
helm_version=$(helm version --template '{{.Version}}' 2>/dev/null || printf '')
case "$helm_version" in
v[4-9]* | v[1-9][0-9]*) ;;
*) fail "Helm 4 or newer is required; found ${helm_version:-no version output}" ;;
esac

case "$SOURCE_REPOSITORY_ROOT" in
	/*) ;;
	*) fail "E2E_SOURCE_REPOSITORY_ROOT must be an absolute path" ;;
esac
[ "$ROOT_DIR" != "$SOURCE_REPOSITORY_ROOT" ] ||
	fail "E2E source snapshot must be isolated from the operator checkout"
[ ! -e "$ROOT_DIR/.git" ] ||
	fail "E2E source snapshot must not contain Git worktree metadata"
printf '%s\n' "$CONTROLLER_REVISION" | grep -Eq '^[0-9a-f]{40}$' ||
	fail "operator source revision must be an exact 40-character lowercase Git commit"
resolved_controller=$(git -C "$SOURCE_REPOSITORY_ROOT" rev-parse --verify "${CONTROLLER_REVISION}^{commit}") ||
	fail "exact operator source commit $CONTROLLER_REVISION is unavailable"
[ "$resolved_controller" = "$CONTROLLER_REVISION" ] ||
	fail "operator source revision resolved to $resolved_controller, expected $CONTROLLER_REVISION"
verify_snapshot_source

[ -n "$K8S_VERSION" ] || fail "K8S_VERSION is required (for example, 1.37.0)"
printf '%s\n' "$K8S_VERSION" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+$' ||
	fail "K8S_VERSION must be an exact major.minor.patch version"
K8S_MAJOR_MINOR=$(printf '%s\n' "$K8S_VERSION" | cut -d. -f1,2)
SUPPORTED_KIND_NODE_IMAGE=$("$ROOT_DIR/hack/e2e-kubernetes-support-image.sh" \
	"$ROOT_DIR/support/kubernetes.json" "$K8S_VERSION") ||
	fail "Kubernetes $K8S_VERSION is not an exact member of support/kubernetes.json"
# The Ptah build this suite verifies is declared once, in the compatibility
# catalog, because the claim the catalog publishes and the build the suite
# actually runs have to be the same build. A default here would be a second
# list, and the first day they disagreed the published matrix would name a
# build nothing ran.
if [ -z "$E2E_PTAH_REVISION" ]; then
	E2E_PTAH_REVISION=$(jq -r '
		[.releases[] | select(.operator == "edge") | .verified[].ptahCommit] | first // empty
	' "$ROOT_DIR/support/ptah.json") ||
		fail "support/ptah.json could not be read for the verified Ptah commit"
	[ -n "$E2E_PTAH_REVISION" ] ||
		fail "support/ptah.json declares no verified Ptah commit for the edge operator"
fi
printf '%s\n' "$E2E_PTAH_REVISION" | grep -Eq '^[0-9a-f]{40}$' ||
	fail "E2E_PTAH_REVISION must be an exact 40-character lowercase Git commit"
# The executor is that build's release image as Ptah published it, pinned by
# digest in the same row. The suite copies it unchanged and builds none.
CATALOG_EXECUTOR_IMAGE=$(jq -r '
	[.releases[] | select(.operator == "edge") | .verified[].ptahImage] | first // empty
' "$ROOT_DIR/support/ptah.json") ||
	fail "support/ptah.json could not be read for the verified Ptah image"
is_pinned_image "$CATALOG_EXECUTOR_IMAGE" ||
	fail "support/ptah.json declares no digest-pinned Ptah image for the edge operator"
CATALOG_PTAH_VERSION=$(jq -r '
	[.releases[] | select(.operator == "edge") | .verified[].ptahDescribe] | first // empty
' "$ROOT_DIR/support/ptah.json") ||
	fail "support/ptah.json could not be read for the verified Ptah version"
[ -n "$CATALOG_PTAH_VERSION" ] ||
	fail "support/ptah.json declares no Ptah version for the edge operator"
PTAH_COMMIT=$E2E_PTAH_REVISION
if [ -z "$KIND_NODE_IMAGE" ]; then
	KIND_NODE_IMAGE=$SUPPORTED_KIND_NODE_IMAGE
fi
[ "$KIND_NODE_IMAGE" = "$SUPPORTED_KIND_NODE_IMAGE" ] ||
	fail "KIND_NODE_IMAGE must match the digest-pinned support manifest entry for Kubernetes $K8S_VERSION"
is_pinned_image "$KIND_NODE_IMAGE" ||
	fail "KIND_NODE_IMAGE must be pinned with @sha256:<64 lowercase hex>"
case "$KIND_NODE_IMAGE" in
	kindest/node:v"$K8S_VERSION"@sha256:*) ;;
	*) fail "KIND_NODE_IMAGE version does not match K8S_VERSION $K8S_VERSION" ;;
esac

EXPECTED_KIND_VERSION=$(jq -r '.kindVersion // empty' "$ROOT_DIR/support/kubernetes.json")
[ -n "$EXPECTED_KIND_VERSION" ] || fail "support manifest does not declare kindVersion"
ACTUAL_KIND_VERSION=$(kind version | awk '{print $2}')
[ "$ACTUAL_KIND_VERSION" = "$EXPECTED_KIND_VERSION" ] ||
	fail "kind $EXPECTED_KIND_VERSION is required, got $ACTUAL_KIND_VERSION"

# kind puts the API servers of a cluster with more than one control plane
# behind a load balancer container. It names the image in
# pkg/cluster/internal/loadbalancer and leaves the pull to docker run, which
# tries once, so one failed fetch from Docker Hub's CDN ended job 138101616585
# in kind create cluster. The manifest pins that reference by digest beside
# the kind version it was read from, and verify-kubernetes-support.go refuses
# a kindVersion the pin was not read from.
KIND_LOAD_BALANCER_IMAGE=$(jq -r --arg kind "$EXPECTED_KIND_VERSION" \
	'if .kindLoadBalancer.kindVersion == $kind then .kindLoadBalancer.image // empty else empty end' \
	"$ROOT_DIR/support/kubernetes.json")
[ -n "$KIND_LOAD_BALANCER_IMAGE" ] ||
	fail "support manifest pins no load balancer image read from kind $EXPECTED_KIND_VERSION"
is_pinned_image "$KIND_LOAD_BALANCER_IMAGE" ||
	fail "kind load balancer image $KIND_LOAD_BALANCER_IMAGE must be pinned with @sha256:<64 lowercase hex>"
# The name kind runs, and the same image by its pinned digest.
KIND_LOAD_BALANCER_REFERENCE=${KIND_LOAD_BALANCER_IMAGE%@*}
KIND_LOAD_BALANCER_PINNED=${KIND_LOAD_BALANCER_REFERENCE%:*}@${KIND_LOAD_BALANCER_IMAGE#*@}

if [ -n "$E2E_IMAGE_EXPORT_DIR" ] && [ -n "$E2E_PREBUILT_IMAGE_DIR" ]; then
	fail "E2E_IMAGE_EXPORT_DIR writes the task images and E2E_PREBUILT_IMAGE_DIR reads them; name one"
fi
if [ -n "$E2E_IMAGE_EXPORT_DIR" ] && [ "$E2E_STOP_AFTER" != images ]; then
	fail "E2E_IMAGE_EXPORT_DIR is written by E2E_STOP_AFTER=images, which this run is not"
fi
if [ "$E2E_STOP_AFTER" = images ] && [ -z "$E2E_IMAGE_EXPORT_DIR" ]; then
	fail "E2E_STOP_AFTER=images requires E2E_IMAGE_EXPORT_DIR to name where to write them"
fi
if [ -n "$E2E_PREBUILT_IMAGE_DIR" ] && [ ! -f "$E2E_PREBUILT_IMAGE_DIR/images.json" ]; then
	fail "E2E_PREBUILT_IMAGE_DIR must hold the images.json an E2E_STOP_AFTER=images run wrote"
fi
if [ -n "$E2E_PREBUILT_IMAGE_DIR" ] && [ "$E2E_STOP_AFTER" = cluster ]; then
	fail "E2E_STOP_AFTER=cluster loads no task image, so the images E2E_PREBUILT_IMAGE_DIR names would go unread"
fi
if [ -n "$E2E_ENVIRONMENT_FILE" ] && [ "$E2E_STOP_AFTER" = cluster ]; then
	fail "E2E_STOP_AFTER=cluster keeps no environment, so E2E_ENVIRONMENT_FILE would not be written"
fi
if [ -n "$E2E_RELEASE_CHART_OUTPUT" ] && [ "$E2E_STOP_AFTER" = cluster ]; then
	fail "E2E_STOP_AFTER=cluster stops before the chart is exported, so E2E_RELEASE_CHART_OUTPUT would not be written"
fi
if [ -n "$E2E_EXECUTOR_IMAGE" ]; then
	is_pinned_image "$E2E_EXECUTOR_IMAGE" ||
		fail "E2E_EXECUTOR_IMAGE must be pinned with @sha256:<64 lowercase hex> when provided"
fi
if [ -n "$E2E_RUNNER_IMAGE" ]; then
	is_pinned_image "$E2E_RUNNER_IMAGE" ||
		fail "E2E_RUNNER_IMAGE must be pinned with @sha256:<64 lowercase hex> when provided"
fi
for source_image in "$E2E_REGISTRY_IMAGE" "$E2E_POSTGRES_SOURCE_IMAGE" "$E2E_MYSQL_SOURCE_IMAGE" \
	"$E2E_PROMETHEUS_SOURCE_IMAGE" "$E2E_ALERTMANAGER_SOURCE_IMAGE"; do
	is_pinned_image "$source_image" ||
		fail "registry, database and monitoring source images must be pinned by digest: $source_image"
done
# The release line this run proves is the source image's tag, and the fixtures
# below are held to it, so a run on another server cannot report this line.
E2E_POSTGRES_MAJOR=$(postgres_image_major "$E2E_POSTGRES_SOURCE_IMAGE")
[ -n "$E2E_POSTGRES_MAJOR" ] ||
	fail "E2E_POSTGRES_SOURCE_IMAGE must name a PostgreSQL major version in its tag: $E2E_POSTGRES_SOURCE_IMAGE"
EXTERNAL_PG_DATA_DIRECTORY=$(postgres_data_directory "$E2E_POSTGRES_MAJOR")
E2E_MYSQL_LINE=$(mysql_image_line "$E2E_MYSQL_SOURCE_IMAGE")
[ -n "$E2E_MYSQL_LINE" ] ||
	fail "E2E_MYSQL_SOURCE_IMAGE must name a MySQL release line, such as 8.4, in its tag: $E2E_MYSQL_SOURCE_IMAGE"
mysql_version_variable=$(mysql_server_version_variable "$E2E_MYSQL_SERVER")
[ -n "$mysql_version_variable" ] ||
	fail "E2E_MYSQL_SERVER must be mysql or mariadb: $E2E_MYSQL_SERVER"

# release_manifest_field prints the value of the one NAME= line the release
# manifest carries, and fails on a field that is missing or repeated.
release_manifest_field() {
	[ "$(grep -c "^$1=" "$E2E_RELEASE_MANIFEST" || true)" = 1 ] || return 1
	sed -n "s/^$1=//p" "$E2E_RELEASE_MANIFEST"
}

# What every runtime byte and the chart are built from. A harness commit may
# differ from the release source only outside these paths, so the phases assert
# against the code the prepared images were built from. support/ptah.json is not
# one of them: its runtime input is the executor pin, which read_release_manifest
# compares field by field, and the release procedure adds the release's own row
# to the catalog after tagging.
RELEASE_RUNTIME_PATHS='api cmd internal config charts go.mod go.sum Dockerfile'
RELEASE_SOURCE_SHA=
RELEASE_OPERATOR_IMAGE=
RELEASE_EXECUTOR_IMAGE=
RELEASE_CHART_SHA256=
RELEASE_IMAGES_FILE=
# CANDIDATE_REVISION is the revision the installed candidate manager records.
# A run of its own build installs CONTROLLER_REVISION; a release run installs
# the release's image, which was built from the release source. The snapshot,
# the builds and the synthetic next release stay at CONTROLLER_REVISION.
CANDIDATE_REVISION=$CONTROLLER_REVISION

# read_release_manifest reads the release this run installs and refuses a
# manifest that is incomplete, names an executor the catalog does not pin, or
# was built from runtime sources the harness revision has changed.
read_release_manifest() {
	{ [ -f "$E2E_RELEASE_MANIFEST" ] && [ ! -L "$E2E_RELEASE_MANIFEST" ]; } ||
		fail "E2E_RELEASE_MANIFEST must name a regular file"
	{ [ -z "$E2E_EXECUTOR_IMAGE" ] && [ -z "$E2E_RUNNER_IMAGE" ]; } ||
		fail "E2E_RELEASE_MANIFEST names the executor and runner; E2E_EXECUTOR_IMAGE and E2E_RUNNER_IMAGE would name others"
	[ "$E2E_STOP_AFTER" != images ] ||
		fail "E2E_STOP_AFTER=images exports this run's own builds, which a release manifest replaces"
	[ "$E2E_STOP_AFTER" != cluster ] ||
		fail "E2E_STOP_AFTER=cluster installs nothing, so the images and the chart a release manifest names would go unread"
	RELEASE_SOURCE_SHA=$(release_manifest_field source-sha) ||
		fail "the release manifest must carry exactly one source-sha"
	RELEASE_OPERATOR_IMAGE=$(release_manifest_field image) ||
		fail "the release manifest must carry exactly one image"
	RELEASE_EXECUTOR_IMAGE=$(release_manifest_field executor) ||
		fail "the release manifest must carry exactly one executor"
	release_ptah_commit=$(release_manifest_field executor-ptah-commit) ||
		fail "the release manifest must carry exactly one executor-ptah-commit"
	release_ptah_version=$(release_manifest_field executor-ptah-version) ||
		fail "the release manifest must carry exactly one executor-ptah-version"
	RELEASE_CHART_SHA256=$(release_manifest_field chart-asset-sha256) ||
		fail "the release manifest must carry exactly one chart-asset-sha256"
	printf '%s\n' "$RELEASE_SOURCE_SHA" | grep -Eq '^[0-9a-f]{40}$' ||
		fail "the release source-sha is not a full commit"
	printf '%s\n' "$RELEASE_CHART_SHA256" | grep -Eq '^[0-9a-f]{64}$' ||
		fail "the release chart-asset-sha256 is not a SHA-256"
	is_pinned_image "$RELEASE_OPERATOR_IMAGE" ||
		fail "the release image is not pinned by digest: $RELEASE_OPERATOR_IMAGE"
	[ "$RELEASE_EXECUTOR_IMAGE" = "$CATALOG_EXECUTOR_IMAGE" ] ||
		fail "the release executor is $RELEASE_EXECUTOR_IMAGE and the catalog pins $CATALOG_EXECUTOR_IMAGE"
	[ "$release_ptah_commit" = "$E2E_PTAH_REVISION" ] ||
		fail "the release executor carries Ptah $release_ptah_commit and the catalog pins $E2E_PTAH_REVISION"
	[ -n "$release_ptah_version" ] || fail "the release manifest names no executor Ptah version"
	if [ -n "$E2E_PTAH_VERSION" ] && [ "$E2E_PTAH_VERSION" != "$release_ptah_version" ]; then
		fail "E2E_PTAH_VERSION $E2E_PTAH_VERSION differs from the release executor's $release_ptah_version"
	fi
	E2E_PTAH_VERSION=$release_ptah_version
	CANDIDATE_REVISION=$RELEASE_SOURCE_SHA
	git -C "$SOURCE_REPOSITORY_ROOT" cat-file -e "${RELEASE_SOURCE_SHA}^{commit}" 2>/dev/null ||
		fail "release source $RELEASE_SOURCE_SHA is not in the operator checkout; fetch it first"
	# shellcheck disable=SC2086 # the runtime paths are separate pathspecs.
	release_runtime_changes=$(git -C "$SOURCE_REPOSITORY_ROOT" diff --name-only \
		"$RELEASE_SOURCE_SHA" "$CONTROLLER_REVISION" -- $RELEASE_RUNTIME_PATHS) ||
		fail "could not compare the harness revision with release source $RELEASE_SOURCE_SHA"
	[ -z "$release_runtime_changes" ] ||
		fail "harness revision $CONTROLLER_REVISION changes runtime sources of release $RELEASE_SOURCE_SHA: $(printf '%s' "$release_runtime_changes" | tr '\n' ' ')"
	printf 'e2e: release manifest %s: source %s, image %s, executor %s\n' \
		"$(sha256 <"$E2E_RELEASE_MANIFEST")" "$RELEASE_SOURCE_SHA" \
		"$RELEASE_OPERATOR_IMAGE" "$RELEASE_EXECUTOR_IMAGE"
}
# verify_release_chart refuses a packaged chart that is not the release's chart
# asset: the run would install a chart nobody released.
verify_release_chart() {
	[ "$1" = "$RELEASE_CHART_SHA256" ] ||
		fail "the packaged chart is $1 and the release chart asset is $RELEASE_CHART_SHA256"
}
if [ -n "$E2E_RELEASE_MANIFEST" ]; then
	read_release_manifest
else
	E2E_EXECUTOR_IMAGE=${E2E_EXECUTOR_IMAGE:-$CATALOG_EXECUTOR_IMAGE}
	if [ "$E2E_EXECUTOR_IMAGE" = "$CATALOG_EXECUTOR_IMAGE" ]; then
		E2E_PTAH_VERSION=${E2E_PTAH_VERSION:-$CATALOG_PTAH_VERSION}
	fi
fi

case "$DOCKER_CONTEXT" in
	default | orbstack)
		fail "Docker context $DOCKER_CONTEXT is not allowed; use an explicit remote context"
	;;
	'')
		fail "DOCKER_CONTEXT must name an explicit remote context"
	;;
esac

docker --context "$DOCKER_CONTEXT" context inspect "$DOCKER_CONTEXT" >/dev/null
DOCKER_ENDPOINT=$(docker --context "$DOCKER_CONTEXT" context inspect \
	--format '{{ (index .Endpoints "docker").Host }}' "$DOCKER_CONTEXT")
case "$DOCKER_ENDPOINT" in
	ssh://*) ;;
	*) fail "Docker context $DOCKER_CONTEXT must use an SSH endpoint, got $DOCKER_ENDPOINT" ;;
esac
docker --context "$DOCKER_CONTEXT" info >/dev/null
BUILDX_PLUGIN_PATH=$(docker --context "$DOCKER_CONTEXT" info \
	--format '{{range .ClientInfo.Plugins}}{{if eq .Name "buildx"}}{{.Path}}{{end}}{{end}}')
printf '%s\n' "$BUILDX_PLUGIN_PATH" | grep -Eq '^/[^[:cntrl:]]+$' ||
	fail "Docker Buildx plugin path must be absolute"
[ -x "$BUILDX_PLUGIN_PATH" ] ||
	fail "Docker Buildx plugin is not executable: $BUILDX_PLUGIN_PATH"
docker --context "$DOCKER_CONTEXT" buildx inspect "$DOCKER_CONTEXT" >/dev/null 2>&1 ||
	fail "Docker context $DOCKER_CONTEXT must expose a working Buildx builder"

ssh_authority=${DOCKER_ENDPOINT#ssh://}
ssh_authority=${ssh_authority%%/*}
if [ -z "$E2E_SSH_TARGET" ]; then
	case "$ssh_authority" in
		*:*:*)
			fail "set E2E_SSH_TARGET and E2E_SSH_PORT for an IPv6 or nonstandard SSH Docker endpoint"
		;;
		*:*)
			E2E_SSH_PORT=${E2E_SSH_PORT:-${ssh_authority##*:}}
			E2E_SSH_TARGET=${ssh_authority%:*}
		;;
		*) E2E_SSH_TARGET=$ssh_authority ;;
	esac
fi
[ -n "$E2E_SSH_TARGET" ] || fail "could not derive the SSH target from Docker context $DOCKER_CONTEXT"
case "$E2E_SSH_TARGET" in
	-* | *[![:graph:]]*) fail "E2E_SSH_TARGET contains unsupported characters" ;;
esac
if [ -n "$E2E_SSH_PORT" ]; then
	printf '%s\n' "$E2E_SSH_PORT" | grep -Eq '^[0-9]+$' || fail "E2E_SSH_PORT must be numeric"
	if [ "$E2E_SSH_PORT" -lt 1 ] || [ "$E2E_SSH_PORT" -gt 65535 ]; then
		fail "E2E_SSH_PORT must be between 1 and 65535"
	fi
fi
case "$E2E_DIRECT_HOST_ACCESS" in
0 | 1) ;;
*) fail "E2E_DIRECT_HOST_ACCESS must be 0 or 1" ;;
esac
if [ "$E2E_DIRECT_HOST_ACCESS" -eq 1 ] && [ "${CI:-}" != true ]; then
	fail "E2E_DIRECT_HOST_ACCESS is reserved for an ephemeral CI host"
fi
# The mirror image of the rule above. Manager and execution-Job logs carry
# the database and registry credentials this operator exists to keep away
# from the controller, and diagnostics run at the moment a credential
# boundary failed. A pull-request run log is public, so the one place the
# raw logs must never be printed is the one place they are always kept.
case "$E2E_DEBUG_LOGS" in
0 | 1) ;;
*) fail "E2E_DEBUG_LOGS must be 0 or 1" ;;
esac
if [ "$E2E_DEBUG_LOGS" -eq 1 ] && [ "${CI:-}" = true ]; then
	fail "E2E_DEBUG_LOGS prints credentials and is refused on CI, where the run log is public"
fi

if [ -z "$E2E_RUN_ID" ]; then
	git_revision=$(printf '%s' "$CONTROLLER_REVISION" | cut -c1-10)
	E2E_RUN_ID="local-${git_revision}-$$"
fi
identity="${K8S_VERSION}-${E2E_RUN_ID}"
# kind names an HA cluster's load balancer container
# "<cluster>-external-load-balancer". That suffix is 23 bytes and appears
# nowhere in this script, so the bound comes from the limit rather than
# from the longest name spelled here. The limit is the 63-byte DNS label,
# not Docker's 64-byte hostname: at 64 the daemon accepts the container
# and CNI installation then fails resolving it. 63 - 23 = 40.
CLUSTER_NAME=$(dns_name ptah-e2e "$identity" 40)
OPERATOR_NAMESPACE=$(dns_name ptah-system "$identity")
CRD_PROOF_NAMESPACE=$(dns_name ptah-crd-proof "$identity")
# Force the runtime ReplicaSet-to-Pod generated-name truncation boundary in
# every supported-minor run, independently of the caller's run ID length.
RUNTIME_FULLNAME=$(dns_name ptah-runtime-generated-name-prefix-boundary-proof "$identity" 60)
[ "${#RUNTIME_FULLNAME}" -eq 60 ] || fail "runtime fullname boundary fixture must be exactly 60 characters"
MANAGER_PULL_SECRET=$(dns_name ptah-manager-pull "$identity")
HA_TEST_NAMESPACE=$(dns_name ptah-test-ha "$identity")
TEARDOWN_NAMESPACE=$(dns_name ptah-test-teardown "$identity")
TEST_NAMESPACE=$(dns_name ptah-test-a "$identity")
FOREIGN_NAMESPACE=$(dns_name ptah-test-b "$identity")
# Leave room for the chart name and its longest resource suffix.
HELM_RELEASE=$(dns_name ptah "$identity" 35)
IMAGE_REPOSITORY=ptah-operator-e2e.local/ptah-operator
IMAGE_TAG=$(printf '%s' "$identity" | sha256 | cut -c1-16)
OPERATOR_IMAGE="${IMAGE_REPOSITORY}:${IMAGE_TAG}"
NEXT_IMAGE_REPOSITORY=ptah-operator-e2e.local/ptah-operator-next
NEXT_OPERATOR_IMAGE="${NEXT_IMAGE_REPOSITORY}:${IMAGE_TAG}"
FIXTURE_BUILD_IMAGE="ptah-operator-e2e.local/e2e-fixture:${IMAGE_TAG}"
REGISTRY_CONTAINER=$(dns_name ptah-registry "$identity" 63)
REGISTRY_SERVICE=e2e-registry
REGISTRY_DNS_NAME="${REGISTRY_SERVICE}.${TEST_NAMESPACE}.svc.cluster.local"
REGISTRY_HOST="${REGISTRY_DNS_NAME}:5000"
EXTERNAL_PG_CONTAINER=$(dns_name ptah-postgresql-external "$identity" 63)
EXTERNAL_PG_SERVICE=e2e-postgresql-external
EXTERNAL_PG_DNS_NAME="${EXTERNAL_PG_SERVICE}.${TEST_NAMESPACE}.svc.cluster.local"
EXTERNAL_PG_ADMIN_USER=postgres
EXTERNAL_PG_ADMIN_DATABASE=postgres
EXTERNAL_PG_USER=ptah_external
EXTERNAL_PG_DATABASE=ptah_external
TLS_PROXY_SERVICE=e2e-registry-tls
TLS_PROXY_DNS_NAME="${TLS_PROXY_SERVICE}.${TEST_NAMESPACE}.svc.cluster.local"
REMOTE_REGISTRY=127.0.0.1
REGISTRY_USERNAME=ptah_e2e
registry_credential_suffix=$(printf '%s-registry-auth' "$identity" | sha256 | cut -c1-24)
REGISTRY_PASSWORD="e2eRegistry${registry_credential_suffix}Q7"
external_pg_credential_suffix=$(printf '%s-postgresql-external' "$identity" | sha256 | cut -c1-24)
EXTERNAL_PG_PASSWORD="e2eExternalPg${external_pg_credential_suffix}Q7"
external_pg_admin_credential_suffix=$(printf '%s-postgresql-admin' "$identity" | sha256 | cut -c1-24)
EXTERNAL_PG_ADMIN_PASSWORD="e2eExternalPgAdmin${external_pg_admin_credential_suffix}Q7"
[ "$EXTERNAL_PG_ADMIN_PASSWORD" != "$EXTERNAL_PG_PASSWORD" ] ||
	fail "external PostgreSQL admin and application credentials must differ"

# Both published ports have to stay below the kernel's ephemeral range. A port
# inside it is handed out as the source port of an outgoing connection, and the
# image pulls this suite makes immediately before creating the cluster open
# enough of them that the bind kind performs afterwards loses the race:
#
#   failed to bind host port for 127.0.0.1:47966:172.18.0.6:6443/tcp:
#   address already in use
#
# The port and the Kubernetes version move between occurrences, which is what a
# race looks like from the outside. The registry port has never hit it, and that
# asymmetry is the measurement: its range already sits below the floor, while
# the API server range used to put 86 percent of its ports above it.
EPHEMERAL_PORT_FLOOR=32768
if [ -r /proc/sys/net/ipv4/ip_local_port_range ]; then
	EPHEMERAL_PORT_FLOOR=$(awk '{print $1}' /proc/sys/net/ipv4/ip_local_port_range)
fi

if [ -z "$E2E_API_SERVER_PORT" ]; then
	port_seed=$(printf '%s' "$CLUSTER_NAME" | cksum | awk '{print $1}')
	E2E_API_SERVER_PORT=$((29000 + port_seed % 3768))
fi
printf '%s\n' "$E2E_API_SERVER_PORT" | grep -Eq '^[0-9]+$' || fail "E2E_API_SERVER_PORT must be numeric"
if [ "$E2E_API_SERVER_PORT" -lt 1024 ] || [ "$E2E_API_SERVER_PORT" -gt 65535 ]; then
	fail "E2E_API_SERVER_PORT must be between 1024 and 65535"
fi
if [ -z "$E2E_REGISTRY_PORT" ]; then
	registry_seed=$(printf '%s-registry' "$CLUSTER_NAME" | cksum | awk '{print $1}')
	E2E_REGISTRY_PORT=$((20000 + registry_seed % 9000))
fi
printf '%s\n' "$E2E_REGISTRY_PORT" | grep -Eq '^[0-9]+$' || fail "E2E_REGISTRY_PORT must be numeric"
if [ "$E2E_REGISTRY_PORT" -lt 1024 ] || [ "$E2E_REGISTRY_PORT" -gt 65535 ]; then
	fail "E2E_REGISTRY_PORT must be between 1024 and 65535"
fi
# Checked after both ports are known, so an explicitly supplied port is held to
# the same rule as a derived one: the race does not care which chose it.
for published_port in "$E2E_API_SERVER_PORT" "$E2E_REGISTRY_PORT"; do
	if [ "$published_port" -ge "$EPHEMERAL_PORT_FLOOR" ]; then
		fail "published port $published_port is at or above the kernel ephemeral floor $EPHEMERAL_PORT_FLOOR, so the kernel can hand it to an outgoing connection before the cluster binds it; set E2E_API_SERVER_PORT and E2E_REGISTRY_PORT below the floor"
	fi
done

REMOTE_REGISTRY="127.0.0.1:${E2E_REGISTRY_PORT}"

export DOCKER_HOST="$DOCKER_ENDPOINT"
export KIND_EXPERIMENTAL_PROVIDER=docker
unset DOCKER_CERT_PATH DOCKER_TLS_VERIFY

if [ -n "$E2E_EXECUTOR_IMAGE" ] && [ -z "$E2E_PTAH_VERSION" ]; then
	fail "E2E_PTAH_VERSION is required when E2E_EXECUTOR_IMAGE supplies an external Ptah build"
fi

WORK_DIR=$(mktemp -d "${TMPDIR:-/tmp}/ptah-operator-e2e.XXXXXX")
chmod 700 "$WORK_DIR"
# Where this run's stage durations land. It is exported so every phase appends
# its own scenarios to the same ledger, and it lives beside the work directory
# the retention branch keeps, so a failed run's timings survive with it.
E2E_TIMING_LEDGER=${E2E_TIMING_LEDGER:-$WORK_DIR/timings.jsonl}
E2E_TIMING_CONTEXT=${E2E_TIMING_CONTEXT:-$WORK_DIR/timing-context.json}
export E2E_TIMING_LEDGER
: >"$E2E_TIMING_LEDGER" || fail "the timing ledger $E2E_TIMING_LEDGER could not be created"
timing_begin bootstrap preflight
KUBECONFIG_FILE=$WORK_DIR/kubeconfig
KIND_CONFIG=$WORK_DIR/kind.yaml
TUNNEL_LOG=$WORK_DIR/ssh-tunnel.log
REGISTRY_HOSTS_FILE=$WORK_DIR/registry-hosts.toml
REGISTRY_HTPASSWD_FILE=$WORK_DIR/registry.htpasswd
REGISTRY_NETRC_FILE=$WORK_DIR/registry.netrc
REGISTRY_PASSWORD_FILE=$WORK_DIR/registry.password
REGISTRY_CREDENTIALS_FILE=$WORK_DIR/registry-credentials.json
EXTERNAL_PG_ENV_FILE=$WORK_DIR/external-postgresql.env
EXTERNAL_PG_ADMIN_PASSWORD_FILE=$WORK_DIR/external-postgresql-admin.password
EXTERNAL_PG_PASSWORD_FILE=$WORK_DIR/external-postgresql.password
EXTERNAL_PG_CREDENTIALS_FILE=$WORK_DIR/external-postgresql-credentials.json
EXTERNAL_PG_BOOTSTRAP_SQL_FILE=$WORK_DIR/external-postgresql-bootstrap.sql
NODE_READINESS_FILE=$WORK_DIR/node-readiness.json
KIND_NODE_INVENTORY_FILE=$WORK_DIR/kind-node-inventory.txt
API_SERVER_ENDPOINT_INVENTORY_FILE=$WORK_DIR/api-server-endpoints.json
API_SERVER_ENDPOINT_ADDRESS_FILE=$WORK_DIR/api-server-endpoint-addresses.txt
TLS_PROXY_DIR=$WORK_DIR/tls-proxy
TLS_PROXY_CA_KEY_FILE=$TLS_PROXY_DIR/ca.key
TLS_PROXY_CA_FILE=$TLS_PROXY_DIR/ca.crt
TLS_PROXY_CA_CONFIG_FILE=$TLS_PROXY_DIR/ca.conf
TLS_PROXY_CERT_KEY_FILE=$TLS_PROXY_DIR/tls.key
TLS_PROXY_CERT_REQUEST_FILE=$TLS_PROXY_DIR/tls.csr
TLS_PROXY_CERT_FILE=$TLS_PROXY_DIR/tls.crt
TLS_PROXY_CERT_EXT_FILE=$TLS_PROXY_DIR/server.ext
IMAGE_AUDIT_ARCHIVE=$WORK_DIR/image-audit.tar
CHART_PACKAGE_DIR=$WORK_DIR/chart-package
NEXT_CHART_PACKAGE_DIR=$WORK_DIR/next-chart-package
NEXT_SOURCE_ARCHIVE=$WORK_DIR/next-source.tar
NEXT_BUILD_CONTEXT=$WORK_DIR/next-source
CANDIDATE_VALUES_FILE=$WORK_DIR/candidate-values.json
NEXT_VALUES_FILE=$WORK_DIR/next-values.json
CLUSTER_CREATED=0
DEBUG_LOG_DIR=$WORK_DIR/debug-pod-logs
IMAGE_CREATED=0
IMAGE_AUDIT_CONTAINER_CREATED=0
IMAGE_AUDIT_CONTAINER_ID=
REGISTRY_CREATED=0
REGISTRY_CONTAINER_ID=
EXTERNAL_PG_CREATED=0
EXTERNAL_PG_CONTAINER_ID=
EXTERNAL_PG_IP=
KIND_NODE_IMAGE_CREATED=0
KIND_LOAD_BALANCER_IMAGE_CREATED=0
KIND_LOAD_BALANCER_IMAGE_ID=
KIND_NETWORK_CREATED=0
CREATED_IMAGE_REFS=
RELEASE_CHART_OUTPUT_PARENT=
RELEASE_CHART_OUTPUT_TEMP=
TUNNEL_PID=
TUNNEL_FORWARD=
IMAGE_AUDIT_CONTAINER=$(dns_name ptah-image-audit "$identity" 63)
TASK_CLAIM_VOLUME=$(dns_name ptah-e2e-claim "$identity" 63)
TASK_CLAIM_TOKEN=$(openssl rand -hex 16)
TASK_CLAIM_CREATE_STARTED=0
TASK_CLAIM_ACQUIRED=0

SELECTED_DOCKER_CONTEXT=$DOCKER_CONTEXT
TASK_DOCKER_CONTEXT=$(dns_name ptah-e2e-docker "$identity" 63)
DOCKER_CLI_CONFIG=$WORK_DIR/docker-cli

umask 077
printf '%s' "$REGISTRY_PASSWORD" >"$REGISTRY_PASSWORD_FILE"
jq -n \
	--arg username "$REGISTRY_USERNAME" \
	--rawfile password "$REGISTRY_PASSWORD_FILE" \
	'{username: $username, password: $password}' >"$REGISTRY_CREDENTIALS_FILE"
chmod 600 "$REGISTRY_PASSWORD_FILE" "$REGISTRY_CREDENTIALS_FILE"
printf '%s' "$EXTERNAL_PG_PASSWORD" >"$EXTERNAL_PG_PASSWORD_FILE"
printf '%s' "$EXTERNAL_PG_ADMIN_PASSWORD" >"$EXTERNAL_PG_ADMIN_PASSWORD_FILE"
printf '%s\n' "$EXTERNAL_PG_PASSWORD" | grep -Eq '^[A-Za-z0-9]+$' ||
	fail "external PostgreSQL application password is not SQL-literal safe"
{
	printf 'POSTGRES_USER=%s\n' "$EXTERNAL_PG_ADMIN_USER"
	printf 'POSTGRES_PASSWORD='
	cat "$EXTERNAL_PG_ADMIN_PASSWORD_FILE"
	printf '\nPOSTGRES_DB=%s\n' "$EXTERNAL_PG_ADMIN_DATABASE"
	printf 'PGDATA=%s/pgdata\n' "$EXTERNAL_PG_DATA_DIRECTORY"
} >"$EXTERNAL_PG_ENV_FILE"
{
	printf "CREATE ROLE %s WITH LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS PASSWORD '%s';\n" \
		"$EXTERNAL_PG_USER" "$EXTERNAL_PG_PASSWORD"
	printf 'CREATE DATABASE %s OWNER %s;\n' "$EXTERNAL_PG_DATABASE" "$EXTERNAL_PG_USER"
} >"$EXTERNAL_PG_BOOTSTRAP_SQL_FILE"
jq -n \
	--arg username "$EXTERNAL_PG_USER" \
	--rawfile password "$EXTERNAL_PG_PASSWORD_FILE" \
	--arg database "$EXTERNAL_PG_DATABASE" \
	--arg authority "${EXTERNAL_PG_DNS_NAME}:5432" '
      {
        username: $username,
        password: $password,
        database: $database,
        url: ("postgres://" + $username + ":" + $password + "@" + $authority + "/" +
          $database + "?sslmode=disable")
      }
    ' \
	>"$EXTERNAL_PG_CREDENTIALS_FILE"
chmod 600 \
	"$EXTERNAL_PG_ENV_FILE" "$EXTERNAL_PG_ADMIN_PASSWORD_FILE" \
	"$EXTERNAL_PG_PASSWORD_FILE" "$EXTERNAL_PG_CREDENTIALS_FILE" \
	"$EXTERNAL_PG_BOOTSTRAP_SQL_FILE"
unset EXTERNAL_PG_ADMIN_PASSWORD EXTERNAL_PG_PASSWORD EXTERNAL_PG_URL

image_identity() {
	docker --context "$DOCKER_CONTEXT" image inspect --format '{{ .Id }}' "$1" 2>/dev/null
}

# The classic image store identifies an image by its config; containerd uses
# its manifest. Accept that difference only when the archive's authenticated
# manifest binds the two digests. A tag, role label or unchecked JSON is not
# evidence that a different loaded identity contains the prepared image.
image_identity_matches_archive() (
	identity_archive=$1
	identity_expected=$2
	identity_loaded=$3
	[ "$identity_expected" != "$identity_loaded" ] || return 0
	for identity_digest in "$identity_expected" "$identity_loaded"; do
		printf '%s\n' "$identity_digest" | grep -Eq '^sha256:[0-9a-f]{64}$' || return 1
	done
	identity_document=$WORK_DIR/image-identity-manifest.json
	for identity_manifest in "$identity_expected" "$identity_loaded"; do
		identity_config=$identity_expected
		[ "$identity_manifest" != "$identity_expected" ] || identity_config=$identity_loaded
		tar -xOf "$identity_archive" "blobs/sha256/${identity_manifest#sha256:}" \
			>"$identity_document" 2>/dev/null || continue
		[ "sha256:$(sha256 <"$identity_document")" = "$identity_manifest" ] || continue
		jq -e --arg config "$identity_config" '
          .schemaVersion == 2 and
          (.mediaType == "application/vnd.oci.image.manifest.v1+json" or
           .mediaType == "application/vnd.docker.distribution.manifest.v2+json") and
          .config.digest == $config and
          (.config.mediaType == "application/vnd.oci.image.config.v1+json" or
           .config.mediaType == "application/vnd.docker.container.image.v1+json")
        ' "$identity_document" >/dev/null 2>&1 && return 0
	done
	return 1
)

image_label_value() {
	docker --context "$DOCKER_CONTEXT" image inspect \
		--format "{{ index .Config.Labels \"$2\" }}" "$1" 2>/dev/null
}

# load_prebuilt_images reads the images an E2E_STOP_AFTER=images run wrote and
# refuses anything that is not this run's own inputs.
#
# The manifest names the commit the images were built from, and each image
# repeats it as a label of its own. Both are checked: a manifest is a file next
# to the images, and a label travels inside the image a registry or a transfer
# would have to rewrite to forge. A mismatch on either is a refusal rather than
# a rebuild, because a run that quietly rebuilt would report a pass for images
# nobody transferred.
load_prebuilt_images() {
	prebuilt_manifest=$E2E_PREBUILT_IMAGE_DIR/images.json
	prebuilt_revision=$(jq -r '.operatorRevision // empty' "$prebuilt_manifest")
	[ -n "$prebuilt_revision" ] ||
		fail "$prebuilt_manifest names no operator revision"
	[ "$prebuilt_revision" = "$CONTROLLER_REVISION" ] ||
		fail "the prepared images were built from $prebuilt_revision and this run tests $CONTROLLER_REVISION"

	for prebuilt_role in $TASK_IMAGE_ROLES; do
		prebuilt_file=$(jq -r --arg role "$prebuilt_role" \
			'.images[] | select(.role == $role) | .file // empty' "$prebuilt_manifest")
		prebuilt_reference=$(jq -r --arg role "$prebuilt_role" \
			'.images[] | select(.role == $role) | .reference // empty' "$prebuilt_manifest")
		prebuilt_identity=$(jq -r --arg role "$prebuilt_role" \
			'.images[] | select(.role == $role) | .identity // empty' "$prebuilt_manifest")
		[ -n "$prebuilt_file" ] && [ -n "$prebuilt_reference" ] && [ -n "$prebuilt_identity" ] ||
			fail "$prebuilt_manifest carries no complete entry for the $prebuilt_role image"
		[ -f "$E2E_PREBUILT_IMAGE_DIR/$prebuilt_file" ] ||
			fail "the $prebuilt_role image file $prebuilt_file is missing from $E2E_PREBUILT_IMAGE_DIR"
		prebuilt_target=$(task_image_for_role "$prebuilt_role")
		docker --context "$DOCKER_CONTEXT" load \
			--input "$E2E_PREBUILT_IMAGE_DIR/$prebuilt_file" >/dev/null ||
			fail "the $prebuilt_role image could not be loaded from $prebuilt_file"
		prebuilt_loaded=$(image_identity "$prebuilt_reference")
		image_identity_matches_archive "$E2E_PREBUILT_IMAGE_DIR/$prebuilt_file" \
			"$prebuilt_identity" "$prebuilt_loaded" ||
			fail "the loaded $prebuilt_role image is $prebuilt_loaded and the manifest declares $prebuilt_identity"
		[ "$(image_label_value "$prebuilt_reference" ptah.run/e2e-role)" = "$prebuilt_role" ] ||
			fail "the loaded $prebuilt_role image does not declare that role"
		[ "$(image_label_value "$prebuilt_reference" ptah.run/e2e-operator-revision)" = "$CONTROLLER_REVISION" ] ||
			fail "the loaded $prebuilt_role image does not declare revision $CONTROLLER_REVISION"
		add_created_image "$prebuilt_target"
		docker --context "$DOCKER_CONTEXT" tag "$prebuilt_reference" "$prebuilt_target" ||
			fail "the $prebuilt_role image could not be tagged as $prebuilt_target"
		if [ "$prebuilt_reference" != "$prebuilt_target" ]; then
			add_created_image "$prebuilt_reference"
		fi
		printf 'e2e: loaded the prepared %s image %s as %s\n' \
			"$prebuilt_role" "$prebuilt_identity" "$prebuilt_target"
	done
	IMAGE_CREATED=1
}

# export_task_images writes the three images and their provenance, for a matrix
# that builds them once. The references are this run's own, so the manifest
# carries them: a reader tags what it loaded under its own names, and the
# identity it checks is the image's rather than a tag anyone can move.
export_task_images() {
	mkdir -p "$E2E_IMAGE_EXPORT_DIR" ||
		fail "the image export directory $E2E_IMAGE_EXPORT_DIR could not be created"
	export_entries=$WORK_DIR/exported-images.json
	printf '[]' >"$export_entries"
	for export_role in $TASK_IMAGE_ROLES; do
		export_reference=$(task_image_for_role "$export_role")
		export_identity=$(image_identity "$export_reference")
		[ -n "$export_identity" ] ||
			fail "the $export_role image $export_reference has no identity to record"
		export_file="$export_role.tar"
		docker --context "$DOCKER_CONTEXT" save \
			--output "$E2E_IMAGE_EXPORT_DIR/$export_file" "$export_reference" ||
			fail "the $export_role image could not be written to $export_file"
		jq --arg role "$export_role" --arg file "$export_file" \
			--arg reference "$export_reference" --arg identity "$export_identity" \
			'. + [{role: $role, file: $file, reference: $reference, identity: $identity}]' \
			"$export_entries" >"$export_entries.next" ||
			fail "the $export_role image entry could not be recorded"
		mv "$export_entries.next" "$export_entries"
	done
	jq -n \
		--arg operatorRevision "$CONTROLLER_REVISION" \
		--slurpfile images "$export_entries" \
		'{operatorRevision: $operatorRevision, images: $images[0]}' >"$E2E_IMAGE_EXPORT_DIR/images.json" ||
		fail "the image manifest could not be written"
	printf 'e2e: wrote the three task images and their provenance to %s\n' "$E2E_IMAGE_EXPORT_DIR"
}

add_created_image() {
	if [ -z "$CREATED_IMAGE_REFS" ]; then
		CREATED_IMAGE_REFS=$1
	else
		CREATED_IMAGE_REFS="$1
$CREATED_IMAGE_REFS"
	fi
}

export_release_chart() {
	[ -n "$E2E_RELEASE_CHART_OUTPUT" ] || return 0
	case "$E2E_RELEASE_CHART_OUTPUT" in
		/*) ;;
		*) fail "E2E_RELEASE_CHART_OUTPUT must be an absolute path" ;;
	esac
	release_chart_output_name=${E2E_RELEASE_CHART_OUTPUT##*/}
	case "$release_chart_output_name" in
		'' | . | ..) fail "E2E_RELEASE_CHART_OUTPUT must name a file" ;;
	esac
	release_chart_output_parent=${E2E_RELEASE_CHART_OUTPUT%/*}
	[ -n "$release_chart_output_parent" ] || release_chart_output_parent=/
	if [ ! -d "$release_chart_output_parent" ] || [ -L "$release_chart_output_parent" ]; then
		fail "E2E_RELEASE_CHART_OUTPUT parent must be an existing non-symlink directory"
	fi
	RELEASE_CHART_OUTPUT_PARENT=$(cd -P "$release_chart_output_parent" && pwd) ||
		fail "could not resolve E2E_RELEASE_CHART_OUTPUT parent"
	case "$RELEASE_CHART_OUTPUT_PARENT" in
		/) RELEASE_CHART_OUTPUT_TARGET=/$release_chart_output_name ;;
		*) RELEASE_CHART_OUTPUT_TARGET=$RELEASE_CHART_OUTPUT_PARENT/$release_chart_output_name ;;
	esac
	physical_work_dir=$(cd -P "$WORK_DIR" && pwd) ||
		fail "could not resolve the task work directory"
	case "$RELEASE_CHART_OUTPUT_TARGET" in
		"$physical_work_dir" | "$physical_work_dir"/*)
			fail "E2E_RELEASE_CHART_OUTPUT must be outside the task work directory"
		;;
	esac
	if [ -e "$RELEASE_CHART_OUTPUT_TARGET" ] || [ -L "$RELEASE_CHART_OUTPUT_TARGET" ]; then
		fail "refusing to replace existing E2E_RELEASE_CHART_OUTPUT target"
	fi
	if [ ! -f "$CHART_PACKAGE" ] || [ -L "$CHART_PACKAGE" ]; then
		fail "release-form $chart_version chart package is not a regular non-symlink file"
	fi
	RELEASE_CHART_OUTPUT_TEMP=$(mktemp \
		"$RELEASE_CHART_OUTPUT_PARENT/.ptah-operator-release-chart.XXXXXX") ||
		fail "could not create the atomic release chart output"
	if ! cp "$CHART_PACKAGE" "$RELEASE_CHART_OUTPUT_TEMP"; then
		rm -f -- "$RELEASE_CHART_OUTPUT_TEMP"
		RELEASE_CHART_OUTPUT_TEMP=
		fail "could not copy the release-form $chart_version chart package"
	fi
	chmod 600 "$RELEASE_CHART_OUTPUT_TEMP"
	if ! cmp -s "$CHART_PACKAGE" "$RELEASE_CHART_OUTPUT_TEMP"; then
		rm -f -- "$RELEASE_CHART_OUTPUT_TEMP"
		RELEASE_CHART_OUTPUT_TEMP=
		fail "atomic release chart output differs from the $chart_version chart package"
	fi
	if [ -e "$RELEASE_CHART_OUTPUT_TARGET" ] || [ -L "$RELEASE_CHART_OUTPUT_TARGET" ]; then
		rm -f -- "$RELEASE_CHART_OUTPUT_TEMP"
		RELEASE_CHART_OUTPUT_TEMP=
		fail "E2E_RELEASE_CHART_OUTPUT target appeared during export"
	fi
	# The hard-link creation is the atomic publication step and, unlike a plain
	# rename, cannot replace a target that appears after the checks above.
	if ! ln "$RELEASE_CHART_OUTPUT_TEMP" "$RELEASE_CHART_OUTPUT_TARGET"; then
		rm -f -- "$RELEASE_CHART_OUTPUT_TEMP"
		RELEASE_CHART_OUTPUT_TEMP=
		fail "could not publish the no-clobber atomic release chart output"
	fi
	if ! rm -f -- "$RELEASE_CHART_OUTPUT_TEMP"; then
		fail "could not remove the temporary release chart link after publication"
	fi
	RELEASE_CHART_OUTPUT_TEMP=
	printf 'e2e: exported %s release chart %s (%s)\n' \
		"$chart_version" "$RELEASE_CHART_OUTPUT_TARGET" "$CHART_PACKAGE_DIGEST"
}

# Docker preserves a named volume's original labels when a later create uses
# the same name. A random label therefore turns create-plus-inspect into a
# daemon-side compare-and-set without requiring a helper image.
task_claim_matches_owner() {
	docker --context "$DOCKER_CONTEXT" volume inspect "$TASK_CLAIM_VOLUME" \
		--format '{{json .Labels}}' 2>/dev/null |
		jq -e \
			--arg owner "$CLUSTER_NAME" \
			--arg token "$TASK_CLAIM_TOKEN" '
        .["operator.ptah.run/e2e-owner"] == $owner and
        .["operator.ptah.run/e2e-component"] == "task-claim" and
        .["operator.ptah.run/e2e-claim-token"] == $token
      ' >/dev/null
}

acquire_task_claim() {
	[ "$TASK_CLAIM_CREATE_STARTED" -eq 0 ] || fail "task identity claim acquisition was attempted more than once"
	TASK_CLAIM_CREATE_STARTED=1
	if ! created_claim=$(docker --context "$DOCKER_CONTEXT" volume create \
		--label "operator.ptah.run/e2e-owner=${CLUSTER_NAME}" \
		--label 'operator.ptah.run/e2e-component=task-claim' \
		--label "operator.ptah.run/e2e-claim-token=${TASK_CLAIM_TOKEN}" \
		"$TASK_CLAIM_VOLUME"); then
		fail "could not acquire the task identity claim on Docker context $SELECTED_DOCKER_CONTEXT"
	fi
	[ "$created_claim" = "$TASK_CLAIM_VOLUME" ] ||
		fail "Docker returned an unexpected task identity claim name"
	if ! task_claim_matches_owner; then
		fail "E2E identity $identity is already claimed on Docker context $SELECTED_DOCKER_CONTEXT; choose another E2E_RUN_ID"
	fi
	TASK_CLAIM_ACQUIRED=1
}

image_audit_container_matches_task() {
	image_audit_id=$1
	docker --context "$DOCKER_CONTEXT" container inspect "$image_audit_id" 2>/dev/null |
		jq -e \
			--arg id "$image_audit_id" \
			--arg name "/${IMAGE_AUDIT_CONTAINER}" \
			--arg owner "$CLUSTER_NAME" \
			--arg token "$TASK_CLAIM_TOKEN" '
        length == 1 and
        .[0].Id == $id and
        .[0].Name == $name and
        .[0].Config.Labels["operator.ptah.run/e2e-owner"] == $owner and
        .[0].Config.Labels["operator.ptah.run/e2e-component"] == "image-audit" and
        .[0].Config.Labels["operator.ptah.run/e2e-claim-token"] == $token
      ' >/dev/null
}

create_image_audit_container() {
	image_audit_source=$1
	if docker --context "$DOCKER_CONTEXT" container inspect "$IMAGE_AUDIT_CONTAINER" >/dev/null 2>&1; then
		fail "refusing to reuse pre-existing image-audit container $IMAGE_AUDIT_CONTAINER"
	fi
	IMAGE_AUDIT_CONTAINER_CREATED=1
	if ! image_audit_id=$(docker --context "$DOCKER_CONTEXT" create \
		--name "$IMAGE_AUDIT_CONTAINER" \
		--label "operator.ptah.run/e2e-owner=${CLUSTER_NAME}" \
		--label 'operator.ptah.run/e2e-component=image-audit' \
		--label "operator.ptah.run/e2e-claim-token=${TASK_CLAIM_TOKEN}" \
		"$image_audit_source"); then
		fail "could not create the task-owned image-audit container"
	fi
	printf '%s\n' "$image_audit_id" | grep -Eq '^[0-9a-f]{64}$' ||
		fail "image-audit container does not have an exact Docker ID"
	IMAGE_AUDIT_CONTAINER_ID=$image_audit_id
	image_audit_container_matches_task "$IMAGE_AUDIT_CONTAINER_ID" ||
		fail "image-audit container does not have the exact task identity"
}

remove_image_audit_container() {
	[ "$IMAGE_AUDIT_CONTAINER_CREATED" -eq 1 ] ||
		fail "image-audit container removal was requested without task ownership"
	[ -n "$IMAGE_AUDIT_CONTAINER_ID" ] || fail "image-audit container ID is empty"
	image_audit_container_matches_task "$IMAGE_AUDIT_CONTAINER_ID" ||
		fail "refusing to remove an image-audit container without the exact task identity"
	docker --context "$DOCKER_CONTEXT" container rm "$IMAGE_AUDIT_CONTAINER_ID" >/dev/null ||
		fail "could not remove the task-owned image-audit container"
	if docker --context "$DOCKER_CONTEXT" container inspect "$IMAGE_AUDIT_CONTAINER_ID" >/dev/null 2>&1; then
		fail "image-audit container still exists after removal"
	fi
	IMAGE_AUDIT_CONTAINER_CREATED=0
	IMAGE_AUDIT_CONTAINER_ID=
}

external_pg_mounts_are_ephemeral() {
	jq -e --arg directory "$EXTERNAL_PG_DATA_DIRECTORY" '
      (.HostConfig.Tmpfs | keys) == [$directory] and
      ((.HostConfig.Tmpfs[$directory] | split(",") | sort) ==
        (["rw", "noexec", "nosuid", "nodev", "size=536870912"] | sort)) and
      ((.HostConfig.Binds // []) | length) == 0 and
      ((.HostConfig.Mounts // []) | length) == 0 and
      ((.HostConfig.VolumesFrom // []) | length) == 0 and
      ((.Mounts // []) | all(
        .Type == "tmpfs" and .Destination == $directory))
	' >/dev/null
}

external_pg_app_query() {
	external_pg_query=$1
	{
		cat "$EXTERNAL_PG_PASSWORD_FILE"
		printf '\n'
	} | docker --context "$DOCKER_CONTEXT" exec -i "$EXTERNAL_PG_CONTAINER_ID" \
		sh -ec '
      IFS= read -r PGPASSWORD
      export PGPASSWORD
      exec psql -h 127.0.0.1 -U "$1" -d "$2" -Atqc "$3"
    ' sh "$EXTERNAL_PG_USER" "$EXTERNAL_PG_DATABASE" "$external_pg_query"
}

assert_external_pg_container_contract() {
	external_contract_id=$1
	external_contract_ip=$2
	[ -n "$external_contract_id" ] || fail "external PostgreSQL container ID is empty"
	[ "$(docker --context "$DOCKER_CONTEXT" container inspect \
		--format '{{.Id}}' "$external_contract_id")" = "$external_contract_id" ] ||
		fail "external PostgreSQL container identity changed"
	[ "$(docker --context "$DOCKER_CONTEXT" container inspect \
		--format '{{.Name}}' "$external_contract_id")" = "/${EXTERNAL_PG_CONTAINER}" ] ||
		fail "external PostgreSQL container name changed"
	[ "$(docker --context "$DOCKER_CONTEXT" container inspect \
		--format '{{.State.Running}}' "$external_contract_id")" = true ] ||
		fail "external PostgreSQL container is not running"
	[ "$(docker --context "$DOCKER_CONTEXT" container inspect \
		--format '{{.HostConfig.RestartPolicy.Name}}' "$external_contract_id")" = no ] ||
		fail "external PostgreSQL container gained a restart policy"
	[ "$(docker --context "$DOCKER_CONTEXT" container inspect \
		--format '{{.HostConfig.PublishAllPorts}}' "$external_contract_id")" = false ] ||
		fail "external PostgreSQL container publishes all ports"
	[ "$(docker --context "$DOCKER_CONTEXT" container inspect \
		--format '{{index .Config.Labels "operator.ptah.run/e2e-owner"}}' \
		"$external_contract_id")" = "$CLUSTER_NAME" ] ||
		fail "external PostgreSQL container lost its task owner label"
	[ "$(docker --context "$DOCKER_CONTEXT" container inspect \
		--format '{{index .Config.Labels "operator.ptah.run/e2e-component"}}' \
		"$external_contract_id")" = external-postgresql ] ||
		fail "external PostgreSQL container lost its component label"
	[ "$(docker --context "$DOCKER_CONTEXT" container inspect \
		--format '{{.Config.Image}}' "$external_contract_id")" = "$E2E_POSTGRES_SOURCE_IMAGE" ] ||
		fail "external PostgreSQL container lost its digest-pinned source image"
	docker --context "$DOCKER_CONTEXT" container inspect \
		--format '{{json .HostConfig.PortBindings}}' "$external_contract_id" |
		jq -e '. == null or . == {}' >/dev/null ||
		fail "external PostgreSQL container has host port bindings"
	docker --context "$DOCKER_CONTEXT" container inspect \
		--format '{{json .NetworkSettings.Ports}}' "$external_contract_id" |
		jq -e 'to_entries | all(.value == null)' >/dev/null ||
		fail "external PostgreSQL container exposes a host port"
	docker --context "$DOCKER_CONTEXT" container inspect \
		--format '{"HostConfig":{"Tmpfs":{{json .HostConfig.Tmpfs}},"Binds":{{json .HostConfig.Binds}},"Mounts":{{json .HostConfig.Mounts}},"VolumesFrom":{{json .HostConfig.VolumesFrom}}},"Mounts":{{json .Mounts}}}' \
		"$external_contract_id" | external_pg_mounts_are_ephemeral ||
		fail "external PostgreSQL container has a persistent or unexpected mount"
	docker --context "$DOCKER_CONTEXT" container inspect \
		--format '{{json .NetworkSettings.Networks}}' "$external_contract_id" |
		jq -e --arg address "$external_contract_ip" '
      keys == ["kind"] and .kind.IPAddress == $address
    ' >/dev/null || fail "external PostgreSQL container left its exact kind-network address"
}

collect_node_readiness_diagnostics() {
	node_diagnostics_context=$1
	printf 'e2e: Kubernetes node readiness diagnostics (%s)\n' \
		"$node_diagnostics_context" >&2
	printf '%s\n' 'e2e: node conditions: name type status reason last-transition' >&2
	kubectl --kubeconfig "$KUBECONFIG_FILE" --request-timeout=15s get nodes -o json |
		jq -r '
      .items[] as $node
      | ($node.status.conditions // [])[]
      | [
          $node.metadata.name,
          .type,
          .status,
          (.reason // "-"),
          (.lastTransitionTime // "-")
        ]
      | @tsv
    ' >&2 || true
	printf '%s\n' 'e2e: recent node warnings: namespace node reason count time' >&2
	kubectl --kubeconfig "$KUBECONFIG_FILE" --request-timeout=15s get events -A \
		--field-selector type=Warning -o json |
		jq -r '
      [.items[] | select(.involvedObject.kind == "Node")]
      | sort_by(.eventTime // .lastTimestamp // .metadata.creationTimestamp // "")
      | .[-20:][]
      | [
          (.metadata.namespace // "-"),
          .involvedObject.name,
          (.reason // "-"),
          ((.count // 1) | tostring),
          (.eventTime // .lastTimestamp // .metadata.creationTimestamp // "-")
        ]
      | @tsv
    ' >&2 || true
}

wait_for_ready_nodes() {
	node_readiness_context=$1
	if ! kubectl --kubeconfig "$KUBECONFIG_FILE" --request-timeout=15s \
		get nodes -o json >"$NODE_READINESS_FILE"; then
		collect_node_readiness_diagnostics "$node_readiness_context"
		return 1
	fi
	if ! jq -e --argjson count "$KIND_NODE_COUNT" '.items | length == $count' "$NODE_READINESS_FILE" >/dev/null; then
		collect_node_readiness_diagnostics "$node_readiness_context"
		return 1
	fi
	if ! kubectl --kubeconfig "$KUBECONFIG_FILE" wait \
		--for=condition=Ready nodes --all --timeout=2m; then
		collect_node_readiness_diagnostics "$node_readiness_context"
		return 1
	fi
}

nodes_ready_now() {
	kubectl --kubeconfig "$KUBECONFIG_FILE" --request-timeout=15s \
		get nodes -o json >"$NODE_READINESS_FILE" &&
		jq -e --argjson count "$KIND_NODE_COUNT" '
	  ((.items | length) == $count) and
	  all(.items[];
        any((.status.conditions // [])[];
          .type == "Ready" and .status == "True"
        )
      )
    ' "$NODE_READINESS_FILE" >/dev/null
}

assert_kind_ha_topology() {
	kind get nodes --name "$CLUSTER_NAME" | LC_ALL=C sort >"$KIND_NODE_INVENTORY_FILE"
	# kind counts the load balancer among a cluster's nodes and Kubernetes
	# does not, which is why this list carries one more name than the node
	# inventory asserted below. Measured on kind v0.31: "kind get nodes" on
	# a two-control-plane cluster returns the balancer as a third line.
	#
	# The isolation worker is in both inventories exactly when this run
	# declared it. A cluster without it cannot run the row that isolates it,
	# and one that has it where nothing asked is not the cluster the other
	# suites are measured on.
	if ! {
		printf '%s\n' \
			"${CLUSTER_NAME}-control-plane" \
			"${CLUSTER_NAME}-control-plane2" \
			"${CLUSTER_NAME}-control-plane3" \
			"${CLUSTER_NAME}-worker" \
			"${CLUSTER_NAME}-external-load-balancer"
		if [ "$ISOLATION_WORKER" = true ]; then
			printf '%s\n' "${CLUSTER_NAME}-worker2"
		fi
	} | LC_ALL=C sort | cmp -s - "$KIND_NODE_INVENTORY_FILE"; then
		fail "kind cluster does not have the exact three-control-plane, one-worker, one-load-balancer topology $KIND_ISOLATION_TOPOLOGY"
	fi
	kubectl --kubeconfig "$KUBECONFIG_FILE" --request-timeout=15s \
		get nodes -o json >"$NODE_READINESS_FILE"
	# Only the isolation worker carries the isolation key, as a label and as
	# the one taint that keeps everything else off it; every other node
	# carries neither, or a Pod that selects the label could land beside the
	# manager and a Pod that tolerates the taint could land anywhere.
	jq -e --arg cluster "$CLUSTER_NAME" --argjson isolation "$ISOLATION_WORKER" \
		--arg key "$ISOLATION_NODE_KEY" '
      (if $isolation then [$cluster + "-worker2"] else [] end) as $isolated |
      ([.items[].metadata.name] | sort) == ([$cluster + "-control-plane", $cluster + "-control-plane2", $cluster + "-control-plane3", $cluster + "-worker"] + $isolated | sort) and
      ([.items[] | select(.metadata.labels["node-role.kubernetes.io/control-plane"] != null)] | length) == 3 and
      ([.items[] | select(.metadata.labels["node-role.kubernetes.io/control-plane"] == null)] | length) == 1 + ($isolated | length) and
      all(.items[];
        any((.status.conditions // [])[];
          .type == "Ready" and .status == "True"
        )
      ) and
      all(.items[];
        .metadata.name as $name |
        (.metadata.labels // {})[$key] as $label |
        [(.spec.taints // [])[] | select(.key == $key)] as $taints |
        if any($isolated[]; . == $name) then
          $label == "true" and $taints == [{key: $key, value: "true", effect: "NoSchedule"}]
        else
          $label == null and $taints == []
        end
      )
    ' "$NODE_READINESS_FILE" >/dev/null ||
		fail "Kubernetes node inventory does not match the ready HA kind topology $KIND_ISOLATION_TOPOLOGY"
}

# Durable results must work with standard Kubernetes logging. Verify the
# running kubelets, not only the absence of an override in the kind template.
assert_kubelet_log_budget() {
	kubelet_budget_expected=4
	if [ "$ISOLATION_WORKER" = true ]; then kubelet_budget_expected=5; fi
	jq -er '.items[].metadata.name' "$NODE_READINESS_FILE" >"$WORK_DIR/kubelet-log-nodes.txt" ||
		fail "could not enumerate Kubernetes nodes for the kubelet log budget"
	kubelet_budget_count=0
	while IFS= read -r kubelet_budget_node; do
		[ -n "$kubelet_budget_node" ] || continue
		kubectl --kubeconfig "$KUBECONFIG_FILE" --request-timeout=15s get \
			--raw "/api/v1/nodes/$kubelet_budget_node/proxy/configz" \
			>"$WORK_DIR/kubelet-log-config-$kubelet_budget_node.json" ||
			fail "could not read the effective kubelet log budget on $kubelet_budget_node"
		jq -e '.kubeletconfig.containerLogMaxSize == "10Mi"' \
			"$WORK_DIR/kubelet-log-config-$kubelet_budget_node.json" >/dev/null ||
			fail "kubelet $kubelet_budget_node must use the standard 10Mi container log size for durable-result acceptance"
		kubelet_budget_count=$((kubelet_budget_count + 1))
	done <"$WORK_DIR/kubelet-log-nodes.txt"
	[ "$kubelet_budget_count" -eq "$kubelet_budget_expected" ] ||
		fail "kubelet log budget was not verified on every declared node"
	printf 'e2e: verified default 10Mi container log files on %s kubelets\n' "$kubelet_budget_count"
}

assert_api_server_endpoint_inventory() {
	api_endpoint_deadline=$(($(date +%s) + 60))
	while [ "$(date +%s)" -lt "$api_endpoint_deadline" ]; do
		if kubectl --kubeconfig "$KUBECONFIG_FILE" --request-timeout=15s \
			get nodes -o json >"$NODE_READINESS_FILE" &&
			kubectl --kubeconfig "$KUBECONFIG_FILE" --request-timeout=15s \
			-n default get endpointslices \
			-l kubernetes.io/service-name=kubernetes -o json >"$API_SERVER_ENDPOINT_INVENTORY_FILE" &&
			jq -e --arg cluster "$CLUSTER_NAME" --slurpfile nodes "$NODE_READINESS_FILE" \
				-f "$ROOT_DIR/hack/api-server-endpoint-inventory.jq" \
				"$API_SERVER_ENDPOINT_INVENTORY_FILE" >/dev/null &&
			probe_api_server_endpoints; then
			return 0
		fi
		sleep 1
	done
	fail "default Kubernetes Service did not advertise and serve exactly the three control-plane API server endpoints"
}

probe_api_server_endpoints() {
	jq -er '
      [.items[]
        | select(.metadata.labels["kubernetes.io/service-name"] == "kubernetes")
        | .endpoints[].addresses[]]
      | sort[]
    ' "$API_SERVER_ENDPOINT_INVENTORY_FILE" >"$API_SERVER_ENDPOINT_ADDRESS_FILE" || return 1
	api_server_endpoint_probe_count=0
	while IFS= read -r api_server_endpoint; do
		api_server_endpoint_probe_count=$((api_server_endpoint_probe_count + 1))
		if ! api_server_readyz=$(docker --context "$DOCKER_CONTEXT" exec \
			"${CLUSTER_NAME}-control-plane" \
			kubectl --kubeconfig /etc/kubernetes/admin.conf \
			--server "https://${api_server_endpoint}:6443" \
			--tls-server-name kubernetes \
			--request-timeout=10s get --raw=/readyz 2>/dev/null); then
			return 1
		fi
		[ "$api_server_readyz" = ok ] || return 1
	done <"$API_SERVER_ENDPOINT_ADDRESS_FILE"
	[ "$api_server_endpoint_probe_count" -eq 3 ]
}

configure_control_plane_memory() {
	# All three control planes share the test host. The native large-plan
	# scenario exhausted it while their Go heaps grew without a budget.
	# These soft limits leave room for etcd's mmap and the operator workloads;
	# the 17-plan replay stayed below the host limit without read failures.
	# Patch the static Pods before installing workloads: the pinned kind
	# images use different kubeadm API versions, some without extraEnvs.
	for memory_node in "${CLUSTER_NAME}-control-plane" \
		"${CLUSTER_NAME}-control-plane2" "${CLUSTER_NAME}-control-plane3"; do
		for memory_component in etcd kube-apiserver; do
			case "$memory_component" in
			etcd) memory_limit=1GiB ;;
			kube-apiserver) memory_limit=1536MiB ;;
			esac
			memory_manifest="/etc/kubernetes/manifests/${memory_component}.yaml"
			memory_input="${WORK_DIR}/${memory_node}-${memory_component}-original.yaml"
			memory_output="${WORK_DIR}/${memory_node}-${memory_component}.json"
			docker --context "$DOCKER_CONTEXT" exec "$memory_node" \
				cat "$memory_manifest" >"$memory_input"
			memory_patch=$(jq -nc --arg name "$memory_component" --arg value "$memory_limit" \
				'{spec: {containers: [{name: $name, env: [{name: "GOMEMLIMIT", value: $value}]}]}}')
			kubectl --kubeconfig "$KUBECONFIG_FILE" patch --local --type=strategic \
				-f "$memory_input" -p "$memory_patch" -o json >"$memory_output"
			jq -e --arg component "$memory_component" --arg limit "$memory_limit" '
          .kind == "Pod" and [.spec.containers[].name] == [$component] and
          [.spec.containers[0].env[] | select(.name == "GOMEMLIMIT").value] == [$limit]
        ' "$memory_output" >/dev/null || fail "could not set $memory_component Go memory budget"
			docker --context "$DOCKER_CONTEXT" exec -i "$memory_node" sh -ec '
          cat > /etc/kubernetes/manifests/.ptah-memory
          mv /etc/kubernetes/manifests/.ptah-memory "$1"
        ' sh "$memory_manifest" <"$memory_output"
		done
	done
	# Require every changed static Pod to become ready before any acceptance
	# state or timing window exists. Old ready mirror Pods do not satisfy this.
	memory_deadline=$(($(date +%s) + 300))
	while [ "$(date +%s)" -lt "$memory_deadline" ]; do
		if kubectl --kubeconfig "$KUBECONFIG_FILE" --request-timeout=10s \
			-n kube-system get pods -l tier=control-plane -o json \
			>"$WORK_DIR/control-plane-memory.json" 2>/dev/null &&
			jq -e '
          [.items[] | select(.metadata.labels.component == "etcd" or
            .metadata.labels.component == "kube-apiserver")] as $pods |
          ([$pods[] | select(.metadata.labels.component == "etcd")] | length) == 3 and
          ([$pods[] | select(.metadata.labels.component == "kube-apiserver")] | length) == 3 and
          all($pods[];
            (.metadata.labels.component) as $component |
            [.spec.containers[].name] == [$component] and
            [.spec.containers[0].env[]? | select(.name == "GOMEMLIMIT").value] ==
              [if $component == "etcd" then "1GiB" else "1536MiB" end] and
            (.status.containerStatuses | length) == 1 and
            .status.containerStatuses[0].ready == true)
        ' "$WORK_DIR/control-plane-memory.json" >/dev/null; then
			return
		fi
		sleep 1
	done
	fail "control planes did not become ready with their Go memory budgets"
}

configure_registry_hosts_on_kind_nodes() {
	for kind_node_container in \
		"${CLUSTER_NAME}-control-plane" \
		"${CLUSTER_NAME}-control-plane2" \
		"${CLUSTER_NAME}-control-plane3" \
		"${CLUSTER_NAME}-worker" \
		"${CLUSTER_NAME}-worker2"; do
		# The isolation worker pulls the executor for the Pods placed on it,
		# and exists only where this run declared it.
		if [ "$kind_node_container" = "${CLUSTER_NAME}-worker2" ] && [ "$ISOLATION_WORKER" != true ]; then
			continue
		fi
		registry_dns_deadline=$(($(date +%s) + 30))
		registry_dns_ready=0
		while [ "$(date +%s)" -lt "$registry_dns_deadline" ]; do
			if docker --context "$DOCKER_CONTEXT" exec "$kind_node_container" \
				getent ahostsv4 "$REGISTRY_DNS_NAME" 2>/dev/null |
				awk -v expected="$REGISTRY_IP" '$1 == expected {found = 1} END {exit !found}'; then
				registry_dns_ready=1
				break
			fi
			sleep 1
		done
		[ "$registry_dns_ready" -eq 1 ] ||
			fail "registry network alias did not resolve on kind node $kind_node_container"
		docker --context "$DOCKER_CONTEXT" exec "$kind_node_container" \
			mkdir -p "/etc/containerd/certs.d/${REGISTRY_HOST}"
		docker --context "$DOCKER_CONTEXT" cp "$REGISTRY_HOSTS_FILE" \
			"${kind_node_container}:/etc/containerd/certs.d/${REGISTRY_HOST}/hosts.toml"
		if ! docker --context "$DOCKER_CONTEXT" exec "$kind_node_container" \
			cat "/etc/containerd/certs.d/${REGISTRY_HOST}/hosts.toml" |
			cmp -s "$REGISTRY_HOSTS_FILE" -; then
			fail "registry hosts configuration differs on kind node $kind_node_container"
		fi
	done
}

require_ready_nodes() {
	required_readiness_context=$1
	if ! wait_for_ready_nodes "$required_readiness_context"; then
		fail "infrastructure readiness check failed: $required_readiness_context"
	fi
}

# How long the control plane has to reach the shape asserted below. Bounded
# because the job that runs this has a timeout of its own, and named here so the
# message a deadline prints can say what it waited for.
CONTROL_PLANE_SHAPE_DEADLINE_SECONDS=180

# The three control planes do not start their static pods together. kind reports
# a node Ready once its kubelet registers, and the second and third control
# planes write their API server, controller manager and scheduler manifests
# after that, so a snapshot taken the moment the nodes turn Ready legitimately
# holds fewer than nine pods. Run 35505450675 failed here on a pull request that
# touched none of this. Which pods were missing is not recoverable, because the
# one sentence the old check printed named feature gates whatever the reading
# was -- which is the other half of the defect.
#
# So wait for the steady state rather than sample it, and keep every refusal a
# cluster cannot grow out of -- gates outside the API server, a replaced
# runtime-config, a component off the control plane -- on the snapshot that
# shows it. What is left at the deadline is a count, and the message says which
# one it was.
wait_for_control_plane_component_shape() {
	expected_api_server_feature_gates=$1
	control_plane_pods_file=$WORK_DIR/control-plane-pods.json
	control_plane_shape_deadline=$(($(date +%s) + CONTROL_PLANE_SHAPE_DEADLINE_SECONDS))
	control_plane_shape_counts="no kube-system snapshot was read"
	while :; do
		if kubectl --kubeconfig "$KUBECONFIG_FILE" --request-timeout=15s \
			-n kube-system get pods -o json >"$control_plane_pods_file" &&
			control_plane_shape_reading=$(jq -r --arg expected "$expected_api_server_feature_gates" --arg cluster "$CLUSTER_NAME" '
      def component_pods($component):
        [.items[] | select(.metadata.labels.component == $component)];
      def command_options($pod; $prefix):
        [$pod.spec.containers[] | (.command // [])[] | select(startswith($prefix))];
      def control_plane_nodes:
        [$cluster + "-control-plane", $cluster + "-control-plane2", $cluster + "-control-plane3"] | sort;
      def expected_options($component):
        if $component == "kube-apiserver" and $expected != "" then ["--feature-gates=" + $expected] else [] end;
      def spoken($options):
        if ($options | length) == 0 then "no feature gates" else ($options | join(" ")) end;
      def refusal($pod; $component):
        if (control_plane_nodes | index($pod.spec.nodeName)) == null then
          "\($component) pod \($pod.metadata.name) runs on \($pod.spec.nodeName // "no node"), which is not a control plane"
        elif (($pod.metadata.annotations["kubernetes.io/config.mirror"] // "") | length) == 0 then
          "\($component) pod \($pod.metadata.name) is not a static-pod mirror"
        elif $pod.metadata.name != ($component + "-" + $pod.spec.nodeName) then
          "\($component) pod \($pod.metadata.name) is not the static pod of \($pod.spec.nodeName)"
        elif (($pod.spec.containers // []) | length) != 1 or ($pod.spec.containers[0].name != $component) then
          "\($component) pod \($pod.metadata.name) does not run exactly one \($component) container"
        elif command_options($pod; "--feature-gates=") != expected_options($component) then
          "\($component) pod \($pod.metadata.name) carries \(spoken(command_options($pod; "--feature-gates="))), expected \(spoken(expected_options($component)))"
        elif $component == "kube-apiserver" and (command_options($pod; "--runtime-config=") | length) != 1 then
          "kube-apiserver pod \($pod.metadata.name) carries \(command_options($pod; "--runtime-config=") | length) --runtime-config options, and kind sets exactly one"
        else null end;
      def settled($pod; $component):
        ($pod.metadata.deletionTimestamp == null) and
        ($pod.status.phase == "Running") and
        ([($pod.status.conditions // [])[] | select(.type == "Ready" and .status == "True")] | length) == 1 and
        (($pod.status.containerStatuses // []) | length) == 1 and
        ($pod.status.containerStatuses[0].name == $component) and
        ($pod.status.containerStatuses[0].ready == true) and
        (($pod.status.containerStatuses[0].state.running | type) == "object");

      . as $snapshot |
      ["kube-apiserver", "kube-controller-manager", "kube-scheduler"] |
      map(. as $component |
        ($snapshot | component_pods($component)) as $pods |
        {
          component: $component,
          seen: ($pods | length),
          ready: ([$pods[] | select(refusal(.; $component) == null and settled(.; $component))] | length),
          nodes: ([$pods[] | select(refusal(.; $component) == null and settled(.; $component)) | .spec.nodeName] | sort),
          refusal: ([$pods[] | refusal(.; $component) | select(. != null)] | first)
        }
      ) as $components |
      ([$components[].refusal | select(. != null)] | first) as $wrong |
      ([$components[] | "\(.component) \(.seen) seen \(.ready) ready"] | join(", ")) as $counts |
      if $wrong != null then "wrong " + $wrong
      elif all($components[]; .seen == 3 and .ready == 3 and .nodes == control_plane_nodes) then "ready " + $counts
      else "incomplete " + $counts
      end
	' "$control_plane_pods_file"); then
			case "$control_plane_shape_reading" in
				"ready "*) return 0 ;;
				"wrong "*)
					fail "the control plane is not the one this cluster was created with: ${control_plane_shape_reading#wrong }"
				;;
				"incomplete "*)
					control_plane_shape_counts=${control_plane_shape_reading#incomplete }
				;;
			esac
		fi
		[ "$(date +%s)" -lt "$control_plane_shape_deadline" ] || break
		sleep 2
	done
	fail "the control plane did not reach three ready kube-apiserver, kube-controller-manager and kube-scheduler pods in ${CONTROL_PLANE_SHAPE_DEADLINE_SECONDS}s; the last snapshot held $control_plane_shape_counts"
}

assert_api_server_feature_gate_scope() {
	expected_api_server_feature_gates=$1
	component_configs_file=$WORK_DIR/component-configs.json
	wait_for_control_plane_component_shape "$expected_api_server_feature_gates"
	kubectl --kubeconfig "$KUBECONFIG_FILE" --request-timeout=15s \
		-n kube-system get configmaps kubelet-config kube-proxy -o json >"$component_configs_file"
	jq -e '
      (.items | map(select(.metadata.name == "kubelet-config"))) as $kubelet_configs |
      ([.items[].data | to_entries[].value] | join("\n")) as $configs |
      (.items | length) == 2 and
      ($kubelet_configs | length) == 1 and
      (($kubelet_configs[0].data.kubelet // "") | contains("KubeletInUserNamespace: true")) and
      ([
        "EmptyDirVolumeMode",
        "EvictionRequestAPI",
        "GenericWorkload",
        "VolumeBindMountOptions",
        "WorkloadWithJob"
      ] |
      all(.[]; . as $gate | ($configs | contains($gate) | not)))
    ' "$component_configs_file" >/dev/null ||
		fail "API-server-only feature gates leaked into kubelet or kube-proxy configuration"
}

# A hook Job carries helm.sh/hook-delete-policy hook-failed, so Helm removes it
# the moment it fails and the pod is gone before any end-of-run diagnostic can
# read it. Following each pod as it appears is the only way to hold that output,
# which is why this starts with the cluster rather than on failure.
debug_logs_start_following() {
	[ "$E2E_DEBUG_LOGS" -eq 1 ] || return 0
	mkdir -p "$DEBUG_LOG_DIR"
	(
		while :; do
			for debug_namespace in "$OPERATOR_NAMESPACE" "$CRD_PROOF_NAMESPACE" "$TEST_NAMESPACE"; do
				# shellcheck disable=SC2046 # One name per word is the intent.
				for debug_pod in $(kubectl --kubeconfig "$KUBECONFIG_FILE" \
					-n "$debug_namespace" --request-timeout=15s \
					get pods -o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}' \
					2>/dev/null); do
					# One container at a time, init containers included.
					# "--all-containers" fails as a whole while any container has
					# not started, so a pod stuck in Init:CrashLoopBackOff never
					# hands over the init container's output, which is the only
					# place the reason is written.
					# shellcheck disable=SC2046 # One name per word is the intent.
					for debug_container in $(kubectl --kubeconfig "$KUBECONFIG_FILE" \
						-n "$debug_namespace" --request-timeout=15s \
						get pod "$debug_pod" -o jsonpath='{range .spec.initContainers[*]}{.name}{"\n"}{end}{range .spec.containers[*]}{.name}{"\n"}{end}' \
						2>/dev/null); do
						debug_log_file=$DEBUG_LOG_DIR/$debug_namespace.$debug_pod.$debug_container.log
						# Probe before following. "logs --follow" against a
						# container still in ContainerCreating returns at once
						# with a message saying so, and claiming it on that
						# answer is how the output of something that failed a
						# moment later goes missing.
						if [ ! -e "$debug_log_file" ] &&
							kubectl --kubeconfig "$KUBECONFIG_FILE" \
								-n "$debug_namespace" --request-timeout=15s \
								logs "$debug_pod" -c "$debug_container" --tail=1 \
								>/dev/null 2>&1; then
							: >"$debug_log_file"
							kubectl --kubeconfig "$KUBECONFIG_FILE" \
								-n "$debug_namespace" \
								logs "$debug_pod" -c "$debug_container" \
								--follow --tail=-1 \
								>>"$debug_log_file" 2>&1 &
						fi
					done
				done
			done
			sleep 1
		done
	) &
	DEBUG_LOG_FOLLOWER_PID=$!
}

debug_logs_stop_following() {
	[ -n "$DEBUG_LOG_FOLLOWER_PID" ] || return 0
	kill "$DEBUG_LOG_FOLLOWER_PID" 2>/dev/null
	# Reap it, or the shell reports the asynchronous job itself and prints
	# the whole loop body into the middle of the diagnostics being read.
	wait "$DEBUG_LOG_FOLLOWER_PID" 2>/dev/null || true
	DEBUG_LOG_FOLLOWER_PID=
}

collect_diagnostics() {
	[ "$CLUSTER_CREATED" -eq 1 ] || return 0
	[ -s "$KUBECONFIG_FILE" ] || return 0
	printf '%s\n' 'e2e: collecting failure diagnostics' >&2
	kubectl --kubeconfig "$KUBECONFIG_FILE" get nodes -o wide >&2 || true
	kubectl --kubeconfig "$KUBECONFIG_FILE" get all -A >&2 || true
	# A completed restart no longer appears in the current container state.
	# Keep both exit records without the free-form messages or raw Pod logs,
	# which can carry credentials and require the explicit debug opt-in below.
	printf '%s\n' '=== failed or restarted containers ===' >&2
	kubectl --kubeconfig "$KUBECONFIG_FILE" --request-timeout=15s get pods -A -o json 2>/dev/null |
		jq -c '.items[] | .metadata as $pod | (.status.initContainerStatuses[]?, .status.containerStatuses[]?) |
			select(.restartCount > 0 or (.state.terminated.exitCode // 0) != 0) |
			{namespace: $pod.namespace, pod: $pod.name, uid: $pod.uid, container: .name, ready, restartCount,
			terminated: (.state.terminated | if . == null then null else {reason, exitCode, signal, startedAt, finishedAt} end),
			lastTermination: (.lastState.terminated | if . == null then null else {reason, exitCode, signal, startedAt, finishedAt} end)}' >&2 || true
	if [ "$E2E_DEBUG_LOGS" -eq 1 ]; then
		debug_logs_stop_following
		printf '%s\n' 'e2e: E2E_DEBUG_LOGS=1: raw pod logs follow and may contain credentials' >&2
		# A Pod that never becomes Ready and a convergence barrier that never
		# closes leave no error behind. The objects they wait on do.
		printf '%s\n' '=== events ===' >&2
		kubectl --kubeconfig "$KUBECONFIG_FILE" --request-timeout=15s get events -A \
			--sort-by=.lastTimestamp 2>/dev/null | tail -n 80 >&2 || true
		printf '%s\n' '=== operator pods ===' >&2
		kubectl --kubeconfig "$KUBECONFIG_FILE" --request-timeout=15s get pods -n "$OPERATOR_NAMESPACE" -o json 2>/dev/null |
			jq -c '.items[] | {name: .metadata.name, phase: .status.phase, conditions: [.status.conditions[]? | {type, status, reason}], containers: [.status.containerStatuses[]? | {name, ready, restartCount, state}]}' >&2 || true
		printf '%s\n' '=== operator ConfigMaps ===' >&2
		kubectl --kubeconfig "$KUBECONFIG_FILE" --request-timeout=15s get configmaps -n "$OPERATOR_NAMESPACE" -o json 2>/dev/null |
			jq -c '.items[] | select(.metadata.name != "kube-root-ca.crt") | {name: .metadata.name, uid: .metadata.uid, immutable, annotations: .metadata.annotations, data}' >&2 || true
		printf '%s\n' '=== webhook configurations ===' >&2
		kubectl --kubeconfig "$KUBECONFIG_FILE" --request-timeout=15s get mutatingwebhookconfigurations,validatingwebhookconfigurations -o json 2>/dev/null |
			jq -c '.items[] | {kind, name: .metadata.name, webhooks: [.webhooks[] | {name, service: .clientConfig.service, caBundleBytes: ((.clientConfig.caBundle // "") | length), failurePolicy, matchConditions: [.matchConditions[]? | .name]}]}' >&2 || true
		printf '%s\n' '=== operator EndpointSlices ===' >&2
		kubectl --kubeconfig "$KUBECONFIG_FILE" --request-timeout=15s get endpointslices -n "$OPERATOR_NAMESPACE" -o json 2>/dev/null |
			jq -c '.items[] | {name: .metadata.name, ports, endpoints: [.endpoints[]? | {addresses, ready: .conditions.ready, serving: .conditions.serving}]}' >&2 || true
		# The guards are the other half of a refusal. A hook that fails because a
		# policy denied it names the policy and nothing else, and which policy
		# matched a given object is decided by the constraints the operator
		# installed, not by the source: two policies can match the same write and
		# the API server does not order them.
		# shellcheck disable=SC2046 # One policy name per word is the intent.
		for debug_policy in $(kubectl --kubeconfig "$KUBECONFIG_FILE" --request-timeout=15s \
			get validatingadmissionpolicies \
			-o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}' 2>/dev/null); do
			printf '=== policy %s ===\n' "$debug_policy" >&2
			kubectl --kubeconfig "$KUBECONFIG_FILE" --request-timeout=15s \
				get validatingadmissionpolicy "$debug_policy" -o jsonpath='resources={range .spec.matchConstraints.resourceRules[*]}{.resources}{end} conditions={range .spec.matchConditions[*]}{.name}{","}{end}{"\n"}' >&2 || true
		done
		# A Job a policy or a webhook refused on admission is judged against the
		# object still in the cluster.
		# shellcheck disable=SC2046 # One namespace/name per word is the intent.
		for debug_job in $(kubectl --kubeconfig "$KUBECONFIG_FILE" --request-timeout=15s get jobs -A \
			-o jsonpath='{range .items[*]}{.metadata.namespace}/{.metadata.name}{"\n"}{end}' 2>/dev/null); do
			printf '=== job %s ===\n' "$debug_job" >&2
			kubectl --kubeconfig "$KUBECONFIG_FILE" --request-timeout=15s get job \
				-n "${debug_job%%/*}" "${debug_job#*/}" -o json 2>/dev/null |
				jq -c '{metadata: (.metadata | {name, namespace, generateName, labels, annotations, finalizers, ownerReferences}), spec}' >&2 || true
		done
		for debug_log_file in "$DEBUG_LOG_DIR"/*.log; do
			[ -e "$debug_log_file" ] || continue
			printf '=== %s ===\n' "$(basename "$debug_log_file" .log)" >&2
			cat "$debug_log_file" >&2
		done
	else
		printf '%s\n' 'e2e: raw manager and Job logs are suppressed to protect credential-isolation failures; run off CI with E2E_DEBUG_LOGS=1 to print them' >&2
	fi
	helm --kubeconfig "$KUBECONFIG_FILE" -n "$OPERATOR_NAMESPACE" status "$HELM_RELEASE" >&2 || true
}

# A refused parameter expansion (${VAR:?...}) or an unset name under set -u
# ends the shell without setting $?, so an EXIT trap that reports $? reads the
# previous command's success and a script that never finished reports a pass.
# The latch is set where the script reaches its own end; the trap trusts it.
# Every phase is driven entirely by the environment this harness hands it.
# Recording that environment beside the retained work directory is what lets
# hack/e2e-rerun-phase.sh put a phase back on the cluster a failed run left
# behind, instead of spending an hour rebuilding the state the phase needs
# before it can fail again. The record comes from env
# itself, which reports exactly what the command received, so it cannot drift
# from the call.
# write_timing_context records what this run is, once, beside the ledger of what
# it spent its time on. hack/e2etiming joins the two: a stage row stays one short
# append, and the identity a reader needs to compare two runs is not repeated on
# every row of either.
write_timing_context() {
	[ -n "${E2E_TIMING_CONTEXT:-}" ] || return 0
	jq -n \
		--arg runID "$E2E_RUN_ID" \
		--arg githubRunID "${GITHUB_RUN_ID:-}" \
		--arg githubRunAttempt "${GITHUB_RUN_ATTEMPT:-}" \
		--arg operatorRevision "$CONTROLLER_REVISION" \
		--arg ptahCommit "${PTAH_COMMIT:-}" \
		--arg ptahVersion "${E2E_PTAH_VERSION:-}" \
		--arg kubernetes "$K8S_VERSION" \
		--arg suite "$E2E_SUITE" \
		--arg cluster "$CLUSTER_NAME" \
		--arg releaseSource "$RELEASE_SOURCE_SHA" \
		--arg releaseImage "$RELEASE_OPERATOR_IMAGE" \
		--arg releaseExecutor "$RELEASE_EXECUTOR_IMAGE" \
		--arg releaseChartSHA256 "$RELEASE_CHART_SHA256" \
		'{runID: $runID, githubRunID: $githubRunID, githubRunAttempt: $githubRunAttempt,
		  operatorRevision: $operatorRevision, ptahCommit: $ptahCommit, ptahVersion: $ptahVersion,
		  kubernetes: $kubernetes, suite: $suite, cluster: $cluster}
		 + if $releaseSource == "" then {} else
		   {releaseSource: $releaseSource, releaseImage: $releaseImage,
		    releaseExecutor: $releaseExecutor, releaseChartSHA256: $releaseChartSHA256} end' \
		>"$E2E_TIMING_CONTEXT" 2>/dev/null ||
		printf 'e2e timing: %s could not be written; the ledger keeps its stages\n' \
			"$E2E_TIMING_CONTEXT" >&2
}

run_recorded_phase() {
	recorded_phase=$1
	shift
	env | grep '^E2E_' | LC_ALL=C sort >"$WORK_DIR/phase-$recorded_phase.env"
	if ! suite_runs_phase "$recorded_phase"; then
		printf 'e2e: phase %s belongs to another suite; %s does not run it\n' \
			"$recorded_phase" "$E2E_SUITE" >&2
		timing_row phase "$recorded_phase" other-suite "$(timing_instant)" "$(timing_instant)" 0
		return 0
	fi
	case " $E2E_DIAGNOSIS_SKIP_PHASES " in
		*" $recorded_phase "*)
			SKIPPED_PHASES="$SKIPPED_PHASES $recorded_phase"
			printf 'e2e: DIAGNOSIS: phase %s left out by E2E_DIAGNOSIS_SKIP_PHASES\n' \
				"$recorded_phase" >&2
			timing_row phase "$recorded_phase" skipped "$(timing_instant)" "$(timing_instant)" 0
			return 0
			;;
	esac
	timing_begin phase "$recorded_phase"
	# A phase script prints its own reason and exits non-zero. Calling it
	# unguarded ends this driver at that command under set -e, leaving its EXIT
	# handler to report a status and no reason for a phase that gave one. Name
	# the phase instead, and let the reason it printed stand.
	if ! "$@"; then
		timing_end fail
		fail "phase $recorded_phase failed; its reason is above"
	fi
	timing_end pass
}

# run_go_phase runs one phase the Go harness carries, from the test binary the
# bootstrap built out of this snapshot, in the package directory go test would
# run it in. The binary looks the phase up in test/e2e/phases, runs the test
# that is the phase and nothing else under that phase's own bound, and fails a
# run in which that test did not reach its end. Only a phase that passed writes
# its name to the completion record, and the record is what counts here: a
# binary that exits 0 without running the phase, or a program that is not the
# binary, leaves none.
run_go_phase() {
	go_phase_record=$WORK_DIR/go-phase-$1.completed
	rm -f -- "$go_phase_record"
	(cd "$ROOT_DIR/test/e2e" &&
		"$GO_PHASE_BINARY" -test.v -e2e.phase="$1" -e2e.completed="$go_phase_record") || return 1
	[ "$(cat -- "$go_phase_record" 2>/dev/null)" = "$1" ] || {
		printf 'e2e: the Go phase %s exited 0 and recorded no completion, so nothing it ran counts\n' "$1" >&2
		return 1
	}
}

# remove_kind_load_balancer_image removes the load balancer image this run
# pulled, after the cluster that ran it is gone. Docker removes the pinned
# reference with the name kind runs, so the second removal normally finds
# nothing; an image that is already gone is not a failure.
remove_kind_load_balancer_image() {
	[ "$KIND_LOAD_BALANCER_IMAGE_CREATED" -eq 1 ] || return 0
	kind_load_balancer_removed=0
	for kind_load_balancer_ref in "$KIND_LOAD_BALANCER_REFERENCE" "$KIND_LOAD_BALANCER_PINNED"; do
		docker --context "$DOCKER_CONTEXT" image rm "$kind_load_balancer_ref" >/dev/null 2>&1 && continue
		if ! docker --context "$DOCKER_CONTEXT" info >/dev/null 2>&1 ||
			docker --context "$DOCKER_CONTEXT" image inspect "$kind_load_balancer_ref" >/dev/null 2>&1; then
			printf 'e2e: could not remove kind load balancer image %s from Docker context %s\n' \
				"$kind_load_balancer_ref" "$SELECTED_DOCKER_CONTEXT" >&2
			kind_load_balancer_removed=1
		fi
	done
	return "$kind_load_balancer_removed"
}

PHASE_COMPLETED=0
cleanup() {
	status=$?
	[ "$status" -ne 0 ] || [ "$PHASE_COMPLETED" -eq 1 ] || status=1
	# The stage that was open is the one the run died in, and the teardown that
	# follows is measured as its own. Neither call can change $status: they are
	# observational, and the exit below carries the status computed above.
	if [ "$status" -ne 0 ]; then
		timing_abandon fail
	else
		timing_abandon pass
	fi
	timing_begin bootstrap teardown
	# Ahead of the retention branch, which exits on its own: a run cleaned up
	# normally is exactly the one whose reason would otherwise go unsaid. The
	# marker is unset when this handler is extracted and run on its own by
	# a test; there is nothing to report then.
	if [ -n "${PHASE_REASON_MARKER:-}" ]; then
		if [ "$status" -ne 0 ] && [ ! -f "$PHASE_REASON_MARKER" ]; then
			printf 'e2e: exited with status %s at a command that failed under set -e; no proof reported a reason\n' "$status" >&2
		fi
		rm -f -- "$PHASE_REASON_MARKER"
	fi
	# A failed run leaves nothing to inspect once its cluster is gone. With
	# E2E_KEEP_ON_FAILURE=1 the task-created cluster, registry, database
	# container and work directory stay for a local diagnosis; nothing in CI
	# sets it, and the caller removes them by name afterwards.
	if [ "$status" -ne 0 ] && [ "${E2E_KEEP_ON_FAILURE:-0}" = 1 ]; then
		trap - EXIT
		printf 'e2e: E2E_KEEP_ON_FAILURE=1: retaining cluster %s (kubeconfig %s), registry %s, database %s and %s\n' \
			"$CLUSTER_NAME" "$KUBECONFIG_FILE" "$REGISTRY_CONTAINER" "$EXTERNAL_PG_CONTAINER" "$WORK_DIR" >&2
		timing_abandon retained
		exit "$status"
	fi
	cleanup_failed=0
	trap - EXIT HUP INT TERM
	set +e
	if [ "$status" -ne 0 ]; then
		collect_diagnostics
	fi
	debug_logs_stop_following
	if [ -n "$RELEASE_CHART_OUTPUT_TEMP" ]; then
		case "$RELEASE_CHART_OUTPUT_TEMP" in
			"$RELEASE_CHART_OUTPUT_PARENT"/.ptah-operator-release-chart.*)
				if ! rm -f -- "$RELEASE_CHART_OUTPUT_TEMP"; then
					printf 'e2e: could not remove incomplete release chart output %s\n' \
						"$RELEASE_CHART_OUTPUT_TEMP" >&2
					cleanup_failed=1
				fi
			;;
			*)
				printf 'e2e: refusing to remove unexpected release chart temporary path %s\n' \
					"$RELEASE_CHART_OUTPUT_TEMP" >&2
				cleanup_failed=1
			;;
		esac
	fi
	if [ "$EXTERNAL_PG_CREATED" -eq 1 ]; then
		external_cleanup_id=$EXTERNAL_PG_CONTAINER_ID
		if [ -z "$external_cleanup_id" ] &&
			docker --context "$DOCKER_CONTEXT" container inspect "$EXTERNAL_PG_CONTAINER" >/dev/null 2>&1; then
			external_cleanup_owner=$(docker --context "$DOCKER_CONTEXT" container inspect \
				--format '{{index .Config.Labels "operator.ptah.run/e2e-owner"}}' \
				"$EXTERNAL_PG_CONTAINER" 2>/dev/null)
			external_cleanup_component=$(docker --context "$DOCKER_CONTEXT" container inspect \
				--format '{{index .Config.Labels "operator.ptah.run/e2e-component"}}' \
				"$EXTERNAL_PG_CONTAINER" 2>/dev/null)
			if [ "$external_cleanup_owner" = "$CLUSTER_NAME" ] &&
				[ "$external_cleanup_component" = external-postgresql ]; then
				external_cleanup_id=$(docker --context "$DOCKER_CONTEXT" container inspect \
					--format '{{.Id}}' "$EXTERNAL_PG_CONTAINER" 2>/dev/null)
			else
				printf 'e2e: refusing to remove external PostgreSQL container %s without the exact task owner\n' \
					"$EXTERNAL_PG_CONTAINER" >&2
				cleanup_failed=1
			fi
		fi
		if [ -n "$external_cleanup_id" ]; then
			if ! docker --context "$DOCKER_CONTEXT" container rm -fv "$external_cleanup_id" >/dev/null 2>&1; then
				if ! docker --context "$DOCKER_CONTEXT" info >/dev/null 2>&1 ||
					docker --context "$DOCKER_CONTEXT" container inspect "$external_cleanup_id" >/dev/null 2>&1; then
					printf 'e2e: could not remove external PostgreSQL container ID %s from Docker context %s\n' \
						"$external_cleanup_id" "$SELECTED_DOCKER_CONTEXT" >&2
					cleanup_failed=1
				fi
			fi
		fi
	fi
	if [ "$REGISTRY_CREATED" -eq 1 ]; then
		registry_cleanup_id=$REGISTRY_CONTAINER_ID
		if [ -z "$registry_cleanup_id" ] &&
			docker --context "$DOCKER_CONTEXT" container inspect "$REGISTRY_CONTAINER" >/dev/null 2>&1; then
			registry_cleanup_owner=$(docker --context "$DOCKER_CONTEXT" container inspect \
				--format '{{index .Config.Labels "operator.ptah.run/e2e-owner"}}' \
				"$REGISTRY_CONTAINER" 2>/dev/null)
			registry_cleanup_component=$(docker --context "$DOCKER_CONTEXT" container inspect \
				--format '{{index .Config.Labels "operator.ptah.run/e2e-component"}}' \
				"$REGISTRY_CONTAINER" 2>/dev/null)
			if [ "$registry_cleanup_owner" = "$CLUSTER_NAME" ] &&
				[ "$registry_cleanup_component" = registry ]; then
				registry_cleanup_id=$(docker --context "$DOCKER_CONTEXT" container inspect \
					--format '{{.Id}}' "$REGISTRY_CONTAINER" 2>/dev/null)
			else
				printf 'e2e: refusing to remove registry container %s without the exact task labels\n' \
					"$REGISTRY_CONTAINER" >&2
				cleanup_failed=1
			fi
		fi
		if [ -n "$registry_cleanup_id" ]; then
			if ! docker --context "$DOCKER_CONTEXT" container rm -fv "$registry_cleanup_id" >/dev/null 2>&1; then
				if ! docker --context "$DOCKER_CONTEXT" info >/dev/null 2>&1 ||
					docker --context "$DOCKER_CONTEXT" container inspect "$registry_cleanup_id" >/dev/null 2>&1; then
					printf 'e2e: could not remove registry container ID %s from Docker context %s\n' \
						"$registry_cleanup_id" "$SELECTED_DOCKER_CONTEXT" >&2
					cleanup_failed=1
				fi
			fi
		fi
	fi
	if [ "$IMAGE_AUDIT_CONTAINER_CREATED" -eq 1 ]; then
		image_audit_cleanup_id=$IMAGE_AUDIT_CONTAINER_ID
		if [ -z "$image_audit_cleanup_id" ] &&
			docker --context "$DOCKER_CONTEXT" container inspect "$IMAGE_AUDIT_CONTAINER" >/dev/null 2>&1; then
			image_audit_cleanup_id=$(docker --context "$DOCKER_CONTEXT" container inspect \
				--format '{{.Id}}' "$IMAGE_AUDIT_CONTAINER" 2>/dev/null)
		fi
		if [ -n "$image_audit_cleanup_id" ]; then
			if ! image_audit_container_matches_task "$image_audit_cleanup_id"; then
				printf 'e2e: refusing to remove image-audit container %s without the exact task identity\n' \
					"$image_audit_cleanup_id" >&2
				cleanup_failed=1
			elif ! docker --context "$DOCKER_CONTEXT" container rm -f "$image_audit_cleanup_id" >/dev/null 2>&1; then
				if ! docker --context "$DOCKER_CONTEXT" info >/dev/null 2>&1 ||
					docker --context "$DOCKER_CONTEXT" container inspect "$image_audit_cleanup_id" >/dev/null 2>&1; then
					printf 'e2e: could not remove image-audit container ID %s from Docker context %s\n' \
						"$image_audit_cleanup_id" "$SELECTED_DOCKER_CONTEXT" >&2
					cleanup_failed=1
				fi
			fi
		fi
	fi
	if [ "$CLUSTER_CREATED" -eq 1 ]; then
		if ! kind delete cluster --name "$CLUSTER_NAME" --kubeconfig "$KUBECONFIG_FILE" >/dev/null; then
			printf 'e2e: could not delete kind cluster %s\n' "$CLUSTER_NAME" >&2
			cleanup_failed=1
		fi
	fi
	if [ "$KIND_NODE_IMAGE_CREATED" -eq 1 ]; then
		if ! docker --context "$DOCKER_CONTEXT" image rm "$KIND_NODE_IMAGE" >/dev/null 2>&1; then
			if ! docker --context "$DOCKER_CONTEXT" info >/dev/null 2>&1 ||
				docker --context "$DOCKER_CONTEXT" image inspect "$KIND_NODE_IMAGE" >/dev/null 2>&1; then
				printf 'e2e: could not remove kind node image %s from Docker context %s\n' \
					"$KIND_NODE_IMAGE" "$SELECTED_DOCKER_CONTEXT" >&2
				cleanup_failed=1
			fi
		fi
	fi
	if [ "$KIND_LOAD_BALANCER_IMAGE_CREATED" -eq 1 ]; then
		remove_kind_load_balancer_image || cleanup_failed=1
	fi
	if [ "$KIND_NETWORK_CREATED" -eq 1 ] &&
		docker --context "$DOCKER_CONTEXT" network inspect kind >/dev/null 2>&1; then
		kind_network_users=$(docker --context "$DOCKER_CONTEXT" network inspect kind \
			--format '{{len .Containers}}' 2>/dev/null || printf 'unknown')
		if [ "$kind_network_users" = 0 ]; then
			if ! docker --context "$DOCKER_CONTEXT" network rm kind >/dev/null 2>&1; then
				printf 'e2e: could not remove the task-created empty kind network from Docker context %s\n' \
					"$SELECTED_DOCKER_CONTEXT" >&2
				cleanup_failed=1
			fi
		else
			printf 'e2e: preserving kind network because it now has %s attached containers\n' \
				"$kind_network_users" >&2
		fi
	fi
	if [ -n "$TUNNEL_PID" ]; then
		kill "$TUNNEL_PID" >/dev/null 2>&1
		wait "$TUNNEL_PID" >/dev/null 2>&1
	fi
	if [ "$IMAGE_CREATED" -eq 1 ]; then
		if ! docker --context "$DOCKER_CONTEXT" image rm "$OPERATOR_IMAGE" >/dev/null 2>&1; then
			if ! docker --context "$DOCKER_CONTEXT" info >/dev/null 2>&1 ||
				docker --context "$DOCKER_CONTEXT" image inspect "$OPERATOR_IMAGE" >/dev/null 2>&1; then
				printf 'e2e: could not remove or verify removal of image %s from Docker context %s\n' \
					"$OPERATOR_IMAGE" "$SELECTED_DOCKER_CONTEXT" >&2
				cleanup_failed=1
			fi
		fi
	fi
	for cleanup_image in $CREATED_IMAGE_REFS; do
		if ! docker --context "$DOCKER_CONTEXT" image rm "$cleanup_image" >/dev/null 2>&1; then
			if ! docker --context "$DOCKER_CONTEXT" info >/dev/null 2>&1 ||
				docker --context "$DOCKER_CONTEXT" image inspect "$cleanup_image" >/dev/null 2>&1; then
				printf 'e2e: could not remove image %s from Docker context %s\n' \
					"$cleanup_image" "$SELECTED_DOCKER_CONTEXT" >&2
				cleanup_failed=1
			fi
		fi
	done
	if [ "$TASK_CLAIM_CREATE_STARTED" -eq 1 ] &&
		docker --context "$DOCKER_CONTEXT" volume inspect "$TASK_CLAIM_VOLUME" >/dev/null 2>&1; then
		if task_claim_matches_owner; then
			if ! docker --context "$DOCKER_CONTEXT" volume rm "$TASK_CLAIM_VOLUME" >/dev/null 2>&1; then
				if ! docker --context "$DOCKER_CONTEXT" info >/dev/null 2>&1 ||
					docker --context "$DOCKER_CONTEXT" volume inspect "$TASK_CLAIM_VOLUME" >/dev/null 2>&1; then
					printf 'e2e: could not remove task identity claim %s from Docker context %s\n' \
						"$TASK_CLAIM_VOLUME" "$SELECTED_DOCKER_CONTEXT" >&2
					cleanup_failed=1
				fi
			fi
		elif [ "$TASK_CLAIM_ACQUIRED" -eq 1 ]; then
			printf 'e2e: refusing to remove task identity claim %s after its owner labels changed\n' \
				"$TASK_CLAIM_VOLUME" >&2
			cleanup_failed=1
		else
			printf 'e2e: preserving task identity claim %s owned by another run\n' \
				"$TASK_CLAIM_VOLUME" >&2
			fi
	fi
	case "$WORK_DIR" in
		"${TMPDIR:-/tmp}"/ptah-operator-e2e.*)
			rm -rf -- "$WORK_DIR"
			if [ -e "$WORK_DIR" ]; then
				printf 'e2e: could not remove task work directory %s\n' "$WORK_DIR" >&2
				cleanup_failed=1
			fi
		;;
		*)
			printf 'e2e: refusing to remove unexpected work directory %s\n' "$WORK_DIR" >&2
			cleanup_failed=1
		;;
	esac
	if [ "$cleanup_failed" -ne 0 ]; then
		printf '%s\n' 'e2e: cleanup is incomplete; remove only the named resources reported above' >&2
		[ "$status" -ne 0 ] || status=1
		timing_abandon fail
	elif [ "$status" -ne 0 ]; then
		printf 'e2e: failed; task-created resources were cleaned up\n' >&2
		timing_abandon pass
	else
		timing_abandon pass
	fi
	exit "$status"
}
trap cleanup EXIT
trap 'exit 130' HUP INT TERM

acquire_task_claim
if ! existing_clusters=$(kind get clusters); then
	fail "could not list kind clusters through Docker context $DOCKER_CONTEXT"
fi
if printf '%s\n' "$existing_clusters" | grep -Fx "$CLUSTER_NAME" >/dev/null; then
	fail "refusing to reuse pre-existing kind cluster $CLUSTER_NAME; choose another E2E_RUN_ID"
fi
if docker --context "$DOCKER_CONTEXT" image inspect "$OPERATOR_IMAGE" >/dev/null 2>&1; then
	fail "refusing to overwrite pre-existing image $OPERATOR_IMAGE; choose another E2E_RUN_ID"
fi
if docker --context "$DOCKER_CONTEXT" image inspect "$NEXT_OPERATOR_IMAGE" >/dev/null 2>&1; then
	fail "refusing to overwrite pre-existing image $NEXT_OPERATOR_IMAGE; choose another E2E_RUN_ID"
fi
if docker --context "$DOCKER_CONTEXT" image inspect "$FIXTURE_BUILD_IMAGE" >/dev/null 2>&1; then
	fail "refusing to overwrite pre-existing image $FIXTURE_BUILD_IMAGE; choose another E2E_RUN_ID"
fi
if docker --context "$DOCKER_CONTEXT" container inspect "$REGISTRY_CONTAINER" >/dev/null 2>&1; then
	fail "refusing to reuse pre-existing registry container $REGISTRY_CONTAINER; choose another E2E_RUN_ID"
fi
if docker --context "$DOCKER_CONTEXT" container inspect "$EXTERNAL_PG_CONTAINER" >/dev/null 2>&1; then
	fail "refusing to reuse pre-existing external PostgreSQL container $EXTERNAL_PG_CONTAINER; choose another E2E_RUN_ID"
fi
for task_image in \
	"${REMOTE_REGISTRY}/ptah-operator:${IMAGE_TAG}" \
	"${REMOTE_REGISTRY}/ptah-operator-next:${IMAGE_TAG}" \
	"${REMOTE_REGISTRY}/e2e-fixture:${IMAGE_TAG}" \
	"${REMOTE_REGISTRY}/ptah-executor:${IMAGE_TAG}" \
	"${REMOTE_REGISTRY}/ptah-runner:${IMAGE_TAG}" \
	"${REMOTE_REGISTRY}/postgresql:${IMAGE_TAG}" \
	"${REMOTE_REGISTRY}/mysql:${IMAGE_TAG}"; do
	if docker --context "$DOCKER_CONTEXT" image inspect "$task_image" >/dev/null 2>&1; then
		fail "refusing to overwrite pre-existing image $task_image; choose another E2E_RUN_ID"
	fi
done

timing_next bootstrap tls-proxy-material
mkdir -p "$TLS_PROXY_DIR"
chmod 700 "$TLS_PROXY_DIR"
printf '%s\n' \
	'[req]' \
	'distinguished_name=dn' \
	'x509_extensions=v3_ca' \
	'prompt=no' \
	'[dn]' \
	"CN=${CLUSTER_NAME}-registry-ca" \
	'[v3_ca]' \
	'basicConstraints=critical,CA:TRUE,pathlen:0' \
	'keyUsage=critical,keyCertSign,cRLSign' \
	>"$TLS_PROXY_CA_CONFIG_FILE"
if ! openssl genpkey -algorithm EC -pkeyopt ec_paramgen_curve:P-256 \
	-out "$TLS_PROXY_CA_KEY_FILE" >/dev/null 2>&1 ||
	! openssl req -x509 -new -sha256 -days 2 \
	-key "$TLS_PROXY_CA_KEY_FILE" \
	-config "$TLS_PROXY_CA_CONFIG_FILE" \
	-extensions v3_ca \
	-out "$TLS_PROXY_CA_FILE" >/dev/null 2>&1 ||
	! openssl genpkey -algorithm EC -pkeyopt ec_paramgen_curve:P-256 \
	-out "$TLS_PROXY_CERT_KEY_FILE" >/dev/null 2>&1 ||
	! openssl req -new -sha256 \
	-key "$TLS_PROXY_CERT_KEY_FILE" \
	-subj '/CN=ptah-e2e-registry' \
	-out "$TLS_PROXY_CERT_REQUEST_FILE" >/dev/null 2>&1; then
	fail "could not generate task-scoped TLS proxy key material"
fi
printf '%s\n' \
	'[server]' \
	'basicConstraints=critical,CA:FALSE' \
	'keyUsage=critical,digitalSignature' \
	'extendedKeyUsage=serverAuth' \
	"subjectAltName=DNS:${TLS_PROXY_DNS_NAME}" \
	>"$TLS_PROXY_CERT_EXT_FILE"
if ! openssl x509 -req -sha256 -days 2 \
	-in "$TLS_PROXY_CERT_REQUEST_FILE" \
	-CA "$TLS_PROXY_CA_FILE" \
	-CAkey "$TLS_PROXY_CA_KEY_FILE" \
	-set_serial 1 \
	-extfile "$TLS_PROXY_CERT_EXT_FILE" \
	-extensions server \
	-out "$TLS_PROXY_CERT_FILE" >/dev/null 2>&1; then
	fail "could not sign the task-scoped TLS proxy certificate"
fi
chmod 600 \
	"$TLS_PROXY_CA_KEY_FILE" "$TLS_PROXY_CA_FILE" \
	"$TLS_PROXY_CA_CONFIG_FILE" \
	"$TLS_PROXY_CERT_KEY_FILE" "$TLS_PROXY_CERT_REQUEST_FILE" \
	"$TLS_PROXY_CERT_FILE" "$TLS_PROXY_CERT_EXT_FILE"
# The modules are fetched before the first go command, with three attempts,
# so a module proxy that answers for reasons of its own is not reported as a
# failed step: run 41358175291 lost a job to one "stream error ...
# INTERNAL_ERROR" from proxy.golang.org while compiling the phases, and run
# 41463890340 lost one the same way in the certificate check below, which ran
# before the retried download did. go.sum pins every module, so a retry can
# only fetch the same bytes or fail again.
module_download_attempt=1
until go -C "$ROOT_DIR" mod download; do
	[ "$module_download_attempt" -lt 3 ] ||
		fail "the Go modules could not be downloaded in $module_download_attempt attempts"
	printf 'e2e: module download attempt %s failed; retrying\n' "$module_download_attempt"
	module_download_attempt=$((module_download_attempt + 1))
	sleep 5
done
if ! go -C "$ROOT_DIR" run ./test/e2e/handcraftoci verify-certificate \
	"$TLS_PROXY_CA_FILE" "$TLS_PROXY_CERT_FILE" "$TLS_PROXY_DNS_NAME" \
	>/dev/null; then
	fail "task-scoped TLS proxy certificate verification failed; see verifier error above"
fi

timing_next bootstrap next-release-source
mkdir -p "$NEXT_BUILD_CONTEXT"
git -C "$SOURCE_REPOSITORY_ROOT" archive --format=tar \
	--output="$NEXT_SOURCE_ARCHIVE" "$CONTROLLER_REVISION"
tar -xf "$NEXT_SOURCE_ARCHIVE" -C "$NEXT_BUILD_CONTEXT"

chart_version=$(sed -n 's/^version: //p' "$ROOT_DIR/charts/ptah-operator/Chart.yaml")
[ -n "$chart_version" ] || fail "Helm chart version is missing"
# The archive's timestamps come from the commit the chart is released from, so
# a release run dates it by the release source rather than the harness commit.
chart_epoch_revision=$CONTROLLER_REVISION
if [ -n "$E2E_RELEASE_MANIFEST" ]; then
	chart_epoch_revision=$RELEASE_SOURCE_SHA
fi
chart_source_epoch=$(git -C "$SOURCE_REPOSITORY_ROOT" show -s --format=%ct "$chart_epoch_revision")
printf '%s\n' "$chart_source_epoch" | grep -Eq '^[0-9]+$' ||
	fail "source commit does not have a valid release epoch"
timing_next bootstrap chart-package
printf 'e2e: reproducibly packaging Helm chart %s\n' "$chart_version"
go -C "$ROOT_DIR" run ./hack/chartpackage \
	-epoch "$chart_source_epoch" -destination "$CHART_PACKAGE_DIR"
CHART_PACKAGE="$CHART_PACKAGE_DIR/ptah-operator-${chart_version}.tgz"
[ -f "$CHART_PACKAGE" ] || fail "release chart package was not created: $CHART_PACKAGE"
packaged_chart_metadata=$(helm show chart "$CHART_PACKAGE")
packaged_chart_name=$(printf '%s\n' "$packaged_chart_metadata" |
	awk '$1 == "name:" {print $2}')
packaged_chart_version=$(printf '%s\n' "$packaged_chart_metadata" |
	awk '$1 == "version:" {print $2}')
[ "$packaged_chart_name" = ptah-operator ] ||
	fail "packaged chart name is $packaged_chart_name, want ptah-operator"
[ "$packaged_chart_version" = "$chart_version" ] ||
	fail "packaged chart version is $packaged_chart_version, want $chart_version"
CHART_PACKAGE_DIGEST=$(sha256 <"$CHART_PACKAGE")
if [ -n "$E2E_RELEASE_MANIFEST" ]; then
	verify_release_chart "$CHART_PACKAGE_DIGEST"
fi
chart_asset=${CHART_PACKAGE##*/}
printf 'e2e: installing release-form chart %s (%s)\n' \
	"$chart_asset" "$CHART_PACKAGE_DIGEST"

timing_next bootstrap next-chart-package
printf 'e2e: reproducibly packaging the synthetic next-release Helm chart from commit %s\n' \
	"$CONTROLLER_REVISION"
go -C "$NEXT_BUILD_CONTEXT" run -mod=readonly ./hack/chartpackage \
	-chart charts/ptah-operator \
	-epoch "$chart_source_epoch" \
	-destination "$NEXT_CHART_PACKAGE_DIR"
NEXT_CHART_PACKAGE="$NEXT_CHART_PACKAGE_DIR/ptah-operator-${chart_version}.tgz"
[ -f "$NEXT_CHART_PACKAGE" ] ||
	fail "synthetic next-release chart package was not created: $NEXT_CHART_PACKAGE"
next_packaged_chart_metadata=$(helm show chart "$NEXT_CHART_PACKAGE")
next_packaged_chart_name=$(printf '%s\n' "$next_packaged_chart_metadata" |
	awk '$1 == "name:" {print $2}')
next_packaged_chart_version=$(printf '%s\n' "$next_packaged_chart_metadata" |
	awk '$1 == "version:" {print $2}')
[ "$next_packaged_chart_name" = ptah-operator ] ||
	fail "synthetic packaged chart name is $next_packaged_chart_name, want ptah-operator"
[ "$next_packaged_chart_version" = "$chart_version" ] ||
	fail "synthetic packaged chart version is $next_packaged_chart_version, want $chart_version"
NEXT_CHART_PACKAGE_DIGEST=$(sha256 <"$NEXT_CHART_PACKAGE")
printf 'e2e: synthetic next-release chart %s has digest %s\n' \
	"${NEXT_CHART_PACKAGE##*/}" "$NEXT_CHART_PACKAGE_DIGEST"

timing_next bootstrap buildx-setup
mkdir -p "$DOCKER_CLI_CONFIG/cli-plugins"
ln -s "$BUILDX_PLUGIN_PATH" "$DOCKER_CLI_CONFIG/cli-plugins/docker-buildx"
unset DOCKER_HOST
DOCKER_CONFIG=$DOCKER_CLI_CONFIG docker context create "$TASK_DOCKER_CONTEXT" \
	--docker "host=${DOCKER_ENDPOINT}" >/dev/null
export DOCKER_HOST="$DOCKER_ENDPOINT"
export DOCKER_CONFIG="$DOCKER_CLI_CONFIG"
DOCKER_CONTEXT=$TASK_DOCKER_CONTEXT
docker --context "$DOCKER_CONTEXT" buildx inspect "$DOCKER_CONTEXT" >/dev/null 2>&1 ||
	fail "isolated Docker config cannot use its task-scoped Buildx builder"

timing_next bootstrap source-image-pulls
if ! docker --context "$DOCKER_CONTEXT" image inspect "$KIND_NODE_IMAGE" >/dev/null 2>&1; then
	KIND_NODE_IMAGE_CREATED=1
fi
if ! docker --context "$DOCKER_CONTEXT" network inspect kind >/dev/null 2>&1; then
	KIND_NETWORK_CREATED=1
fi

ensure_source_image() {
	source_image=$1
	if docker --context "$DOCKER_CONTEXT" image inspect "$source_image" >/dev/null 2>&1; then
		printf 'e2e: preserving and using cached source image %s\n' "$source_image"
		return
	fi
	printf 'e2e: pulling source image %s through Docker context %s\n' \
		"$source_image" "$SELECTED_DOCKER_CONTEXT"
	# Three attempts, because the registry is the one input here that answers
	# for reasons of its own: run 35335451239 lost a fifty-minute job to one
	# "Error response from daemon" from Docker Hub, three minutes in. The image
	# is pinned by digest, so a retry can only fetch the same bytes or fail
	# again -- there is no outcome a retry could invent.
	source_pull_attempt=1
	while :; do
		if docker --context "$DOCKER_CONTEXT" pull "$source_image"; then
			break
		fi
		if [ "$source_pull_attempt" -ge 3 ]; then
			fail "source image $source_image could not be pulled in $source_pull_attempt attempts"
		fi
		printf 'e2e: pull attempt %s for %s failed; retrying\n' \
			"$source_pull_attempt" "$source_image"
		source_pull_attempt=$((source_pull_attempt + 1))
		sleep 5
	done
	add_created_image "$source_image"
}

PUSHED_IMAGE_REF=
push_task_image() {
	push_source=$1
	push_repository=$2
	push_target="${REMOTE_REGISTRY}/${push_repository}:${IMAGE_TAG}"
	add_created_image "$push_target"
	docker --context "$DOCKER_CONTEXT" tag "$push_source" "$push_target"
	push_output=$(docker --context "$DOCKER_CONTEXT" push "$push_target")
	printf '%s\n' "$push_output"
	push_digest=$(printf '%s\n' "$push_output" |
		sed -n 's/^.*digest: \(sha256:[0-9a-f]\{64\}\).*$/\1/p' | tail -n 1)
	printf '%s\n' "$push_digest" | grep -Eq '^sha256:[0-9a-f]{64}$' ||
		fail "could not determine the registry digest for $push_target"
	PUSHED_IMAGE_REF="${REGISTRY_HOST}/${push_repository}@${push_digest}"
}

mirror_task_image() {
	mirror_source=$1
	mirror_repository=$2
	ensure_source_image "$mirror_source"
	push_task_image "$mirror_source" "$mirror_repository"
}

# copy_platform_image copies the one image a pinned third-party index names
# for the cluster's architecture into the task registry, unchanged. A Docker
# tag-and-push of such an index re-encodes it, and on a containerd image store
# refuses some with "does not provide any platform"; copying the whole index
# would carry every platform its publisher builds, Windows images included.
copy_platform_image() {
	copy_source=$1
	copy_repository=$2
	copy_platform=$3
	copy_output=$(go -C "$ROOT_DIR" run ./hack/imagecopy \
		-from "$copy_source" \
		-to "${REMOTE_REGISTRY}/${copy_repository}:${IMAGE_TAG}" \
		-to-plain-http \
		-to-username "$REGISTRY_USERNAME" \
		-to-password-file "$REGISTRY_PASSWORD_FILE" \
		-platform "$copy_platform") ||
		fail "could not copy the $copy_platform image of $copy_source into the task registry"
	copy_index=$(printf '%s\n' "$copy_output" | jq -r '.index // empty')
	[ "$copy_index" = "${copy_source#*@}" ] ||
		fail "the $copy_platform image copied for $copy_source came from index $copy_index"
	copy_digest=$(printf '%s\n' "$copy_output" | jq -r '.digest // empty')
	printf '%s\n' "$copy_digest" | grep -Eq '^sha256:[0-9a-f]{64}$' ||
		fail "the $copy_platform image copied for $copy_source has no digest"
	PUSHED_IMAGE_REF="${REGISTRY_HOST}/${copy_repository}@${copy_digest}"
	printf 'e2e: copied the %s image %s of %s into the task registry unchanged\n' \
		"$copy_platform" "$copy_digest" "$copy_source"
}

# fetch_pinned_chart downloads a chart package and refuses it unless its
# SHA-256 is the one pinned beside its address.
fetch_pinned_chart() {
	chart_url=$1
	chart_sha256=$2
	chart_file=$3
	curl --fail --silent --show-error --location --retry 3 --output "$chart_file" "$chart_url" ||
		fail "could not download $chart_url"
	chart_digest=$(sha256 <"$chart_file")
	[ "$chart_digest" = "$chart_sha256" ] ||
		fail "$chart_url has SHA-256 $chart_digest, and the driver pins $chart_sha256"
}

# copy_release_image copies a prepared release image into the task registry
# with its index and every platform manifest unchanged, so the digest a Pod
# runs is the digest the release names. A push through Docker would re-encode
# the image and report a digest nobody released.
copy_release_image() {
	copy_source=$1
	copy_repository=$2
	copy_output=$(go -C "$ROOT_DIR" run ./hack/imagecopy \
		-from "$copy_source" \
		-to "${REMOTE_REGISTRY}/${copy_repository}:${IMAGE_TAG}" \
		-to-plain-http \
		-to-username "$REGISTRY_USERNAME" \
		-to-password-file "$REGISTRY_PASSWORD_FILE" \
		-require-platforms linux/amd64,linux/arm64) ||
		fail "could not copy release image $copy_source into the task registry"
	copy_digest=$(printf '%s\n' "$copy_output" | jq -r '.digest // empty')
	[ "$copy_digest" = "${copy_source#*@}" ] ||
		fail "the task registry holds $copy_digest for release image $copy_source"
	printf '%s\n' "$copy_output" >>"$RELEASE_IMAGES_FILE"
	PUSHED_IMAGE_REF="${REGISTRY_HOST}/${copy_repository}@${copy_digest}"
	printf 'e2e: copied release image %s into the task registry unchanged\n' "$copy_source"
}

sed "s/__API_SERVER_PORT__/${E2E_API_SERVER_PORT}/g" \
	"$ROOT_DIR/testdata/e2e/kind.yaml.tmpl" >"$KIND_CONFIG"
# The template ends with its node list, so the isolation worker is appended
# before the patches that follow that list.
if [ "$ISOLATION_WORKER" = true ]; then
	cat "$ROOT_DIR/testdata/e2e/kind-isolation-worker.yaml.tmpl" >>"$KIND_CONFIG"
fi
EXPECTED_API_SERVER_FEATURE_GATES=
append_api_server_feature_gate_patch() {
	feature_gate_minor=$1
	feature_gate_config=$2
	case "$feature_gate_minor" in
	1.35)
		EXPECTED_API_SERVER_FEATURE_GATES=GenericWorkload=true
		{
			printf '%s\n' 'kubeadmConfigPatchesJSON6902:'
			printf '%s\n' '- group: kubeadm.k8s.io'
			printf '%s\n' '  version: v1beta3'
			printf '%s\n' '  kind: ClusterConfiguration'
			printf '%s\n' '  patch: |'
			printf '%s\n' '    - op: add'
			printf '%s\n' '      path: /apiServer/extraArgs/feature-gates'
			printf '%s\n' '      value: GenericWorkload=true'
		} >>"$feature_gate_config"
		;;
	1.36) ;;
	1.37)
		EXPECTED_API_SERVER_FEATURE_GATES=EmptyDirVolumeMode=true,EvictionRequestAPI=true,GenericWorkload=true,VolumeBindMountOptions=true,WorkloadWithJob=true
		{
			printf '%s\n' 'kubeadmConfigPatchesJSON6902:'
			printf '%s\n' '- group: kubeadm.k8s.io'
			printf '%s\n' '  version: v1beta4'
			printf '%s\n' '  kind: ClusterConfiguration'
			printf '%s\n' '  patch: |'
			printf '%s\n' '    - op: add'
			printf '%s\n' '      path: /apiServer/extraArgs/-'
			printf '%s\n' '      value:'
			printf '%s\n' '        name: feature-gates'
			printf '%s\n' '        value: EmptyDirVolumeMode=true,EvictionRequestAPI=true,GenericWorkload=true,VolumeBindMountOptions=true,WorkloadWithJob=true'
		} >>"$feature_gate_config"
		;;
	esac
}
append_api_server_feature_gate_patch "$K8S_MAJOR_MINOR" "$KIND_CONFIG"

if [ "$E2E_DIRECT_HOST_ACCESS" -eq 0 ]; then
	ssh_args="-N -o BatchMode=yes -o ExitOnForwardFailure=yes"
	if [ -n "$E2E_SSH_PORT" ]; then
		ssh_args="$ssh_args -p $E2E_SSH_PORT"
	fi
	TUNNEL_FORWARD="127.0.0.1:${E2E_API_SERVER_PORT}:127.0.0.1:${E2E_API_SERVER_PORT}"
	# shellcheck disable=SC2086 # ssh_args intentionally expands into separate options.
	ssh $ssh_args \
		-L "$TUNNEL_FORWARD" \
		-L "127.0.0.1:${E2E_REGISTRY_PORT}:127.0.0.1:${E2E_REGISTRY_PORT}" \
		"$E2E_SSH_TARGET" >"$TUNNEL_LOG" 2>&1 &
	TUNNEL_PID=$!
	sleep 1
	if ! kill -0 "$TUNNEL_PID" >/dev/null 2>&1; then
		cat "$TUNNEL_LOG" >&2
		fail "could not establish the Kubernetes API SSH tunnel"
	fi
fi

timing_next bootstrap prebuilt-images
if [ -n "$E2E_PREBUILT_IMAGE_DIR" ]; then
	load_prebuilt_images
fi
if [ -n "$E2E_RUNNER_IMAGE" ]; then
	RUNNER_SOURCE_IMAGE=$E2E_RUNNER_IMAGE
else
	RUNNER_SOURCE_IMAGE=$OPERATOR_IMAGE
fi

timing_next bootstrap operator-image
# A run that stops at the cluster builds and audits no image: the images reach
# the cluster in the registry stage, which that run never starts.
if [ -z "$E2E_PREBUILT_IMAGE_DIR" ] && [ "$E2E_STOP_AFTER" != cluster ]; then
	printf 'e2e: building %s with Docker context %s\n' "$OPERATOR_IMAGE" "$SELECTED_DOCKER_CONTEXT"
	IMAGE_CREATED=1
	add_created_image "$OPERATOR_IMAGE"
	docker --context "$DOCKER_CONTEXT" buildx build \
		--builder "$DOCKER_CONTEXT" \
		--load \
		--file "$ROOT_DIR/test/e2e/Dockerfile.operator" \
		--build-arg "REVISION=$CONTROLLER_REVISION" \
		--label "ptah.run/e2e-role=operator" \
		--label "ptah.run/e2e-operator-revision=$CONTROLLER_REVISION" \
		--target operator \
		--tag "$OPERATOR_IMAGE" "$ROOT_DIR"
	timing_next bootstrap next-operator-image
	printf 'e2e: building the synthetic next-release image %s from exact commit archive %s\n' \
		"$NEXT_OPERATOR_IMAGE" "$CONTROLLER_REVISION"
	add_created_image "$NEXT_OPERATOR_IMAGE"
	docker --context "$DOCKER_CONTEXT" buildx build \
		--builder "$DOCKER_CONTEXT" \
		--load \
		--file "$NEXT_BUILD_CONTEXT/test/e2e/Dockerfile.operator" \
		--build-arg "REVISION=$CONTROLLER_REVISION" \
		--label "ptah.run/e2e-role=next-operator" \
		--label "ptah.run/e2e-operator-revision=$CONTROLLER_REVISION" \
		--target operator \
		--tag "$NEXT_OPERATOR_IMAGE" "$NEXT_BUILD_CONTEXT"
	timing_next bootstrap fixture-image
	add_created_image "$FIXTURE_BUILD_IMAGE"
	docker --context "$DOCKER_CONTEXT" buildx build \
		--builder "$DOCKER_CONTEXT" \
		--load \
		--file "$ROOT_DIR/test/e2e/Dockerfile.operator" \
		--build-arg "REVISION=$CONTROLLER_REVISION" \
		--label "ptah.run/e2e-role=fixture" \
		--label "ptah.run/e2e-operator-revision=$CONTROLLER_REVISION" \
		--target fixture \
		--tag "$FIXTURE_BUILD_IMAGE" "$ROOT_DIR"
fi

timing_next bootstrap image-audit
# audit_controller_image holds an operator image to what a controller image may
# carry: the manager and its runner binaries, and no test-only fixture.
audit_controller_image() {
	create_image_audit_container "$1"
	docker --context "$DOCKER_CONTEXT" export "$IMAGE_AUDIT_CONTAINER_ID" >"$IMAGE_AUDIT_ARCHIVE"
	if tar -tf "$IMAGE_AUDIT_ARCHIVE" | grep -Eq '(^|/)e2e-handcraft-oci$'; then
		fail "the controller image contains the test-only OCI publisher"
	fi
	if tar -tf "$IMAGE_AUDIT_ARCHIVE" | grep -Eq '(^|/)e2e-alert-sink$'; then
		fail "the controller image contains the test-only alert receiver"
	fi
	if tar -tf "$IMAGE_AUDIT_ARCHIVE" | grep -Eq '(^|/)e2e-upgrade-observer$'; then
		fail "the controller image contains the external upgrade observer fixture"
	fi
	if tar -tf "$IMAGE_AUDIT_ARCHIVE" | grep -Eq '(^|/)e2e-minio$'; then
		fail "the controller image contains the test-only S3 server"
	fi
	if tar -tf "$IMAGE_AUDIT_ARCHIVE" | grep -Eq '(^|/)e2e-protocol-runner(\.json)?$'; then
		fail "the controller image contains the unsupported-runner fixture"
	fi
	tar -tf "$IMAGE_AUDIT_ARCHIVE" | grep -Eq '(^|/)manager$' ||
		fail "the controller image does not contain /manager"
	tar -tf "$IMAGE_AUDIT_ARCHIVE" | grep -Eq '(^|/)ptah-runner$' ||
		fail "the controller image does not contain /ptah-runner"
	tar -tf "$IMAGE_AUDIT_ARCHIVE" | grep -Eq '(^|/)ptah-crd-manager$' ||
		fail "the controller image does not contain /ptah-crd-manager"
	remove_image_audit_container
}

# audit_candidate_images audits every operator image this run builds or
# installs as the candidate. A release run installs the release's image rather
# than the one built here, so that image is pulled for this platform and held
# to the same rules: a clean local build says nothing about the bytes installed.
audit_candidate_images() {
	audit_controller_image "$OPERATOR_IMAGE"
	if [ -n "$E2E_RELEASE_MANIFEST" ]; then
		ensure_source_image "$RELEASE_OPERATOR_IMAGE"
		audit_controller_image "$RELEASE_OPERATOR_IMAGE"
	fi
}
if [ "$E2E_STOP_AFTER" != cluster ]; then
	audit_candidate_images

	create_image_audit_container "$FIXTURE_BUILD_IMAGE"
	docker --context "$DOCKER_CONTEXT" export "$IMAGE_AUDIT_CONTAINER_ID" >"$IMAGE_AUDIT_ARCHIVE"
	tar -tf "$IMAGE_AUDIT_ARCHIVE" | grep -Eq '(^|/)e2e-handcraft-oci$' ||
		fail "the isolated fixture image does not contain /e2e-handcraft-oci"
	tar -tf "$IMAGE_AUDIT_ARCHIVE" | grep -Eq '(^|/)e2e-alert-sink$' ||
		fail "the isolated fixture image does not contain /e2e-alert-sink"
	tar -tf "$IMAGE_AUDIT_ARCHIVE" | grep -Eq '(^|/)e2e-upgrade-observer$' ||
		fail "the isolated fixture image does not contain /e2e-upgrade-observer"
	tar -tf "$IMAGE_AUDIT_ARCHIVE" | grep -Eq '(^|/)e2e-git-server$' ||
		fail "the isolated fixture image does not contain /e2e-git-server"
	tar -tf "$IMAGE_AUDIT_ARCHIVE" | grep -Eq '(^|/)e2e-https-server$' ||
		fail "the isolated fixture image does not contain /e2e-https-server"
	tar -tf "$IMAGE_AUDIT_ARCHIVE" | grep -Eq '(^|/)e2e-minio$' ||
		fail "the isolated fixture image does not contain /e2e-minio"
	tar -tf "$IMAGE_AUDIT_ARCHIVE" | grep -Eq '(^|/)e2e-protocol-runner$' ||
		fail "the isolated fixture image does not contain the unsupported runner"
	tar -tf "$IMAGE_AUDIT_ARCHIVE" | grep -Eq '(^|/)e2e-protocol-runner\.json$' ||
		fail "the isolated fixture image does not contain unsupported-runner provenance"
	if tar -tf "$IMAGE_AUDIT_ARCHIVE" | grep -Eq '(^|/)(manager|ptah-runner)$'; then
		fail "the isolated fixture image contains an operator binary"
	fi
	remove_image_audit_container
fi

# The images are built and audited, and no cluster exists yet, which is what
# makes this the boundary a matrix can share: one runner writes the four images
# and every Kubernetes minor loads the same bytes instead of building its own.
if [ "$E2E_STOP_AFTER" = images ]; then
	export_task_images
	timing_end pass
	write_timing_context
	PHASE_COMPLETED=1
	exit 0
fi

# The phases the Go harness carries run from one test binary, built from the
# snapshot before any cluster exists: a phase that does not compile costs a
# build rather than a cluster. A bootstrap that stops before its phases runs
# none of them and builds nothing, and neither does a stop at the cluster.
timing_next bootstrap go-phases
GO_PHASE_BINARY=$WORK_DIR/ptah-e2e.test
if [ "$E2E_STOP_AFTER" != bootstrap ] && [ "$E2E_STOP_AFTER" != cluster ]; then
	go -C "$ROOT_DIR" test -tags e2e -c -o "$GO_PHASE_BINARY" ./test/e2e ||
		fail "the Go acceptance phases do not compile"
fi

timing_next bootstrap kind-cluster

# Every kind node is a container whose kubelet, kube-proxy and containerd hold
# inotify instances, and the nodes share the Docker host's limit of instances
# per user. An ubuntu-26.04 runner allows 128, which a four-node cluster
# exceeds: kube-proxy stops with "fsnotify watcher init: too many open files",
# a node without it cannot reach the API Service, and the first Job that needs
# that fails far from the cause. The limits belong to the Docker host, which
# is not this machine when the context is remote, so they are read and raised
# through a privileged container of the node image, as privileged as kind's
# nodes. They are only ever raised. A host that refuses the write still runs
# while it allows the 512 instances kind documents; below that the run stops
# here, where the cause has a name. Only the instance limit is required of
# such a host: it is the one the failure above measured.
E2E_INOTIFY_INSTANCES=8192
E2E_INOTIFY_WATCHES=524288
E2E_INOTIFY_INSTANCES_REQUIRED=512
inotify_limits() {
	limits=$(docker --context "$DOCKER_CONTEXT" run --rm --pull never --privileged --network none --entrypoint sh "$KIND_NODE_IMAGE" -c \
		'printf "%s %s\n" "$(cat /proc/sys/fs/inotify/max_user_instances)" "$(cat /proc/sys/fs/inotify/max_user_watches)"') ||
		fail "could not read the Docker host's inotify limits"
	printf '%s\n' "$limits" | grep -Eq '^[0-9]+ [0-9]+$' ||
		fail "the Docker host reported its inotify limits as '$limits'"
	printf '%s\n' "$limits"
}
# pull_image_with_retries pulls the image $1 names unless the Docker host has
# it, in up to three attempts five seconds apart; $2 says what the image is.
pull_image_with_retries() {
	pull_attempt=1
	until docker --context "$DOCKER_CONTEXT" image inspect "$1" >/dev/null 2>&1 ||
		docker --context "$DOCKER_CONTEXT" pull "$1"; do
		[ "$pull_attempt" -lt 3 ] ||
			fail "$2 $1 could not be pulled in $pull_attempt attempts"
		printf 'e2e: pull attempt %s for %s failed; retrying\n' "$pull_attempt" "$1"
		pull_attempt=$((pull_attempt + 1))
		sleep 5
	done
}

# prepare_kind_load_balancer_image gives the Docker host the image kind runs a
# cluster's load balancer from, when the rendered configuration gives it one:
# kind does that for more than one control plane. The image is pulled by its
# pinned digest with the retries above and given the name kind runs, which
# kind's docker run then finds without pulling. A name the host already has
# is used only when it is the pinned image. KIND_LOAD_BALANCER_IMAGE_CREATED
# records that this run pulled the image, so the cleanup removes that and
# nothing that was there before.
prepare_kind_load_balancer_image() {
	kind_control_planes=$(grep -Ec '^[[:space:]]*-[[:space:]]*role:[[:space:]]*control-plane[[:space:]]*$' "$KIND_CONFIG" || :)
	[ "${kind_control_planes:-0}" -gt 1 ] || return 0
	if ! docker --context "$DOCKER_CONTEXT" image inspect "$KIND_LOAD_BALANCER_REFERENCE" >/dev/null 2>&1; then
		if ! docker --context "$DOCKER_CONTEXT" image inspect "$KIND_LOAD_BALANCER_PINNED" >/dev/null 2>&1; then
			KIND_LOAD_BALANCER_IMAGE_CREATED=1
			pull_image_with_retries "$KIND_LOAD_BALANCER_PINNED" 'kind load balancer image'
		fi
		docker --context "$DOCKER_CONTEXT" tag "$KIND_LOAD_BALANCER_PINNED" "$KIND_LOAD_BALANCER_REFERENCE" ||
			fail "could not name kind load balancer image $KIND_LOAD_BALANCER_PINNED $KIND_LOAD_BALANCER_REFERENCE"
	fi
	kind_load_balancer_named=$(docker --context "$DOCKER_CONTEXT" image inspect --format '{{.Id}}' "$KIND_LOAD_BALANCER_REFERENCE") ||
		fail "the Docker host has no kind load balancer image $KIND_LOAD_BALANCER_REFERENCE"
	kind_load_balancer_pinned=$(docker --context "$DOCKER_CONTEXT" image inspect --format '{{.Id}}' "$KIND_LOAD_BALANCER_PINNED") ||
		fail "the Docker host has $KIND_LOAD_BALANCER_REFERENCE but not the pinned $KIND_LOAD_BALANCER_PINNED"
	[ "$kind_load_balancer_named" = "$kind_load_balancer_pinned" ] ||
		fail "$KIND_LOAD_BALANCER_REFERENCE on the Docker host is image $kind_load_balancer_named, not the pinned $KIND_LOAD_BALANCER_PINNED ($kind_load_balancer_pinned)"
	KIND_LOAD_BALANCER_IMAGE_ID=$kind_load_balancer_pinned
	printf 'e2e: kind load balancer image %s is the pinned %s\n' \
		"$KIND_LOAD_BALANCER_REFERENCE" "$KIND_LOAD_BALANCER_PINNED"
}

# assert_kind_load_balancer_image holds that kind ran its load balancer from
# the prepared image. kind spells the name in its own source, so a pin read
# from another kind version leaves kind pulling a name of its own, once, and
# this is where that shows.
assert_kind_load_balancer_image() {
	[ -n "$KIND_LOAD_BALANCER_IMAGE_ID" ] || return 0
	kind_load_balancer_ran=$(docker --context "$DOCKER_CONTEXT" container inspect \
		--format '{{.Config.Image}} {{.Image}}' "${CLUSTER_NAME}-external-load-balancer") ||
		fail "could not read the image kind's load balancer ${CLUSTER_NAME}-external-load-balancer runs"
	[ "$kind_load_balancer_ran" = "$KIND_LOAD_BALANCER_REFERENCE $KIND_LOAD_BALANCER_IMAGE_ID" ] ||
		fail "kind ran its load balancer as '$kind_load_balancer_ran', not the pinned $KIND_LOAD_BALANCER_REFERENCE ($KIND_LOAD_BALANCER_IMAGE_ID); pin the image kind $EXPECTED_KIND_VERSION names in pkg/cluster/internal/loadbalancer"
}

ensure_inotify_capacity() (
	# The probe is the first container of the node image, so the image is
	# pulled here with the retries kind's own pull would have given it.
	# source-image-pulls already recorded whether this run brings it in.
	pull_image_with_retries "$KIND_NODE_IMAGE" 'kind node image'
	before=$(inotify_limits)
	instances=${before% *}
	watches=${before#* }
	if [ "$instances" -ge "$E2E_INOTIFY_INSTANCES" ] && [ "$watches" -ge "$E2E_INOTIFY_WATCHES" ]; then
		return 0
	fi
	[ "$instances" -ge "$E2E_INOTIFY_INSTANCES" ] || instances=$E2E_INOTIFY_INSTANCES
	[ "$watches" -ge "$E2E_INOTIFY_WATCHES" ] || watches=$E2E_INOTIFY_WATCHES
	# A refused write is judged by the limits read back, not by its status.
	docker --context "$DOCKER_CONTEXT" run --rm --pull never --privileged --network none --entrypoint sh "$KIND_NODE_IMAGE" -c \
		"echo $instances >/proc/sys/fs/inotify/max_user_instances; echo $watches >/proc/sys/fs/inotify/max_user_watches" \
		>/dev/null || :
	after=$(inotify_limits)
	if [ "$after" = "$instances $watches" ]; then
		printf 'e2e: raised the Docker host'"'"'s inotify limits from %s instances and %s watches to %s and %s\n' \
			"${before% *}" "${before#* }" "$instances" "$watches"
		return 0
	fi
	[ "${after% *}" -ge "$E2E_INOTIFY_INSTANCES_REQUIRED" ] ||
		fail "the Docker host allows ${after% *} inotify instances per user and refused more; kind nodes need at least $E2E_INOTIFY_INSTANCES_REQUIRED, so set fs.inotify.max_user_instances=$E2E_INOTIFY_INSTANCES on it"
	printf 'e2e: the Docker host keeps its inotify limits at %s instances and %s watches after a request for %s and %s\n' \
		"${after% *}" "${after#* }" "$instances" "$watches"
)
ensure_inotify_capacity
prepare_kind_load_balancer_image

printf 'e2e: creating kind cluster %s with Kubernetes %s\n' "$CLUSTER_NAME" "$K8S_VERSION"

# run_kind_create_cluster creates the cluster once. kind's output reaches the
# run's log through tee as it is written, and the copy in $1 is what
# create_kind_cluster reads. A pipe ends with its last command's status, so
# kind's own status goes through a file beside the copy.
run_kind_create_cluster() {
	{
		kind_create_status=0
		kind create cluster \
			--name "$CLUSTER_NAME" \
			--image "$KIND_NODE_IMAGE" \
			--config "$KIND_CONFIG" \
			--kubeconfig "$KUBECONFIG_FILE" \
			--wait 5m 2>&1 || kind_create_status=$?
		printf '%s\n' "$kind_create_status" >"$1.status"
	} | tee -- "$1" >&2 ||
		fail "could not keep a copy of kind's output in $1"
	read -r kind_create_status <"$1.status" ||
		fail "kind create cluster ended without recording its exit status"
}

# kind gives every control plane of a cluster with more than one a random host
# port for its API server. It picks the port by listening on port 0 and closes
# that listener before docker run binds the port, and it creates the nodes
# concurrently, so two control planes can draw the same port. Docker refuses
# the second with "port is already allocated", and the configuration cannot pin
# those ports. kind draws new ones on every create, so that refusal earns one
# more attempt. Any other failure, or the same one twice, ends the run.
#
# kind deletes the nodes of a failed create unless --retain is passed, but it
# ignores the result of that delete, and it returns at the first node that
# failed without waiting for the others, so a node still being made can be left
# behind. The delete here runs after kind has exited and its result counts. The
# kubeconfig goes too, so the second attempt starts from what the first did.
# The log follower started once, before the first attempt, serves both.
create_kind_cluster() {
	CLUSTER_CREATED=1
	debug_logs_start_following
	run_kind_create_cluster "$WORK_DIR/kind-create-1.log"
	[ "$kind_create_status" -ne 0 ] || return 0
	grep -Fq 'port is already allocated' "$WORK_DIR/kind-create-1.log" ||
		fail "kind create cluster failed with status $kind_create_status; its output is above"
	printf '%s\n' 'e2e: kind create cluster lost a race for a host port ("port is already allocated"); deleting the half-made cluster and creating it once more'
	kind delete cluster --name "$CLUSTER_NAME" --kubeconfig "$KUBECONFIG_FILE" ||
		fail "could not delete the half-made kind cluster $CLUSTER_NAME before creating it again"
	rm -f -- "$KUBECONFIG_FILE"
	run_kind_create_cluster "$WORK_DIR/kind-create-2.log"
	[ "$kind_create_status" -ne 0 ] || return 0
	fail "kind create cluster failed again with status $kind_create_status after one retry for an allocated host port; its output is above"
}
create_kind_cluster
if suite_runs_phase alerting || suite_runs_phase alerting-operations || suite_runs_phase alerting-certificates; then
	configure_control_plane_memory
fi
require_ready_nodes "after kind cluster creation"
assert_kind_ha_topology
assert_kind_load_balancer_image
assert_kubelet_log_budget
assert_api_server_endpoint_inventory
assert_api_server_feature_gate_scope "$EXPECTED_API_SERVER_FEATURE_GATES"

server_version=$(kubectl --kubeconfig "$KUBECONFIG_FILE" version -o json |
	jq -r '.serverVersion.gitVersion')
case "$server_version" in
	v"$K8S_VERSION"*) ;;
	*) fail "cluster reports $server_version, expected v$K8S_VERSION" ;;
esac
client_version=$(kubectl version --client -o json | jq -r '.clientVersion.gitVersion')
client_major=$(printf '%s\n' "$client_version" | sed -n 's/^v\([0-9][0-9]*\)\..*$/\1/p')
client_minor=$(printf '%s\n' "$client_version" | sed -n 's/^v[0-9][0-9]*\.\([0-9][0-9]*\)\..*$/\1/p')
server_major=$(printf '%s\n' "$K8S_VERSION" | cut -d. -f1)
server_minor=$(printf '%s\n' "$K8S_VERSION" | cut -d. -f2)
if [ -z "$client_major" ] || [ -z "$client_minor" ]; then
	fail "could not parse kubectl client version $client_version"
fi
[ "$client_major" -eq "$server_major" ] ||
	fail "kubectl $client_version has a different major version than Kubernetes $K8S_VERSION"
minor_skew=$((client_minor - server_minor))
if [ "$minor_skew" -lt -1 ] || [ "$minor_skew" -gt 1 ]; then
	fail "kubectl $client_version is outside the supported one-minor skew for Kubernetes $K8S_VERSION"
fi

ADMISSION_OPENAPI_FILE=$WORK_DIR/admissionregistration-openapi-v3.json
kubectl --kubeconfig "$KUBECONFIG_FILE" get --raw \
	/openapi/v3/apis/admissionregistration.k8s.io/v1 >"$ADMISSION_OPENAPI_FILE"
jq -e -f "$ROOT_DIR/hack/admission-schema-contract.jq" \
	"$ADMISSION_OPENAPI_FILE" >/dev/null ||
	fail "Kubernetes $K8S_VERSION admission schema exceeds the frozen certificate write boundary"

CONTROLLER_BATCH_OPENAPI_FILE=$WORK_DIR/controller-batch-openapi-v3.json
CONTROLLER_CORE_OPENAPI_FILE=$WORK_DIR/controller-core-openapi-v3.json
kubectl --kubeconfig "$KUBECONFIG_FILE" get --raw \
	/openapi/v3/apis/batch/v1 >"$CONTROLLER_BATCH_OPENAPI_FILE"
kubectl --kubeconfig "$KUBECONFIG_FILE" get --raw \
	/openapi/v3/api/v1 >"$CONTROLLER_CORE_OPENAPI_FILE"
jq -e \
	--arg minor "${server_major}.${server_minor}" \
	--slurpfile core "$CONTROLLER_CORE_OPENAPI_FILE" \
	-f "$ROOT_DIR/hack/controller-object-schema-contract.jq" \
	"$CONTROLLER_BATCH_OPENAPI_FILE" >/dev/null ||
	fail "Kubernetes $K8S_VERSION Job/Pod API exceeds the reviewed controller write boundary"

# A run that checks cluster creation stops here: the cluster exists and has
# passed every check above, and nothing has been put on it yet. The stage
# closes as passed, and the exit leaves the cleanup trap armed, so the cluster
# and everything this run pulled are removed as after any run.
if [ "$E2E_STOP_AFTER" = cluster ]; then
	timing_end pass
	write_timing_context
	PHASE_COMPLETED=1
	printf 'e2e: cluster %s runs Kubernetes %s and passed its checks; E2E_STOP_AFTER=cluster stops before the registry\n' \
		"$CLUSTER_NAME" "$server_version"
	exit 0
fi

ensure_source_image "$E2E_REGISTRY_IMAGE"
timing_next bootstrap registry
printf 'e2e: starting isolated registry %s on Docker context %s\n' \
	"$REGISTRY_CONTAINER" "$SELECTED_DOCKER_CONTEXT"
REGISTRY_CREATED=1
umask 077
if ! printf '%s\n' "$REGISTRY_PASSWORD" | \
	htpasswd -Bni "$REGISTRY_USERNAME" >"$REGISTRY_HTPASSWD_FILE"; then
	fail "could not create task-scoped registry authentication data"
fi
docker --context "$DOCKER_CONTEXT" create --restart=no \
	--name "$REGISTRY_CONTAINER" \
	--network kind \
	--network-alias "$REGISTRY_DNS_NAME" \
	--publish "127.0.0.1:${E2E_REGISTRY_PORT}:5000" \
	--label "operator.ptah.run/e2e-owner=${CLUSTER_NAME}" \
	--label 'operator.ptah.run/e2e-component=registry' \
	--env REGISTRY_AUTH=htpasswd \
	--env REGISTRY_AUTH_HTPASSWD_REALM=ptah-e2e \
	--env REGISTRY_AUTH_HTPASSWD_PATH=/registry.htpasswd \
	"$E2E_REGISTRY_IMAGE" >/dev/null
docker --context "$DOCKER_CONTEXT" cp "$REGISTRY_HTPASSWD_FILE" \
	"${REGISTRY_CONTAINER}:/registry.htpasswd"
REGISTRY_CONTAINER_ID=$(docker --context "$DOCKER_CONTEXT" container inspect \
	--format '{{.Id}}' "$REGISTRY_CONTAINER")
printf '%s\n' "$REGISTRY_CONTAINER_ID" | grep -Eq '^[0-9a-f]{64}$' ||
	fail "registry container does not have an exact Docker ID"
docker --context "$DOCKER_CONTEXT" start "$REGISTRY_CONTAINER" >/dev/null

registry_deadline=$(($(date +%s) + 60))
registry_ready=0
while [ "$(date +%s)" -lt "$registry_deadline" ]; do
	registry_status=$(curl --silent --output /dev/null --write-out '%{http_code}' \
		"http://${REMOTE_REGISTRY}/v2/" 2>/dev/null || true)
	if [ "$registry_status" = 401 ]; then
		registry_ready=1
		break
	fi
	sleep 1
done
[ "$registry_ready" -eq 1 ] || fail "authenticated registry did not become ready"
printf 'machine 127.0.0.1 login %s password %s\n' \
	"$REGISTRY_USERNAME" "$REGISTRY_PASSWORD" >"$REGISTRY_NETRC_FILE"
authenticated_status=$(curl --silent --output /dev/null --write-out '%{http_code}' \
	--netrc-file "$REGISTRY_NETRC_FILE" "http://${REMOTE_REGISTRY}/v2/")
[ "$authenticated_status" = 200 ] ||
	fail "registry refused its task-scoped credentials"
printf '%s' "$REGISTRY_PASSWORD" | docker --context "$DOCKER_CONTEXT" login \
	"$REMOTE_REGISTRY" --username "$REGISTRY_USERNAME" --password-stdin >/dev/null
REGISTRY_IP=$(docker --context "$DOCKER_CONTEXT" container inspect \
	--format '{{with index .NetworkSettings.Networks "kind"}}{{.IPAddress}}{{end}}' \
	"$REGISTRY_CONTAINER")
printf '%s\n' "$REGISTRY_IP" | grep -Eq '^[0-9]+(\.[0-9]+){3}$' ||
	fail "registry container has no IPv4 address on the kind network"

printf 'server = "http://%s"\n\n[host."http://%s"]\n  capabilities = ["pull", "resolve"]\n' \
	"$REGISTRY_HOST" "$REGISTRY_HOST" >"$REGISTRY_HOSTS_FILE"
configure_registry_hosts_on_kind_nodes

printf '%s\n' 'e2e: mirroring immutable execution and database images into the isolated registry'
RELEASE_IMAGES_FILE=$WORK_DIR/release-images.jsonl
: >"$RELEASE_IMAGES_FILE"
if [ -n "$E2E_RELEASE_MANIFEST" ]; then
	copy_release_image "$RELEASE_OPERATOR_IMAGE" ptah-operator
else
	push_task_image "$OPERATOR_IMAGE" ptah-operator
fi
CANDIDATE_OPERATOR_IMAGE=$PUSHED_IMAGE_REF
CANDIDATE_OPERATOR_REPOSITORY=${CANDIDATE_OPERATOR_IMAGE%@*}
CANDIDATE_OPERATOR_DIGEST=${CANDIDATE_OPERATOR_IMAGE#*@}
[ "$CANDIDATE_OPERATOR_REPOSITORY" != "$CANDIDATE_OPERATOR_IMAGE" ] ||
	fail "candidate operator image is not repository-and-digest pinned"
printf '%s\n' "$CANDIDATE_OPERATOR_DIGEST" | grep -Eq '^sha256:[0-9a-f]{64}$' ||
	fail "candidate operator image digest is invalid"
push_task_image "$NEXT_OPERATOR_IMAGE" ptah-operator-next
NEXT_CONTROLLER_IMAGE=$PUSHED_IMAGE_REF
NEXT_CONTROLLER_REPOSITORY=${NEXT_CONTROLLER_IMAGE%@*}
NEXT_CONTROLLER_DIGEST=${NEXT_CONTROLLER_IMAGE#*@}
[ "$NEXT_CONTROLLER_REPOSITORY" != "$NEXT_CONTROLLER_IMAGE" ] ||
	fail "synthetic next-release operator image is not repository-and-digest pinned"
printf '%s\n' "$NEXT_CONTROLLER_DIGEST" | grep -Eq '^sha256:[0-9a-f]{64}$' ||
	fail "synthetic next-release operator image digest is invalid"
mirror_task_image "$FIXTURE_BUILD_IMAGE" e2e-fixture
E2E_FIXTURE_IMAGE=$PUSHED_IMAGE_REF
if [ -n "$E2E_RELEASE_MANIFEST" ]; then
	copy_release_image "$RELEASE_EXECUTOR_IMAGE" ptah-executor
	E2E_EXECUTOR_IMAGE=$PUSHED_IMAGE_REF
	copy_release_image "$RELEASE_OPERATOR_IMAGE" ptah-runner
	E2E_RUNNER_IMAGE=$PUSHED_IMAGE_REF
else
	copy_release_image "$E2E_EXECUTOR_IMAGE" ptah-executor
	E2E_EXECUTOR_IMAGE=$PUSHED_IMAGE_REF
	mirror_task_image "$RUNNER_SOURCE_IMAGE" ptah-runner
	E2E_RUNNER_IMAGE=$PUSHED_IMAGE_REF
fi
mirror_task_image "$E2E_POSTGRES_SOURCE_IMAGE" postgresql
E2E_POSTGRES_IMAGE=$PUSHED_IMAGE_REF
# A digest has to be two weeks old before a line pins it, and the catalog's date
# is what that rule reads. The date has to be this image's own for the rule to
# mean anything.
if [ -n "$E2E_POSTGRES_IMAGE_CREATED" ]; then
	postgres_image_created=$(docker --context "$DOCKER_CONTEXT" image inspect \
		--format '{{.Created}}' "$E2E_POSTGRES_SOURCE_IMAGE") ||
		fail "could not read when $E2E_POSTGRES_SOURCE_IMAGE was built"
	image_created_on "$postgres_image_created" "$E2E_POSTGRES_IMAGE_CREATED" ||
		fail "$E2E_POSTGRES_SOURCE_IMAGE was built at $postgres_image_created, and support/databases.json says $E2E_POSTGRES_IMAGE_CREATED"
fi
mirror_task_image "$E2E_MYSQL_SOURCE_IMAGE" mysql
E2E_MYSQL_IMAGE=$PUSHED_IMAGE_REF
# The official image installs the release it declares, MYSQL_VERSION on MySQL and
# MARIADB_VERSION on MariaDB, so a tag whose digest belongs to another line, or
# an image of the other server, fails here instead of reporting this line
# proven. MYSQL_MAJOR names the line only on an LTS image: an innovation image,
# such as 26.10, declares MYSQL_MAJOR=innovation.
mysql_image_environment=$(docker --context "$DOCKER_CONTEXT" image inspect \
	--format '{{range .Config.Env}}{{println .}}{{end}}' "$E2E_MYSQL_SOURCE_IMAGE") ||
	fail "could not read the environment $E2E_MYSQL_SOURCE_IMAGE declares"
mysql_image_version=$(printf '%s\n' "$mysql_image_environment" | sed -n "s/^$mysql_version_variable=//p")
mysql_image_declared=$(mysql_version_line "$mysql_image_version")
[ "$mysql_image_declared" = "$E2E_MYSQL_LINE" ] ||
	fail "$E2E_MYSQL_SOURCE_IMAGE names $E2E_MYSQL_SERVER $E2E_MYSQL_LINE in its tag and declares $mysql_version_variable=$mysql_image_version"
if [ -n "$E2E_MYSQL_IMAGE_CREATED" ]; then
	mysql_image_created=$(docker --context "$DOCKER_CONTEXT" image inspect \
		--format '{{.Created}}' "$E2E_MYSQL_SOURCE_IMAGE") ||
		fail "could not read when $E2E_MYSQL_SOURCE_IMAGE was built"
	image_created_on "$mysql_image_created" "$E2E_MYSQL_IMAGE_CREATED" ||
		fail "$E2E_MYSQL_SOURCE_IMAGE was built at $mysql_image_created, and support/databases.json says $E2E_MYSQL_IMAGE_CREATED"
fi
# Pulled only where the alerting phase runs: every other suite would fetch two
# images from Docker Hub for nothing.
E2E_PROMETHEUS_IMAGE=
E2E_ALERTMANAGER_IMAGE=
if suite_runs_phase alerting || suite_runs_phase alerting-operations || suite_runs_phase alerting-certificates; then
	mirror_task_image "$E2E_PROMETHEUS_SOURCE_IMAGE" prometheus
	E2E_PROMETHEUS_IMAGE=$PUSHED_IMAGE_REF
	mirror_task_image "$E2E_ALERTMANAGER_SOURCE_IMAGE" alertmanager
	E2E_ALERTMANAGER_IMAGE=$PUSHED_IMAGE_REF
fi
# Pulled only where the data plane runs its own acceptance, whose
# SecretProviderClass row is the one reader. Every other run writes an empty
# object, which that row refuses.
SECRET_STORE_FILE=$WORK_DIR/secret-store.json
if [ "$DATAPLANE_MODE" = full ] && suite_runs_phase dataplane; then
	secret_store_architecture=$(kubectl --kubeconfig "$KUBECONFIG_FILE" --request-timeout=15s get nodes \
		-o jsonpath='{range .items[*]}{.status.nodeInfo.architecture}{"\n"}{end}' | LC_ALL=C sort -u)
	case $secret_store_architecture in
	amd64 | arm64) ;;
	*) fail "the kind nodes run '$(printf '%s' "$secret_store_architecture" | tr '\n' ' ')', and the SecretProviderClass row copies one of amd64 and arm64" ;;
	esac
	copy_platform_image "$E2E_SECRETS_STORE_DRIVER_SOURCE_IMAGE" secrets-store-driver "linux/$secret_store_architecture"
	secrets_store_driver_image=$PUSHED_IMAGE_REF
	copy_platform_image "$E2E_CSI_NODE_DRIVER_REGISTRAR_SOURCE_IMAGE" csi-node-driver-registrar "linux/$secret_store_architecture"
	csi_node_driver_registrar_image=$PUSHED_IMAGE_REF
	copy_platform_image "$E2E_CSI_LIVENESS_PROBE_SOURCE_IMAGE" csi-livenessprobe "linux/$secret_store_architecture"
	csi_liveness_probe_image=$PUSHED_IMAGE_REF
	copy_platform_image "$E2E_VAULT_SOURCE_IMAGE" vault "linux/$secret_store_architecture"
	vault_image=$PUSHED_IMAGE_REF
	copy_platform_image "$E2E_VAULT_CSI_PROVIDER_SOURCE_IMAGE" vault-csi-provider "linux/$secret_store_architecture"
	vault_csi_provider_image=$PUSHED_IMAGE_REF
	fetch_pinned_chart "$E2E_SECRETS_STORE_CHART_URL" "$E2E_SECRETS_STORE_CHART_SHA256" \
		"$WORK_DIR/secrets-store-csi-driver.tgz"
	fetch_pinned_chart "$E2E_VAULT_CHART_URL" "$E2E_VAULT_CHART_SHA256" "$WORK_DIR/vault.tgz"
	jq -n \
		--arg driverImage "$secrets_store_driver_image" \
		--arg registrarImage "$csi_node_driver_registrar_image" \
		--arg livenessProbeImage "$csi_liveness_probe_image" \
		--arg vaultImage "$vault_image" \
		--arg providerImage "$vault_csi_provider_image" \
		--arg driverChart "$WORK_DIR/secrets-store-csi-driver.tgz" \
		--arg vaultChart "$WORK_DIR/vault.tgz" \
		'{$driverImage, $registrarImage, $livenessProbeImage, $vaultImage, $providerImage, $driverChart, $vaultChart}' \
		>"$SECRET_STORE_FILE"
else
	printf '{}\n' >"$SECRET_STORE_FILE"
fi

# external-postgresql-container-create-begin
timing_next bootstrap external-postgres
printf 'e2e: starting external PostgreSQL container %s without host ports\n' \
	"$EXTERNAL_PG_CONTAINER"
EXTERNAL_PG_CREATED=1
docker --context "$DOCKER_CONTEXT" create --restart=no \
	--name "$EXTERNAL_PG_CONTAINER" \
	--network kind \
	--env-file "$EXTERNAL_PG_ENV_FILE" \
	--tmpfs "${EXTERNAL_PG_DATA_DIRECTORY}:rw,noexec,nosuid,nodev,size=536870912" \
	--label "operator.ptah.run/e2e-owner=${CLUSTER_NAME}" \
	--label 'operator.ptah.run/e2e-component=external-postgresql' \
	"$E2E_POSTGRES_SOURCE_IMAGE" postgres \
	-c logging_collector=on -c log_destination=jsonlog \
	-c log_directory=/tmp/ptah-sql-audit -c log_filename=statements.log \
	-c log_rotation_age=0 -c log_rotation_size=0 \
	-c log_min_error_statement=error -c log_hostname=off -c log_timezone=UTC >/dev/null
# external-postgresql-container-create-end
EXTERNAL_PG_CONTAINER_ID=$(docker --context "$DOCKER_CONTEXT" container inspect \
	--format '{{.Id}}' "$EXTERNAL_PG_CONTAINER")
printf '%s\n' "$EXTERNAL_PG_CONTAINER_ID" | grep -Eq '^[0-9a-f]{64}$' ||
	fail "external PostgreSQL container does not have an exact Docker ID"
docker --context "$DOCKER_CONTEXT" start "$EXTERNAL_PG_CONTAINER_ID" >/dev/null
EXTERNAL_PG_IP=$(docker --context "$DOCKER_CONTEXT" container inspect \
	--format '{{with index .NetworkSettings.Networks "kind"}}{{.IPAddress}}{{end}}' \
	"$EXTERNAL_PG_CONTAINER_ID")
printf '%s\n' "$EXTERNAL_PG_IP" | grep -Eq '^[0-9]+(\.[0-9]+){3}$' ||
	fail "external PostgreSQL container has no IPv4 address on the kind network"
assert_external_pg_container_contract "$EXTERNAL_PG_CONTAINER_ID" "$EXTERNAL_PG_IP"
external_pg_deadline=$(($(date +%s) + 90))
external_pg_ready=0
while [ "$(date +%s)" -lt "$external_pg_deadline" ]; do
	if docker --context "$DOCKER_CONTEXT" exec "$EXTERNAL_PG_CONTAINER_ID" \
		sh -ec 'PGPASSWORD="$POSTGRES_PASSWORD" pg_isready -q -h 127.0.0.1 -U "$POSTGRES_USER" -d "$POSTGRES_DB"' \
		>/dev/null 2>&1; then
		external_pg_ready=1
		break
	fi
	sleep 2
done
[ "$external_pg_ready" -eq 1 ] || fail "external PostgreSQL container did not become queryable"
external_pg_server_version_num=$(docker --context "$DOCKER_CONTEXT" exec "$EXTERNAL_PG_CONTAINER_ID" \
	sh -ec 'PGPASSWORD="$POSTGRES_PASSWORD" psql -h 127.0.0.1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" -Atqc "SHOW server_version_num"')
external_pg_server_version_num=$(printf '%s' "$external_pg_server_version_num" | tr -d '[:space:]')
printf '%s\n' "$external_pg_server_version_num" | grep -Eq "^${E2E_POSTGRES_MAJOR}[0-9]{4}\$" ||
	fail "external PostgreSQL fixture is not major version $E2E_POSTGRES_MAJOR"
docker --context "$DOCKER_CONTEXT" exec -i "$EXTERNAL_PG_CONTAINER_ID" \
	sh -ec 'PGPASSWORD="$POSTGRES_PASSWORD" exec psql -h 127.0.0.1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" -v ON_ERROR_STOP=1' \
	<"$EXTERNAL_PG_BOOTSTRAP_SQL_FILE" >/dev/null
rm -f "$EXTERNAL_PG_ADMIN_PASSWORD_FILE" "$EXTERNAL_PG_BOOTSTRAP_SQL_FILE" \
	"$EXTERNAL_PG_ENV_FILE"
external_pg_least_privileged=$(external_pg_app_query '
  SELECT NOT rolsuper AND NOT rolcreatedb AND NOT rolcreaterole AND
         NOT rolreplication AND NOT rolbypassrls
  FROM pg_roles WHERE rolname = current_user
')
external_pg_least_privileged=$(printf '%s' "$external_pg_least_privileged" | tr -d '[:space:]')
[ "$external_pg_least_privileged" = t ] ||
	fail "external PostgreSQL fixture login retained administrative attributes"
external_pg_database_owner=$(external_pg_app_query \
	'SELECT pg_get_userbyid(datdba) = current_user FROM pg_database WHERE datname = current_database()')
external_pg_database_owner=$(printf '%s' "$external_pg_database_owner" | tr -d '[:space:]')
[ "$external_pg_database_owner" = t ] ||
	fail "external PostgreSQL fixture login does not own its database"
assert_external_pg_container_contract "$EXTERNAL_PG_CONTAINER_ID" "$EXTERNAL_PG_IP"

# The exempt groups are a JSON array, handed to jq as one so that a value
# that is not an array fails here rather than rendering a policy that names
# nobody or everybody.
render_release_values() {
	values_destination=$1
	values_image_repository=$2
	values_image_tag=$3
	values_image_digest=$4
	values_pull_secret=$5
	values_exempt_groups=$6
	jq -n \
		--arg fullnameOverride "$RUNTIME_FULLNAME" \
		--arg repository "$values_image_repository" \
		--arg tag "$values_image_tag" \
		--arg digest "$values_image_digest" \
		--arg pullSecret "$values_pull_secret" \
		--arg executorImage "$E2E_EXECUTOR_IMAGE" \
		--arg runnerImage "$E2E_RUNNER_IMAGE" \
		--arg ptahVersion "$E2E_PTAH_VERSION" \
		--argjson exemptGroups "$values_exempt_groups" '
      if ($exemptGroups | type) != "array" then error("exempt groups are not a JSON array") else
      {
        fullnameOverride: $fullnameOverride,
        image: {
          repository: $repository,
          tag: $tag,
          digest: $digest,
          pullPolicy: "IfNotPresent"
        },
        imagePullSecrets: [{name: $pullSecret}],
        execution: {
          executorImage: $executorImage,
          runnerImage: $runnerImage,
          ptahVersion: $ptahVersion
        },
        certificateRotation: {
          interval: "168h",
          caSwitchDelay: "60s",
          recreateMissingSecret: true
        },
        applyPolicyGuard: {exemptGroups: $exemptGroups},
        replicaCount: 2,
        podDisruptionBudget: {enabled: false}
      } end
    ' >"$values_destination"
}

# The identity every phase writes as is the cluster administrator kind hands
# out, and most rows create resources with apply: Always. The chart's
# apply-policy guard judges that identity like any other -- on a kubeadm
# cluster it is not in system:masters -- so the release exempts the groups the
# harness carries, read from the API server rather than assumed, and the
# migrations phase impersonates a member of one of them where it proves the
# exemption. system:authenticated is every identity, so it is left out, and a
# harness carrying nothing else has no group a guard could exempt without
# exempting everyone.
APPLY_POLICY_EXEMPT_GROUPS=$(kubectl --kubeconfig "$KUBECONFIG_FILE" auth whoami -o json |
	jq -ce '[.status.userInfo.groups[] | select(. != "system:authenticated")] | select(length > 0)') ||
	fail "the harness identity carries no group the apply-policy guard could exempt"

render_release_values \
	"$CANDIDATE_VALUES_FILE" "$CANDIDATE_OPERATOR_REPOSITORY" "$IMAGE_TAG" \
	"$CANDIDATE_OPERATOR_DIGEST" "$MANAGER_PULL_SECRET" "$APPLY_POLICY_EXEMPT_GROUPS"
render_release_values \
	"$NEXT_VALUES_FILE" "$NEXT_CONTROLLER_REPOSITORY" "$IMAGE_TAG" \
	"$NEXT_CONTROLLER_DIGEST" "$MANAGER_PULL_SECRET" "$APPLY_POLICY_EXEMPT_GROUPS"

# The release namespace and the two the phases work in. They are prerequisites
# rather than acceptance -- nothing is proved by creating a namespace -- and
# every suite needs them, so the bootstrap creates them instead of whichever
# phase happened to run first. The control-plane phase used to create the last
# two, and a suite that did not run it found the data plane failing on a
# namespace that was never there.
kubectl --kubeconfig "$KUBECONFIG_FILE" create namespace "$OPERATOR_NAMESPACE" >/dev/null
kubectl --kubeconfig "$KUBECONFIG_FILE" create namespace "$TEST_NAMESPACE" >/dev/null
kubectl --kubeconfig "$KUBECONFIG_FILE" create namespace "$FOREIGN_NAMESPACE" >/dev/null
jq -n \
	--arg name "$MANAGER_PULL_SECRET" \
	--arg namespace "$OPERATOR_NAMESPACE" \
	--arg registry "$REGISTRY_HOST" \
	--slurpfile credentials "$REGISTRY_CREDENTIALS_FILE" '
  {
    apiVersion: "v1",
    kind: "Secret",
    metadata: {name: $name, namespace: $namespace},
    immutable: true,
    type: "kubernetes.io/dockerconfigjson",
    data: {
      ".dockerconfigjson": ({
        auths: {($registry): {
          username: $credentials[0].username,
          password: $credentials[0].password,
          auth: (($credentials[0].username + ":" + $credentials[0].password) | @base64)
        }}
      } | tojson | @base64)
    }
  }
' | kubectl --kubeconfig "$KUBECONFIG_FILE" create -f - >/dev/null

# The verification policy every phase's resources refer to. It is test data
# rather than acceptance -- the file is committed, and the ConfigMap is
# immutable -- and the control-plane phase used to create it, so a suite that
# did not run that phase watched its resources fail verification against a
# policy that was not there. The name and the key are the ones the phases name.
kubectl --kubeconfig "$KUBECONFIG_FILE" -n "$TEST_NAMESPACE" \
	create configmap e2e-verification-policy \
	--from-file="policy.yaml=$ROOT_DIR/testdata/e2e/verification-policy.yaml" \
	--dry-run=client -o json |
	jq '.immutable = true' |
	kubectl --kubeconfig "$KUBECONFIG_FILE" create -f - >/dev/null

timing_next bootstrap chart-install
printf 'e2e: installing current release %s/%s from chart %s (%s)\n' \
	"$OPERATOR_NAMESPACE" "$HELM_RELEASE" "$chart_asset" "$CHART_PACKAGE_DIGEST"
require_ready_nodes "immediately before current-release Helm install"
if command helm --kubeconfig "$KUBECONFIG_FILE" install "$HELM_RELEASE" \
	"$CHART_PACKAGE" \
	--namespace "$OPERATOR_NAMESPACE" \
	--wait \
	--timeout 5m \
	--values "$CANDIDATE_VALUES_FILE"; then
	:
else
	current_install_status=$?
	if nodes_ready_now; then
		fail "current-release installation failed while Kubernetes nodes were Ready at the immediate post-failure check (Helm exit $current_install_status)"
	fi
	collect_node_readiness_diagnostics "immediately after current-release Helm install failed"
	fail "infrastructure readiness loss: current-release installation failed and node readiness was absent or unqueryable immediately afterward (Helm exit $current_install_status)"
fi

# The Pod-intent webhook fails closed and its match condition runs against
# every Pod in the cluster. A Pod nobody controls has no ownerReferences key,
# and an expression that reads the key without has() errors there, which the
# API server treats as a refusal. Prove the install leaves such a Pod admitted.
timing_next bootstrap admission-proof
printf 'e2e: proving a Pod without Ptah labels or a Ptah Job owner is admitted outside the release namespace\n'
kubectl --kubeconfig "$KUBECONFIG_FILE" --request-timeout=15s -n default \
	run ptah-e2e-foreign-pod-admission --image=registry.k8s.io/pause:3.10 \
	--restart=Never --dry-run=server -o name >/dev/null ||
	fail "a Pod without Ptah labels or a Ptah Job owner was refused after the current-release install"

# The demonstration lab stops here, and keeps what it built.
#
# Everything above is the environment the suite needs and the demonstration
# needs too: an isolated registry with credentials and TLS, an external
# PostgreSQL, the chart installed from a reproducible package with digest-pinned
# images and an explicit Ptah version, and the admission policies proved to
# admit a foreign Pod. A second bootstrap for the demonstration would be a
# second answer to every one of those, and the first one to drift would do so
# silently.
#
# What the mode changes is only what happens next: no phase script runs, the
# cleanup trap is released so the environment survives the exit, and what the
# phases would have received is written to a file the recorder reads.
if [ "$E2E_STOP_AFTER" = bootstrap ]; then
	[ -n "$E2E_ENVIRONMENT_FILE" ] ||
		fail "E2E_STOP_AFTER=bootstrap requires E2E_ENVIRONMENT_FILE to name where to write the environment"
	{
		printf 'E2E_KUBECONFIG=%s\n' "$KUBECONFIG_FILE"
		printf 'E2E_OPERATOR_NAMESPACE=%s\n' "$OPERATOR_NAMESPACE"
		printf 'E2E_TEST_NAMESPACE=%s\n' "$TEST_NAMESPACE"
		printf 'E2E_FOREIGN_NAMESPACE=%s\n' "$FOREIGN_NAMESPACE"
		printf 'E2E_HELM_RELEASE=%s\n' "$HELM_RELEASE"
		printf 'E2E_CONTROLLER_NAME=%s\n' "$RUNTIME_FULLNAME"
		printf 'E2E_CONTROLLER_IMAGE=%s\n' "$CANDIDATE_OPERATOR_IMAGE"
		printf 'E2E_CONTROLLER_REVISION=%s\n' "$CANDIDATE_REVISION"
		printf 'E2E_CONTROLLER_STATE_VERSION=%s\n' "$CONTROLLER_STATE_VERSION"
		printf 'E2E_EXECUTOR_IMAGE=%s\n' "$E2E_EXECUTOR_IMAGE"
		printf 'E2E_RUNNER_IMAGE=%s\n' "$E2E_RUNNER_IMAGE"
		printf 'E2E_POSTGRES_IMAGE=%s\n' "$E2E_POSTGRES_IMAGE"
		printf 'E2E_MYSQL_IMAGE=%s\n' "$E2E_MYSQL_IMAGE"
		printf 'E2E_FIXTURE_IMAGE=%s\n' "$E2E_FIXTURE_IMAGE"
		printf 'E2E_PTAH_VERSION=%s\n' "$E2E_PTAH_VERSION"
		printf 'E2E_PTAH_REVISION=%s\n' "$E2E_PTAH_REVISION"
		printf 'E2E_REGISTRY_HOST=%s\n' "$REGISTRY_HOST"
		printf 'E2E_REGISTRY_SERVICE=%s\n' "$REGISTRY_SERVICE"
		printf 'E2E_REGISTRY_IP=%s\n' "$REGISTRY_IP"
		printf 'E2E_REGISTRY_CONTAINER_ID=%s\n' "$REGISTRY_CONTAINER_ID"
		# What a client outside the cluster needs to publish an artifact the
		# operator will read: the registry's address on the Docker host. The
		# Ptah CLI doing the publishing is the release E2E_PTAH_VERSION names.
		printf 'E2E_REGISTRY_HOST_ADDRESS=%s\n' "$REMOTE_REGISTRY"
		printf 'E2E_REGISTRY_USERNAME=%s\n' "$REGISTRY_USERNAME"
		printf 'E2E_REGISTRY_CREDENTIALS_FILE=%s\n' "$REGISTRY_CREDENTIALS_FILE"
		printf 'E2E_EXTERNAL_POSTGRES_CONTAINER_ID=%s\n' "$EXTERNAL_PG_CONTAINER_ID"
		printf 'E2E_EXTERNAL_POSTGRES_IP=%s\n' "$EXTERNAL_PG_IP"
		printf 'E2E_EXTERNAL_POSTGRES_SERVICE=%s\n' "$EXTERNAL_PG_SERVICE"
		printf 'E2E_EXTERNAL_POSTGRES_CREDENTIALS_FILE=%s\n' "$EXTERNAL_PG_CREDENTIALS_FILE"
		printf 'E2E_KIND_CLUSTER_NAME=%s\n' "$CLUSTER_NAME"
		# What a later teardown has to remove. The bootstrap releases the cleanup
		# trap, so nothing else knows the claim it holds, the images it built or
		# the directory holding the kubeconfig and the credentials.
		printf 'E2E_TASK_CLAIM_VOLUME=%s\n' "$TASK_CLAIM_VOLUME"
		printf 'E2E_WORK_DIR=%s\n' "$WORK_DIR"
		# The SSH tunnel is held by this process and by nothing else: it carries
		# no owner label, so the sweep that removes containers and volumes cannot
		# see it, and the pid dies with the shell that recorded it. A teardown
		# that does not know the pid leaves the forward bound, and the next lab
		# derives the same port from the same run id and fails to bind it.
		#
		# The forward is written beside the pid so the teardown can tell the
		# tunnel from whatever later took its process number.
		printf 'E2E_TUNNEL_PID=%s\n' "$TUNNEL_PID"
		printf 'E2E_TUNNEL_FORWARD=%s\n' "$TUNNEL_FORWARD"
		# Comma-separated, because the caller sources this file: a value with
		# a space in it is a command line, and the second image would be run
		# rather than recorded.
		printf 'E2E_CREATED_IMAGE_REFS=%s\n' "$(printf '%s' "$CREATED_IMAGE_REFS" | tr '\n' ',')"
		printf 'E2E_DOCKER_CONTEXT=%s\n' "$DOCKER_CONTEXT"
		printf 'E2E_DOCKER_CONFIG=%s\n' "$DOCKER_CLI_CONFIG"
		printf 'E2E_DOCKER_ENDPOINT=%s\n' "$DOCKER_ENDPOINT"
		printf 'E2E_KUBERNETES_VERSION=%s\n' "$K8S_VERSION"
		printf 'E2E_CHART_PACKAGE=%s\n' "$CHART_PACKAGE"
		printf 'E2E_CANDIDATE_VALUES_FILE=%s\n' "$CANDIDATE_VALUES_FILE"
	} >"$E2E_ENVIRONMENT_FILE"
	timing_end pass
	write_timing_context
	trap - EXIT HUP INT TERM
	printf 'e2e: bootstrap complete and retained\n'
	printf 'e2e:   cluster      %s (Kubernetes %s)\n' "$CLUSTER_NAME" "$K8S_VERSION"
	printf 'e2e:   kubeconfig   %s\n' "$KUBECONFIG_FILE"
	printf 'e2e:   namespace    %s\n' "$TEST_NAMESPACE"
	printf 'e2e:   environment  %s\n' "$E2E_ENVIRONMENT_FILE"
	printf 'e2e:   remove it    kind delete cluster --name %s --kubeconfig %s\n' "$CLUSTER_NAME" "$KUBECONFIG_FILE"
	exit 0
fi

timing_end pass
write_timing_context

# The lifecycle phases are Go phases: test/e2e/phases declares what each reads,
# and hack/verify-kubernetes-support.go holds these calls to exactly that.
E2E_KUBECONFIG=$KUBECONFIG_FILE \
E2E_DEBUG_LOGS=$E2E_DEBUG_LOGS \
E2E_OPERATOR_NAMESPACE=$OPERATOR_NAMESPACE \
E2E_PROOF_NAMESPACE=$CRD_PROOF_NAMESPACE \
E2E_HELM_RELEASE=$HELM_RELEASE \
E2E_CHART_PACKAGE=$CHART_PACKAGE \
E2E_CANDIDATE_VALUES_FILE=$CANDIDATE_VALUES_FILE \
E2E_CONTROLLER_IMAGE=$CANDIDATE_OPERATOR_IMAGE \
E2E_KUBERNETES_VERSION=$K8S_VERSION \
	run_recorded_phase upgrade run_go_phase upgrade

E2E_KUBECONFIG=$KUBECONFIG_FILE \
E2E_OPERATOR_NAMESPACE=$OPERATOR_NAMESPACE \
E2E_HA_TEST_NAMESPACE=$HA_TEST_NAMESPACE \
E2E_FOREIGN_NAMESPACE=$FOREIGN_NAMESPACE \
E2E_PROOF_NAMESPACE=$CRD_PROOF_NAMESPACE \
E2E_HELM_RELEASE=$HELM_RELEASE \
E2E_REGISTRY_CREDENTIALS_FILE=$REGISTRY_CREDENTIALS_FILE \
	run_recorded_phase ha run_go_phase ha

E2E_KUBECONFIG=$KUBECONFIG_FILE \
E2E_OPERATOR_NAMESPACE=$OPERATOR_NAMESPACE \
E2E_TEST_NAMESPACE=$TEST_NAMESPACE \
E2E_FOREIGN_NAMESPACE=$FOREIGN_NAMESPACE \
E2E_HELM_RELEASE=$HELM_RELEASE \
E2E_EXECUTOR_IMAGE=$E2E_EXECUTOR_IMAGE \
E2E_RUNNER_IMAGE=$E2E_RUNNER_IMAGE \
E2E_PTAH_VERSION=$E2E_PTAH_VERSION \
E2E_CONTROLLER_IMAGE=$CANDIDATE_OPERATOR_IMAGE \
E2E_CONTROLLER_REVISION=$CANDIDATE_REVISION \
E2E_CONTROLLER_STATE_VERSION=$CONTROLLER_STATE_VERSION \
	run_recorded_phase assert run_go_phase assert

# The certificate rotation is a Go phase: test/e2e/phases declares what it
# reads, and hack/verify-kubernetes-support.go holds this call to exactly that.
E2E_KUBECONFIG=$KUBECONFIG_FILE \
E2E_OPERATOR_NAMESPACE=$OPERATOR_NAMESPACE \
E2E_TEST_NAMESPACE=$TEST_NAMESPACE \
E2E_HELM_RELEASE=$HELM_RELEASE \
E2E_CHART_PACKAGE=$CHART_PACKAGE \
	run_recorded_phase cert-rotation run_go_phase cert-rotation

# The engine lifecycles also prepare the namespace for the independent suites.
E2E_KUBECONFIG=$KUBECONFIG_FILE \
E2E_OPERATOR_NAMESPACE=$OPERATOR_NAMESPACE \
E2E_TEST_NAMESPACE=$TEST_NAMESPACE \
E2E_HELM_RELEASE=$HELM_RELEASE \
E2E_CHART_PACKAGE=$CHART_PACKAGE \
E2E_PTAH_VERSION=$E2E_PTAH_VERSION \
E2E_EXECUTOR_IMAGE=$E2E_EXECUTOR_IMAGE \
E2E_RUNNER_IMAGE=$E2E_RUNNER_IMAGE \
E2E_FIXTURE_IMAGE=$E2E_FIXTURE_IMAGE \
E2E_CONTROLLER_IMAGE=$CANDIDATE_OPERATOR_IMAGE \
E2E_CONTROLLER_REVISION=$CANDIDATE_REVISION \
E2E_CONTROLLER_STATE_VERSION=$CONTROLLER_STATE_VERSION \
E2E_POSTGRES_IMAGE=$E2E_POSTGRES_IMAGE \
E2E_MYSQL_IMAGE=$E2E_MYSQL_IMAGE \
E2E_MYSQL_SERVER=$E2E_MYSQL_SERVER \
E2E_REGISTRY_IP=$REGISTRY_IP \
E2E_REGISTRY_SERVICE=$REGISTRY_SERVICE \
E2E_REGISTRY_PORT=$E2E_REGISTRY_PORT \
E2E_REGISTRY_HOST_ADDRESS=$REMOTE_REGISTRY \
E2E_REGISTRY_CREDENTIALS_FILE=$REGISTRY_CREDENTIALS_FILE \
E2E_DOCKER_CONTEXT=$DOCKER_CONTEXT \
E2E_REGISTRY_CONTAINER_ID=$REGISTRY_CONTAINER_ID \
E2E_EXTERNAL_POSTGRES_CONTAINER_ID=$EXTERNAL_PG_CONTAINER_ID \
E2E_EXTERNAL_POSTGRES_IP=$EXTERNAL_PG_IP \
E2E_EXTERNAL_POSTGRES_SERVICE=$EXTERNAL_PG_SERVICE \
E2E_EXTERNAL_POSTGRES_IMAGE=$E2E_POSTGRES_SOURCE_IMAGE \
E2E_EXTERNAL_POSTGRES_OWNER=$CLUSTER_NAME \
E2E_EXTERNAL_POSTGRES_CREDENTIALS_FILE=$EXTERNAL_PG_CREDENTIALS_FILE \
E2E_TLS_PROXY_SERVICE=$TLS_PROXY_SERVICE \
E2E_TLS_PROXY_CA_FILE=$TLS_PROXY_CA_FILE \
E2E_TLS_PROXY_CERT_FILE=$TLS_PROXY_CERT_FILE \
E2E_TLS_PROXY_KEY_FILE=$TLS_PROXY_CERT_KEY_FILE \
E2E_SECRET_STORE_FILE=$SECRET_STORE_FILE \
E2E_DATAPLANE_MODE=$DATAPLANE_MODE \
	run_recorded_phase dataplane run_go_phase dataplane

# Fault scenarios share their own watches and barriers, after namespace preparation.
E2E_KUBECONFIG=$KUBECONFIG_FILE \
E2E_OPERATOR_NAMESPACE=$OPERATOR_NAMESPACE \
E2E_TEST_NAMESPACE=$TEST_NAMESPACE \
E2E_HELM_RELEASE=$HELM_RELEASE \
E2E_CHART_PACKAGE=$CHART_PACKAGE \
E2E_PTAH_VERSION=$E2E_PTAH_VERSION \
E2E_EXECUTOR_IMAGE=$E2E_EXECUTOR_IMAGE \
E2E_RUNNER_IMAGE=$E2E_RUNNER_IMAGE \
E2E_FIXTURE_IMAGE=$E2E_FIXTURE_IMAGE \
E2E_CONTROLLER_IMAGE=$CANDIDATE_OPERATOR_IMAGE \
E2E_CONTROLLER_REVISION=$CANDIDATE_REVISION \
E2E_CONTROLLER_STATE_VERSION=$CONTROLLER_STATE_VERSION \
E2E_POSTGRES_IMAGE=$E2E_POSTGRES_IMAGE \
E2E_MYSQL_IMAGE=$E2E_MYSQL_IMAGE \
E2E_MYSQL_SERVER=$E2E_MYSQL_SERVER \
E2E_REGISTRY_IP=$REGISTRY_IP \
E2E_REGISTRY_SERVICE=$REGISTRY_SERVICE \
E2E_REGISTRY_PORT=$E2E_REGISTRY_PORT \
E2E_REGISTRY_HOST_ADDRESS=$REMOTE_REGISTRY \
E2E_REGISTRY_CREDENTIALS_FILE=$REGISTRY_CREDENTIALS_FILE \
E2E_DOCKER_CONTEXT=$DOCKER_CONTEXT \
E2E_REGISTRY_CONTAINER_ID=$REGISTRY_CONTAINER_ID \
E2E_EXTERNAL_POSTGRES_CONTAINER_ID=$EXTERNAL_PG_CONTAINER_ID \
E2E_EXTERNAL_POSTGRES_IP=$EXTERNAL_PG_IP \
E2E_EXTERNAL_POSTGRES_SERVICE=$EXTERNAL_PG_SERVICE \
E2E_EXTERNAL_POSTGRES_IMAGE=$E2E_POSTGRES_SOURCE_IMAGE \
E2E_EXTERNAL_POSTGRES_OWNER=$CLUSTER_NAME \
E2E_EXTERNAL_POSTGRES_CREDENTIALS_FILE=$EXTERNAL_PG_CREDENTIALS_FILE \
E2E_TLS_PROXY_SERVICE=$TLS_PROXY_SERVICE \
E2E_TLS_PROXY_CA_FILE=$TLS_PROXY_CA_FILE \
E2E_TLS_PROXY_CERT_FILE=$TLS_PROXY_CERT_FILE \
E2E_TLS_PROXY_KEY_FILE=$TLS_PROXY_CERT_KEY_FILE \
E2E_SECRET_STORE_FILE=$SECRET_STORE_FILE \
E2E_DATAPLANE_MODE=full \
	run_recorded_phase schema-faults run_go_phase schema-faults

# Independent authority changes use their own audit fixtures.
E2E_KUBECONFIG=$KUBECONFIG_FILE \
E2E_OPERATOR_NAMESPACE=$OPERATOR_NAMESPACE \
E2E_TEST_NAMESPACE=$TEST_NAMESPACE \
E2E_HELM_RELEASE=$HELM_RELEASE \
E2E_CHART_PACKAGE=$CHART_PACKAGE \
E2E_PTAH_VERSION=$E2E_PTAH_VERSION \
E2E_EXECUTOR_IMAGE=$E2E_EXECUTOR_IMAGE \
E2E_RUNNER_IMAGE=$E2E_RUNNER_IMAGE \
E2E_FIXTURE_IMAGE=$E2E_FIXTURE_IMAGE \
E2E_CONTROLLER_IMAGE=$CANDIDATE_OPERATOR_IMAGE \
E2E_CONTROLLER_REVISION=$CANDIDATE_REVISION \
E2E_CONTROLLER_STATE_VERSION=$CONTROLLER_STATE_VERSION \
E2E_POSTGRES_IMAGE=$E2E_POSTGRES_IMAGE \
E2E_MYSQL_IMAGE=$E2E_MYSQL_IMAGE \
E2E_MYSQL_SERVER=$E2E_MYSQL_SERVER \
E2E_REGISTRY_IP=$REGISTRY_IP \
E2E_REGISTRY_SERVICE=$REGISTRY_SERVICE \
E2E_REGISTRY_PORT=$E2E_REGISTRY_PORT \
E2E_REGISTRY_HOST_ADDRESS=$REMOTE_REGISTRY \
E2E_REGISTRY_CREDENTIALS_FILE=$REGISTRY_CREDENTIALS_FILE \
E2E_DOCKER_CONTEXT=$DOCKER_CONTEXT \
E2E_REGISTRY_CONTAINER_ID=$REGISTRY_CONTAINER_ID \
E2E_EXTERNAL_POSTGRES_CONTAINER_ID=$EXTERNAL_PG_CONTAINER_ID \
E2E_EXTERNAL_POSTGRES_IP=$EXTERNAL_PG_IP \
E2E_EXTERNAL_POSTGRES_SERVICE=$EXTERNAL_PG_SERVICE \
E2E_EXTERNAL_POSTGRES_IMAGE=$E2E_POSTGRES_SOURCE_IMAGE \
E2E_EXTERNAL_POSTGRES_OWNER=$CLUSTER_NAME \
E2E_EXTERNAL_POSTGRES_CREDENTIALS_FILE=$EXTERNAL_PG_CREDENTIALS_FILE \
E2E_TLS_PROXY_SERVICE=$TLS_PROXY_SERVICE \
E2E_TLS_PROXY_CA_FILE=$TLS_PROXY_CA_FILE \
E2E_TLS_PROXY_CERT_FILE=$TLS_PROXY_CERT_FILE \
E2E_TLS_PROXY_KEY_FILE=$TLS_PROXY_CERT_KEY_FILE \
E2E_SECRET_STORE_FILE=$SECRET_STORE_FILE \
E2E_DATAPLANE_MODE=full \
	run_recorded_phase schema-approvals run_go_phase schema-approvals

# Executor and runtime changes roll the manager, so they build and audit
# their own fixtures and watches rather than sharing the authority rows'.
E2E_KUBECONFIG=$KUBECONFIG_FILE \
E2E_OPERATOR_NAMESPACE=$OPERATOR_NAMESPACE \
E2E_TEST_NAMESPACE=$TEST_NAMESPACE \
E2E_HELM_RELEASE=$HELM_RELEASE \
E2E_CHART_PACKAGE=$CHART_PACKAGE \
E2E_PTAH_VERSION=$E2E_PTAH_VERSION \
E2E_EXECUTOR_IMAGE=$E2E_EXECUTOR_IMAGE \
E2E_RUNNER_IMAGE=$E2E_RUNNER_IMAGE \
E2E_FIXTURE_IMAGE=$E2E_FIXTURE_IMAGE \
E2E_CONTROLLER_IMAGE=$CANDIDATE_OPERATOR_IMAGE \
E2E_CONTROLLER_REVISION=$CANDIDATE_REVISION \
E2E_CONTROLLER_STATE_VERSION=$CONTROLLER_STATE_VERSION \
E2E_POSTGRES_IMAGE=$E2E_POSTGRES_IMAGE \
E2E_MYSQL_IMAGE=$E2E_MYSQL_IMAGE \
E2E_MYSQL_SERVER=$E2E_MYSQL_SERVER \
E2E_REGISTRY_IP=$REGISTRY_IP \
E2E_REGISTRY_SERVICE=$REGISTRY_SERVICE \
E2E_REGISTRY_PORT=$E2E_REGISTRY_PORT \
E2E_REGISTRY_HOST_ADDRESS=$REMOTE_REGISTRY \
E2E_REGISTRY_CREDENTIALS_FILE=$REGISTRY_CREDENTIALS_FILE \
E2E_DOCKER_CONTEXT=$DOCKER_CONTEXT \
E2E_REGISTRY_CONTAINER_ID=$REGISTRY_CONTAINER_ID \
E2E_EXTERNAL_POSTGRES_CONTAINER_ID=$EXTERNAL_PG_CONTAINER_ID \
E2E_EXTERNAL_POSTGRES_IP=$EXTERNAL_PG_IP \
E2E_EXTERNAL_POSTGRES_SERVICE=$EXTERNAL_PG_SERVICE \
E2E_EXTERNAL_POSTGRES_IMAGE=$E2E_POSTGRES_SOURCE_IMAGE \
E2E_EXTERNAL_POSTGRES_OWNER=$CLUSTER_NAME \
E2E_EXTERNAL_POSTGRES_CREDENTIALS_FILE=$EXTERNAL_PG_CREDENTIALS_FILE \
E2E_TLS_PROXY_SERVICE=$TLS_PROXY_SERVICE \
E2E_TLS_PROXY_CA_FILE=$TLS_PROXY_CA_FILE \
E2E_TLS_PROXY_CERT_FILE=$TLS_PROXY_CERT_FILE \
E2E_TLS_PROXY_KEY_FILE=$TLS_PROXY_CERT_KEY_FILE \
E2E_SECRET_STORE_FILE=$SECRET_STORE_FILE \
E2E_DATAPLANE_MODE=full \
	run_recorded_phase schema-runtime run_go_phase schema-runtime

# The migration path runs after the data plane and inside its namespace, on a
# database of its own. The PostgreSQL, the registry credentials, and the
# admission fixtures the earlier phase stood up are what a migration needs too,
# and standing them up a second time would be a second answer to every one of
# them.
#
# One engine per phase, because the two together were the longest stage of the
# matrix by a wide margin. A suite runs one engine's phases against a cluster of
# its own, so the two halves run at once and neither waits for the other's
# databases.
#
# Both are Go phases: test/e2e/phases declares what each reads, and
# hack/verify-kubernetes-support.go holds these calls to exactly that, the
# engine included: each phase runs the engine its name ends in. The Docker
# context and the cluster name reach the isolation worker's node container,
# which is where the phase cuts that node off from the API server.
E2E_FIXTURE_IMAGE=$E2E_FIXTURE_IMAGE \
E2E_KUBECONFIG=$KUBECONFIG_FILE \
E2E_TEST_NAMESPACE=$TEST_NAMESPACE \
E2E_EXECUTOR_IMAGE=$E2E_EXECUTOR_IMAGE \
E2E_PTAH_VERSION=$E2E_PTAH_VERSION \
E2E_RUNNER_IMAGE=$E2E_RUNNER_IMAGE \
E2E_CONTROLLER_IMAGE=$CANDIDATE_OPERATOR_IMAGE \
E2E_CONTROLLER_REVISION=$CANDIDATE_REVISION \
E2E_CONTROLLER_STATE_VERSION=$CONTROLLER_STATE_VERSION \
E2E_REGISTRY_SERVICE=$REGISTRY_SERVICE \
E2E_REGISTRY_HOST_ADDRESS=$REMOTE_REGISTRY \
E2E_REGISTRY_CREDENTIALS_FILE=$REGISTRY_CREDENTIALS_FILE \
E2E_DOCKER_CONTEXT=$DOCKER_CONTEXT \
E2E_KIND_CLUSTER_NAME=$CLUSTER_NAME \
E2E_ENGINE=postgresql \
	run_recorded_phase migrations-postgresql run_go_phase migrations-postgresql

# The fault rows own their migrations and databases, and publish the
# artifacts they read, so they run as a phase of their own and the two
# halves of an engine's migration rows fit one job each.
E2E_FIXTURE_IMAGE=$E2E_FIXTURE_IMAGE \
E2E_KUBECONFIG=$KUBECONFIG_FILE \
E2E_TEST_NAMESPACE=$TEST_NAMESPACE \
E2E_EXECUTOR_IMAGE=$E2E_EXECUTOR_IMAGE \
E2E_PTAH_VERSION=$E2E_PTAH_VERSION \
E2E_RUNNER_IMAGE=$E2E_RUNNER_IMAGE \
E2E_CONTROLLER_IMAGE=$CANDIDATE_OPERATOR_IMAGE \
E2E_CONTROLLER_REVISION=$CANDIDATE_REVISION \
E2E_CONTROLLER_STATE_VERSION=$CONTROLLER_STATE_VERSION \
E2E_REGISTRY_SERVICE=$REGISTRY_SERVICE \
E2E_REGISTRY_HOST_ADDRESS=$REMOTE_REGISTRY \
E2E_REGISTRY_CREDENTIALS_FILE=$REGISTRY_CREDENTIALS_FILE \
E2E_DOCKER_CONTEXT=$DOCKER_CONTEXT \
E2E_KIND_CLUSTER_NAME=$CLUSTER_NAME \
E2E_ENGINE=postgresql \
	run_recorded_phase migration-faults-postgresql run_go_phase migration-faults-postgresql

E2E_FIXTURE_IMAGE=$E2E_FIXTURE_IMAGE \
E2E_KUBECONFIG=$KUBECONFIG_FILE \
E2E_TEST_NAMESPACE=$TEST_NAMESPACE \
E2E_EXECUTOR_IMAGE=$E2E_EXECUTOR_IMAGE \
E2E_PTAH_VERSION=$E2E_PTAH_VERSION \
E2E_RUNNER_IMAGE=$E2E_RUNNER_IMAGE \
E2E_CONTROLLER_IMAGE=$CANDIDATE_OPERATOR_IMAGE \
E2E_CONTROLLER_REVISION=$CANDIDATE_REVISION \
E2E_CONTROLLER_STATE_VERSION=$CONTROLLER_STATE_VERSION \
E2E_REGISTRY_SERVICE=$REGISTRY_SERVICE \
E2E_REGISTRY_HOST_ADDRESS=$REMOTE_REGISTRY \
E2E_REGISTRY_CREDENTIALS_FILE=$REGISTRY_CREDENTIALS_FILE \
E2E_DOCKER_CONTEXT=$DOCKER_CONTEXT \
E2E_KIND_CLUSTER_NAME=$CLUSTER_NAME \
E2E_ENGINE=mysql \
	run_recorded_phase migrations-mysql run_go_phase migrations-mysql

E2E_FIXTURE_IMAGE=$E2E_FIXTURE_IMAGE \
E2E_KUBECONFIG=$KUBECONFIG_FILE \
E2E_TEST_NAMESPACE=$TEST_NAMESPACE \
E2E_EXECUTOR_IMAGE=$E2E_EXECUTOR_IMAGE \
E2E_PTAH_VERSION=$E2E_PTAH_VERSION \
E2E_RUNNER_IMAGE=$E2E_RUNNER_IMAGE \
E2E_CONTROLLER_IMAGE=$CANDIDATE_OPERATOR_IMAGE \
E2E_CONTROLLER_REVISION=$CANDIDATE_REVISION \
E2E_CONTROLLER_STATE_VERSION=$CONTROLLER_STATE_VERSION \
E2E_REGISTRY_SERVICE=$REGISTRY_SERVICE \
E2E_REGISTRY_HOST_ADDRESS=$REMOTE_REGISTRY \
E2E_REGISTRY_CREDENTIALS_FILE=$REGISTRY_CREDENTIALS_FILE \
E2E_DOCKER_CONTEXT=$DOCKER_CONTEXT \
E2E_KIND_CLUSTER_NAME=$CLUSTER_NAME \
E2E_ENGINE=mysql \
	run_recorded_phase migration-faults-mysql run_go_phase migration-faults-mysql

# Runtime identity cases have independent native producers and no lifecycle prerequisite.
E2E_FIXTURE_IMAGE=$E2E_FIXTURE_IMAGE \
E2E_KUBECONFIG=$KUBECONFIG_FILE \
E2E_TEST_NAMESPACE=$TEST_NAMESPACE \
E2E_EXECUTOR_IMAGE=$E2E_EXECUTOR_IMAGE \
E2E_PTAH_VERSION=$E2E_PTAH_VERSION \
E2E_RUNNER_IMAGE=$E2E_RUNNER_IMAGE \
E2E_CONTROLLER_IMAGE=$CANDIDATE_OPERATOR_IMAGE \
E2E_CONTROLLER_REVISION=$CANDIDATE_REVISION \
E2E_CONTROLLER_STATE_VERSION=$CONTROLLER_STATE_VERSION \
E2E_REGISTRY_SERVICE=$REGISTRY_SERVICE \
E2E_REGISTRY_HOST_ADDRESS=$REMOTE_REGISTRY \
E2E_REGISTRY_CREDENTIALS_FILE=$REGISTRY_CREDENTIALS_FILE \
E2E_DOCKER_CONTEXT=$DOCKER_CONTEXT \
E2E_KIND_CLUSTER_NAME=$CLUSTER_NAME \
E2E_ENGINE=postgresql \
	run_recorded_phase migration-runtime-postgresql run_go_phase migration-runtime-postgresql

E2E_FIXTURE_IMAGE=$E2E_FIXTURE_IMAGE \
E2E_KUBECONFIG=$KUBECONFIG_FILE \
E2E_TEST_NAMESPACE=$TEST_NAMESPACE \
E2E_EXECUTOR_IMAGE=$E2E_EXECUTOR_IMAGE \
E2E_PTAH_VERSION=$E2E_PTAH_VERSION \
E2E_RUNNER_IMAGE=$E2E_RUNNER_IMAGE \
E2E_CONTROLLER_IMAGE=$CANDIDATE_OPERATOR_IMAGE \
E2E_CONTROLLER_REVISION=$CANDIDATE_REVISION \
E2E_CONTROLLER_STATE_VERSION=$CONTROLLER_STATE_VERSION \
E2E_REGISTRY_SERVICE=$REGISTRY_SERVICE \
E2E_REGISTRY_HOST_ADDRESS=$REMOTE_REGISTRY \
E2E_REGISTRY_CREDENTIALS_FILE=$REGISTRY_CREDENTIALS_FILE \
E2E_DOCKER_CONTEXT=$DOCKER_CONTEXT \
E2E_KIND_CLUSTER_NAME=$CLUSTER_NAME \
E2E_ENGINE=mysql \
	run_recorded_phase migration-runtime-mysql run_go_phase migration-runtime-mysql

# The smoke of an added release line: the schema rows of the data plane and the
# opening of the migration lifecycle, on the server the line's image runs. Only
# the Added database lines workflow selects one, one per line, and make e2e with
# no suite named runs neither. Each reads the inputs of both phases it borrows
# from, and runs the engine its name ends in.
E2E_KUBECONFIG=$KUBECONFIG_FILE \
E2E_OPERATOR_NAMESPACE=$OPERATOR_NAMESPACE \
E2E_TEST_NAMESPACE=$TEST_NAMESPACE \
E2E_HELM_RELEASE=$HELM_RELEASE \
E2E_CHART_PACKAGE=$CHART_PACKAGE \
E2E_PTAH_VERSION=$E2E_PTAH_VERSION \
E2E_EXECUTOR_IMAGE=$E2E_EXECUTOR_IMAGE \
E2E_RUNNER_IMAGE=$E2E_RUNNER_IMAGE \
E2E_FIXTURE_IMAGE=$E2E_FIXTURE_IMAGE \
E2E_CONTROLLER_IMAGE=$CANDIDATE_OPERATOR_IMAGE \
E2E_CONTROLLER_REVISION=$CANDIDATE_REVISION \
E2E_CONTROLLER_STATE_VERSION=$CONTROLLER_STATE_VERSION \
E2E_POSTGRES_IMAGE=$E2E_POSTGRES_IMAGE \
E2E_MYSQL_IMAGE=$E2E_MYSQL_IMAGE \
E2E_MYSQL_SERVER=$E2E_MYSQL_SERVER \
E2E_REGISTRY_IP=$REGISTRY_IP \
E2E_REGISTRY_SERVICE=$REGISTRY_SERVICE \
E2E_REGISTRY_PORT=$E2E_REGISTRY_PORT \
E2E_REGISTRY_HOST_ADDRESS=$REMOTE_REGISTRY \
E2E_REGISTRY_CREDENTIALS_FILE=$REGISTRY_CREDENTIALS_FILE \
E2E_DOCKER_CONTEXT=$DOCKER_CONTEXT \
E2E_REGISTRY_CONTAINER_ID=$REGISTRY_CONTAINER_ID \
E2E_EXTERNAL_POSTGRES_CONTAINER_ID=$EXTERNAL_PG_CONTAINER_ID \
E2E_EXTERNAL_POSTGRES_IP=$EXTERNAL_PG_IP \
E2E_EXTERNAL_POSTGRES_SERVICE=$EXTERNAL_PG_SERVICE \
E2E_EXTERNAL_POSTGRES_IMAGE=$E2E_POSTGRES_SOURCE_IMAGE \
E2E_EXTERNAL_POSTGRES_OWNER=$CLUSTER_NAME \
E2E_EXTERNAL_POSTGRES_CREDENTIALS_FILE=$EXTERNAL_PG_CREDENTIALS_FILE \
E2E_TLS_PROXY_SERVICE=$TLS_PROXY_SERVICE \
E2E_TLS_PROXY_CA_FILE=$TLS_PROXY_CA_FILE \
E2E_TLS_PROXY_CERT_FILE=$TLS_PROXY_CERT_FILE \
E2E_TLS_PROXY_KEY_FILE=$TLS_PROXY_CERT_KEY_FILE \
E2E_SECRET_STORE_FILE=$SECRET_STORE_FILE \
E2E_DATAPLANE_MODE=full \
E2E_KIND_CLUSTER_NAME=$CLUSTER_NAME \
E2E_ENGINE=postgresql \
	run_recorded_phase line-smoke-postgresql run_go_phase line-smoke-postgresql

E2E_KUBECONFIG=$KUBECONFIG_FILE \
E2E_OPERATOR_NAMESPACE=$OPERATOR_NAMESPACE \
E2E_TEST_NAMESPACE=$TEST_NAMESPACE \
E2E_HELM_RELEASE=$HELM_RELEASE \
E2E_CHART_PACKAGE=$CHART_PACKAGE \
E2E_PTAH_VERSION=$E2E_PTAH_VERSION \
E2E_EXECUTOR_IMAGE=$E2E_EXECUTOR_IMAGE \
E2E_RUNNER_IMAGE=$E2E_RUNNER_IMAGE \
E2E_FIXTURE_IMAGE=$E2E_FIXTURE_IMAGE \
E2E_CONTROLLER_IMAGE=$CANDIDATE_OPERATOR_IMAGE \
E2E_CONTROLLER_REVISION=$CANDIDATE_REVISION \
E2E_CONTROLLER_STATE_VERSION=$CONTROLLER_STATE_VERSION \
E2E_POSTGRES_IMAGE=$E2E_POSTGRES_IMAGE \
E2E_MYSQL_IMAGE=$E2E_MYSQL_IMAGE \
E2E_MYSQL_SERVER=$E2E_MYSQL_SERVER \
E2E_REGISTRY_IP=$REGISTRY_IP \
E2E_REGISTRY_SERVICE=$REGISTRY_SERVICE \
E2E_REGISTRY_PORT=$E2E_REGISTRY_PORT \
E2E_REGISTRY_HOST_ADDRESS=$REMOTE_REGISTRY \
E2E_REGISTRY_CREDENTIALS_FILE=$REGISTRY_CREDENTIALS_FILE \
E2E_DOCKER_CONTEXT=$DOCKER_CONTEXT \
E2E_REGISTRY_CONTAINER_ID=$REGISTRY_CONTAINER_ID \
E2E_EXTERNAL_POSTGRES_CONTAINER_ID=$EXTERNAL_PG_CONTAINER_ID \
E2E_EXTERNAL_POSTGRES_IP=$EXTERNAL_PG_IP \
E2E_EXTERNAL_POSTGRES_SERVICE=$EXTERNAL_PG_SERVICE \
E2E_EXTERNAL_POSTGRES_IMAGE=$E2E_POSTGRES_SOURCE_IMAGE \
E2E_EXTERNAL_POSTGRES_OWNER=$CLUSTER_NAME \
E2E_EXTERNAL_POSTGRES_CREDENTIALS_FILE=$EXTERNAL_PG_CREDENTIALS_FILE \
E2E_TLS_PROXY_SERVICE=$TLS_PROXY_SERVICE \
E2E_TLS_PROXY_CA_FILE=$TLS_PROXY_CA_FILE \
E2E_TLS_PROXY_CERT_FILE=$TLS_PROXY_CERT_FILE \
E2E_TLS_PROXY_KEY_FILE=$TLS_PROXY_CERT_KEY_FILE \
E2E_SECRET_STORE_FILE=$SECRET_STORE_FILE \
E2E_DATAPLANE_MODE=full \
E2E_KIND_CLUSTER_NAME=$CLUSTER_NAME \
E2E_ENGINE=mysql \
	run_recorded_phase line-smoke-mysql run_go_phase line-smoke-mysql

# Reference data uses the prepared namespace and a database of its own, because "works on first creation of a database, when
# the target tables do not exist yet" is a scope line that needs tables which
# really do not exist. Both are Go phases, and each runs the engine its name
# ends in.
E2E_KUBECONFIG=$KUBECONFIG_FILE \
E2E_TEST_NAMESPACE=$TEST_NAMESPACE \
E2E_OPERATOR_NAMESPACE=$OPERATOR_NAMESPACE \
E2E_EXECUTOR_IMAGE=$E2E_EXECUTOR_IMAGE \
E2E_RUNNER_IMAGE=$E2E_RUNNER_IMAGE \
E2E_REGISTRY_SERVICE=$REGISTRY_SERVICE \
E2E_ENGINE=postgresql \
	run_recorded_phase reference-data-postgresql run_go_phase reference-data-postgresql

E2E_KUBECONFIG=$KUBECONFIG_FILE \
E2E_TEST_NAMESPACE=$TEST_NAMESPACE \
E2E_OPERATOR_NAMESPACE=$OPERATOR_NAMESPACE \
E2E_EXECUTOR_IMAGE=$E2E_EXECUTOR_IMAGE \
E2E_RUNNER_IMAGE=$E2E_RUNNER_IMAGE \
E2E_REGISTRY_SERVICE=$REGISTRY_SERVICE \
E2E_ENGINE=mysql \
	run_recorded_phase reference-data-mysql run_go_phase reference-data-mysql

# A schema and a migration sequence whose source is a ConfigMap. They run on
# the prepared PostgreSQL server and name no registry. The phase reads the
# manager's logs in the release namespace for the journal lines.
E2E_KUBECONFIG=$KUBECONFIG_FILE \
E2E_TEST_NAMESPACE=$TEST_NAMESPACE \
E2E_OPERATOR_NAMESPACE=$OPERATOR_NAMESPACE \
	run_recorded_phase configmap-sources run_go_phase configmap-sources

# A schema and a migration sequence whose source is Git, served from the
# fixture image inside the test namespace, on the prepared PostgreSQL server.
E2E_KUBECONFIG=$KUBECONFIG_FILE \
E2E_TEST_NAMESPACE=$TEST_NAMESPACE \
E2E_FIXTURE_IMAGE=$E2E_FIXTURE_IMAGE \
	run_recorded_phase git-sources run_go_phase git-sources

# A schema and a migration sequence whose source is an HTTPS download pinned
# by digest, served from the fixture image inside the test namespace, on the
# prepared PostgreSQL server. No registry is named.
E2E_KUBECONFIG=$KUBECONFIG_FILE \
E2E_TEST_NAMESPACE=$TEST_NAMESPACE \
E2E_FIXTURE_IMAGE=$E2E_FIXTURE_IMAGE \
	run_recorded_phase https-sources run_go_phase https-sources

# A schema and a migration sequence whose source is an object in an S3 bucket,
# pinned by digest and served by MinIO from the fixture image inside the test
# namespace, on the prepared PostgreSQL server. No registry is named.
E2E_KUBECONFIG=$KUBECONFIG_FILE \
E2E_TEST_NAMESPACE=$TEST_NAMESPACE \
E2E_FIXTURE_IMAGE=$E2E_FIXTURE_IMAGE \
	run_recorded_phase s3-sources run_go_phase s3-sources

# Alerting creates its own native producers from the prepared databases and
# registry. Operation incidents have their own suite; infrastructure faults run
# in lifecycle before uninstall. All alert phases run sequentially when no suite is selected.
E2E_KUBECONFIG=$KUBECONFIG_FILE \
E2E_OPERATOR_NAMESPACE=$OPERATOR_NAMESPACE \
E2E_TEST_NAMESPACE=$TEST_NAMESPACE \
E2E_EXECUTOR_IMAGE=$E2E_EXECUTOR_IMAGE \
E2E_REGISTRY_SERVICE=$REGISTRY_SERVICE \
E2E_HELM_RELEASE=$HELM_RELEASE \
E2E_CHART_PACKAGE=$CHART_PACKAGE \
E2E_NEXT_CHART_PACKAGE=$NEXT_CHART_PACKAGE \
E2E_NEXT_VALUES_FILE=$NEXT_VALUES_FILE \
E2E_FIXTURE_IMAGE=$E2E_FIXTURE_IMAGE \
E2E_PROMETHEUS_IMAGE=$E2E_PROMETHEUS_IMAGE \
E2E_ALERTMANAGER_IMAGE=$E2E_ALERTMANAGER_IMAGE \
E2E_REGISTRY_CREDENTIALS_FILE=$REGISTRY_CREDENTIALS_FILE \
	run_recorded_phase alerting-certificates run_go_phase alerting-certificates

E2E_KUBECONFIG=$KUBECONFIG_FILE \
E2E_OPERATOR_NAMESPACE=$OPERATOR_NAMESPACE \
E2E_TEST_NAMESPACE=$TEST_NAMESPACE \
E2E_EXECUTOR_IMAGE=$E2E_EXECUTOR_IMAGE \
E2E_REGISTRY_SERVICE=$REGISTRY_SERVICE \
E2E_HELM_RELEASE=$HELM_RELEASE \
E2E_CHART_PACKAGE=$CHART_PACKAGE \
E2E_NEXT_CHART_PACKAGE=$NEXT_CHART_PACKAGE \
E2E_NEXT_VALUES_FILE=$NEXT_VALUES_FILE \
E2E_FIXTURE_IMAGE=$E2E_FIXTURE_IMAGE \
E2E_PROMETHEUS_IMAGE=$E2E_PROMETHEUS_IMAGE \
E2E_ALERTMANAGER_IMAGE=$E2E_ALERTMANAGER_IMAGE \
E2E_REGISTRY_CREDENTIALS_FILE=$REGISTRY_CREDENTIALS_FILE \
	run_recorded_phase alerting-operations run_go_phase alerting-operations

E2E_KUBECONFIG=$KUBECONFIG_FILE \
E2E_OPERATOR_NAMESPACE=$OPERATOR_NAMESPACE \
E2E_TEST_NAMESPACE=$TEST_NAMESPACE \
E2E_EXECUTOR_IMAGE=$E2E_EXECUTOR_IMAGE \
E2E_REGISTRY_SERVICE=$REGISTRY_SERVICE \
E2E_HELM_RELEASE=$HELM_RELEASE \
E2E_CHART_PACKAGE=$CHART_PACKAGE \
E2E_NEXT_CHART_PACKAGE=$NEXT_CHART_PACKAGE \
E2E_NEXT_VALUES_FILE=$NEXT_VALUES_FILE \
E2E_FIXTURE_IMAGE=$E2E_FIXTURE_IMAGE \
E2E_PROMETHEUS_IMAGE=$E2E_PROMETHEUS_IMAGE \
E2E_ALERTMANAGER_IMAGE=$E2E_ALERTMANAGER_IMAGE \
E2E_REGISTRY_CREDENTIALS_FILE=$REGISTRY_CREDENTIALS_FILE \
	run_recorded_phase alerting run_go_phase alerting

E2E_KUBECONFIG=$KUBECONFIG_FILE \
E2E_DEBUG_LOGS=$E2E_DEBUG_LOGS \
E2E_OPERATOR_NAMESPACE=$OPERATOR_NAMESPACE \
E2E_PROOF_NAMESPACE=$CRD_PROOF_NAMESPACE \
E2E_HELM_RELEASE=$HELM_RELEASE \
E2E_CHART_PACKAGE=$CHART_PACKAGE \
E2E_CANDIDATE_VALUES_FILE=$CANDIDATE_VALUES_FILE \
E2E_CONTROLLER_IMAGE=$CANDIDATE_OPERATOR_IMAGE \
E2E_NEXT_CHART_PACKAGE=$NEXT_CHART_PACKAGE \
E2E_NEXT_VALUES_FILE=$NEXT_VALUES_FILE \
E2E_NEXT_CONTROLLER_IMAGE=$NEXT_CONTROLLER_IMAGE \
E2E_KUBERNETES_VERSION=$K8S_VERSION \
E2E_REGISTRY_CREDENTIALS_FILE=$REGISTRY_CREDENTIALS_FILE \
E2E_DOCKER_CONTEXT=$DOCKER_CONTEXT \
E2E_EXTERNAL_POSTGRES_CONTAINER_ID=$EXTERNAL_PG_CONTAINER_ID \
E2E_EXTERNAL_POSTGRES_IP=$EXTERNAL_PG_IP \
E2E_EXTERNAL_POSTGRES_CREDENTIALS_FILE=$EXTERNAL_PG_CREDENTIALS_FILE \
E2E_TEARDOWN_NAMESPACE=$TEARDOWN_NAMESPACE \
	run_recorded_phase uninstall run_go_phase uninstall

export_release_chart
PHASE_COMPLETED=1
if [ -n "$SKIPPED_PHASES" ]; then
	printf 'e2e: DIAGNOSIS ONLY Kubernetes=%s cluster=%s: phases left out:%s; this is not a lifecycle result\n' \
		"$server_version" "$CLUSTER_NAME" "$SKIPPED_PHASES"
else
	printf 'e2e: PASS Kubernetes=%s cluster=%s\n' "$server_version" "$CLUSTER_NAME"
fi
