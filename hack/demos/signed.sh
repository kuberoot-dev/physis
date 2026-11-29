#!/usr/bin/env bash
# Screencast: signed submissions under a mandate, receipts that name the signer, and SVIDs from physis-ca.
set -euo pipefail; cd "$(dirname "$0")/../.."; . hack/demos/lib.sh
P=$(k -n net-signed get problems -o name | grep '/signed-[0-9]' | tail -1 | cut -d/ -f2)
R=$(ls -t out/workshop/signed/receipt-signed-*.json | head -1)
probe() { k -n physis-system logs "$(k -n physis-system get pods -o name | grep "svid-probe-$1" | tail -1)"; }
say "A person's key signed a mandate that delegates to planner-bot"
show "k -n net-signed get mandate stand-person -o jsonpath='{.spec.principal} -> {.spec.delegates[0].name} {.spec.delegates[0].identity}{\"\\n\"}' | cut -c1-72"
say "Four problems under it; the scheduler runs with -require-signed"
show "k -n net-signed get problems -o custom-columns=NAME:.metadata.name,PHASE:.status.phase,WHY:.status.message | grep -v agent | sed 's/submission: //' | cut -c1-80"
say "Its receipt names the workload and the signer, and verifies offline"
show "k -n net-signed get receipt \$(k -n net-signed get problem $P -o jsonpath='{.status.result.receipt}') -o jsonpath='{.spec.workload}{\"\\n\"}{.spec.submitter}{\"\\n\"}' | cut -c1-78"
show "go run ./cmd/physis-submit verify -receipt $R | grep -o 'signature verifies'"
say "physis-ca issued an X.509-SVID; go-spiffe reads it from the agent's socket"
show "probe 1 | grep -o -E '^svid [^ ]+|notAfter [^ ]+|^bundle.*' | cut -c1-78"
say "A plain mesh client with that SVID fetches from another agent's SPIFFE listener; expecting another ID, it refuses"
show "probe 3 | grep -o '200 OK.*' | cut -c1-60"
show "probe 4 | grep -o 'unexpected ID.*' | cut -c1-60"
