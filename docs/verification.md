# How the article was checked

This is the record of how the claims in `docs/article.ru.md` were verified,
what was found wrong and what could not be checked automatically. It is meant
to be repeatable: the scripts named here run again on any machine.

## 1. Every claim, line by line

The article was split into three parts, and each part was checked
independently of the authors' reasoning:

| Part | What was checked | Claims checked | Corrections |
|---|---|---|---|
| Sections 1–3 (forces, economics, people and trust) | every external fact, number, date and attribution, against the cited source, fetched | about 80 | about 30 |
| Sections 4–6 (principles, Kubernetes audit, design) | every statement about Kubernetes and other systems against official documentation; every statement about the prototype against the code | about 80 | about 17 |
| Sections 7–11 (prototype, evaluation, conformance, limitations) | every number and table cell against `results/` and the code, recomputing derived percentages; the models table regenerated from code and diffed | about 240 | about 19 |

The corrections are in the history of `docs/article.ru.md` (commits named
"fix facts found by the review of sections ..."). The main kinds of error
found, so that a reader knows what to watch for in work like this:

- a figure attributed to the wrong scope (Borg's machines, the Aslan transport
  energy figure, the Kubernetes scaling limits);
- a citation that did not say what the text said (IFTF 2036 themes, the Data
  Act, Homa, ADRS, the Vaire and Loihi figures, a 740 W/W cryogenic factor);
- an overstatement of the prototype (a DRA bridge and a hierarchical planner
  that exist only in the design; "6405 runs" that are 6405 calibration
  records; a deadline miss reported as none);
- numbers derived wrongly (a "thousands of times" that is a million; savings
  of 2–40× reported as orders of magnitude).

Where the prototype claimed something it did not test, a test was added: the
carbon of moved data (`pkg/plan/plan_test.go`).

## 2. Every link

`hack/check-references.py` fetches every URL in `docs/references.md` and
writes `results/references-check.tsv` (status and page title). On the last
run 83 of 90 URLs answered directly. The rest:

| Key | Why not directly | How it was checked |
|---|---|---|
| gartner2026 | the site refuses automated clients (403) | opened in a browser on 8 Nov 2026: the release title matches the text ($6.37 trillion, +14.2%) |
| suncatcher (fierce-network) | 403 to automated clients | opened in a browser: Starcloud-1 with an NVIDIA H100; Suncatcher's "two prototype satellites by early 2027" |
| metamaterial2026 (Wiley) | 403 to automated clients | opened in a browser: Yin, Mei, Chen, *Advanced Materials* 2026, "mechanical analog-to-digital conversion ... FPGA-like logic operations"; DOI also confirmed through Crossref |
| iftf2036, iftf2025 | iftf.org did not answer from our network on the last run | the pages were fetched on 8 Nov 2026 and checked for the cited statements ("Discernment", "The Future of Scientific Knowledge", "Four Cultures of AI", "What We Choose Next", "The Human Verification Crisis") |
| ipcc2014 (NREL link) | nrel.gov did not answer from our network | the factors are checked against the primary instead, IPCC AR5 WGIII Annex III, Table A.III.2 (fetched from ipcc.ch); see below |

Sources that could not be verified were replaced or removed rather than kept:
a Forbes article (403, no reachable copy), a Coinbase page (403, superseded by
the Linux Foundation announcement), an AI-written page about Cortical Labs,
and a Neowin page behind a bot check.

## 3. Numbers that feed the model

- **Life-cycle emission factors** (`pkg/grid/fetch.go`) were compared with
  Table A.III.2 of the IPCC Annex III: coal 820, gas 490, biomass 230,
  geothermal 38, hydro 24, nuclear 12, utility PV 48, offshore wind 12 match.
  Onshore wind is 11 in the table and 11.5 in the code — a transcription slip,
  kept so that the published results reproduce, and noted in the code and the
  references; it moves intensities by at most 0.5 g/kWh.
- **Device parameters** carry their provenance in the code
  (`measured`, `ref:<key>` or `assumption`); the models table in the article is
  generated from it (`go run ./cmd/physis-models`). Labels were corrected
  in the check: the adiabatic energy per operation is an assumption, with only
  the 30% saving taken from the source. The 4 K cryogenic factor of 740 W/W was
  first relabelled as an assumption, then restored to its source when a later
  check found the figure in the SPIE abstract.
- **Results** in sections 8–9 are recomputed from the files in `results/`.

## 4. Behaviour

The prototype's claims about itself are checked by the conformance suite
(`docs/conformance.md`) on four stands, by unit tests (`go test ./...`), and by
network-cut experiments with their raw data in `results/partition-*`. The
conformance runs found bugs that are described in the article; each was fixed
and the suite run again.

## 5. A last pass over late edits

Text added or rewritten after the three reviews (the multi-node stands, new
references, the corrections themselves) was checked once more, independently:
about 95 claims, 18 corrections — among them two experiments credited to the
wrong cluster size, an out-of-date count of bugs, a reversed statement about
lenders, a wrong alpha release of nftables, and the cryogenic factor above.

The anniversary of the IFTF forecast was dropped: IFTF's own page speaks of
the "50th year of this program" in 2025, other sources date the forecast to
1978, and the article does not need the number.

## 6. The pass over the second round of additions

The text added with the five architectures, the DRA bridge, the hierarchy,
the device core, the agent layer, identity networking, the container-free
node, the figures and sections 12 and 13 was checked independently again:
about 95 claims, 13 corrections. The most important one: the article said the
planner never chooses the GPU unless asked, while its own screencast shows it
choosing the GPU at target 1.0 — the uncorrected models make the GPU look
cheaper, which is exactly what receipt corrections are for. Others: the
models table lacked the five new rows; the count of emulated physics was
stale; a claim that Cozystack GPUs would become substrates "without new work"
overstated both the bridge and Cozystack's use of DRA; a GPU throughput figure
came from a measurement not in `results/` (now `hack/gpu-benchmark.py` and
`results/gpu-throughput-benchmark.txt`); the MX source speaks of 4-bit
weights, not 4-bit everything; one server name could not be tied to the data
and was dropped.

## 7. Reproduction from scratch

All simulations were run again from a clean copy of the repository in the
workshop cluster's builder pod (AMD EPYC 9454P, Linux, Go 1.26) instead of the
laptop (Apple M4, macOS). With the published calibration, every table of the
four experiments for both quarters matched the published files byte for byte;
the summary files differed only below one part in a billion (floating-point
differences between arm64 and amd64). A fresh calibration on the EPYC (9429
records) and the main experiment with it are in `results/repro/`: the baseline
became about 1.5 times more expensive because the server core is slower on
these tasks, and physis's savings grew (Q3: energy -93%, carbon -94%, against
-90% and -91% published), so the published figures are the conservative ones.

## 8. Language passes

Two editorial passes for publication (calques, terminology, connected prose,
fewer colon and dash constructions: from 173 sentences with a colon to about
40) were checked by script against the text before them: the multisets of
numbers, citation keys, backtick spans, the tables, headings, image links and
the bibliography are identical.

## 9. Every feature on the servers

The features first checked on the laptop stand were run again on the
four-node kuberoot cluster with the current code and all twenty emulated
substrates (conformance 17/17), and on the container-free node with all
twenty (17/17). Hierarchy, the DRA bridge, identity transfer between nodes,
MCP and a live network cut were each run there and recorded as screencasts
from the live systems (`hack/demos/`, `docs/img/demo-*.gif`). This round
found two real defects that the laptop had hidden: lease renewals were
rejected by the API server (nanoseconds where a MicroTime is required) and
could be starved by a slow reconcile, and the Helm chart shipped a stale
calibration, so the new physics were alive but never planned. Both are
fixed, with tests.

## 10. The network features on the servers

The network features added after the article's first version (the relay
with sealing, prekeys and store-and-forward, data moves as plan steps with
chunks, streams, replicas and returns, signed submissions, SPIFFE, the
mailbox policy, contact windows, location attestation, transports by
context, and the pod network of physis-netd) had run only in unit and
end-to-end tests on one machine and on two Linux VMs. On 10 November 2026
they were run on the workshop servers; `docs/network.md`, "What ran on the
servers", has the details and `results/net-*.txt`, `results/attestation-workshop-*`
and `results/netd-kuberoot.txt` the raw transcripts.

- **Conformance.** The four-node kuberoot cluster (all four VMs on one
  server, ws4; the others had no memory left) ran the suite 17/17 with
  the features off, the chart's defaults, and 17/17 with them on (agents
  listening, relaying, publishing prekeys, QUIC, location answers, SVIDs
  from `physis-ca`, the mailbox policy with per-agent ServiceAccounts), on
  the same build. An earlier run in the night skipped TC-14: the organoid
  substrate it needs rests from 00:00 to 01:00 UTC, which a 15-minute
  deadline cannot clear; the run after 01:00 passed. That is a property of
  the test, not of the system, and is now known.
- **Every feature** ran as a scenario of `hack/network-stand.sh` or
  `hack/attestation-stand.sh` with agents pinned to nodes, and as far as
  the cluster allowed with real faults: pods deleted mid-transfer (the
  holder came back at another address), a receiver away for two minutes,
  UDP dropped in a pod's network namespace, requests made as the agents'
  own ServiceAccounts so that RBAC applied as well as the admission
  policies.
- **Location** was measured between three physical servers of one
  Hetzner site in the Helsinki region (two of them through Ubuntu VMs
  outside the cluster), with the anchors declared where the site is, not
  where the stand's zones pretend to be. Round trips of 0.28 to 0.94 ms
  give discs of 48 to 114 km: claims of Germany and Estonia were refuted,
  an honest claim of Finland stayed inconclusive because the discs reach
  the sea, and all twenty substrates of the fleet, which declare German,
  French, Polish and British zones, were refuted with one anchor allowed.
- **The pod network** ran on a second cluster of two VMs booted from the
  physis-net distribution (built in the workshop builder with
  `hack/physis-net-cluster.sh`): physis-netd in place of kube-proxy and
  the CNI, over userspace WireGuard because the kuberoot kernel has none;
  every check of `hack/physis-net-e2e.sh` passed.

The servers found five defects that the tests on one machine had not:

| Defect | How it showed | Fix |
|---|---|---|
| Progress reports of a stream outlived it | after a holder was killed mid-stream, four reports addressed to it stayed in the mailbox for the stream's hour | reports other than the last expire after five minutes (`ProgressTTL`) |
| A link learned the speed of the mailbox | after a 64 MiB move through the API server, a direct 64 MiB move over the same link was predicted at 34 s and took 14; windows that could carry it were refused | the agent reports the transport (`result.moveVia`); moves through the mailbox teach nothing |
| A link learned another link's speed | a move from a fallback holder over fr-pl was folded into de-pl | the agent reports the link (`result.moveLink`); only moves over the predicted link teach it |
| A restarted CA was another trust domain | redeploying restarted `physis-ca`; its key and identity were in emptyDir, and every agent refused the new issuer it had not pinned | `-key-secret`: CA key, certificate and identity kept in a Secret; a deleted CA pod came back the same |
| An anchor's round never finished | anchors outside the pod network waited for TCP to give up on each pod address in turn | silent substrates left out, each measurement bounded, substrates measured in parallel |

Each fix has a test (the first two were seen to fail without their fix),
and the suite was run again on the build with all of them. What still has not run on the servers: Homa and MPTCP (the kuberoot
kernel has neither, and the cluster network drops IP protocol 146), a
workload SVID during a run, erasure of an expired prekey, and a receiver
restarted mid-move, which the chart's emptyDir state would turn into a
fresh start.
