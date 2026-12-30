#!/bin/sh
# mem.sh — measure seagull's memory: `seagull serve` with N apps on the mock
# runtime, and one TUI attached to it in a pty. One row per process, sampled
# from /proc once the passes have settled. Hermetic: repos, config, state,
# socket and HOME all live in one temp dir, removed at exit. No docker, no sudo.
#
# Usage: scripts/mem.sh [-events K] [N...]      (N defaults to 2 20)
#   -events K  seed each app's persisted event history with K events first
#
# Columns, in kB: rss VmRSS, hwm VmHWM, anon RssAnon, file RssFile+RssShmem
# (shmem so a tmpfs binary counts like a disk one), thp AnonHugePages from
# smaps_rollup ("-" when unreadable), threads.
set -eu

root=$(cd "$(dirname "$0")/.." && pwd)
bin="$root/bin/seagull"
settle=20   # seconds for the first passes to finish
attached=10 # seconds the TUI stays attached before sampling

events=0
if [ "${1:-}" = "-events" ]; then
	events=${2:?-events needs a count}
	shift 2
fi
[ $# -gt 0 ] || set -- 2 20

make -s -C "$root" build

tmp=$(mktemp -d "${TMPDIR:-/tmp}/seagull-mem-XXXXXX")
daemon_pid= script_pid= tui_pid=
cleanup() {
	for p in $tui_pid $script_pid $daemon_pid; do
		kill "$p" 2>/dev/null || true
		wait "$p" 2>/dev/null || true
	done
	rm -rf "$tmp"
}
trap cleanup EXIT

# Nothing reads or writes the real HOME, /etc or the installed state.
export HOME="$tmp/home" TERM=xterm-256color
export XDG_CONFIG_HOME="$HOME/.config" XDG_STATE_HOME="$HOME/.local/state"
export XDG_DATA_HOME="$HOME/.local/share" XDG_CACHE_HOME="$HOME/.cache"
mkdir -p "$HOME"

# seed APP K: K events, one a minute, in the file the store loads: <events
# dir>/<app>-<sha256(app)[:8]>.jsonl, one JSON event per line (model.Event).
seed() { # app count
	h=$(printf %s "$1" | sha256sum | cut -c1-8)
	mkdir -p "$SEAGULL_STATE_DIR/events"
	perl -MPOSIX=strftime -e '
		my ($app, $k, $now) = @ARGV;
		for my $i (1 .. $k) {
			my $t = strftime("%Y-%m-%dT%H:%M:%SZ", gmtime($now - 60 * ($k - $i)));
			print qq({"time":"$t","app":"$app","action":"check","result":"Synced","summary":"no changes","tookMs":420,"by":"auto"}\n);
		}' "$1" "$2" "$(date +%s)" > "$SEAGULL_STATE_DIR/events/$1-$h.jsonl"
}

# row N PROC PID: one table row from /proc/PID.
row() {
	read -r rss hwm anon file thr <<EOF
$(awk '/^VmRSS:/{r=$2} /^VmHWM:/{h=$2} /^RssAnon:/{a=$2} /^RssFile:/{f=$2} /^RssShmem:/{f+=$2} /^Threads:/{t=$2} END{print r, h, a, f, t}' "/proc/$3/status")
EOF
	thp=$(awk '/^AnonHugePages:/{print $2}' "/proc/$3/smaps_rollup" 2>/dev/null) || thp=
	printf '%-4s %-7s %8s %8s %8s %8s %8s %7s\n' "$1" "$2" "$rss" "$hwm" "$anon" "$file" "${thp:--}" "$thr"
}

run_case() { # N
	n=$1
	d="$tmp/n$n"
	sock="$d/s.sock"
	cfg="$d/seagull.yaml"
	# 0700: serve refuses a socket dir that is group or world writable.
	mkdir -m 700 "$d"
	mkdir -p "$d/repos" "$d/work"
	export SEAGULL_STATE_DIR="$d/state" SEAGULL_DATA_DIR="$d/data"

	# One bare repo per app; its compose project is memK, its app appK.
	printf 'hosts:\n  - name: mem\n    runtime: mem\n\napps:\n' > "$cfg"
	k=1
	while [ "$k" -le "$n" ]; do
		w="$d/work"
		rm -rf "$w"
		mkdir -p "$w"
		printf 'name: mem%s\nservices:\n  app:\n    image: busybox:1.37\n    command: ["sleep", "infinity"]\n' "$k" > "$w/compose.yaml"
		git init -q -b main "$w"
		git -C "$w" add compose.yaml
		git -C "$w" -c user.name=mem -c user.email=mem@seagull.local commit -qm "mem$k"
		git init -q --bare -b main "$d/repos/app$k.git"
		git -C "$w" push -q "$d/repos/app$k.git" main
		if [ "$events" -gt 0 ]; then
			seed "app$k" "$events"
		fi
		printf '  - name: app%s\n    repo: file://%s/repos/app%s.git\n    ref: main\n    path: compose.yaml\n    host: mem\n    autoSync: true\n    interval: 5s\n' \
			"$k" "$d" "$k" >> "$cfg"
		k=$((k + 1))
	done

	"$bin" serve -config "$cfg" -socket "$sock" > "$d/daemon.log" 2>&1 &
	daemon_pid=$!
	i=0
	while [ ! -S "$sock" ]; do
		i=$((i + 1))
		if [ "$i" -gt 100 ] || ! kill -0 "$daemon_pid" 2>/dev/null; then
			echo "mem: daemon did not open $sock (log: $d/daemon.log)" >&2
			exit 1
		fi
		sleep 0.1
	done
	sleep "$settle"

	# The TUI runs in a pty of 160x50; `exec` makes it the script's child.
	script -qfc "stty cols 160 rows 50 && exec \"$bin\" -config \"$cfg\" --attach=\"$sock\"" /dev/null \
		< /dev/null > /dev/null 2>&1 &
	script_pid=$!
	i=0
	while :; do
		tui_pid=$(pgrep -P "$script_pid" 2>/dev/null | head -n 1) || tui_pid=
		if [ -n "$tui_pid" ] && [ "$(cat "/proc/$tui_pid/comm" 2>/dev/null)" = seagull ]; then
			break
		fi
		i=$((i + 1))
		if [ "$i" -gt 50 ]; then
			echo "mem: TUI did not start (script pid $script_pid)" >&2
			exit 1
		fi
		sleep 0.1
	done
	sleep "$attached"

	row "$n" daemon "$daemon_pid"
	row "$n" tui "$tui_pid"

	kill "$tui_pid" 2>/dev/null || true
	wait "$script_pid" 2>/dev/null || true
	kill "$daemon_pid" 2>/dev/null || true
	wait "$daemon_pid" 2>/dev/null || true
	daemon_pid= script_pid= tui_pid=
	unset SEAGULL_STATE_DIR SEAGULL_DATA_DIR
}

printf '%-4s %-7s %8s %8s %8s %8s %8s %7s\n' N proc rss_kB hwm_kB anon_kB file_kB thp_kB threads
for n in "$@"; do
	run_case "$n"
done
