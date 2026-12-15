package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/amoghjay/x402_gateway/api/v1alpha1"
	"github.com/amoghjay/x402_gateway/internal/chain"
	compiled "github.com/amoghjay/x402_gateway/internal/policy"
	"github.com/amoghjay/x402_gateway/internal/pricing"
	"github.com/amoghjay/x402_gateway/internal/webbotauth"
)

// targetIndex is a cache index from a policy's target route name to the policy, so an
// HTTPRoute event finds the policies that price it without listing them all.
const targetIndex = "spec.targetRef.name"

// Reconciler turns PaymentPolicies into the objects the data plane reads.
//
// PaymentPolicies and HTTPRoute metadata are read from the manager's cache (a watch,
// kept in step by the API server). The three objects the controller writes are
// unstructured and so, with the default client options, read and written straight from
// the API server: the EnvoyExtensionPolicy's status is fresh when it is mirrored, and
// the controller needs no watch on ConfigMaps or ReferenceGrants at all.
type Reconciler struct {
	client.Client
	Scheme *runtime.Scheme
	Log    *slog.Logger

	Filter          Backend         // the filter's Service
	PricesNamespace string          // where the price-table ConfigMap and the grant live
	PricesName      string          // the ConfigMap the filter watches
	GrantName       string          // the ReferenceGrant in PricesNamespace
	Networks        []chain.Profile // networks a policy may charge on
	// Directories fetches the key directories of the signature agents that rules name. Nil:
	// none are fetched, and rules that match on a signature agent never match.
	Directories *Directories
}

// SetupWithManager registers the index and the three watches: the policies themselves,
// the EnvoyExtensionPolicies they own (status changes come back through here), and
// HTTPRoutes, by metadata only, so a route that appears or disappears re-evaluates the
// policies that target it.
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	err := mgr.GetFieldIndexer().IndexField(context.Background(), &v1alpha1.PaymentPolicy{}, targetIndex,
		func(o client.Object) []string { return []string{o.(*v1alpha1.PaymentPolicy).Spec.TargetRef.Name} })
	if err != nil {
		return err
	}
	eep := &unstructured.Unstructured{}
	eep.SetGroupVersionKind(eepGVK)
	route := &metav1.PartialObjectMetadata{}
	route.SetGroupVersionKind(httpRouteGVK)
	b := ctrl.NewControllerManagedBy(mgr).
		Named("paymentpolicy").
		For(&v1alpha1.PaymentPolicy{}).
		Owns(eep).
		WatchesMetadata(route, handler.EnqueueRequestsFromMapFunc(r.policiesForRoute))
	if r.Directories != nil {
		// A signature agent's new keys or fetch error re-reconciles the policies naming it.
		b = b.WatchesRawSource(r.Directories.Source())
		if err := mgr.Add(r.Directories); err != nil {
			return err
		}
	}
	return b.Complete(r)
}

func (r *Reconciler) policiesForRoute(ctx context.Context, route client.Object) []reconcile.Request {
	var list v1alpha1.PaymentPolicyList
	if err := r.List(ctx, &list, client.InNamespace(route.GetNamespace()), client.MatchingFields{targetIndex: route.GetName()}); err != nil {
		r.Log.Error("list policies for route", "namespace", route.GetNamespace(), "route", route.GetName(), "err", err)
		return nil
	}
	reqs := make([]reconcile.Request, 0, len(list.Items))
	for i := range list.Items {
		reqs = append(reqs, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&list.Items[i])})
	}
	return reqs
}

// Reconcile handles one policy, then recomputes the cluster-wide objects from all of
// them. A deleted policy's EnvoyExtensionPolicy goes with it through its owner
// reference; its price-table entry and grant entry go in the recompute.
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var pp v1alpha1.PaymentPolicy
	if err := r.Get(ctx, req.NamespacedName, &pp); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, r.project(ctx)
		}
		return ctrl.Result{}, err
	}

	cond, err := r.reconcilePolicy(ctx, &pp)
	if err != nil {
		return ctrl.Result{}, err
	}
	// The table first, so the Compiled condition reports the keys project has just seeded
	// or named, and a status write that fails never holds the table back.
	if err := r.project(ctx); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.setConditions(ctx, &pp, cond, r.compiledCondition(&pp)); err != nil {
		return ctrl.Result{}, err
	}
	r.Log.Info("reconciled", "policy", req.String(), "accepted", cond.Status, "reason", cond.Reason)
	return ctrl.Result{}, nil
}

// compiledCondition is a rules policy's Compiled condition: whether its rules compile, and
// the keys held for the signature agents they name. Nil for a policy without rules.
func (r *Reconciler) compiledCondition(pp *v1alpha1.PaymentPolicy) *metav1.Condition {
	if len(pp.Spec.Rules) == 0 {
		return nil
	}
	c := &metav1.Condition{Type: v1alpha1.ConditionCompiled, Status: metav1.ConditionFalse}
	doc, err := Compile(pp, r.Networks)
	if err != nil {
		c.Reason, c.Message = v1alpha1.ReasonCompileInvalid, clipMessage(err.Error()+"; the route answers 503 until this is fixed")
		return c
	}
	c.Status, c.Reason = metav1.ConditionTrue, v1alpha1.ReasonCompiled
	c.Message = fmt.Sprintf("policy document %s, version %d: %d rules", doc.ID, doc.Policy.Version, len(doc.Policy.Rules))
	if agents := r.agentsStatus(doc.Origins); agents != "" {
		c.Message += "; signature agents: " + agents
	}
	c.Message = clipMessage(c.Message)
	return c
}

// agentsStatus says, for each origin a policy's rules name, how many keys the controller
// holds and whether the last directory fetch failed.
func (r *Reconciler) agentsStatus(origins []string) string {
	if len(origins) > 0 && r.Directories == nil {
		return "not fetched: this controller fetches no key directories"
	}
	var parts []string
	for _, o := range origins {
		st, _ := r.Directories.Directory(o)
		n := 0
		if st.Directory != nil {
			n = len(st.Directory.Keys)
		}
		switch {
		case st.Err != "":
			parts = append(parts, fmt.Sprintf("%s fetch failed, %d keys in force: %s", o, n, st.Err))
		case n == 0:
			parts = append(parts, o+" not fetched yet")
		default:
			parts = append(parts, fmt.Sprintf("%s %d keys", o, n))
		}
	}
	return strings.Join(parts, ", ")
}

// clipMessage keeps a condition message under the API's 32 KiB limit, with room to spare.
func clipMessage(s string) string {
	const limit = 4096
	if len(s) > limit {
		return s[:limit] + "…"
	}
	return s
}

// reconcilePolicy decides one policy's Accepted condition and writes or removes its
// EnvoyExtensionPolicy accordingly.
func (r *Reconciler) reconcilePolicy(ctx context.Context, pp *v1alpha1.PaymentPolicy) (metav1.Condition, error) {
	accepted := func(status metav1.ConditionStatus, reason gatewayv1.PolicyConditionReason, msg string) metav1.Condition {
		return metav1.Condition{Type: string(gatewayv1.PolicyConditionAccepted), Status: status, Reason: string(reason), Message: msg}
	}

	invalid := r.validate(pp)

	route := &metav1.PartialObjectMetadata{}
	route.SetGroupVersionKind(httpRouteGVK)
	if err := r.Get(ctx, client.ObjectKey{Namespace: pp.Namespace, Name: pp.Spec.TargetRef.Name}, route); err != nil {
		if !apierrors.IsNotFound(err) {
			return metav1.Condition{}, err
		}
		if invalid != nil {
			return accepted(metav1.ConditionFalse, v1alpha1.ReasonInvalid, invalid.Error()), r.removeEEP(ctx, pp)
		}
		msg := fmt.Sprintf("HTTPRoute %s/%s not found", pp.Namespace, pp.Spec.TargetRef.Name)
		return accepted(metav1.ConditionFalse, v1alpha1.ReasonTargetNotFound, msg), r.removeEEP(ctx, pp)
	}

	// The route exists, so it stays behind the filter even when the policy is invalid:
	// removing the EnvoyExtensionPolicy would serve a priced route free. The route is
	// listed as blocked in the price table instead (project), and answers 503 until the
	// policy is fixed.

	eep := desiredEEP(pp, r.Filter)
	if err := controllerutil.SetControllerReference(pp, eep, r.Scheme); err != nil {
		return metav1.Condition{}, err
	}
	if err := r.Apply(ctx, client.ApplyConfigurationFromUnstructured(eep), client.FieldOwner(fieldManager), client.ForceOwnership); err != nil {
		return metav1.Condition{}, fmt.Errorf("apply EnvoyExtensionPolicy %s: %w", eep.GetName(), err)
	}

	// Mirror what Envoy Gateway made of it. Until it has reconciled the object there is
	// no condition yet; its later status change re-enters here through the Owns watch.
	if err := r.Get(ctx, client.ObjectKeyFromObject(eep), eep); err != nil {
		return metav1.Condition{}, err
	}
	if invalid != nil {
		return accepted(metav1.ConditionFalse, v1alpha1.ReasonInvalid, invalid.Error()+"; the route answers 503 until this is fixed"), nil
	}
	if status, reason, msg, found := eepAccepted(eep); found && status != metav1.ConditionTrue {
		why := v1alpha1.ReasonInvalid
		if reason == string(v1alpha1.ReasonConflicted) {
			why = v1alpha1.ReasonConflicted
		}
		return accepted(metav1.ConditionFalse, why, "EnvoyExtensionPolicy "+eep.GetName()+": "+msg), nil
	}
	return accepted(metav1.ConditionTrue, v1alpha1.ReasonAccepted, describe(pp)), nil
}

// removeEEP deletes the policy's EnvoyExtensionPolicy if it exists and is ours.
func (r *Reconciler) removeEEP(ctx context.Context, pp *v1alpha1.PaymentPolicy) error {
	eep := &unstructured.Unstructured{}
	eep.SetGroupVersionKind(eepGVK)
	err := r.Get(ctx, client.ObjectKey{Namespace: pp.Namespace, Name: eepName(pp)}, eep)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !metav1.IsControlledBy(eep, pp) {
		r.Log.Warn("EnvoyExtensionPolicy with our name is not ours; leaving it", "name", eep.GetName(), "namespace", eep.GetNamespace())
		return nil
	}
	return client.IgnoreNotFound(r.Delete(ctx, eep))
}

// validate checks one policy as project does: a simple policy's price-table entry, or that
// a rules policy compiles.
func (r *Reconciler) validate(pp *v1alpha1.PaymentPolicy) error {
	if len(pp.Spec.Rules) == 0 {
		return validate(pp, r.Networks)
	}
	if _, err := Compile(pp, r.Networks); err != nil {
		return fmt.Errorf("spec.rules: %w", err)
	}
	return nil
}

// setConditions writes the policy's status: one ancestor, the HTTPRoute, with the Accepted
// condition and, for a rules policy, the Compiled condition (removed when compiled is nil).
// The existing conditions are kept so lastTransitionTime only moves when the status does;
// nothing is written when nothing changed.
func (r *Reconciler) setConditions(ctx context.Context, pp *v1alpha1.PaymentPolicy, cond metav1.Condition, compiled *metav1.Condition) error {
	cond.ObservedGeneration = pp.Generation
	want := gatewayv1.PolicyAncestorStatus{
		AncestorRef: gatewayv1.ParentReference{
			Group:     ptr.To(gatewayv1.Group(httpRouteGVK.Group)),
			Kind:      ptr.To(gatewayv1.Kind(httpRouteGVK.Kind)),
			Namespace: ptr.To(gatewayv1.Namespace(pp.Namespace)),
			Name:      gatewayv1.ObjectName(pp.Spec.TargetRef.Name),
		},
		ControllerName: v1alpha1.ControllerName,
	}
	// targetRef is immutable, so our single ancestor entry can only be this one.
	have := len(pp.Status.Ancestors) == 1 && pp.Status.Ancestors[0].ControllerName == v1alpha1.ControllerName
	if have {
		want.Conditions = slices.Clone(pp.Status.Ancestors[0].Conditions)
	}
	changed := meta.SetStatusCondition(&want.Conditions, cond)
	if compiled != nil {
		compiled.ObservedGeneration = pp.Generation
		changed = meta.SetStatusCondition(&want.Conditions, *compiled) || changed
	} else {
		changed = meta.RemoveStatusCondition(&want.Conditions, v1alpha1.ConditionCompiled) || changed
	}
	if !changed && have {
		return nil
	}
	pp.Status.Ancestors = []gatewayv1.PolicyAncestorStatus{want}
	return r.Status().Update(ctx, pp)
}

// project recomputes the price table and the ReferenceGrant from every policy in the
// cluster. Acceptance is decided here the same way as in reconcilePolicy (valid spec,
// route exists), from the cache, so the table never depends on a status write landing.
func (r *Reconciler) project(ctx context.Context) error {
	var list v1alpha1.PaymentPolicyList
	if err := r.List(ctx, &list); err != nil {
		return err
	}
	routes := map[string]pricing.Route{}
	blocked := map[string]string{}
	namespaces := map[string]bool{}
	platformRoutes := map[string]pricing.PlatformRoute{} // routes a rules policy decides
	docs := map[string]string{}                          // their policy documents, by ConfigMap key
	origins := map[string][]client.ObjectKey{}           // signature-agent origin → the policies naming it
	owner := map[string]string{}                         // route key → the policy that has it
	for i := range list.Items {
		pp := &list.Items[i]
		route := &metav1.PartialObjectMetadata{}
		route.SetGroupVersionKind(httpRouteGVK)
		if err := r.Get(ctx, client.ObjectKey{Namespace: pp.Namespace, Name: pp.Spec.TargetRef.Name}, route); err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return err
		}
		namespaces[pp.Namespace] = true // the EnvoyExtensionPolicy is there either way
		key := routeKey(pp)
		if first, taken := owner[key]; taken {
			// Two policies on one route: neither is enforced, since which one would be is
			// an accident of order. Blocked wins over both entries in the filter.
			blocked[key] = fmt.Sprintf("PaymentPolicies %s and %s both target this route", first, pp.Name)
			continue
		}
		owner[key] = pp.Name
		if err := r.validate(pp); err != nil {
			blocked[key] = pp.Name + ": " + err.Error()
			continue
		}
		if len(pp.Spec.Rules) > 0 {
			doc, _ := Compile(pp, r.Networks) // validate has called it
			// noPolicy is what the route answers if the filter holds no document for it (one
			// it could not read): refused, never served free.
			platformRoutes[key] = pricing.PlatformRoute{Project: doc.ID, NoPolicy: compiled.Deny}
			docs[pricing.PolicyKey(doc.ID)] = string(doc.Body)
			for _, o := range doc.Origins {
				origins[o] = append(origins[o], client.ObjectKeyFromObject(pp))
			}
			continue
		}
		rt, _ := routeOf(pp) // validate has called it
		routes[key] = rt
	}
	for key := range blocked {
		delete(routes, key)
		delete(platformRoutes, key)
	}

	table, err := tableJSON(routes, blocked, platformRoutes, pricing.KeysHTTPRoute, r.Networks)
	if err != nil {
		// Each route passed validate on its own, so this cannot happen; if it does, the
		// last good table stays in place and the error surfaces in the log.
		return fmt.Errorf("price table would not load: %w", err)
	}
	agents, err := r.agentsDocument(ctx, origins)
	if err != nil {
		return err
	}
	if agents != "" {
		docs[pricing.AgentsKey] = agents
	}
	cm := desiredConfigMap(r.PricesNamespace, r.PricesName, table, docs)
	if err := r.Apply(ctx, client.ApplyConfigurationFromUnstructured(cm), client.FieldOwner(fieldManager), client.ForceOwnership); err != nil {
		return fmt.Errorf("apply price table: %w", err)
	}

	grant := desiredGrant(r.Filter, r.GrantName, slices.Collect(maps.Keys(namespaces)))
	if len(namespaces) == 0 {
		// A grant needs at least one "from"; with no priced routes there is nothing to allow.
		return client.IgnoreNotFound(r.Delete(ctx, grant))
	}
	if err := r.Apply(ctx, client.ApplyConfigurationFromUnstructured(grant), client.FieldOwner(fieldManager), client.ForceOwnership); err != nil {
		return fmt.Errorf("apply ReferenceGrant: %w", err)
	}
	r.Log.Debug("projected", "routes", len(routes), "blocked", len(blocked), "namespaces", len(namespaces))
	return nil
}

// agentsDocument tells Directories which origins the accepted rules policies name, and
// returns the key directories held for them as the ConfigMap's pricing.AgentsKey value; ""
// when there are none. An origin nothing is held for yet (just after a restart) is offered
// the keys already in the ConfigMap: dropping them would stop its signatures verifying
// until the first fetch.
func (r *Reconciler) agentsDocument(ctx context.Context, origins map[string][]client.ObjectKey) (string, error) {
	if r.Directories == nil {
		return "", nil
	}
	r.Directories.Name(origins)
	agents := map[string]*webbotauth.Directory{}
	var seeded map[string]*webbotauth.Directory
	for _, o := range slices.Sorted(maps.Keys(origins)) {
		st, _ := r.Directories.Directory(o)
		if st.Directory == nil {
			if seeded == nil {
				cm := &unstructured.Unstructured{}
				cm.SetGroupVersionKind(configMapGVK)
				err := r.Get(ctx, client.ObjectKey{Namespace: r.PricesNamespace, Name: r.PricesName}, cm)
				if err != nil && !apierrors.IsNotFound(err) {
					return "", err
				}
				seeded = map[string]*webbotauth.Directory{}
				if old, ok, _ := unstructured.NestedString(cm.Object, "data", pricing.AgentsKey); ok {
					_ = json.Unmarshal([]byte(old), &seeded) // unreadable: nothing to seed
				}
			}
			r.Directories.Seed(o, seeded[o])
			st, _ = r.Directories.Directory(o)
		}
		if st.Directory != nil {
			agents[o] = st.Directory
		}
	}
	if len(agents) == 0 {
		return "", nil
	}
	b, err := json.Marshal(agents)
	return string(b), err
}
