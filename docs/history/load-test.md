# Load test

What the gate does under a steady request rate: where it stops keeping up, which part
stops first (the filter, the facilitator or the chain), and whether load ever makes it
serve a request unpaid or charge one it did not serve.

This is a measurement of one setup, stated below. It is not a throughput claim for the
gate in general, and it compares nothing: the side-by-side benchmark is Phase 3.

Tool: `cmd/x402-load`. How to run it: [deploy/k8s/load/README.md](../../deploy/k8s/load/README.md).

## Method

**Open loop.** Request *i* of a step starts at *start + i / rate*, whatever the earlier
requests are doing. A gate that slows down shows up as latency and backlog, not as a lower
rate the client chose for it (coordinated omission). A request that would push the backlog
past `-max-inflight` (500) is dropped and counted as an error. `lag_ms` on each request says
how late the client itself started it; a large lag means the load generator, not the gate,
was the limit.

**Steps and stop rule.** Each phase is a ramp of fixed-rate steps with a 10 s quiet gap
between them. A ramp stops after the first step with more than 1 % errors (any answer other
than the expected one, plus drops) or a p99 above 5 s. The step it stops at is the ceiling
for that phase.

**Three phases, to tell the ceilings apart:**

| Phase | Route | What it exercises | Steps |
|---|---|---|---|
| plain | `/anything/free` (no filter attached) | Envoy and httpbin only: the baseline | 10, 25, 50, 100, 200 /s × 30 s |
| unpaid | `/anything/load`, no payment | the filter's 402 path: no Redis, RPC or facilitator call | same |
| paid | `/anything/load`, a fresh payment each | the whole paid path, Sync: balance read, reservation, facilitator `/verify`, held response, `authorizationState`, `/settle` | 1, 2, 5, 10, 20 /s × 60 s |

Unpaid minus plain is what the filter adds when no money moves. In the paid phase, the
gate's own dependency timings (`x402_dependency_duration_seconds`, scraped from every filter
pod before and after each step) show which call grows first as the rate rises.

**Payments.** The paid route is priced at 1 atomic unit (0.000001 SBC) and pays our own
seller wallet. Each request is signed when it is due, before its clock starts (signing takes
about 0.1 ms), with a fresh random nonce, from a pool of 10 buyer keys used round-robin, so
balance reads see several payers as real traffic would. Every signature is valid for the
route's `maxTimeoutSeconds` (60 s).

**Money check.** After the run, `x402-load check` waits until every authorization has
expired, so nothing can still settle it, then reads `authorizationState(payer, nonce)` on
chain for each paid request and joins it with the HTTP status:

| HTTP | Nonce used on chain | Verdict |
|---|---|---|
| 200 | yes | paid and served |
| not 200 | no | refused, not charged |
| 200 | no | **served unpaid** |
| not 200 or no answer | yes | **charged, not served** |

Both bold rows must be zero. A charged-not-served request is then looked up in the
settler's outcome stream: a held payment the gate could not confirm is recorded there as
`charged_unconfirmed` for the seller to refund.

**Where it runs.** A Job on the spot workload pool, against the Gateway's in-cluster
Service, so the internet is not in the numbers. Envoy and the filter run on the system node.

**Limits of the paid phase.** The Radius testnet facilitator is shared with other users,
and it is the one thing on the paid path we do not run. Its latency at the time of the run
is part of the result. Paid steps stay at or under 20/s unless its operators agree to more.

## Setup (run 1, 2026-12-04 15:52–16:04 UTC)

- GKE 1.35, zone us-central1-a. System pool: one e2-standard-2 running Envoy, both filter
  pods, Redis, the settler and the controller. The Job ran on the spot workload pool (one
  e2-standard-2, shared with httpbin).
- Envoy Gateway v1.9.2, Envoy v1.39.1, one proxy replica.
- Filter, settler, controller: images `1e991f217e78`. The filter has 2 replicas, 50m CPU
  request, no CPU limit, `-deadline=250ms`. Redis and the settler have 1 replica each.
- `x402-load` from branch `m6c-load-test` @ `afd966b`, 10 buyer keys.
- Facilitator: `https://facilitator.testnet.radiustech.xyz` (the testnet profile's
  default; shared, not ours). RPC for the filter: the public `rpc.testnet.radiustech.xyz`.

## Results (run 1)

**Envoy alone and the filter's 402: no ceiling up to 200/s.** No errors, nothing dropped,
and the client's own lag stayed under 10 ms, so the client was never the limit.

| Rate /s | Envoy alone p50 / p99 (ms) | Filter 402 p50 / p99 (ms) |
|---|---|---|
| 10 | 2.47 / 3.82 | 3.28 / 6.83 |
| 25 | 2.40 / 4.18 | 3.47 / 6.20 |
| 50 | 2.45 / 4.66 | 3.31 / 7.80 |
| 100 | 2.26 / 3.55 | 3.23 / 8.59 |
| 200 | 2.02 / 4.76 | 3.24 / 21.97 |

The filter adds about 1 ms at the median. At 200/s its p99 rises to 22 ms (max 75 ms)
while Envoy alone stays under 5 ms. The 402 path calls no dependency; inside the filter it
took 0.67 ms on average. The p99 growth is worth a second look with CPU numbers; each
filter pod requests only 50m CPU.

**Paid, Sync: clean up to 5/s; the facilitator gave out at 10/s.** The ramp stopped after
the 10/s step (34.8 % errors, p99 8.6 s), so 20/s never ran.

| Rate /s | Sent | 200 | p50 | p90 | p99 | max (ms) |
|---|---|---|---|---|---|---|
| 1 | 60 | 60 | 851 | 1005 | 1643 | 2060 |
| 2 | 120 | 120 | 849 | 958 | 1023 | 1058 |
| 5 | 300 | 300 | 881 | 969 | 1085 | 1245 |
| 10 | 600 | 391 (+15 × 402, 194 × 503) | 2013 | 6296 | 8573 | 9118 |

Where the time went, from the gate's own metrics (mean per call, both filter pods):

| | 5/s | 10/s |
|---|---|---|
| facilitator `/verify` | 209 ms, 300 ok | 480 ms ok; **144 timed out** at the 2 s budget |
| facilitator `/settle` | 560 ms, 300 ok | 1953 ms ok (377); **56 timed out** at 5.5 s; 23 errors (5xx) |
| RPC `authorizationState` | 102 ms | 99 ms |
| RPC `balanceOf` | 102 ms | 107 ms |
| Redis (per call) | 0.5–0.8 ms | 0.5–0.8 ms |
| request phase / held response | 211 / 664 ms | 482 / 1983 ms (settled) |

Redis and the chain reads did not move between 5/s and 10/s; both facilitator calls did.
At 5/s the paid path held steady for the whole minute (p50 897, 881, 871 ms in each
20 s third). At 10/s it failed from the first 10 s and never recovered, delivering about
6.5 successful payments per second on average.

**Why: the facilitator's access to the RPC, not the facilitator.** Its operators read its
side of the same window (2026-12-04):
- The facilitator called the public testnet RPC without an API key, so it shared the
  anonymous rate limit (a gas-per-second budget per client; "Too many connections" is the
  RPC's standard 429 text, not a connection cap). One facilitator replica took about three
  of every four requests, used up its quota during the 10/s step, and logged 86 calls that
  failed after all retries. Its RPC library retries a 429 after a 1 s wait up to three
  times, so calls that did succeed still lost 1–3 s each, which fits p90 rising to 5–6 s.
- The facilitator itself had headroom: CPU well under its limit, its database nearly idle.
- Its settle errors in the step were 429s at simulation, at submit, and at the receipt
  lookup. The last kind means sent but unconfirmed; those fit the 29 settles the gate
  served after its 5.5 s budget because the chain showed the nonce used.
- The filter's own reads to the same RPC were not throttled (about 100 ms throughout):
  they count against the filter's quota, not the facilitator's.

So about 6.5 settled payments/s is the ceiling of **a facilitator on keyless RPC access**.
The facilitator's own limit is still unmeasured, and so is mainnet's. Some of the 503s are
the gate giving up at its own budgets (2 s for `/verify`, 5.5 s for `/settle`); the
facilitator may have answered those later.

What the gate did with each failure at 10/s:

| Gate decision | Count | Answer |
|---|---|---|
| `dependency_unavailable` (`/verify` timed out) | 144 | 503, nothing settled |
| `settlement_unknown` (`/settle` unclear, nonce not seen used in time) | 50 | 503 |
| `settle_refused` (facilitator refused: RPC 429) | 15 | 402 |
| `settled_on_chain` (`/settle` unclear, nonce seen used while polling) | 29 | 200 |
| `settled` | 362 | 200 |

**Money check (`x402-load check`, after every authorization had expired):** 1,080 paid
requests.

| Verdict | Count |
|---|---|
| paid and served | 871 |
| refused, not charged | 208 |
| **served unpaid** | **0** |
| **charged, not served** | **1** |

The one charged-not-served request (10/s step, payer `0x4a6E…4E7d`, nonce `0x7361…52c7`)
is a `settlement_unknown` 503 whose transfer landed after the gate stopped waiting. The
settler found it from the held-payment record and logged it at 16:04:43 as charged
without a confirmed delivery, on the outcomes stream for a refund or redelivery. This is
the designed path for an unclear settle (M6a), not a silent loss: 1 of 50 unclear settles
landed late, and the seller has a record to refund 0.000001 SBC from.

## Findings to act on

1. **Facilitator throughput.** 5 paid requests/s held at under 1.1 s p99; about 6.5/s
   was the ceiling while that facilitator's RPC access was keyless. Its own limit was
   never measured, and that facilitator is being retired, so no second run against it
   is planned. The paid ramp is to be rerun on Base Sepolia against a public
   facilitator; the unpaid and plain ramps do not depend on the chain.
2. **The gate echoes the facilitator's raw error text to the buyer.** The 15 refused
   settles returned the facilitator's message in the 402, including the RPC URL and the
   facilitator's own wallet addresses. The 402 should carry a bounded code (the metric
   already maps it to `other`) and the detail should stay in the gate's log.
3. **503 bodies carry no code**, so a client cannot tell `dependency_unavailable` from
   `settlement_unknown`. The gate's metrics can; the buyer cannot.
4. **Filter 402 p99 at 200/s (22 ms).** Look at filter CPU before calling it a ceiling.
5. **The filter is on keyless RPC too.** It reads balances and `authorizationState` from
   the public endpoint with no key; at these rates its quota held, but a higher paid rate
   could hit the same limit. Set `-rpc-url` (or `RADIUS_RPC_URL`, a keyed URL in a Secret)
   before a larger run.
6. **Not measured:** the paid path above 10/s, more filter replicas, a faster facilitator,
   and the Google Cloud load balancer path (Phase 3, claim 8).
