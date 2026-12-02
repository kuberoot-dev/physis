#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/../../.."
s=${1:?scene}; speed=${2:-1}; idle=${3:-3}
opts=(--font-family Menlo --font-size 16 --theme monokai --speed "$speed" --idle-time-limit "$idle" --fps-cap 10 --last-frame-duration 5)
agg "${opts[@]}" "out/live/$s.cast" "docs/img/live/$s.gif" >/dev/null 2>&1
t=$(mktemp -d)
agg "${opts[@]}" --select 100% "out/live/$s.cast" "$t/last.gif" >/dev/null 2>&1
magick "$t/last.gif[0]" "docs/img/live/$s.png"
rm -rf "$t"
ls -l "docs/img/live/$s.gif" "docs/img/live/$s.png" | awk '{print $5, $9}'
