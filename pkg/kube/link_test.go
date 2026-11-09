package kube_test

import (
	"context"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
	"github.com/kuberoot-dev/physis/pkg/kube"
	"github.com/kuberoot-dev/physis/pkg/kube/kubefake"
)

// A Link's contact plan survives the API and reaches the planner: the
// windows open where the object says, and a disruption cuts them.
func TestListLinksCarriesContactPlan(t *testing.T) {
	c, d := kubefake.New()
	t0 := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	until := t0.Add(9 * time.Hour)
	start, end := t0.Add(13*time.Hour), t0.Add(14*time.Hour)
	spec := v1.LinkSpec{From: "DE", To: "FR", JPerByte: 1e-6, Source: "test", Windows: []v1.LinkWindow{
		{PeriodSeconds: 6 * 3600, OffsetSeconds: 2 * 3600, DurationSeconds: 1800},
		{Start: &start, End: &end},
		{Cron: "0 22 * * *", DurationSeconds: 600},
	}, Disrupted: &v1.LinkDisruption{Since: t0.Add(7 * time.Hour), Until: &until, Reason: "maintenance"}}
	u, err := kube.Encode("Link", &kube.Object[v1.LinkSpec, struct{}]{Meta: metav1.ObjectMeta{Name: "de-fr"}, Spec: spec})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Resource(kube.Links).Create(context.Background(), u, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	links, err := c.ListLinks(context.Background())
	if err != nil || len(links) != 1 {
		t.Fatalf("%v %v", links, err)
	}
	l := links[0]
	got := l.Contacts(t0, t0.Add(24*time.Hour))
	// In minutes: 02:00-02:30; 08:00-08:30 falls in the disruption;
	// 13:00-14:00 and 14:00-14:30 merge; 20:00-20:30; 22:00-22:10.
	want := [][2]int{{120, 150}, {780, 870}, {1200, 1230}, {1320, 1330}}
	if len(got) != len(want) {
		t.Fatalf("contacts %v", got)
	}
	for i, w := range want {
		if !got[i].From.Equal(t0.Add(time.Duration(w[0])*time.Minute)) || !got[i].To.Equal(t0.Add(time.Duration(w[1])*time.Minute)) {
			t.Fatalf("contact %d: %v, want %v", i, got[i], w)
		}
	}
	if l.Disrupted == nil || l.Disrupted.Reason != "maintenance" || l.Name != "de-fr" || l.JPerByte != 1e-6 {
		t.Fatalf("link %+v", l)
	}
}
