// Command physis-submit signs work the way a person or a delegated agent
// submits it (docs/network.md, "Workload and mandate identities"), so that
// signed problems can be made without writing Go.
//
//	physis-submit keygen -out anna.key
//	    makes an Ed25519 key and prints its public key (hex) and its
//	    identity address (physis:...).
//	physis-submit mandate -key anna.key -principal anna -namespace team-a \
//	    -name anna [-delegate physis:...[=name]]... [-valid 168h] [-zones FR,DE] \
//	    [-joules-per-day n] [-eur-per-day n] [-gco2-per-day n] \
//	    [-autonomy manual|augmented|directed] [-approve-above joules] [-kubeconfig k]
//	    signs a mandate; with -kubeconfig it is created (or replaced) in the
//	    namespace, otherwise printed as JSON.
//	physis-submit sign -key bot.key -f problem.yaml [-kubeconfig k]
//	    signs the problem under the mandate it names, read from the API so
//	    that the signature is over the mandate as stored, and creates it;
//	    without -kubeconfig the mandate is read from -mandate-file and the
//	    signed problem is printed.
//	physis-submit verify -receipt receipt.json
//	    checks offline that the receipt's submission signature is the
//	    submitter's over the receipt's workload identity (a Receipt object
//	    or its spec, JSON).
package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"

	"github.com/kuberoot-dev/physis/pkg/identity"
	"github.com/kuberoot-dev/physis/pkg/kube"
	"github.com/kuberoot-dev/physis/pkg/mandate"
	"github.com/kuberoot-dev/physis/pkg/receipt"
	"github.com/kuberoot-dev/physis/pkg/submit"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	switch os.Args[1] {
	case "keygen":
		err = keygen(os.Args[2:])
	case "mandate":
		err = makeMandate(os.Args[2:])
	case "sign":
		err = sign(os.Args[2:])
	case "verify":
		err = verify(os.Args[2:])
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "physis-submit:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: physis-submit keygen|mandate|sign|verify [flags] (see -h of each)")
	os.Exit(2)
}

func keygen(args []string) error {
	fs := flag.NewFlagSet("keygen", flag.ExitOnError)
	out := fs.String("out", "submitter.key", "file for the key's seed (hex)")
	fs.Parse(args)
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	if err := os.WriteFile(*out, []byte(hex.EncodeToString(priv.Seed())+"\n"), 0o600); err != nil {
		return err
	}
	fmt.Println(hex.EncodeToString(pub), identity.Of(priv))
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

type delegates []mandate.Delegate

func (d *delegates) String() string { return fmt.Sprint(*d) }
func (d *delegates) Set(v string) error {
	id, name, _ := strings.Cut(v, "=")
	if _, err := identity.Parse(id); err != nil {
		return err
	}
	*d = append(*d, mandate.Delegate{Identity: id, Name: name})
	return nil
}

func makeMandate(args []string) error {
	fs := flag.NewFlagSet("mandate", flag.ExitOnError)
	keyFile := fs.String("key", "", "the person's key (from keygen)")
	principal := fs.String("principal", "", "the person's name, as in the ConfigMap principals")
	ns := fs.String("namespace", "default", "the namespace the mandate covers")
	name := fs.String("name", "", "the Mandate object's name (default: the principal)")
	valid := fs.Duration("valid", 7*24*time.Hour, "how long the mandate holds")
	autonomy := fs.String("autonomy", string(mandate.Directed), "manual, augmented or directed")
	zones := fs.String("zones", "", "the zones work may run in, separated by commas (empty: any)")
	joules := fs.Float64("joules-per-day", 0, "daily budget of energy, J (0: no cap)")
	eur := fs.Float64("eur-per-day", 0, "daily budget of money, EUR (0: no cap)")
	gco2 := fs.Float64("gco2-per-day", 0, "daily budget of emissions, gCO2e (0: no cap)")
	approve := fs.Float64("approve-above", 0, "with -autonomy augmented: plans above this many joules wait for a person")
	kubeconfig := fs.String("kubeconfig", "", "create the mandate in this cluster (empty: print it)")
	var ds delegates
	fs.Var(&ds, "delegate", "a delegate's identity, physis:...[=name] (repeatable)")
	fs.Parse(args)
	if *principal == "" || *keyFile == "" {
		return errors.New("mandate needs -key and -principal")
	}
	if *name == "" {
		*name = *principal
	}
	k, err := readKey(*keyFile)
	if err != nil {
		return err
	}
	now := time.Now().UTC().Truncate(time.Second)
	m := mandate.Mandate{Principal: *principal, Namespace: *ns, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(*valid),
		Autonomy: mandate.Autonomy(*autonomy), Delegates: ds, JoulesPerDay: *joules, EURPerDay: *eur, GCO2PerDay: *gco2, ApproveAbove: *approve}
	if *zones != "" {
		m.Zones = strings.Split(*zones, ",")
	}
	m.Sign(k)
	o := &kube.Object[mandate.Mandate, struct{}]{Meta: metav1.ObjectMeta{Name: *name, Namespace: *ns}, Spec: m}
	u, err := kube.Encode("Mandate", o)
	if err != nil {
		return err
	}
	if *kubeconfig == "" {
		b, _ := json.Marshal(u.Object)
		fmt.Println(string(b))
		return nil
	}
	c, err := kube.New(*kubeconfig)
	if err != nil {
		return err
	}
	ctx := context.Background()
	r := c.D.Resource(kube.Mandates).Namespace(*ns)
	if _, err := r.Create(ctx, u, metav1.CreateOptions{}); apierrors.IsAlreadyExists(err) {
		cur, gerr := r.Get(ctx, *name, metav1.GetOptions{})
		if gerr != nil {
			return gerr
		}
		u.SetResourceVersion(cur.GetResourceVersion())
		_, err = r.Update(ctx, u, metav1.UpdateOptions{})
		if err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	fmt.Println(*ns+"/"+*name, m.ID())
	return nil
}

func sign(args []string) error {
	fs := flag.NewFlagSet("sign", flag.ExitOnError)
	keyFile := fs.String("key", "", "the signer's key: the principal's or a delegate's")
	file := fs.String("f", "", "the Problem, YAML or JSON")
	mandateFile := fs.String("mandate-file", "", "without -kubeconfig: the Mandate object, JSON")
	kubeconfig := fs.String("kubeconfig", "", "read the mandate from and create the problem in this cluster")
	fs.Parse(args)
	k, err := readKey(*keyFile)
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(*file)
	if err != nil {
		return err
	}
	j, err := yaml.YAMLToJSON(raw)
	if err != nil {
		return err
	}
	p := &kube.Problem{}
	if err := json.Unmarshal(j, p); err != nil {
		return err
	}
	if p.Meta.Namespace == "" {
		p.Meta.Namespace = "default"
	}
	if p.Spec.Mandate == "" {
		return errors.New("the problem names no mandate (spec.mandate)")
	}
	ctx := context.Background()
	var c *kube.Client
	var mu []byte
	if *kubeconfig != "" {
		if c, err = kube.New(*kubeconfig); err != nil {
			return err
		}
		u, err := c.D.Resource(kube.Mandates).Namespace(p.Meta.Namespace).Get(ctx, p.Spec.Mandate, metav1.GetOptions{})
		if err != nil {
			return err
		}
		mu, _ = json.Marshal(u.Object)
	} else if mu, err = os.ReadFile(*mandateFile); err != nil {
		return err
	}
	var mo kube.Object[mandate.Mandate, struct{}]
	if err := json.Unmarshal(mu, &mo); err != nil {
		return err
	}
	if err := submit.Sign(k, p.Meta.Namespace, &p.Spec, &mo.Spec); err != nil {
		return err
	}
	w, _ := submit.WorkloadID(p.Meta.Namespace, &p.Spec, mo.Spec.ID())
	if c == nil {
		u, err := kube.Encode("Problem", p)
		if err != nil {
			return err
		}
		b, _ := json.Marshal(u.Object)
		fmt.Println(string(b))
		return nil
	}
	if _, err := c.CreateProblem(ctx, p); err != nil {
		return err
	}
	fmt.Println(p.Meta.Namespace+"/"+p.Meta.Name, w, "signed by", p.Spec.Submission.Signer)
	return nil
}

func verify(args []string) error {
	fs := flag.NewFlagSet("verify", flag.ExitOnError)
	file := fs.String("receipt", "", "the receipt, JSON: a Receipt object or its spec")
	key := fs.String("key", "", "the substrate's published key (hex, its status.publicKey): check the substrate's signature over the receipt against it")
	fs.Parse(args)
	b, err := os.ReadFile(*file)
	if err != nil {
		return err
	}
	var obj struct {
		Spec *receipt.Receipt `json:"spec"`
	}
	r := &receipt.Receipt{}
	if json.Unmarshal(b, &obj) == nil && obj.Spec != nil {
		r = obj.Spec
	} else if err := json.Unmarshal(b, r); err != nil {
		return err
	}
	if *key != "" {
		if err := receipt.Verify(r, *key); err != nil {
			return fmt.Errorf("%s: %w", r.Problem, err)
		}
		fmt.Printf("%s: receipt %d of substrate %s: signed by its key %s..., signature verifies\n", r.Problem, r.Seq, r.Substrate, (*key)[:12])
		if r.Workload == "" {
			return nil
		}
	}
	if r.Workload == "" {
		return errors.New("the receipt records no signed submission")
	}
	if err := submit.VerifySignature(r.Workload, r.Submitter, r.SubmissionSignature); err != nil {
		return fmt.Errorf("%s: %w", r.Problem, err)
	}
	fmt.Printf("%s: %s was asked for by %s under %s: signature verifies\n", r.Problem, r.Workload, r.Submitter, r.MandateID)
	return nil
}
