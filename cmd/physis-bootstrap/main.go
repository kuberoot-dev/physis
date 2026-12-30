// Command physis-bootstrap prepares an API server for physis: it waits until
// the server answers, applies the manifests it is given (CRDs, roles, links,
// policies) and registers the principals whose mandates count. Everything is
// applied server-side under its own field manager, so it can run at every
// start and leaves what others have added alone.
//
//	physis-bootstrap -kubeconfig admin.conf -principals principals.json \
//	    /usr/share/physis/manifests/*.yaml
package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/restmapper"
	"k8s.io/client-go/tools/clientcmd"
)

const (
	manager  = "physis-bootstrap"
	systemNS = "physis-system"
)

func main() {
	kubeconfig := flag.String("kubeconfig", "", "administrator's kubeconfig")
	principals := flag.String("principals", "", `JSON file of the people whose mandates count: {"anna": "<public key, hex>"}`)
	timeout := flag.Duration("timeout", 3*time.Minute, "how long to try")
	flag.Parse()
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	objs, err := objects(flag.Args(), *principals)
	if err != nil {
		log.Fatal(err)
	}
	cfg, err := clientcmd.BuildConfigFromFlags("", *kubeconfig)
	if err != nil {
		log.Fatal(err)
	}
	cfg.QPS, cfg.Burst = 50, 100
	a := &applier{dynamic: dynamic.NewForConfigOrDie(cfg), discovery: discovery.NewDiscoveryClientForConfigOrDie(cfg), retry: time.Second}
	for _, o := range objs {
		if err := a.apply(ctx, o); err != nil {
			log.Fatal(err)
		}
	}
	log.Printf("applied %d objects", len(objs))
}

// objects reads the manifests in order and adds the principals' ConfigMap.
func objects(files []string, principals string) ([]*unstructured.Unstructured, error) {
	var out []*unstructured.Unstructured
	for _, name := range files {
		f, err := os.Open(name)
		if err != nil {
			return nil, err
		}
		docs, err := decode(f)
		if err := errors.Join(err, f.Close()); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		out = append(out, docs...)
	}
	if principals == "" {
		return out, nil
	}
	cm, err := principalsMap(principals)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", principals, err)
	}
	return append(out, cm), nil
}

func decode(r io.Reader) ([]*unstructured.Unstructured, error) {
	var out []*unstructured.Unstructured
	d := utilyaml.NewYAMLOrJSONDecoder(r, 4096)
	for {
		u := &unstructured.Unstructured{}
		if err := d.Decode(&u.Object); errors.Is(err, io.EOF) {
			return out, nil
		} else if err != nil {
			return nil, err
		}
		if len(u.Object) > 0 {
			out = append(out, u)
		}
	}
}

func principalsMap(file string) (*unstructured.Unstructured, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var keys map[string]string
	if err := json.Unmarshal(b, &keys); err != nil {
		return nil, err
	}
	data := map[string]any{}
	for name, key := range keys {
		if k, err := hex.DecodeString(key); err != nil || len(k) != 32 {
			return nil, fmt.Errorf("principal %s: the key is not 32 bytes in hex", name)
		}
		data[name] = key
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": "principals", "namespace": systemNS},
		"data":     data,
	}}, nil
}

type applier struct {
	dynamic   dynamic.Interface
	discovery discovery.DiscoveryInterface
	mapper    meta.RESTMapper
	retry     time.Duration
}

// apply tries until the server takes the object: it may be starting, or the
// object's CRD may not be served yet.
func (a *applier) apply(ctx context.Context, o *unstructured.Unstructured) error {
	what := o.GetKind() + " " + o.GetName()
	for {
		err := a.once(ctx, o)
		if err == nil {
			return nil
		}
		log.Printf("%s: %v; trying again", what, err)
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s: %w", what, err)
		case <-time.After(a.retry):
		}
	}
}

func (a *applier) once(ctx context.Context, o *unstructured.Unstructured) error {
	m, err := a.mapping(o)
	if err != nil {
		return err
	}
	var r dynamic.ResourceInterface = a.dynamic.Resource(m.Resource)
	if m.Scope.Name() == meta.RESTScopeNameNamespace {
		r = a.dynamic.Resource(m.Resource).Namespace(o.GetNamespace())
	}
	_, err = r.Apply(ctx, o.GetName(), o, metav1.ApplyOptions{FieldManager: manager, Force: true})
	return err
}

// mapping finds the resource of an object, and asks the server again when a
// kind is not among those it served before.
func (a *applier) mapping(o *unstructured.Unstructured) (*meta.RESTMapping, error) {
	gvk := o.GroupVersionKind()
	if a.mapper != nil {
		if m, err := a.mapper.RESTMapping(gvk.GroupKind(), gvk.Version); err == nil {
			return m, nil
		}
	}
	groups, err := restmapper.GetAPIGroupResources(a.discovery)
	if err != nil {
		return nil, err
	}
	a.mapper = restmapper.NewDiscoveryRESTMapper(groups)
	return a.mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
}
