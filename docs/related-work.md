# Related work

The two flaws that moved enforcement into the gateway, replay across replicas and
concurrent overdraft ([REPORT §10.4 and §10.5](../legacy/llm-gateway/REPORT.md)), correspond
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
  response held until settled (one request, 2026-12-03, on an earlier build; see
  [ext_proc hosts](design/ext-proc-hosts.md)).
- **The response is held until the payment has settled,** with replay and overdraft
  state shared by every replica. Drilled on the current build on 2026-12-23 ([results](results.md)).
- **A policy, not only a price.** Rules, limits, quotas and bot-signature checks are
  fields on a `PaymentPolicy`.
- **Chain, token and facilitator are a profile.** One profile today, Base Sepolia.

[Anteroom](https://anteroom.dev) is a different shape again: it gates a single app behind
proof-of-work, with an experimental x402 pay door.
