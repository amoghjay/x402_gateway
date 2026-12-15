# permit2-buyer

Pays the Permit2 option of an x402 route with the reference client (`@x402/evm`), which
takes the filter's facilitator-only path. A policy the controller compiles offers
EIP-3009 only, so this is for a hand-written policy document with a Permit2 option. Its
one run (2026-11-23) was against a route and token that no longer exist; it has not been
rerun.

```bash
cd tools/drills/permit2-buyer && npm install
node pay.mjs ~/.x402/buyer-base-sepolia.key http://<gateway>/anything/rules/paid/1 --status
node pay.mjs ~/.x402/buyer-base-sepolia.key http://<gateway>/anything/rules/paid/1 --approve
node pay.mjs ~/.x402/buyer-base-sepolia.key http://<gateway>/anything/rules/paid/1 --sign-only  # header for replay drills
```

`--status` pays nothing. `--approve` sends the one-time `approve(Permit2, max)` when the
allowance is short; it costs Base Sepolia ETH, because the option declares no gas
sponsoring. The buyer needs the option's token on Base Sepolia.
The key file is read, never printed. `BASE_SEPOLIA_RPC` overrides the public RPC.

**What has run.** `--status`, and a signed payment for an unfunded buyer sent through the
gate (the facilitator refused it at verify; see
[docs/history/request-path-budget.md](../../../docs/history/request-path-budget.md)). `--approve` and a funded payment have not run yet.
