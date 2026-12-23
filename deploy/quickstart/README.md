# Install on a cluster

Any Kubernetes cluster with [Envoy Gateway](https://gateway.envoyproxy.io). Three
applies and a policy; about five minutes. Checked on a fresh minikube cluster
(Kubernetes 1.37, Envoy Gateway v1.9.2) on 2026-12-23, with the published v0.9.1 images
and the commands below as written.

```bash
# 1. Envoy Gateway: its CRDs, the Gateway API CRDs, and the controller
helm install eg oci://docker.io/envoyproxy/gateway-helm --version v1.9.2 \
  -n envoy-gateway-system --create-namespace
kubectl wait --timeout=5m -n envoy-gateway-system deployment/envoy-gateway --for=condition=Available

# 2. The gate: the PaymentPolicy CRD, Redis, the filter, the controller, the settler
kubectl apply -f https://github.com/amoghjay/x402_gateway/releases/latest/download/install.yaml

# 3. A gateway, a demo API behind it, and two routes
kubectl apply -f https://raw.githubusercontent.com/amoghjay/x402_gateway/main/deploy/quickstart/quickstart.yaml
```

Price the route. Set `payTo` to a wallet you control:

```bash
curl -s https://raw.githubusercontent.com/amoghjay/x402_gateway/main/deploy/quickstart/policy.yaml |
  sed 's/0x0000000000000000000000000000000000000000/0xYOUR_WALLET/' | kubectl apply -f -
kubectl get paymentpolicy -n demo        # ACCEPTED True
```

Reach the gateway. With a cloud load balancer, use the Gateway's address
(`kubectl get gateway -n gateway`). On kind or minikube, forward a port:

```bash
kubectl -n envoy-gateway-system port-forward \
  "$(kubectl -n envoy-gateway-system get svc -l gateway.envoyproxy.io/owning-gateway-name=x402 -o name)" 8088:80 &

curl -i localhost:8088/get                # 402: 0.001 USDC on Base Sepolia
curl -i localhost:8088/anything/free      # 200: this route has no policy
```

Pay it, with the repo's test buyer (Go 1.27) or any x402 v2 client:

```bash
git clone https://github.com/amoghjay/x402_gateway && cd x402_gateway
go run ./cmd/x402-buyer keygen            # a key in ~/.x402, prints its address
# send that address test USDC on Base Sepolia from https://faucet.circle.com
go run ./cmd/x402-buyer pay -max 0.001 http://localhost:8088/get    # 200, and the transaction
```

`kubectl delete paymentpolicy -n demo httpbin` and the route is free again.

## What the install manifest is

`install.yaml` is the CRD and [`deploy/k8s/x402-system/`](../k8s/x402-system/) rendered by
[`tools/release/install-manifest.sh`](../../tools/release/install-manifest.sh): the same
manifests the project's own cluster runs, with the images from `ghcr.io` (linux/amd64 and
linux/arm64) and the node-pool selectors and storage class of that cluster removed. Redis
takes a 10Gi volume from the cluster's default storage class.

To put your own route behind a price, label its namespace
`x402.dev/gateway-routes=allowed`, attach an `HTTPRoute` to the `x402` Gateway, and apply
a `PaymentPolicy` that names it. Rules instead of one price are in
[`deploy/k8s/demo-rules/`](../k8s/demo-rules/README.md).

Testnet only: the one network is Base Sepolia.
