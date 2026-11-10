#!/usr/bin/env bash
# Screencast: contact windows on a link, and location attested by round trips between servers.
set -euo pipefail; cd "$(dirname "$0")/../.."; . hack/demos/lib.sh
P=$(k -n net-move get problems --sort-by=.metadata.creationTimestamp -o name | grep win-2 | tail -1 | cut -d/ -f2)
say "The link fr-pl carried data only in two 10-second windows; the move was planned across both"
show "k -n net-move get problem $P -o jsonpath='{.status.plan.move.note}{\"\\n\"}' | fold -w 80"
show "grep -E 'window closed|win-2.*moved' results/net-windows-2026-11-10.txt | grep -v '^\\\$' | cut -c21-160"
say "Anchors on three servers of one Helsinki site measure who answers how fast"
show "grep -h 'answered in' results/attestation-workshop-check.txt out/workshop/attest.log 2>/dev/null | grep loc- | cut -c21-90 | sort -u | head -6"
show "k get attestations loc-fi-honest loc-ee-claim loc-de-claim"
say "Eighty kilometres of sea tell Estonia from Finland; the coast keeps Finland inconclusive"
show "grep -A4 -E '^loc-(fi|ee)' results/attestation-workshop-check.txt | cut -c1-80"
