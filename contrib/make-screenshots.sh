#!/bin/sh
# Re-creates the screenshots in docs/assets (light and dark) from a local
# approk with demo data only.
#
#   contrib/make-screenshots.sh [output-directory]
#
# Needs Go, Node.js with Playwright (PLAYWRIGHT_MODULE, CHROME as for
# contrib/record-demo.sh) and ffmpeg (FFMPEG may name it). See
# contrib/demo-instance.sh for the instance.
set -eu

root="$(cd "$(dirname "$0")/.." && pwd)"
out="${1:-$root/docs/assets}"
. "$root/contrib/demo-instance.sh"

node "$root/contrib/make-screenshots.js" "$out"

# A palette of 256 colours keeps every screenshot small without a visible loss.
ffmpeg="${FFMPEG:-ffmpeg}"
for f in "$out"/*.png; do
	"$ffmpeg" -loglevel error -y -i "$f" \
		-vf "split[a][b];[a]palettegen=max_colors=256:stats_mode=full[p];[b][p]paletteuse=dither=none" "$work/quantized.png"
	cp "$work/quantized.png" "$f"
done
ls -l "$out"
