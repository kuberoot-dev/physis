package mandate

import (
	"crypto/ed25519"
	"crypto/rand"
	"math"
	"strings"
	"testing"
	"time"
)

var now = time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)

func signed(t *testing.T, m Mandate) (*Mandate, map[string]string) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	m.Sign(priv)
	return &m, map[string]string{m.Principal: m.Key}
}

func base() Mandate {
	return Mandate{Principal: "anna", Namespace: "team-a", Zones: []string{"FR", "DE"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), JoulesPerDay: 1e6, Autonomy: Directed}
}

func TestSignedMandateVerifiesAndTamperingDoesNot(t *testing.T) {
	m, trust := signed(t, base())
	if err := m.Verify(trust); err != nil {
		t.Fatal(err)
	}
	m.JoulesPerDay = 1e12 // an agent raising its own budget
	if err := m.Verify(trust); err == nil {
		t.Fatal("tampered mandate verified")
	}
}

func TestUntrustedPrincipalIsRefused(t *testing.T) {
	m, _ := signed(t, base())
	if err := m.Verify(map[string]string{}); err == nil {
		t.Fatal("mandate of an unknown principal accepted")
	}
}

func TestAdmission(t *testing.T) {
	m, _ := signed(t, base())
	if v := m.Admit(now, "PL", 10, 0, 0, Spent{}); v.Allowed {
		t.Fatal("undelegated zone admitted")
	}
	if v := m.Admit(now, "FR", 10, 0, 0, Spent{Joules: 1e6}); v.Allowed {
		t.Fatal("exhausted budget admitted")
	}
	if v := m.Admit(now.Add(2*time.Hour), "FR", 10, 0, 0, Spent{}); v.Allowed {
		t.Fatal("expired mandate admitted")
	}
	if v := m.Admit(now, "FR", 10, 0, 0, Spent{}); !v.Allowed || v.NeedsApproval {
		t.Fatalf("valid plan refused: %+v", v)
	}
	a := base()
	a.Autonomy, a.ApproveAbove = Augmented, 100
	am, _ := signed(t, a)
	if v := am.Admit(now, "FR", 500, 0, 0, Spent{}); !v.NeedsApproval {
		t.Fatal("large plan under augmented autonomy ran without approval")
	}
	if v := am.Admit(now, "FR", 50, 0, 0, Spent{}); v.NeedsApproval {
		t.Fatal("small plan under augmented autonomy waited")
	}
}

// TestDelegatesAreSigned: the delegates are part of what the person signs,
// the identity of a mandate changes with any change, and a mandate without
// delegates signs the same bytes as before delegates existed.
func TestDelegatesAreSigned(t *testing.T) {
	m, trust := signed(t, base())
	if strings.Contains(string(m.body()), "delegates") {
		t.Fatal("a mandate without delegates signs a delegates field")
	}
	id := m.ID()
	m.Delegates = append(m.Delegates, Delegate{Identity: "physis:someone"})
	if err := m.Verify(trust); err == nil {
		t.Fatal("a delegate added after signing verified")
	}
	if m.ID() == id {
		t.Fatal("the identity of a changed mandate did not change")
	}
	_, agent, _ := ed25519.GenerateKey(rand.Reader)
	if ok, _ := m.Delegated(agent.Public().(ed25519.PublicKey), "physis:other", now); ok {
		t.Fatal("an unlisted key was delegated")
	}
	if ok, _ := m.Delegated(agent.Public().(ed25519.PublicKey), "physis:someone", now); !ok {
		t.Fatal("a listed delegate was refused")
	}
}

// A budget in money does not pay for work in a zone whose price nobody knows.
func TestMoneyBudgetNeedsAPrice(t *testing.T) {
	now := time.Now()
	m := Mandate{NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), Autonomy: Directed, EURPerDay: 1}
	if v := m.Admit(now, "GB", 10, math.NaN(), 1, Spent{}); v.Allowed {
		t.Error("a plan without a price was admitted under a budget in money")
	}
	if v := m.Admit(now, "FR", 10, 0.5, 1, Spent{EUR: 0.4}); !v.Allowed {
		t.Errorf("a plan within the budget was refused: %s", v.Reason)
	}
	if v := m.Admit(now, "FR", 10, 0.5, 1, Spent{EUR: 0.6}); v.Allowed {
		t.Error("a plan above what is left of the budget was admitted")
	}
	m.EURPerDay = 0
	if v := m.Admit(now, "GB", 10, math.NaN(), 1, Spent{}); !v.Allowed {
		t.Errorf("without a budget in money the price does not matter: %s", v.Reason)
	}
}
