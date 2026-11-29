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

The transports are `https`, the agent's own listener, `api-relay`, meaning
reachable through sealed messages kept by the API server (see "The
relay"), and, when the agent runs with `-transports`, `quic`, `mptcp` and
`homa` (see "Transport by context"). Next to the key, every agent that holds its key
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
speed. Undeclared paths have no speed to correct. The agent reports the
transport and the link the data really came over (`result.moveVia`,
`result.moveLink`), and the scheduler learns only from direct moves over
the link it predicted: a move through the mailbox runs at the speed of the
API server, and one from a fallback holder came over another link. On the
cluster both had first been folded into the planned link and made the next
direct move look two to three times slower than it was.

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
at most a window and the manifest pages, is swept with it. The receiver's
progress reports, except the last one, expire after `ProgressTTL` (5 min)
rather than with the stream: the reports it posts to a holder that went
away are read by nobody once the holder comes back without memory of the
stream and is asked again under a new nonce. Limits are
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

### Transport by context

A transfer between identities is no longer tied to one wire. The protocol
stays the same (ranged reads of a named or content-addressed object, the
digest announced at the first chunk, resume from any offset), and four
transports carry it (`pkg/identity/transport.go`):

| Transport | Wire | Identity |
|---|---|---|
| `https` | HTTP/1.1 over TLS 1.3 over TCP, as before | the TLS certificate key is the identity key |
| `mptcp` | the same on a socket with Multipath TCP requested (`net.Dialer.SetMultipathTCP`, `net.ListenConfig.SetMultipathTCP`) | as `https` |
| `quic` | HTTP/3 over QUIC (quic-go), one QUIC stream per chunk | TLS 1.3 inside QUIC with the same identity certificate on both sides, ALPN `h3`, no session tickets, 0-RTT refused (`DialAddr`, `Allow0RTT: false`) |
| `homa` | the Homa kernel transport, one RPC per chunk (at most 960 KiB, Homa's message limit is 1,000,000 bytes) | a message session (`rpc.go`), below |

An MPTCP connection reports whether the kernel actually negotiated
Multipath TCP (`(*net.TCPConn).MultipathTCP`): the result says `mptcp` only
then and `https` when the connection came up as plain TCP, with the
requested transport in `Fetched.Asked`. The MPTCP listener counts accepted
connections of each kind (`Listener.Conns`). Go implements MPTCP only on
Linux; elsewhere `MPTCP().Available()` says so and selection skips it.

**Homa** carries messages, not a byte stream, so TLS cannot run on it, and
Homa has no encryption or identity of its own. A Homa transfer therefore
runs a small session of its own. The caller sends its identity, the
identity it wants, a fresh X25519 key, a nonce and the time, signed with
its identity key; the callee checks the signature and that the time is
within two minutes, and answers with its own fresh X25519 key and a session
number, signed over everything both sides sent. Both derive one AES-256-GCM
key with HKDF-SHA256 from the X25519 secret, salted with a hash of the
exchange. Every chunk is then one sealed request and one sealed response,
numbered; the number is the GCM nonce with the direction, and the callee
refuses a number it has seen. Refusals by policy travel sealed. Session
keys are ephemeral, so this channel has forward secrecy. The socket
binding (`homa_linux.go`, linux/amd64 and linux/arm64) follows the UAPI
`homa.h` of HomaModule: `socket(AF_INET6, SOCK_DGRAM, IPPROTO_HOMA=146)`,
a receive region registered with `SO_HOMA_RCVBUF`, `SO_HOMA_SERVER` on
servers, `sendmsg` with `homa_sendmsg_args` in `msg_control` (with
`msg_controllen` 0, which Homa requires) and `HOMA_SENDMSG_PRIVATE` so that
a response is awaited by its RPC id, and `recvmsg` with `homa_recvmsg_args`,
returning the receive pages on the next call. `HomaAvailable` opens a Homa
socket to see whether the protocol exists; where it does not, the
transport is unavailable, the agent does not publish it, and selection
skips it with the reason. Homa servers need a port below 32768.

**Publishing.** With `-transports quic,mptcp,homa` the agent starts the
extra transports on the port of `-listen` (QUIC on UDP, Homa on its own
port space, MPTCP on the TCP socket itself, which still accepts plain TCP)
and publishes only those that started:

```yaml
status:
  endpoints:
  - {transport: https, address: 10.0.3.7:7443}
  - {transport: mptcp, address: 10.0.3.7:7443, paths: 2}
  - {transport: quic, address: 10.0.3.7:7443}
  - {transport: homa, address: 10.0.3.7:7443}
```

`paths` (new, optional) is how many network paths the substrate has:
`-paths`, or the count of up interfaces with a routable address.

**Selection** (`Choose`, `choose.go`) orders the transports per transfer
from what both sides offer and where they are:

- inside one data centre (the same zone, or zones joined by a declared
  link with latency under 0.5 ms): `homa` when both sides have it, then
  `mptcp` when both have several paths, then `https`, then `quic`;
- between zones: `mptcp` when both have several paths, then `quic`, then
  `https`; `homa` is never used between sites;
- when the locality is unknown (the fetching side has no zone): `https`
  first, as before.

A transport the fetching host cannot use (`Available`) and one the peer does
not publish are skipped, and the reason string says so, for example
`between zones FR and DE: quic, then https (skipped mptcp: one path (here
1, peer 1); homa: for use inside one data centre only)`. A failing
transport is demoted for the rest of the fetch: the client re-resolves and
continues from the last byte on the next transport; `Fetched.Fallbacks`
lists the transports that failed, `Fetched.Reason` the choice, `Fetched.Via`
the transport actually used. The chunked move of a plan step (`FetchInto`)
uses the same selection over the HTTP transports (`https`, `mptcp`, `quic`),
since manifests are served over HTTP; `Moved.Via` and `Moved.Reason` carry
the result, and the receipt's `move.via` takes the new values.

**What ran where.** The unit and end-to-end tests below ran on macOS (Go
1.26.5, darwin/arm64), where MPTCP and Homa are unavailable and their
fallbacks are what is exercised, and on two Ubuntu 24.04 VMs (lnx1, lnx2;
4 vCPU, MTU 1400 on a cluster network) first on Linux 6.8 and then on
6.17.0 with HomaModule (main, commit 5cb0ec2) built and loaded, where
`TestMPTCPNegotiated` and `TestHomaLoopback` ran instead of being skipped.
HomaModule does not build against 6.8. The measurements
(`hack/transport-bench.sh`, raw output in `results/transport-lnx.txt`) fetch
one object chunk by chunk, one chunk at a time, so every chunk costs at
least one round trip; they compare the transports under this protocol, not
the transports' best throughput. In MB/s, three or five rounds each:

| Path | https | mptcp | quic | homa |
|---|---|---|---|---|
| lnx2 loopback, 32 MiB | 31–42 | 24–33 | 34–37 | 33–35 |
| veth pair, 1 ms each way, 8 MiB | 33–41 | 39–60 | 49–59 | 25–30 |
| veth, 25 ms each way | 4.0–5.3 | 8.0–8.9 | 6.3–6.7 | 2.9–3.0 |
| veth, 25 ms and 1 % loss each way | 0.6–0.8 | 0.4–1.7 | 0.7–0.9 | 2.8–2.9 |
| veth, 80 ms and 2 % loss each way | 0.1 | 0.1 | 0.2 | fails |
| lnx1 → lnx2, 0.5–1.2 ms RTT, 32 MiB | 17–26 | 23–31 | 17–22 | 1.3–1.4 (TCP hijacking, below) |

Homa times out at 160 ms of round trip even without loss: its timers are
made for a data centre, which is why selection never uses it between
sites. With 1 % loss at 50 ms round trip it kept its rate while the TCP
and QUIC transfers lost five to ten times theirs. Between the two VMs
native Homa packets (IP protocol 146) leave lnx1 and never reach lnx2:
the cluster network passes only the usual protocols. With Homa's TCP
hijacking (`net.homa.hijack_tcp=1`, Homa packets dressed as TCP segments)
they pass, but with heavy resends (the client sent over 100,000 RESEND
packets per core) and 1.3 MB/s; the cause was not taken further, and
hijacking was turned off again after the run. MPTCP was negotiated on
every Linux run, but over one path: neither VM has a second interface, and
no MPTCP path-manager endpoints were configured, so aggregation and
survival of a lost path were not exercised. quic-go could not raise the
UDP receive buffer (`net.core.rmem_max` left at its default), which limits
QUIC here. Between the nodes of the kuberoot cluster, see "What ran on the
servers": QUIC between zones and TCP inside one, the fallback from QUIC to
TCP, and neither MPTCP nor Homa, which the kuberoot kernel does not have.
### Contact windows

A `Link` may carry a contact plan, as delay-tolerant networking describes
scheduled contacts (RFC 4838): the windows in which the link carries data,
in UTC, and possibly a disruption, a stretch in which it carries nothing
whatever the plan says. A link with no windows is always up outside a
disruption, which is what every link was before, so existing links and
plans do not change.

```yaml
apiVersion: physis.kuberoot.dev/v1alpha1
kind: Link
metadata: {name: de-fr}
spec:
  from: DE
  to: FR
  jPerByte: 4.77e-06
  bytesPerSecond: 1.25e+8
  latencySeconds: 0.012
  source: "leased line, booked slots"
  windows:
  - {periodSeconds: 5640, offsetSeconds: 1200, durationSeconds: 600}  # a pass every 94 min
  - {cron: "0 2 * * *", durationSeconds: 10800}                       # 02:00-05:00 every night
  - {start: "2026-11-10T09:00:00Z", end: "2026-11-10T11:00:00Z"}       # a booked slot
  disrupted: {since: "2026-11-09T18:00:00Z", until: "2026-11-09T20:00:00Z", reason: "maintenance"}
```

A recurring window repeats every `periodSeconds` from `offsetSeconds` after
the Unix epoch and lasts `durationSeconds`; a cron window starts at every
minute a five-field expression (minute, hour, day of month, month, day of
week, with lists, ranges and steps) matches; an explicit one is
`[start, end)`. Overlapping windows merge. A malformed window opens nothing,
so a link whose contact plan cannot be read is closed, not open. A
disruption without `until` closes the link until it is removed.

**Planning.** When the data of a problem crosses a scheduled link (a move
step of `spec.data`, or data named by `dataZone`/`dataBytes`), the planner
places the transfer in the first windows from the planning time that carry
it (`plan.Transfer`): in one window when the move cannot resume, or split
across several when it can, paying the link's latency once per window. A
move from holders that all publish a direct endpoint resumes (the chunked
fetch keeps every chunk it has), so the scheduler marks it resumable; one
from a holder reachable only through the relay is placed in one window. The
work starts when the data has arrived, so the wait for a window counts
against the deadline. A result that goes back over a scheduled link
(`spec.returnTo`) is placed the same way after the work, and its arrival is
what the deadline is checked against. A candidate whose data or result no
window carries in time is dropped with the reason code `NoContact`, and the
reason names the link and its windows, for example:

```text
cpu-fr local/s10: link de-fr is scheduled: the move uses 1 window(s) [05:59:50-07:00:00Z] and arrives 2026-07-01T06:00:00Z, then the work finishes after the deadline
cpu-fr: link de-fr: the link is disrupted (fibre cut) before the deadline 2026-07-01T06:00:00Z
```

The move step of a chosen plan carries the windows it uses, from when the
move may start in each to the window's end, the time the data waits for
them and a note:

```yaml
move:
  start: "2026-07-01T01:00:00Z"
  seconds: 10
  windows:
  - {start: "2026-07-01T01:00:00Z", end: "2026-07-01T01:00:06Z"}
  - {start: "2026-07-01T02:00:00Z", end: "2026-07-01T02:00:06Z"}
  waitSeconds: 3604
  note: "link de-fr is scheduled: the move uses 2 window(s) [01:00:00-01:00:06Z 02:00:00-02:00:06Z] and arrives 2026-07-01T02:00:04Z"
```

The move takes the first windows that carry it, so deferred work holds its
data on site until it starts; the choice among replicas is still made by
price and time before the windows are applied.

**Execution.** The destination claims the problem at the move's start (the
first window) and runs the chunked fetch only inside the listed windows:
when a window ends the fetch is stopped, the chunks already kept stay in
the store, and the next window continues from the first missing chunk. A
move that does not complete in its windows fails with `MoveFailed`. The
measured move time is the time inside windows only, so the link's learned
speed does not absorb the waits. Fallback holders are fetched from without
windows (their links were not planned). A result with a return step is
released into the mailbox when its first window opens.

**Bundles.** `identity.Outbox` keeps a bundle with its sender while the
declared link from the sender's zone to the recipient's is down and leaves
it in the mailbox when a window opens; on an unscheduled link, or with no
link declared, it goes at once. The expiry is fixed when the bundle is
handed over, so the wait counts against it, and a bundle whose window
comes after its expiry is dropped rather than sent late. The sender's
policy is checked when the bundle is handed over and again at release.
`-send` goes through it.

### Location attestation

Until now a substrate's jurisdiction was what its Substrate declared. It
can now be attested from how fast the substrate answers, by
constraint-based geolocation (Gueye, Ziviani, Crovella and Fdida, 2006)
used as a check rather than an estimate.

**Anchors.** An anchor is an agent whose position is known. An operator,
registered with the control plane as a principal (the ConfigMap
`principals`, as for mandates), declares each anchor's identity, latitude,
longitude and uncertainty, signs the declaration with their key, and puts
it into the ConfigMap `anchors` of the system namespace
(`physis-locate declare`). The declaration expires (`notAfter`). The
position of an anchor is the one thing taken on trust, so it is a person's
signed statement, not something an agent says about itself.

**Measurement.** An agent with `-anchor` challenges every substrate that
publishes a direct endpoint and answers challenges (`-locatable`). Over one
TLS connection keyed by both identities, opened by a first exchange, it
sends a fresh 32-byte nonce signed with its own identity key; the
substrate checks that the challenge is signed by the peer of the
connection and answers with its identity key's signature over the nonce,
both identities and the purpose `locate`. The anchor checks every answer
against the substrate's key and that nonce; one wrong answer (another key,
an answer to an earlier nonce) fails the whole probe. A round leaves out
substrates silent for over two minutes, gives each measurement ten
seconds and measures up to eight substrates at once (`locate.Anchoring`
`StaleAfter`, `Timeout`, `Parallel`), so that endpoints an anchor cannot
reach do not hold up the round; concurrency can only add delay. Of several challenges
(`-anchor-probes`) the fastest round trip counts. The anchor signs a
measurement (anchor, target, nonce, the target's answer, round trip, number
of challenges, time) and keeps its latest one for each substrate in that
substrate's `Attestation`.

**Geometry.** A round trip of t milliseconds bounds the distance between
anchor and substrate by c_fiber * t / 2, with c_fiber = 2/3 c, about 100 km
per millisecond of round trip; the anchor's uncertainty is added. The
substrate lies in the intersection of the discs. The zone is attested when
that region lies inside the outline of the zone the substrate declares:
the region's boundary is sampled every 5 km and must be in the zone, and
the zone's outline, sampled likewise, must not come within twice that of
the region (a neighbour or a hole reaching into it). The test errs only
towards refusing. The verdict is `Attested`, `Refuted` (the whole region is
outside the zone), `Inconclusive` (the region reaches outside; closer
anchors are needed), `Inconsistent` (the discs do not meet: an anchor's
position or measurement is wrong) or `Insufficient` (too few valid, fresh
measurements from distinct anchors, or no outline for the zone).

The jurisdiction attested is that of the zone's territory: FR, DE and PL
are under EU, GB under UK. A substrate in France whose operator declares
another jurisdiction is not attested, because the measurement says where
the machine is, not whose law its operator is under.

**Zones.** Coarse outlines of FR (mainland), DE, PL and GB (the main
island) ship in `pkg/locate/zones.geojson`, drawn by hand from coastline
and border landmarks and good to a few tens of kilometres. A coarse outline
makes a substrate near a coast or a border harder to attest (the region
must clear the outline), not easier. To add a zone or sharpen one, write a
GeoJSON FeatureCollection of Polygon or MultiPolygon features with the
properties `zone` and `jurisdiction`, coordinates `[lon, lat]`, no holes,
and pass it with `-zones` to the scheduler and the agents; a zone in the
file replaces the built-in one of the same name.

**Confidence and freshness.** A measurement counts for
`-attestation-max-age` (1 h); the attestation expires that long after its
oldest measurement. The confidence is the share of the anchors used
without which the zone would still be attested: 1 means no single anchor
decides, so one anchor that lies could not have made the attestation
alone; 0 means one anchor carries it. The margin is the least distance from
the region to the zone's outline.

**The Attestation object.** One per substrate, cluster-scoped, named after
it. It is a resource of its own, not a condition in the Substrate's status,
because the agent rewrites its whole status with every heartbeat (a
condition written by others would be erased) and because the writers are
the anchors, several of them, not the substrate being attested. Each anchor
replaces only its own measurement, with optimistic concurrency, and writes
the verdict it computed into the status for people. Nobody who relies on an
attestation reads that status: the scheduler and a sending agent read the
measurements, verify each against the anchors declared by trusted
principals, and decide themselves.

```text
$ kubectl get attestations
NAME     STATUS        ZONE   CONFIDENCE   EXPIRES
honest   Attested      FR     1            2026-11-09T13:04:11Z
liar     Refuted       GB     0
```

**Policy.** A problem with `spec.attestedLocation: true` is planned only on
substrates whose declared zone and jurisdiction are attested now, with at
least `-attestation-min-anchors` anchors (2) and the confidence of
`-attestation-min-confidence` (0); the others are dropped with the reason
code `LocationNotAttested` and why. An agent with `-require-attested`
sends data (direct channel, relay, bundles, streams) only to receivers
whose zone is attested, and refuses others with `ErrRefused` and the
verdict.

**What it proves.** An upper bound on distance from each anchor, nothing
more. Delay can be added but not removed: a substrate, or a proxy relaying
for it, can appear farther than it is, never closer, because a proxy that
does not hold the key must carry the challenge to the key and back. A lie
makes the discs larger and can only turn an attestation into a refusal.
The check does not stop an anchor that lies about its position or its
measurement, or colludes with the substrate: anchors are trusted, which is
why they are declared and signed by an operator and why the confidence
says whether any single one decides. Measured over the internet, round
trips include queues and detours, so discs are wide and only anchors close
to a substrate can attest it; inside one site everything is within a few
tens of kilometres. A key copied to another machine is a different problem
(the machine answering holds the key) that attestation does not address.

### Forward secrecy: signed prekeys

Sealing to the box key alone has no forward secrecy: the box key is
derived from the identity key, so whoever later obtains an identity key
opens every message sealed to it that they kept. An agent started with
`-prekeys` adds the signed prekeys of Signal's X3DH:

```yaml
status:
  prekeys:
  - id: 3f1c9a07b2e45d18          # first 8 bytes of SHA-256 of the key
    key: 9d0e...                  # X25519, hex
    expires: "2026-11-11T12:00:00Z"
    signature: 5ab2...            # identity key over id, key and expiry
```

`identity.PrekeyStore` makes a prekey with a lifetime of `-prekey-lifetime`
(48 h by default) and a new one when the freshest has less than half its
lifetime left, so a published prekey always outlives a message of up to
half the lifetime. Private parts are kept in `<state>/prekeys/<id>.prekey`
(0600), so a restarted agent still opens what was sealed to its live
prekeys, and are erased when the prekey expires: the store forgets the key,
overwrites the file with zeros and removes it. Every look-up erases expired
prekeys first, so an expired prekey never opens anything even if the agent
did not get round to rotating.

A sender (`newMessage`, for requests, answers, bundles, acknowledgements
and streams alike) picks, among the recipient's prekeys whose signature
verifies against its identity, whose ID is the hash of the key and that
outlive the message, the one published last. The sealing secret is then
both agreements, ephemeral key with box key and ephemeral key with prekey,
fed to HKDF with a derivation bound to both identities, the box key, the
prekey and its ID. The prekey's ID is in the message header
(`spec.prekey` of the Message object), so it is signed with the rest and
is part of the authenticated data: removing it, changing it or re-signing
the message as someone else leaves a message that does not verify or does
not open. Opening needs the identity key (for the box-key agreement) and
the prekey's private part; after the prekey is erased, the message is
closed to the recipient and to anyone who takes the identity key later.
The sender's ephemeral key is never stored.

A message that would outlive every published prekey (a TTL over half the
lifetime), and every message to an identity that publishes no prekeys, is
sealed to the box key alone, as before. Whoever can write a Substrate's
status can remove its prekeys (not forge them) and so force that older
sealing; the mailbox policy below lets only the agent itself write its
Substrate.

### Workload and mandate identities

Substrates are not the only identities any more. A problem carries the
signature of whoever asked for it, and mandates name the keys they delegate
to (`pkg/submit`, `pkg/mandate`):

```yaml
# Mandate (signed by the person's key, as before; delegates are part of it)
spec:
  principal: anna
  namespace: team-a
  delegates:
  - {identity: "physis:k2x4...", name: planner-bot, notAfter: "2026-11-30T00:00:00Z"}
  key: 65592fbb...
  signature: ...
---
# Problem
spec:
  mandate: anna
  requestID: job-42
  data: {digest: "sha256:9f2c...", bytes: 245760, holder: "physis:mvmz..."}
  submission:
    signer: physis:k2x4...                 # the delegate's key, or the person's
    mandate: mandate:sha256:5e1d...        # the identity of the mandate signed under
    signature: <base64>
```

The chain is a chain of signatures. The person's key signs the mandate; the
mandate's identity is its content address, `mandate:sha256:` over the
signed body and signature, so any change to it, a delegate added or a
budget raised, is another mandate. The mandate names the delegate keys. A
delegate (or the person) signs the **workload identity**,
`workload:sha256:` over the namespace, the spec without `submission` (the
JSON of `v1alpha1.ProblemSpec`, which encoding/json writes in field order)
and the mandate's identity. The spec names the dataset by digest
(`spec.data`), so the signature covers the data too. The substrate's key
signs the receipt, which records:

```yaml
workload: workload:sha256:...
submitter: physis:k2x4...
mandateID: mandate:sha256:...
submissionSignature: <base64>
dataDigest: sha256:9f2c...
```

The signature is over the workload identity itself, so a receipt alone
shows, checkably and offline (`submit.VerifySignature`), which key asked
for the result; with the problem's spec one checks that the workload
identity is that spec's, and with the mandate that the key was delegated.

**Checks.** The scheduler checks a submission against the mandate, after
the mandate itself is verified against the trusted principals and before
anything is planned, and records `status.workload`. The agent checks it
again, reading the mandate and the principals itself, after it claims and
before it moves data or computes: it does not take the scheduler's word.
A refusal rejects the problem with a code:

| Code | Cause |
|---|---|
| `SignatureMissing` | `-require-signed` is on and the problem has no `spec.submission` |
| `SignatureInvalid` | the signature does not verify over this namespace, spec and mandate; the signer is malformed; it was signed under another version of the mandate; or there is no `requestID` |
| `SignerNotDelegated` | the signature verifies, but the key is neither the principal's nor a delegate's valid now, or the problem names no mandate |

`-require-signed` (scheduler and agent, off by default) makes a submission
mandatory; a submission that is present is checked either way, since a
claim that does not hold must not pass. A signed problem must carry a
`requestID`: a copy replayed under another name is then refused as
`Duplicate` by the existing idempotency check, which a signature over a
nameless spec would not otherwise prevent. When the agent cannot read the
mandate (the API is unreachable), it returns the problem to the pool
instead of rejecting it.

The agent's ClusterRole gains `get` on `mandates`, and its Role in the
system namespace `get` on the `principals` ConfigMap, for this check.

### SPIFFE

Meshes do not check self-certifying keys; they check that a certificate
chains to a trust bundle and carries a SPIFFE ID. `pkg/svid` maps physis
identities to SPIFFE IDs in a trust domain (`physis.local` by default):

| physis | SPIFFE ID |
|---|---|
| substrate `physis:<addr>` | `spiffe://<td>/substrate/<addr>` |
| delegate key `physis:<addr>` | `spiffe://<td>/agent/<addr>` |
| problem `ns/name` | `spiffe://<td>/workload/<ns>/<name>` |
| mandate `ns/name` | `spiffe://<td>/mandate/<ns>/<name>` |

**Issuing.** `physis-ca` (new command, `deploy/spiffe.yaml`, chart value
`spiffe.enabled`) is the trust domain's CA: an ECDSA P-256 key and a
self-signed CA certificate carrying `spiffe://<td>` (kept in `-ca-dir`,
and with `-key-secret`, which the chart sets, in one Secret with the
issuer's identity key, so that a restarted CA is the same CA with the same
identity: agents pin that identity and meshes trust that certificate).
It serves `POST /physis/v1/svid` on the identity channel, with its own
physis identity. The caller proves its identity in the TLS 1.3 handshake
and sends a PKCS#10 request signed by a fresh ECDSA key of its own; the
identity key never leaves the agent, and a request over an Ed25519 key is
refused (it would read as a self-signed identity certificate). The CA
decides from the API, on every request:

- a substrate SVID only to the identity of exactly one live Substrate;
- an agent SVID only to a key some verified mandate delegates to now;
- a workload SVID only to the substrate that has the problem claimed and
  running;
- a mandate SVID only to the mandate's principal or a delegate.

SVIDs are short-lived (`-ttl`, 1 h by default), never outlive the CA, have
exactly one URI SAN, are not CAs and serve both ends of mutual TLS. The
caller pins the CA's physis identity (`-svid-ca-id`), so the bundle it gets
back comes from the CA it meant, without trust on first use, and it
verifies the chain with go-spiffe before using it. The CA publishes the
bundle (PEM and the SPIFFE bundle format), its identity and endpoint in the
ConfigMap `physis-trust-bundle`.

**Serving.** An agent started with `-svid-ca host:port -svid-ca-id
physis:...` keeps its substrate SVID and renews it at half its lifetime,
holds a workload SVID for every problem while it runs it, and drops it
after. With `-svid-dir` it writes `svid.pem`, `svid_key.pem` (0600) and
`svid_bundle.pem`, replaced whole on every rotation, the names and format
spiffe-helper uses. With `-workload-api path` it serves the X.509 part of
the SPIFFE Workload API (`FetchX509SVID`, `FetchX509Bundles`, streaming
again on every rotation) on a unix socket, on the protobuf definitions
go-spiffe ships; the JWT calls answer Unimplemented, and calls without the
`workload.spiffe.io: true` header are refused as the specification
requires. SPIRE attests the calling process and hands out only its
registered SVIDs; this server does not: the socket is created 0600, so the
attestation is the file's owner, which separates the agent's pod or user
from others and not workloads from each other on one host.

**Accepting SVID peers.** With `-svid-ca` the identity endpoint also
accepts a peer that presents an X.509-SVID of a substrate or agent key of
the trust domain: the chain is verified with go-spiffe
(`x509svid.ParseAndVerify`) and the SPIFFE ID is mapped back to the physis
identity, which then goes through the same resolution and policy as any
peer (`identity.PeerMapper`, `Server.Peers`, `Client.Peers`). Self-signed
identity certificates are accepted side by side. Accepting an SVID trusts
the CA to have checked possession of the identity, which is what
`physis-ca` does over the identity channel. With `-listen-svid` the agent
also serves its objects on a second listener configured with go-spiffe's
`tlsconfig.MTLSServerConfig`: plain SPIFFE mutual TLS, presenting the
substrate SVID and accepting members of the trust domain, so a mesh
client that knows nothing of physis is served by policy as the substrate
its SVID names.

### The mailbox policy

RBAC cannot restrict an agent to deleting only its own Message objects: a
Role names resources and verbs, not owners. `deploy/mailbox-policy.yaml`
(chart value `mailboxPolicy.enabled`, off by default) adds owners in the
API server with two ValidatingAdmissionPolicies (CEL,
`admissionregistration.k8s.io/v1`, Kubernetes 1.30+):

1. **Distinguishable agents.** Every agent runs under a ServiceAccount of
   its own, `physis-agent-<substrate>`, with the bindings of `physis-agent`
   (the chart creates one per fleet entry and binds them). The policy
   `physis-substrate-owner` lets such an account create, update or delete
   only the Substrate named after it, status included. So only
   `physis-agent-s` can publish the key in substrate `s`'s status, its box
   key and its prekeys.
2. **The mapping.** CEL in admission cannot read Substrate objects, so the
   scheduler (`-mailbox-identities physis-mailbox-identities`) writes a
   ConfigMap from them: the identity's address without `physis:` to the
   user `system:serviceaccount:<ns>:physis-agent-<substrate>`. A key two
   substrates claim maps to nobody. Agents cannot write the ConfigMap.
3. **The messages.** The policy `physis-mailbox`, bound with that ConfigMap
   as its parameter (`parameterNotFoundAction: Deny`) to the mailbox's
   namespace, holds every ServiceAccount of the namespace to these rules;
   administrators outside it are not held:
   - CREATE only when `params.data[spec.from without physis:]` is the
     requester, and the label `physis.kuberoot.dev/to` names `spec.to`;
   - no UPDATE at all, so labels cannot be moved to take a message;
   - DELETE only when `params.data[spec.to without physis:]` of the old
     object is the requester, or the requester is the sweeper,
     `physis-scheduler` of the namespace.

Expired messages addressed to others are now the sweeper's: the scheduler
with `-sweep-messages` deletes them (a Role `physis-scheduler-mailbox`
grants it `list, delete` on messages and the ConfigMap it writes). An
agent's own sweep skips what the policy refuses. CEL in Kubernetes has no
clock, so the policy cannot check that what the sweeper deletes has
expired; the sweeper is trusted to delete only expired messages, as any
account allowed to delete would be. Until the scheduler has written the
mapping, agents cannot post; with the policy applied and agents still on
the shared `physis-agent` account, no agent can post. The policy is
therefore off unless agents are deployed per ServiceAccount.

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
gone for two minutes, and released those twenty.

**On kuberoot.** `hack/physis-net-cluster.sh` builds the distribution of
`hack/physis-net-distro.sh` for amd64 in the workshop builder; two VMs
booted it with `kuberoot.pod-network=none` and formed one cluster
(kuberoot 0.1.0-dev physis-net, Linux 6.18.55, Kubernetes 1.37.1). There
physis-netd is the only pod network and Service proxy, a node service in
the place of kube-proxy, and every check of `hack/physis-net-e2e.sh`
passed (`results/netd-kuberoot.txt`, with physis-netd's own logs read
from the node API): pod to pod across the nodes, a ClusterIP Service by
address and by DNS name, an identity service and a substrate-selector
service, the identity service keeping its ClusterIP while following the
identity to the other node, and under an EU policy the EU client admitted
and the UK client refused. The kuberoot kernel has no WireGuard; the
daemon said so (`kernel WireGuard unavailable (operation not supported);
using wireguard-go in process`) and the tunnel between the nodes was the
userspace one, so it has now run under Kubernetes too. The second node
first came up as a cluster of its own, with that cluster's pod range,
and when it joined the first, physis-netd took the new range and rewrote
the network list. Its first second of watches was refused (the RBAC
add-on was applied after the daemon started) and retried.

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
endpoints, so existing stands and the conformance suite are unchanged. The
chart passes flags to every agent and to the scheduler with the values
`agentArgs` and `schedulerArgs`.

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
| `-transports quic,mptcp,homa` | extra transports of the identity endpoint, on the port of `-listen`; each is published only if it started here (Homa needs the module and a port below 32768, MPTCP needs Linux with `net.mptcp.enabled=1`) |
| `-paths N` | network paths published with the `mptcp` endpoint and used by selection (default: up interfaces with a routable address) |
| `-locatable` | answer anchors' location challenges on the identity endpoint |
| `-anchor` `-anchor-interval 10m` `-anchor-probes 10` | act as a location anchor: measure every substrate with a direct endpoint and record the signed measurement in its `Attestation` |
| `-require-attested` | send data only to receivers whose declared zone and jurisdiction are attested |
| `-zones file` `-attestation-max-age 1h` `-attestation-min-anchors 2` | zone outlines added to the built-in ones, and how attestations are judged (the scheduler takes the same flags, and `-attestation-min-confidence`) |
| `-prekeys` `-prekey-lifetime 48h` | publish signed prekeys and erase them when they expire: relayed messages to this identity get forward secrecy |
| `-require-signed` | run only problems whose `spec.submission` verifies against their mandate (the scheduler has a flag of the same name) |
| `-svid-ca host:port` `-svid-ca-id physis:...` `-trust-domain` | keep X.509-SVIDs from the trust domain's CA and accept SVID peers on the identity endpoint |
| `-svid-dir dir` | write the substrate's SVID, key and bundle as spiffe-helper does |
| `-workload-api path` | serve the SPIFFE Workload API (X.509) on a unix socket |
| `-listen-svid :7444` | serve the objects with plain SPIFFE mutual TLS for mesh clients |

Every agent that holds its key publishes its box key, with or without these
flags, so that answers and bundles can be sealed to it. The mailbox is in
the agent's namespace (`-namespace`, from `POD_NAMESPACE`, default
`physis-system`).

The agent's ClusterRole gains `get, list, watch` on `links` (in
`deploy/rbac.yaml` and the chart), for the path policy. A Role
`physis-agent-mailbox` in the agents' namespace grants `create, get, list,
watch, delete` on `messages`. RBAC cannot tell whose a message is; the
signatures do. An agent can read other agents' messages only as sealed
bytes and cannot write one in another's name; without the mailbox policy,
deleting another agent's message is the most it can do, and that is a lost
message, as on any network. With the mailbox policy and per-agent
ServiceAccounts the API server refuses that too.

For location attestation the agent's ClusterRole gains `get, list, watch,
create, update` on `attestations`, and its Role `physis-agent-keys` `get`
on the ConfigMap `anchors` next to `principals`; the scheduler gains `get, list,
watch` on `attestations` and `get` on `anchors`. An agent cannot forge or
alter a measurement (it would not verify); deleting one is the most it can
do, and that turns an attestation into a refusal.

A stand run (envtest control plane with no nodes, three agents, B in DE/EU
serving a 3 MB file to EU only): A in FR/EU fetched it and the bytes
matched; C in GB/UK was refused with "substrate c is under jurisdiction UK,
the data allows [EU]"; B was restarted on another port, published the new
endpoint, and A fetched again by the same address.

## What ran on the servers

Everything below ran on 10 November 2026 on the four-node kuberoot cluster
of the workshop tenant (kuberoot 0.1.0-dev edge, Linux 6.18.55, Kubernetes
1.37.1; p1 `kuberoot-be113c` the control plane, p2 `fc6aaf`, p3 `0e556e`,
p4 `7a7463`), with physis from the chart and the agents' extra flags
through the new `agentArgs` value (`results/conformance-kuberoot-workshop-net-on.values.yaml`):
`-listen :7443 -relay -prekeys -transports quic,mptcp -locatable`, SVIDs
from `physis-ca` (`spiffe.enabled`), the mailbox policy with per-agent
ServiceAccounts (`mailboxPolicy.enabled`). All four VMs ran on one server,
ws4: the other three had no memory left for them. Two Ubuntu VMs, lnx1 on
ws2 and lnx2 on ws3, joined the location measurements from outside the
cluster. Conformance is 17/17 with the features off and on, on the same
build (`results/conformance-kuberoot-workshop-net-{off,on}.json`). The
scenarios are `hack/network-stand.sh` and `hack/attestation-stand.sh`;
their agents run as pods pinned to nodes with their state on the node, so a
deleted pod comes back as the same agent with the same chunks and prekeys.

| Feature | What ran | Result | Evidence |
|---|---|---|---|
| Store and forward, sealed to prekeys | A (DE, p4) sends 6 MiB to B (FR, p1), both relay-only with `-prekeys`; B's pod is deleted first and comes back 2 min later | 24 Message objects sealed to B's prekey wait; B takes them, acknowledges, A learns of the delivery; the mailbox is empty after | `results/net-relay-2026-11-10.txt` |
| Large move as a plan step | 256 MiB held in DE, work allowed only in FR | the plan carries the move; cpu-fr moves it by identity over QUIC in 55 s, computes, signs the receipt with the move; then announces the digest in `status.holds` | `results/net-move-2026-11-10.txt` |
| ... with the holder killed mid-move | the holder's pod deleted 3 s into a second 256 MiB move, back 30 s later at another pod address | the move continues from the identity's new address, over TCP after QUIC, in 106 s, `retries: 1` | same |
| ... through the mailbox | 64 MiB from a relay-only holder, killed in the middle for 40 s; the result returned to it (`returnTo: holder`) | asked again from the first missing chunk, `via: api-relay`, `retries: 1`; the result pushed back as a stream and acknowledged | `results/net-relay-move-2026-11-10.txt` |
| ... from replicas | the dataset held by its holder and by cpu-fr (which computed on it); work only in PL; the planned holder stopped after planning | cpu-pl falls back to cpu-fr over fr-pl, `fallbacks: 1` | `results/net-replicas-2026-11-10.txt` |
| Signed submissions | a person's mandate delegating to a bot's key; an agent with `-require-signed` under a scheduler without it; then the scheduler with it | the agent itself refuses unsigned work (`SignatureMissing`); signed work runs with `status.workload`; unsigned, a stranger's key and a spec changed after signing are refused (`SignatureMissing`, `SignerNotDelegated`, `SignatureInvalid`); the receipt's signature verifies offline (`physis-submit verify`), a forged workload does not | `results/net-signed-2026-11-10.txt` |
| SPIFFE | `physis-ca`, agents with `-svid-ca -workload-api -listen-svid`, go-spiffe clients | SVIDs issued to live substrates (refused until the agent's Substrate exists); go-spiffe's Workload API client reads them as the agent's user, another user is refused by the socket; a go-spiffe mesh client fetches 4 MiB from another agent's SPIFFE listener and refuses a server with another ID; files in spiffe-helper's layout; a deleted CA pod comes back with the same CA and identity | `results/net-svid-2026-11-10.txt`, `results/net-ca-restart-2026-11-10.txt` |
| Mailbox policy | requests as the agents' own ServiceAccounts, RBAC applying | sending as oneself admitted; in another's name, with a label naming a third, from the shared account: refused by the policy; deleting another's message refused, the recipient's and the sweeper's delete admitted; writing another substrate's status refused by `physis-substrate-owner`; relabelling refused by RBAC already (agents hold no update on messages) | `results/net-mailbox-policy-2026-11-10.txt` |
| Contact windows | the link fr-pl given a window, then two of 10 s, then a disruption | the move waits 51 s for its window and runs inside it; a move longer than one window is planned across both and runs so (`the window closed ... continuing in the next`, 194 chunks kept, 62 moved in the second); a disruption refuses with `NoContact` and the link's reason | `results/net-windows-2026-11-10.txt` |
| Transports | holder in DE with `-transports quic,mptcp,homa`, fetchers in FR and DE, then UDP dropped in the holder's network namespace | published: https and quic only; FR fetches over QUIC, DE over TCP, each with its reason; with UDP dropped, QUIC times out and the fetch finishes over TCP (`fallbacks [quic]`) | `results/net-transports-2026-11-10.txt` |
| Location attestation | anchors on ws4 (host network on p1), ws2 (lnx1), ws3 (lnx2), declared at the site, Helsinki; targets on ws4 declaring FI, EE and DE; coarse FI and EE outlines (`hack/attestation-zones-fi-ee.geojson`) | see below | `results/attestation-workshop-*` |

**What the delay method distinguishes at this scale.** The site is in the
Helsinki region (ws4's public address geolocates to Helsinki); every anchor
was declared at 60.29 N, 24.99 E with 20 km of uncertainty, the only honest
statement available for three servers in one site. The fastest round trips
were 0.28 to 0.54 ms from the anchor on ws4 to the targets on the same
server and 0.66 to 0.94 ms from the VMs on ws2 and ws3, so the discs, with
the anchors' 20 km, have radii of 48 to 114 km: virtualisation and the cluster network cost more
than the distance. The target declaring DE is refuted; so is the one
declaring EE, because 48 km around Helsinki do not reach Estonia across the
gulf; the honest target declaring FI is inconclusive, because the same
disc crosses the coast into the sea. Judged with a single anchor, all
twenty substrates of the fleet, which declare DE, FR, PL and GB, are
refuted: they run in Finland (`results/attestation-workshop-check-min1.txt`).
Within one site the method refutes claims a hundred kilometres away or
more; it cannot attest a zone whose border is closer than the discs, and
three anchors in one place give no more than one.

**Bugs found on the servers, all fixed with tests:** progress reports of a
stream left in the mailbox until the stream expired (`ProgressTTL`); a
link's speed learned from moves through the mailbox and from fallback
holders (`result.moveVia`, `result.moveLink`); a restarted CA becoming
another trust domain (`physis-ca -key-secret`); an anchor's round held up
by endpoints it cannot reach (`Anchoring.Timeout`, `StaleAfter`,
`Parallel`).

**Not run there.** Homa between machines: the cluster network drops IP
protocol 146 (seen between lnx1 and lnx2 before) and the kuberoot kernel
has no Homa; MPTCP: the kuberoot kernel has none (`/proc/sys/net/mptcp`
absent), so it is not published; workload SVIDs while a problem runs (the
problems were too short to catch); forward secrecy after a prekey is
erased; a receiver restarted in the middle of a move (the agents' chunk
stores in the chart are emptyDir: a new pod starts from nothing, and an
agent with `-prekeys` loses the prekeys that messages already waiting for
it were sealed to).

**The pod network on kuberoot** ran on a second, two-node cluster (the
four VMs above halted to free the server's memory), with physis-netd in
place of kube-proxy and the CNI: every check of `hack/physis-net-e2e.sh`
passed; see "Pod network and services by identity", "On kuberoot".

## What this proves and what it does not

- A peer that completes the handshake holds the identity's private key. An
  API server, a DNS server or a router that lies about endpoints can deny
  service but cannot make A accept bytes from anyone but B, or make B send
  to anyone but the identity that authenticated.
- The jurisdiction of an identity is what its Substrate declares. The
  authentication proves who the receiver is, not where it is; the claim is
  as good as the operator who registered the substrate, unless location is
  attested (above): then the zone is bounded by delay measurements from
  anchors declared by trusted operators, an upper bound on distance that a
  substrate can only make looser, not tighter, and that a lying or
  colluding anchor defeats.
- A contact plan is what the operator declares about a link. The planner
  and the agents keep to it; nothing measures whether a link is up outside
  its windows or down inside them, and a disruption is set by hand.
- Relay messages are sealed to the recipient and signed by the sender. The
  API server and whoever can read the mailbox see who sends to whom, when,
  how much and of which kind, but not the object, its name or a refusal.
  They can drop, delay or replay messages: a replayed request is answered
  again to its own sender only, a replayed bundle is delivered again under
  the same name and digest, and nothing extends a message's signed expiry.
- Forward secrecy holds for relayed messages to an identity that runs with
  `-prekeys`, within the prekey's lifetime: once a prekey is erased, its
  messages are closed even to the identity key. Messages to identities
  without prekeys, and messages that outlive every prekey, are sealed to
  the box key alone and are open to whoever later obtains the identity key.
  Erasure overwrites and removes the file; on a copy-on-write or
  wear-levelled disk that is not a guarantee that the old blocks are gone.
  The direct channel has the forward secrecy of TLS 1.3 itself.
- A signed problem proves which key asked for it and under which version
  of which mandate; the mandate proves which person delegated. The
  canonical form of the spec is the JSON of the Go type, so a client in
  another language must produce the same bytes (or sign through the Go
  package).
- An SVID is as good as the trust domain's CA. `physis-ca` holds its key on
  disk and, from the chart, in a Secret of its namespace, has no rotation of its CA certificate besides a new CA (whose bundle
  is republished), and issues no JWT-SVIDs. The Workload API attests
  callers by the socket's permissions only.
- The mailbox policy was run in a real kube-apiserver (envtest) with the
  requests impersonating ServiceAccounts; RBAC was bypassed there (the
  impersonated users were also in `system:masters`), so the test shows
  what admission alone refuses. On the four-node kuberoot cluster it ran
  with the chart's per-agent ServiceAccounts and their real RBAC
  (requests made as those accounts): see "What ran on the servers".
- Data moves and is kept chunk by chunk, and a test moves an object six
  times the memory budget it allows itself. The chunk store is a directory
  of files on one disk; it has no replication of its own, no erasure coding
  and no quota. Replicas are copies that substrates made by computing, not
  a placement the system maintains.
- A manifest is as large as its chunk list (67 bytes per chunk: 256 MiB for
  a 1 TiB object at 256 KiB chunks); chunks are hashed with SHA-256, one
  core per transfer.
- There is no revocation besides key rotation, which retires the old key.
- Every transport authenticates the same identity key before the first
  byte: TLS 1.3 on TCP, MPTCP and QUIC, the signed X25519 session on Homa.
  The Homa session is our construction, not a reviewed protocol; it is
  tested against forged and replayed hellos, tampering in either direction,
  replayed calls and expired sessions, not analysed formally.
- The choice of transport is a rule over declared zones, links and path
  counts, not a measurement of the path; it does not change during a
  transfer except by falling back on failure.
- On the pod network, an address is bound to an identity by the node that
  holds the pod (its interface, its record, the identity's signed claim),
  and a remote range to a node by WireGuard. A compromised node can act as
  any identity its own pods hold and cannot act as one held elsewhere. The
  API server is trusted for pods, Services and the assignment of ranges,
  as kube-proxy trusts it, and cannot forge announcements or claims.
  Policies stop packets on the nodes; they do not authenticate the
  application end to end.

## Tests

`go test ./pkg/identity ./pkg/plan ./pkg/locate ./pkg/kube ./cmd/physis-agent ./cmd/physis-scheduler`:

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
| `TestStreamResumesAfterHolderRestart` | the holder restarts without memory mid-stream; the receiver asks again from the first missing chunk and every chunk moves once; the progress reports posted to the holder while it was away are gone once `ProgressTTL` passes |
| `TestPushStream` | an object over the bundle limit sent with `SendBundle` goes as a stream; only the window waits while the recipient is away; delivered and acknowledged; a recipient with a smaller limit refuses and the sender learns `ErrTooLarge` |
| `TestLocalStoreFilesAndMigration` | files served in place by name and by content; paths refused; migration into the chunk store and announcement; non-overlapping restrictions allow nobody |
| `TestFetchByDigest`, `TestIsDigest`, `TestDirStoreByContent` | fetch by content; a holder serving other bytes under the digest fails with `ErrDigestMismatch`; lookup by content in a directory |
| `TestFetchByDigestThroughRelay` | fetch by content from a holder with only `api-relay`: the unsealed bytes are checked against the digest, a holder serving other bytes under it fails with `ErrDigestMismatch`, missing content is `ErrNoObject` |
| `TestContentAddressedDataPlansAMove` (plan) | move step present on another substrate, absent on the holder; priced and timed from the link; learned link time applied |
| `TestMoveRefusedByJurisdiction` (plan) | receiver outside the data's jurisdictions, path through a jurisdiction the data does not allow, request jurisdictions applied to the move, receiver without an identity |
| `TestMoveByIdentityThenCompute` (agent) | two in-process agents: the destination fetches the dataset by identity from the holder, checks the digest, keeps it, computes on it; the signed receipt and the result carry the move |
| `TestCorruptedHolderFailsTheMoveNotTheComputation` (agent) | a holder with corrupted bytes: problem back in the pool with `DataCorrupt`, a failure record, no receipt, nothing kept |
| `TestHolderPolicyRefusesTheMove` (agent) | the holder's policy refuses the receiver: `MoveRefused` |
| `TestDataForResolvesTheHolder`, `TestAfterFailedMoves`, `TestLearnMove` (scheduler) | resolution of the holder and refusals; what failed moves change; link learning scaled by measured bytes, and none from a move through the mailbox or from a fallback holder over another link |
| `TestHolderChoicePerCandidate` (plan) | three holders: the cheapest in energy for min-energy, the fastest for fastest, the one behind a forbidden path never, fallbacks in order, refusing holders skipped, no move on a replica |
| `TestResultReturnIsPriced` (plan) | the return step from the link, its energy in the candidate, its start at the work's end, none on the holder itself, dropped when it would arrive after the deadline or has no link |
| `TestDataForReplicasAndAnnouncements`, `TestAfterFailedMovesWithReplicas`, `TestReturnFor` (scheduler) | listed and announced holders, silent ones left out, none at all; a corrupt holder dropped, a refusal kept per pair, failures per holder; `spec.returnTo` resolution |
| `TestMoveFallsBackToAnotherHolder` (agent) | the planned holder serves corrupted bytes; the destination falls back, computes on the right bytes, the receipt records the fallback, and the destination announces the data |
| `TestRelayOnlyHolderLargeMoveThenCompute` (agent) | a 1.5 MB dataset from a relay-only holder through Message objects on the fake API client, computed on and recorded as `api-relay` |
| `TestResultMovedBack` (agent) | the result pushed back to the holder, committed there under the result digest, acknowledged, recorded in the receipt and the result |
| `TestChoose` | selection: same zone with and without Homa on either side, between zones, several paths on one or both sides, MPTCP not usable here, unknown locality, a low-latency link counted as one data centre and a slow one not, an MPTCP-only endpoint used as TCP, relay only; the reason names the context and what was skipped |
| `TestSessionsDemoteFailedTransport` | a failed transport is demoted, both failed returns to the preferred one, a single transport stays |
| `TestQUICEndToEnd`, `TestQUICRefusesWrongPeer`, `TestQUICServerAuthenticatesCaller` | between zones QUIC is chosen and fetches five chunks; a QUIC endpoint held by another key yields `ErrWrongPeer`; over QUIC an unregistered caller and a UK receiver of EU data are refused, a missing object is `ErrNoObject` |
| `TestTCPPreferredInZone` | inside one zone without Homa, TCP first and QUIC as fallback |
| `TestFallbackWhenTransportFails` | QUIC dead from the start, QUIC closed mid-transfer: the fetch finishes over TCP from the byte it had and lists the fallback; everything dead fails |
| `TestFetchIntoOverQUIC` | the chunked move of a plan step goes over QUIC between zones and, when QUIC dies after three chunks, finishes over TCP |
| `TestMPTCPFallsBackToTCP` (not Linux) | MPTCP unavailable: skipped with the reason; forced, the connection comes up as plain TCP, reported as `https` with `mptcp` asked, the listener counts it as TCP |
| `TestMPTCPNegotiated` (Linux with MPTCP) | both ends on loopback negotiate MPTCP, selected between zones with two paths on each side, reported as `mptcp`, counted by the listener |
| `TestHomaUnavailableFallsBack` (no Homa) | `HomaAvailable` wraps `ErrHomaUnavailable`, `StartHoma` refuses, selection skips Homa with the reason, a client forced to try it falls back to TCP |
| `TestHomaLoopback` (Linux with Homa) | 3 MiB over the real Homa socket binding on loopback |
| `TestRPCSessionEndToEnd` | the Homa session over an in-memory carrier: chunks, empty object, missing object, policy refusals, a changed object |
| `TestRPCSessionRefusesWrongPeer` | the endpoint answered by another identity, and by an impostor claiming B's identity with its own signature: `ErrWrongPeer` |
| `TestRPCSessionTamperingAndReplay` | a changed byte in a request or an answer, a replayed call, an unknown session, a hello signed by another key, a hello replayed after the allowed skew, an expired session, malformed messages |
| `TestRPCSessionRecoversFromLostSession`, `TestRPCSessionLimit` | the server forgets the session mid-transfer and the client opens a new one; the session table stays bounded |
| `TestExtraTransports` (agent) | `-transports`: an unknown name refused; QUIC published, Homa and MPTCP published exactly when available |
| `TestWindowForms`, `TestTransfer` (plan) | recurring, cron (by hour and by weekday) and explicit windows, clipping, merging, a disruption with and without an end, an unscheduled link always up, `OpenAt`; malformed windows open nothing; a transfer in one window, whole in a later one when not resumable, split across two when resumable, refused when it does not fit |
| `TestPlanAcrossWindows` (plan) | the move waits for the next window and runs inside it, the work starts after the arrival, wait and note recorded; with no windows the plan is as before; data named by zone and size waits too |
| `TestDeadlineInfeasibleBecauseNextWindowIsLate` (plan) | a window that delivers the data only at the deadline, one after the deadline and a disrupted link: refused with `NoContact`, the reason names the link |
| `TestMoveSplitAcrossTwoWindows` (plan) | a move longer than any window is split across two when resumable and refused when not |
| `TestReturnInsideWindows` (plan) | a result that no window carries back in time is refused with `NoContact`; a later window carries it |
| `TestListLinksCarriesContactPlan` (kube) | windows and a disruption survive the API and open where the object says |
| `TestOutboxReleasesAtWindow`, `TestOutboxExpiryAndPolicy` | a bundle stays with the sender while the link is down and is released, delivered and acknowledged when the window opens; one whose window comes after its expiry is dropped; an unscheduled link sends at once; a refusal is immediate; a disrupted link holds bundles |
| `TestResumeDigest` | a whole-object fetch stopped part way keeps its bytes and continues; a wrong prefix fails the digest |
| `TestMoveSplitAcrossWindows`, `TestChunkedMoveSplitAcrossWindows` (agent) | the agent's move (whole and chunked into the store) runs in the first window until it closes and finishes in the second, no chunk arrives between them, the measured time excludes the wait; windows too short fail as such |
| `TestAnchorRoundBoundsEachProbe` (locate) | a round with five endpoints that cannot be reached and a silent substrate measures the live one in under three seconds and leaves the silent one out |
| `TestDistance`, `TestBuiltinZones`, `TestParseZonesRejectsMalformed` (locate) | great-circle distance and the light bound; cities inside their zones and in no other, Brussels and Geneva outside FR and DE; malformed GeoJSON refused, multipolygons read |
| `TestRegionRelate` (locate) | a disc inside France with its margin, one straddling the border and the Channel, two straddling discs whose intersection is inside, a disc around London outside, disjoint discs empty, nested discs, a notch of the outline reaching into a region whose boundary is all inside |
| `TestHonestSubstrateIsAttested` (locate) | simulated round trips (light in fibre over a route 1.2 times the great circle, plus 0.2 ms) from four French anchors to a substrate in Orléans: attested in FR/EU with confidence 1, expiry an hour after the oldest measurement; the same measurements refute DE |
| `TestLyingSubstrateIsRefused` (locate) | a substrate in London declaring FR: refuted with an anchor in London, not attested with French anchors only, not attested behind a proxy in Orléans that relays to the key; every disc still holds the true position |
| `TestForgedAndReplayedMeasurementsRejected` (locate) | a round trip shrunk after signing, another target's measurement, an answer by another key, an old answer to a new nonce (also re-signed by the anchor), an untrusted anchor; stale and future measurements; expired, moved and untrusted anchor declarations |
| `TestCheckEdges` (locate) | the newest measurement per anchor counts, too few anchors, an unknown zone, an anchor declared in the wrong place making the discs miss |
| `TestLocateChallenge`, `TestLocateChallengeMustBeSignedByPeer` (identity) | the challenge over real TLS on localhost (about 0.15 ms, so within 15 km); the answer bound to the nonce and the anchor; a target that does not answer, one reachable only through the relay, one replaying an earlier answer and one answering with another key fail; challenges unsigned, signed by another identity or for another target are refused |
| `TestAttestationEndToEnd` (locate) | two anchors declared 15 km apart measure three real identity endpoints on localhost, record signed measurements in Attestation objects, a holder with the attested-receiver policy serves the substrate declaring FR and refuses the one declaring GB and the one never measured; a measurement altered in the object no longer counts |
| `TestRequireAttestedLocation` (plan), `TestWithAttestations` (scheduler) | only attested substrates are planned when asked, others dropped with `LocationNotAttested` and why; the scheduler verifies measurements itself: honest attested, a liar, a stale one, an unmeasured one and an operator under another jurisdiction than the territory not |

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


`go test ./pkg/identity ./pkg/relay` for forward secrecy:

| Test | What it checks |
|---|---|
| `TestPrekeyForwardSecrecy` | a message sealed to a prekey opens with the store, also after a restart from disk, never with the identity key alone; after the prekey expires it is erased (no file left) and the message does not open, not from a store reloaded from disk and not with the box-key agreement alone |
| `TestPrekeyHeaderIsSigned` | removing or changing the prekey in the header breaks the signature; re-signing as another sender leaves a message that does not open |
| `TestPrekeysPublished` | a prekey signed by another identity, a swapped key under a valid signature, an extended expiry, a wrong ID and an expired prekey are ignored; no prekeys without a box key |
| `TestPrekeyRotation` | a new prekey at half the lifetime, the freshest that outlives the message is chosen, a longer message is sealed to the box key alone and still opens, erasure counts |
| `TestPrekeyBundleThroughRelay`, `TestPrekeyThroughObjects` | bundles and acknowledgements sealed to prekeys through the in-memory mailbox and through Message objects (`spec.prekey`); a bundle sealed to an erased prekey is not delivered and is dropped |

`go test ./pkg/submit ./pkg/mandate ./cmd/physis-scheduler ./cmd/physis-agent` for workload identities:

| Test | What it checks |
|---|---|
| `TestSignedByDelegate`, `TestSurvivesTheAPIServer` | a delegate's and the person's own signature verify, also after the problem and the mandate went through `kube.Encode`/`Decode`; the receipt's fields verify offline |
| `TestRefusals` | 14 cases: unsigned with and without `-require-signed`, spec changed, dataset swapped, another namespace, another version of the mandate, no mandate, undelegated signer, delegation ended, mandate expired, a stranger's signature under the delegate's name, malformed signer, no requestID, a bad signature without `-require-signed` |
| `TestWorkloadIDBindsEverything`, `TestDelegatesAreSigned` | the workload identity changes with namespace and mandate, not with the submission; delegates are signed, the mandate's identity changes with it, a mandate without delegates signs the bytes it signed before |
| `TestSchedulerChecksSubmissions` (scheduler) | through the fake API: a signed problem gets `status.workload`; unsigned, tampered and undelegated ones are rejected with their codes |
| `TestAgentChecksTheSubmission` (agent) | the agent refuses unsigned, tampered and undelegated work before moving data (nothing kept, no receipt); signed work runs and its receipt binds workload, signer, mandate and data digest and verifies offline |

`go test ./pkg/svid ./cmd/physis-ca ./cmd/physis-agent` for SPIFFE (go-spiffe v2.9.0 on both sides):

| Test | What it checks |
|---|---|
| `TestSPIFFEIDs` | the mapping both ways; workload, mandate and malformed IDs name no key |
| `TestIssuedSVIDsVerifyWithGoSpiffe` | `x509svid.Verify` accepts an issued SVID and `x509svid.ParseRaw` its key; it refuses one expired, against another trust domain's bundle, signed by another CA of the same name, and the CA certificate as a leaf; no SVID outside the trust domain or beyond the CA |
| `TestCAPersists` | the CA reloads from disk, refuses another trust domain, key 0600 |
| `TestCAOutlivesThePod` (CA) | the first start keeps CA and identity in the Secret; a start with empty directories comes back with the same CA certificate and identity; a second first start that lost the race is told so |
| `TestIssuerOverIdentityChannel` | substrate and workload SVIDs to the entitled identity; refusals for others; the client refuses a CA that is not the pinned identity; no SVID over an Ed25519 key |
| `TestIssuerDecidesFromTheAPI` (CA) | live and silent substrates, unregistered keys, the claimant of a running problem and another substrate, delegates and strangers for agent SVIDs, mandate SVIDs for principal, delegate and a substrate; the published bundle parses with `spiffebundle.Parse` |
| `TestFilesForSpiffeHelperConsumers` | files loaded with `x509svid.Load` and `x509bundle.Load` verify; key 0600; a rotation replaces them |
| `TestKeepRenewsAtHalfLife` | renewal before expiry; the SVID is dropped when its keeper stops |
| `TestWorkloadAPIInteropWithGoSpiffe` | go-spiffe's `workloadapi` client fetches both SVIDs and the bundle from the socket and verifies them; a watching `X509Source` sees a rotation; a call without the security header is `InvalidArgument`; socket 0600 |
| `TestIdentityEndpointAcceptsSVIDPeers` | an SVID peer of a registered substrate is served on the identity endpoint; a workload SVID, another CA's SVID and an unregistered identity's are not |
| `TestClientAcceptsSVIDServer` | a physis client accepts a server presenting the asked identity's SVID with the bundle, and refuses it without the bundle or when it names another identity |
| `TestSVIDListenerWithGoSpiffeTLS` | both ends on go-spiffe's `tlsconfig`: the mesh client is served; a client authorizing another server ID and a client without an SVID fail |
| `TestAgentKeepsItsSVIDs` (agent) | the agent's substrate SVID from a running issuer, written to files; a workload SVID held only while the problem runs |

`KUBEBUILDER_ASSETS=<envtest binaries> go test ./pkg/relay -run 'Policy|IdentityMap'` for the mailbox policy (skipped without the binaries; run here with kube-apiserver 1.37.0):

| Test | What it checks |
|---|---|
| `TestIdentityMap` | the mapping from substrates, a doubly claimed key maps to nobody; the ConfigMap is written once and not rewritten unchanged |
| `TestMailboxPolicyInTheAPIServer` | `deploy/mailbox-policy.yaml` applied to a real kube-apiserver, agents a and b under their own ServiceAccounts: a cannot write substrate b or create substrate c; a sends a bundle to b as itself; a message from a in b's name is refused with the policy's message; a mislabelled message is refused; a cannot delete or relabel b's message; b takes the bundle and deletes its parts, a deletes its acknowledgement; a's sweep deletes only its own expired message, the sweeper deletes b's |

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
- **Identities, further.** Datasets are named by digest and bound into
  the workload identity, not given identities of their own. JWT-SVIDs,
  federation with other trust domains, rotation of the CA's own key, and
  attestation of the process calling the Workload API (SPIRE's selectors)
  are design; so is a canonical form of the spec that does not depend on
  the Go type. Signed prekeys have no one-time prekeys besides them, and a
  status writer can withhold them unless the mailbox policy is on.
- **Transport by context, the rest.** The transport is chosen by locality
  and path count; the application does not yet state delivery semantics
  (latency-bound RPC, bulk, intermittent) for the choice to follow. MPTCP
  over several real paths, QUIC connection migration and multipath QUIC,
  Homa between hosts on a network that carries its packets natively, and
  the Homa session for chunked moves (manifests) are not done or not
  exercised; selection does not measure the path.
- **Delay-tolerant delivery.** Ranged resume survives a break of seconds to
  minutes; bundles in the mailbox survive a recipient that is away for
  hours, up to their expiry; links carry contact plans, moves and returns
  are planned and run inside their windows, and bundles wait for them.
  Bundle Protocol v7 itself (its wire format, routing through several
  custodians and choosing a path across several scheduled links, as
  Contact Graph Routing does) is design. Windows are declared, not
  learned; the choice among replicas does not weigh their links' windows;
  a stream already in the mailbox is not held back when a window closes;
  fallback holders are fetched from without regard to windows.
- **The pod network on kuberoot and at scale.** physis-netd and physis-cni
  ran on two bare Linux machines, on a two-node k3s and on a two-node
  kuberoot cluster of the physis-net distribution (userspace tunnel); not
  on more nodes, and not together with physis's agents. IPv4 only; no
  session affinity, externalTrafficPolicy Local, LoadBalancer, hostPort or
  NetworkPolicy objects; the whole table is rewritten on every change,
  which is fine for hundreds of services, not for tens of thousands;
  conntrack is not flushed when a policy closes. Rotating a node's key
  needs an operator to remove its pin. Enforcement in eBPF, and replacing
  the cluster-wide flat address space by links between sites, are design.
- **Proof of location beyond delay.** Location is attested by delay
  measurements on request (`spec.attestedLocation`, `-require-attested`);
  it is not required by default. Anchors are trusted and declared by hand;
  hardware attestation of the anchors (TPM, confidential computing), many
  independent anchor operators, outlines finer than the shipped coarse
  ones, and routing-aware bounds tighter than the light bound are design.
  The measurements were exercised on localhost and with simulated round
  trips, and between three servers of one site (Helsinki), not yet between
  sites.

## Relation to the article's network section

| Point of the article | Status |
|---|---|
| 1. Addressing by identity, not by IP | Implemented for substrates: address, resolution, re-resolution after a move. Problems carry a signed workload identity bound to their mandate and dataset digest, mandates have content-addressed identities and delegate keys, and all of them have SPIFFE IDs and X.509-SVIDs for meshes; with physis-netd, pods are bound to identities by signed claims and Services lead to an identity wherever it runs |
| 2. Link as an object with a price | Implemented earlier (`Link`, TC-17), now with contact windows and disruptions that the planner, the moves and the bundles keep to |
| 3. Data movement as a planned operation | Implemented for one content-addressed dataset with replicas: the plan carries a move step from the cheapest holder with fallbacks, the destination executes it by identity chunk by chunk (resumable, also through the mailbox) before computing, the digest is checked per chunk and end to end, the receipt records it, measured moves correct the link's time, and a requested return of the result is a priced step |
| 4. Transport by context | Implemented for transfers between identities: TCP, MPTCP, QUIC and Homa, each authenticating the identity key, chosen per transfer by locality and paths with a reason and fallback; run on Linux 6.8 and 6.17 with HomaModule. Choice by the application's delivery semantics: design |
| 5. Policy by purpose and jurisdiction | Implemented in the planner and at the sending agent, by authenticated identity, and with physis-netd on the nodes for pod traffic in nftables; the jurisdiction can be required to be attested by delay measurements |
| 6. Mutual authentication by default | Implemented on the identity channel (TLS 1.3 with identity keys; relay messages sealed to the recipient, with forward secrecy through signed prekeys, and signed by the sender; SVID peers accepted; the API server enforcing who may send and delete messages); with physis-netd, node-to-node pod traffic is WireGuard between keys bound to node identities, and pod to pod it is the binding by the nodes, not mutual authentication of the workloads |
| 7. No global flat address space | Partly: the identity channel needs only that the endpoint be reachable, or the API server for the relay; the cluster's own pod network stays as it is |

The migration path the article describes, "first links and the price of
moving as objects next to the existing network, then data movement as a
plan step, then identity replacing IP in policies and receipts", has now
taken its second step, data movement as a plan step, and part of the third:
identity replaces IP for moving data, for the decision whether to send it
and in the receipt that records the move.
