package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/spiffe/go-spiffe/v2/bundle/spiffebundle"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
	"github.com/kuberoot-dev/physis/pkg/identity"
	"github.com/kuberoot-dev/physis/pkg/kube"
	"github.com/kuberoot-dev/physis/pkg/mandate"
	"github.com/kuberoot-dev/physis/pkg/svid"
)

var configMaps = schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}

// authorizer decides from the API what an authenticated identity may
// hold. It reads on every request and caches nothing, so a substrate that
// stopped or a mandate that was withdrawn gets nothing more from the next
// renewal.
type authorizer struct {
	c          *kube.Client
	ns         string // of the principals ConfigMap
	staleAfter time.Duration
	now        func() time.Time
}

func (a *authorizer) clock() time.Time {
	if a.now != nil {
		return a.now()
	}
	return time.Now()
}

// substrate resolves the caller to the one live substrate that holds it.
func (a *authorizer) substrate(ctx context.Context, caller identity.ID) (*kube.Substrate, error) {
	subs, err := a.c.ListSubstrates(ctx)
	if err != nil {
		return nil, err
	}
	var found []*kube.Substrate
	for _, s := range subs {
		if r, ok := identity.RecordOf(s.Meta.Name, s.Spec, s.Status); ok && r.ID == caller {
			found = append(found, s)
		}
	}
	switch {
	case len(found) == 0:
		return nil, fmt.Errorf("%w: %s", identity.ErrUnknown, caller.Short())
	case len(found) > 1:
		return nil, fmt.Errorf("%s is claimed by %d substrates", caller.Short(), len(found))
	case a.clock().Sub(found[0].Status.Heartbeat) > a.staleAfter:
		return nil, fmt.Errorf("substrate %s is not alive", found[0].Meta.Name)
	}
	return found[0], nil
}

func (a *authorizer) principals(ctx context.Context) (map[string]string, error) {
	cm, err := a.c.D.Resource(configMaps).Namespace(a.ns).Get(ctx, "principals", metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	data, _ := cm.Object["data"].(map[string]any)
	for k, v := range data {
		if s, ok := v.(string); ok {
			out[k] = s
		}
	}
	return out, nil
}

// delegated reports whether a verified mandate lets the caller act now.
func (a *authorizer) delegated(u *unstructured.Unstructured, trusted map[string]string, caller identity.ID) error {
	o, err := kube.Decode[mandate.Mandate, struct{}](u)
	if err != nil {
		return err
	}
	if err := o.Spec.Verify(trusted); err != nil {
		return err
	}
	if o.Spec.Namespace != o.Meta.Namespace {
		return fmt.Errorf("mandate %s/%s covers namespace %q", o.Meta.Namespace, o.Meta.Name, o.Spec.Namespace)
	}
	if ok, why := o.Spec.Delegated(caller.PublicKey(), caller.String(), a.clock()); !ok {
		return errors.New(why)
	}
	return nil
}

func (a *authorizer) Authorize(ctx context.Context, caller identity.ID, kind, ns, name string) error {
	switch kind {
	case svid.KindSubstrate:
		_, err := a.substrate(ctx, caller)
		return err
	case svid.KindWorkload:
		sub, err := a.substrate(ctx, caller)
		if err != nil {
			return err
		}
		p, err := a.c.GetProblem(ctx, ns, name)
		if err != nil {
			return err
		}
		if p.Status.Phase != v1.PhaseRunning || p.Status.ClaimedBy != sub.Meta.Name {
			return fmt.Errorf("problem %s/%s is %s, claimed by %q, not running on %s", ns, name, p.Status.Phase, p.Status.ClaimedBy, sub.Meta.Name)
		}
		return nil
	case svid.KindMandate:
		trusted, err := a.principals(ctx)
		if err != nil {
			return err
		}
		u, err := a.c.D.Resource(kube.Mandates).Namespace(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return err
		}
		return a.delegated(u, trusted, caller)
	case svid.KindAgent:
		trusted, err := a.principals(ctx)
		if err != nil {
			return err
		}
		l, err := a.c.D.Resource(kube.Mandates).List(ctx, metav1.ListOptions{})
		if err != nil {
			return err
		}
		for i := range l.Items {
			if a.delegated(&l.Items[i], trusted, caller) == nil {
				return nil
			}
		}
		return fmt.Errorf("no valid mandate delegates to %s", caller.Short())
	}
	return fmt.Errorf("unknown kind %q", kind)
}

// publish writes the trust bundle (PEM and the SPIFFE bundle format), the
// issuer's physis identity and its endpoint into a ConfigMap.
func publish(ctx context.Context, c *kube.Client, ns, name string, ca *svid.CA, id identity.ID, addr string) error {
	jwks, err := spiffebundle.FromX509Authorities(ca.TrustDomain, ca.Bundle().X509Authorities()).Marshal()
	if err != nil {
		return err
	}
	data := map[string]any{"trust-domain": ca.TrustDomain.Name(), "bundle.pem": string(ca.BundlePEM()), "bundle.spiffe": string(jwks),
		"issuer-identity": id.String(), "issuer-endpoint": addr}
	r := c.D.Resource(configMaps).Namespace(ns)
	cur, err := r.Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, err = r.Create(ctx, &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
			"metadata": map[string]any{"name": name, "namespace": ns}, "data": data}}, metav1.CreateOptions{})
		return err
	}
	if err != nil {
		return err
	}
	cur.Object["data"] = data
	_, err = r.Update(ctx, cur, metav1.UpdateOptions{})
	return err
}
