#!/usr/bin/env bash
# Compares the identity transports (https, mptcp, quic, homa).
#
#   hack/transport-bench.sh                       one host, loopback
#   hack/transport-bench.sh --netem               one host, through a veth pair
#                                                 shaped by each profile below
#   hack/transport-bench.sh --netem "delay 25ms loss 1%"   one profile
#   hack/transport-bench.sh --serve HOST          server on HOST (an address of
#                                                 this machine), until killed
#   hack/transport-bench.sh --peer HOST           client against a --serve on HOST
#
# Arguments after -- go to the program (hack/transport-bench/main.go), for
# example: -- -size 67108864 -rounds 5
#
# Shaping needs Linux, iproute2 and root (or passwordless sudo). It does not
# touch the host's interfaces or its loopback: it creates a network
# namespace physis-tb joined to the host by a veth pair (10.199.0.1 and
# 10.199.0.2), runs the server inside it, and puts netem on both ends of the
# pair, so the delay applies in each direction. The trap removes the
# namespace on exit. On other systems the shaped part is skipped.
set -euo pipefail
cd "$(dirname "$0")/.."

PROFILES=("delay 1ms" "delay 25ms" "delay 25ms loss 1%" "delay 80ms loss 2%")
mode=local
netem=""
target=""
args=()
while [ $# -gt 0 ]; do
  case "$1" in
    --netem)
      netem=all
      if [ $# -gt 1 ] && [ "${2#-}" = "$2" ]; then PROFILES=("$2"); shift; fi
      ;;
    --serve) mode=serve; target=$2; shift ;;
    --peer) mode=peer; target=$2; shift ;;
    --) shift; args=("$@"); break ;;
    *) echo "unknown argument $1" >&2; exit 2 ;;
  esac
  shift
done

bin=$(mktemp -d)/transport-bench
go build -o "$bin" ./hack/transport-bench
PORT=7600

case $mode in
  serve) exec "$bin" -serve -host "$target" -port $PORT "${args[@]+"${args[@]}"}" ;;
  peer)
    echo "== $(hostname) -> $target"
    exec "$bin" -peer "$target" -port $PORT "${args[@]+"${args[@]}"}" ;;
esac

echo "== $(hostname), loopback, no shaping"
"$bin" "${args[@]+"${args[@]}"}"

[ -z "$netem" ] && exit 0
if [ "$(uname -s)" != Linux ] || ! command -v ip >/dev/null || ! command -v tc >/dev/null; then
  echo "== netem skipped: needs Linux with iproute2 (this is $(uname -s))"
  exit 0
fi
SUDO=""
[ "$(id -u)" -eq 0 ] || SUDO=sudo
if ! $SUDO -n true 2>/dev/null; then
  echo "== netem skipped: needs root or passwordless sudo"
  exit 0
fi
NS=physis-tb
server=""
cleanup() {
  [ -n "$server" ] && $SUDO kill "$server" 2>/dev/null || true
  $SUDO ip netns del $NS 2>/dev/null || true
}
trap cleanup EXIT
cleanup
$SUDO ip netns add $NS
$SUDO ip link add tb-host type veth peer name tb-ns
$SUDO ip link set tb-ns netns $NS
$SUDO ip addr add 10.199.0.1/30 dev tb-host
$SUDO ip link set tb-host up
$SUDO ip netns exec $NS ip addr add 10.199.0.2/30 dev tb-ns
$SUDO ip netns exec $NS ip link set tb-ns up
$SUDO ip netns exec $NS ip link set lo up
$SUDO ip netns exec $NS "$bin" -serve -host 10.199.0.2 -port $PORT -size $((8 << 20)) >/dev/null 2>&1 &
server=$!
sleep 1
for p in "${PROFILES[@]}"; do
  # shellcheck disable=SC2086 # the profile is a list of netem words
  $SUDO tc qdisc replace dev tb-host root netem $p
  # shellcheck disable=SC2086
  $SUDO ip netns exec $NS tc qdisc replace dev tb-ns root netem $p
  echo "== veth with netem: $p (each way)"
  "$bin" -peer 10.199.0.2 -port $PORT "${args[@]+"${args[@]}"}"
done
