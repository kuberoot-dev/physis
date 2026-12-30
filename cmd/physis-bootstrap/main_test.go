package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, text string) string {
	t.Helper()
	f := filepath.Join(t.TempDir(), "principals.json")
	if err := os.WriteFile(f, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return f
}

// The manifests of the repository decode, in the order given, and the
// principals come last, after the namespace they live in.
func TestObjects(t *testing.T) {
	key := strings.Repeat("ab", 32)
	objs, err := objects([]string{"../../deploy/crds.yaml", "../../deploy/rbac.yaml", "../../deploy/links.yaml", "../../deploy/own-plane.yaml"}, write(t, `{"anna": "`+key+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]int{}
	for _, o := range objs {
		if o.GetName() == "" || o.GetAPIVersion() == "" {
			t.Errorf("an object without a name or a version: %v", o.Object)
		}
		kinds[o.GetKind()]++
	}
	if kinds["CustomResourceDefinition"] != 7 || kinds["Link"] != 10 || kinds["ValidatingAdmissionPolicy"] != 1 {
		t.Errorf("kinds: %v", kinds)
	}
	last := objs[len(objs)-1]
	if data := last.Object["data"].(map[string]any); last.GetName() != "principals" || data["anna"] != key {
		t.Errorf("the last object is %v", last.Object)
	}
	if _, err := objects(nil, write(t, `{"anna": "not a key"}`)); err == nil {
		t.Error("a key that is none was accepted")
	}
}
