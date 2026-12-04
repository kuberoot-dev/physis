// Command stand starts a Kubernetes control plane with no nodes at all -- an
// etcd and a kube-apiserver from the envtest binaries -- installs the physis
// CRDs and writes a kubeconfig. physis runs against it as plain processes:
// the point of this stand is that the system needs no Node object, no kubelet
// and no container runtime to schedule and run work. With -apiserver the API
// server is the generic control plane of KEP-4080, which has no Node, Pod or
// Service resources at all (docs/generic-control-plane.md).
package main

import (
	"flag"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

func main() {
	assets := flag.String("assets", "", "directory with etcd and kube-apiserver")
	kubeconfig := flag.String("out", "out/stand/kubeconfig", "where to write the kubeconfig")
	generic := flag.String("apiserver", "", "run this generic control plane (KEP-4080; kuberoot-apiserver of kuberoot-dev/kuberoot) instead of the envtest kube-apiserver")
	flag.Parse()
	env := &envtest.Environment{BinaryAssetsDirectory: *assets, CRDDirectoryPaths: []string{"deploy/crds.yaml"}, ErrorIfCRDPathMissing: true}
	if *generic != "" {
		// The generic control plane serves no Services and runs no pods:
		// it has neither a service IP range nor privileged containers.
		api := env.ControlPlane.GetAPIServer()
		api.Path = *generic
		api.Configure().Disable("service-cluster-ip-range").Disable("allow-privileged")
	}
	start := time.Now()
	cfg, err := env.Start()
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("store, API server and CRDs ready in %.2fs", time.Since(start).Seconds())
	user, err := env.ControlPlane.AddUser(envtest.User{Name: "physis-admin", Groups: []string{"system:masters"}}, cfg)
	if err != nil {
		log.Fatal(err)
	}
	kc, err := user.KubeConfig()
	if err != nil {
		log.Fatal(err)
	}
	os.MkdirAll(filepath.Dir(*kubeconfig), 0o755)
	if err := os.WriteFile(*kubeconfig, kc, 0o600); err != nil {
		log.Fatal(err)
	}
	log.Printf("control plane up at %s; kubeconfig %s", cfg.Host, *kubeconfig)
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	<-sig
	env.Stop()
}
