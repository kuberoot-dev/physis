package netid

import (
	"encoding/json"
	"fmt"
	"net"
	"regexp"

	"sigs.k8s.io/yaml"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
	"github.com/kuberoot-dev/physis/pkg/identity"
	"github.com/kuberoot-dev/physis/pkg/kube"
	"github.com/kuberoot-dev/physis/pkg/plan"
)

var docSep = regexp.MustCompile(`(?m)^---\s*$`)

// LoadState reads a node's state from YAML documents: the API objects as
// kubectl prints them, PodRecord documents as the plugin writes them, and
// one NodeNetwork document {node, identity, clusterCIDR} for the node
// itself. It is what "physis-netd render" and the golden tests read, so a
// ruleset can be computed from a cluster dump without a kernel.
func LoadState(b []byte) (State, error) {
	var s State
	for i, doc := range docSep.Split(string(b), -1) {
		j, err := yaml.YAMLToJSON([]byte(doc))
		if err != nil {
			return s, fmt.Errorf("netid: document %d: %w", i, err)
		}
		if string(j) == "null" {
			continue
		}
		var head struct {
			Kind  string            `json:"kind"`
			Items []json.RawMessage `json:"items"`
		}
		if err := json.Unmarshal(j, &head); err != nil {
			return s, fmt.Errorf("netid: document %d: %w", i, err)
		}
		docs := []json.RawMessage{j}
		if head.Kind == "List" {
			docs = head.Items
		}
		for _, d := range docs {
			if err := s.add(d); err != nil {
				return s, fmt.Errorf("netid: document %d: %w", i, err)
			}
		}
	}
	if s.Node == "" || s.ClusterCIDR == nil {
		return s, fmt.Errorf("netid: no NodeNetwork document with node and clusterCIDR")
	}
	return s, nil
}

func (s *State) add(j []byte) error {
	var head struct {
		Kind string `json:"kind"`
	}
	if err := json.Unmarshal(j, &head); err != nil {
		return err
	}
	switch head.Kind {
	case "NodeNetwork":
		var n struct {
			Node        string `json:"node"`
			Identity    string `json:"identity"`
			ClusterCIDR string `json:"clusterCIDR"`
		}
		if err := json.Unmarshal(j, &n); err != nil {
			return err
		}
		_, c, err := net.ParseCIDR(n.ClusterCIDR)
		if err != nil {
			return err
		}
		s.Node, s.ClusterCIDR = n.Node, c
		if n.Identity != "" {
			if s.Identity, err = identity.Parse(n.Identity); err != nil {
				return err
			}
		}
	case "Node":
		return appendDecoded(j, &s.Nodes)
	case "Pod":
		return appendDecoded(j, &s.Pods)
	case "ServiceAccount":
		return appendDecoded(j, &s.ServiceAccounts)
	case "Service":
		return appendDecoded(j, &s.Services)
	case "EndpointSlice":
		return appendDecoded(j, &s.EndpointSlices)
	case "Substrate":
		return appendDecoded(j, &s.Substrates)
	case "Link":
		var o kube.Object[v1.LinkSpec, struct{}]
		if err := json.Unmarshal(j, &o); err != nil {
			return err
		}
		s.Links = append(s.Links, plan.Link{Name: o.Meta.Name, From: o.Spec.From, To: o.Spec.To, JPerByte: o.Spec.JPerByte,
			LatencySeconds: o.Spec.LatencySeconds, BytesPerSecond: o.Spec.BytesPerSecond, Jurisdictions: o.Spec.PathJurisdictions})
	case "PodRecord":
		var r PodRecord
		if err := json.Unmarshal(j, &r); err != nil {
			return err
		}
		s.Records = append(s.Records, r)
	default:
		return fmt.Errorf("unknown kind %q", head.Kind)
	}
	return nil
}

func appendDecoded[T any](j []byte, to *[]*T) error {
	o := new(T)
	if err := json.Unmarshal(j, o); err != nil {
		return err
	}
	*to = append(*to, o)
	return nil
}
