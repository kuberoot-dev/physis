// Package physis holds the kubepkg recipe and Helm chart of physis. The test
// keeps the chart's copy of the calibration in step with results/, which is
// what the stands and the article use: a stale copy left new physics
// uncalibrated on a cluster, and nothing else caught it.
package physis

import (
	"bytes"
	"os"
	"testing"

	"sigs.k8s.io/yaml"
)

// TestCRDCopiesMatch: the chart and the distribution addon carry the same
// CRDs as deploy/crds.yaml, and every document there parses.
func TestCRDCopiesMatch(t *testing.T) {
	src, err := os.ReadFile("../../crds.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"charts/physis/crds/physis-crds.yaml", "../../kuberoot-distro/addons/10-physis-crds.yaml"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(b, src) {
			t.Errorf("%s differs from deploy/crds.yaml: copy it", f)
		}
	}
	names := map[string]bool{}
	for _, doc := range bytes.Split(src, []byte("\n---\n")) {
		var crd struct {
			Metadata struct{ Name string } `json:"metadata"`
		}
		if err := yaml.Unmarshal(doc, &crd); err != nil {
			t.Fatalf("deploy/crds.yaml: %v", err)
		}
		names[crd.Metadata.Name] = true
	}
	if !names["messages.physis.kuberoot.dev"] {
		t.Errorf("no Message CRD among %v", names)
	}
}

func TestChartCalibrationMatchesResults(t *testing.T) {
	for _, f := range []string{"learn.json", "best-found.json"} {
		chart, err := os.ReadFile("charts/physis/files/" + f)
		if err != nil {
			t.Fatal(err)
		}
		res, err := os.ReadFile("../../../results/" + f)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(chart, res) {
			t.Errorf("charts/physis/files/%s differs from results/%s: copy it", f, f)
		}
	}
}
