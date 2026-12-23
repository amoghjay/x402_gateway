# Status and roadmap

This project demonstrates one idea: per-request payments enforced in the gateway layer,
by a filter and a CRD, with no change to the application, and portable across gateways
and load balancers that call external-processing services. This page says how far the
demonstration goes and what would come next. Nothing below has a date.

## Works today

Each item has been run; the evidence is in [docs/results.md](docs/results.md).

- **The gate on Envoy Gateway.** A `PaymentPolicy` prices a route; the filter answers
  402, checks a payment, and holds the response until the payment has settled on chain.
  Replay and balance state are shared by every replica.
- **Rules on the policy.** Allow, deny, rate limits, free quotas, a charge per path and
  verified bot signatures ([docs/rules.md](docs/rules.md)).
- **Three ways to run it.** Docker Compose with a plain Envoy and no cluster; any
  cluster with Envoy Gateway from one install manifest; the project's own GKE setup.
- **A second kind of host.** The same filter took a paid request behind a Google Cloud
  Application Load Balancer, on an earlier build.
- **Operable.** Prometheus metrics for every decision and settlement outcome, payment
  headers kept out of logs, and a list of payments charged without a confirmed delivery.
- **Standard clients.** The 402 is plain x402 v2; the reference TypeScript client pays it.

## Known gaps

- **Testnet only.** One network profile, Base Sepolia.
- **Drills not rerun on the current build:** facilitator slow, hung and unreachable; a
  filter pod killed outright mid-settle; the load test. Earlier builds passed them.
- **The refund list can over-report** after a Redis outage.
- **Reference clients are not in CI.** The Go and Python clients are untried.
- **The Google Cloud run is one request** on a scratch cluster, not a supported setup.
- **Contract-wallet signatures** (EIP-1271, ERC-6492) are untested.

## Next, in rough order

1. **Close the gaps above** on the current build: the remaining drills, the load test,
   the refund-list fix, and the reference clients in CI.
2. **Base mainnet.** A mainnet profile behind an explicit flag, facilitator
   authentication as configuration, and a canary on one route. The public test
   facilitator covers testnets only, so this needs a facilitator that takes an account.
3. **More hosts.** Google Cloud load balancers as a supported, rerunnable setup; then
   kgateway and agentgateway, which call the same protocol
   ([docs/design/ext-proc-hosts.md](docs/design/ext-proc-hosts.md)).
4. **A benchmark** against single-container payment gateways on the same cluster, API,
   buyer and load.

## Ideas, not commitments

| Idea | What it is |
|---|---|
| MPP beside x402 | The Machine Payments Protocol uses the same 402 status with a different wire format. One route could answer both. |
| More chains | Arc through Circle's facilitator; Polygon and Arbitrum as profiles. |
| A faster settle | The gate submits the settlement itself while still holding the response, instead of waiting on a facilitator. |
| A human-readable price | `price: "0.001"` with the token's decimals applied, instead of atomic units. |
| Limits in `Async` mode | A ceiling on money served but not yet settled, for the opt-in serve-first mode. |
| Usage pricing | Schemes where the amount is known after the response. [Earlier research](docs/history/auth-capture.md). |
| Payment channels | Many requests settled as one transfer. [Earlier research](docs/history/batch-settlement.md). |
| A browser payment page | For human traffic: connect a wallet, pay, get a short-lived pass. |

## Not planned

- A hosted service.
- Plugins for proxies that do not speak the external-processing protocol (Kong, NGINX,
  Traefik). Others maintain those.
- Running at CDN edges. A cluster filter does not run there.
- A contract of our own. The gate settles through facilitators and standard tokens.

## Ground rules

- Every number in this repository is measured and dated, or labelled an estimate.
- A claim goes in the README only after the test that shows it has run.

The project was first built on the Radius network, which was retired in December 2026.
Records from that period are in [docs/history/](docs/history/README.md).
