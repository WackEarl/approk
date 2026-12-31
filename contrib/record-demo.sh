#!/bin/sh
# Re-records docs/assets/demo.gif and docs/assets/demo-decision.gif from a local
# approk with demo data only.
#
#   contrib/record-demo.sh [output-directory]
#
# Needs Go, Node.js with Playwright (PLAYWRIGHT_MODULE may point to a
# playwright or playwright-core installation), a Chromium or Chrome
# (CHROME may name the executable) and ffmpeg (FFMPEG may name it).
# See contrib/demo-instance.sh for the temporary instance.
set -eu

root="$(cd "$(dirname "$0")/.." && pwd)"
out="${1:-$root/docs/assets}"
. "$root/contrib/demo-instance.sh"
ffmpeg="${FFMPEG:-ffmpeg}"

node "$root/contrib/record-demo.js" "$work/frames"

# Two-pass palette encoding: a palette from all frames, then the GIF with
# difference frames so unchanged areas stay small.
for name in demo demo-decision; do
	"$ffmpeg" -loglevel error -y -framerate 10 -i "$work/frames/$name/f%04d.png" \
		-vf "scale=1000:-1:flags=lanczos,palettegen=max_colors=128:stats_mode=diff" "$work/palette.png"
	"$ffmpeg" -loglevel error -y -framerate 10 -i "$work/frames/$name/f%04d.png" -i "$work/palette.png" \
		-lavfi "scale=1000:-1:flags=lanczos[x];[x][1:v]paletteuse=dither=none:diff_mode=rectangle" \
		-loop 0 "$out/$name.gif"
	ls -l "$out/$name.gif"
done
