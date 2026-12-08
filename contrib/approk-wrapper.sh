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
	no_symlink "$log"
	no_symlink "$pidf"
	: >"$log"
	cd "$wd" || die "cd failed"
	# New session: the script and all its children share one process group,
	# so a kill reaches everything. Output goes to a file, so the script
	# survives a dropped connection; tail streams it to approk.
	setsid timeout -k "$KILL_GRACE" "$MAX_SECONDS" "$interp" "$code" </dev/null >>"$log" 2>&1 &
	pid=$!
	echo "$pid" >"$pidf"
	tail -n +1 -s 0.1 --pid="$pid" -f "$log" &
	tailpid=$!
	wait "$pid"
	rc=$?
	wait "$tailpid" 2>/dev/null
	rm -f "$pidf"
	exit "$rc"
	;;
kill)
	valid_name "$name" || die "invalid name"
	pidf="$wd/pids/$name.pid"
	[ -f "$pidf" ] || exit 0
	pid=$(cat "$pidf")
	[[ $pid =~ ^[0-9]+$ ]] || die "invalid pid file"
	[ "$pid" -gt 1 ] || die "invalid pid file"
	kill -TERM -- "-$pid" 2>/dev/null || exit 0
	for _ in $(seq $((KILL_GRACE * 10))); do
		kill -0 -- "-$pid" 2>/dev/null || exit 0
		sleep 0.1
	done
	kill -KILL -- "-$pid" 2>/dev/null
	exit 0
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
