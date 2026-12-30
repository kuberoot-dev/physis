#!/usr/bin/env bash
# The tree that is published: the repository of the catalog with files in the
# place of symlinks, which an OCI artifact of flux does not carry, and with our
# images pinned.
#
#   stage.sh <directory> [release [digests]]
#
# release: the tag of our images, dev when omitted. digests: a file with lines
# "<image name> sha256:...", which pins each image by digest as well.
set -euo pipefail
out=${1:?usage: stage.sh <directory> [release [digests]]}
release=${2:-dev}
digests=${3:-}
root=$(cd "$(dirname "$0")/.." && pwd)

[ ! -e "$out/physis" ] || { echo "$out/physis exists already" >&2; exit 1; }
mkdir -p "$out"
cp -RL "$root/repos/physis" "$out/physis"

while IFS= read -r tag; do
	name=$(basename "$tag" .tag)
	ref="ghcr.io/kuberoot-dev/physis-$name:$release"
	if [ -n "$digests" ]; then
		digest=$(awk -v n="physis-$name" '$1 == n {print $2}' "$digests")
		[[ $digest == sha256:* ]] || { echo "no digest of physis-$name in $digests" >&2; exit 1; }
		ref="$ref@$digest"
	fi
	echo "$ref" >"$tag"
	echo "$ref"
done < <(find "$out/physis" -path '*/images/*.tag' | sort)
