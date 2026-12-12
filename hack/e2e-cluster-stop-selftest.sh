#!/bin/sh

set -eu

# Prove that E2E_STOP_AFTER=cluster stops where it says, and as a pass.
#
# The stop exists to check cluster creation without the rest of a lifecycle, so
# it is worth what it skips and what it still runs. This drives the driver's
# own lines against stubbed tools and refuses them unless
#
#   - the value is accepted, a misspelling of it is refused, and a run that
#     names prebuilt images, an environment file or a release chart output
#     with it is refused, since it would read or write none of them
#     (hack/e2e-release-images-selftest.sh holds the release manifest's
#     refusal beside the others its reader makes),
#   - no step between cluster creation and the stop depends on the stop
#     value, so a stop at the cluster runs every check an ordinary run makes,
#   - a stop at the cluster builds no task image and audits none, while an
#     ordinary run builds them and a run with prebuilt images still audits,
#   - it builds no Go phase binary, as a stop after the bootstrap does not,
#     while an ordinary run builds one,
#   - after the cluster's last check it closes the kind-cluster stage as
#     passed, exits 0, and the ordinary cleanup deletes the cluster and the
#     work directory and records a passed teardown, and
#   - every other value goes on to the registry stage from the same line.
#
# Nothing here contacts Docker or creates a cluster.
#
# Every row runs, and each one that fails says so, so a mutated driver shows
# every row it breaks.
#
# Usage: hack/e2e-cluster-stop-selftest.sh

unset CDPATH
ROOT_DIR=$(cd "$(dirname -- "$0")/.." && pwd)
DRIVER=$ROOT_DIR/hack/e2e-kind.sh

selftest_fail() {
	printf 'e2e cluster stop self-test: %s\n' "$*" >&2
	exit 1
}

SELFTEST_DIR=$(mktemp -d "${TMPDIR:-/tmp}/ptah-e2e-cluster-stop-selftest.XXXXXX")
trap 'rm -rf -- "$SELFTEST_DIR"' EXIT

# extract writes the driver's lines between two exact lines to a file. The
# start line is included when $2 is "from" and left out when it is "after"; the
# end line is included when $4 is "through" and left out when it is "before".
# The start has to occur in the driver exactly once, so a moved or duplicated
# anchor fails the extraction instead of capturing some other stretch; the end
# is the first such line after it.
extract() {
	extract_start=$1
	extract_start_mode=$2
	extract_end=$3
	extract_end_mode=$4
	extract_file=$5
	extract_count=$(awk -v line="$extract_start" '$0 == line { count++ } END { print count + 0 }' "$DRIVER")
	[ "$extract_count" -eq 1 ] ||
		selftest_fail "hack/e2e-kind.sh holds the line '$extract_start' $extract_count times, want once"
	awk -v start="$extract_start" -v start_mode="$extract_start_mode" \
		-v end="$extract_end" -v end_mode="$extract_end_mode" '
		!capture && $0 == start { capture = 1; if (start_mode == "from") print; next }
		capture && $0 == end { if (end_mode == "through") print; found = 1; exit }
		capture { print }
		END { exit found ? 0 : 1 }
	' "$DRIVER" >"$extract_file" ||
		selftest_fail "hack/e2e-kind.sh has no '$extract_end' after '$extract_start'"
}

# The value check and the refusals of inputs a stop at the cluster would never
# reach, extracted from the driver, with the functions the regions below call.
VALIDATION_FILE=$SELFTEST_DIR/validation.sh
# shellcheck disable=SC2016 # The driver's literal text, matched as is.
extract 'case "$E2E_STOP_AFTER" in' from 'esac' through "$VALIDATION_FILE"
REFUSALS_FILE=$SELFTEST_DIR/refusals.sh
# shellcheck disable=SC2016 # The driver's literal text, matched as is.
extract 'if [ -n "$E2E_PREBUILT_IMAGE_DIR" ] && [ "$E2E_STOP_AFTER" = cluster ]; then' from \
	'if [ -n "$E2E_EXECUTOR_IMAGE" ]; then' before "$REFUSALS_FILE"
FUNCTIONS_FILE=$SELFTEST_DIR/functions.sh
for function_name in fail write_timing_context; do
	awk -v name="$function_name" '
		$0 == name "() {" { capture = 1 }
		capture { print }
		capture && /^\}$/ { exit }
	' "$DRIVER" >>"$FUNCTIONS_FILE"
	grep -Eq "^$function_name\\(\\) \\{$" "$FUNCTIONS_FILE" ||
		selftest_fail "the extraction from hack/e2e-kind.sh does not carry $function_name"
done

# The task images: from the stage that builds them to the one that builds the
# Go phases, which holds the builds, both audits and the shared-image stop.
IMAGES_FILE=$SELFTEST_DIR/images.sh
extract 'timing_next bootstrap operator-image' from 'timing_next bootstrap go-phases' before "$IMAGES_FILE"
grep -q 'buildx build' "$IMAGES_FILE" ||
	selftest_fail "the image region carries no image build"
grep -q '^audit_candidate_images() {$' "$IMAGES_FILE" ||
	selftest_fail "the image region carries no image audit"

# The Go phase binary's stage.
GO_PHASES_FILE=$SELFTEST_DIR/go-phases.sh
extract 'timing_next bootstrap go-phases' from 'timing_next bootstrap kind-cluster' before "$GO_PHASES_FILE"

# Cluster creation and every check the bootstrap makes of the new cluster: from
# the stage's start up to the stop.
CHECKS_FILE=$SELFTEST_DIR/checks.sh
# shellcheck disable=SC2016 # The driver's literal text, matched as is.
extract 'timing_next bootstrap kind-cluster' from 'if [ "$E2E_STOP_AFTER" = cluster ]; then' before "$CHECKS_FILE"

# From the line after the cluster's last check through the start of the registry
# stage: the stop has to be all that lies between them.
HANDOFF_FILE=$SELFTEST_DIR/handoff.sh
# shellcheck disable=SC2016 # The driver's literal line, matched as written.
extract '	fail "Kubernetes $K8S_VERSION Job/Pod API exceeds the reviewed controller write boundary"' after \
	'timing_next bootstrap registry' through "$HANDOFF_FILE"
# shellcheck disable=SC2016 # The driver's literal text, matched or written as is.
grep -qx 'if \[ "$E2E_STOP_AFTER" = cluster \]; then' "$HANDOFF_FILE" ||
	selftest_fail "nothing stops at the cluster between its last check and the registry stage"

# The driver's own exit handler.
CLEANUP_FILE=$SELFTEST_DIR/cleanup.sh
awk '
	$0 == "cleanup() {" { capture = 1 }
	capture { print }
	capture && /^\}$/ { exit }
' "$DRIVER" >"$CLEANUP_FILE"
grep -q '^cleanup() {$' "$CLEANUP_FILE" ||
	selftest_fail "the extraction from hack/e2e-kind.sh does not carry cleanup"

# probe runs one extracted region under set -eu, with the stopwatch, the
# driver's fail and stubs for the tools a region could reach. Every stub writes
# what it was asked into the row's directory, and the ones that would leave the
# host exit at once with a status of their own, so a row reads both what ran and
# where it stopped. A region that runs to its end exits 0 after writing "end".
probe() {
	probe_dir=$1
	probe_region=$2
	mkdir -p "$probe_dir"
	{
		printf '%s\n' '#!/bin/sh' 'set -eu'
		cat <<'PROBE'
probe_dir=$1
probe_root=$2
. "$probe_root/hack/e2e-timing.sh"
docker() { printf 'docker %s\n' "$*" >>"$probe_dir/calls"; exit 41; }
create_image_audit_container() { printf 'audit %s\n' "$1" >>"$probe_dir/calls"; exit 42; }
go() { printf 'go %s\n' "$*" >>"$probe_dir/calls"; exit 43; }
kind() { printf 'kind %s\n' "$*" >>"$probe_dir/calls"; }
ensure_source_image() { printf 'ensure_source_image %s\n' "$1" >>"$probe_dir/calls"; }
add_created_image() { :; }
remove_image_audit_container() { :; }
export_task_images() { printf 'export_task_images\n' >>"$probe_dir/calls"; }
collect_diagnostics() { :; }
debug_logs_stop_following() { :; }
PROBE
		cat "$FUNCTIONS_FILE" "$CLEANUP_FILE" "$probe_dir/setup.sh" "$probe_region"
		# shellcheck disable=SC2016 # The driver's literal text, matched or written as is.
		printf '%s\n' 'printf end >"$probe_dir/end"' 'exit 0'
	} >"$probe_dir/probe.sh"
	probe_status=0
	sh "$probe_dir/probe.sh" "$probe_dir" "$ROOT_DIR" >"$probe_dir/out" 2>"$probe_dir/err" ||
		probe_status=$?
	printf '%s\n' "$probe_status" >"$probe_dir/status"
}

# setup writes the variables a region reads. Each row overrides what it is
# about after this.
setup() {
	setup_dir=$1
	mkdir -p "$setup_dir/tmp"
	cat >"$setup_dir/setup.sh" <<SETUP
TMPDIR=$setup_dir/tmp
WORK_DIR=\$(mktemp -d "\$TMPDIR/ptah-operator-e2e.XXXXXX")
printf '%s\n' "\$WORK_DIR" >"$setup_dir/workdir"
E2E_TIMING_LEDGER=$setup_dir/ledger.jsonl
: >"\$E2E_TIMING_LEDGER"
E2E_TIMING_CONTEXT=
E2E_RUN_ID=cluster-stop-probe
E2E_SUITE=data-plane
K8S_VERSION=v0.0.0-probe
RELEASE_SOURCE_SHA=
RELEASE_OPERATOR_IMAGE=
RELEASE_EXECUTOR_IMAGE=
RELEASE_CHART_SHA256=
E2E_KEEP_ON_FAILURE=0
E2E_STOP_AFTER=
E2E_PREBUILT_IMAGE_DIR=
E2E_RELEASE_MANIFEST=
E2E_REGISTRY_IMAGE=registry.invalid/registry:probe
DOCKER_CONTEXT=probe-context
SELECTED_DOCKER_CONTEXT=probe-context
ROOT_DIR=$ROOT_DIR
NEXT_BUILD_CONTEXT=$setup_dir/next
CONTROLLER_REVISION=0000000000000000000000000000000000000000
OPERATOR_IMAGE=probe.invalid/operator:probe
NEXT_OPERATOR_IMAGE=probe.invalid/next-operator:probe
FIXTURE_BUILD_IMAGE=probe.invalid/fixture:probe
IMAGE_AUDIT_ARCHIVE=$setup_dir/audit.tar
IMAGE_AUDIT_CONTAINER_ID=
PHASE_COMPLETED=0
RELEASE_CHART_OUTPUT_TEMP=
EXTERNAL_PG_CREATED=0
REGISTRY_CREATED=0
IMAGE_AUDIT_CONTAINER_CREATED=0
CLUSTER_CREATED=1
KIND_NODE_IMAGE_CREATED=0
KIND_LOAD_BALANCER_IMAGE_CREATED=0
KIND_NETWORK_CREATED=0
TUNNEL_PID=
IMAGE_CREATED=0
CREATED_IMAGE_REFS=
TASK_CLAIM_CREATE_STARTED=0
CLUSTER_NAME=cluster-stop-probe
KUBECONFIG_FILE=\$WORK_DIR/kubeconfig
REGISTRY_CONTAINER=cluster-stop-probe-registry
EXTERNAL_PG_CONTAINER=cluster-stop-probe-database
server_version=v0.0.0-probe
SETUP
	# The handler is the driver's, not this file's. Emit the trap as data so
	# the static check looks for its completion latch in the driver.
	printf '%s\n' 'trap cleanup EXIT' >>"$setup_dir/setup.sh"
}

# The row's own values, appended after setup so they win.
row_set() {
	printf '%s\n' "$2" >>"$1/setup.sh"
}

probe_exit() { cat "$1/status"; }
probe_calls() { cat "$1/calls" 2>/dev/null || :; }
row_called() { [ -f "$1/calls" ] && grep -q "$2" "$1/calls"; }
row_reached_end() { [ -f "$1/end" ]; }
row_ledger_has() { grep -q "\"name\":\"$2\",\"outcome\":\"$3\"" "$1/ledger.jsonl"; }

# probe_value runs the value check, and the refusals after it, for one value
# and one input the row names as an assignment.
probe_value() {
	value_dir=$SELFTEST_DIR/value-$1
	setup "$value_dir"
	row_set "$value_dir" "E2E_STOP_AFTER='$2'"
	row_set "$value_dir" 'E2E_PREBUILT_IMAGE_DIR='
	row_set "$value_dir" 'E2E_ENVIRONMENT_FILE='
	row_set "$value_dir" 'E2E_RELEASE_CHART_OUTPUT='
	row_set "$value_dir" "$3"
	row_set "$value_dir" 'PHASE_COMPLETED=1'
	cat "$VALIDATION_FILE" "$REFUSALS_FILE" >"$value_dir/region.sh"
	probe "$value_dir" "$value_dir/region.sh"
}

row_value_accepted() {
	for value in '' bootstrap cluster images; do
		probe_value "accepted-$value" "$value" :
		dir=$SELFTEST_DIR/value-accepted-$value
		if ! row_reached_end "$dir"; then
			printf 'the driver refused E2E_STOP_AFTER=%s: %s\n' "$value" "$(cat "$dir/err")" >&2
			return 1
		fi
	done
}

row_value_misspelled_refused() {
	probe_value misspelled clusters :
	dir=$SELFTEST_DIR/value-misspelled
	if row_reached_end "$dir" ||
		! grep -q 'accepts bootstrap, cluster or images, got clusters' "$dir/err"; then
		printf 'E2E_STOP_AFTER=clusters was not refused by name: %s\n' "$(cat "$dir/err")" >&2
		return 1
	fi
}

# refused_with_cluster names an input, the assignment that sets it, the words
# the refusal has to carry, and a value that reads the input, which is the
# control: the same assignment passes there.
refused_with_cluster() {
	probe_value "$1" cluster "$2"
	dir=$SELFTEST_DIR/value-$1
	if row_reached_end "$dir" || ! grep -q "$3" "$dir/err"; then
		printf 'a stop at the cluster with %s was not refused: %s\n' "$1" "$(cat "$dir/err")" >&2
		return 1
	fi
	probe_value "$1-control" "$4" "$2"
	if ! row_reached_end "$SELFTEST_DIR/value-$1-control"; then
		printf 'E2E_STOP_AFTER=%s with %s was refused: %s\n' \
			"$4" "$1" "$(cat "$SELFTEST_DIR/value-$1-control/err")" >&2
		return 1
	fi
}

row_value_prebuilt_refused() {
	refused_with_cluster prebuilt "E2E_PREBUILT_IMAGE_DIR=$SELFTEST_DIR/prebuilt" \
		'E2E_STOP_AFTER=cluster loads no task image' ''
}

row_value_environment_file_refused() {
	refused_with_cluster environment-file "E2E_ENVIRONMENT_FILE=$SELFTEST_DIR/environment" \
		'E2E_STOP_AFTER=cluster keeps no environment' bootstrap
}

row_value_release_chart_output_refused() {
	refused_with_cluster release-chart-output "E2E_RELEASE_CHART_OUTPUT=$SELFTEST_DIR/chart.tgz" \
		'E2E_STOP_AFTER=cluster stops before the chart is exported' ''
}

# Every step from cluster creation to the stop runs whatever the stop value is:
# a check guarded by it would be one a stop at the cluster skips while it still
# reports a pass. The region has to hold the creation and the last check, so an
# extraction that captured some other stretch does not pass on nothing.
row_every_check_runs_before_the_stop() {
	if ! grep -qx 'create_kind_cluster' "$CHECKS_FILE" ||
		! grep -q 'Job/Pod API exceeds the reviewed controller write boundary' "$CHECKS_FILE"; then
		printf 'the region before the stop does not run from cluster creation to the last check\n' >&2
		return 1
	fi
	if grep -n 'E2E_STOP_AFTER' "$CHECKS_FILE" >&2; then
		printf 'a step between cluster creation and the stop depends on E2E_STOP_AFTER, so a stop at the cluster may skip it\n' >&2
		return 1
	fi
}

row_cluster_builds_and_audits_nothing() {
	dir=$SELFTEST_DIR/images-cluster
	setup "$dir"
	row_set "$dir" 'E2E_STOP_AFTER=cluster'
	row_set "$dir" 'PHASE_COMPLETED=1'
	probe "$dir" "$IMAGES_FILE"
	if [ "$(probe_exit "$dir")" -ne 0 ] || ! row_reached_end "$dir" ||
		row_called "$dir" '^docker ' || row_called "$dir" '^audit ' ||
		row_called "$dir" '^export_task_images'; then
		printf 'a stop at the cluster built or audited an image: status %s, calls: %s\n' \
			"$(probe_exit "$dir")" "$(probe_calls "$dir")" >&2
		return 1
	fi
}

# The control for the row above: the same region builds on an ordinary run.
row_ordinary_run_builds() {
	dir=$SELFTEST_DIR/images-ordinary
	setup "$dir"
	probe "$dir" "$IMAGES_FILE"
	if [ "$(probe_exit "$dir")" -ne 41 ] ||
		! row_called "$dir" 'docker --context probe-context buildx build'; then
		printf 'an ordinary run did not build the operator image: status %s, calls: %s\n' \
			"$(probe_exit "$dir")" "$(probe_calls "$dir")" >&2
		return 1
	fi
}

# And the guard on the audit is its own: a run with prebuilt images builds
# nothing and still audits what it loaded.
row_prebuilt_run_audits() {
	dir=$SELFTEST_DIR/images-prebuilt
	setup "$dir"
	row_set "$dir" "E2E_PREBUILT_IMAGE_DIR=$SELFTEST_DIR/prebuilt"
	probe "$dir" "$IMAGES_FILE"
	if [ "$(probe_exit "$dir")" -ne 42 ] ||
		! row_called "$dir" 'audit probe.invalid/operator:probe' ||
		row_called "$dir" 'buildx build'; then
		printf 'a run with prebuilt images did not audit the operator image: status %s, calls: %s\n' \
			"$(probe_exit "$dir")" "$(probe_calls "$dir")" >&2
		return 1
	fi
}

row_go_phases_built_only_for_a_lifecycle() {
	for value in '' bootstrap cluster; do
		dir=$SELFTEST_DIR/go-phases-$value
		setup "$dir"
		row_set "$dir" "E2E_STOP_AFTER='$value'"
		row_set "$dir" 'PHASE_COMPLETED=1'
		probe "$dir" "$GO_PHASES_FILE"
		if [ -z "$value" ]; then
			if [ "$(probe_exit "$dir")" -ne 43 ] || ! row_called "$dir" 'go -C .* test -tags e2e -c'; then
				printf 'an ordinary run did not build the Go phases: status %s\n' "$(probe_exit "$dir")" >&2
				return 1
			fi
		elif [ "$(probe_exit "$dir")" -ne 0 ] || ! row_reached_end "$dir" || row_called "$dir" '^go '; then
			printf 'E2E_STOP_AFTER=%s built the Go phases: status %s\n' "$value" "$(probe_exit "$dir")" >&2
			return 1
		fi
	done
}

row_cluster_stops_as_a_pass() {
	dir=$SELFTEST_DIR/handoff-cluster
	setup "$dir"
	row_set "$dir" 'E2E_STOP_AFTER=cluster'
	row_set "$dir" "E2E_TIMING_CONTEXT=$dir/timing-context.json"
	row_set "$dir" 'timing_begin bootstrap kind-cluster'
	probe "$dir" "$HANDOFF_FILE"
	workdir=$(cat "$dir/workdir")
	if [ "$(probe_exit "$dir")" -ne 0 ]; then
		printf 'a stop at the cluster exited %s: %s\n' "$(probe_exit "$dir")" "$(cat "$dir/err")" >&2
		return 1
	fi
	if row_reached_end "$dir" || row_called "$dir" ensure_source_image; then
		printf 'a stop at the cluster went on to the registry stage\n' >&2
		return 1
	fi
	if ! row_ledger_has "$dir" kind-cluster pass || ! row_ledger_has "$dir" teardown pass ||
		[ "$(wc -l <"$dir/ledger.jsonl" | tr -d ' ')" -ne 2 ]; then
		printf 'a stop at the cluster did not record exactly a passed kind-cluster stage and teardown: %s\n' \
			"$(cat "$dir/ledger.jsonl")" >&2
		return 1
	fi
	if ! row_called "$dir" 'kind delete cluster --name cluster-stop-probe' || [ -e "$workdir" ]; then
		printf 'a stop at the cluster left the cluster or its work directory behind\n' >&2
		return 1
	fi
	if ! jq -e '.cluster == "cluster-stop-probe" and .suite == "data-plane"' "$dir/timing-context.json" >/dev/null; then
		printf 'a stop at the cluster did not write the run identity beside its timings\n' >&2
		return 1
	fi
	if ! grep -q 'cluster cluster-stop-probe runs Kubernetes v0.0.0-probe' "$dir/out"; then
		printf 'a stop at the cluster did not say where it stopped: %s\n' "$(cat "$dir/out")" >&2
		return 1
	fi
}

# The control for the row above: every other value goes on from the same line.
row_other_values_reach_the_registry() {
	for value in '' bootstrap images; do
		dir=$SELFTEST_DIR/handoff-$value
		setup "$dir"
		row_set "$dir" "E2E_STOP_AFTER='$value'"
		row_set "$dir" 'PHASE_COMPLETED=1'
		row_set "$dir" 'timing_begin bootstrap kind-cluster'
		probe "$dir" "$HANDOFF_FILE"
		if ! row_reached_end "$dir" ||
			! row_called "$dir" 'ensure_source_image registry.invalid/registry:probe' ||
			! row_ledger_has "$dir" registry pass; then
			printf 'E2E_STOP_AFTER=%s did not reach the registry stage: status %s\n' \
				"$value" "$(probe_exit "$dir")" >&2
			return 1
		fi
	done
}

# Each row runs in a subshell under set -e of its own, so one that fails ends
# itself and not the others.
FAILED_ROWS=
run_row() {
	set +e
	(
		set -e
		"$1"
	)
	row_status=$?
	set -e
	[ "$row_status" -eq 0 ] || FAILED_ROWS="$FAILED_ROWS $1"
}

mkdir -p "$SELFTEST_DIR/prebuilt"
: >"$SELFTEST_DIR/prebuilt/images.json"

run_row row_value_accepted
run_row row_value_misspelled_refused
run_row row_value_prebuilt_refused
run_row row_value_environment_file_refused
run_row row_value_release_chart_output_refused
run_row row_every_check_runs_before_the_stop
run_row row_cluster_builds_and_audits_nothing
run_row row_ordinary_run_builds
run_row row_prebuilt_run_audits
run_row row_go_phases_built_only_for_a_lifecycle
run_row row_cluster_stops_as_a_pass
run_row row_other_values_reach_the_registry
[ -z "$FAILED_ROWS" ] || selftest_fail "FAIL:$FAILED_ROWS"

printf '%s\n' 'e2e cluster stop self-test: PASS a stop at the cluster builds nothing, runs every check, closes its stage as passed after the last one, exits 0 and is cleaned up, and every other value goes on to the registry'
