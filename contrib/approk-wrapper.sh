#!/bin/bash
# approk reference wrapper for the ssh executor.
#
# Install it as the forced command of approk's key in authorized_keys, e.g.
#   command="APPROK_WRAPPER_BASE=/var/lib/approk /usr/local/bin/approk-wrapper",no-pty,no-port-forwarding,no-agent-forwarding,no-X11-forwarding ssh-ed25519 AAAA...
#
# Protocol (stdin): a header, an empty line, then exactly <length> bytes.
#   APPROK 1
#   mode <prepare|run|test|revert|backup|precheck|dryrun|put|get|kill|status|cleanup>
#   run <run id>
#   part <file stem, e.g. part-id.run>
#   lang <bash|sh|python>
#   name <dir/name for put/get, file stem for kill>
#   env <NAME> <base64 value>        (repeatable)
#   length <bytes>
#
# Script output streams to stdout; the exit status of the script is the exit
# status of the session. Wrapper errors exit with 254 and a message on stderr.
set -u
umask 077

BASE="${APPROK_WRAPPER_BASE:-/var/lib/approk}"
MAX_SECONDS="${APPROK_WRAPPER_MAX_SECONDS:-3600}"
MAX_BYTES="${APPROK_WRAPPER_MAX_BYTES:-2097152}"
MAX_GET="${APPROK_WRAPPER_MAX_GET:-65536}"
KILL_GRACE="${APPROK_WRAPPER_KILL_GRACE:-10}"
# How long a kill waits for a start that has not come yet, in seconds. approk
# waits for the answer for its own kill grace plus 5 seconds.
START_WAIT=3

die() { echo "approk-wrapper: $*" >&2; exit 254; }
valid_name() { [[ ${#1} -le 128 && $1 =~ ^[A-Za-z0-9_-][A-Za-z0-9._-]*$ ]]; }
no_symlink() { [ ! -L "$1" ] || die "symlink refused: ${1#"$BASE"/}"; }

IFS= read -r magic || die "missing header"
[ "$magic" = "APPROK 1" ] || die "unsupported protocol"
mode="" run="" part="" lang="" name="" length=0
envs=()
while IFS= read -r line; do
	[ -z "$line" ] && break
	key=${line%% *}
	val=${line#* }
	case $key in
	mode) mode=$val ;;
	run) run=$val ;;
	part) part=$val ;;
	lang) lang=$val ;;
	name) name=$val ;;
	length) length=$val ;;
	env) envs+=("$val") ;;
	*) die "unknown header field" ;;
	esac
done

[[ $length =~ ^[0-9]+$ ]] || die "invalid length"
[ "$length" -le "$MAX_BYTES" ] || die "body too large"
valid_name "$run" || die "invalid run id"
[ -d "$BASE" ] || die "base directory missing"
no_symlink "$BASE"
wd="$BASE/$run"
no_symlink "$wd"

read_body() { # $1 = destination file
	head -c "$length" >"$1.tmp" || die "read failed"
	[ "$(wc -c <"$1.tmp")" -eq "$length" ] || die "short body"
	mv -f "$1.tmp" "$1"
}

# split_path sets TARGET to the checked file for $1 (dir/name); $2.. are
# the allowed directories. It runs in the main shell so die() really exits.
split_path() {
	local p=$1 d n ok=0
	shift
	d=${p%%/*}
	n=${p#*/}
	[ "$d/$n" = "$p" ] || die "invalid path"
	for a in "$@"; do [ "$d" = "$a" ] && ok=1; done
	[ $ok = 1 ] || die "invalid path"
	valid_name "$n" || die "invalid path"
	no_symlink "$wd/$d"
	no_symlink "$wd/$d/$n"
	TARGET="$wd/$d/$n"
}

case $mode in
prepare)
	for d in in out files code pids logs; do
		mkdir -p "$wd/$d" || die "mkdir failed"
		no_symlink "$wd/$d"
	done
	echo "$wd"
	;;
put)
	[ -d "$wd" ] || die "no work directory"
	split_path "$name" in files
	read_body "$TARGET"
	;;
get)
	[ -d "$wd" ] || die "no work directory"
	split_path "$name" out
	f=$TARGET
	[ -f "$f" ] || die "missing output"
	[ "$(wc -c <"$f")" -le "$MAX_GET" ] || die "output too large"
	cat "$f"
	;;
run | test | revert | backup | precheck | dryrun)
	[ -d "$wd" ] || die "no work directory"
	valid_name "$part" || die "invalid part"
	case $lang in
	bash) interp=bash ext=sh ;;
	sh) interp=sh ext=sh ;;
	python) interp=python3 ext=py ;;
	*) die "unsupported language" ;;
	esac
	code="$wd/code/$part.$ext"
	no_symlink "$code"
	read_body "$code"
	for e in "${envs[@]+"${envs[@]}"}"; do
		n=${e%% *}
		v64=${e#* }
		[[ $n =~ ^[A-Z_][A-Z0-9_]*$ ]] || die "invalid env name"
		case $n in PATH | IFS | ENV | BASH_ENV | SHELLOPTS | BASHOPTS | PS4 | HOME | LD_* | APPROK_WORKDIR | APPROK_OUT) die "env $n refused" ;; esac
		v=$(printf %s "$v64" | base64 -d && printf x) || die "invalid env value"
		export "$n=${v%x}"
	done
	export APPROK_WORKDIR="$wd" APPROK_OUT="$wd/out"
	log="$wd/logs/$part.log"
	pidf="$wd/pids/$part.pid"
	mark="$wd/pids/$part.kill"
	no_symlink "$log"
	no_symlink "$pidf"
	no_symlink "$pidf.tmp"
	no_symlink "$mark"
	rm -f "$pidf" # left behind by an attempt whose wrapper was killed
	: >"$log"
	cd "$wd" || die "cd failed"
	# New session: the script and all its children share one process group,
	# so a kill reaches everything. Output goes to a file, so the script
	# survives a dropped connection; tail streams it to approk.
	#
	# The leader of the session writes the pid file, then looks for the mark
	# of a kill, and only then becomes the script. A kill sets its mark first
	# and then reads the pid file, so at least one of them sees the other. A
	# mark counts only while the kill that set it still runs: approk starts
	# the next attempt with the same name after the kill has answered.
	# shellcheck disable=SC2016 # expanded by the inner bash
	setsid bash -c '
		pidf=$1 mark=$2
		shift 2
		if ! { echo "$$" >"$pidf.tmp" && mv -f "$pidf.tmp" "$pidf"; }; then
			echo "approk-wrapper: cannot write the pid file" >&2
			exit 254
		fi
		if [ -f "$mark" ]; then
			killer=$(cat "$mark" 2>/dev/null)
			if [[ $killer =~ ^[1-9][0-9]*$ ]] && kill -0 "$killer" 2>/dev/null; then
				# Only now: the kill takes a missing mark for the answer.
				rm -f "$mark"
				echo "approk-wrapper: killed before the start" >&2
				exit 254
			fi
			rm -f "$mark"
		fi
		exec "$@"
	' approk-wrapper "$pidf" "$mark" \
		timeout -k "$KILL_GRACE" "$MAX_SECONDS" "$interp" "$code" </dev/null >>"$log" 2>&1 &
	pid=$!
	tail -n +1 -s 0.1 --pid="$pid" -f "$log" &
	tailpid=$!
	wait "$pid"
	rc=$?
	wait "$tailpid" 2>/dev/null
	rm -f "$pidf" "$mark" # a kill that still waits sees that this step is over
	exit "$rc"
	;;
kill)
	valid_name "$name" || die "invalid name"
	[ -d "$wd/pids" ] || exit 0 # without it nothing runs and nothing can start
	no_symlink "$wd/pids"
	pidf="$wd/pids/$name.pid"
	mark="$wd/pids/$name.kill"
	no_symlink "$mark"
	no_symlink "$mark.tmp"
	my_mark() { [ "$(cat "$mark" 2>/dev/null)" = "$$" ]; }
	trap 'my_mark && rm -f "$mark"' EXIT
	# See the start of a script for the order. Without a mark (disk full) a
	# script that already runs is still killed.
	marked=""
	echo "$$" >"$mark.tmp" && mv -f "$mark.tmp" "$mark" && marked=1
	for _ in $(seq $((START_WAIT * 10))); do
		pid=$(cat "$pidf" 2>/dev/null)
		if [ -n "$pid" ]; then
			[[ $pid =~ ^[0-9]+$ ]] || die "invalid pid file"
			[ "$pid" -gt 1 ] || die "invalid pid file"
			if kill -TERM -- "-$pid" 2>/dev/null; then
				for _ in $(seq $((KILL_GRACE * 10))); do
					kill -0 -- "-$pid" 2>/dev/null || exit 0
					sleep 0.1
				done
				kill -KILL -- "-$pid" 2>/dev/null
				exit 0
			fi
		fi
		# The mark is gone: the start has seen it, or the step has ended.
		[ -n "$marked" ] && ! my_mark && exit 0
		sleep 0.1
	done
	# The step ended before this kill, or its start is still on the way. That
	# looks the same from here, so this is no confirmation; approk goes by the
	# exit status of the step.
	die "nothing to kill"
	;;
status)
	[ -d "$wd/pids" ] || { echo "no work directory"; exit 0; }
	running=""
	for f in "$wd"/pids/*.pid; do
		[ -f "$f" ] || continue
		pid=$(cat "$f")
		[[ $pid =~ ^[0-9]+$ ]] && kill -0 -- "-$pid" 2>/dev/null && running="$running $(basename "$f" .pid)"
	done
	if [ -n "$running" ]; then echo "running:$running"; else echo "no process running"; fi
	;;
cleanup)
	[ -d "$wd" ] || exit 0
	rm -rf -- "$wd"
	;;
*) die "invalid mode" ;;
esac
