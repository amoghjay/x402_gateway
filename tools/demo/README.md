# The walkthrough

[`walkthrough.sh`](walkthrough.sh) runs the project's story against a live gateway in
about a minute: a 402, a paid request settled on chain before it is served, a replay
refused, a route that is never priced, and (with `DEMO_KUBE=1`) the `PaymentPolicy`
deleted and re-applied. Its header lists the options. Each run spends 0.002 test USDC.

## The recording in the README

`docs/assets/demo.gif` is this script, recorded unedited with
[asciinema](https://asciinema.org) and rendered with
[agg](https://github.com/asciinema/agg):

```bash
make build
asciinema rec --window-size 100x36 \
  -c "env DEMO_KUBE=1 DEMO_PAUSE=3 tools/demo/walkthrough.sh" demo.cast
agg --theme github-dark --font-size 15 --last-frame-duration 4 demo.cast docs/assets/demo.gif
```

It needs `kubectl` access to the cluster for the last step, and a funded buyer key
(`bin/x402-buyer keygen`, then test USDC from https://faucet.circle.com). Against the
Docker Compose gate, leave `DEMO_KUBE` unset and name the priced route:

```bash
BASE=http://localhost:8080 URL=http://localhost:8080/anything/paid tools/demo/walkthrough.sh
```
