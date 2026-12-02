package main

import (
	"bytes"
	"context"
	"log"
	"reflect"
	"strings"
	"testing"

	v1 "github.com/kuberoot-dev/physis/api/v1alpha1"
	"github.com/kuberoot-dev/physis/pkg/device"
	"github.com/kuberoot-dev/physis/pkg/dra"
	"github.com/kuberoot-dev/physis/pkg/kube"
	"github.com/kuberoot-dev/physis/pkg/kube/kubefake"
	"github.com/kuberoot-dev/physis/pkg/receipt"
)

func TestAdoptingHeartbeatKeepsSpecAndLogsOnce(t *testing.T) {
	oldName, oldAdopt, oldObjects := *name, *adopt, *objectsDir
	defer func() { *name, *adopt, *objectsDir = oldName, oldAdopt, oldObjects }()
	*name, *adopt, *objectsDir = "dra-test", true, t.TempDir()
	c, _ := kubefake.New()
	ctx := context.Background()
	s := &kube.Substrate{Spec: v1.SubstrateSpec{Physics: "cpu", Zone: "FR", Operator: "rack-7", Slots: 3}}
	s.Meta.Name = *name
	s.Meta.Annotations = map[string]string{dra.SourceAnnotation: "dra:cpu.example.com/rack-7/cpu0"}
	if _, err := c.ApplySubstrate(ctx, s); err != nil {
		t.Fatal(err)
	}
	a := &agent{c: c, model: device.Builtin(device.CPU), signer: receipt.NewSigner(newKey(t), 0, ""), sem: make(chan struct{}, 1)}
	var output bytes.Buffer
	oldWriter := log.Writer()
	log.SetOutput(&output)
	defer log.SetOutput(oldWriter)
	a.heartbeat(ctx)
	a.heartbeat(ctx)
	got, err := c.GetSubstrate(ctx, *name)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Spec, s.Spec) {
		t.Fatalf("adoption changed spec: %+v", got.Spec)
	}
	if got.Status.PublicKey == "" {
		t.Fatal("adoption did not publish agent status")
	}
	want := "INFO adopted substrate dra-test published by dra:cpu.example.com/rack-7/cpu0; keeping its spec"
	if strings.Count(output.String(), want) != 1 {
		t.Fatalf("expected one adoption log: %s", output.String())
	}
}
