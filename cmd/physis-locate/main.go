// Command physis-locate is the operator's tool for location attestation
// (docs/network.md, "Location attestation").
//
//	physis-locate keygen -out operator.key
//	    makes an operator's Ed25519 key and prints its public key (hex),
//	    to put into the ConfigMap "principals" under the operator's name.
//	physis-locate declare -key operator.key -principal ops@example -name site-a \
//	    -identity physis:... -lat 48.857 -lon 2.352 -uncertainty-km 5 -valid 720h
//	    prints the signed declaration of an anchor, to put into the
//	    ConfigMap "anchors" under its name.
//	physis-locate check -kubeconfig k.yaml [-namespace physis-system] [-zones f.geojson]
//	    recomputes, from the measurements and the declared anchors, the
//	    verdict on every substrate that has an Attestation, as the
//	    scheduler would, and prints it (-json for the full verdicts).
package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/kuberoot-dev/physis/pkg/identity"
	"github.com/kuberoot-dev/physis/pkg/kube"
	"github.com/kuberoot-dev/physis/pkg/locate"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	switch os.Args[1] {
	case "keygen":
		err = keygen(os.Args[2:])
	case "declare":
		err = declare(os.Args[2:])
	case "check":
		err = check(os.Args[2:])
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "physis-locate:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: physis-locate keygen|declare|check [flags] (see -h of each)")
	os.Exit(2)
}

func keygen(args []string) error {
	fs := flag.NewFlagSet("keygen", flag.ExitOnError)
	out := fs.String("out", "operator.key", "file for the key's seed (hex)")
	fs.Parse(args)
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	if err := os.WriteFile(*out, []byte(hex.EncodeToString(priv.Seed())+"\n"), 0o600); err != nil {
		return err
	}
	fmt.Println(hex.EncodeToString(pub))
	return nil
}

func readKey(path string) (ed25519.PrivateKey, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	seed, err := hex.DecodeString(strings.TrimSpace(string(b)))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("%s: not a hex Ed25519 seed", path)
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

func declare(args []string) error {
	fs := flag.NewFlagSet("declare", flag.ExitOnError)
	keyFile := fs.String("key", "operator.key", "the operator's key (from keygen)")
	principal := fs.String("principal", "", "the operator's name, as in the ConfigMap principals")
	name := fs.String("name", "", "the anchor's name")
	id := fs.String("identity", "", "the anchor's identity address (physis:...), e.g. from physis-identity-addr")
	lat := fs.Float64("lat", 0, "latitude, degrees")
	lon := fs.Float64("lon", 0, "longitude, degrees")
	unc := fs.Float64("uncertainty-km", 5, "how far the anchor may be from the declared point")
	valid := fs.Duration("valid", 30*24*time.Hour, "how long the declaration holds")
	fs.Parse(args)
	if *principal == "" || *name == "" {
		return fmt.Errorf("declare needs -principal and -name")
	}
	if _, err := identity.Parse(*id); err != nil {
		return err
	}
	k, err := readKey(*keyFile)
	if err != nil {
		return err
	}
	a := &locate.Anchor{Name: *name, Identity: *id, Lat: *lat, Lon: *lon, UncertaintyKm: *unc, NotAfter: time.Now().Add(*valid).UTC().Truncate(time.Second), Principal: *principal}
	a.Sign(k)
	if err := a.Verify(map[string]string{*principal: a.Key}, time.Now()); err != nil {
		return err
	}
	b, _ := json.Marshal(a)
	fmt.Println(string(b))
	return nil
}

func check(args []string) error {
	fs := flag.NewFlagSet("check", flag.ExitOnError)
	kubeconfig := fs.String("kubeconfig", "", "kubeconfig (empty: in-cluster)")
	ns := fs.String("namespace", "physis-system", "namespace of the ConfigMaps principals and anchors")
	zonesFile := fs.String("zones", "", "GeoJSON zone outlines added to the built-in ones")
	minAnchors := fs.Int("min-anchors", 2, "distinct anchors required")
	maxAge := fs.Duration("max-age", time.Hour, "how long a measurement counts")
	asJSON := fs.Bool("json", false, "print the full verdicts as JSON")
	fs.Parse(args)
	c, err := kube.New(*kubeconfig)
	if err != nil {
		return err
	}
	zones, err := locate.LoadZones(*zonesFile)
	if err != nil {
		return err
	}
	ctx := context.Background()
	src := &locate.Source{C: c, Namespace: *ns, Zones: zones, Policy: locate.Policy{MinAnchors: *minAnchors, MaxAge: *maxAge}}
	anchors, bad, err := src.Anchors(ctx)
	if err != nil {
		return err
	}
	for _, b := range bad {
		fmt.Fprintln(os.Stderr, "ignored:", b)
	}
	subs, err := c.ListSubstrates(ctx)
	if err != nil {
		return err
	}
	atts, err := c.ListAttestations(ctx)
	if err != nil {
		return err
	}
	type row struct {
		Substrate    string         `json:"substrate"`
		Zone         string         `json:"zone"`
		Jurisdiction string         `json:"jurisdiction"`
		Verdict      locate.Verdict `json:"verdict"`
	}
	var rows []row
	for _, s := range subs {
		rec, ok := identity.RecordOf(s.Meta.Name, s.Spec, s.Status)
		if !ok || atts[s.Meta.Name] == nil {
			continue
		}
		rows = append(rows, row{s.Meta.Name, rec.Zone, rec.Jurisdiction, src.Judge(rec.ID, rec.Zone, atts[s.Meta.Name], anchors)})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Substrate < rows[j].Substrate })
	if *asJSON {
		e := json.NewEncoder(os.Stdout)
		e.SetIndent("", "  ")
		return e.Encode(rows)
	}
	fmt.Printf("%d anchors declared and verified\n", len(anchors))
	for _, r := range rows {
		v := r.Verdict
		fmt.Printf("%-20s %-4s %-4s %-13s confidence %.2f margin %4.0f km anchors %v\n", r.Substrate, r.Zone, r.Jurisdiction, v.Status, v.Confidence, v.MarginKm, v.Anchors)
		for _, d := range v.Discs {
			fmt.Printf("    disc %.3f,%.3f r=%.0f km\n", d.Center.Lat, d.Center.Lon, d.RadiusKm)
		}
		if len(v.Reasons) > 0 {
			fmt.Printf("    %s\n", v.Reasons[len(v.Reasons)-1])
		}
	}
	return nil
}
