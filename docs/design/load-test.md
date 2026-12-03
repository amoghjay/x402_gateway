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

## Setup

To fill in at the run: date, image tags, Envoy Gateway version, replicas and CPU of Envoy,
the filter, Redis and the settler, node types.

## Results

Not yet run.
