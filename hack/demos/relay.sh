#!/usr/bin/env bash
# Screencast: sealed store-and-forward through the mailbox, and a large move from a holder that accepts no connections.
set -euo pipefail; cd "$(dirname "$0")/../.."; . hack/demos/lib.sh
P=$(k -n net-move get problems --sort-by=.metadata.creationTimestamp -o name | grep relay-1 | tail -1 | cut -d/ -f2)
say "Two agents with no open port: each publishes only api-relay and a prekey signed by its identity"
show "k get substrate relay-a relay-b -o custom-columns=NAME:.metadata.name,ZONE:.spec.zone,ENDPOINTS:.status.endpoints[*].transport,PREKEY:.status.prekeys[0].id"
say "B was away while A sent 6 MiB: 24 Message objects waited for it, sealed to B's prekey"
show "grep '^m-' results/net-relay-2026-11-10.txt | awk '{print \$1, \$2, \"prekey\", \$4, \"expires\", \$5}' | head -4"
show "grep -E 'received|delivered' results/net-relay-2026-11-10.txt | cut -c21-90"
say "64 MiB moved as a plan step from a relay-only holder, which was killed in the middle and came back"
show "k -n net-move get problem $P -o jsonpath='{.status.plan.move.fromSubstrate} -> {.status.plan.move.toSubstrate}, {.status.result.moveBytes} bytes in {.status.result.moveSeconds}s via {.status.result.moveVia}{\"\\n\"}'"
show "k -n net-move get receipt \$(k -n net-move get problem $P -o jsonpath='{.status.result.receipt}') -o jsonpath='move: via={.spec.move.via} retries={.spec.move.retries}{\"\\n\"}return: to holder, {.spec.return.bytes} bytes, via={.spec.return.via}{\"\\n\"}'"
say "Nothing is left in the mailbox once the progress reports expire"
show "k -n physis-system get messages --no-headers 2>/dev/null | wc -l"
