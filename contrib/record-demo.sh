#!/bin/sh
# Re-records docs/assets/demo.gif from a local approk with demo data only.
#
#   contrib/record-demo.sh [output.gif]
#
# Needs Go, Node.js with Playwright (PLAYWRIGHT_MODULE may point to a
# playwright or playwright-core installation), a Chromium or Chrome
# (CHROME may name the executable) and ffmpeg. Everything else lives in a
# temporary directory that is removed afterwards: the approk binary, a
# configuration that listens on 127.0.0.1 only, the demo actions, a demo
# approver and a demo client. No existing configuration or data is used.
set -eu

root="$(cd "$(dirname "$0")/.." && pwd)"
out="${1:-$root/docs/assets/demo.gif}"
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

(cd "$root" && go build -o "$work/approk" ./cmd/approk)
umask 077
printf '%s' 'demo-password-for-recording' > "$work/password"
printf '%s' 'demo-password-for-recording' | "$work/approk" -config "$work/config.yaml" user add demo-admin admin >/dev/null
"$work/approk" -config "$work/config.yaml" client add demo-bot --actions deploy-status-page > "$work/token.out"
grep -o 'apk_[0-9a-f]*_[0-9a-f]*' "$work/token.out" | head -n 1 > "$work/token"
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

DEMO_URL="$url" DEMO_TOKEN_FILE="$work/token" DEMO_USER=demo-admin DEMO_PASSWORD_FILE="$work/password" \
	node "$root/contrib/record-demo.js" "$work/frames"

# Two-pass palette encoding: a palette from all frames, then the GIF with
# difference frames so unchanged areas stay small.
ffmpeg -loglevel error -y -framerate 10 -i "$work/frames/f%04d.png" \
	-vf "scale=1000:-1:flags=lanczos,palettegen=max_colors=128:stats_mode=diff" "$work/palette.png"
ffmpeg -loglevel error -y -framerate 10 -i "$work/frames/f%04d.png" -i "$work/palette.png" \
	-lavfi "scale=1000:-1:flags=lanczos[x];[x][1:v]paletteuse=dither=none:diff_mode=rectangle" \
	-loop 0 "$out"
ls -l "$out"
