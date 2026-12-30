# Sourced by record-demo.sh and make-screenshots.sh. Starts a temporary approk
# on 127.0.0.1 with demo data only (user Robin, bots atlas and nova) and
# removes everything again on exit. The caller sets $root to the repository.
#
# DEMO_PORT        port to listen on (default 18195)
# DEMO_UNCONFINED  true: run the demo scripts on a host without Landlock
# DEMO_BINARY      an approk binary to use instead of building one
port="${DEMO_PORT:-18195}"
url="http://127.0.0.1:$port"
work="$(mktemp -d)"
pid=""
cleanup() {
	if [ -n "$pid" ]; then
		kill "$pid" 2>/dev/null || true
		wait "$pid" 2>/dev/null || true
	fi
	rm -rf "$work"
}
trap cleanup EXIT INT TERM

mkdir -p "$work/actions" "$work/data" "$work/archive"
cat > "$work/config.yaml" <<CONFIG
server:
  listen: "127.0.0.1:$port"
  base_url: "$url"
paths:
  data: $work/data
  actions: $work/actions
  archive: $work/archive
approvals:
  ttl: 72h
executors:
  local:
    type: script
    allow_adhoc: true
sandbox:
  allow_unconfined: ${DEMO_UNCONFINED:-false}
CONFIG

cat > "$work/actions/deploy-status-page.yaml" <<'ACTION'
id: deploy-status-page
title: Deploy the status page
description: Builds the status page and publishes it to the web server.
group: maintenance
approval: required
parts:
  - id: build
    title: Build the status page
    purpose: Generate the static pages from the current data
    category: safe
    executor: local
    language: bash
    timeout: 60s
    code: |
      # --- Build ---
      echo "building status page"
      sleep 1
      echo "rendered 12 pages"
      sleep 1
      echo "build finished in 2.1s"
  - id: publish
    title: Publish the status page
    purpose: Copy the generated pages to the web server
    category: reversible
    executor: local
    language: bash
    timeout: 60s
    code: |
      # --- Publish ---
      echo "publishing to the web server"
      sleep 1
      echo "uploaded 12 files"
      sleep 1
      echo "status page is live"
    test:
      run: |
        echo "status page answers with 200"
    revert:
      run: |
        # --- Restore previous version ---
        echo "restored the previous version"
      test:
        run: |
          echo "previous version is live"
ACTION

cat > "$work/actions/set-log-level.yaml" <<'ACTION'
id: set-log-level
title: Set the log level of a service
description: Sets the log level of the demo service and restarts it.
group: maintenance
approval: required
params:
  - name: log_level
    type: choice
    values: [debug, info, warn, error]
    required: true
parts:
  - id: set-value
    title: Set the configuration value
    purpose: Change log_level in the configuration file
    category: reversible
    executor: local
    language: bash
    timeout: 30s
    code: |
      # --- Set new value ---
      echo "log_level=${APPROK_PARAM_LOG_LEVEL}"
    test:
      run: |
        echo "configuration has the new value"
    revert:
      run: |
        echo "restored the previous value"
      test:
        run: |
          echo "previous value is back"
ACTION

if [ -n "${DEMO_BINARY:-}" ]; then
	cp "$DEMO_BINARY" "$work/approk"
else
	(cd "$root" && go build -o "$work/approk" ./cmd/approk)
fi
umask 077
printf '%s' 'demo-password-for-recording' > "$work/password"
printf '%s' 'demo-password-for-recording' | "$work/approk" -config "$work/config.yaml" user add Robin admin >/dev/null
for bot in atlas nova; do
	"$work/approk" -config "$work/config.yaml" client add "$bot" --actions deploy-status-page,set-log-level > "$work/token.out"
	grep -o 'apk_[0-9a-f]*_[0-9a-f]*' "$work/token.out" | head -n 1 > "$work/$bot.token"
done
umask 022

"$work/approk" -config "$work/config.yaml" serve > "$work/server.log" 2>&1 &
pid=$!
i=0
until curl -fsS -o /dev/null "$url/login" 2>/dev/null; do
	i=$((i + 1))
	if [ "$i" -gt 100 ]; then
		echo "approk did not start" >&2
		cat "$work/server.log" >&2
		exit 1
	fi
	sleep 0.2
done

export DEMO_URL="$url" DEMO_USER=Robin DEMO_PASSWORD_FILE="$work/password" \
	DEMO_TOKEN_FILE="$work/atlas.token" DEMO_SECOND_TOKEN_FILE="$work/nova.token"
