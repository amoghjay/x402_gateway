# Architecture

x402 payment enforcement in the data plane: a company whose backend already runs on
Kubernetes sells its existing endpoints per call, with **no app code changes and no
sidecar**. An app team applies one `PaymentPolicy` next to its `HTTPRoute`; from then on
the route answers 402 until a buyer pays, buyers pay with a signature (no account, no
API key), and the money lands in the seller's wallet as USDC. The backend is never changed or restarted.

This page is the map: what runs, what each part reads and writes, how a request moves,
and why the pieces are shaped the way they are. What has been measured on the current
build is in [results.md](results.md); the measurements behind the design choices are in
[history/request-path-budget.md](history/request-path-budget.md), most of them taken on
the network the project first ran on (retired December 2026).

## The map

```
                                   control plane
  app team ──kubectl apply──► PaymentPolicy (demo)
                                     │ watched by
                                     ▼
                              x402-controller (x402-system, 1 replica, leader lease)
                                     │ writes, Server-Side Apply
             ┌───────────────────────┼─────────────────────────┐
             ▼                       ▼                         ▼
   EnvoyExtensionPolicy        ConfigMap x402-prices      ReferenceGrant
   on the route (demo)         (price table, JSON)        (x402-system → demo's EEP
   owned by the policy         watched by the filter       may name the filter Service)
             │                       │
  ═══════════╪═══════════════════════╪═══════════ data plane ═══════════════════════════
             ▼                       ▼
  buyer ─► GCP L4 LB ─► Envoy Gateway ─ext_proc gRPC (one stream per request)─► x402-filter (2 replicas + PDB)
              34.173.224.114      │                                              │  verify sig ─ local, ~0.1 ms
                                  │ route has no EEP → backend, free             │  balance    ─ Redis cache / RPC
                                  │                                              │  reserve    ─ Lua: nonce + in-flight
                                  ▼                                              ▼
                               backend (httpbin, unchanged)                   Redis (x402-system, AOF)
                                  x-x402-payer, x-x402-payment-id set            │ stream "settle"
                                                                                 ▼
                                                                         x402-settler (1 replica)
                                                                                 │ /settle
                                                                                 ▼
                                                                      facilitator ─► USDC on Base Sepolia
```

The diagram shows the stream the settler reads. On a route in the default mode,
`captureMode: Sync`, the filter also calls the facilitator itself: `/verify` on the
request, and `/settle` while Envoy holds the response. The settler settles the opt-in
`Async` routes and follows up payments whose delivery was not confirmed. The filter never
calls the Kubernetes API on a request.

## Components

| Component | Where | What it reads | What it writes | Talks to Kubernetes? |
|---|---|---|---|---|
| **Envoy Gateway** v1.9.2 + Envoy 1.39 | `envoy-gateway-system`, proxies on the system pool | Gateway API objects, `EnvoyExtensionPolicy` | xDS to Envoy | yes (its own controller) |
| **`PaymentPolicy`** CRD `x402.dev/v1alpha1` | the app team's namespace | — | — | the object itself |
| **x402-controller** | `x402-system`, 1 replica, leader lease | `PaymentPolicy` (all namespaces), `HTTPRoute` metadata, the EEP's status | one owned EEP per policy, the price-table ConfigMap, the ReferenceGrant | yes: ClusterRole on policies/routes/EEPs; Role in `x402-system` on the one ConfigMap, grant and Lease by name |
| **x402-filter** | `x402-system`, 2 replicas, PDB, system pool | the price table (API watch, one ConfigMap by name), Redis, the RPC, the facilitator (`/verify`, and `/settle` on Sync routes) | Redis (nonce, in-flight, balance cache, held payments, rule counters, settle stream) | only the ConfigMap watch (`list/watch`, `resourceNames`) |
| **Redis** 8.10 | `x402-system`, StatefulSet, 1 replica, AOF `everysec` on a PVC, system pool | — | — | no |
| **x402-settler** | `x402-system`, 1 replica, system pool | the settle stream, the held-payment records, the RPC (`authorizationState`) | `XACK`, the dead-letter stream, the `outcomes` stream, in-flight releases | no: a ServiceAccount with no bindings and no token |
| **facilitator** | hosted by a third party (x402.org for Base Sepolia) | — | the transfer on chain | — |
| **backend** (httpbin) | `demo`, spot pool | the headers the filter sets | — | — |

## The flows

### 1. Pricing a route (control plane)

`kubectl apply` a `PaymentPolicy` → the controller validates it with the **filter's own
table parser** (so it can never accept what the filter would refuse), checks the target
`HTTPRoute` exists, and Server-Side Applies three objects: the `EnvoyExtensionPolicy`
that sends that route, and only that route, through the filter (`messageTimeout` 10 s on
a Sync route, long enough to hold a response while it settles, and 300 ms on an Async one;
`statusOnError: 503`, `failOpen: false`, the `xds.route_name` attribute); the entry in
the `x402-prices` ConfigMap; and the namespace's entry in the ReferenceGrant. Envoy
Gateway's verdict on the EEP (`Accepted`, `Conflicted`) is mirrored into the policy's
status, which follows the Gateway API `PolicyStatus` shape so `kubectl get pp` reads
like any policy.

`kubectl delete` → Kubernetes garbage-collects the owned EEP (the route is free again)
and the controller's full recompute drops the table and grant entries. Deleting the
policy is how a seller makes a route free, so that is intended.

An **invalid** policy is different: the route is still meant to be paid for. The
controller keeps its EEP, lists the route under `blocked` in the price table, and sets
`Accepted=False` with the reason; the filter answers **503 `policy_invalid`** on that
route until the policy is fixed. A broken policy is an error the seller sees, never a
free route. (Before 2026-11-19 the EEP was removed and the route went free.)

Measured on GKE on an earlier build (2026-11-04): apply → first 402 in **0.34–0.39 s**;
delete → first 200 in **≤ 0.13–0.21 s**.

A policy with `spec.rules` is compiled by the controller into a policy document in the
same ConfigMap; the filter evaluates it per request and the first matching rule decides:
allow, deny, a rate limit, a free quota, or a charge ([rules.md](rules.md)).

### 2. An unpaid request

Envoy matches the route; the route's EEP sends the request headers to the filter with
the `xds.route_name` attribute. The filter keys the price table on the route's identity
(`httproute/<ns>/<name>`), never on the path, so the path tricks other gateways had to
patch cannot reach a price. No `PAYMENT-SIGNATURE` → an `ImmediateResponse` **402** with
`PAYMENT-REQUIRED` (the spec's header), a JSON body that repeats the terms plus a
`how-to-pay` extension (install, fund, the one command that pays), an HTML page for
browsers, markdown for agents that ask, `Link: rel="help"`, `Cache-Control: no-store`.
The backend is never contacted. A route with no policy has no EEP and never reaches the
filter.

### 3. A paid request (`captureMode: Sync`, the default)

```
request phase
  PAYMENT-SIGNATURE ─► decode ─► verify locally (EIP-712 recover, route's terms, window)
      ─► balance: Redis bal:{payer} (≤5 s fresh; 5-60 s serve last-known and refresh in the background; else RPC)
      ─► reserve (one Lua script): nonce already claimed? → 402 payment_already_used
                                   balance − in-flight < price? → 402 insufficient_funds
                                   else claim nonce (TTL validBefore+60 s), in-flight += price (TTL 30 s)
      ─► facilitator /verify (on by default): refused → 402
      ─► CONTINUE: remove payment-signature; set x-x402-payer, x-x402-payment-id (overwrite)
response phase, while Envoy holds the response
  2xx, or 3xx other than 304
      ─► read authorizationState on chain: already used → 402 payment_already_used, nothing settled
      ─► write the held-payment record, then facilitator /settle
           settled  → clear the record; release with PAYMENT-RESPONSE (the transaction)
           refused  → clear the record; a 402 replaces the response; nobody is charged
           unclear  → poll authorizationState; used → release; still unclear → 503
                      settlement_unknown, and the record stays for the settler
  anything else ─► release in-flight; no charge
stream ends without a response phase ─► release
```

Nothing is released unless its transfer is on chain. The check on chain before settling
is there because a facilitator may answer a repeated `/settle` with success, so the
facilitator alone does not stop a replay. A redirect is charged because its `Location`
can be the content itself.

Our own slowness is never a charge: a balance read that overruns the filter's deadline
gets the buyer a **503 + `Retry-After: 1`**, the read finishes anyway and fills the cache,
and the retry is a hit. Redis down → 503 (there is no safe way to serve without the
replay guard). A refused payment is a 402 whose `error` line leads with the reason.

Measured on GKE on Base Sepolia on 2026-12-23 (n=21): the request phase took 138 ms at
the median with `/verify`, and the response was held 575 ms at the median
([results.md](results.md)).

### 4. The opt-in fast path (`captureMode: Async`) and the settler

On an Async route the response goes out at once with a pending receipt, and the filter
puts a job on the `settle` stream. The payer can cancel or move the funds in that gap and
the seller carries the loss, capped per wallet but not in total; that is why it is not
the default.

The settler reads the stream as a consumer group and calls the facilitator's `/settle`.
A job is acknowledged only once its outcome is known: settled, or refused for good.
Anything uncertain is checked on chain first (`authorizationState(payer, nonce)`: a used
nonce means the transfer happened) and otherwise left pending; `XAUTOCLAIM` brings it
back after 60 s to whichever settler runs. A job that can never settle goes to
`settle:dead` and is logged at error.

The settler also follows up Sync payments. A held-payment record that is still there
after 30 s (a 503 `settlement_unknown`, or a filter killed mid-settle) is checked on
chain: a used nonce goes on the `outcomes` stream as `charged_unconfirmed`, with the
payer, route and amount, for the seller to refund or redeliver; an authorization that
expired unused is dropped.

## Redis, the ledger

| Key | Holds | TTL | Written by | Read by |
|---|---|---|---|---|
| `nonce:{payer}:<nonce>` | the signature was served | `validBefore` + 60 s, **never released** | filter (reserve) | filter |
| `inflight:{payer}` | accepted-but-unsettled amount | 30 s, refreshed per reserve, deleted at 0 | filter (reserve/release), settler (release) | filter |
| `bal:{payer}` | cached balance + fetched-at | 60 s | filter (after a read) | filter |
| `settle` (stream) | jobs: the signed payment as received + the terms | `MAXLEN ~100000` | filter (capture) | settler (group `settlers`) |
| `settle:dead` (stream) | jobs that can never settle, with the reason | — | settler | people |
| `held`, `held:<paymentId>` | Sync payments sent to `/settle` and not yet confirmed delivered | cleared on delivery or refusal | filter | settler |
| `outcomes` (stream) | payments charged without a confirmed delivery | — | settler | people |
| `pc:{rule}:…` | rule counters: rate limits and free quotas | the rule's window | filter | filter |

`{payer}` is a hash tag: a payer's keys share a slot, so one Lua script touches them
atomically, and the layout survives a move to Redis Cluster.

## Why it is shaped this way

- **Verify locally first, then ask the facilitator.** The local check (signature, terms,
  window, balance, reservation) takes milliseconds and rejects bad payments without a
  network call. The facilitator's `/verify` then runs its simulation before the backend
  is called.
- **The balance check is mandatory.** Without it an empty wallet with valid signatures
  gets unlimited free calls. The in-flight sum closes the concurrent case: twenty
  payments against a balance worth five serve exactly five.
- **EIP-3009 only.** The spec's default; signature + balance is a complete local check
  (no allowance to revoke), buyers need no approve transaction and no gas, and the chain
  records every nonce, which is what the settler's uncertain-path check reads. Permit2 is
  additive, in the schema already.
- **Settle before the response is released.** Settling takes about half a second, far
  more than a proxy's default budget for a filter, so the first design served the
  response and settled afterwards. That left a gap in which a payer could cancel the
  authorization or move the funds. Since 2026-11-19 the default holds the response until
  the transfer is on chain, at the cost of that half second; serving first is opt-in.
- **The nonce is never released.** A refused or failed request costs the buyer a new
  signature, which x402 clients make on every attempt anyway. Replay safety over
  convenience; traefik-x402's issue #1 was the other choice.
- **Fail closed, always, at the Envoy level.** `failOpen: false`, so a hung filter is a
  504, never a free call. Zero ready filter pods is the worst case (Envoy Gateway rewrites
  the route to a 500), hence two replicas and a PDB. The filter's own answers for its own
  dependencies are 503 + `Retry-After`, never a charge.
- **The filter reads the price table through an API watch, never a mounted volume.** A
  mounted ConfigMap refreshes on the kubelet's sync period (up to a minute); a watch
  delivers in under a second — the apply → 402 number above. RBAC is `list/watch` on
  that one ConfigMap by name, which needs the watch to send a `metadata.name` selector.
- **One owned `EnvoyExtensionPolicy` per policy.** Per-route status, ownership and
  deletion through Kubernetes GC; a route with no policy never pays the ext_proc hop.
  The controller also owns the ReferenceGrant: a cross-namespace reference is an opt-in
  by the target's owner, which is us.
- **Server-Side Apply and a full recompute.** The controller states the fields it wants
  and the API server merges; a hand edit to a field it owns is put back, fields it never
  set are left alone, and with no incremental edits there is nothing to drift. If the
  controller is down, the last table and the existing EEPs keep working.
- **Intent in the CRD, knobs in the controller.** A team writes `network: base-sepolia`,
  `price`, `payTo`. The chain ID, the token contract, the Envoy timeouts and the filter
  address are the controller's, so a team cannot weaken enforcement from its own
  namespace. The schema (pattern, enum, bounds) refuses mistakes at `kubectl apply`.
- **The price table is the contract**, validated by one parser on both sides: the
  controller runs it before writing, the filter before loading. A document that cannot
  be read is rejected whole and the last good one stays. A route that fails validation
  is blocked (503), not dropped, so a typo never makes a priced route free and one bad
  route cannot stop the others, or a new filter pod, from loading.

## The request budget

Measured in October and November 2026, on the network the project first ran on:

| Step | Measured |
|---|---|
| Envoy → filter hop | ~4 ms |
| signature verify (pure Go, `CGO_ENABLED=0`) | ~0.1 ms |
| Redis `SET NX` / Lua script | p50 0.10 ms, p99 0.79 ms |
| `balanceOf`, warm connection | p50 ~60 ms, p99 ~120 ms |
| `balanceOf`, cold connection | p50 ~265 ms → keepalive every 20 s |

The filter gives its local checks a 250 ms deadline. A cache hit costs two Redis round
trips; a miss adds one RPC read; a returning payer is a hit. The facilitator's two calls
dominate a paid request: on Base Sepolia on 2026-12-23, 138 ms before the backend and
575 ms held, at the median.

## What a backend sees

Nothing new to implement. A paid request arrives with `x-x402-payer: 0x…` and
`x-x402-payment-id: 0x…` (only the filter writes them; a client-sent copy is overwritten)
and without `PAYMENT-SIGNATURE`. The response goes back with `PAYMENT-RESPONSE` and
`Cache-Control: private, no-store` added. httpbin's `/get` echoes the two headers, which
is the demo.

## Repository map

| Path | What |
|---|---|
| `api/v1alpha1/` | the `PaymentPolicy` type; the CRD is generated from its markers into `deploy/k8s/crd/` |
| `internal/controller/` | the reconciler (envtest suite against kube-apiserver 1.35 with the real EEP CRD) |
| `internal/pricing/` | the price table: schema, validation, the ConfigMap watch |
| `internal/paywall/` | the 402: header, JSON, HTML, markdown, how-to-pay |
| `internal/x402/`, `internal/evm/` | V2 wire types, header codecs, EIP-3009 and the local verifier, secp256k1 |
| `internal/balance/`, `internal/reserve/`, `internal/rdb/` | the balance cache, the Lua reserve/release and the capture stream, Redis client options |
| `internal/extproc/` | the ext_proc server, both phases |
| `internal/settle/`, `internal/facilitator/`, `internal/chain/` | the settler, the facilitator client, network profiles and the RPC client |
| `internal/buyer/`, `cmd/x402-buyer/` | our own x402 buyer: signs and pays (the done-checks' client) |
| `cmd/x402-filter/`, `cmd/x402-controller/`, `cmd/x402-settler/` | the three shipped binaries, one Dockerfile |
| `deploy/k8s/`, `deploy/terraform/` | manifests (apply order in its README), the GKE project |
| `docs/design/`, `docs/history/` | running beyond Envoy; the dated record: the request-path budget and its measurements, the load test, the escrow and batch-settlement notes |

## Other hosts

The filter finds a route's prices from Envoy's route name by default. `-route-from` reads
it instead from metadata the proxy attaches or from the `Host` header, and `-prices-dir`
replaces the ConfigMap with a directory of the same files, so the filter runs with a
plain Envoy and no Kubernetes ([deploy/compose/](../deploy/compose/README.md)) and behind
a Google Cloud load balancer ([design/ext-proc-hosts.md](design/ext-proc-hosts.md)).

## Status

What has been run on the current build is in [results.md](results.md). The first live
check of 2026-11-04 is kept in
[history/first-live-check.md](history/first-live-check.md).
