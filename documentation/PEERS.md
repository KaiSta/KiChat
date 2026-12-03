# PEERS.md

Using another KiChat instance's models over the local network. This document is the
detail behind the `Network` settings tab and `internal/peer`: what crosses the wire,
what the two machines trust each other for, and what was deliberately left out.

Where something is *measured* it says so; everything else is design intent.

**Contents:** 1 the shape · 2 the pairing ceremony · 3 the protocol · 4 the queue ·
5 the security boundary · 6 where the code is · 7 known gaps · 8 deliberately not done

---

## 1. The shape

Two halves, and they are not symmetric:

- **The host** runs a listener. It offers a chosen list of models from backends it
  already has, and answers one streaming chat request at a time per model.
- **The guest** adds the host as a backend entry of kind `peer`. Its models appear in
  the picker beside the local ones, and a conversation on one is an ordinary
  conversation: the same context assembly, the same tool loop, the same budgets.

The model server itself never moves. `internal/runtime` starts `llama-server` on
`127.0.0.1` and that stays true — an unauthenticated OpenAI-compatible server on a LAN
is not something to ship. What listens on the network is `internal/peer`, which owns
the token, the allowlist and the queue, and forwards to loopback like any other client.

A peer backend is *not* an OpenAI-compatible client. It speaks this app's own request
shape (`peer.ChatRequest`), because the OpenAI wire would silently drop `num_ctx`,
`temperatureSet` and `think`, and because the manifest it reads carries the loaded
context window and capabilities that a plain `/v1/models` does not.

## 2. The pairing ceremony

1. On the host: **Network → New code**. Six digits, five minutes, one use, five wrong
   guesses allowed. It is minted by the listener and never stored — a persisted code
   would be a credential sitting in a file.
2. On the guest: type the host's address (or pick it from **Search**), press **Check**.
   That dials `GET /peer/v1/identify`, which answers without a token, and reports the
   SHA-256 of the certificate's subject public key — computed locally from the TLS
   handshake, not read from the body.
3. Both screens now show the same fingerprint. The person compares them and presses
   **Pair**, and the code is redeemed over a connection that refuses any other key.
4. The host mints a 32-byte token, records the guest, and returns it. The guest stores
   it in the secret store as `backend:peer-…`, exactly like a hosted backend's key.

The comparison in step 3 is the security. Encryption without it would protect the wire
while letting a different machine answer under the same name.

## 3. The protocol

Four routes under `/peer/v1`, TLS 1.3 only, JSON:

| Route | Auth | Answers |
| --- | --- | --- |
| `GET /identify` | none | wire version, id, name, app version |
| `GET /info` | token | the same, plus the shared models with their metadata |
| `POST /pair` | one-time code | the guest's token |
| `POST /chat` | token | a stream of frames |

`peer.Wire` versions the whole thing. A guest refuses a host that speaks a different
number, and a pairing request with one is rejected before a token exists — a field
added on one side would otherwise surface as a model that answers nonsense.

A chat response is `text/event-stream`, one JSON `peer.Frame` per `data:` line:

```json
{"queued": 2}
{"event": {"type": "delta", "text": "Hallo"}}
{"event": {"type": "done", "stats": {...}}}
```

A `queued` frame is not a `StreamEvent`: a wait is not a phase of the answer, and the
shared event vocabulary has no field for "how many are ahead".

## 4. The queue

A shared model has **one** generation slot, because that is what a default
`llama-server` is (`--parallel 1`): a second request would queue inside llama.cpp with
nothing to report. So the listener queues explicitly, and says so.

- The position is written **before** the wait. A guest that is third in line is told
  so on its own screen; without that frame the turn is indistinguishable from a hung
  server.
- The engine turns the frame into a `chat:status` phase `peerQueued` with the count,
  and clears it on the first token.
- Eight may wait. Past that the host answers `429` and the guest shows its sentence.
- A guest that disconnects gives its place back: the wait is on the request's context.

A host that wants concurrent guests turns `Parallel` on for that model and pays the
memory for the extra slots (see `internal/runtime/supervise.go`).

## 5. The security boundary

What the host can see: the prompts of the turns a guest sends, because it has to run
them. That is the cost of lending a GPU, and the UI says it.

What the host cannot do: touch a guest's files. **The tool loop stays on the guest.**
`read_file`, `edit_file`, `run_command` and the confirmation gate all run where the
user is; the host only ever does inference. A paired guest can therefore cost GPU time
and return an answer, and nothing else.

What the network sees: TLS 1.3 between two self-signed endpoints, one of them pinned.
No prompt, no token and no model list in the clear. `http://` is rewritten to
`https://` rather than accepted, so a typed address cannot quietly downgrade.

What is *not* protected: a host operator with root on their own box can read anything
they are asked to compute, and the pin says "this is the machine I paired with", not
"this machine is trustworthy". Prompt content is never written to the trace log on
either side.

No string a guest sends is stored as sent. Its claimed id is reduced to lower-case
letters, digits and `.`/`-`/`_` (at most 64 characters) and its display name is cut to
64 characters, because the id becomes a key in the secret store and a row in this
instance's settings — the shape of both is decided on the host, not by the caller.

Revocation is immediate: the listener checks the guest list on every request, and
revoking clears the token first and drops the guest second. Rotating the host's
certificate (`peer-tls.pem` in the data directory) re-pins: every guest must pair
again.

The listener authorises against a list of guests and tokens held in memory, loaded
from the secret store once per settings change rather than once per request — a
keyring read is a round trip on Linux and can prompt on macOS. The list is **dropped,
never patched**: a save, a pairing and a revocation all throw it away, and the next
request rebuilds it from the store, where a revoked guest's token is already `""`.
That is what keeps "revoked" meaning the next request rather than the next launch.

## 6. Where the code is

| File | Owns |
| --- | --- |
| `internal/peer/peer.go` | the package doc, the wire types, `peer.Wire`, the `Resolver` the app implements |
| `internal/peer/server.go` | the TLS listener, token auth, pairing codes, the queue, the chat proxy |
| `internal/peer/cert.go` | the self-signed certificate and the SPKI fingerprint |
| `internal/peer/identify.go` | address normalisation, the unpinned probe, the pinned pairing call |
| `internal/peer/discovery.go` | mDNS registration and browsing (`_kichat._tcp`) |
| `internal/peer/provider.go` | the guest side: `ProviderFor`, the pinned client, the frame reader |
| `internal/llm/registry.go` | `KindFactory`, which is how a kind outside `internal/llm` is built |
| `api_peer.go` | the bridge: status, pairing, discovery, probing, joining, the resolver |
| `frontend/src/components/settings/PeersTab.tsx` | the Network tab |

The dependency points one way: `internal/peer` imports `internal/llm`, never the
reverse. That is why `llm.NewRegistry` takes factories for kinds it does not own.

## 7. Known gaps

- **No remote model lifecycle.** A guest sees the models the host shares and can use
  the ones that are loaded. It cannot ask the host to start a model; that needs a
  control surface the host has not agreed to yet.
- **No per-guest quotas.** One guest with a long turn monopolises the slot for its
  duration; the queue bounds the wait, not the fairness between guests.
- **Speed stats say llama.cpp.** The numbers are the host's own measurements, which is
  honest about the engine and quiet about the network; a `peer` source would say more.
- **mDNS is a hint.** Multicast is unauthenticated and often blocked; discovery saves
  typing and never decides trust.
- **A guest's prompt is the host's to read.** Stated in the UI, not prevented.
- **Sharing a borrowed model.** A model that came from another peer appears in the
  share list like any other, so it can be passed on again: the middle host then runs
  a third machine's prompt through a link it did not open. Nothing prevents it in v1,
  and the panel does not mark such a row.
- **No certificate rotation flow.** Replacing `peer-tls.pem` works, but every guest has
  to be told to pair again by hand.

## 8. Deliberately not done

- **llama.cpp's RPC backend.** Splitting one model's layers across machines is a
  capacity feature, not a speed one: measured reports put it at roughly half the decode
  rate of one machine that fits the model, it needs an identical build on every node,
  and `ggml-rpc-server` is unauthenticated and executes tensor operations for whoever
  connects. It is a different trust boundary from "run my prompt on your model", and a
  separate feature if it is ever wanted.
- **Exposure beyond the LAN.** No NAT traversal, no relay, no accounts. A VPN is the
  answer for a remote machine, and it composes with this without any code.
- **Executing a guest's tools on the host.** That would be remote code execution with a
  filesystem, and it is not what a shared model is.
- **Sharing image generation.** The picture server has no conversation and no context
  window; nothing about this protocol fits it.
