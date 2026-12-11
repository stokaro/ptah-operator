#!/bin/sh
# Say whether a released Ptah Console can review the plans this tree produces.
#
#   hack/console-reads-plans.sh            the newest console release
#   hack/console-reads-plans.sh v0.4.1     a named one
#
# The console decodes a stored plan with the operator module it was built
# against, and refuses to show or approve one that carries a field that module
# does not declare. A new Ptah can add such a field. This builds that decoder at
# the operator version the console release requires, and reads with it every
# plan the runner harness captured from the Ptah this tree pins. It needs no
# cluster.
#
# It prints one line per refused plan and exits 1 when there is one.

set -eu

unset CDPATH

console=${1:-$(gh release view --repo stokaro/ptah-console --json tagName --jq .tagName)}
root=$(git rev-parse --show-toplevel)
plans=$root/internal/dataplane/testdata/runner-harness/documents

operator=$(gh api "repos/stokaro/ptah-console/contents/go.mod?ref=$console" \
	--header 'Accept: application/vnd.github.raw' |
	awk '$1 == "github.com/stokaro/ptah-operator" { print $2 }')
[ -n "$operator" ] || {
	printf 'console %s requires no operator version this can read\n' "$console" >&2
	exit 2
}

work=$(mktemp -d)
# A refused plan exits 1 and is a finished check; the latch is for a script that
# ended before it had an answer.
CHECK_COMPLETED=0
cleanup() {
	status=$?
	[ "$status" -ne 0 ] || [ "$CHECK_COMPLETED" -eq 1 ] || status=1
	trap - EXIT HUP INT TERM
	git -C "$root" worktree remove --force "$work/operator" >/dev/null 2>&1 || true
	rm -rf "$work"
	exit "$status"
}
trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

git -C "$root" worktree add --quiet --detach "$work/operator" "$operator"

mkdir "$work/operator/internal/consolereadsplans"
cat >"$work/operator/internal/consolereadsplans/main.go" <<'GO'
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/stokaro/ptah-operator/internal/dataplane"
)

func main() {
	root := os.Args[1]
	files, err := filepath.Glob(filepath.Join(root, "*", "*", "*-saved-plan.json"))
	if err != nil || len(files) == 0 {
		fmt.Fprintf(os.Stderr, "no captured plan under %s\n", root)
		os.Exit(2)
	}
	refused := 0
	for _, file := range files {
		document, err := os.ReadFile(file)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		var header struct {
			Dialect string `json:"dialect"`
		}
		if err := json.Unmarshal(document, &header); err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v\n", file, err)
			os.Exit(2)
		}
		if _, err := dataplane.DecodePlan(document, header.Dialect); err != nil {
			refused++
			name, _ := filepath.Rel(root, file)
			fmt.Printf("refused %s (%s): %v\n", name, header.Dialect, err)
		}
	}
	fmt.Printf("%d of %d captured plans refused\n", refused, len(files))
	if refused > 0 {
		os.Exit(1)
	}
}
GO

printf 'console %s reads plans as operator %s does\n' "$console" "$operator"
cd "$work/operator"
go build -o "$work/read" ./internal/consolereadsplans
"$work/read" "$plans"
CHECK_COMPLETED=1
