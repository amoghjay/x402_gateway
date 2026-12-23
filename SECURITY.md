# Security

This project decides whether a request has been paid for, so a flaw can cost a seller
money or charge a buyer for nothing. Reports are welcome.

**Report privately.** Use GitHub's
[private vulnerability reporting](https://github.com/amoghjay/x402_gateway/security/advisories/new)
for this repository. Please do not open a public issue for something exploitable.

**What counts.** Anything that gets a response released unpaid, charges a payer without
a response or a refund record, replays a payment, overdraws a balance across replicas,
bypasses a policy rule, or leaks a payment header or key.

**What to expect.** One maintainer, best effort: an acknowledgement within a week. The
project is testnet only today and makes no claim of production readiness; the known
limits are listed in the [README](README.md) and the [roadmap](ROADMAP.md).

The cluster holds no private keys: buyers sign, and a facilitator submits the transfer.
