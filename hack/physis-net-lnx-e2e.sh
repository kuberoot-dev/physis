#!/usr/bin/env bash
# End-to-end test of physis networking on two bare Linux machines, without
# Kubernetes: network namespaces stand in for pods, physis-cni is called the
# way a container runtime calls it (CNI_COMMAND and the configuration on
# stdin), and physis-netd reads the cluster from a YAML dump (-state-file)
# instead of the API server. Everything else is the real datapath: veths
# and routes, the WireGuard tunnel between the machines keyed by their
# identities, the nftables table with services and identity policy.
#
#   A=lnx1 B=lnx2 A_IP=... B_IP=... hack/physis-net-lnx-e2e.sh
#
# It checks: pod to pod across machines, a ClusterIP, a NodePort, an identity
# service that follows its identity to the other machine, a policy that
# refuses a peer under another jurisdiction and anonymous pods, a pod that
# forges a neighbour's address, CNI CHECK, GC and repeated DEL. It touches
# only its own namespaces (pnet-*), table (inet physis), device (physis-wg)
# and directories, and removes them at the end. The transcript is written to
# results/netd-lnx.txt (TUNNEL=userspace forces the in-process WireGuard).
set -uo pipefail
cd "$(dirname "$0")/.."
SSHCFG=${SSHCFG:-$HOME/.ssh/config.physis}
A=${A:-lnx1}; B=${B:-lnx2}
A_IP=${A_IP:-$(ssh -F "$SSHCFG" "$A" "ip -4 -o addr show scope global | awk '{print \$4}' | cut -d/ -f1 | head -1")}
B_IP=${B_IP:-$(ssh -F "$SSHCFG" "$B" "ip -4 -o addr show scope global | awk '{print \$4}' | cut -d/ -f1 | head -1")}
CLUSTER=10.200.0.0/16; A_CIDR=10.200.1.0/24; B_CIDR=10.200.2.0/24
D=/tmp/physis-net; DATA=/var/lib/physis-net-e2e; ST=/var/lib/physis-netd-e2e; RUN=/run/physis-netd-e2e
OUT=${OUT:-results/netd-lnx.txt}; W=out/netd/e2e
rm -rf "$W"; mkdir -p "$W" "$(dirname "$OUT")"
: > "$OUT"
log() { echo "$*" | tee -a "$OUT"; }
on() { local h=$1; shift; ssh -F "$SSHCFG" "$h" "$@"; }
fails=0
pass() { log "PASS $*"; }
fail() { log "FAIL $*"; fails=$((fails+1)); }

log "# physis-netd on two Linux machines, $(date -u +%FT%TZ)"
log "# A=$A ($A_IP, pods $A_CIDR)  B=$B ($B_IP, pods $B_CIDR)"
log "# $(on "$A" 'uname -sr; nft --version')"

echo "== build"
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -o out/netd/physis-netd ./cmd/physis-netd || exit 1
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -o out/netd/physis-cni ./cmd/physis-cni || exit 1
go build -o out/netd/physis-netd-host ./cmd/physis-netd || exit 1
for h in "$A" "$B"; do
  on "$h" "mkdir -p $D" && scp -q -F "$SSHCFG" out/netd/physis-netd out/netd/physis-cni "$h:$D/" || exit 1
  on "$h" "sysctl -n net.ipv4.ip_forward" > "$W/forward-$h"
  on "$h" "sudo sysctl -qw net.ipv4.ip_forward=1"
done

cleanup() {
  echo "== cleanup"
  for h in "$A" "$B"; do
    on "$h" "sudo pkill -f '[p]hysis-netd run' ; sudo pkill -f '[h]ttp.server 808' ; sleep 1
      for ns in \$(ip netns list | awk '/^pnet-/ {print \$1}'); do
        cid=\${ns#pnet-}
        printf '{\"cniVersion\":\"1.1.0\",\"name\":\"physis\",\"type\":\"physis-cni\",\"subnet\":\"10.200.0.0/24\",\"dataDir\":\"$DATA\"}' |
          sudo CNI_COMMAND=DEL CNI_CONTAINERID=\$cid CNI_NETNS=/var/run/netns/\$ns CNI_IFNAME=eth0 CNI_PATH=$D $D/physis-cni >/dev/null
        sudo ip netns del \$ns
      done
      sudo $D/physis-netd cleanup 2>/dev/null; sudo rm -rf $DATA $ST $RUN
      sudo sysctl -qw net.ipv4.ip_forward=$(cat "$W/forward-$h" 2>/dev/null || echo 0)" || true
  done
}
trap cleanup EXIT
cleanup >/dev/null 2>&1 # a fresh start: no pins, keys or attachments of an earlier run
for h in "$A" "$B"; do on "$h" "sudo sysctl -qw net.ipv4.ip_forward=1"; done

# conf SUBNET: the plugin's configuration, as the runtime passes it.
conf() { printf '{"cniVersion":"1.1.0","name":"physis","type":"physis-cni","subnet":"%s","dataDir":"%s","mtu":1420}' "$1" "$DATA"; }
# cni HOST COMMAND CID POD SUBNET: one plugin call; prints its output.
cni() {
  on "$1" "printf '%s' '$(conf "$5")' | sudo CNI_COMMAND=$2 CNI_CONTAINERID=$3 CNI_NETNS=/var/run/netns/pnet-$3 CNI_IFNAME=eth0 CNI_PATH=$D \
    CNI_ARGS='IgnoreUnknown=1;K8S_POD_NAMESPACE=demo;K8S_POD_NAME=$4;K8S_POD_UID=uid-$4' $D/physis-cni"
}
# pod HOST CID POD SUBNET [SERVE]: a namespace, an ADD, optionally an HTTP
# server on 8080 answering /who with the pod's name. Prints the address.
pod() {
  on "$1" "sudo ip netns add pnet-$2" || return 1
  local res; res=$(cni "$1" ADD "$2" "$3" "$4") || { log "ADD $3 failed: $res"; return 1; }
  echo "$res" > "$W/add-$3.json"
  if [ -n "${5:-}" ]; then
    on "$1" "sudo mkdir -p /tmp/pnet-$2 && echo $3 | sudo tee /tmp/pnet-$2/who >/dev/null &&
      sudo ip netns exec pnet-$2 setsid -f python3 -m http.server 8080 --directory /tmp/pnet-$2 >/dev/null 2>&1"
  fi
  python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["ips"][0]["address"].split("/")[0])' "$W/add-$3.json"
}
# get HOST CID URL [CURL-ARGS]: what the pod reads at URL (empty on failure).
get() { on "$1" "sudo ip netns exec pnet-$2 curl -s -m 3 $4 $3" 2>/dev/null; }
expect() { # DESC WANT HOST CID URL [ARGS]
  local got; got=$(get "$3" "$4" "$5" "${6:-}")
  if [ "$got" = "$2" ]; then pass "$1: got '$got'"; else fail "$1: want '$2', got '$got'"; fi
}
refused() { # DESC HOST CID URL [ARGS]
  local got; got=$(get "$2" "$3" "$4" "${5:-}")
  if [ -z "$got" ]; then pass "$1: refused"; else fail "$1: should be refused, got '$got'"; fi
}

echo "== identities"
claim() { out/netd/physis-netd-host claim -new -key "$W/$1.key" -namespace demo -serviceaccount "$2"; }
hexof() { out/netd/physis-netd-host identity -key "$W/$1.key" | awk '/publicKeyHex/ {print $2}'; }
idof() { out/netd/physis-netd-host identity -key "$W/$1.key" | awk '/^identity/ {print $2}'; }
claim web web > "$W/claim-web"; claim client-eu client > "$W/claim-client-eu"; claim client-uk default > "$W/claim-client-uk"
proof() { awk '/identity-proof/ {print $2}' "$W/claim-$1"; }
for k in web client-eu client-uk; do log "# identity $k: $(idof $k)"; done

echo "== pods"
WEB=$(pod "$A" web web-0 $A_CIDR serve) || exit 1
ANON=$(pod "$A" anon anon $A_CIDR serve) || exit 1
CEU=$(pod "$B" ceu client-eu $B_CIDR) || exit 1
CUK=$(pod "$B" cuk client-uk $B_CIDR) || exit 1
log "# pods: web-0 $WEB, anon $ANON (on $A); client-eu $CEU, client-uk $CUK (on $B)"
log "# CNI ADD result of web-0: $(cat "$W/add-web-0.json" | tr -d '\n ')"

# state POLICY WEBPOD WEBNODE WEBIP: the cluster dump both daemons read.
state() {
  local policy=$1 webpod=$2 webnode=$3 webip=$4 sliceip=${5:-$4}
  python3 - "$W" <<EOF | python3 hack/physis-net-lnx-state.py > "$W/state.yaml"
import json, os, sys
w = sys.argv[1]
def rd(p):
    return open(os.path.join(w, p)).read().strip() if os.path.exists(os.path.join(w, p)) else ""
def claim(k):
    return {"identity": "$(idof web)" if k == "web" else ("$(idof client-eu)" if k == "client-eu" else "$(idof client-uk)"),
            "proof": {"web": "$(proof web)", "client-eu": "$(proof client-eu)", "client-uk": "$(proof client-uk)"}[k]}
pol = '$policy' or None
print(json.dumps({"cluster": "$CLUSTER",
  "nodes": [{"name": "node-a", "podCIDR": "$A_CIDR", "ip": "$A_IP", "announcement": rd("announce-node-a")},
            {"name": "node-b", "podCIDR": "$B_CIDR", "ip": "$B_IP", "announcement": rd("announce-node-b")}],
  "pods": [{"name": "$webpod", "node": "$webnode", "ip": "$webip", "sa": "web", "claim": claim("web"), "policy": pol},
           {"name": "anon", "node": "node-a", "ip": "$ANON"},
           {"name": "client-eu", "node": "node-b", "ip": "$CEU", "sa": "client", "claim": claim("client-eu")},
           {"name": "client-uk", "node": "node-b", "ip": "$CUK", "claim": claim("client-uk")}],
  "substrates": [{"name": "web-eu", "zone": "DE", "jurisdiction": "EU", "publicKeyHex": "$(hexof web)"},
                 {"name": "client-eu", "zone": "FR", "jurisdiction": "EU", "publicKeyHex": "$(hexof client-eu)"},
                 {"name": "client-uk", "zone": "GB", "jurisdiction": "UK", "publicKeyHex": "$(hexof client-uk)"}],
  "links": [{"name": "de-fr", "from": "DE", "to": "FR", "pathJurisdictions": ["EU"]},
            {"name": "de-gb", "from": "DE", "to": "GB", "pathJurisdictions": ["EU", "UK"]}],
  "services": [{"name": "web", "clusterIP": "10.201.0.20", "port": 80, "targetPort": 8080, "endpoints": ["$sliceip"]},
               {"name": "web-id", "clusterIP": "10.201.0.21", "port": 80, "targetPort": 8080, "identity": "$(idof web)"},
               {"name": "anon-np", "clusterIP": "10.201.0.22", "port": 80, "targetPort": 8080, "nodePort": 30081, "endpoints": ["$ANON"]}]}))
EOF
  for h in "$A" "$B"; do scp -q -F "$SSHCFG" "$W/state.yaml" "$h:$D/state.yaml.new" && on "$h" "mv $D/state.yaml.new $D/state.yaml"; done
}
netd() { # HOST NODE IP [ARGS]: the daemon, in the background
  on "$1" "sudo setsid -f $D/physis-netd run -node $2 -node-ip $3 -cluster-cidr $CLUSTER -state-file $D/state.yaml \
    -announce-out $D/announce -state $ST -data $DATA -cni-conf-dir '' -run $RUN -resync 2s -tunnel ${TUNNEL:-auto} ${4:-} > $D/netd.log 2>&1"
}

echo "== announcements"
state "" web-0 node-a "$WEB"
on "$A" "sudo $D/physis-netd run -once -node node-a -node-ip $A_IP -cluster-cidr $CLUSTER -state-file $D/state.yaml -announce-out $D/announce -state $ST -data $DATA -cni-conf-dir '' -run $RUN" 2>&1 | tail -3
on "$B" "sudo $D/physis-netd run -once -node node-b -node-ip $B_IP -cluster-cidr $CLUSTER -state-file $D/state.yaml -announce-out $D/announce -state $ST -data $DATA -cni-conf-dir '' -run $RUN" 2>&1 | tail -3
on "$A" "cat $D/announce" > "$W/announce-node-a"; on "$B" "cat $D/announce" > "$W/announce-node-b"
log "# node-a: $(on "$A" "sudo $D/physis-netd identity -key $ST/node.key | tr '\n' ' '")"
log "# node-b: $(on "$B" "sudo $D/physis-netd identity -key $ST/node.key | tr '\n' ' '")"

echo "== daemons"
state "" web-0 node-a "$WEB"
netd "$A" node-a "$A_IP"; netd "$B" node-b "$B_IP"
sleep 6
log "# tunnel on $A: $(on "$A" "grep -h 'tunnel ' $D/netd.log | head -2 | tr '\n' ' '")"

log ""; log "## 1. no policy"
expect "pod to pod across machines (client-eu on $B -> web-0 on $A)" web-0 "$B" ceu "http://$WEB:8080/who"
expect "ClusterIP 10.201.0.20 (EndpointSlice) from $B" web-0 "$B" ceu "http://10.201.0.20/who"
expect "identity service 10.201.0.21 from $B" web-0 "$B" ceu "http://10.201.0.21/who"
expect "identity service from client-uk (no policy yet)" web-0 "$B" cuk "http://10.201.0.21/who"
got=$(on "$B" "curl -s -m 3 http://$A_IP:30081/who"); [ "$got" = anon ] && pass "NodePort $A_IP:30081 from host $B: got '$got'" || fail "NodePort: got '$got'"
if [ "${TUNNEL:-auto}" = userspace ]; then
  # wireguard-go runs inside physis-netd with no control socket, so wg(8)
  # cannot see it; the device is a TUN.
  on "$A" "ip -d link show physis-wg" | sed 's/^/    /' >> "$OUT"
  on "$A" "ip -d link show physis-wg" | grep -q tun && pass "the tunnel is a TUN device served by wireguard-go in physis-netd" || fail "no TUN tunnel"
else
  on "$A" "sudo wg show physis-wg" | sed 's/^/    /' | tee -a "$OUT" >/dev/null
  on "$A" "sudo wg show physis-wg latest-handshakes" | awk '{ if ($2 > 0) ok=1 } END { exit !ok }' && pass "WireGuard handshake between the machines" || fail "no WireGuard handshake"
fi

log ""; log "## 2. web's identity under policy {\"jurisdictions\":[\"EU\"]}"
state '{"jurisdictions":["EU"]}' web-0 node-a "$WEB"; sleep 5
expect "EU client admitted" web-0 "$B" ceu "http://10.201.0.21/who"
refused "UK client refused (jurisdiction UK)" "$B" cuk "http://10.201.0.21/who"
refused "UK client refused on the pod address too" "$B" cuk "http://$WEB:8080/who"
refused "anonymous pod refused (same machine)" "$A" anon "http://$WEB:8080/who"
on "$B" "sudo nft list chain inet physis \$(sudo nft list table inet physis | awk '/chain in-/ {print \$2; exit}')" | sed 's/^/    /' >> "$OUT"
# A pod forging its neighbour's address: client-uk sends as client-eu.
on "$B" "sudo ip netns exec pnet-cuk ip addr add $CEU/32 dev eth0"
before=$(on "$B" "sudo nft list chain inet physis pod-sources" | awk '/counter/ {for(i=1;i<=NF;i++) if ($i=="packets") print $(i+1)}')
refused "client-uk forging client-eu's address" "$B" cuk "http://10.201.0.21/who" "--interface $CEU"
after=$(on "$B" "sudo nft list chain inet physis pod-sources" | awk '/counter/ {for(i=1;i<=NF;i++) if ($i=="packets") print $(i+1)}')
[ "${after:-0}" -gt "${before:-0}" ] && pass "forged packets dropped at the source check ($before -> $after)" || fail "source check counter $before -> $after"
on "$B" "sudo ip netns exec pnet-cuk ip addr del $CEU/32 dev eth0"

log ""; log "## 3. the identity moves: web-0 on $A goes, web-1 on $B takes the identity"
cni "$A" DEL web web-0 $A_CIDR >/dev/null && on "$A" "sudo ip netns del pnet-web"
WEB1=$(pod "$B" web1 web-1 $B_CIDR serve) || exit 1
log "# web-1 $WEB1 on $B"
# The EndpointSlice of "web" stays at web-0's address, as if its controller
# had not caught up: only the identity service follows the identity.
state '{"jurisdictions":["EU"]}' web-1 node-b "$WEB1" "$WEB"; sleep 5
expect "identity service 10.201.0.21 follows the identity to $B" web-1 "$B" ceu "http://10.201.0.21/who"
refused "from $A's anonymous pod it is refused by the policy that moved with it" "$A" anon "http://10.201.0.21/who"
refused "UK client still refused" "$B" cuk "http://10.201.0.21/who"
refused "ClusterIP 10.201.0.20 still points at the old address (its EndpointSlice did not move)" "$B" ceu "http://10.201.0.20/who"

log ""; log "## 4. CNI CHECK, GC, DEL"
r=$(cni "$B" CHECK ceu client-eu $B_CIDR 2>&1) && pass "CHECK client-eu" || fail "CHECK client-eu: $r"
veth=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["interfaces"][0]["name"])' "$W/add-client-eu.json")
on "$B" "sudo ip link del $veth"
r=$(cni "$B" CHECK ceu client-eu $B_CIDR 2>&1) && fail "CHECK passed with the veth gone" || pass "CHECK fails when the host side is gone: $(echo "$r" | tr -d '\n' | cut -c1-120)"
gcconf=$(printf '{"cniVersion":"1.1.0","name":"physis","type":"physis-cni","subnet":"%s","dataDir":"%s","cni.dev/valid-attachments":[{"containerID":"cuk","ifname":"eth0"},{"containerID":"web1","ifname":"eth0"}]}' $B_CIDR $DATA)
on "$B" "printf '%s' '$gcconf' | sudo CNI_COMMAND=GC CNI_PATH=$D $D/physis-cni" && left=$(on "$B" "sudo ls $DATA/ipam/ips | tr '\n' ' '")
log "# after GC on $B (client-eu not valid): addresses in use: $left"
case "$left" in *"$CEU "*) fail "GC kept client-eu's address" ;; *) pass "GC released client-eu's address" ;; esac
cni "$B" DEL ceu client-eu $B_CIDR >/dev/null && cni "$B" DEL ceu client-eu $B_CIDR >/dev/null && pass "DEL twice" || fail "repeated DEL"
r=$(printf '{"cniVersion":"0.4.0","name":"physis","type":"physis-cni","subnet":"10.200.2.0/24"}' | on "$B" "sudo CNI_COMMAND=VERSION $D/physis-cni")
log "# VERSION: $r"

log ""; log "## rules on $B"
on "$B" "sudo nft list table inet physis" | sed 's/^/    /' >> "$OUT"
log "## status on $B"
on "$B" "sudo cat $RUN/status.json" | sed 's/^/    /' >> "$OUT"
log "## daemon log on $A"
on "$A" "cat $D/netd.log" | sed 's/^/    /' >> "$OUT"
log ""
log "# $fails failure(s)"
exit $fails
