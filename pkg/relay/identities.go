package relay

import (
	"context"
	"maps"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/kuberoot-dev/physis/pkg/identity"
	"github.com/kuberoot-dev/physis/pkg/kube"
)

// RBAC can let an agent delete messages, but not only its own: a Role
// names resources and verbs, not whose an object is. The mailbox policy
// (deploy/mailbox-policy.yaml, a ValidatingAdmissionPolicy) closes that in
// the API server: a message may be created only from the requester's own
// identity, deleted only by its recipient or the sweeper, and never
// updated. The policy has to know which Kubernetes user stands for which
// physis identity, and CEL in admission cannot read Substrate objects, so
// the mapping is written into a ConfigMap the policy takes as its
// parameter: the identity's address without the scheme (a valid key) to
// the user name of the agent's ServiceAccount.
//
// The mapping is derived, not declared: every agent runs under a
// ServiceAccount of its own, named the agent prefix and the substrate's
// name, and a second policy lets such a ServiceAccount write only the
// Substrate of that name. So only physis-agent-<s> can put a key into the
// status of substrate s, and the key found there is s's identity, which
// physis-agent-<s> may act as in the mailbox.

// DefaultAgentPrefix is the beginning of every agent's ServiceAccount name.
const DefaultAgentPrefix = "physis-agent-"

// IdentityMapName is the ConfigMap the mailbox policy reads.
const IdentityMapName = "physis-mailbox-identities"

var configMaps = schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}

// ServiceAccountUser is the user name Kubernetes gives a ServiceAccount.
func ServiceAccountUser(ns, name string) string { return "system:serviceaccount:" + ns + ":" + name }

// IdentityMap maps each substrate's identity to the user of its agent's
// ServiceAccount in ns. A key claimed by two substrates is left out, as
// the resolver leaves it unresolved: nobody may act as it.
func IdentityMap(subs []*kube.Substrate, ns, prefix string) map[string]string {
	out, dup := map[string]string{}, map[string]bool{}
	for _, s := range subs {
		r, ok := identity.RecordOf(s.Meta.Name, s.Spec, s.Status)
		if !ok {
			continue
		}
		k := toLabel(r.ID)
		if _, seen := out[k]; seen {
			dup[k] = true
		}
		out[k] = ServiceAccountUser(ns, prefix+s.Meta.Name)
	}
	for k := range dup {
		delete(out, k)
	}
	return out
}

// SyncIdentityMap writes the mapping of the current substrates into the
// ConfigMap ns/name, creating it when needed, and reports whether it
// changed.
func SyncIdentityMap(ctx context.Context, c *kube.Client, ns, name, prefix string) (bool, error) {
	subs, err := c.ListSubstrates(ctx)
	if err != nil {
		return false, err
	}
	want := IdentityMap(subs, ns, prefix)
	data := map[string]any{}
	for k, v := range want {
		data[k] = v
	}
	r := c.D.Resource(configMaps).Namespace(ns)
	cur, err := r.Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, err = r.Create(ctx, &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
			"metadata": map[string]any{"name": name, "namespace": ns}, "data": data}}, metav1.CreateOptions{})
		return err == nil, err
	}
	if err != nil {
		return false, err
	}
	have := map[string]string{}
	if d, ok := cur.Object["data"].(map[string]any); ok {
		for k, v := range d {
			if s, ok := v.(string); ok {
				have[k] = s
			}
		}
	}
	if maps.Equal(have, want) {
		return false, nil
	}
	cur.Object["data"] = data
	_, err = r.Update(ctx, cur, metav1.UpdateOptions{})
	return err == nil, err
}
