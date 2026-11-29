package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"sync"

	"k8s.io/apimachinery/pkg/labels"
	ktypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/kuberoot-dev/physis/pkg/kube"
	"github.com/kuberoot-dev/physis/pkg/netid"
)

// source is where the daemon reads the cluster and publishes its node's
// announcement.
type source interface {
	Load(ctx context.Context) (netid.State, error)
	Publish(ctx context.Context, node, announcement string) error
	// Changed is signalled when the objects may have changed.
	Changed() <-chan struct{}
}

// apiSource watches the API server: Pods, ServiceAccounts, Services,
// EndpointSlices and Nodes through informers, Substrates and Links (which
// change rarely) listed on every pass.
type apiSource struct {
	cs      kubernetes.Interface
	kc      *kube.Client
	factory informers.SharedInformerFactory
	poke    chan struct{}
	warned  sync.Once
}

func newAPISource(ctx context.Context, kubeconfig string) (*apiSource, error) {
	var cfg *rest.Config
	var err error
	if kubeconfig == "" {
		cfg, err = rest.InClusterConfig()
	} else {
		cfg, err = clientcmd.BuildConfigFromFlags("", kubeconfig)
	}
	if err != nil {
		return nil, err
	}
	cfg.QPS, cfg.Burst = 20, 40
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	d, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	s := &apiSource{cs: cs, kc: &kube.Client{D: d}, factory: informers.NewSharedInformerFactory(cs, 0), poke: make(chan struct{}, 1)}
	h := cache.ResourceEventHandlerFuncs{
		AddFunc:    func(any) { s.signal() },
		UpdateFunc: func(any, any) { s.signal() },
		DeleteFunc: func(any) { s.signal() },
	}
	for _, inf := range []cache.SharedIndexInformer{
		s.factory.Core().V1().Pods().Informer(), s.factory.Core().V1().ServiceAccounts().Informer(),
		s.factory.Core().V1().Services().Informer(), s.factory.Discovery().V1().EndpointSlices().Informer(),
		s.factory.Core().V1().Nodes().Informer(),
	} {
		if _, err := inf.AddEventHandler(h); err != nil {
			return nil, err
		}
	}
	s.factory.Start(ctx.Done())
	for t, ok := range s.factory.WaitForCacheSync(ctx.Done()) {
		if !ok {
			return nil, fmt.Errorf("informer %v did not sync", t)
		}
	}
	return s, nil
}

func (s *apiSource) signal() {
	select {
	case s.poke <- struct{}{}:
	default:
	}
}

func (s *apiSource) Changed() <-chan struct{} { return s.poke }

func (s *apiSource) Load(ctx context.Context) (netid.State, error) {
	var st netid.State
	var err error
	all := labels.Everything()
	if st.Nodes, err = s.factory.Core().V1().Nodes().Lister().List(all); err != nil {
		return st, err
	}
	if st.Pods, err = s.factory.Core().V1().Pods().Lister().List(all); err != nil {
		return st, err
	}
	if st.ServiceAccounts, err = s.factory.Core().V1().ServiceAccounts().Lister().List(all); err != nil {
		return st, err
	}
	if st.Services, err = s.factory.Core().V1().Services().Lister().List(all); err != nil {
		return st, err
	}
	if st.EndpointSlices, err = s.factory.Discovery().V1().EndpointSlices().Lister().List(all); err != nil {
		return st, err
	}
	// Without the physis CRDs (a cluster that runs no substrates) there are
	// no records and no links: identity services by substrate select
	// nothing and jurisdiction policies refuse every peer.
	if st.Substrates, err = s.kc.ListSubstrates(ctx); err != nil {
		s.warned.Do(func() { log.Printf("substrates unreadable, continuing without them: %v", err) })
		st.Substrates = nil
	}
	if st.Links, err = s.kc.ListLinks(ctx); err != nil {
		st.Links = nil
	}
	return st, nil
}

func (s *apiSource) Publish(ctx context.Context, node, value string) error {
	patch, _ := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": map[string]string{netid.AnnouncementAnnotation: value}}})
	_, err := s.cs.CoreV1().Nodes().Patch(ctx, node, ktypes.MergePatchType, patch, metaPatchOptions)
	return err
}

// fileSource reads the cluster from a YAML dump (netid.LoadState) on every
// pass and writes the announcement to a file: the daemon then runs its
// whole datapath without an API server, which is how it is tested on bare
// Linux machines.
type fileSource struct {
	path, announceOut string
	poke              chan struct{}
}

func (f *fileSource) Changed() <-chan struct{} { return f.poke }

func (f *fileSource) Load(context.Context) (netid.State, error) {
	b, err := os.ReadFile(f.path)
	if err != nil {
		return netid.State{}, err
	}
	return netid.LoadState(b)
}

func (f *fileSource) Publish(_ context.Context, _, value string) error {
	if f.announceOut == "" {
		return nil
	}
	return os.WriteFile(f.announceOut, []byte(value+"\n"), 0o644)
}
