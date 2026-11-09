#!/usr/bin/env bash
# Compares the identity transports (https, mptcp, quic, homa) on one host.
#
#   hack/transport-bench.sh                 loopback, no shaping
#   hack/transport-bench.sh --netem         loopback, then each profile below
#   hack/transport-bench.sh --netem "delay 25ms loss 1%"   one profile
#
# Extra arguments after -- go to the program (see hack/transport-bench/main.go),
# for example: -- -size 67108864 -rounds 5
#
# Shaping uses tc netem on the loopback interface and needs Linux and root
# (or sudo). It touches only "lo", and the trap removes the qdisc on exit.
# Nothing is shaped on other systems: the script runs the loopback pass and
# says why it skipped the rest.
set -euo pipefail
cd "$(dirname "$0")/.."

PROFILES=("delay 1ms" "delay 25ms" "delay 25ms loss 1%" "delay 80ms loss 2%")
netem=""
args=()
while [ $# -gt 0 ]; do
  case "$1" in
    --netem)
      netem=all
      if [ $# -gt 1 ] && [ "${2#-}" = "$2" ]; then PROFILES=("$2"); shift; fi
      ;;
    --) shift; args=("$@"); break ;;
    *) echo "unknown argument $1" >&2; exit 2 ;;
  esac
  shift
done

bin=$(mktemp -d)/transport-bench
go build -o "$bin" ./hack/transport-bench

echo "== loopback, no shaping"
"$bin" "${args[@]+"${args[@]}"}"

[ -z "$netem" ] && exit 0
if [ "$(uname -s)" != Linux ] || ! command -v tc >/dev/null; then
  echo "== netem skipped: needs Linux with tc (this is $(uname -s))"
  exit 0
fi
SUDO=""
[ "$(id -u)" -eq 0 ] || SUDO=sudo
if ! $SUDO -n true 2>/dev/null; then
  echo "== netem skipped: needs root or passwordless sudo"
  exit 0
fi
cleanup() { $SUDO tc qdisc del dev lo root 2>/dev/null || true; }
trap cleanup EXIT
for p in "${PROFILES[@]}"; do
  cleanup
  # shellcheck disable=SC2086 # the profile is a list of netem words
  $SUDO tc qdisc add dev lo root netem $p
  echo "== loopback with netem: $p (each way, so the round trip is twice the delay)"
  "$bin" -size $((8 << 20)) "${args[@]+"${args[@]}"}"
done
