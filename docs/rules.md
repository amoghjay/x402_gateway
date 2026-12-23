# Rules on a PaymentPolicy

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
by every replica. [`deploy/k8s/demo-rules/`](../deploy/k8s/demo-rules/README.md) has this
policy and [`tools/drills/rules.sh`](../tools/drills/rules.sh) checks each path against a
gateway.

The controller compiles the rules into a policy document the filter evaluates; without
Kubernetes, `x402-controller compile` writes the same files for a filter started with
`-prices-dir`. The
evaluator is a Go port of an MIT-licensed reference ([NOTICE](../NOTICE)) and passes that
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

## Shown

The policy above, on GKE on Base Sepolia on 2026-12-23: `tools/drills/rules.sh all`
passed 8 of 8 checks, the five rules plus a payment on the charged path and its replay.
Bot-signature rules were last run live on an earlier build (2026-11-23).
