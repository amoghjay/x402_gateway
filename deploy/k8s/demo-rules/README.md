# deploy/k8s/demo-rules

A route decided by policy rules instead of one price. `rules.yaml` holds an `HTTPRoute`
that sends `/anything/rules` to the demo httpbin, and one `PaymentPolicy` whose
`spec.rules` decide each request by path. It needs the demo (`../demo/`) and nothing else:
no Secret and no outside service.

```bash
kubectl apply -f rules.yaml
kubectl -n demo get pp httpbin-rules \
  -o jsonpath='{range .status.ancestors[0].conditions[*]}{.type}={.status} {.reason}: {.message}{"\n"}{end}'
```

`Accepted=True` means the route is behind the filter. `Compiled=True` means the controller
compiled the rules and wrote the policy document to the price-table ConfigMap
(`policy-<the policy's UID>.json` in `x402-system/x402-prices`). If the rules cannot be
compiled, both are `False` with the reason, and the route answers 503 until the policy is
fixed.

## What each path answers

The first rule that matches a request decides it.

| Request | Rule | Answer |
|---|---|---|
| `GET /anything/rules/free` | `free`: allow | 200 |
| `/anything/rules/blocked` | `blocked`: deny | 403 `{"code":"not_for_sale"}` |
| `/anything/rules/limited` | `limited`: 5 a minute, all clients counted together | 200 five times, then 429 `{"code":"rate_limited"}` with `Retry-After` |
| `/anything/rules/metered` | `metered`: 3 a minute free per client address, then charge 0.001 USDC | 200 three times, then 402 |
| `/anything/rules/paid/:id` | `paid`: charge 0.001 USDC | 402 until paid, then 200 with `PAYMENT-RESPONSE` |
| anything else under `/anything/rules` | none (`unmatched: Allow`) | 200 |

Limits are counted in Redis, in fixed windows aligned to the clock, and shared by every
filter replica. Responses on `limited` and `metered` carry `RateLimit-Limit`,
`RateLimit-Remaining` and `RateLimit-Reset`. If Redis cannot be read, a rate limit answers
429 and a free quota charges.

A charge is offered on Base Sepolia in USDC, paid to the policy's `payTo`, and settled
through the network's facilitator before the response is released.

`tools/drills/rules.sh` checks every row of the table against a live gateway.
