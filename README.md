# x402 Gateway

**Charge for any HTTP route at the gateway layer, with no change to the application.**

A filter and a Kubernetes CRD put a route behind
[x402](https://github.com/x402-foundation/x402) per-request payments in USDC. The gateway
asks for the payment, checks it and settles it; the service behind it is not changed,
rebuilt or restarted. The filter speaks the external-processing protocol (`ext_proc`),
so the same binary runs behind more than one gateway or load balancer.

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

*[`tools/demo/walkthrough.sh`](tools/demo/walkthrough.sh) against a live cluster on Base
Sepolia, recorded unedited on 2026-12-23.*

This repository is a working demonstration of that idea, on a test network. The
one-page version is at [x402.amoghjay.dev](https://x402.amoghjay.dev).

## The idea

- **Payment belongs where the traffic already passes.** Every request to a service
  already goes through a gateway. Putting the payment there means one enforcement point
  for every service, in any language, instead of payment code in each one.
- **A filter and a CRD are the whole interface.** The team that owns a route applies a
  `PaymentPolicy` naming it, a price and a wallet. `kubectl apply` and the route answers
  `402 Payment Required`; `kubectl delete` and it is free again. The service learns who
  paid from one request header.
- **Not tied to one gateway.** The filter is a gRPC service that a proxy calls with a
  request's headers and again with the response's. Envoy Gateway is the first host, not
  the only one.

| Where the same filter has run | What was shown |
|---|---|
| Envoy Gateway on Kubernetes (GKE) | the full drill set below, 2026-12-23 |
| Any cluster with Envoy Gateway, from one install manifest | a paid request on a fresh minikube cluster, 2026-12-23 |
| Plain Envoy with Docker Compose, no Kubernetes | a paid request, 2026-12-23; smoke-tested in CI on every change |
| A Google Cloud Application Load Balancer, through GKE Gateway | one paid request with the response held until it settled, 2026-12-03, on an earlier build |

Other proxies that call `ext_proc` services, such as kgateway and agentgateway, are
untested. What the filter needs from a host, and who provides it, is in
[docs/design/ext-proc-hosts.md](docs/design/ext-proc-hosts.md).

## How it works

```
request    no payment  → 402 with the price            (the service never sees it)
           payment     → check the signature and the payer's balance,
                         reserve it in Redis, ask the facilitator to verify
response   2xx or 3xx  → hold it, settle the payment on chain, then
                           settled → release, with the transaction
                           refused → 402 in its place   (nobody is charged)
                           unclear → ask the chain; still unclear → 503
           otherwise   → drop the reservation           (nobody is charged)
```

The gateway holds each paid response until its payment has settled, so nothing is
served unpaid. Replay and balance state live in Redis and are shared by every filter
replica: one payment cannot be spent against two replicas, and concurrent requests
cannot overdraw one balance. The cluster holds no private keys; buyers sign, and a
facilitator submits the transfer.

A `PaymentPolicy` can also carry ordered rules instead of one price: allow, deny, rate
limits, free quotas, a charge per path, and verified bot signatures
([docs/rules.md](docs/rules.md)). The components, the flows and the reasoning are in
[docs/architecture.md](docs/architecture.md).

## What has been shown

On GKE with Envoy Gateway and two filter replicas, on Base Sepolia, 2026-12-23
(build [v0.9.0](https://github.com/amoghjay/x402_gateway/releases/tag/v0.9.0)):

| Check | Result |
|---|---|
| one signed payment sent 12 times at once | served once; one price spent |
| 20 paid requests in a row | 20 settled and served; exactly 0.020 USDC spent |
| Redis killed, then a filter pod deleted, under paid traffic | every charge matched by a response; callers who got an error were not charged |
| what the gateway added to a paid request (n=21) | 138 ms before the service at the median; the response held 575 ms at the median while the payment settled |

No request was served unpaid and none was charged without a response. A standard
client, the reference TypeScript `@x402/fetch`, paid the gate unmodified. The full
results, and what this build has not shown, are in [docs/results.md](docs/results.md).

**Limits.** Testnet only: one network, Base Sepolia, through the x402 Foundation's
public test facilitator. A few fault drills and the load test have not been rerun on the
current build. What is done and what is left is in [ROADMAP.md](ROADMAP.md).

## Try it

**On a laptop, no cluster.** Docker with Compose, and Go 1.27 for the test buyer.

```bash
cd deploy/compose && cp .env.example .env     # set PAY_TO to a wallet you control
docker compose up --build
curl -i localhost:8080/anything/paid          # 402: 0.001 USDC on Base Sepolia

cd ../.. && go run ./cmd/x402-buyer keygen    # a key in ~/.x402, prints its address
# send that address test USDC on Base Sepolia from https://faucet.circle.com
go run ./cmd/x402-buyer pay -max 0.001 'http://localhost:8080/anything/paid'   # 200
```

Pointing it at your own API is two lines in `.env`; see
[`deploy/compose/`](deploy/compose/README.md). The 402 is plain x402 v2 (`exact`,
EIP-3009); [`tools/clients/typescript/`](tools/clients/typescript/pay.mjs) pays it with
the reference TypeScript client.

**On a cluster.** A Helm install of Envoy Gateway, one `install.yaml` from the latest
release, and a policy: [`deploy/quickstart/`](deploy/quickstart/README.md). Images are
published for linux/amd64 and linux/arm64.

## Repository

| Path | What |
|---|---|
| `api/v1alpha1/` | the `PaymentPolicy` type; the CRD is generated into `deploy/k8s/crd/` |
| `cmd/` | `x402-filter`, `x402-controller`, `x402-settler`, and `x402-buyer`, a test client |
| `internal/` | the ext_proc server, the local verifier, the Redis reserve, the controller ([map](docs/architecture.md#repository-map)) |
| `deploy/` | `quickstart/` for any cluster, `compose/` for a laptop, and the project's own GKE setup (`k8s/`, `terraform/`) |
| `docs/` | [architecture](docs/architecture.md), [rules](docs/rules.md), [results](docs/results.md), [other hosts](docs/design/ext-proc-hosts.md), [related work](docs/related-work.md), and the [dated record](docs/history/README.md) of earlier builds |
| `tools/` | the [demo walkthrough](tools/demo/README.md), [drill scripts](tools/drills/README.md) that try to get a response without paying, and the Google Cloud [spike](tools/spikes/gcp-callout/) |
| `legacy/llm-gateway/` | where this started: an app-level gateway, and the [audit findings](legacy/llm-gateway/REPORT.md) that moved enforcement into the gateway |

```bash
make build         # bin/: the three binaries and the buyer
make test          # go test -race ./...
make test-envtest  # the controller against a real kube-apiserver
make lint          # golangci-lint
```

## Related work

Enforcing x402 in infrastructure is not new: AWS documents it on CloudFront with
Lambda@Edge, Cloudflare has announced a Monetization Gateway, and
[traefik-x402](https://github.com/lukaszraczylo/traefik-x402) is the closest open-source
neighbour. What this project adds is the combination: inside the cluster's own gateway,
portable across `ext_proc` hosts, the response held until its payment has settled, and
replay and balance state shared by every replica. The comparison is in
[docs/related-work.md](docs/related-work.md).

## License

[Apache License 2.0](LICENSE). Versions published before the change of licence were
under the MIT License and remain available under it. The policy evaluator and its
conformance vectors are ported from MIT-licensed code; the attribution is in
[NOTICE](NOTICE).
