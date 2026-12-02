#!/usr/bin/env bash
# Records one live scene: asciinema (100x30) -> agg GIF, and a PNG of the
# final frame.  usage: hack/demos/live/rec.sh <scene> [speed]
set -euo pipefail
cd "$(dirname "$0")/../../.."
s=${1:?scene}; speed=${2:-1}
export SCENE=$s
mkdir -p out/live docs/img/live
asciinema rec --overwrite --headless --window-size 100x30 -c "bash hack/demos/live/$s.sh" out/live/$s.cast
hack/demos/live/gif.sh "$s" "$speed"
