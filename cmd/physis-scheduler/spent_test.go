package main

import (
	"testing"
	"time"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
	"github.com/kuberoot-dev/physis/pkg/kube"
	"github.com/kuberoot-dev/physis/pkg/mandate"
)

// What a namespace has spent today is the sum of its finished work of today,
// in all three currencies.
func TestSpentToday(t *testing.T) {
	now := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	done := func(ns, phase string, at time.Time) *kube.Problem {
		p := problem(ns, "p", "", at)
		p.Status = v1.ProblemStatus{Phase: phase, ClaimedAt: &at, Result: &v1.Result{DeviceJoules: 2, EUR: 0.5, GCO2: 3}}
		return p
	}
	got := spentToday([]*kube.Problem{
		done("a", v1.PhaseSucceeded, now.Add(-time.Hour)),
		done("a", v1.PhaseSucceeded, now.Add(-2*time.Hour)),
		done("a", v1.PhaseSucceeded, now.Add(-10*time.Hour)), // yesterday
		done("a", v1.PhaseFailed, now.Add(-time.Hour)),
		done("b", v1.PhaseSucceeded, now.Add(-time.Hour)),
	}, now)
	if want := (mandate.Spent{Joules: 4, EUR: 1, GCO2: 6}); got["a"] != want {
		t.Errorf("a spent %+v, want %+v", got["a"], want)
	}
	if want := (mandate.Spent{Joules: 2, EUR: 0.5, GCO2: 3}); got["b"] != want {
		t.Errorf("b spent %+v, want %+v", got["b"], want)
	}
}
