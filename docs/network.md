# Network: addressing by identity

The design (`docs/design.ru.md`, section 4.4) and the article (section
"Сеть") describe the network of the new layer in seven points. Until now the
prototype implemented the priced `Link` and the jurisdiction of paths;
addressing by identity and mutual authentication were design only. This
document describes the part of them that is now implemented, in
`pkg/identity`, `pkg/relay` and `pkg/cas`, how it is wired into the agent, what it proves and what it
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
parts, 16 MiB; a larger object goes as a stream, see "Streams through the
mailbox"), each carrying the digest and size of the whole, under one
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

1. moves the content from the holder by identity into its chunk store with
   `identity.Client.FetchInto`, chunk by chunk (see "Chunked data" below):
   the manifest must be of the digest asked for, every chunk is checked
   against the manifest before it is kept, and the object is committed only
   when the chunks, read back in order, make the digest
   (`ErrDigestMismatch` otherwise). A holder that publishes `api-relay` and
   has no direct endpoint, or whose direct endpoint does not answer, is
   asked for a stream through the mailbox, and the receipt records the
   transport (`api-relay`). When the move from the planned holder fails, the
   agent tries the plan's fallback holders in order;
2. keeps the data in its chunk store under the digest, with the data's
   jurisdictions, so it is a holder from now on and announces it (data
   already there is used without a move);
3. waits for the work's planned start and computes. A Gset instance is read
   as a stream from the chunk store, every chunk checked as it is read, so
   the computation runs on exactly the named content and the raw dataset is
   never held whole;
4. moves the result back when the plan has a return step (see "Results
   back");
5. signs a receipt with `dataDigest` and `move` (from, to, link, transport,
   digest, bytes, measured seconds, start, retries, chunks resumed, holders
   that failed before this one), and reports `result.moveBytes` and
   `result.moveSeconds`.

Holders find content by digest: the agent's store (`identity.LocalStore`)
is the chunk store and the files of `-objects`. A file is served when its
name is the digest or its content has it (digests are cached by path, size
and modification time), so an operator can keep `G22` under its own name;
files are read in place, never whole.

**Failure.** A failed move never fails the computation and never computes on
wrong bytes. The agent returns the problem to the pool (`Pending`, plan and
claim cleared, `replans` incremented) with a reason code in
`status.reasonCodes` and an entry in `status.moveFailures` (receiver,
holder, code, message, time):

| Code | Cause | What the scheduler does next |
|---|---|---|
| `DataCorrupt` | the bytes do not match the digest | one holder: rejects the problem, any receiver would get the same bytes; replicas: does not ask that holder again, rejects when no holder is left |
| `MoveRefused` | the holder's policy refused this receiver | plans again without that receiver (with replicas: without that holder for that receiver) |
| `MoveFailed` | holder unreachable, transfer broken, no key in the agent | plans again |
| `DataUnavailable` | a holder planned to compute does not hold the data | plans again |

Every holder the agent tried is recorded. After `MaxMoveFailures` (3) failed
moves per holder the problem is rejected with the last code.

**Learning.** Measured moves feed the scheduler like device time does. For a
move over a declared link, the scheduler compares `result.moveSeconds` with
the link's raw prediction scaled to the bytes that really moved and keeps an
EWMA correction under `link:<name>/seconds` in the learn store; the planner
multiplies the link's predicted time by it. Scaling by the measured bytes
means a dataset declared with a wrong size does not teach the link a wrong
speed. Undeclared paths have no speed to correct.

### Chunked data

An object is no longer held in memory whole. `pkg/cas` is a
content-addressed chunk store: an object is cut into chunks of a fixed size
(256 KiB by default, so that one chunk fits one relayed message; up to
16 MiB), each chunk is kept once under the SHA-256 of its bytes, and the
object is a manifest:

```json
{"digest": "sha256:9f2c...", "size": 2147483648, "chunkSize": 262144,
 "chunks": ["3b1e...", "..."], "root": "c07a..."}
```

`digest` is the SHA-256 of the whole content, the same digest `spec.data`
names, so the manifest maps the object's address to its chunks; `root` is
the Merkle root of the chunk hashes (leaves and nodes with distinct
prefixes), which a manifest received in pages must reproduce. Writing,
reading and committing an object hold one chunk in memory. Every chunk is
checked against its hash when it is written (`PutChunk` refuses other bytes)
and again whenever it is read, so a chunk that rotted on disk is
`ErrCorrupt` at that chunk, not a wrong result later. `Commit` keeps an
object only when all its chunks are there and, read in order, make the
digest; a manifest whose chunks each match but whose whole does not is
`ErrDigestMismatch`. Chunks of a transfer that was given up are removed by
`Prune` after an age.

On the direct channel the receiver asks
`GET /physis/v1/manifests/{digest}?chunk=262144` (same policy as the
object), then each chunk it does not keep as a byte range of the object,
pinned with `If-Range` to the digest. Because chunks are named by content,
resuming needs no state: after a break, a restart of the receiver, or a
switch to another holder of the same content, the receiver asks only for the
chunks its store lacks. A chunk from the authenticated holder that does not
match the holder's own manifest ends the move with `ErrDigestMismatch`
without being kept.

`identity.LocalStore` is the adapter for what existed: the files of a
directory (`DirStore`'s behaviour, now read in place) and the chunk store.
Manifests of files, and of chunked objects at another chunk size, are
computed once as a stream and cached. `Migrate` (agent flag
`-migrate-objects`) imports the files into the chunk store under their names.
An object received for a problem keeps the problem's data jurisdictions in
the store, narrowed by the store's own; restrictions that do not overlap
allow nobody, not everybody.

### Streams through the mailbox

A bundle is posted whole; a stream is not. A move from a holder reachable
only through the mailbox is a request with `stream: true`, the chunk size
and the chunk to start from. The holder answers under the request's nonce:
first the manifest in pages (3000 chunk hashes per message), then at most
`Window` chunks (default 8), each a `Message` of its own. The receiver
checks every chunk against the manifest, keeps it, deletes its message and
posts a `progress` message: every chunk before `next` is kept. Only then
does the holder post the next chunks. The API server therefore keeps at most
the window of chunks of a stream (2 MiB by default) whatever the size of the
object, plus the manifest pages until the stream completes.

A break on either side loses nothing. A sender that hears no progress for
`Resend` (30 s) posts the window again; duplicate chunks are harmless. A
receiver whose stream stalls for `RelayWait` asks again, with the index of
the first chunk it lacks, and a holder that restarted without any memory of
the stream starts a new one there. Every message of a stream carries its
expiry (`StreamTTL`, 1 h for moves), and what an abandoned stream leaves,
at most a window and the manifest pages, is swept with it. Limits are
server settings (`identity.StreamLimits`): window, concurrent streams (16,
then the request is answered `ErrBusy` and asked again), largest object
(16 GiB), resend interval; the size of one message stays `MaxRelayBytes`.

The same mechanism pushes objects: `SendStream`, and `SendBundle` by itself
for objects over the bundle limit, leave a stream of `chunk` messages for a
recipient that need not be there; the recipient's `ReceiveStreams` keeps the
chunks as they come, commits the object under the jurisdictions it came
with, hands it on, and posts `done`, after which the sender's `Delivered`
reports it. A recipient with a smaller size limit, an unknown sender, a
chunk that does not match the manifest or a manifest that does not make its
digest is refused, and the sender is told why. Two message kinds were added
to the `Message` CRD: `chunk` and `progress`.

### Replicas and the choice of holder

A dataset can have several holders. `spec.data.holder` is now optional next
to `spec.data.holders`, and every agent that serves its identity announces
the digests of its chunk store in `status.holds` (newest first, at most
256), so a substrate that received data is a holder from then on. The
scheduler counts as holders the listed identities and every substrate
announcing the digest, leaves out those that do not resolve or are silent,
and refuses the problem with `DataUnavailable` only when none is left.

For every candidate substrate the planner considers every holder, drops
those whose path the data may not take or that refused this receiver
before, and moves the data from the cheapest by the request's policy: the
shortest move for `fastest`, the least energy otherwise, the other as a
tie-break. The others are kept in the move step as `fallbacks`, cheapest
first, with what each would cost:

```yaml
move:
  from: physis:de...            # the cheapest holder for this receiver
  fromSubstrate: cpu-de
  link: de-fr
  fallbacks:
  - {from: "physis:pl...", fromSubstrate: cpu-pl, link: pl-fr, joules: 3000, seconds: 1}
```

On a holder there is no move. The destination falls back in order without
going back to the scheduler, and records every holder that failed. An
announcement is a claim, not a proof: a holder that serves other bytes is
caught by the digest, its move fails with `DataCorrupt`, and the scheduler
does not ask it again.

### Results back

`spec.returnTo` asks for the result to be moved back after the work: an
identity address, or `holder` for the holder the data came from. The
scheduler resolves it to a substrate and the predicted size of the result
(one byte per spin for MaxCut); the planner adds a return step to every
candidate on another substrate, priced from the link like a move: its
energy is in the candidate's joules and carbon, at the mean intensity of
both ends, and the work must finish early enough for the result to arrive
by the deadline.

```yaml
return:
  from: physis:fr...
  to: physis:de...
  toSubstrate: cpu-de
  link: de-fr
  bytes: 2000
  joules: 0.0095
  seconds: 0.01
  start: "2026-11-09T12:00:30Z"   # when the work is planned to end
```

The agent's result is now content too: `run.Result.Output` are the bytes
whose digest is `result.resultDigest`. After computing, the agent keeps
them in its chunk store and pushes them to the receiver as a stream, under
its own policy and the problem's jurisdictions, so the receiver need not be
there. It waits up to `-return-wait` for the acknowledgement, then signs the
receipt with `return` (from, to, link, digest, bytes, seconds, and
`pending` when not yet acknowledged) and reports `result.returnedTo` and
`result.returnDelivered`. A result that is not acknowledged in time stays
in the mailbox until `-return-ttl` and is pumped further by the agent. A
return that cannot be sent is logged; it never fails the computation.

### Pod network and services by identity

`physis-netd` and `physis-cni` replace kube-proxy and the CNI on a node
(packages `pkg/netid`, the decision, and `pkg/netid/datapath`, the
kernel). They are a node component, like kube-proxy, outside the
scheduling layer; physis itself still never reads Nodes.

**Addresses and pods.** The plugin (CNI spec 1.0 and 1.1: ADD, DEL, CHECK,
GC, STATUS, VERSION) gives a pod an address from the node's range
(`Node.spec.podCIDR`, assigned by the control plane, written into the
plugin's configuration by the daemon). The pool is a directory with a file
per address and a lock; it hands addresses out round robin, so an address
just released is the last to be reused. The pod gets a veth whose host
side (`phv` and a hash, fixed MAC `ee:ee:ee:ee:ee:ee`) no other pod shares,
its address as a /32, and a default route through `169.254.1.1`, a
link-local gateway resolved by a permanent neighbour entry; the node routes
the /32 to the veth. Nothing is bridged, so every packet of a pod enters
the node through that pod's own interface. The plugin records the
attachment (container, interface, address, host interface, pod namespace,
name and UID) and does not talk to the API server.

**Binding addresses to identities.** A pod acts as an identity when it, or
its ServiceAccount, carries

```yaml
physis.kuberoot.dev/identity: physis:<address>
physis.kuberoot.dev/identity-proof: <identity.SignWorkload(key, namespace, serviceAccount)>
```

The proof is the identity's signature over the namespace and the
ServiceAccount (purpose `workload-binding`). It names no pod: whoever may
create pods with that ServiceAccount in that namespace can mount its
Secrets, the key among them, so a narrower proof would not narrow the
trust. `physis-netd claim -key F -namespace NS -serviceaccount SA` prints
the two annotations. Pods without a valid claim are anonymous. The daemon
binds the addresses of its own pods from the plugin's records, never from
`status.podIPs`; a record of an earlier pod of the same name (another UID)
is anonymous. It binds other nodes' pods from their `podIPs`, and only
inside the range the control plane assigned to the pod's node. Host-network
pods are not bound.

**Between nodes: WireGuard keyed by node identities.** Every daemon has an
Ed25519 node key (`<state>/node.key`). Its tunnel key is the identity's box
key, the X25519 key every physis identity derives from its seed and
publishes signed (`identity.BoxKeyOf`, `identity.PublishBoxKey`, the key
the relay seals to). The daemon announces itself on its Node
(`net.physis.kuberoot.dev/announcement`): node name, identity, tunnel
endpoint, pod range, box key with the identity's signature, all signed by
the identity under the purpose `node-announcement`. A peer is accepted only
if the signature verifies, the node name is the Node's, the range is the
one the control plane assigned, the box key is signed by the identity, and
no other node announces the same identity. The first identity seen for a
node is pinned (`<state>/pins`); a different one later is refused until an
operator removes the pin. Each peer's AllowedIPs is exactly its range, and
WireGuard drops any packet whose inner source lies outside the AllowedIPs
of the key that encrypted it: a source address in node B's range, arriving
through the tunnel, was sent by the holder of B's key. The tunnel runs in
the kernel when the kernel has WireGuard and in the daemon (wireguard-go
over a TUN device) when it does not (`-tunnel auto|kernel|userspace`); the
kuberoot kernel configuration has no WireGuard, so on kuberoot it is the
userspace tunnel. The node keeps the first address of its range on the
tunnel device as the source of what the node itself sends to other nodes'
pods.

**Services (the kube-proxy part).** The daemon watches Services and
EndpointSlices and programs one nftables table, `inet physis`, replaced as
a whole in one `nft -f` transaction. ClusterIPs and NodePorts are DNATed in
`prerouting` and `output` (`numgen random` over the endpoints); traffic of
a pod to itself through a Service and NodePort traffic are marked and
masqueraded; pods leaving the pod range are masqueraded; a port with no
endpoints is rejected. Endpoints that are not ready are skipped.
Unsupported: session affinity, externalTrafficPolicy Local, LoadBalancer
and external IPs, IPv6, topology hints, `hostPort`.

**Identity services.** A Service annotated with
`physis.kuberoot.dev/identity: physis:...` (several, comma-separated) or
`physis.kuberoot.dev/substrates: <label selector>` (over the Substrates'
labels and `substrate`, `physics`, `zone`, `jurisdiction`, `operator`) leads
to the ready addresses those identities hold now, not to EndpointSlices.
The Service, its name, its ClusterIP and its DNS entry stay; when the pod
holding the identity is replaced on another node, or the substrate's key
is rotated, the endpoints follow. `targetPort` by name is resolved per pod.

**Identity policy.** An identity's pods may carry a policy:

```yaml
physis.kuberoot.dev/network-policy: '{"jurisdictions":["EU"],"allow":[...],"deny":[...],"anonymous":false}'
```

It applies to every packet to or from the identity's addresses, in both
directions, on every node that forwards it. A peer is admitted when it is
not denied, is in `allow` if `allow` is given, and passes
`identity.AllowSend` with the policy's jurisdictions, the rule the planner
and the sending agent apply to data: the peer's substrate under an allowed
jurisdiction, and when links are declared, a link between the two zones
whose path crosses only allowed jurisdictions. Identities no substrate
holds have no jurisdiction and are refused by a jurisdiction policy;
anonymous pods and everything outside the pod range are refused unless
`anonymous` is set. An identity without a policy is open. The policy is
compiled into nftables sets (the addresses of each identity with a policy,
and the addresses it admits) refreshed whenever bindings change; a policy
that does not parse, has unknown fields, or differs between the pods of one
identity closes the identity to everyone but itself. Established
connections continue after a policy change until they end (conntrack is
not flushed). Host traffic of a node (kubelet probes) is not subject to
policies.

**What the node enforces, and the threat model.** In `prerouting` at raw
priority a packet from a pod's interface must carry that pod's address,
and a pod-range source arriving on any interface but the tunnel or
loopback is dropped. Together with WireGuard's AllowedIPs this makes the
binding of an address to an identity as good as the node that holds the
pod: the local node ties each local address to one interface and one pod,
and the tunnel ties each remote range to one node key. It does not protect
against a node that is itself compromised: such a node can send from any
address of its own range, and so act as any identity its pods hold; it
cannot act as an identity held on another node. The API server is trusted
for what it says about pods, ServiceAccounts, Services and the assignment
of ranges, as kube-proxy trusts it; it cannot forge node announcements or
identity claims, which need the keys. The DNS name of a Service is resolved
by the cluster's DNS, as before. Policies decide by identity on a node's
own account of addresses; they are not end-to-end authentication of
the application (the identity channel's TLS is).

**On two Linux machines.** `hack/physis-net-lnx-e2e.sh` runs the real
datapath on two Ubuntu 24.04 machines (kernel 6.8, nftables 1.0.9) without
Kubernetes: network namespaces stand in for pods, physis-cni is called as a
runtime calls it (`CNI_COMMAND` and the configuration on stdin), and
physis-netd reads the cluster from a YAML dump (`-state-file`). Results in
`results/netd-lnx.txt` (kernel WireGuard) and
`results/netd-lnx-userspace.txt` (`-tunnel userspace`, wireguard-go in the
daemon). Every check passed in both: pod to pod across the machines through
the tunnel, a ClusterIP from an EndpointSlice, a NodePort from the other
machine's host, an identity service; under `{"jurisdictions":["EU"]}` the EU
client admitted, the UK client refused on the ClusterIP and on the pod
address, an anonymous pod on the same machine refused; a pod sending with
its neighbour's address dropped at the source check (counter 0 to 3); the
identity moved to a pod on the other machine and the identity service
followed it under the same ClusterIP, with the policy moving along, while a
ClusterIP whose EndpointSlice was not updated did not; CNI CHECK passing,
then failing once the host side was deleted, GC releasing an attachment
the runtime no longer lists, DEL repeated. The stand found three bugs the
unit tests could not: systemd-udevd gave new veths a MAC of its own under
the pod's permanent gateway entry (the host side now has a fixed MAC), the
old veth prefix `phy` matched `physis-wg` so the source check dropped all
tunnel traffic (`TestPrefixesDoNotOverlap`), and, as designed, pinning
refused a node whose key had changed between two runs, until the pins were
removed.

**On Kubernetes.** `hack/physis-net-k3s.sh up` installs k3s 1.37 on the
same two machines with no flannel, no kube-proxy and no network policy
controller, and starts physis-netd on each as a systemd unit with the
cluster's kubeconfig; physis-cni goes to `/opt/cni/bin`, next to the
standard `loopback` plugin containerd needs. `hack/physis-net-e2e.sh`
then passed every check against the real API server, kubelet, containerd,
EndpointSlice controller and CoreDNS (`results/netd-k3s.txt`; the kernel
had meanwhile been upgraded to 6.17): pod to pod across the nodes, a
ClusterIP Service by address and by DNS name, an identity service and a
substrate-selector service, the identity service keeping its ClusterIP and
following the identity when its pod was replaced on the other node, and
under an EU policy the EU client admitted and the UK client refused. CoreDNS
and the local path provisioner reached the API server through the
`kubernetes` Service, which only physis-netd routed. The first attempt
lacked the loopback plugin: containerd failed twenty sandboxes after the
plugin's ADD and never called DEL, so their addresses stayed allocated;
physis-netd now releases an attachment whose network namespace has been
gone for two minutes, and released those twenty. Not run yet: kuberoot
and the distribution builder (`hack/physis-net-distro.sh`), and the
userspace tunnel under Kubernetes (it ran on the bare machines).

**On a node.** `physis-netd run` flags:

| Flag | Meaning |
|---|---|
| `-node`, `-node-ip` | node name, and the address the tunnel is announced at (default: the Node's InternalIP) |
| `-cluster-cidr` | the cluster's pod range |
| `-kubeconfig` | credentials (kube-proxy's on kuberoot); `-state-file F` reads a YAML dump instead, for tests without Kubernetes |
| `-cni-conf-dir /etc/cni/net.d` | where the network list `10-physis.conflist` is written once the node has its range |
| `-state`, `-data`, `-run` | node key and pins; the plugin's pool and records; `status.json` and the applied rules |
| `-tunnel auto`, `-tunnel-port 51820`, `-mtu 1420` | tunnel implementation, port, MTU of pods and tunnel |

`physis-netd render -f dump.yaml [-check]` prints the decision and the
nftables script for a cluster dump (`-check` validates it with `nft -c`).
RBAC: `deploy/net/rbac.yaml`, bound to `system:nodes` and
`system:kube-proxy`. `hack/physis-net-distro.sh` builds a kuberoot
distribution from the edge profile with every kube-proxy service turned
into physis-netd (`hack/physis-net-profile.py`), physis-cni in
`/usr/libexec/cni`, and the RBAC and CRDs as add-ons; boot it with
`kuberoot.pod-network=none`. `hack/physis-net-e2e.sh` is the test for a
two-node cluster.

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
| `-send physis:<id>/<name>` `-send-ttl 1h` | send `-objects/<name>` as a bundle (as a stream when it is over 16 MiB), wait for the acknowledgement until it expires, and exit |
| `-chunks dir` | the chunk store that keeps moved, received and returned data by content (default `<state>/chunks`) |
| `-migrate-objects` | import the files of `-objects` into the chunk store at start |
| `-return-wait 30s` `-return-ttl 24h` | how long the agent waits for the acknowledgement of a result moved back, and how long the result waits in the mailbox |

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
- Data moves and is kept chunk by chunk, and a test moves an object six
  times the memory budget it allows itself. The chunk store is a directory
  of files on one disk; it has no replication of its own, no erasure coding
  and no quota. Replicas are copies that substrates made by computing, not
  a placement the system maintains.
- A manifest is as large as its chunk list (67 bytes per chunk: 256 MiB for
  a 1 TiB object at 256 KiB chunks); chunks are hashed with SHA-256, one
  core per transfer.
- There is no revocation besides key rotation, which retires the old key.
- On the pod network, an address is bound to an identity by the node that
  holds the pod (its interface, its record, the identity's signed claim),
  and a remote range to a node by WireGuard. A compromised node can act as
  any identity its own pods hold and cannot act as one held elsewhere. The
  API server is trusted for pods, Services and the assignment of ranges,
  as kube-proxy trusts it, and cannot forge announcements or claims.
  Policies stop packets on the nodes; they do not authenticate the
  application end to end.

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
| `TestFetchIntoLargerThanMemory` | 64 MiB from one chunk store to another over TLS with a 10 MiB budget on the growth of the live heap (it grows by under 2 MiB) |
| `TestFetchIntoResumes` | a move broken after four chunks resumes with another holder (one keeping a plain file, one a chunk store) that drops the connection once more; only the missing chunks move |
| `TestCorruptedChunkDetected` | one damaged chunk on the direct channel: earlier chunks kept, the damaged one not, nothing committed, `ErrDigestMismatch`; through the mailbox the holder refuses to send it; a manifest naming the digest but describing other content is not committed |
| `TestStreamMoveThroughMailbox` | 20 MiB from a relay-only holder with a window of 3: at most 4 messages in the mailbox at once, none left after |
| `TestStreamResumesAfterHolderRestart` | the holder restarts without memory mid-stream; the receiver asks again from the first missing chunk and every chunk moves once |
| `TestPushStream` | an object over the bundle limit sent with `SendBundle` goes as a stream; only the window waits while the recipient is away; delivered and acknowledged; a recipient with a smaller limit refuses and the sender learns `ErrTooLarge` |
| `TestLocalStoreFilesAndMigration` | files served in place by name and by content; paths refused; migration into the chunk store and announcement; non-overlapping restrictions allow nobody |
| `TestFetchByDigest`, `TestIsDigest`, `TestDirStoreByContent` | fetch by content; a holder serving other bytes under the digest fails with `ErrDigestMismatch`; lookup by content in a directory |
| `TestFetchByDigestThroughRelay` | fetch by content from a holder with only `api-relay`: the unsealed bytes are checked against the digest, a holder serving other bytes under it fails with `ErrDigestMismatch`, missing content is `ErrNoObject` |
| `TestContentAddressedDataPlansAMove` (plan) | move step present on another substrate, absent on the holder; priced and timed from the link; learned link time applied |
| `TestMoveRefusedByJurisdiction` (plan) | receiver outside the data's jurisdictions, path through a jurisdiction the data does not allow, request jurisdictions applied to the move, receiver without an identity |
| `TestMoveByIdentityThenCompute` (agent) | two in-process agents: the destination fetches the dataset by identity from the holder, checks the digest, keeps it, computes on it; the signed receipt and the result carry the move |
| `TestCorruptedHolderFailsTheMoveNotTheComputation` (agent) | a holder with corrupted bytes: problem back in the pool with `DataCorrupt`, a failure record, no receipt, nothing kept |
| `TestHolderPolicyRefusesTheMove` (agent) | the holder's policy refuses the receiver: `MoveRefused` |
| `TestDataForResolvesTheHolder`, `TestAfterFailedMoves`, `TestLearnMove` (scheduler) | resolution of the holder and refusals; what failed moves change; link learning scaled by measured bytes |
| `TestHolderChoicePerCandidate` (plan) | three holders: the cheapest in energy for min-energy, the fastest for fastest, the one behind a forbidden path never, fallbacks in order, refusing holders skipped, no move on a replica |
| `TestResultReturnIsPriced` (plan) | the return step from the link, its energy in the candidate, its start at the work's end, none on the holder itself, dropped when it would arrive after the deadline or has no link |
| `TestDataForReplicasAndAnnouncements`, `TestAfterFailedMovesWithReplicas`, `TestReturnFor` (scheduler) | listed and announced holders, silent ones left out, none at all; a corrupt holder dropped, a refusal kept per pair, failures per holder; `spec.returnTo` resolution |
| `TestMoveFallsBackToAnotherHolder` (agent) | the planned holder serves corrupted bytes; the destination falls back, computes on the right bytes, the receipt records the fallback, and the destination announces the data |
| `TestRelayOnlyHolderLargeMoveThenCompute` (agent) | a 1.5 MB dataset from a relay-only holder through Message objects on the fake API client, computed on and recorded as `api-relay` |
| `TestResultMovedBack` (agent) | the result pushed back to the holder, committed there under the result digest, acknowledged, recorded in the receipt and the result |

`go test ./pkg/relay` (on the client-go fake dynamic client):

| Test | What it checks |
|---|---|
| `TestMailboxOnObjects` | signatures survive the object; listing by recipient, kind and nonce; idempotent post; a relabelled object is not listed for the new label; delete; size limit |
| `TestStoreAndForwardThroughAPI` | a four-part bundle with B offline for two hours, then delivered and acknowledged, no objects left; a second bundle expires and is swept |
| `TestFetchThroughAPIRelay` | `Client.Fetch` through Message objects to an identity with only `api-relay`; a refusal comes back as such |
| `TestLargeMoveThroughAPIRelay` | 12 MiB (48 messages' worth) from a relay-only holder as a stream of Message objects with a window of 4: at most 4 objects at once, none left; a move given up halfway leaves at most a window, swept at its expiry |

`go test ./pkg/netid` (no root, no kernel; the decision of the pod network):

| Test | What it checks |
|---|---|
| `TestGoldenCluster` | a cluster dump (`testdata/cluster.yaml`) to bindings, services, policies, peers and problems (`cluster.summary`), the nftables script (`cluster.nft`, accepted by `nft -c` on kernels 6.8 and 6.17) and the tunnel configuration (`cluster.uapi`) |
| `TestWireGuardKeyIsTheBoxKey`, `TestWireGuardKeyMustBeSignedByTheIdentity` | the tunnel key is the published box key; two nodes agree on a secret; another identity's box key or signature is refused |
| `TestPoolAllocates`, `TestPoolDoesNotReuseAtOnce`, `TestPoolConcurrent`, `TestPoolRetain`, `TestPoolRejects` | addresses skip network, node and broadcast; repeated ADD and DEL; exhaustion; round robin; 40 concurrent plugin processes; GC; bad ranges and owners |
| `TestParseConf`, `TestNetworkListIsReadByThePlugin`, `TestRecords`, `TestPrefixesDoNotOverlap` | CNI configuration (versions, type, subnet, dataDir, MTU); the daemon's network list read back by the plugin; records; interface names |
| `TestAnnouncement`, `TestPins`, `TestPeersRefuseBadAnnouncements`, `TestUAPI` | tampered body, another key's signature, a signature without the purpose, copied to another node, a range not assigned, bad endpoints, a box key the identity did not sign; pin on first sight, refusal after a restart; one identity for two nodes; the userspace tunnel's configuration |
| `TestBindingClaims`, `TestBindingTrustsLocalRecords`, `TestBindingRejectsMalformedClaims` | claims on the pod and on the ServiceAccount; a proof for another account or namespace; an address in another node's range; host-network pods; the record wins over podIPs; an earlier pod's attachment is anonymous |
| `TestPolicyDecide`, `TestCompileClosesOnConflict` | jurisdiction, path through a forbidden jurisdiction, unregistered and doubly claimed identities, allow and deny lists, misspelt fields; conflicting or broken policies close the identity |
| `TestServicesFromSlices`, `TestSubstrateSelector`, `TestIdentityServiceFollowsMove`, `TestRulesetBasics` | ready endpoints, headless and empty services; selectors over substrates; the identity service and the policy follow a move under the same ClusterIP; atomic replacement, source rules, NodePort masquerade |

`go test ./pkg/cas`: round trips at chunk boundaries, a 96 MiB object
written, read and committed with a 12 MiB heap budget, a damaged chunk
detected at that chunk, commits refused for missing chunks, a lying digest,
reordered chunks, a wrong size or an oversized chunk, names, listing and
pruning.

`deploy/kubepkg/physis` checks that the chart and the distribution addon
carry the same CRDs as `deploy/crds.yaml`.

## What remains design

- **The relay at scale.** Agents poll the mailbox every second with a label
  selector; a watch, and a mailbox per namespace or site, would be the
  next steps. Streams keep the API server's load to a window per stream, but
  every byte still passes through etcd, which is not a data plane: a
  direct endpoint, or an object store between sites, is the way for large
  data. A sender that restarts forgets its pushed streams; their posted
  window still arrives, the rest does not until it is sent again. Custody
  is end to end (the mailbox, then the recipient); there are no
  intermediate custodians between sites.
- **Data placement.** A problem names one dataset. Replicas exist where data
  was put or moved; nothing creates them ahead of demand, keeps a number of
  them, or removes them. Parallel fetching of chunks from several holders at
  once is not done (holders are tried one after another). Random and digits
  instances are generated or bundled, so for them the moved dataset is
  checked and recorded but does not change the input. The link's energy is
  the model's; only its time is measured. The result's return is measured
  but not learned from.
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
- **The pod network on kuberoot and at scale.** physis-netd and physis-cni
  ran on two bare Linux machines and on a two-node k3s; on kuberoot (the
  distribution of `hack/physis-net-distro.sh`, whose kernel has no
  WireGuard, so the userspace tunnel is used) they have not run yet. IPv4 only; no
  session affinity, externalTrafficPolicy Local, LoadBalancer, hostPort or
  NetworkPolicy objects; the whole table is rewritten on every change,
  which is fine for hundreds of services, not for tens of thousands;
  conntrack is not flushed when a policy closes. Rotating a node's key
  needs an operator to remove its pin. Enforcement in eBPF, and replacing
  the cluster-wide flat address space by links between sites, are design.
- **Proof of location.** Jurisdiction is declared, not attested.

## Relation to the article's network section

| Point of the article | Status |
|---|---|
| 1. Addressing by identity, not by IP | Implemented for substrates: address, resolution, re-resolution after a move; with physis-netd, pods bound to identities by signed claims and Services that lead to an identity, wherever it runs. Data and mandates: design |
| 2. Link as an object with a price | Implemented earlier (`Link`, TC-17) |
| 3. Data movement as a planned operation | Implemented for one content-addressed dataset with replicas: the plan carries a move step from the cheapest holder with fallbacks, the destination executes it by identity chunk by chunk (resumable, also through the mailbox) before computing, the digest is checked per chunk and end to end, the receipt records it, measured moves correct the link's time, and a requested return of the result is a priced step |
| 4. Transport by context | Design |
| 5. Policy by purpose and jurisdiction | Implemented in the planner, at the sending agent by authenticated identity, and with physis-netd on the nodes for pod traffic, by identity and jurisdiction in nftables |
| 6. Mutual authentication by default | Implemented on the identity channel (TLS 1.3 with identity keys; relay messages sealed to the recipient and signed by the sender); with physis-netd, node to node pod traffic is WireGuard between keys bound to node identities; pod to pod it is the binding by the nodes, not mutual authentication of the workloads |
| 7. No global flat address space | Partly: the identity channel needs only that the endpoint be reachable, or the API server for the relay; the cluster's own pod network stays as it is |

The migration path the article describes, "first links and the price of
moving as objects next to the existing network, then data movement as a
plan step, then identity replacing IP in policies and receipts", has now
taken its second step, data movement as a plan step, and part of the third:
identity replaces IP for moving data, for the decision whether to send it
and in the receipt that records the move.
