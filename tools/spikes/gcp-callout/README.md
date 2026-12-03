# gcp-callout: a throwaway ext_proc server for the Google Cloud spike

Not part of the gate and not shipped. It is the logging server used for step 1 of the
Google Cloud load balancer spike: it logs every message the load balancer sends, and
answers a 402 or holds a response when the request's path asks (the list is at the top
of [`main.go`](main.go)). Results:
[docs/design/ext-proc-hosts.md](../../../docs/design/ext-proc-hosts.md#spike-results-step-1-2026-12-03).

It is a Go module of its own, so it never builds into, or is linted with, the gate.

Run it on a scratch cluster that has GKE's Gateway API on and a proxy-only subnet in its
region (see [`k8s.yaml`](k8s.yaml)); never on a cluster where another controller owns the
Gateway API CRDs.

```bash
kubectl create namespace spike
kubectl -n spike create configmap gcp-callout-src --from-file=main.go --from-file=go.mod --from-file=go.sum
kubectl apply -f k8s.yaml
kubectl -n spike get gateway spike        # wait for an address and PROGRAMMED=True
curl -i http://<address>/spike/deny-response
kubectl -n spike logs deploy/gcp-callout  # what the load balancer sent
```

A newly created extension is not called for the first few minutes.

## Step 2: the filter itself

[`filter.yaml`](filter.yaml) puts the x402 filter behind the same load balancer, with
Redis and the settler, built from source in the pod. Its header says how to make the TLS
secret first. Then an unpaid request gets the filter's 402, and
`x402-buyer pay -network testnet http://<address>/get` pays it. Paths under `/hop/` and
`/base/` skip the filter, for timing the callout hop.

Delete the cluster when done; it bills for as long as it exists.
