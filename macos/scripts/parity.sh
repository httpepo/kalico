#!/bin/sh
# parity.sh <project folder>: checks that the totals the app shows (computed by
# KalicoCore from `status --json`, printed by kalico-totals) match the counts
# of `status --json` and of the text `status` in that folder. The engine may
# write between the three reads, so a mismatch is read again, up to 3 times.
# Exits 1 on a mismatch that persists.
set -eu

[ $# -eq 1 ] || { echo "usage: $0 <project folder>" >&2; exit 2; }
project=$(cd "$1" && pwd)
macos=$(cd "$(dirname "$0")/.." && pwd)
command -v jq >/dev/null || { echo "parity.sh needs jq" >&2; exit 2; }

swift build --package-path "$macos" --product kalico-totals >/dev/null
totals_bin="$(swift build --package-path "$macos" --show-bin-path)/kalico-totals"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# Each source prints `name value` lines; compare.awk reports the differences.
app_totals() { "$totals_bin" "$project"; }

json_totals() {
	(cd "$project" && ./bin/job-engine status --json --limit 0) | jq -r '
		"jobs \([.counts[].count] | add // 0)",
		"queued \(.queue | length)", "review \(.review | length)", "failed \(.failed | length)",
		"submitted_today \(.quota.submitted)", "max_per_day \(.quota.max_per_day)",
		"open_breakers \([.breakers[] | select(.paused_at)] | length)",
		"alerts \((.review | length) + (.failed | length) + ([.breakers[] | select(.paused_at)] | length))",
		(.counts[] | "status.\(.status) \(.count)"),
		"counts.queued \([.counts[] | select(.status == "QUEUED") | .count] | add // 0)",
		"counts.review \([.counts[] | select(.status == "REVIEW_GEO" or .status == "GAP_PARTIAL") | .count] | add // 0)",
		"counts.failed \([.counts[] | select(.status == "FAILED") | .count] | add // 0)"'
}

text_totals() {
	(cd "$project" && ./bin/job-engine status --review --limit 0) | awk '
		/^Today \(/ { split($0, q, "): "); split(q[2], n, "[/ ]"); print "submitted_today " n[1]; print "max_per_day " n[2] }
		prev == "Pipeline" {
			jobs = 0
			if ($0 !~ /no jobs yet/) {
				m = split(substr($0, 3), parts, " · ")
				for (i = 1; i <= m; i++) { split(parts[i], kv, " "); print "status." kv[1] " " kv[2]; jobs += kv[2] }
			}
			print "jobs " jobs
		}
		/^Manual review \(/ { sub(/^Manual review \(/, ""); sub(/\).*/, ""); print "review " $0 }
		/^Queue \(/ { sub(/^Queue \(/, ""); sub(/;.*/, ""); print "queued " $0 }
		/^Failed \(/ { sub(/^Failed \(/, ""); sub(/\).*/, ""); failed = $0 }
		/^  [^ ]+ PAUSED since / { breakers++ }
		{ prev = $0 }
		END { print "failed " failed + 0; print "open_breakers " breakers + 0 }'
}

# compare <name> <expected file> <actual file>: every line of actual must be
# in expected with the same value.
compare() {
	awk -v label="$1" 'NR == FNR { want[$1] = $2; next }
		!($1 in want) { printf "  %s has %s %s, the app has none\n", label, $1, $2; bad = 1; next }
		want[$1] != $2 { printf "  %s: app %s, %s %s\n", $1, want[$1], label, $2; bad = 1 }
		END { exit bad }' "$2" "$3"
}

for attempt in 1 2 3; do
	app_totals > "$work/app"
	json_totals > "$work/json"
	text_totals > "$work/text"
	# The app's own lists against the counts of the same JSON.
	grep -E '^counts\.' "$work/json" | sed 's/^counts\.//' > "$work/counts"
	grep -vE '^counts\.' "$work/json" > "$work/json.totals"
	ok=1
	compare "status --json" "$work/app" "$work/json.totals" || ok=0
	compare "status (text)" "$work/app" "$work/text" || ok=0
	compare "status --json counts" "$work/app" "$work/counts" || ok=0
	# Every total the app shows must have been checked by one source.
	missing=$(cut -d' ' -f1 "$work/app" | while read -r name; do
		grep -q "^$name " "$work/json.totals" || echo "$name"
	done)
	[ -z "$missing" ] || { echo "  not checked: $missing"; ok=0; }
	if [ $ok -eq 1 ]; then
		echo "parity OK in $project (attempt $attempt):"
		sed 's/^/  /' "$work/app"
		exit 0
	fi
	echo "mismatch on attempt $attempt" >&2
done
exit 1
