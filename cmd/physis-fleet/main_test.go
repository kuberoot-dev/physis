package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReadFleet(t *testing.T) {
	fleet, err := readFleet("../../hack/fleet.tsv")
	if err != nil {
		t.Fatal(err)
	}
	if len(fleet) != 20 || fleet[0] != (substrate{"cpu-de", "cpu", "DE", "hetzner-like-de", "EU", 4}) {
		t.Fatalf("%d substrates, the first is %+v", len(fleet), fleet[0])
	}
	for name, table := range map[string]string{
		"unknown physics": "a\tsteam\tDE\to\tEU\t1\n",
		"no slots":        "a\tcpu\tDE\to\tEU\t0\n",
		"two of a name":   "a\tcpu\tDE\to\tEU\t1\na\tcpu\tFR\to\tEU\t1\n",
		"too few columns": "a\tcpu\tDE\n",
		"nothing":         "# nothing\n",
	} {
		f := filepath.Join(t.TempDir(), "fleet.tsv")
		if err := os.WriteFile(f, []byte(table), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := readFleet(f); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// Inputs are kept only with the checksum the results were made with, and a
// failed download is tried again.
func TestFetchInputs(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		switch {
		case r.URL.Path == "/bad":
			w.Write([]byte("another graph"))
		case calls == 1:
			http.Error(w, "busy", http.StatusServiceUnavailable)
		default:
			w.Write([]byte("graph"))
		}
	}))
	defer srv.Close()
	sum := sha256.Sum256([]byte("graph"))
	want := hex.EncodeToString(sum[:])
	dir := t.TempDir()
	done := false
	fetchInputs(t.Context(), srv.Client(), dir, []input{{"gset/G1", srv.URL + "/good", want}}, time.Millisecond, func() { done = true })
	if b, err := os.ReadFile(filepath.Join(dir, "gset/G1")); !done || err != nil || string(b) != "graph" {
		t.Fatalf("done %v, file %q, error %v", done, b, err)
	}
	if err := fetchInput(t.Context(), srv.Client(), dir, input{"gset/G2", srv.URL + "/bad", want}); err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatalf("a file with another checksum: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "gset/G2")); err == nil {
		t.Fatal("the wrong file was kept")
	}
}

func TestSuperviseStartsAgain(t *testing.T) {
	out := filepath.Join(t.TempDir(), "runs")
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan struct{})
	go func() {
		supervise(ctx, "a", "/bin/sh", []string{"-c", "echo run >>" + out + "; [ $(wc -l <" + out + ") -lt 3 ] || exec sleep 60"}, time.Millisecond)
		close(ended)
	}()
	deadline := time.Now().Add(10 * time.Second)
	for {
		b, _ := os.ReadFile(out)
		if strings.Count(string(b), "run") == 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("runs: %q", b)
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case <-ended:
	case <-time.After(10 * time.Second):
		t.Fatal("the program did not end with the context")
	}
}
