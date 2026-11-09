# Network: addressing by identity

The design (`docs/design.ru.md`, section 4.4) and the article (section
"Сеть") describe the network of the new layer in seven points. Until now the
prototype implemented the priced `Link` and the jurisdiction of paths;
addressing by identity and mutual authentication were design only. This
document describes the part of them that is now implemented, in
`pkg/identity` and `pkg/relay`, how it is wired into the agent, what it proves and what it
does not, and what remains design.

## What is implemented

### An identity is the substrate's key

Every agent already has an Ed25519 key: it signs the receipts, it is
published in `Substrate.status.publicKey`, and it survives restarts and moves
(state directory or Secret). That key is now also the substrate's network
identity. Nothing new has to be issued, and the identity that moves data is
the same one that signs results.

The address format is

```text
physis:<base32 of the 32-byte key and a 2-byte checksum>
```

for example `physis:mvmz7oylrc5wkjhfmz2jlai2kn3tuxjp37nxegq2tpv42btcy2ek7zq`
(55 characters after the scheme, lowercase). The address carries the whole
key, not a prefix of it, so it is self-certifying: checking that a peer is
the identity named by an address needs no lookup and no trust in DNS, in an
IP address or in the API server. The checksum turns a mistyped address into
an error instead of the name of some other key. `identity.ID` marshals to
JSON as its address.

### Resolution: identity to endpoints

An agent started with `-listen` publishes where it can be reached now:

```yaml
status:
  publicKey: 65592fbb...
  endpoints:
  - {transport: https, address: 10.0.3.7:7443}
```

Two transports are defined: `https`, the agent's own listener, and
`api-relay`, meaning reachable through sealed messages kept by the API
server (see "The relay"). Next to the key, every agent that holds its key
publishes a box key for sealing:

```yaml
status:
  publicKey: 65592fbb...
  boxKey: 3f1c...            # X25519, hex
  boxKeySignature: 9a07...   # the identity key's signature over it
```

`status` is `x-kubernetes-preserve-unknown-fields`, so the Substrate CRD did
not change.

`identity.Resolver` maps an identity to the record of the substrate that
holds it: substrate name, zone, jurisdiction, endpoints. It reads the
Substrate objects on every call and caches nothing, because a stale answer
is exactly what a caller re-resolving after a move must not get. Two rules:

- a retired key (`status.retiredKeys`) does not resolve; it verifies old
  receipts and reaches nothing;
- a key claimed by two substrates is an error, not a choice: the
  jurisdiction of the identity would be ambiguous, and copying someone's
  public key into another Substrate must not redirect anything.

Endpoints are hints, not trust. Every connection authenticates the key, so a
stale or forged endpoint fails closed.

### Mutual authentication

Two mechanisms, one per channel, both standard-library Ed25519:

- **Direct channel: TLS 1.3 with the identity key as the certificate key.**
  Each side presents a self-signed certificate whose public key is its
  identity key. Nothing in the certificate is trusted except that key: no
  CA, no name, no validity period. TLS 1.3 is itself a challenge-response:
  each side signs the handshake transcript, which includes the other side's
  fresh random, with its certificate's private key (CertificateVerify), and
  Go verifies that signature against the certificate's key even when chain
  verification is off. The caller pins the expected identity in
  `VerifyConnection`; the server requires a client certificate and learns
  the caller's identity from it.
- **Explicit challenge-response** (`identity.Respond`, `VerifyResponse`):
  the callee signs the caller's 32-byte nonce bound to both identities and
  to a purpose string, so an answer cannot be replayed to another caller,
  attributed to another callee or confused with a receipt signature. The
  relay uses the same construction for its messages.

Why TLS rather than signed payloads over plain HTTP: TLS gives
confidentiality, replay protection and integrity of every byte, from the
standard library, with exactly one check of ours (the key in the
certificate is the identity we asked for). Signing payloads on plain HTTP
would need its own replay protection, would leave data readable on the
path, and would sign each response separately.

### Moving a named object by identity

`identity.Server` serves `GET /physis/v1/objects/{name}` on the direct
channel; `identity.Client.Fetch(ctx, id, name)` fetches it:

1. resolve the identity to its endpoints;
2. connect to the `https` endpoint and check the peer's key;
3. ask for the object in ranges (1 MiB by default); the first answer
   announces the content digest (`ETag: "sha256:..."`), later ranges are
   asked with `If-Range` on that digest, so a resumed transfer is from the
   same bytes or fails as "changed during the transfer";
4. on any failure (connection refused, connection dropped, or the endpoint
   now held by another key), resolve the identity again and continue from
   the last byte received; a refusal by the authenticated peer (policy,
   missing object) is final;
5. check the whole object against the digest.

So when B moves (new IP, restart elsewhere, or its old address handed to
another machine), A follows the identity, not the address, and loses at most
one range. The test `TestFetchFollowsIdentityAcrossMove` does exactly this
with two in-process agents and a third identity that takes B's old port and
serves different bytes under the same name; the log of the run shows the
retry reason, "endpoint is held by another identity".

`Fetched` reports how the transfer went: transport used, resolutions,
retries and their causes.

### The relay

An identity that accepts no connections (an agent behind NAT that reaches
the API server, or one that is away for a while) is reached through a
mailbox kept by the API server: one namespaced `Message` object per message
(`deploy/crds.yaml`), labelled with its recipient and kind so that an agent
lists only its own:

```yaml
apiVersion: physis.kuberoot.dev/v1alpha1
kind: Message
metadata:
  name: m-5f0c...            # from the hash of the signature: posting twice is idempotent
  namespace: physis-system
  labels: {physis.kuberoot.dev/to: <address without scheme>, physis.kuberoot.dev/kind: bundle}
spec:
  to: physis:...
  from: physis:...
  kind: bundle               # request | response | bundle | ack
  nonce: 9c1e...             # 32 bytes, hex
  payload: <base64 of the sealed bytes>
  signature: <base64>
  expires: "2026-11-09T18:00:00Z"
```

The interface is `identity.Mailbox` (post, list unexpired messages of a
kind to an identity, delete); `relay.Mailbox` implements it on these
objects, `identity.MemMailbox` in memory for tests. The size limit holds in
both: at most 256 KiB of data per message (`MaxRelayBytes`), checked on the
sealed bytes, which keeps an object under 0.5 MB.

**Sealing.** Ed25519 keys sign and do not agree on secrets, so every
identity also has an X25519 box key, derived with HKDF from the identity
key's seed (one secret to keep, and the box key follows the identity across
restarts) and published in `status.boxKey` with the identity's signature
over it in `status.boxKeySignature`. The resolver ignores a box key whose
signature does not verify against the identity, so whoever can write the
Substrate status can remove the box key but cannot put their own in its
place. A message is sealed with ephemeral-static X25519, HKDF-SHA256 and
AES-256-GCM; the derivation is bound to the ephemeral key, both identities
and the recipient's box key, and the header (kind, both identities, nonce,
expiry) is the authenticated data. The sender's identity key then signs the
header and the sealed bytes. Because the sender's identity is inside the
key derivation, stripping the signature and signing as someone else yields
a message that does not open. Everything is in the Go standard library
(`crypto/ecdh`, `crypto/hkdf`, `crypto/cipher`).

**Request and response.** A posts a sealed request naming the object, with
a fresh nonce. B lists requests to it, checks the signature, opens the
request, applies the same policy as the direct channel, and posts a sealed
answer that echoes the nonce and carries the data and its digest, or the
refusal; then it deletes the request. A accepts only an answer from the
identity it asked, for its nonce, that verifies and opens, with a matching
digest, and deletes it. A request that does not verify or open, or comes
from an identity that cannot be answered (no substrate holds it, or it
publishes no box key), is deleted. The client goes to the relay when the
identity publishes `api-relay` and either has no `https` endpoint or its
`https` endpoint did not answer in all attempts.

**Store and forward.** This is the idea of the Bundle Protocol in its
smallest form. `Server.SendBundle` checks the sender's policy, seals the
object to the recipient in numbered parts of at most 256 KiB (up to 64
parts, 16 MiB), each carrying the digest and size of the whole, under one
nonce and one expiry, and leaves them in the mailbox. The recipient does
not have to be there. Whenever it comes back, `Server.ReceiveBundles` takes
the bundles whose parts are all there, checks every signature and the
digest of the whole, hands the object to the caller to keep (the agent
writes it to `<state>/inbox/<name>`), posts a sealed acknowledgement naming
the bundle and its digest, and only then deletes the parts: custody passes
from the mailbox to the recipient at the acknowledgement. An incomplete
bundle is left for a later call; a bundle that cannot be kept stays
unacknowledged; parts that do not verify, bundles that do not make their
digest and bundles from unknown identities are deleted. The sender learns
of the delivery from the acknowledgement (`Server.Delivered`). A bundle
nobody acknowledged before it expired was not delivered; expired messages
are left out of every listing, deleted when seen, and swept by any agent
(`relay.Mailbox.Sweep`).

### Policy on paths

The node that sends decides, by the receiver's authenticated identity, never
by its address. `identity.AllowSend` is the planner's rule for data paths
(`pkg/plan`) applied to a receiver that has just proven who it is:

- the receiver's operator jurisdiction must be among the jurisdictions the
  object allows (normally those of the problem it belongs to);
- when `Link` objects are declared, a link must connect the sender's and
  the receiver's zones, and its path must cross only allowed jurisdictions;
  same zone needs no link;
- an identity that no substrate holds receives nothing;
- if the links cannot be read, the transfer is refused: an unknown network
  is not an open one.

`plan.FindLink` and `plan.Link.Forbidden` are now exported and used by both
the planner and this policy, so the two cannot drift apart.

### Data movement as a plan step

A problem can now name its input dataset by content instead of by place:

```yaml
spec:
  class: maxcut
  instance: {gset: G22}
  data:
    digest: sha256:9f2c...        # 64 lowercase hex digits
    bytes: 245760
    holder: physis:mvmz7oylrc5w...  # identity of the substrate that holds it
    jurisdictions: [EU]           # where the holder lets it go (optional)
```

`spec.dataZone` and `spec.dataBytes` keep working as before (priced, no
step). With `spec.data` they may be left out; if given, they must agree with
it (the holder's zone, `data.bytes`), or the problem is rejected as
`InvalidRequest`.

**Planning.** The scheduler resolves `holder` among the Substrate objects
(the same `identity.Resolver` rules: unknown, retired or doubly claimed keys
do not resolve) and requires the holder to be alive; otherwise the problem is
rejected with `DataUnavailable`. The planner then knows the zone of the data
and orders a move step in every candidate on another substrate:

```yaml
status:
  plan:
    substrate: cpu-fr
    start: "2026-11-09T12:00:10Z"
    move:
      from: physis:mvmz7oylrc5w...   # holder
      fromSubstrate: cpu-de
      to: physis:k2x4...             # the chosen substrate's identity
      toSubstrate: cpu-fr
      digest: sha256:9f2c...
      link: de-fr
      bytes: 245760
      joules: 1.17
      seconds: 10.2                 # with the learned correction
      modelSeconds: 10.0            # the link's raw prediction
      start: "2026-11-09T12:00:00Z"  # earliest start of the move
```

On the holder itself there is no move. The move's start is the work's start
minus the move's time, never before the planning time, so deferred work does
not move its data hours early. A substrate with no identity cannot receive
and is dropped with `NoLink`.

**Jurisdiction.** The planner applies the holder's rule (`identity.AllowSend`)
before ordering anything: the receiver's operator jurisdiction must be among
`data.jurisdictions` (or `spec.jurisdictions` when that is empty), and the
link's path must cross only jurisdictions allowed by both. A candidate that
breaks it is dropped with `JurisdictionNotAllowed`. The holder still decides
at transfer time by the receiver's authenticated identity, under its own
configuration (`-object-jurisdictions`); `data.jurisdictions` is the
requester's statement of that policy. If the holder is stricter than stated,
the move fails with `MoveRefused`, and the scheduler does not plan that
receiver again for the problem.

**Execution.** The destination agent claims the problem at the move's start
rather than the work's, then:

1. fetches the content from the holder by identity with
   `identity.Client.FetchDigest`: the digest is the name asked for, it is
   pinned from the first range (`If-Range`), so a holder announcing other
   content fails before the transfer, and the whole result is checked
   against it (`ErrDigestMismatch`). A holder that publishes `api-relay`
   and has no direct endpoint, or whose direct endpoint does not answer,
   is asked through the mailbox; the unsealed answer is checked against
   the same digest, and the receipt records the transport (`api-relay`);
2. checks the digest again itself: these are the bytes it will compute on;
3. keeps them in its object store under the digest, so it is a holder from
   now on (data already there and matching is used without a move);
4. waits for the work's planned start and computes. A Gset instance is read
   from the moved bytes, not from the data directory, so the computation
   runs on exactly the named content;
5. signs a receipt with `dataDigest` and `move` (from, to, link, transport,
   digest, bytes, measured seconds, start, retries), and reports
   `result.moveBytes` and `result.moveSeconds`.

Holders find content by digest: `DirStore` serves a file whose name is the
digest, or any file of the directory with that content (digests are cached
by path, size and modification time), so an operator can keep `G22` under
its own name.

**Failure.** A failed move never fails the computation and never computes on
wrong bytes. The agent returns the problem to the pool (`Pending`, plan and
claim cleared, `replans` incremented) with a reason code in
`status.reasonCodes` and an entry in `status.moveFailures` (receiver,
holder, code, message, time):

| Code | Cause | What the scheduler does next |
|---|---|---|
| `DataCorrupt` | the bytes do not match the digest | rejects the problem: any receiver would get the same bytes |
| `MoveRefused` | the holder's policy refused this receiver | plans again without that receiver |
| `MoveFailed` | holder unreachable, transfer broken, no key in the agent | plans again |
| `DataUnavailable` | a holder planned to compute does not hold the data | plans again |

After `MaxMoveFailures` (3) failed moves the problem is rejected with the
last code.

**Learning.** Measured moves feed the scheduler like device time does. For a
move over a declared link, the scheduler compares `result.moveSeconds` with
the link's raw prediction scaled to the bytes that really moved and keeps an
EWMA correction under `link:<name>/seconds` in the learn store; the planner
multiplies the link's predicted time by it. Scaling by the measured bytes
means a dataset declared with a wrong size does not teach the link a wrong
speed. Undeclared paths have no speed to correct.

### In the agent

Off by default: without `-listen` the agent opens no port and publishes no
endpoints, so existing stands and the conformance suite are unchanged.

| Flag | Meaning |
|---|---|
| `-listen :7443` | start the identity endpoint (TLS keyed by the agent's signing key) |
| `-advertise host:port` | the address published in `status.endpoints` (default: the listen address, or `$POD_IP` / host name when listening on all addresses) |
| `-objects dir` | the files served as named objects (default `<state>/objects`) |
| `-object-jurisdictions EU,CH` | where those files may be sent (empty: any registered substrate) |
| `-fetch physis:<id>/<name>` `-fetch-out file` | fetch one object with the agent's key and exit; through the mailbox when the identity publishes `api-relay` and no direct endpoint answers |
| `-relay` | publish an `api-relay` endpoint and poll the mailbox every second: answer requests for `-objects`, take bundles into `-inbox`, sweep expired messages |
| `-inbox dir` | where received bundles are written (default `<state>/inbox`) |
| `-send physis:<id>/<name>` `-send-ttl 1h` | send `-objects/<name>` as a bundle, wait for the acknowledgement until it expires, and exit |

Every agent that holds its key publishes its box key, with or without these
flags, so that answers and bundles can be sealed to it. The mailbox is in
the agent's namespace (`-namespace`, from `POD_NAMESPACE`, default
`physis-system`).

The agent's ClusterRole gains `get, list, watch` on `links` (in
`deploy/rbac.yaml` and the chart), for the path policy. A Role
`physis-agent-mailbox` in the agents' namespace grants `create, get, list,
watch, delete` on `messages`. RBAC cannot tell whose a message is; the
signatures do. An agent can read other agents' messages only as sealed
bytes and cannot write one in another's name; deleting another agent's
message is the most it can do, and that is a lost message, as on any
network.

A stand run (envtest control plane with no nodes, three agents, B in DE/EU
serving a 3 MB file to EU only): A in FR/EU fetched it and the bytes
matched; C in GB/UK was refused with "substrate c is under jurisdiction UK,
the data allows [EU]"; B was restarted on another port, published the new
endpoint, and A fetched again by the same address.

## What this proves and what it does not

- A peer that completes the handshake holds the identity's private key. An
  API server, a DNS server or a router that lies about endpoints can deny
  service but cannot make A accept bytes from anyone but B, or make B send
  to anyone but the identity that authenticated.
- The jurisdiction of an identity is what its Substrate declares. The
  authentication proves who the receiver is, not where it is; the claim is
  as good as the operator who registered the substrate. Attestation of
  location is outside the prototype.
- Relay messages are sealed to the recipient and signed by the sender. The
  API server and whoever can read the mailbox see who sends to whom, when,
  how much and of which kind, but not the object, its name or a refusal.
  They can drop, delay or replay messages: a replayed request is answered
  again to its own sender only, a replayed bundle is delivered again under
  the same name and digest, and nothing extends a message's signed expiry.
- There is no forward secrecy: whoever later obtains an identity key opens
  every message ever sealed to it that they kept.
- Objects are held in memory whole; the store is a directory of files. This
  is a prototype of the protocol, not a data plane.
- There is no revocation besides key rotation, which retires the old key.

## Tests

`go test ./pkg/identity ./pkg/plan ./cmd/physis-agent ./cmd/physis-scheduler`:

| Test | What it checks |
|---|---|
| `TestAddressRoundTrip`, `TestAddressRejectsMalformed` | address format, JSON form, checksum catches a typo |
| `TestChallengeResponse` | honest answer verifies; a forged key, another nonce, another caller, a truncated or purpose-less signature fail |
| `TestResolve` | resolution from substrate records; unknown and retired keys; a key claimed twice |
| `TestAllowSend` | receiver jurisdiction, missing link, path through a forbidden jurisdiction, same zone |
| `TestFetchFollowsIdentityAcrossMove` | two in-process agents; B moves mid-transfer, a third identity takes its old address; A re-resolves and finishes with B's bytes |
| `TestFetchRefusesWrongPeer` | an endpoint held by another key never yields data |
| `TestServerAuthenticatesCaller` | unregistered caller, receiver outside the data's jurisdictions, path through UK, unreadable links, missing object |
| `TestFetchSmallAndEmptyObjects`, `TestFetchDetectsChangedObject` | edge cases of ranged transfer |
| `TestRelayFallback`, `TestRelayRejectsForgery` | relay transfer, size limit, policy through the relay; answers forged in B's name and requests forged in A's name are ignored and deleted |
| `TestRelayWhenDirectFails` | a published direct endpoint that does not answer; the client falls back to the relay |
| `TestBoxKeyIsStableAndSigned`, `TestSealOpen` | box key derivation; a box key signed by another identity or swapped in the status is ignored; a third party cannot open; tampering with the sealed bytes, kind, nonce, expiry or sender fails; a signature stripped and replaced by another sender's leaves a message that does not open; nothing is sealed to an identity without a verified box key |
| `TestBundleStoreAndForward`, `TestBundleExpires`, `TestBundleWaitsForAllParts`, `TestBundleRefusedAndForged` | a three-part bundle waits while B is away and is delivered when it comes back, with the acknowledgement and an empty mailbox; expiry and sweep; an incomplete bundle and one that cannot be kept are left; policy on bundles; forged parts and a wrong digest are dropped |
| `TestFetchByDigest`, `TestIsDigest`, `TestDirStoreByContent` | fetch by content; a holder serving other bytes under the digest fails with `ErrDigestMismatch`; lookup by content in a directory |
| `TestFetchByDigestThroughRelay` | fetch by content from a holder with only `api-relay`: the unsealed bytes are checked against the digest, a holder serving other bytes under it fails with `ErrDigestMismatch`, missing content is `ErrNoObject` |
| `TestContentAddressedDataPlansAMove` (plan) | move step present on another substrate, absent on the holder; priced and timed from the link; learned link time applied |
| `TestMoveRefusedByJurisdiction` (plan) | receiver outside the data's jurisdictions, path through a jurisdiction the data does not allow, request jurisdictions applied to the move, receiver without an identity |
| `TestMoveByIdentityThenCompute` (agent) | two in-process agents: the destination fetches the dataset by identity from the holder, checks the digest, keeps it, computes on it; the signed receipt and the result carry the move |
| `TestCorruptedHolderFailsTheMoveNotTheComputation` (agent) | a holder with corrupted bytes: problem back in the pool with `DataCorrupt`, a failure record, no receipt, nothing kept |
| `TestHolderPolicyRefusesTheMove` (agent) | the holder's policy refuses the receiver: `MoveRefused` |
| `TestDataForResolvesTheHolder`, `TestAfterFailedMoves`, `TestLearnMove` (scheduler) | resolution of the holder and refusals; what failed moves change; link learning scaled by measured bytes |

`go test ./pkg/relay` (on the client-go fake dynamic client):

| Test | What it checks |
|---|---|
| `TestMailboxOnObjects` | signatures survive the object; listing by recipient, kind and nonce; idempotent post; a relabelled object is not listed for the new label; delete; size limit |
| `TestStoreAndForwardThroughAPI` | a four-part bundle with B offline for two hours, then delivered and acknowledged, no objects left; a second bundle expires and is swept |
| `TestFetchThroughAPIRelay` | `Client.Fetch` through Message objects to an identity with only `api-relay`; a refusal comes back as such |

`deploy/kubepkg/physis` checks that the chart and the distribution addon
carry the same CRDs as `deploy/crds.yaml`.

## What remains design

- **The relay at scale.** Agents poll the mailbox every second with a label
  selector; a watch, and a mailbox per namespace or site, would be the
  next steps. Bundles are bounded at 16 MiB because the API server's store
  is not a data plane, and their parts are not resumable one by one across
  a resend. A request through the relay is answered in one message, so a
  move from a holder reachable only through the relay is limited to
  256 KiB; a larger dataset fails the move with `MoveFailed`. Custody is end to end (the mailbox, then the recipient); there
  are no intermediate custodians between sites.
- **Data movement beyond one dataset and one holder.** A problem names one
  dataset with one holder; replicas, choosing among holders, moving results
  back, and data larger than memory (objects are still held whole) are
  design. Random and digits instances are generated or bundled, so for them
  the moved dataset is checked and recorded but does not change the input.
  The link's energy is the model's; only its time is measured.
- **Workload identities.** Only substrates have identities. Problems,
  datasets and people's mandates would need their own, and an interoperable
  form (SPIFFE IDs and SVIDs) for existing service meshes.
- **Transport by context.** One transport exists (HTTP/1.1 over TLS 1.3
  over TCP). QUIC between sites, RPC transports like Homa inside a data
  centre, multipath, and the choice among them by the application's delivery
  semantics are design.
- **Delay-tolerant delivery.** Ranged resume survives a break of seconds to
  minutes; bundles in the mailbox survive a recipient that is away for
  hours, up to their expiry. Bundle Protocol v7 itself (its wire format,
  routing through several custodians, links scheduled in advance) is
  design.
- **Replacing kube-proxy and the CNI.** The identity endpoint runs over
  whatever IP network the site has. Pod networking, Services and
  NetworkPolicy are untouched; enforcement of identity policy in the
  datapath (for example with eBPF), and the absence of a cluster-wide flat
  address space, are design.
- **Proof of location.** Jurisdiction is declared, not attested.

## Relation to the article's network section

| Point of the article | Status |
|---|---|
| 1. Addressing by identity, not by IP | Implemented for substrates: address, resolution, re-resolution after a move. Workloads and data: design |
| 2. Link as an object with a price | Implemented earlier (`Link`, TC-17) |
| 3. Data movement as a planned operation | Implemented for one content-addressed dataset: the plan carries a move step, the destination executes it by identity before computing, the digest is checked end to end, the receipt records it, and measured moves correct the link's time |
| 4. Transport by context | Design |
| 5. Policy by purpose and jurisdiction | Implemented in the planner and now also at the sending agent, by authenticated identity |
| 6. Mutual authentication by default | Implemented on the identity channel (TLS 1.3 with identity keys; relay messages sealed to the recipient and signed by the sender); the rest of the cluster network is unchanged |
| 7. No global flat address space | Partly: the identity channel needs only that the endpoint be reachable, or the API server for the relay; the cluster's own pod network stays as it is |

The migration path the article describes, "first links and the price of
moving as objects next to the existing network, then data movement as a
plan step, then identity replacing IP in policies and receipts", has now
taken its second step, data movement as a plan step, and part of the third:
identity replaces IP for moving data, for the decision whether to send it
and in the receipt that records the move.
