# Roadmap to v1.0

**Status (2026-12-03).** The gate is live on GKE with Envoy Gateway, on Radius testnet
and Base Sepolia. It holds each paid response until its payment has settled, and no
failure drill has released a response unpaid. Phase 1 is done: a Radius Platform project's
policy (allow, deny, rate limits, free quotas, bot signatures, several payment options)
drives routes on the cluster, and its exit test passed on 2026-11-23.

Phase 2 is in progress. The gate now exports Prometheus metrics, runs without Kubernetes
(`docker compose up` with a plain Envoy), and enforces a Platform project's policy there
too. On 2026-12-03 the same filter ran behind a **Google Cloud load balancer** instead of
Envoy and took a payment: one paid request on a scratch cluster, held until it settled
([how, and what it does not show](docs/design/ext-proc-hosts.md#spike-results-step-2-2026-12-03)).
The gate is still testnet only, has no alert rules, chart or public images yet, and has
not been load tested.

This roadmap has one finish line, v1.0, and four phases to reach it. Anything that is
not needed to cross that line is listed under [After v1.0](#after-v10) and waits.

## What v1.0 means

v1.0 is done when all eight of these are true, each shown by a test anyone can rerun:

| # | Claim | Shown by |
|---|---|---|
| 1 | **Nothing is served unpaid.** | The drill set passes on the release candidate: cancelled and replayed payments, a drained wallet, one payment sent to two replicas, Redis killed, a filter pod killed mid-settle, the facilitator slow, hung and unreachable. |
| 2 | **A policy is more than a price.** | One route can allow, deny, rate-limit, give a free quota, check a bot's signature and offer several payment options, from a policy the seller edits without touching the cluster. Every public conformance vector passes in `go test`. |
| 3 | **A stranger can install it.** | One manifest or chart on Envoy Gateway, and `docker compose up` with plain Envoy and no cluster. Both reach a paid 200 by following the README alone. |
| 4 | **Standard clients can pay.** | The reference x402 clients (TypeScript, Go, Python) and `radius-cli` pay through a real Envoy in CI. Payments signed by contract wallets are accepted. |
| 5 | **It can be operated.** | Prometheus metrics for every decision and every settlement outcome, alert rules, and no payment headers in logs. |
| 6 | **Its cost is measured.** | A load test with stated percentiles, and a side-by-side benchmark against single-container payment gateways on the same cluster, API, buyer and load. Raw results in the repo. |
| 7 | **It has taken real money.** | A 7-day testnet soak with every correctness indicator at target, then a mainnet canary on one route. |
| 8 | **It runs beyond Envoy.** | A Google Cloud load balancer calls the same filter and reaches a paid 200, with the response held until the payment settles. The Phase 2 spike that this claim was conditional on passed on 2026-12-03 ([results](docs/design/ext-proc-hosts.md#spike-results-step-1-2026-12-03)), so the claim stays in v1.0. It is shown when Phase 3's rerunnable version passes, not by the spike's single request. |

**Correctness indicators** (a payment gate is judged on these before availability):

| Indicator | Target |
|---|---|
| unpaid responses released / responses released | 0 |
| paid but undelivered, not recorded for refund | 0 |
| settlements confirmed on chain / paid responses released | 1.0 |
| reservations expired unreleased | 0 |
| added latency, p99 | stated, from the load test |

## Done so far

| Milestone | What it delivered | Evidence |
|---|---|---|
| Core path (M1–M5) | The filter, the `PaymentPolicy` CRD and controller, the settler, replay and overdraft guards shared across replicas. Live on GKE since 2026-11-04. | [docs/architecture.md](docs/architecture.md#status) |
| Money safety (M6a) | `captureMode: Sync` as the default: verify with the facilitator on the request, check on chain and settle while Envoy holds the response. A record of every payment before it settles, and a refund list for the one charged-but-unserved case. Chain, token and facilitator as a profile, with Radius testnet and Base Sepolia both drilled. | [docs/design/request-path-budget.md](docs/design/request-path-budget.md) |
| Policy (M6b) | The controller polls Radius Platform for a project's compiled policy and keeps the last good version. The filter evaluates path rules, allow and deny, rate limits, free quotas and Web Bot Auth signatures, with counters in Redis, and charges in every option a rule offers. The 402 lists every option and gives one `radius-cli` command that pays them. 73 of 73 public conformance vectors pass. | [Phase 1 exit test](docs/design/request-path-budget.md#phase-1-exit-test-on-gke-2026-11-23) |

## Phases to v1.0

One phase is in progress at a time, except the soak, which runs on its own once
started. A phase closes when its exit test passes. Each phase names what gets cut first
if it runs long, so a phase is shortened before it is extended.

### Phase 1 — Policy (M6b), done 2026-11-23

What makes this gate more than a price per route: the seller's rules live in Radius
Platform, and the gate pulls and enforces them.

- Charge on policy routes with EIP-3009 options (#91).
- A facilitator-only path for Permit2 and tokens the gate does not know (#92).
  Unit-tested; its live payment waits under *After v1.0*.
- Bot-signature checks (Web Bot Auth) for rules that depend on who the caller is (#100,
  #101; run on GKE 2026-11-23).
- The 402 lists every payment option, as JSON, markdown or HTML by `Accept` (#107).
- Docs, drill scripts and demo manifests for policy routes; a check on GKE against a
  real Platform project (#106; exit test 2026-11-23).

**Exit test.** On the cluster, one Platform project drives five routes: charged, free,
denied, metered (free quota, then charged) and rate-limited. Each behaves as the policy
says, a payment in each offered EIP-3009 option settles, and editing the policy in
Platform changes the gate's behaviour with no `kubectl`. The Permit2 option is offered
but not paid live: no client we can fund pays it yet (see *After v1.0*).

**Cut first.** HTML rendering of the option list (JSON and markdown stay). Not cut.

**Result.** Passed on 2026-11-23, images `1b5b9a0373c3`:
[`platform.sh all`](tools/drills/platform.sh) 10 of 10 on the five routes, a payment in
each EIP-3009 option and its replay; the policy edit with no `kubectl` shown the same day
on the same project. [Write-up](docs/design/request-path-budget.md#phase-1-exit-test-on-gke-2026-11-23).

### Phase 2 — Adoptable (M6c)

Everything a team needs to try it in ten minutes and run it without us.

- **Metrics and alerts.** Counters and histograms for every filter decision, settlement
  outcome and dependency call; alert rules for the correctness indicators.
- **Standalone mode.** `-prices-file` in place of the ConfigMap watch, plain Envoy route
  names, a `validate` command for a price file, and a `deploy/compose/` with Envoy,
  the filter, Redis, the settler and a demo backend.
- **Refuse unpriced routes.** A flag that answers 503 for a route missing from the
  price table. On by default in standalone mode, where one filter covers every route
  and a typo would otherwise serve free.
- **Platform policies without Kubernetes.** `x402-controller sync` polls a Radius Platform
  project and writes the price file and bot-signature keys the filter reads in standalone
  mode, keeping the last good policy when Platform is unreachable. A Platform project's
  rules then apply on plain Envoy, where a single-container gate would run.
- **Install.** A Helm chart and public multi-arch images, with a plain manifest rendered
  from the chart for clusters without Helm.
- **Client interop in CI.** The reference TypeScript, Go and Python clients and
  `radius-cli`, paying through a real Envoy.
- **Contract-wallet signatures.** First establish what the local signature check does
  with an EIP-1271 or ERC-6492 signature today; then let those through to the
  facilitator's verification instead of refusing them.
- **Load test.** Stated percentiles at a stated concurrency.
- **Route identity beyond Envoy.** The filter finds a route's prices from Envoy's route
  name today, and refuses without it. Other hosts of the same external-processing
  protocol don't send that name, so the filter can also take the route from metadata the
  host sends, or from the `Host` header where the proxy routes by host. It reads the
  client address under either host's attribute name.
- **Google Cloud load balancer spike.** Google Cloud's Application Load Balancers call
  external services through the same protocol (Service Extensions). A time-boxed test
  answers whether the callout can return a 402 on the request, return it on the response
  while the payment settles, and hold a response for as long as a settlement takes, and
  what the extra hop costs. The answers decide claim 8.

**Progress (2026-12-03).**

| Item | State |
|---|---|
| Metrics | Done (#118): every filter decision, settlement outcome and dependency call; payment headers redacted in debug logs. Alert rules are still to do |
| Standalone mode, refuse unpriced routes | Done (#120, #124): `-prices-dir`, a `validate` command, [`deploy/compose/`](deploy/compose/README.md), smoke-tested in CI |
| Platform policies without Kubernetes | Done (#122): `x402-controller sync`, run against a production Platform project |
| Route identity beyond Envoy | Done (#128): `-route-from xds`, `metadata` or `host`; the host mode runs in CI on plain Envoy |
| Google Cloud load balancer spike | Done, passed (#131). The answers: a 402 on the request, yes; a 402 in place of the response, yes; a response held up to 10 s; the route carried as extension metadata; about 5 ms added at the median. Then one paid request through this filter, held 683 ms until it settled on Radius testnet |
| TLS on the filter's gRPC port | Flags done (#130), pulled forward from Phase 3 because the load balancer requires TLS on that hop |
| Install (chart, public images), client interop in CI, contract-wallet signatures, load test, alert rules | To do |

**Exit test.** Someone who has not seen the repo installs it both ways from the README,
pays with a reference client, and reads the latency of that request from a metric.

**Cut first.** Contract-wallet signatures (their live check depends on the facilitator),
then the Helm chart (the rendered manifest stays).

### Phase 3 — Proof (M6d)

- Start the 7-day soak on the Phase 2 build. It runs alongside the rest of this phase.
- TLS between Envoy and the filter. The filter's side is built (`-tls-cert`, `-tls-key`,
  #130); what remains is Envoy's side (a CA and a `BackendTLSPolicy`), how certificates
  are issued, and reloading a renewed one without a restart.
- Google Cloud load balancer support (the Phase 2 spike passed): the filter behind a
  Service Extensions callout on GKE Gateway, with an example configuration and a
  rerunnable paid request. Beyond what the spike showed, this needs HTTPS at the load
  balancer's front, a certificate the load balancer validates, a second filter replica,
  a failure drill or two, and the wait while a new extension takes effect handled, since
  traffic passes unfiltered until it does.
- A reconciliation check: every payment the gate recorded against the transfers on chain.
- The benchmark: this gate and single-container payment gateways on the same cluster,
  API, buyer and load. Added latency at p50 and p99, behaviour with two replicas, and
  behaviour with the facilitator unreachable.
- Publish the results, the method and a recorded drill.

**Exit test.** The soak ends with every correctness indicator at target and
reconciliation at zero difference, the benchmark can be rerun from the repo, and a paid
request through a Google Cloud load balancer passes.

**Cut first.** A third gateway in the benchmark (one comparison stays).

### Phase 4 — Mainnet and v1.0

- Radius mainnet first: its facilitator already offers the same payment kinds as
  testnet, so this is a profile switch, re-verified at cutover.
- Isolated namespace and Redis, a cold `payTo`, images promoted by digest from the
  soaked build, a capped price, and a canary on one route with one wallet.
- Base mainnet as a second canary, settled through the Radius mainnet facilitator: its
  `/supported` lists USDC on Base mainnet by EIP-3009 and Permit2 (checked 2026-11-23),
  so no other facilitator account is needed. Its profile also puts Base USDC into the
  402's one `radius-cli` command, which pays it from 0.8.0.
- The 402's pay path on mainnet, run live at cutover: the `radius-cli --network mainnet`
  command it prints pays the canary route, and the fund step names radius-cli's mainnet
  faucet if that faucet works for a fresh wallet (it prints `wallet address` until then).
- Tag v1.0. Bring the README, this file and the architecture doc in line with what shipped.

**Exit test.** Real payments on mainnet for 48 hours on the canary route with every
correctness indicator at target.

**Cut first.** The Base mainnet canary moves to v1.1; the Radius canary stays.

## After v1.0

Ordered. Each item waits for its trigger, and none of them blocks v1.0.

| Item | What it is | Trigger to start |
|---|---|---|
| The fast lane | An opt-in mode where the gate submits the settlement itself while still holding the response. The settle step alone measured a median of 91 ms on Radius from GKE; end to end it is unbuilt. Needs keys in the cluster and a pool of them. | The benchmark shows the facilitator is most of a paid request's wait |
| Permit2 paid live | A payment in the Platform's Permit2 option (SBC on Base Sepolia) through the facilitator-only path, and a filter killed mid-settle on that path. The buyer script with the reference client is in [`tools/drills/permit2-buyer`](tools/drills/permit2-buyer/); [why it has not run](docs/design/request-path-budget.md#policy-routes-against-the-production-platform-2026-11-23). | SBC on Base Sepolia for our buyer, `radius-cli` able to pay that option, or a seller asking for Permit2 |
| Limits on unsettled money in `Async` mode | A per-payer and a per-route ceiling on money served but not yet settled, so the opt-in serve-first mode has a stated worst case. First, the in-flight sum must outlive a stalled settler: today its Redis key expires 30 s after the last reservation, so a settler down for longer lets the same balance be reserved again. `Sync`, the default, is not affected. | A seller asks for `Async` |
| Facilitator failover | An ordered list of facilitators per option, with a cooldown after failures. | A facilitator outage during the soak, or a second mainnet facilitator in use |
| kgateway | Another Envoy-based gateway through its own external-processing attachment. | Google Cloud working, or a user asking |
| agentgateway | A proxy for agent traffic, not built on Envoy, that calls external-processing services. | Google Cloud working, or a user asking |
| Browser payment page | A page where a person connects a wallet and pays, with a short-lived pass afterwards. Needs its own threat review. | A seller with human traffic |
| Payment channels (`batch-settlement`) | Many requests settled as one transfer. [What it would take](docs/design/batch-settlement.md). | Per-request settlement cost or latency shown to block a real use |
| Usage pricing (`upto`, `auth-capture`) | The final amount is known after the response. [What it would take](docs/design/auth-capture.md). | A seller whose price depends on the response |
| More chains | Polygon, Arbitrum, Arc as profiles; Solana through a facilitator only. | A seller or buyer on that chain |
| MPP | A second protocol on the same 402 status, behind the same policy. | The spec read and a facilitator that speaks it |
| Receipts endpoint and webhooks | A seller-facing record of settled payments. | A seller asking for accounting |

## Not planned

- A hosted service or dashboard. Radius Platform is the control plane for policies.
- Plugins for proxies that don't speak the external-processing protocol (Kong, NGINX,
  Traefik). Others maintain those.
- Running at CDN edges. A cluster filter does not run there; the fitting design, pay
  once and receive a signed token, stays a design note.
- A contract of our own. The gate settles through facilitators and standard tokens.
- GPU inference backends, and agent-protocol extensions (AP2, A2A).

## Scope rules

These exist so the project finishes.

1. A new idea goes to *After v1.0* with a trigger. It does not enter the current phase.
2. A phase closes on its exit test, not on its list being empty.
3. When a phase runs long, its *cut first* items move to *After v1.0* before anything
   else changes.
4. Every number in the README and docs is measured and dated, or labelled an estimate.
5. A claim is added to the README only after the test that shows it has run.

## Prior art, stated up front

The two flaws that moved enforcement into the gateway, replay across replicas and
concurrent overdraft ([REPORT §10.4 and §10.5](legacy/llm-gateway/REPORT.md)), correspond
to flaw classes documented independently in
[arXiv 2605.30998](https://arxiv.org/abs/2605.30998) (*Free-Riding in the AI Economy*,
May 2026). The contribution here is not the discovery. It is the mitigation built into a
production data plane, with what it costs to operate measured.

Enforcing x402 in infrastructure with the application untouched is not new either:

- **AWS** documents the pattern on CloudFront and Lambda@Edge
  ([guide](https://builder.aws.com/content/38fLQk6zKRfLnaUNzcLPsUexUlZ/monetize-any-http-application-with-x402-and-cloudfront-lambdaedge)):
  verify on the origin request, settle on the origin response for a status below 400.
- **Cloudflare** has announced a Monetization Gateway.
- **[traefik-x402](https://github.com/lukaszraczylo/traefik-x402)** (October 2026, MIT)
  is a Traefik middleware that verifies before the upstream and settles before the first
  byte reaches the client. Its replay guard is in memory per Traefik instance.
- Other open-source gateways take the Envoy and Gateway API route as well. The space is
  moving quickly, so this list is a snapshot.

What this project adds:

- **Inside the cluster's own Envoy,** not a CDN and not a second proxy.
- **Not tied to Envoy.** The filter speaks Envoy's external-processing protocol, which
  Google Cloud's load balancers speak too. It has taken a payment behind one, with the
  response held until settled (one request, 2026-12-03); making that rerunnable is
  Phase 3.
- **The response is held until the payment has settled,** with replay and overdraft
  state shared by every replica. Drilled, with the results in the repo.
- **A policy, not only a price.** Rules, limits, quotas and payment options come from
  Radius Platform, or a route is priced directly with a `PaymentPolicy`.
- **Chain, token and facilitator are configuration,** run on Radius and on Base.

## Why Radius

The gate holds a response while its payment settles, so the rail decides how long a
paying caller waits. Through a facilitator the held response took about 0.55 s at the
median on both Radius testnet and Base Sepolia (GKE, 2026-11-19, n=100), and most of that
is the facilitator round trip, not the chain.

| Radius property | Evidence | What it gives the gate |
|---|---|---|
| Finality on the timescale of the request, no block interval, no reorgs | Docs: a sync receipt is "~100 ms, final". Measured from GKE: a self-submitted transfer reached its final receipt in 91 ms at the median (500 settles, 2026-11-19) | One receipt is final, so there is no confirmation-depth logic. It is what makes the fast lane worth building. |
| A fixed, small fee with no bidding | Transaction-cost API: `$0.000100` per transfer | A price has a computable floor, so a $0.001 call is still economic. |
| Stablecoin-native | SBC is priced in USD; the facilitator sponsors gas | A buyer, including an agent, holds one asset. |
| An x402 V2 facilitator on testnet and mainnet | `/supported` on both | No contract and no keys in the cluster, on either network. |

Whether Radius is measurably faster than another chain for a held response is an open
question until the fast lane runs end to end and the same benchmark runs elsewhere.
Through facilitators, the two chains measured the same.

## Related work

[Anteroom](https://anteroom.dev) ([source](https://github.com/radiustechsystems/anteroom))
is a self-hosted reverse proxy that gates a single app behind proof-of-work, with an
experimental x402 pay door. It is the front door for one app; this is the toll layer
for a platform's gateway.

## How it got here

The project began as an LLM pay-per-prompt gateway with its own escrow contract, which
still lives, with its tests green, under [`legacy/llm-gateway/`](legacy/llm-gateway/).
An audit of it found two flaws that an application cannot fix on its own, because they
come from where enforcement runs. Enforcement moved into the gateway, the escrow
contract was shelved in favour of facilitator settlement, and the backend became any
unmodified HTTP service. The first data-plane design served the response and settled
afterwards; measuring it showed the loss was unbounded, and M6a replaced it with
settling while the response is held.
