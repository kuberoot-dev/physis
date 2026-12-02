package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
)

func TestKeyGenerationLogAndReuse(t *testing.T) {
	dir := t.TempDir()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	defer func() { os.Stderr = old; r.Close(); w.Close() }()
	key, err := loadKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	again, err := loadKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	w.Close()
	output, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(key, again) {
		t.Fatal("existing key was replaced")
	}
	fingerprint := sha256.Sum256(key.Public().(ed25519.PublicKey))
	want := fmt.Sprintf("INFO generated substrate key inside device core: sha256:%x\n", fingerprint)
	if string(output) != want {
		t.Fatalf("generation must be logged exactly once with public fingerprint: %q", output)
	}
	if strings.Contains(string(output), fmt.Sprintf("%x", key)) {
		t.Fatal("private key leaked")
	}
}
