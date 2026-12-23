# Results

What has been run against the current build, and what has not. Every number here was
measured on the date and setup stated. Records from earlier builds are in
[history/](history/README.md).

## The cluster run, 2026-12-23

GKE with Envoy Gateway v1.9.2, two filter replicas, images `b5c7432b8b4a`
([v0.9.0](https://github.com/amoghjay/x402_gateway/releases/tag/v0.9.0)). Base Sepolia,
Circle's test USDC, the x402 Foundation's public test facilitator. Price 0.001 USDC.

| Check | How | Result |
|---|---|---|
| the five policy rules, a payment and its replay | [`rules.sh all`](../tools/drills/rules.sh) | 8 of 8 checks pass |
| one signed payment sent 12 times at once | [`sync.sh burst`](../tools/drills/sync.sh) | one 200, eleven 402; one price spent |
| a payment already settled outside the gate, sent through it | `sync.sh replay` | 402; the facilitator also refused the repeated settle |
| 20 paid requests, one after another | `sync.sh sample 20` | 20 settled and served; exactly 0.020 USDC spent |
| Redis killed during 15 paid requests | `sample 15`, `kubectl delete pod redis-0` | 5 served and charged, 10 answered 503 and not charged |
| a filter pod deleted during 15 paid requests | `sample 15`, `kubectl delete pod` | 15 served and charged |
| the reference TypeScript client, `@x402/fetch` 2.35.0 | [`pay.mjs`](../tools/clients/typescript/pay.mjs) | 200, settled on chain ([transaction](https://sepolia.basescan.org/tx/0x7e3e18a3325f1e8f338ace3fd0c0f7af08e566ba334ba0a7c776706c0800ede5)) |

The buyer's balance fell by 0.043 USDC over the run: the 42 paid responses, and the one
payment settled outside the gate on purpose. No request was served unpaid and none was
charged without a response.

**What the gate added to a paid request** (from the filter's log, n=21):

| Phase | Median | p90 | Max |
|---|---|---|---|
| before the service is called, including the facilitator's `/verify` | 138 ms | 195 ms | 323 ms |
| the response held while the payment settles | 575 ms | 781 ms | 1,057 ms |

Most of both is the facilitator's round trip, so these are numbers for this facilitator
on this network, not for the gate alone.

**Finding.** After the Redis kill, the settler listed one payment as charged without a
confirmed delivery. The totals show it was delivered (five charges, five 200s): its
record was left behind when Redis went away. The refund list can over-report after a
Redis outage. Not fixed.

## Other setups, same build

| Setup | Date | Result |
|---|---|---|
| Docker Compose with a plain Envoy, on a laptop | 2026-12-23 | smoke test 6 of 6; a paid request 200 ([transaction](https://sepolia.basescan.org/tx/0xa4e045184e57e6f4a2c5d59c75f4d36ccd5ae6f9afbcf1cbcda16e4941531e67)); its replay 402; the rules check 8 of 8; the reference TypeScript client 200 |
| A fresh minikube cluster, from the release's `install.yaml` and [`deploy/quickstart/`](../deploy/quickstart/README.md) | 2026-12-23 | policy accepted; 402, then a paid 200 from the repo's buyer ([transaction](https://sepolia.basescan.org/tx/0x5a16a5509f1f37dd9b1a6cd28996093783350a5bed53bfc203f2bb613e5df9ea)) and from the reference TypeScript client. Published v0.9.1 images, pulled from ghcr.io |

## Not shown on the current build

- **Facilitator faults:** slow, hung, unreachable.
- **A filter pod killed outright mid-settle.** This is the one known case where a buyer
  can be charged and get a 503; the payment is recorded for refund.
- **The load test.**
- **Bot-signature rules** (Web Bot Auth).
- **A Google Cloud load balancer** as the host.

Earlier builds passed all five, on a network that was retired in December 2026 and, for
some, on Base Sepolia too. Those records, with their dates and builds:

| Record | What it holds |
|---|---|
| [history/request-path-budget.md](history/request-path-budget.md) | the settle-before-release design and its drills (2026-11-19 to 2026-11-23): refused settlements, replays, facilitator slow by 3 s and 8 s, hung and unreachable, pods killed mid-settle |
| [history/load-test.md](history/load-test.md) | the load test tool's first run (2026-12-04) |
| [design/ext-proc-hosts.md](design/ext-proc-hosts.md) | the filter behind a Google Cloud load balancer: one paid request, held 683 ms (2026-12-03) |
