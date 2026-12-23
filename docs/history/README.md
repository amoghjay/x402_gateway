# History

Dated records from before 2026-12-14, when the project ran on the Radius network. That
network, its token (SBC), its facilitator and its hosted control plane (Radius Platform)
were retired in December 2026, and the code now charges on Base Sepolia.

These files are kept as they were written. Read them with three things in mind:

- **Transaction links and service URLs under `radiustech.xyz` no longer resolve.**
- **A latency or throughput number belongs to the network and facilitator it names.**
  Where a run covered Base Sepolia as well, the text says so. Nothing here is a
  measurement of the current build.
- **Commands and file paths are those of the time.** `radius-cli`, `x402-buyer drip`,
  `x402-settlebench`, `tools/latency/`, `internal/radius/` and `spec.platform` have been
  removed; they are in the git history before the commit that added this file.

| File | What it records |
|---|---|
| [request-path-budget.md](request-path-budget.md) | Why the filter verifies locally and settles while the response is held; the latency measurements; the Sync failure drills on GKE on both networks (2026-11-19, 2026-11-20); the five-route policy exit test (2026-11-23) |
| [first-live-check.md](first-live-check.md) | The first live check on GKE (2026-11-04), under the original serve-then-settle design |
| [load-test.md](load-test.md) | The load test method and the first run (2026-12-04): the gate's own 402s to 200 requests/s, and a paid ramp that stopped at the facilitator's limit |
| [auth-capture.md](auth-capture.md) | Research (2026-10-27): what charging an amount known only after the response would take |
| [batch-settlement.md](batch-settlement.md) | Research (2026-10-29): what settling many requests as one transfer would take |

What has and has not been repeated on the current build is in [results.md](../results.md).
