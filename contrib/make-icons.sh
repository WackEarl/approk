#!/bin/sh
# Renders the PNG icons of the web UI from the two SVG sources in
# internal/server/static/. Needs rsvg-convert (librsvg). Run it after the
# SVGs change and commit the PNGs: the binary embeds them as they are.
#
#   icon.svg           rounded icon, purpose "any"  -> icon-192.png, icon-512.png
#   icon-maskable.svg  full-bleed icon, glyph inside the safe zone
#                      (purpose "maskable"          -> icon-maskable-512.png,
#                      iOS home screen, opaque      -> apple-touch-icon.png)
set -eu
cd "$(dirname "$0")/../internal/server/static"
rsvg-convert -w 192 -h 192 icon.svg -o icon-192.png
rsvg-convert -w 512 -h 512 icon.svg -o icon-512.png
rsvg-convert -w 512 -h 512 icon-maskable.svg -o icon-maskable-512.png
rsvg-convert -w 180 -h 180 icon-maskable.svg -o apple-touch-icon.png
