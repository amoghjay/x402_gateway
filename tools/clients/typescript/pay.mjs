// Pays one x402 URL on Base Sepolia with the reference TypeScript client (@x402/fetch),
// to show the gate takes a payment from a client this repo did not write.
//
//   npm install
//   node pay.mjs ~/.x402/buyer-base-sepolia.key http://localhost:8080/anything/paid
//
// The key file holds one hex private key, as `x402-buyer keygen` writes it. The client
// pays whatever the 402 asks for, so use a test wallet.
import { readFileSync } from "node:fs";
import { wrapFetchWithPaymentFromConfig, decodePaymentResponseHeader } from "@x402/fetch";
import { ExactEvmScheme } from "@x402/evm";
import { privateKeyToAccount } from "viem/accounts";

const [keyFile, url] = process.argv.slice(2);
if (!keyFile || !url) {
  console.error("usage: node pay.mjs KEYFILE URL");
  process.exit(2);
}
let key = readFileSync(keyFile, "utf8").trim();
if (!key.startsWith("0x")) key = "0x" + key;

const pay = wrapFetchWithPaymentFromConfig(fetch, {
  schemes: [{ network: "eip155:84532", client: new ExactEvmScheme(privateKeyToAccount(key)) }],
});
const res = await pay(url);
const receipt = res.headers.get("PAYMENT-RESPONSE");
console.log("status", res.status);
console.log("receipt", receipt ? JSON.stringify(decodePaymentResponseHeader(receipt)) : "none");
process.exit(res.ok ? 0 : 1);
