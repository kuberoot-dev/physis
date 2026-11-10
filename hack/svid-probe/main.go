// Command svid-probe is a SPIFFE workload with no knowledge of physis, for
// the stands: it asks a Workload API socket for its X.509-SVIDs and the
// trust bundle with go-spiffe's client and prints them, and with -connect
// it uses the first SVID as a mesh client would (go-spiffe's tlsconfig) to
// fetch an object from a physis agent's SVID listener (-listen-svid).
//
//	svid-probe -socket /state/workload.sock
//	svid-probe -socket /state/workload.sock -connect 10.0.0.7:7444 \
//	    -server-id spiffe://physis.local/substrate/<addr> -object dataset.bin
package main

import (
	"context"
	"crypto/sha256"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"time"

	"github.com/spiffe/go-spiffe/v2/spiffeid"
	"github.com/spiffe/go-spiffe/v2/spiffetls/tlsconfig"
	"github.com/spiffe/go-spiffe/v2/workloadapi"
)

func main() {
	socket := flag.String("socket", "/state/workload.sock", "Workload API socket")
	connect := flag.String("connect", "", "host:port of an SVID listener to fetch from")
	serverID := flag.String("server-id", "", "SPIFFE ID the server must present")
	object := flag.String("object", "", "object name to fetch")
	flag.Parse()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	addr := workloadapi.WithAddr("unix://" + *socket)
	svids, err := workloadapi.FetchX509SVIDs(ctx, addr)
	if err != nil {
		log.Fatalf("FetchX509SVIDs: %v", err)
	}
	for _, s := range svids {
		c := s.Certificates[0]
		fmt.Printf("svid %s serial %x notBefore %s notAfter %s issuer %q chain %d\n", s.ID, c.SerialNumber, c.NotBefore.Format(time.RFC3339), c.NotAfter.Format(time.RFC3339), c.Issuer.String(), len(s.Certificates))
	}
	bundles, err := workloadapi.FetchX509Bundles(ctx, addr)
	if err != nil {
		log.Fatalf("FetchX509Bundles: %v", err)
	}
	for _, b := range bundles.Bundles() {
		fmt.Printf("bundle %s authorities %d\n", b.TrustDomain(), len(b.X509Authorities()))
	}
	if *connect == "" {
		return
	}
	sid, err := spiffeid.FromString(*serverID)
	if err != nil {
		log.Fatal(err)
	}
	src, err := workloadapi.NewX509Source(ctx, workloadapi.WithClientOptions(addr))
	if err != nil {
		log.Fatal(err)
	}
	defer src.Close()
	hc := &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{TLSClientConfig: tlsconfig.MTLSClientConfig(src, src, tlsconfig.AuthorizeID(sid))}}
	resp, err := hc.Get("https://" + *connect + "/physis/v1/objects/" + *object)
	if err != nil {
		fmt.Printf("fetch %s from %s as %s: %v\n", *object, *serverID, svids[0].ID, err)
		return
	}
	defer resp.Body.Close()
	h := sha256.New()
	n, _ := io.Copy(h, resp.Body)
	fmt.Printf("fetch %s from %s as %s: %s, %d bytes, sha256:%x\n", *object, *serverID, svids[0].ID, resp.Status, n, h.Sum(nil))
}
