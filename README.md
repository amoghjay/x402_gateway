# x402 Gateway

**Charge for any HTTP route from the gateway, not the app.** An Envoy `ext_proc` filter
and a Kubernetes `PaymentPolicy` put a route behind
[x402](https://github.com/x402-foundation/x402) per-request payments in USDC. The backend
does not change, and no response leaves until its payment has settled on chain.

```yaml
apiVersion: x402.dev/v1alpha1
kind: PaymentPolicy
metadata: {name: httpbin, namespace: demo}
spec:
  targetRef: {name: httpbin}   # an HTTPRoute in this namespace
  network: base-sepolia
  price: "1000"                # 0.001 USDC
  payTo: "0x2a52…BfBe4"
```

![The walkthrough on a live cluster: a 402, a paid request settled on chain, a replay refused, the policy deleted and re-applied](docs/assets/demo.gif)

*[`tools/demo/walkthrough.sh`](tools/demo/walkthrough.sh) against the demo cluster on
Base Sepolia, unedited, 2026-12-23.*

`kubectl apply` the policy and the route answers `402 Payment Required`. A buyer signs,
retries, and gets a `200`. `kubectl delete` it and the route is free again. The backend
pod never restarts, and it learns who paid from one request header.

## What has been shown

On GKE with Envoy Gateway and two filter replicas, on Base Sepolia, 2026-12-23
([v0.9.0](https://github.com/amoghjay/x402_gateway/releases/tag/v0.9.0), images
`b5c7432b8b4a`):

| Check | Result |
|---|---|
| the five policy rules, a payment and its replay ([`rules.sh all`](tools/drills/rules.sh)) | 8 of 8 checks pass |
| one signed payment sent 12 times at once | one 200, eleven 402; one price spent |
| a payment already settled outside the gate, sent through it | 402 |
| 20 paid requests, one after another | 20 settled and served; exactly 0.020 USDC spent |
| what the gate added to those (n=21) | 138 ms before the backend at the median, with the facilitator's `/verify`; the response held 575 ms at the median for settlement, 781 ms at p90 |
| Redis killed during 15 paid requests | 5 served and charged, 10 answered 503 and not charged |
| a filter pod deleted during 15 paid requests | 15 served and charged |
| the reference TypeScript client, `@x402/fetch` 2.35.0 | 200, settled on chain ([transaction](https://sepolia.basescan.org/tx/0x7e3e18a3325f1e8f338ace3fd0c0f7af08e566ba334ba0a7c776706c0800ede5)) |

No request was served unpaid and none was charged without a response. Over the whole run
the buyer's balance fell by 0.043 USDC: the 42 paid responses, and the one payment
settled outside the gate on purpose.

**Status: testnet only.** One network today, Base Sepolia, in Circle's test USDC, through
the x402 Foundation's public test facilitator. What this build has not shown:

- A slow, hung or unreachable facilitator, a filter pod killed outright mid-settle, and
  the load test have not been rerun on it. Earlier builds passed them on the Radius
  network, where the project was first built and which was retired in December 2026;
  those records are dated and kept in [docs/history/](docs/history/README.md).
- After the Redis kill, the settler listed one payment as charged without a confirmed
  delivery although the totals show it was served. That list can over-report after a
  Redis outage.
- Anything in this README dated before 2026-12-14 was measured on an earlier build, and
  says on which network.

What is left before v1.0 is in the [roadmap](ROADMAP.md).

## Try it on your laptop

Docker with Compose, and Go 1.27 for the test buyer. No cluster, no account: Envoy, the
filter, Redis, the settler and a demo API, from [`deploy/compose/`](deploy/compose/README.md).

```bash
cd deploy/compose && cp .env.example .env     # set PAY_TO to a wallet you control
docker compose up --build
curl -i localhost:8080/anything/paid          # 402: 0.001 USDC on Base Sepolia

cd ../.. && go run ./cmd/x402-buyer keygen    # a key in ~/.x402, prints its address
# send that address test USDC on Base Sepolia from https://faucet.circle.com
go run ./cmd/x402-buyer pay -max 0.001 'http://localhost:8080/anything/paid'   # 200

curl -s localhost:9090/metrics | grep 'phase_duration_seconds_sum.*route="paid"'   # what the gate added, by phase
```

Pointing it at your own API is two lines in `.env` and a route per price; the
[compose README](deploy/compose/README.md#use-it-with-your-api) has the steps.

The 402 is plain x402 v2 (`exact`, EIP-3009), so any v2 client should be able to pay it.
Tested so far: the repo's own buyer, and the reference TypeScript client
(`@x402/fetch` 2.35.0), run by hand from [`tools/clients/typescript/`](tools/clients/typescript/pay.mjs):

```bash
cd tools/clients/typescript && npm install
node pay.mjs ~/.x402/buyer-base-sepolia.key http://localhost:8080/anything/paid   # status 200, and the receipt
```

The reference Go and Python clients, and all three in CI, are step 2 of the roadmap.

## Why the data plane forces the design

Envoy gives an external filter a fixed budget per message: 200 ms by default. A filter
that runs out gets the request failed (504), or, if it fails open, **releases the
response unpaid**. A facilitator takes 0.3–0.4 s to verify and about 0.5–1 s to settle
(measured). So the filter **verifies locally in milliseconds on the request**, asks the
facilitator's `/verify` (`-facilitator-verify`, on by default), and
settles **on the response, while Envoy holds it** (`captureMode: Sync`, the default)
([design note](docs/history/request-path-budget.md)):

```
request_headers   no payment  → 402 + PAYMENT-REQUIRED          (backend never sees it)
                  payment     → verify the signature locally (~0.1 ms),
                                check the cached balance, RESERVE in Redis,
                                then the facilitator's /verify (~0.3–0.4 s)
response          2xx or 3xx  → hold it: check on chain the payment is unspent,
                  (not 304)     settle through the facilitator, then
                                  settled → release, with the transaction
                                  refused → 402 in its place     (nobody is charged)
                                  unclear → ask the chain; still unclear → 503
                  otherwise   → drop the reservation             (nobody is charged)
```

Nothing is served unless its transfer is on chain, so a cancelled authorization, a
moved balance or a replayed payment can cost the seller a backend call, never a
response. The check on chain before settling is there because a facilitator may answer
a repeated settle with success. The shared Redis reservation still stops what an
app-level gateway can't: a payment replayed against another replica, and concurrent
requests overdrawing one balance. A broken `PaymentPolicy` makes its route answer 503,
never serve free.

Measured on GKE on 2026-11-19, on the retired network and on Base Sepolia: the held response
took about 0.55 s at the median (p99 under 1 s, n=100 at four concurrent buyers);
refused settlements, replays, a deleted Redis record, a facilitator slow by 3 s or 8 s,
a hung or unreachable facilitator and a rolling restart mid-settle all ended with
nobody served unpaid and nobody charged without a response. The one case where a buyer
can still pay and get a 503 is a filter pod killed outright mid-settle; the filter
records every payment before settling it, and the settler lists any that were charged
without a confirmed delivery, for a refund ([results](docs/history/request-path-budget.md),
[how to list them](deploy/k8s/README.md)).

`captureMode: Async` is the opt-in fast path: the response goes out at once and the
`x402-settler` settles about a second later. The payer can cancel or move the funds in
that gap and the seller carries the loss, capped per wallet but not in total.

## Architecture

```
app team ─kubectl apply─► PaymentPolicy ─► x402-controller ─► EnvoyExtensionPolicy + price table

buyer ─► GCP LB ─► Envoy Gateway ─ext_proc─► x402-filter ─/verify, /settle (Sync)─► facilitator
                        │                        │                                          ▲
                        ▼                        ▼                                          │ /settle
                 unmodified backend          Redis (nonce, in-flight, ─settle stream─► x402-settler
                                             balance cache)               (Async)
```

Three Go binaries: the filter, the controller and the settler. On a `captureMode: Sync`
route, the default, the filter calls the facilitator itself: `/verify` on the request,
`/settle` while Envoy holds the response. The settler settles `Async` routes from the
Redis stream, and lists payments charged without a confirmed delivery. The request path
never calls the Kubernetes API. The cluster holds **no private keys**:
buyers sign, and the facilitator submits the transfer. The full map, the three flows and
the reasoning are in [docs/architecture.md](docs/architecture.md).

## Rules, not only a price

A `PaymentPolicy` can carry ordered rules instead of one price. The first rule a request
matches decides it:

```yaml
spec:
  targetRef: {name: httpbin-rules}
  network: base-sepolia
  payTo: "0x2a52…BfBe4"
  unmatched: Allow
  rules:
    - name: free
      match: {path: /anything/rules/free, methods: [GET]}
      action: Allow
    - name: blocked
      match: {path: /anything/rules/blocked}
      action: Deny
      deny: {status: 403, code: not_for_sale}
    - name: limited
      match: {path: /anything/rules/limited}
      rateLimit: {key: Global, quota: 5, window: 1m}
      action: Allow
    - name: metered                 # three free a minute per address, then paid
      match: {path: /anything/rules/metered}
      freeQuota: {key: IP, quota: 3, window: 1m}
      action: Charge
      price: "1000"
    - name: paid
      match: {path: "/anything/rules/paid/:id"}
      action: Charge
      price: "1000"
```

A rule can also match on client address ranges, and on a verified
[Web Bot Auth](https://datatracker.ietf.org/wg/webbotauth/about/) signature: the
controller fetches the key directory of each origin a rule names, and the filter checks
the request's signature against it. Counters for limits and quotas live in Redis, shared
by every replica. [`deploy/k8s/demo-rules/`](deploy/k8s/demo-rules/README.md) has this
policy and [`tools/drills/rules.sh`](tools/drills/rules.sh) checks each path against a
gateway.

The controller compiles the rules into a policy document the filter evaluates; without
Kubernetes, `x402-controller compile` writes the same files for a filter started with
`-prices-dir`. The
evaluator is a Go port of an MIT-licensed reference ([NOTICE](NOTICE)) and passes that
reference's 73 conformance vectors in `go test ./internal/policy/`. Where this gate
differs from the reference on purpose:

- **Paths are matched after Envoy normalizes them** (dot segments removed, slashes
  merged). That is the path Envoy routes on and the backend receives, so a rule cannot
  be dodged with `/free/../paid`.
- **The gate keeps a record of payments.** It claims every payment in Redis against
  replay, checks the signature and the payer's balance itself, keeps a held-payment
  record, and reads the authorization's state on chain before settling. The reason: a
  facilitator this gate ran against answered a repeated `/settle` with success
  (2026-11-20), so a facilitator alone does not stop a replay.
- **A redirect is charged.** The gate settles on a 2xx and on a 3xx other than 304,
  because a redirect's `Location` can be the content itself, such as a presigned
  download URL.
- **A rule that lists methods never matches `HEAD` or `OPTIONS`**, as in the reference
  evaluator. A `HEAD` to a `GET`-only rule is decided by a later rule or by `unmatched`.

## Networks

Chain, token and facilitator are one profile in
[`internal/chain/`](internal/chain/chain.go). There is one today: Base Sepolia, Circle's
test USDC, the x402 Foundation's test facilitator. Another network is one more profile
if its stablecoin has EIP-3009 and its facilitator speaks x402 v2. Base mainnet, Arc
through Circle's facilitator, and MPP beside x402 are steps 3 and 4 of the
[roadmap](ROADMAP.md); none of them is built.

The gate holds a paid response while its payment settles, so the facilitator decides how
long a paying caller waits: about 0.55 s at the median on Base Sepolia in the
2026-11-19 run above.

## Beyond Envoy

The filter is an external-processing (`ext_proc`) service, and Envoy is not the only
thing that calls one. Google Cloud's Application Load Balancers do, through Service
Extensions. On 2026-12-03 this filter ran behind one on GKE Gateway, with two flags
changed and no change to its payment logic:

| Check, through a Google Cloud load balancer | Result |
|---|---|
| unpaid request | 402 from the filter, 180 of 180 |
| paid request (0.001 of the retired network's token) | 200; the response was held 683 ms until the payment settled, then released with its receipt |
| where the route came from | metadata the load balancer attaches to its calls (`-route-from=metadata`) |
| the hop to the filter | TLS (`-tls-cert`, `-tls-key`); about 5 ms added at the median |

That is one paid request on a scratch cluster, not a drill set or a load test. What was
run, what it found and what it does not show are in
[docs/design/ext-proc-hosts.md](docs/design/ext-proc-hosts.md), with the manifests in
[`tools/spikes/gcp-callout/`](tools/spikes/gcp-callout/). Making it a supported, rerunnable
setup is in the [roadmap](ROADMAP.md).

## Run it yourself

- **On a laptop, no cluster:** [`deploy/compose/`](deploy/compose/README.md), as above.
- **On any cluster with Envoy Gateway:** [`deploy/quickstart/`](deploy/quickstart/README.md):
  a Helm install, one `install.yaml` from the latest release, and a policy. Images are
  published for linux/amd64 and linux/arm64.
- **The project's own GKE setup:** [`deploy/terraform/`](deploy/terraform/README.md)
  builds the project (zonal cluster, spot workload pool, Artifact Registry, keyless CI
  push), and [`deploy/k8s/`](deploy/k8s/README.md) has the apply order.

## Repository

| Path | What |
|---|---|
| `api/v1alpha1/` | the `PaymentPolicy` type; the CRD is generated into `deploy/k8s/crd/` |
| `cmd/` | `x402-filter`, `x402-controller`, `x402-settler`, and `x402-buyer` (a test client) |
| `internal/` | the ext_proc server, the local verifier, the Redis reserve and settle stream, the controller ([map](docs/architecture.md#repository-map)) |
| `deploy/` | `quickstart/` for any cluster, `compose/` for a laptop with a plain Envoy, and the project's own GKE setup: Terraform and Kubernetes manifests |
| `docs/` | [architecture](docs/architecture.md), [running beyond Envoy](docs/design/ext-proc-hosts.md), and the [dated record](docs/history/README.md) of earlier measurements and research |
| `tools/` | the [demo walkthrough](tools/demo/README.md), [drill scripts](tools/drills/README.md), a [reference-client check](tools/clients/typescript/pay.mjs), GKE pause/resume, and the Google Cloud [spike](tools/spikes/gcp-callout/) |
| `legacy/llm-gateway/` | where this started: an app-level pay-per-prompt gateway and the [audit findings](legacy/llm-gateway/REPORT.md) that moved enforcement into the data plane |

## Development

```bash
make build         # bin/: the three binaries and the buyer
make test          # go test -race ./...
make test-envtest  # the controller against a real kube-apiserver
make lint          # golangci-lint
make generate      # the CRD from api/v1alpha1
```

## Related work

AWS documents x402 on CloudFront + Lambda@Edge, Cloudflare has announced a Monetization
Gateway, and [traefik-x402](https://github.com/lukaszraczylo/traefik-x402) is the
closest open-source neighbour (it settles before releasing the response).
[Anteroom](https://anteroom.dev) gates a single app behind proof-of-work, with an
experimental x402 pay door. This project's point on that map: inside the cluster's own
Envoy, the response held until its payment has settled, replay and overdraft state
shared by every replica, and routes priced or ruled by a `PaymentPolicy`. The comparison is in [ROADMAP.md](ROADMAP.md#prior-art-stated-up-front).

## License

[Apache License 2.0](LICENSE). Versions published before this change were under the MIT
License and remain available under it. The policy evaluator and its conformance vectors
are ported from MIT-licensed code; the attribution is in [NOTICE](NOTICE).
