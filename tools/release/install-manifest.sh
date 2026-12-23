#!/usr/bin/env bash
# Prints one install manifest for a release: the PaymentPolicy CRD and everything in
# deploy/k8s/x402-system/, with the three images pointed at REGISTRY and TAG and the parts
# that only fit the project's own GKE cluster removed (the node-pool selectors and the
# Compute Engine storage class; Redis then uses the cluster's default class).
#
#   tools/release/install-manifest.sh ghcr.io/amoghjay/x402-gateway v0.9.1 > install.yaml
#
# The release workflow attaches the result to the GitHub release.
set -euo pipefail

registry=${1:?registry, e.g. ghcr.io/amoghjay/x402-gateway}
tag=${2:?tag, e.g. v0.9.1}
root=$(cd "$(dirname "$0")/../.." && pwd)

echo "# x402 Gateway $tag: the PaymentPolicy CRD, Redis, the filter, the controller, the settler."
echo "# Needs Envoy Gateway on the cluster first. See deploy/quickstart/README.md."
for f in "$root"/deploy/k8s/crd/*.yaml "$root"/deploy/k8s/x402-system/*.yaml; do
  echo "---"
  awk '
    held != "" {
      if ($0 ~ /^[[:space:]]*pool: system[[:space:]]*$/) { held = ""; next }
      print held; held = ""
    }
    /^[[:space:]]*nodeSelector:[[:space:]]*$/ { held = $0; next }
    /^[[:space:]]*storageClassName: standard-rwo/ { next }
    { print }
    END { if (held != "") print held }
  ' "$f" |
    sed -E "s#image: [^[:space:]]+/(x402-(filter|controller|settler)):[^[:space:]]+#image: $registry/\1:$tag#"
done
