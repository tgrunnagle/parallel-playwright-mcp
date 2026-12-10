#!/usr/bin/env bash
# Splits the integration tests across CI jobs (test-integration.yml).
#
#   integration-shard.sh run <index> <count> [go test flags...]
#       Runs shard <index> (0-based) of <count>: go test -tags=integration on
#       the top-level tests assigned to it.
#   integration-shard.sh list <index> <count>
#       Prints the shard's tests, one "<test> <seconds>" per line.
#   integration-shard.sh timings < go-test-v-output > .github/integration-timings.txt
#       Rebuilds the timings file from the output of go test -v (all shards'
#       logs concatenated, or one full task test:integration run).
#
# The tests are the Test functions declared in the test files whose
# //go:build line names integration, as go list selects them with that tag;
# the unit tests in the same packages run in test-unit.yml instead. Every test
# goes to exactly one shard: the slowest first, each to the shard with the
# least total time so far, using .github/integration-timings.txt (a test not
# in it counts default_seconds). Stale timings only unbalance the shards.
# Tests of the same name in different packages share a shard, since -run
# matches names.

set -euo pipefail
export LC_ALL=C

root=$(git rev-parse --show-toplevel)
timings_file="$root/.github/integration-timings.txt"
default_seconds=5

# Prints "<package> <test>" for every integration test.
integration_tests() {
	(cd "$root" && go list -tags=integration \
		-f '{{$d := .Dir}}{{$p := .ImportPath}}{{range .TestGoFiles}}{{$p}} {{$d}}/{{.}}{{"\n"}}{{end}}{{range .XTestGoFiles}}{{$p}} {{$d}}/{{.}}{{"\n"}}{{end}}' ./...) |
		while read -r pkg file; do
			[ -n "$file" ] || continue
			grep -qE '^//go:build .*\bintegration\b' "$file" || continue
			sed -nE 's/^func (Test[A-Za-z0-9_]*)\([A-Za-z_][A-Za-z0-9_]* \*testing\.T\).*/\1/p' "$file" |
				sed "s|^|$pkg |"
		done | sort -u
}

# Prints "<test> <shard> <seconds>" for every test name.
assign() {
	local count=$1
	integration_tests | awk '{print $2}' | sort -u |
		awk -v count="$count" -v dflt="$default_seconds" -v tf="$timings_file" '
			BEGIN { while ((getline line < tf) > 0) { split(line, f, " "); if (f[1] ~ /^Test/) t[f[1]] = f[2] } }
			{ w = ($1 in t) ? t[$1] : dflt; printf "%s %.2f\n", $1, w }' |
		sort -k2,2nr -k1,1 |
		awk -v count="$count" '
			BEGIN { for (s = 0; s < count; s++) load[s] = 0 }
			{ best = 0; for (s = 1; s < count; s++) if (load[s] < load[best]) best = s
			  load[best] += $2; print $1, best, $2 }'
}

check_shard_args() {
	if ! [[ "${1:-}" =~ ^[0-9]+$ && "${2:-}" =~ ^[1-9][0-9]*$ ]] || [ "$1" -ge "$2" ]; then
		echo "usage: $0 run|list <index> <count>" >&2
		exit 2
	fi
}

cmd=${1:-}
case "$cmd" in
list)
	check_shard_args "${2:-}" "${3:-}"
	assign "$3" | awk -v i="$2" '$2 == i {print $1, $3}'
	;;
run)
	check_shard_args "${2:-}" "${3:-}"
	index=$2 count=$3
	shift 3
	names=$(assign "$count" | awk -v i="$index" '$2 == i {print $1}')
	if [ -z "$names" ]; then
		echo "Shard $index of $count has no tests."
		exit 0
	fi
	pkgs=$(integration_tests | awk 'NR == FNR {want[$1] = 1; next} $2 in want {print $1}' <(echo "$names") - | sort -u)
	regex="^($(echo "$names" | paste -sd '|' -))\$"
	echo "Shard $index of $count: $(echo "$names" | wc -l) tests in $(echo "$pkgs" | wc -l) packages."
	cd "$root"
	# shellcheck disable=SC2086 # pkgs is a list of import paths.
	exec go test -tags=integration -run "$regex" "$@" $pkgs
	;;
timings)
	known=$(integration_tests | awk '{print $2}' | sort -u)
	echo "# Seconds per top-level integration test, for .github/scripts/integration-shard.sh."
	echo "# Rebuild: .github/scripts/integration-shard.sh timings < go-test-v-output > .github/integration-timings.txt"
	# Top-level results only; a test that ran in several packages sums.
	sed -E 's/^.*[0-9]{2}\.[0-9]+Z //' |
		awk 'NR == FNR {known[$1] = 1; next}
			/^--- (PASS|FAIL|SKIP): Test[A-Za-z0-9_]* \([0-9.]+s\)/ && ($3 in known) {
				d = $4; gsub(/[()s]/, "", d); sum[$3] += d }
			END { for (n in sum) printf "%s %.2f\n", n, sum[n] }' <(echo "$known") - |
		sort
	;;
*)
	echo "usage: $0 run <index> <count> [go test flags...] | list <index> <count> | timings" >&2
	exit 2
	;;
esac
