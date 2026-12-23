# Contributing

Issues and pull requests are welcome. This is a small project with one maintainer, so a
short issue before a large change saves both of us time.

## Before you open a pull request

```bash
make build         # bin/: the three binaries and the buyer
make test          # go test -race ./...
make test-envtest  # the controller against a real kube-apiserver
make lint          # golangci-lint
make generate      # after changing api/v1alpha1: regenerates the CRD
```

CI runs the same checks, plus the Docker Compose smoke tests in
[`deploy/compose/`](deploy/compose/README.md).

## What a change needs

- **A test that fails without it.** For anything on the payment path, say in the pull
  request what happens to a request that is mid-flight when the change's failure case
  hits: who is charged, and who is served.
- **Numbers that are measured.** A figure in the README or docs carries its date, build
  and network, or is labelled an estimate.
- **Scope.** The [roadmap](ROADMAP.md) has one finish line. A new idea goes under
  *After v1.0* with the trigger that would start it.

## Running it

The laptop setup is in the [README](README.md#try-it-on-your-laptop); the cluster setup
is in [`deploy/k8s/`](deploy/k8s/README.md). Drill scripts that try to get a response
without paying are in [`tools/drills/`](tools/drills/README.md).
