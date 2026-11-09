package kube

import (
	"context"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
)

// Attestations are the location evidence about substrates (package locate).
var Attestations = schema.GroupVersionResource{Group: v1.Group, Version: v1.Version, Resource: "attestations"}

// Attestation is one substrate's location evidence.
type Attestation = Object[v1.AttestationSpec, v1.AttestationStatus]

// ListAttestations returns every Attestation, by name (the substrate's).
func (c *Client) ListAttestations(ctx context.Context) (map[string]*Attestation, error) {
	l, err := c.D.Resource(Attestations).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	out := map[string]*Attestation{}
	for i := range l.Items {
		a, err := Decode[v1.AttestationSpec, v1.AttestationStatus](&l.Items[i])
		if err != nil {
			continue
		}
		out[a.Meta.Name] = a
	}
	return out, nil
}

// ModifyAttestation reads the Attestation of a substrate (an empty one if
// there is none), lets change modify it and writes it back, retrying when
// another anchor wrote in between.
func (c *Client) ModifyAttestation(ctx context.Context, substrate string, change func(*Attestation)) (*Attestation, error) {
	ri := c.D.Resource(Attestations)
	for attempt := 0; ; attempt++ {
		a := &Attestation{Meta: metav1.ObjectMeta{Name: substrate}}
		cur, err := ri.Get(ctx, substrate, metav1.GetOptions{})
		exists := err == nil
		switch {
		case exists:
			if a, err = Decode[v1.AttestationSpec, v1.AttestationStatus](cur); err != nil {
				return nil, err
			}
		case !apierrors.IsNotFound(err):
			return nil, err
		}
		change(a)
		u, err := Encode("Attestation", a)
		if err != nil {
			return nil, err
		}
		if !exists {
			_, err = ri.Create(ctx, u, metav1.CreateOptions{})
		} else {
			_, err = ri.Update(ctx, u, metav1.UpdateOptions{})
		}
		if err == nil {
			return a, nil
		}
		if (!apierrors.IsConflict(err) && !apierrors.IsAlreadyExists(err)) || attempt >= 4 {
			return nil, fmt.Errorf("attestation %s: %w", substrate, err)
		}
	}
}
