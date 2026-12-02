#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/../../.."
s=${1:?scene}; speed=${2:-1}; idle=${3:-3}
opts=(--font-family "${LIVE_FONT:-DejaVu Sans Mono}" --font-size "${LIVE_FONT_SIZE:-16}" --theme monokai --speed "$speed" --idle-time-limit "$idle" --fps-cap "${LIVE_FPS:-10}" --last-frame-duration 5)
agg "${opts[@]}" "out/live/$s.cast" "docs/img/live/$s.gif" >/dev/null 2>&1
t=$(mktemp -d)
if [ -n "${LIVE_COLORS:-}" ]; then
  gifsicle -O3 --colors "$LIVE_COLORS" "docs/img/live/$s.gif" -o "$t/optimized.gif"
  mv "$t/optimized.gif" "docs/img/live/$s.gif"
fi
agg "${opts[@]}" --select 100% "out/live/$s.cast" "$t/last.gif" >/dev/null 2>&1
if command -v magick >/dev/null; then
  magick "$t/last.gif[0]" "docs/img/live/$s.png"
else
  convert "$t/last.gif[0]" "docs/img/live/$s.png"
fi
rm -rf "$t"
ls -l "docs/img/live/$s.gif" "docs/img/live/$s.png" | awk '{print $5, $9}'
