#!/bin/sh
# Renders the PNG icons of the web UI from the two SVG sources in
# internal/server/static/. Needs rsvg-convert (librsvg). Run it after the
# SVGs change and commit the PNGs: the binary embeds them as they are.
#
#   icon.svg           browser favicon: the green "ok" on a transparent
#                      background. The PNG app icons get the opaque dark
#                      background #1f1f1f from rsvg-convert
#                      (purpose "any", opaque       -> icon-192.png, icon-512.png)
#   icon-maskable.svg  full-bleed icon on #1f1f1f, glyph inside the safe zone
#                      (purpose "maskable"          -> icon-maskable-512.png,
#                      iOS home screen, opaque      -> apple-touch-icon.png)
#
# It also renders the repository brand images that are derived from SVGs:
#
#   assets/icon.svg            copy of icon.svg, source of the favicons
#   assets/favicon-<n>.png     transparent favicons, 16, 32, 48, 180, 192, 512
#   assets/social-preview.png  1280x640 social preview from social-preview.svg
set -eu
root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$root/internal/server/static"
rsvg-convert -b "#1f1f1f" -w 192 -h 192 icon.svg -o icon-192.png
rsvg-convert -b "#1f1f1f" -w 512 -h 512 icon.svg -o icon-512.png
rsvg-convert -w 512 -h 512 icon-maskable.svg -o icon-maskable-512.png
rsvg-convert -w 180 -h 180 icon-maskable.svg -o apple-touch-icon.png

cd "$root/assets"
cp ../internal/server/static/icon.svg icon.svg
for size in 16 32 48 180 192 512; do
	rsvg-convert -w "$size" -h "$size" icon.svg -o "favicon-$size.png"
done
rsvg-convert -w 1280 -h 640 social-preview.svg -o social-preview.png
