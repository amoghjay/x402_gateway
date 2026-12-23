# The first live check (2026-11-04)

Moved here from the architecture page. It describes the first design, which served the
response and settled afterwards; the default since 2026-11-19 holds the response until
the payment has settled.

**Live on GKE, checked 2026-11-04, on the Radius testnet (since retired; the current
build charges on Base Sepolia and its live rerun is pending):**

| Check | Result |
|---|---|
| `kubectl apply` a PaymentPolicy → 402 | 0.13–0.39 s |
| pay with EIP-3009 → 200 | yes; httpbin echoes `x-x402-payer`; `PAYMENT-RESPONSE` pending receipt |
| settlement on chain | the settler logged the explorer link ~1 s after the response; the wallet moved 0.001 per call |
| replay the same signature | 402 `payment_already_used`, every time after the first |
| an unfunded wallet | 402 `insufficient_funds` |
| 10 concurrent payments against a balance worth 5 | exactly 5 served and settled, 5 refused; the wallet ended at 0 |
| `kubectl delete` the policy → 200 | ≤ 0.14 s |
| controller pod deleted | nothing changes; policies applied in the next ~19 s wait for the Lease |

Two findings from the first live run, fixed the same day: the testnet RPC answered in
130–270 ms (the October baseline was 60–80 ms), so a first-time payer gets the one-time
503 + `Retry-After` more often than the 0.74% the budget assumed; and the filter had
waited for a stale entry's refresh until its deadline, starving the reserve step —
a stale entry is now served at once and refreshed in the background. Envoy's
`messageTimeout` and the filter deadline were raised to 300/250 ms; a returning payer
after a 20 s gap is served from the last-known balance in 4 ms.

**Settler killed mid-queue** (2026-11-04): the replacement pod settled the 4 queued jobs
and claimed the orphan (the one the old pod had sent to `/settle` before dying) after
66 s. It filed that one as `expired_unsettled` although it had settled on chain, because
expiry was checked before asking the chain. Fixed in #50: a job past `validBefore` is
checked with `authorizationState` first.

Not yet, as of that check: a second buyer, metrics. After M5: the
hardening backlog (loss limit, metrics, Permit2, TLS on the hop, a receipts endpoint),
the showcase, and the testnet soak that gates mainnet.

**Since then.** This section records the first live check. Later work has its own
records: settling while the response is held and the policy routes in the
[request-path budget](request-path-budget.md); metrics, the standalone mode, TLS on
the filter's port and the current state in the [ROADMAP](../../ROADMAP.md); and the filter
behind a Google Cloud load balancer instead of Envoy, where it took a payment on
2026-12-03, in [ext_proc hosts](../design/ext-proc-hosts.md).
