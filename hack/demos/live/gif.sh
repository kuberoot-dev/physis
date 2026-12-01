#!/usr/bin/env bash
# Renders out/live/<scene>.cast to docs/img/live/<scene>.gif and the final
# frame to <scene>.png.  usage: hack/demos/live/gif.sh <scene> [speed] [idle]
set -euo pipefail
cd "$(dirname "$0")/../../.."
s=${1:?scene}; speed=${2:-1}; idle=${3:-4}
agg --text-font-family Menlo --font-size 16 --theme monokai --speed "$speed" --idle-time-limit "$idle" \
  --last-frame-duration 5 out/live/$s.cast docs/img/live/$s.gif >/dev/null 2>&1
t=$(mktemp -d); magick docs/img/live/$s.gif -coalesce "$t/f-%04d.png"
cp "$(ls "$t"/f-*.png | tail -1)" docs/img/live/$s.png; rm -rf "$t"
ls -l docs/img/live/$s.gif docs/img/live/$s.png | awk '{print $5, $9}'
