package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

// ControllerName is the Gateway API controller name written into every status entry,
// so tooling can tell which controller produced it.
const ControllerName = "x402.dev/payment-policy-controller"

// Condition reasons on the Accepted condition. The Gateway API ones are reused so a
// PaymentPolicy reads like any other policy; Conflicted is mirrored from the
// EnvoyExtensionPolicy the controller writes.
const (
	ReasonAccepted       = gatewayv1.PolicyReasonAccepted
	ReasonInvalid        = gatewayv1.PolicyReasonInvalid
	ReasonTargetNotFound = gatewayv1.PolicyReasonTargetNotFound
	ReasonConflicted     = gatewayv1.PolicyReasonConflicted
)

// The Compiled condition: whether a rules policy's rules were compiled into the policy
// document the filter enforces. Only policies with spec.rules carry it. Its message also
// says, for each signature agent the rules name, how many keys the controller holds.
const (
	ConditionCompiled = "Compiled"

	ReasonCompiled       = "Compiled" // the document for this generation is written
	ReasonCompileInvalid = "Invalid"  // the rules cannot be compiled; the route answers 503
)

// PaymentPolicySpec says what one HTTPRoute costs. It states intent only: the price and
// who is paid. Everything Envoy needs (timeouts, failOpen, the filter address) is the
// controller's, so an app team cannot weaken enforcement by editing its own policy.
//
// A policy has one of two forms. The simple form (network, price, payTo) charges every
// request on the route the same price. The rules form (network, payTo, rules) decides each
// request by method and path: allowed, denied, rate limited, free up to a quota, or charged
// the rule's own price. The first rule that matches decides.
//
// Validation here is the schema's (pattern, enum, bounds): it is checked by the API
// server before the controller ever sees the object, so `kubectl apply` reports a
// mistake at once. The same rules run again in the controller when it projects the policy
// into the price table, so the filter can never load a table the schema would have refused.
//
// +kubebuilder:validation:XValidation:rule="has(self.price) != has(self.rules)",message="set either price (every request costs it) or rules, not both"
// +kubebuilder:validation:XValidation:rule="!has(self.rules) || !has(self.captureMode) || self.captureMode == 'Sync'",message="a rules policy always settles before releasing the response: captureMode must be Sync"
// +kubebuilder:validation:XValidation:rule="has(self.rules) || (!has(self.unmatched) && !has(self.clientIP))",message="unmatched and clientIP apply only with rules"
type PaymentPolicySpec struct {
	// The HTTPRoute, in this namespace, that this policy prices. Immutable: to price a
	// different route, create another policy.
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="targetRef is immutable"
	TargetRef TargetRef `json:"targetRef"`

	// The network to charge on: base-sepolia is Base's testnet, priced in Circle's test
	// USDC. The controller resolves the chain ID, the token contract and the facilitator
	// from this name, so a policy never carries addresses that could be mistyped. Only the
	// networks the filter was started with (-networks).
	// +kubebuilder:validation:Enum=base-sepolia
	Network string `json:"network"`

	// The simple form: the price of every request on the route. Not set with rules, where
	// each charging rule has its own. Price per request in atomic units of the network's token (USDC has 6 decimals):
	// "1000" is 0.001 USDC. A decimal string, so "0.001" is refused as a unit mistake, not
	// read as a small price. At most 15 digits: the filter's Redis arithmetic is exact
	// below 2^53.
	// +kubebuilder:validation:Pattern=`^[0-9]+$`
	// +kubebuilder:validation:MaxLength=15
	// +optional
	Price string `json:"price,omitempty"`

	// The address that receives every payment for this route.
	// +kubebuilder:validation:Pattern=`^0x[0-9a-fA-F]{40}$`
	PayTo string `json:"payTo"`

	// The rules form: an ordered list where the first rule whose match holds decides the
	// request. The controller compiles the rules into a policy document and the filter
	// enforces it. Rule names are unique within the policy. With rules, maxTimeoutSeconds,
	// description, mimeType and help do not apply: a charge is offered with a 60 second
	// window and the rule's own description.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=64
	// +listType=map
	// +listMapKey=name
	// +optional
	Rules []Rule `json:"rules,omitempty"`

	// What a request that no rule matches gets: Allow (served free) or Deny (403
	// no_matching_rule). Deny when unset. Only with rules.
	// +kubebuilder:validation:Enum=Allow;Deny
	// +optional
	Unmatched string `json:"unmatched,omitempty"`

	// Where a client's address comes from, for ipIn matches and per-IP limits. Unset, it is
	// the address of the connection Envoy accepted. Only with rules.
	// +optional
	ClientIP *ClientIP `json:"clientIP,omitempty"`

	// How the buyer authorizes the transfer. Only EIP-3009 is built (no approve
	// transaction, no gas for the buyer); Permit2 is a backlog item.
	// +kubebuilder:validation:Enum=eip3009
	// +kubebuilder:default=eip3009
	// +optional
	AssetTransferMethod string `json:"assetTransferMethod,omitempty"`

	// How long a signed payment stays valid, in seconds. Buyers sign validBefore = now +
	// this; it also bounds how long the filter remembers a nonce. 30 to 600.
	// +kubebuilder:validation:Minimum=30
	// +kubebuilder:validation:Maximum=600
	// +kubebuilder:default=300
	// +optional
	MaxTimeoutSeconds int32 `json:"maxTimeoutSeconds,omitempty"`

	// What the filter answers when one of its own dependencies (Redis, the RPC) is down.
	// Closed refuses with a 503; Open (backlog) would serve unpaid. Never Envoy's failOpen,
	// which stays false: a hung filter is always a 504. For a rule's rate limit or free
	// quota, Closed means a count that cannot be read is taken as over the limit: a rate
	// limit answers 429 and a free quota charges.
	// +kubebuilder:validation:Enum=Closed
	// +kubebuilder:default=Closed
	// +optional
	FailureMode string `json:"failureMode,omitempty"`

	// When the payment is settled, relative to releasing the response. Sync (the
	// default) settles while Envoy holds the response and releases it only if the
	// settlement succeeded: nothing is served unpaid, and each paid request waits for the
	// facilitator (about 0.55 s at the median on Base Sepolia, 2026-11-19). Async
	// releases first and settles about a second later: fastest, but not money-safe, as
	// the seller carries what a payer cancels or spends in that gap.
	// +kubebuilder:validation:Enum=Async;Sync
	// +kubebuilder:default=Sync
	// +optional
	CaptureMode string `json:"captureMode,omitempty"`

	// Shown to buyers in the 402 as the resource description.
	// +kubebuilder:validation:MaxLength=256
	// +optional
	Description string `json:"description,omitempty"`

	// The media type the route returns, advertised in the 402.
	// +kubebuilder:validation:MaxLength=128
	// +optional
	MimeType string `json:"mimeType,omitempty"`

	// Overrides for the how-to-pay text in the 402.
	// +optional
	Help *Help `json:"help,omitempty"`
}

// TargetRef names the HTTPRoute a policy attaches to. Only HTTPRoutes in the policy's
// own namespace can be targeted, like Envoy Gateway's own policies: a team prices its
// routes, not another team's.
type TargetRef struct {
	// +kubebuilder:validation:Enum=gateway.networking.k8s.io
	// +kubebuilder:default=gateway.networking.k8s.io
	// +optional
	Group string `json:"group,omitempty"`

	// +kubebuilder:validation:Enum=HTTPRoute
	// +kubebuilder:default=HTTPRoute
	// +optional
	Kind string `json:"kind,omitempty"`

	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`
}

// ClientIP names where the client's address is read from.
type ClientIP struct {
	// A request header a trusted proxy in front of Envoy sets, such as x-forwarded-for; its
	// first entry is the client. Name one only if every request passes that proxy: a client
	// that can set the header itself picks its own address. A request without the header has
	// no address: ipIn rules do not match it, and per-IP limits count it with every other
	// such request.
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9_-]+$`
	// +kubebuilder:validation:MaxLength=64
	Header string `json:"header"`
}

// Rule is one entry of spec.rules.
//
// +kubebuilder:validation:XValidation:rule="(self.action == 'Charge') == has(self.price)",message="price is set exactly when action is Charge"
// +kubebuilder:validation:XValidation:rule="!has(self.deny) || self.action == 'Deny'",message="deny applies only when action is Deny"
// +kubebuilder:validation:XValidation:rule="!has(self.description) || self.action == 'Charge'",message="description applies only when action is Charge"
type Rule struct {
	// The rule's name, unique in the policy. It is the rule id in the filter's logs, and
	// the rule's counters are kept under it: renaming a rule starts its rate limit and free
	// quota from zero.
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`
	// +kubebuilder:validation:MaxLength=63
	Name string `json:"name"`

	// Which requests the rule is for. Every field set must hold.
	Match RuleMatch `json:"match"`

	// At most this many requests per window reach the rule's action; the rest answer 429
	// rate_limited with Retry-After. Counted before freeQuota.
	// +optional
	RateLimit *RuleLimit `json:"rateLimit,omitempty"`

	// This many requests per window are served free; after that the rule's action applies.
	// +optional
	FreeQuota *RuleLimit `json:"freeQuota,omitempty"`

	// What the rule does with a request it matches: Allow serves it free, Deny refuses it,
	// Charge requires a payment of price.
	// +kubebuilder:validation:Enum=Allow;Deny;Charge
	Action string `json:"action"`

	// How a Deny rule refuses. Unset, it answers 403 {"code":"denied"}.
	// +optional
	Deny *RuleDeny `json:"deny,omitempty"`

	// A Charge rule's price per request, in atomic units of the network's token, as
	// spec.price: "1000" is 0.001 USDC. Required when action is Charge, refused otherwise.
	// +kubebuilder:validation:Pattern=`^[0-9]+$`
	// +kubebuilder:validation:MaxLength=15
	// +optional
	Price string `json:"price,omitempty"`

	// Shown to buyers in a Charge rule's 402 as the resource description.
	// +kubebuilder:validation:MaxLength=256
	// +optional
	Description string `json:"description,omitempty"`
}

// RuleMatch says which requests a rule is for.
type RuleMatch struct {
	// The path, compared segment by segment with the path Envoy routed on (normalized, no
	// query string): a literal segment matches itself, `:name` matches any one segment, and
	// a final `*` matches the rest of the path, including nothing. "/items/:id" matches
	// /items/42 and not /items/42/reviews; "/items/*" matches both and /items. "/*" matches
	// every path.
	// +kubebuilder:validation:Pattern=`^/[^\s?#]*$`
	// +kubebuilder:validation:MaxLength=512
	Path string `json:"path"`

	// The methods the rule is for; any method when empty. A request with a method that
	// cannot be listed here (HEAD, OPTIONS) never matches a rule that lists methods.
	// +kubebuilder:validation:MaxItems=5
	// +kubebuilder:validation:items:Enum=GET;POST;PUT;PATCH;DELETE
	// +listType=set
	// +optional
	Methods []string `json:"methods,omitempty"`

	// Address ranges (CIDR, IPv4 or IPv6) the client's address must be in.
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:items:MaxLength=49
	// +kubebuilder:validation:XValidation:rule="self.all(c, isCIDR(c))",message="each ipIn entry must be a CIDR range such as 10.0.0.0/8"
	// +listType=set
	// +optional
	IPIn []string `json:"ipIn,omitempty"`

	// Origins of Web Bot Auth key directories, such as https://agent.example. The rule
	// matches only a request signed (RFC 9421, Ed25519) by a key one of these origins
	// publishes at /.well-known/http-message-signatures-directory. The controller fetches
	// those directories; the filter verifies against them. Each is a plain https origin in
	// lower case: no path, no default port. A policy may name 16 origins in all.
	// +kubebuilder:validation:MaxItems=16
	// +kubebuilder:validation:items:Pattern=`^https://[a-z0-9.-]+(:[0-9]{1,5})?$`
	// +kubebuilder:validation:items:MaxLength=253
	// +listType=set
	// +optional
	SignatureAgents []string `json:"signatureAgents,omitempty"`
}

// RuleLimit is a number of requests per fixed window. The count is shared by every filter
// replica.
type RuleLimit struct {
	// What is counted together: IP counts each client address on its own (an IPv6 client by
	// its /64), Global counts every request to the rule in one counter, Agent counts each
	// verified signature agent on its own and other requests by address.
	// +kubebuilder:validation:Enum=IP;Global;Agent
	Key string `json:"key"`

	// Requests per window.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=1000000000
	Quota int64 `json:"quota"`

	// The window's length, in whole seconds, minutes or hours: 30s, 1m, 1h, 1h30m. One
	// second to 31 days. Windows are fixed, aligned to the clock: a 1m window ends at the
	// top of each minute.
	// +kubebuilder:validation:Pattern=`^([0-9]{1,5}h)?([0-9]{1,5}m)?([0-9]{1,7}s)?$`
	// +kubebuilder:validation:MinLength=2
	// +kubebuilder:validation:MaxLength=20
	Window string `json:"window"`
}

// RuleDeny is how a Deny rule refuses a request.
type RuleDeny struct {
	// The HTTP status, 400 to 599. 403 when unset.
	// +kubebuilder:validation:Minimum=400
	// +kubebuilder:validation:Maximum=599
	// +optional
	Status int32 `json:"status,omitempty"`

	// The value of "code" in the JSON body, for the client to act on. "denied" when unset.
	// +kubebuilder:validation:Pattern=`^[a-z0-9_]+$`
	// +kubebuilder:validation:MaxLength=64
	// +optional
	Code string `json:"code,omitempty"`
}

// Help overrides the how-to-pay defaults of the route's network.
type Help struct {
	// Where the 402's Link: rel="help" points. https only.
	// +kubebuilder:validation:Pattern=`^https://[^\s]+$`
	// +kubebuilder:validation:MaxLength=512
	// +optional
	DocsURL string `json:"docsURL,omitempty"`

	// One line added to the 402's error hint. It travels inside a header, so printable
	// ASCII only, at most 200 characters.
	// +kubebuilder:validation:Pattern=`^[\x20-\x7e]*$`
	// +kubebuilder:validation:MaxLength=200
	// +optional
	Message string `json:"message,omitempty"`
}

// PaymentPolicy prices one HTTPRoute per request. Apply it and the route answers 402
// until a buyer pays (or, with rules, as its rules decide); delete it and the route is free
// again. The backend is never
// changed or restarted.
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=pp
// +kubebuilder:printcolumn:name="Route",type=string,JSONPath=`.spec.targetRef.name`
// +kubebuilder:printcolumn:name="Network",type=string,JSONPath=`.spec.network`
// +kubebuilder:printcolumn:name="Price",type=string,JSONPath=`.spec.price`
// +kubebuilder:printcolumn:name="Accepted",type=string,JSONPath=`.status.ancestors[0].conditions[?(@.type=="Accepted")].status`
// +kubebuilder:printcolumn:name="Reason",type=string,JSONPath=`.status.ancestors[0].conditions[?(@.type=="Accepted")].reason`,priority=1
// +kubebuilder:printcolumn:name="Compiled",type=string,JSONPath=`.status.ancestors[0].conditions[?(@.type=="Compiled")].status`,priority=1
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
type PaymentPolicy struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec PaymentPolicySpec `json:"spec"`

	// Status is the Gateway API policy status (GEP-713): one ancestor entry per
	// target, here always the HTTPRoute, with an Accepted condition.
	// +optional
	Status gatewayv1.PolicyStatus `json:"status,omitempty"`
}

// PaymentPolicyList is a list of PaymentPolicy.
//
// +kubebuilder:object:root=true
type PaymentPolicyList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []PaymentPolicy `json:"items"`
}
