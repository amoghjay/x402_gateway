# Load test

Drives the gate from inside the cluster with `x402-load` (`cmd/x402-load`) and checks every
paid request against the chain afterwards. Method and results:
[docs/history/load-test.md](../../../docs/history/load-test.md) (first run, on a network since retired).

**It spends test USDC on Base Sepolia and loads the shared public test facilitator.** At the route's
price of 1 atomic unit, the default paid ramp (5, 10, 15, 20, 30 requests/s, 60 s each,
about 4,800 payments) costs about 0.0048 USDC, and a 5 min soak at 20/s another 0.006.
Every paid request is one `/verify` and one `/settle` at the facilitator, which pays each
settle's gas, so tell its operators before a run and agree the top step with them.

## Steps

1. Make and fund the buyer keys on your machine (10 keys, 0.01 USDC each, paid from
   `~/.x402/buyer-base-sepolia.key`; a key that already holds 0.01 is left alone):

   ```sh
   make build
   bin/x402-load fund -keys ~/.x402/load-keys -k 10 -each 0.01
   ```

2. Apply the route, the metrics Service and the namespace, then the keys as a Secret:

   ```sh
   kubectl apply -f deploy/k8s/load/00-namespace.yaml -f deploy/k8s/load/10-route.yaml -f deploy/k8s/load/20-filter-metrics.yaml
   kubectl -n x402-load create secret generic x402-load-keys --from-file="$HOME/.x402/load-keys/"
   kubectl -n demo get paymentpolicy httpbin-load   # Accepted before going on
   ```

3. Check the Job's `GATEWAY` (the Service name has a hash) and `PHASES`, then run it:

   ```sh
   kubectl -n envoy-gateway-system get svc -l gateway.envoyproxy.io/owning-gateway-name=x402
   kubectl apply -f deploy/k8s/load/30-job.yaml
   kubectl -n x402-load logs -f job/x402-load | tee load.jsonl
   ```

   The first minute or two is `git clone` and `go build`. Each ramp stops after a step with
   more than 1 % errors or a p99 above 5 s.

   To see whether the highest clean paid rate holds, run it once more as a soak: delete
   the Job, set `PHASES=soak` and `SOAK_RATE` to that step's rate, apply, and save the log
   as a second file.

4. Check the chain's view of every paid request. It waits until the last authorization has
   expired (60 s on this route), so nothing can still settle it:

   ```sh
   bin/x402-load check -in load.jsonl
   ```

   It exits non-zero and lists the requests if any was served unpaid or charged without
   being served.

5. Clean up. The Job keeps its log for a day; delete it before running again (a paying Job
   is never retried on its own):

   ```sh
   kubectl -n x402-load delete job x402-load
   kubectl delete -f deploy/k8s/load/   # route, Service, namespace and Secret
   ```

## Reading the output

Each request is one JSON line (`class`, `step`, `status`, `ms`, `reason`, and for paid ones
`payer`, `nonce`, `tx`). Each step ends with a `summary` line (counts, error %, p50/p90/p99,
achieved rate, dropped) and a `metrics` line: what the filter pods counted in that step,
`x402_filter_decisions_total` and `x402_balance_reads_total` as counts,
`x402_filter_phase_duration_seconds` and `x402_dependency_duration_seconds` as count and
mean per series. The dependency means split a paid request's time between Redis, the RPC
(`authorizationState`, `balanceOf`) and the facilitator (`verify`, `settle`).
`filter_cpu_cores` is the CPU all filter pods used together during the step, in cores.

```sh
grep '"summary"' load.jsonl | jq -c '{class, step, achieved_per_s, error_pct, p50_ms, p99_ms}'
```
