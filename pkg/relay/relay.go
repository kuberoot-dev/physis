// Package relay keeps the identity relay's mailbox (package identity) as
// Message objects in the API server: one object per message, in one
// namespace, labelled with its recipient and kind so that an agent lists
// only its own. The API server stores sealed, signed bytes it cannot read
// or forge; RBAC lets the agents of the namespace create, read and delete
// messages, and the signatures, not RBAC, decide whose a message is.
package relay

import (
	"context"
	"fmt"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
	"github.com/kuberoot-dev/physis/pkg/identity"
	"github.com/kuberoot-dev/physis/pkg/kube"
)

// Labels of a Message object.
const (
	LabelTo   = v1.Group + "/to"
	LabelKind = v1.Group + "/kind"
)

// Message is the typed form of a Message object.
type Message = kube.Object[v1.MessageSpec, struct{}]

// Mailbox is an identity.Mailbox on Message objects.
type Mailbox struct {
	C         *kube.Client
	Namespace string
	// Now, when set, is the clock expiry is judged by.
	Now func() time.Time
}

var _ identity.Mailbox = (*Mailbox)(nil)

func (b *Mailbox) now() time.Time {
	if b.Now != nil {
		return b.Now()
	}
	return time.Now()
}

// toLabel is the address without its scheme: 55 lowercase base32
// characters, a valid label value.
func toLabel(id identity.ID) string { return strings.TrimPrefix(id.String(), identity.Scheme) }

// Encode is the object of a message.
func Encode(ns string, m *identity.Message) *Message {
	nonce, _ := m.Nonce.MarshalText()
	return &Message{
		Meta: metav1.ObjectMeta{Name: m.Name(), Namespace: ns,
			Labels: map[string]string{LabelTo: toLabel(m.To), LabelKind: m.Kind}},
		Spec: v1.MessageSpec{To: m.To.String(), From: m.From.String(), Kind: m.Kind, Nonce: string(nonce),
			Prekey: prekeyText(m.Prekey), Payload: m.Sealed, Signature: m.Sig, Expires: m.Expires.UTC()},
	}
}

func prekeyText(p identity.PrekeyID) string {
	if p.IsZero() {
		return ""
	}
	return p.String()
}

// Decode reads a message from its object. It checks the form, not the
// signature: that is the recipient's to check.
func Decode(o *Message) (*identity.Message, error) {
	m := &identity.Message{Kind: o.Spec.Kind, Expires: o.Spec.Expires, Sealed: o.Spec.Payload, Sig: o.Spec.Signature}
	var err error
	if m.To, err = identity.Parse(o.Spec.To); err != nil {
		return nil, err
	}
	if m.From, err = identity.Parse(o.Spec.From); err != nil {
		return nil, err
	}
	if err := m.Nonce.UnmarshalText([]byte(o.Spec.Nonce)); err != nil {
		return nil, err
	}
	if m.Prekey, err = identity.ParsePrekeyID(o.Spec.Prekey); err != nil {
		return nil, err
	}
	return m, nil
}

// Post creates the message's object; an object of the same name is the
// same message, posted before.
func (b *Mailbox) Post(ctx context.Context, m *identity.Message) error {
	if err := identity.CheckSize(m); err != nil {
		return err
	}
	u, err := kube.Encode("Message", Encode(b.Namespace, m))
	if err != nil {
		return err
	}
	delete(u.Object, "status")
	_, err = b.C.D.Resource(kube.Messages).Namespace(b.Namespace).Create(ctx, u, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		return nil
	}
	return err
}

// List reads the unexpired messages of a kind to an identity. Objects that
// do not decode, or whose labels do not match their spec, are skipped, and
// expired ones are deleted on the way.
func (b *Mailbox) List(ctx context.Context, to identity.ID, kind string, nonce *identity.Nonce) ([]*identity.Message, error) {
	sel := labels.SelectorFromSet(labels.Set{LabelTo: toLabel(to), LabelKind: kind}).String()
	l, err := b.C.D.Resource(kube.Messages).Namespace(b.Namespace).List(ctx, metav1.ListOptions{LabelSelector: sel})
	if err != nil {
		return nil, err
	}
	now := b.now()
	var out []*identity.Message
	for i := range l.Items {
		o, err := kube.Decode[v1.MessageSpec, struct{}](&l.Items[i])
		if err != nil {
			continue
		}
		m, err := Decode(o)
		if err != nil || m.To != to || m.Kind != kind {
			continue
		}
		if m.Expired(now) {
			b.delete(ctx, o.Meta.Name)
			continue
		}
		if nonce == nil || m.Nonce == *nonce {
			out = append(out, m)
		}
	}
	return out, nil
}

// Delete removes the message's object.
func (b *Mailbox) Delete(ctx context.Context, m *identity.Message) error {
	return b.delete(ctx, m.Name())
}

func (b *Mailbox) delete(ctx context.Context, name string) error {
	err := b.C.D.Resource(kube.Messages).Namespace(b.Namespace).Delete(ctx, name, metav1.DeleteOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

// Sweep deletes every expired message of the namespace, whoever it is
// for, and returns how many it deleted. Any agent may sweep: an expired
// message is useless to everyone.
func (b *Mailbox) Sweep(ctx context.Context) (int, error) {
	l, err := b.C.D.Resource(kube.Messages).Namespace(b.Namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return 0, err
	}
	now, n := b.now(), 0
	for i := range l.Items {
		o, err := kube.Decode[v1.MessageSpec, struct{}](&l.Items[i])
		if err != nil || !now.Before(o.Spec.Expires) {
			err := b.delete(ctx, l.Items[i].GetName())
			if apierrors.IsForbidden(err) {
				// Under the mailbox policy only the recipient and the
				// sweeper may delete a message; the others are left to them.
				continue
			}
			if err != nil {
				return n, fmt.Errorf("relay: sweep %s: %w", l.Items[i].GetName(), err)
			}
			n++
		}
	}
	return n, nil
}
