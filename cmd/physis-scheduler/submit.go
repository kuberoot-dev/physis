package main

import (
	"context"
	"flag"
	"time"

	"github.com/kuberoot-dev/physis/pkg/kube"
	"github.com/kuberoot-dev/physis/pkg/mandate"
	"github.com/kuberoot-dev/physis/pkg/submit"
)

var requireSigned = flag.Bool("require-signed", false, "refuse problems without spec.submission, the signature of the mandate's principal or of a key it delegates to (reason codes SignatureMissing, SignatureInvalid, SignerNotDelegated); a submission present is checked either way")

// checkSubmission verifies the problem's signature against its mandate,
// already verified against the principals, before anything is planned.
// It records the workload identity in the status, or rejects the problem
// with the reason code.
func (s *scheduler) checkSubmission(ctx context.Context, p *kube.Problem, m *mandate.Mandate, now time.Time) bool {
	wl, e := submit.Verify(p.Meta.Namespace, &p.Spec, m, *requireSigned, now)
	if e != nil {
		s.reject(ctx, p, "submission: "+e.Msg, nil, []string{e.Code})
		return false
	}
	p.Status.Workload = wl
	return true
}
