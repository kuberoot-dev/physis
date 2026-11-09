package main

import (
	"context"
	"crypto/ed25519"
	"flag"
	"fmt"
	"log"
	"path/filepath"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
	"github.com/kuberoot-dev/physis/pkg/identity"
	"github.com/kuberoot-dev/physis/pkg/kube"
	"github.com/kuberoot-dev/physis/pkg/mandate"
	"github.com/kuberoot-dev/physis/pkg/reason"
	"github.com/kuberoot-dev/physis/pkg/receipt"
	"github.com/kuberoot-dev/physis/pkg/submit"
)

// Identities beyond the substrate's key (docs/network.md, "Workload and
// mandate identities", "SPIFFE", "Forward secrecy"). Everything here is off
// by default.
var (
	prekeysOn       = flag.Bool("prekeys", false, "publish signed X25519 prekeys in status.prekeys and erase their private parts when they expire, so relayed messages sealed to them cannot be opened afterwards, even with the identity key (forward secrecy)")
	prekeysLifetime = flag.Duration("prekey-lifetime", 48*time.Hour, "lifetime of a prekey; a new one is made at half of it, so relayed messages of up to half of it are sealed with forward secrecy")
	// The scheduler has a flag of the same name; this one is the agent's
	// own check before it runs anything.
	agentRequireSigned = flag.Bool("require-signed", false, "run only problems whose spec.submission verifies against their mandate (the principal's key or a delegate's); a submission present is checked either way, and the receipt records the workload identity and who signed it")
)

// agentIdentities is the agent's state for these features.
type agentIdentities struct {
	// prekeys holds the private parts of the identity's prekeys, in
	// <state>/prekeys; nil without -prekeys.
	prekeys *identity.PrekeyStore
	// peers maps peers that present X.509-SVIDs to identities; nil
	// without an SVID trust bundle.
	peers identity.PeerMapper
	// svid is the SPIFFE state; nil without -svid-ca.
	svid *svidState

	pkMu      sync.Mutex
	published []v1.Prekey
}

// startPrekeys opens the prekey store when -prekeys is on.
func (a *agent) startPrekeys(priv ed25519.PrivateKey) {
	if !*prekeysOn {
		return
	}
	a.prekeys = &identity.PrekeyStore{Dir: filepath.Join(*stateDir, "prekeys"), Lifetime: *prekeysLifetime}
	a.rotatePrekeys(priv)
}

// rotatePrekeys erases expired prekeys, makes a new one when it is due,
// and keeps what the heartbeat publishes.
func (a *agent) rotatePrekeys(priv ed25519.PrivateKey) {
	if a.prekeys == nil || priv == nil {
		return
	}
	ps, err := a.prekeys.Rotate(priv)
	if err != nil {
		log.Printf("prekeys: %v", err)
		return
	}
	a.pkMu.Lock()
	a.published = ps
	a.pkMu.Unlock()
}

// systemNamespace is where the principals ConfigMap and the mailbox are.
func systemNamespace() string {
	if *namespace != "" {
		return *namespace
	}
	return "physis-system"
}

// mandateOf reads and verifies the problem's mandate as the scheduler
// does: signed by a trusted principal's key, for the problem's namespace.
// transient is true when the API could not be read, which says nothing
// about the mandate.
func (a *agent) mandateOf(ctx context.Context, p *kube.Problem) (m *mandate.Mandate, transient bool, err error) {
	u, err := a.c.D.Resource(kube.Mandates).Namespace(p.Meta.Namespace).Get(ctx, p.Spec.Mandate, metav1.GetOptions{})
	if err != nil {
		return nil, !apierrors.IsNotFound(err), fmt.Errorf("mandate %q: %w", p.Spec.Mandate, err)
	}
	o, err := kube.Decode[mandate.Mandate, struct{}](u)
	if err != nil {
		return nil, false, err
	}
	cm, err := a.c.D.Resource(configMaps).Namespace(systemNamespace()).Get(ctx, "principals", metav1.GetOptions{})
	if err != nil {
		return nil, !apierrors.IsNotFound(err), fmt.Errorf("principals: %w", err)
	}
	trusted := map[string]string{}
	data, _ := cm.Object["data"].(map[string]any)
	for k, v := range data {
		if s, ok := v.(string); ok {
			trusted[k] = s
		}
	}
	if err := o.Spec.Verify(trusted); err != nil {
		return nil, false, err
	}
	if o.Spec.Namespace != p.Meta.Namespace {
		return nil, false, fmt.Errorf("mandate covers namespace %q, not %q", o.Spec.Namespace, p.Meta.Namespace)
	}
	return &o.Spec, false, nil
}

var configMaps = schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}

// checkSubmission verifies a claimed problem's signature against its
// mandate before anything runs or moves: the agent does not take the
// scheduler's word for it. With -require-signed an unsigned problem is
// refused; a submission present is checked either way. A refused problem
// is rejected with the reason code; one whose mandate could not be read
// goes back to the pool.
func (a *agent) checkSubmission(ctx context.Context, p *kube.Problem) (*v1.WorkloadIdentity, bool) {
	if p.Spec.Submission == nil && !*agentRequireSigned {
		return nil, true
	}
	var m *mandate.Mandate
	if p.Spec.Mandate != "" {
		var transient bool
		var err error
		if m, transient, err = a.mandateOf(ctx, p); err != nil {
			if transient {
				st := &p.Status
				st.Phase, st.Plan, st.ClaimedBy, st.ClaimedAt = v1.PhasePending, nil, "", nil
				st.Replans++
				st.Message = "returned to the pool: the mandate could not be read to check the submission: " + err.Error()
				a.c.UpdateProblemStatus(ctx, p)
				return nil, false
			}
			a.refuse(ctx, p, reason.MandateInvalid, "no valid mandate: "+err.Error())
			return nil, false
		}
	}
	wl, e := submit.Verify(p.Meta.Namespace, &p.Spec, m, *agentRequireSigned, time.Now())
	if e != nil {
		a.refuse(ctx, p, e.Code, "submission: "+e.Msg)
		return nil, false
	}
	return wl, true
}

// refuse rejects a claimed problem with a reason code: it did not run.
func (a *agent) refuse(ctx context.Context, p *kube.Problem, code, msg string) {
	log.Printf("%s/%s refused by %s: %s", p.Meta.Namespace, p.Meta.Name, *name, msg)
	p.Status.Phase = v1.PhaseRejected
	p.Status.Message = msg
	p.Status.ReasonCodes = []string{code}
	if _, err := a.c.UpdateProblemStatus(ctx, p); err != nil {
		log.Printf("%s/%s: %v", p.Meta.Namespace, p.Meta.Name, err)
	}
}

// bindWorkload writes the verified workload identity into the receipt.
func bindWorkload(r *receipt.Receipt, p *kube.Problem, wl *v1.WorkloadIdentity) {
	if wl == nil || p.Spec.Submission == nil {
		return
	}
	r.Workload, r.Submitter, r.MandateID, r.SubmissionSignature = wl.ID, wl.Signer, wl.Mandate, p.Spec.Submission.Signature
}

// publishedPrekeys is what the heartbeat writes into status.prekeys; it
// rotates them first.
func (a *agent) publishedPrekeys() []v1.Prekey {
	a.rotatePrekeys(a.priv)
	a.pkMu.Lock()
	defer a.pkMu.Unlock()
	return a.published
}
