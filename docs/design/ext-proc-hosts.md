# ext_proc hosts: running the filter beyond Envoy

Status: research, with a first run on Google Cloud. Route identity (the change below) is
built. A spike on 2026-12-03 put a logging server and then this filter behind a Google
Cloud load balancer on GKE Gateway: the filter returned its 402, held a paid response
until the payment settled, and released it ([results](#spike-results-step-1-2026-12-03)).
That is one paid request on a scratch cluster, not a drill set; v1.0 claim 8, "It runs
beyond Envoy" ([ROADMAP](../../ROADMAP.md)), still needs its Phase 3 work. Vendor
documentation was read on 2026-12-02. Anything marked **unconfirmed** was not found in the
documentation and has not been tested.

## Summary

The filter is an Envoy external processing (ext_proc) service: a gRPC server implementing
`envoy.service.ext_proc.v3.ExternalProcessor`. Envoy is the host it runs behind today, but
the protocol is not Envoy's alone. Google Cloud's Application Load Balancers call ext_proc
services through Service Extensions, GKE Gateway exposes the same callouts as Kubernetes
resources, and agentgateway, a proxy not built on Envoy, implements the protocol too.

The filter needs little from a host: the two header phases, an immediate response in
both, a response held while a payment settles, and failing closed. The one Envoy-only
dependency is how it finds a route's prices, from Envoy's `xds.route_name`. Replacing that
with a host-neutral route key is most of the work; the rest is configuration per host and
one live test on Google Cloud of whether the 402 can be returned at the response phase.

## What the filter needs from a host

Read from the code on 2026-12-02.

| Need | Today, on Envoy | Why |
|---|---|---|
| Request-headers and response-headers phases | `processing_mode`: headers sent, `request_body_mode: NONE`, `response_body_mode: NONE` ([envoy.yaml](../../deploy/compose/envoy.yaml)) | The filter never reads a body |
| An immediate response at request headers | A 402 with the payment options, or a policy's deny | The paywall |
| An immediate response at response headers | The withheld 402 when a `Sync` settlement fails | Money safety: an unpaid response is never released |
| A response held while the filter waits | `message_timeout: 10s` on `Sync` routes | The facilitator settles while the host holds the response |
| Failing closed | `failure_mode_allow: false` | A filter outage must not serve paid routes free |
| A route identifier | The `xds.route_name` attribute. Without it the filter answers 500 `no_route_attribute` ([server.go](../../internal/extproc/server.go)) | Picks the price table, or the Platform project |
| The client address, on Platform routes | The `source.address` attribute, `ip:port` ([platform.go](../../internal/extproc/platform.go)) | A policy's `client_ip: remote_addr` |
| No `mode_override` | Not used | — |

Configuration is host-specific as well: on Kubernetes the controller writes an Envoy
Gateway `EnvoyExtensionPolicy`, and the Compose setup ships a plain `envoy.yaml`.

## Who can call an ext_proc service

| Host | Calls ext_proc? | Status | Fit for this filter |
|---|---|---|---|
| **Google Cloud Application Load Balancers** (Service Extensions callouts) | Yes, the Envoy ext_proc API | Callouts GA 2024-04-02 for most Application Load Balancers (not Classic) | The new reach: the seller runs no proxy, the load balancer calls the filter |
| **GKE Gateway** (`GCPTrafficExtension`, `GCPRoutingExtension`) | Yes, the same callouts | GA 2026-04-09 in the release notes; the GKE how-to page is still labelled Preview. GKE 1.33 or later | The same mechanism, configured from Kubernetes |
| **agentgateway** | Yes | Version introduced not stated | The one non-Envoy proxy found that speaks it |
| Envoy Gateway | Yes, `EnvoyExtensionPolicy` | `v1alpha1` API; docs install v1.10.0 | Today's host |
| kgateway | Yes, `GatewayExtension` (`type: ExtProc`) and `TrafficPolicy`; HTTPRoute only, not Gateway | Not stated | Envoy underneath; a configuration example |
| Solo Gloo Gateway, Gloo Edge | Yes | Not stated | Envoy underneath |
| Consul | Yes, `builtin/ext-proc` extension | Not stated | Envoy underneath |
| Istio | Only through an `EnvoyFilter` (`HTTP_FILTER`, `INSERT_BEFORE`); no native API found | — | Possible, without a stable API |
| Cilium | **Unconfirmed**: its Envoy build includes the ext_proc filter; no documentation shows wiring it through `CiliumEnvoyConfig` | — | — |
| Contour, Emissary-ingress | No native support found | — | — |
| Traefik | Not natively; a community middleware plugin exists (DataDog `traefik-external-processing`) | Maintenance unknown | — |
| nginx, HAProxy, Kong, Caddy, Pingora, AWS, Azure, Cloudflare | No evidence found (not searched in depth) | — | Each has its own extension mechanism; out of scope ([ROADMAP, Not planned](../../ROADMAP.md#not-planned)) |

## Google Cloud Application Load Balancers (Service Extensions)

Sources: [callouts overview](https://docs.cloud.google.com/service-extensions/docs/callouts-overview),
[ExtensionChain reference](https://docs.cloud.google.com/service-extensions/docs/reference/rest/v1/ExtensionChain),
[attributes](https://docs.cloud.google.com/service-extensions/docs/attributes),
[quotas](https://docs.cloud.google.com/service-extensions/docs/quotas),
[release notes](https://docs.cloud.google.com/service-extensions/docs/release-notes).

- **Protocol.** The callout server implements Envoy's ext_proc API; Google's sample server
  does. No page lists differences from upstream Envoy.
- **Phases.** `supportedEvents`: request and response headers, bodies and trailers.
  Trailers only in `FULL_DUPLEX_STREAMED` body mode.
- **Immediate response.** `immediate_response` is in the `ProcessingResponse` oneof. Which
  phases accept it, and whether a 402 with a body reaches the client, is **unconfirmed**.
  At response headers this is the question that decides whether `Sync` can run here.
- **`mode_override`.** Honoured in `STREAMED` mode only, not in `FULL_DUPLEX_STREAMED`; route
  extensions can't override. The filter doesn't use it.
- **Attributes.** Sent only when listed in `forwardAttributes`, at most 16. Request:
  `request.method`, `request.host`, `request.path`, `request.query`, `request.scheme`,
  `request.backend_service_name`. Connection: `source.ip`, `source.port`, `destination.ip`,
  `connection.sni`, client-certificate fields. **No `xds.route_name` and no
  `source.address`.** The namespace the attributes arrive under is **unconfirmed**.
- **Metadata.** Fixed per extension, under 1 KiB, sent in `metadata_context` under
  `com.google.lb_traffic_extension.<name>`. A route key can travel here.
- **Timeout.** Per message. The REST reference allows 10 to 10,000 ms; the console form in
  the traffic-extension guide says 10 to 1,000 ms. The two disagree: test a 5 s and a 10 s
  hold before relying on either.
- **Failure.** `failOpen` defaults to false. Before response headers are sent, the client
  gets a 500 (customisable on the load balancer); after, the stream is reset.
- **Limits.** Response messages over 128 kB close the stream (a 402 body is far smaller).
  Some header mutations are refused (`:method`, `:authority`, `:scheme`, hop-by-hop,
  `X-Forwarded-*`). Route rules are not re-evaluated after a traffic extension. A chain
  holds at most 3 traffic extensions, at most 5 chains per attachment point.
- **Transport.** The callout backend must use TLS and HTTP/2, with port name `grpc` and an
  HTTP health check.
- **Media CDN and Apigee.** Media CDN's edge extensions are Wasm plugins, not ext_proc
  callouts. Apigee is not mentioned. Both **unconfirmed**.

## GKE Gateway

Source: [Configure GKE Service Extensions](https://docs.cloud.google.com/kubernetes-engine/docs/how-to/configure-gke-service-extensions).

- `GCPTrafficExtension` works on the regional external, regional internal, global external
  managed and multi-cluster / cross-regional internal Gateway classes. Global-external
  support for `GCPRoutingExtension` is **unconfirmed** (the English page and its
  translations disagree).
- Request body: `FullDuplexStreamed` only. Response body: `Streamed` (default) or
  `FullDuplexStreamed`. The filter needs neither.
- Per-message timeout 10 to 10,000 ms, **default 1 s**. A `Sync` route needs it raised.
- The Gateway, the extension and the backend Service share a namespace. The Service needs
  `appProtocol: HTTP2`, and the backend can't use IAP, Cloud Armor or Cloud CDN.
- `failOpen` and `forwardAttributes` for `GCPTrafficExtension` are not described on that
  page: **unconfirmed**.

## agentgateway

Sources: [Kubernetes docs](https://agentgateway.dev/docs/kubernetes/latest/traffic-management/extproc/),
[standalone docs](https://agentgateway.dev/docs/standalone/latest/configuration/traffic-management/extproc/).

- Configured with `AgentgatewayPolicy` `traffic.extProc`. Headers, body and trailers;
  bodies default to full-duplex streaming.
- The server may end the request or response at any point: an immediate response.
- Fails closed by default. Default timeout 10 s, adjustable.
- `mode_override` is opt-in (`allowModeOverride`, default false). Older 1.2.x standalone
  docs say `mode_override` and dynamic metadata are ignored.
- Which attributes it sends is not documented: **unconfirmed**. Without one, the route
  key would come from the `Host` header.
- [Issue #3376](https://github.com/agentgateway/agentgateway/issues/3376) proposes passive
  observability of x402 and MPP payments, not enforcement; a maintainer called it in scope
  in principle.

## What changes in the filter

**Route identity** (Phase 2, built 2026-12-02). The filter flag `-route-from` picks
where the route key comes from:

- `xds`, the default: Envoy's `xds.route_name`, as before.
- `metadata`: a string field `route` in the request's `metadata_context`, in whichever
  namespace carries it. On Google Cloud it is set per extension; on Envoy, route metadata
  can be forwarded. Namespaces that carry it must agree, or the request is refused.
- `host`: the `:authority` header, lower-cased, with the port and a trailing dot dropped.
  A seller with one base URL per product maps a host naturally to a price table entry.

The source is chosen explicitly, never by fallback: a fallback would quietly move a
misconfigured Envoy onto the `Host` header. A missing key still fails closed with
`no_route_attribute`. The client address is read from `source.address` or `source.ip`,
whichever the host sends, and attributes from whichever namespace carries them.

`metadata` and `host` work with a price directory (`-prices-dir`), not with the
controller's table, which is keyed by HTTPRoute. `host` also refuses to start unless
unlisted routes are refused, and counts refused hosts under one metric label: the client
picks the host, so an unlisted one must neither be served free nor add a metric series.

Run on plain Envoy with Docker Compose on 2026-12-02
([`compose.host.yaml`](../../deploy/compose/compose.host.yaml),
[`smoke.host.sh`](../../deploy/compose/smoke.host.sh), 6 of 6): the priced host answers
402 however it is spelled, and an unlisted host is refused with a 503. One thing that run
showed: Envoy asks the filter about a request before it looks for a route, so a host with
no virtual host is answered by the filter's 503, not by Envoy's 404.

**Keying on `Host` is safe only when the proxy routes by host too.** The client sets
`Host`. With Envoy virtual hosts or Google URL maps, a request naming another host never
reaches this backend. If the proxy routed by path alone, a buyer could name a cheaper or
unpriced host and still reach the paid backend. Refusing unpriced routes stops the second
case, not the first. `metadata` carries no such risk, since the proxy sets it per route.

**Per host**: an example configuration, TLS on the hop to the filter (already a Phase 3
item for Envoy), and a paid request that anyone can rerun.

## The Google Cloud spike: questions

Time-boxed, on GKE Gateway with a `GCPTrafficExtension`, one route to a test backend.
First a throwaway ext_proc server that logs what arrives and answers 402 on demand in
either phase, then this filter with a `metadata` route key.

1. Does an immediate 402 with a body reach the client at request headers?
2. At response headers, the `Sync` withhold? If not, `Sync` cannot run on Google Cloud:
   stop, write it up, and claim 8 moves to *After v1.0*.
3. Do 5 s and 10 s holds at response headers work?
4. Which attributes and metadata arrive, under which namespace, in what format?
5. What the callout hop adds at p50 and p99, on an unpaid and a paid request.

The answers will be added to this page, dated.

## Spike results, step 1 (2026-12-03)

Run on a scratch GKE cluster (1.36.4, `us-central1-a`) with GKE's Gateway API on: a
Gateway of class `gke-l7-regional-external-managed`, one HTTPRoute to httpbin, and a
`GCPTrafficExtension` (`RequestHeaders`, `ResponseHeaders`, timeout 10 s, `failOpen:
false`) calling a throwaway logging ext_proc server
([`tools/spikes/gcp-callout`](../../tools/spikes/gcp-callout/)). This is the logging
server, not the filter: no payment was made. Requests were sent from a laptop with curl.

| # | Question | Answer |
|---|---|---|
| 1 | A 402 with a body at request headers | **Yes.** 6 of 6: status 402, the headers the server set and its JSON body reached the client; the backend was not called |
| 2 | A 402 at response headers, in place of the backend's response | **Yes.** 6 of 6, and 3 of 3 after a 9 s hold. `Sync` can run here |
| 3 | Holding a response | 5 s and 9 s holds were released intact (3 of 3 each). A 12 s hold was cut at 10 s with a 504. The 10 s `timeout` is real, and is the most the resource accepts |
| 4 | What arrives | See below |
| 5 | What the hop adds | **Not measured.** 30 plain requests through the extension took 0.10 to 0.23 s end to end from a laptop (one at 0.51 s), with no run without the extension to compare. Left for step 2 |

**What arrives (question 4).**

- Headers as `raw_value`: `:authority`, `:path`, `:method`, `:scheme`, the client's
  headers, and `x-forwarded-for` (`<client>,<load balancer address>`),
  `x-forwarded-proto`, `via: 1.1 google`.
- **Metadata**, in `metadata_context.filter_metadata`, under one namespace per extension:
  `com.google.lb_traffic_extension.<the lbTrafficExtension's full resource name>.<chain
  name>.<extension name>`, holding the extension's `metadata` map as written
  (`route: spike-route`). The filter's `-route-from=metadata` reads a `route` field from
  any namespace, so it needs no change for this.
- **No attributes.** `GCPTrafficExtension` has no field to ask for any (its schema, read
  from the cluster, has `metadata`, `failOpen`, `forwardHeaders`, `timeout`,
  `supportedEvents`, body modes and `observabilityMode`; no `forwardAttributes`). Through
  GKE Gateway there is no `source.ip`: a Platform policy's per-client rules would take
  the address from `x-forwarded-for`.
- A header the server set on the request reached the backend, and one set on the response
  reached the client.

**Also learned.**

- **TLS.** The load balancer connected to a certificate the server made for itself at
  startup. It did not validate it.
- **Health check.** With `appProtocol: HTTP2` the load balancer probes `GET /` over
  HTTP/2 and TLS on the serving port (`GoogleHC/1.0`). The filter answers gRPC health
  only. A `HealthCheckPolicy` on the callout's Service (`type: HTTP`, a fixed port, a
  path) moved the probes to a plain HTTP port: about 45 s after it was applied they
  arrived there as HTTP/1.1, the backend stayed healthy, and callouts kept working. So
  the filter can answer the health check on its metrics port, with its gRPC port
  unchanged.
- **Rollout.** The extension was created about 3.5 minutes after the manifests were
  applied and began to be called about 2.5 minutes after that. Until then requests passed
  through uncalled. In the first seconds after it began, 3 of 8 requests got a 500 from
  the load balancer without the server being called; the next 48 requests all behaved
  as intended. So a newly attached extension serves unfiltered, then briefly fails closed,
  before it settles: attach it before a route takes paid traffic.
- **Failure.** A callout that outlasts the timeout is a 504 to the client, after the
  backend has already answered. For the filter that is the "charged, not served" case its
  held-payment record exists for.

## Spike results, step 2 (2026-12-03)

The same cluster and Gateway, with the extension now calling this filter
([`filter.yaml`](../../tools/spikes/gcp-callout/filter.yaml)): built from the branch of
#130 (TLS flags; it includes route identity), run with `-route-from=metadata`,
`-tls-cert`/`-tls-key` on a self-signed certificate, `-prices-dir` with one route priced at
0.001 SBC on Radius testnet (`Sync`; that network was retired in December 2026, and
this run has not been repeated on Base Sepolia), Redis and the settler beside it. The load balancer's
health check went to the filter's `/healthz` through a `HealthCheckPolicy`.

- **Unpaid request: 402** from the filter, 180 of 180, with the route read from the
  extension's metadata (`route: spike-route` in the filter's log).
- **One paid request: 200**, with the project's own buyer (`x402-buyer pay`). The filter
  logged the payment accepted on the request (539 ms, which includes the facilitator's
  `/verify`), then `settled; released` on the response (683 ms held), and the client got
  httpbin's answer with the settlement receipt. Radius testnet tx
  [`0x292174ee…cdd7`](https://testnet.radiustech.xyz/tx/0x292174ee5d10a3368d49e801e5089cebb46c76655c88a594513f671b9ad6cdd7);
  the buyer's balance fell by exactly 0.001 SBC. httpbin received `X-X402-Payer` and
  `X-X402-Payment-Id`.
- **What the hop adds (question 5).** Time to first byte from a laptop, one connection
  per run, 177 requests per path after dropping each run's first:

  | Path | What it passes through | p50 | p90 | p99 |
  |---|---|---|---|---|
  | `/base/x` | load balancer → httpbin, no extension | 53.9 ms | 196.8 ms | 379.4 ms |
  | `/hop/x` | the same, plus the logging callout on request and response headers | 58.8 ms | 205.3 ms | 277.1 ms |
  | `/get` | load balancer → filter → 402 (no backend) | 55.3 ms | 210.3 ms | 400.3 ms |

  The two callout messages add about **5 ms at the median**. The tail is not resolved:
  the laptop's network varies by more than the hop costs (the path with the callout has
  the lower p99). A p99 needs a client inside Google Cloud.

**Not shown by this spike.** HTTPS at the load balancer's front (it listened on plain
HTTP); a certificate the load balancer validates; more than one paid request, failure
drills or load; more than one filter replica; a rules policy route; a
global-external Gateway class.

**Limits found for Google Cloud through GKE Gateway.**

- The route key is per extension, not per route: one `metadata` map on each extension,
  with at most 5 chains on a resource, each chosen by a CEL match on the request. It suits
  one Platform project per host, or a few fixed prices, better than many priced routes.
- No client address attribute, so per-client rules need `x-forwarded-for`.
- A new or changed extension takes minutes to apply, and passes traffic unfiltered until
  it does.
- The hold is capped at 10 s, the same as the filter's Envoy `messageTimeout`.

**Go / no-go for claim 8: go.** The load balancer can return the filter's 402 on the
request and in place of a response, hold a response while a payment settles, and carry
the route to the filter; and the filter ran behind it unchanged apart from the TLS and
route flags. What Phase 3 adds is in the ROADMAP: an example configuration, a rerunnable
paid request, and TLS done properly.
