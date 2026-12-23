# Roadmap to v1.0

**Status (2026-12-23).** The gate charges on Base Sepolia, in Circle's test USDC,
settled through the x402 Foundation's public test facilitator. It holds each paid
response until its payment has settled.

The project was first built and measured on the Radius network, which was retired in
December 2026. The network, its token and its client were removed from the code on
2026-12-14, and the policy rules that used to come from Radius's hosted control plane
are now written on the `PaymentPolicy` itself. What that leaves open:

- **The current build has been rerun on a cluster, in part.** On 2026-12-23 images
  `b5c7432b8b4a` on GKE passed the five-route rules check, the burst and replay drills,
  a 20-payment sample, a Redis kill and a filter pod deletion under paid traffic, and
  took a payment from the reference TypeScript client (the table is in the
  [README](README.md)). Not yet repeated on this build: the facilitator slow, hung and
  unreachable, a filter pod killed outright mid-settle, and the load test.
- **Most earlier measurements were taken on the retired network**, some of them on both
  networks. They are kept, dated and labelled, in [docs/history/](docs/history/README.md).
  A number from there is evidence of how the gate behaves, not of how Base performs.
- **Testnet only.** There is no mainnet profile yet.

This roadmap has one finish line, v1.0. Anything not needed to cross it is listed under
[After v1.0](#after-v10) and waits.

## What v1.0 means

v1.0 is done when all eight of these are true, each shown by a test anyone can rerun:

| # | Claim | Shown by |
|---|---|---|
| 1 | **Nothing is served unpaid.** | The drill set passes on the release candidate: cancelled and replayed payments, a drained wallet, one payment sent to two replicas, Redis killed, a filter pod killed mid-settle, the facilitator slow, hung and unreachable. |
| 2 | **A policy is more than a price.** | One route can allow, deny, rate-limit, give a free quota and check a bot's signature, from rules the seller applies with `kubectl`. The evaluator's 73 conformance vectors pass in `go test`. |
| 3 | **A stranger can install it.** | One manifest or chart on Envoy Gateway, and `docker compose up` with plain Envoy and no cluster. Both reach a paid 200 by following the README alone. |
| 4 | **Standard clients can pay.** | The reference x402 clients (TypeScript, Go, Python) pay through a real Envoy in CI. Payments signed by contract wallets are accepted. |
| 5 | **It can be operated.** | Prometheus metrics for every decision and every settlement outcome, alert rules, and no payment headers in logs. |
| 6 | **Its cost is measured.** | A load test with stated percentiles, and a side-by-side benchmark against single-container payment gateways on the same cluster, API, buyer and load. Raw results in the repo. |
| 7 | **It has taken real money.** | A 7-day testnet soak with every correctness indicator at target, then a mainnet canary on one route. |
| 8 | **It runs beyond Envoy.** | A Google Cloud load balancer calls the same filter and reaches a paid 200, with the response held until the payment settles. |

**Correctness indicators** (a payment gate is judged on these before availability):

| Indicator | Target |
|---|---|
| unpaid responses released / responses released | 0 |
| paid but undelivered, not recorded for refund | 0 |
| settlements confirmed on chain / paid responses released | 1.0 |
| reservations expired unreleased | 0 |
| added latency, p99 | stated, from the load test |

## Done so far

Each row was shown on the build and network of its date. "Both" means the retired
network and Base Sepolia.

| What | Shown | Where it stands now |
|---|---|---|
| The filter, the `PaymentPolicy` CRD and controller, the settler; replay and overdraft guards shared across replicas | Live on GKE from 2026-11-04, retired network | Rerun on GKE on Base Sepolia, 2026-12-23: burst, replay and a 20-payment sample pass |
| `captureMode: Sync` as the default: the response is held until the payment has settled; a record of every payment before it settles; a refund list for the one charged-but-unserved case | Drills on GKE, 2026-11-19 and 2026-11-20, both networks: no drill released a response unpaid | Rerun in part, 2026-12-23: Redis kill and filter pod deletion pass; facilitator faults and a hard kill mid-settle not yet |
| Policy rules: allow, deny, rate limits, free quotas, Web Bot Auth signatures, several payment options per charge | Five-route exit test on GKE, 2026-11-23, with rules fetched from the hosted control plane | Rerun on GKE, 2026-12-23, with the rules on the `PaymentPolicy`: 8 of 8. Web Bot Auth not rerun |
| Prometheus metrics; payment headers redacted in logs | 2026-11-25 | Unchanged |
| Runs without Kubernetes: `-prices-dir`, a `validate` command, [`deploy/compose/`](deploy/compose/README.md) | Smoke-tested in CI on every change | Current |
| Route identity from Envoy's route name, from host metadata, or from the `Host` header | 2026-12-02; the host mode runs in CI | Current |
| Behind a Google Cloud load balancer: one paid request, held 683 ms until it settled | 2026-12-03, scratch cluster, retired network ([write-up](docs/design/ext-proc-hosts.md)) | Not rerun; a supported setup is step 6 below |
| Load test tool (`x402-load`) and a first run | 2026-12-04, retired network ([results](docs/history/load-test.md)): the gate's own 402s were clean to 200 requests/s; the paid ramp stopped at that facilitator's limit | The tool is current; the run has to be repeated |

## Steps to v1.0

In order. One is in progress at a time; a step closes on its exit test.

### 1. Rerun on Base Sepolia

Deploy the current build and repeat what was shown before: the five-route rules check,
the Sync drill set, and the load test (the gate's own 402s, then a paid ramp agreed with
the facilitator's operators).

**Exit test.** The drill set passes with no response released unpaid, and the results,
with the build and date, replace the "rerun pending" rows above.

**So far (2026-12-23).** On GKE, images `b5c7432b8b4a`, two filter replicas: the rules
check 8 of 8; one payment sent 12 times at once served once; a payment settled outside
the gate refused; 20 of 20 sample payments settled, held 575 ms at the median; Redis
killed and a filter pod deleted under paid traffic with every charge matched by a
response. Remaining for the exit test: the facilitator slow, hung and unreachable, a
filter pod killed outright mid-settle, and the load test. Found: after a Redis outage
the refund list can name a payment that was in fact delivered.

### 2. Standard clients, and an install a stranger can follow

- The reference TypeScript, Go and Python clients pay through a real Envoy in CI. The
  TypeScript client (`@x402/fetch` 2.35.0) has paid the gate by hand, on a laptop and on GKE, on
  2026-12-23, with [`tools/clients/typescript/pay.mjs`](tools/clients/typescript/pay.mjs).
- The 402 names one client and one command that has been run against the gate. Until
  then it says only what any x402 v2 client has to do.
- Public multi-arch images and one manifest; a Helm chart if time allows.
- Contract-wallet signatures: first establish what the local signature check does with an
  EIP-1271 or ERC-6492 signature, then let those through to the facilitator's check.
- Alert rules for the correctness indicators.

**Exit test.** Someone who has not seen the repo installs it both ways from the README,
pays with a reference client, and reads the latency of that request from a metric.

**Cut first.** Contract-wallet signatures, then the Helm chart.

### 3. A mainnet facilitator, and a second chain

The public test facilitator covers Base Sepolia only. Mainnet needs a facilitator that
asks for an account, and each one authenticates differently.

- Facilitator authentication as configuration: an API key header from a Secret, and
  whatever else the chosen facilitator requires.
- **Base mainnet** as a profile, behind an explicit flag.
- **Arc** (Circle's chain; mainnet since 2026-09-16) as a profile, settled through
  Circle's facilitator. Circle's documentation describes x402 v2 `exact` with EIP-3009 on
  Arc, Base and Polygon, an API key, and a proof signed by the seller's key on each call.
  The gate holds no seller key today, so how to supply that proof is the open design
  question; a short spike on Arc testnet answers it.
- A per-network RPC override, needed once there is more than one network.

**Exit test.** A paid request on Arc testnet through Circle's facilitator, and the
Base mainnet profile passing the drill set against its facilitator's test network.

**Cut first.** Arc moves to *After v1.0*; Base mainnet stays.

### 4. MPP beside x402

The Machine Payments Protocol (Tempo and Stripe) uses the same 402 status with a
different wire format: a `WWW-Authenticate: Payment` challenge and an
`Authorization: Payment` credential. Today the x402 format is called directly throughout
the request path.

- A spike, from the specification and the Go SDK, on the cheapest correct route. The MPP
  documentation describes an `evm` method that serves MPP and x402 v2 clients from one
  endpoint; if that holds, one route can answer both protocols with the settlement path
  the gate already has.
- A protocol seam in the filter: detect, challenge, verify, settle, receipt.
- Native Tempo payments (the server broadcasts the buyer's signed transaction; no
  facilitator) only if the spike shows a seller needs them.

**Exit test.** One route answers an x402 v2 client and an MPP client, each paying once,
with the same replay and hold-until-settled guarantees.

**Cut first.** Native Tempo payments.

### 5. Proof

- A 7-day soak on Base Sepolia, started on the step 2 build and run alongside the rest.
- A reconciliation check: every payment the gate recorded against the transfers on chain.
- The benchmark: this gate and single-container payment gateways on the same cluster,
  API, buyer and load. Added latency at p50 and p99, behaviour with two replicas, and
  behaviour with the facilitator unreachable.
- Publish the results, the method and a recorded drill.

**Exit test.** The soak ends with every correctness indicator at target and
reconciliation at zero difference, and the benchmark can be rerun from the repo.

**Cut first.** A third gateway in the benchmark (one comparison stays).

### 6. Google Cloud load balancer, supported

The filter behind a Service Extensions callout on GKE Gateway, with an example
configuration and a rerunnable paid request. Beyond what the 2026-12-03 spike showed,
this needs HTTPS at the load balancer's front, a certificate the load balancer validates,
a second filter replica, a failure drill or two, and the wait while a new extension
takes effect handled, since traffic passes unfiltered until it does. Also TLS between
Envoy and the filter on the Envoy Gateway path: the filter's side is built
(`-tls-cert`, `-tls-key`); Envoy's side and certificate reload remain.

**Exit test.** A paid request through a Google Cloud load balancer passes, rerunnable
from the repo.

### 7. Mainnet canary and v1.0

- Isolated namespace and Redis, a cold `payTo`, images promoted by digest from the
  soaked build, a capped price, and a canary on one route with one wallet, on Base
  mainnet.
- Tag v1.0. Bring the README, this file and the architecture doc in line with what shipped.

**Exit test.** Real payments on mainnet for 48 hours on the canary route with every
correctness indicator at target.

## After v1.0

Ordered. Each item waits for its trigger, and none of them blocks v1.0.

| Item | What it is | Trigger to start |
|---|---|---|
| The fast lane | An opt-in mode where the gate submits the settlement itself while still holding the response, instead of waiting on a facilitator. | The facilitator round trip shown to be most of the held time on the chosen chain, and a seller who needs it shorter |
| A page to edit rules | A small read-and-edit view over the policies in a cluster. The rules are already plain fields on a `PaymentPolicy`. | A seller who cannot use `kubectl` |
| Permit2 paid live | A payment by Permit2 through the facilitator-only path, and a filter killed mid-settle on that path. The path is unit-tested. | A seller's token without EIP-3009, or a client that pays it |
| Limits on unsettled money in `Async` mode | A per-payer and a per-route ceiling on money served but not yet settled, so the opt-in serve-first mode has a stated worst case. | A seller who turns `Async` on |
| Facilitator failover | An ordered list of facilitators per option, with a cooldown after failures. | A facilitator outage during the soak |
| kgateway, agentgateway | Other proxies that call external-processing services. | Google Cloud working, or a user asking |
| Browser payment page | A page where a person connects a wallet and pays, with a short-lived pass afterwards. Needs its own threat review. | A seller with human traffic |
| Payment channels (`batch-settlement`) | Many requests settled as one transfer. [Earlier research](docs/history/batch-settlement.md). | Per-request settlement cost or latency shown to block a real use |
| Usage pricing (`upto`, `auth-capture`) | The final amount is known after the response. [Earlier research](docs/history/auth-capture.md). | A seller whose price depends on the response |
| More chains | Polygon and Arbitrum as profiles; Solana through a facilitator only. | A seller or buyer on that chain |
| Receipts endpoint and webhooks | A seller-facing record of settled payments. | A seller asking for accounting |

## Not planned

- A hosted service.
- Plugins for proxies that don't speak the external-processing protocol (Kong, NGINX,
  Traefik). Others maintain those.
- Running at CDN edges. A cluster filter does not run there; the fitting design, pay
  once and receive a signed token, stays a design note.
- A contract of our own. The gate settles through facilitators and standard tokens.
- GPU inference backends, and agent-protocol extensions (AP2, A2A).

## Scope rules

These exist so the project finishes.

1. A new idea goes to *After v1.0* with a trigger. It does not enter the current step.
2. A step closes on its exit test, not on its list being empty.
3. When a step runs long, its *cut first* items move to *After v1.0* before anything
   else changes.
4. Every number in the README and docs is measured and dated, or labelled an estimate.
5. A claim is added to the README only after the test that shows it has run.

## Prior art, stated up front

The two flaws that moved enforcement into the gateway, replay across replicas and
concurrent overdraft ([REPORT §10.4 and §10.5](legacy/llm-gateway/REPORT.md)), correspond
to flaw classes documented independently in
[arXiv 2605.30998](https://arxiv.org/abs/2605.30998) (*Free-Riding in the AI Economy*,
May 2026). The contribution here is not the discovery. It is the mitigation built into a
data plane, with what it costs to operate measured.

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
  step 6.
- **The response is held until the payment has settled,** with replay and overdraft
  state shared by every replica. Drilled on earlier builds, with the results in the repo.
- **A policy, not only a price.** Rules, limits, quotas and bot-signature checks are
  fields on a `PaymentPolicy`.
- **Chain, token and facilitator are a profile.** One profile today, Base Sepolia.
