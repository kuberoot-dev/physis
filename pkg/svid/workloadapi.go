package svid

import (
	"context"
	"crypto/x509"
	"errors"
	"net"
	"os"

	"github.com/spiffe/go-spiffe/v2/proto/spiffe/workload"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// WorkloadAPI serves the X.509 part of the SPIFFE Workload API
// (FetchX509SVID, FetchX509Bundles) from a Source, on the protobuf
// definitions go-spiffe ships, so that SPIRE's clients, spiffe-helper and
// mesh proxies can read physis SVIDs as they read SPIRE's. JWT-SVIDs are
// not issued: those calls answer Unimplemented.
//
// SPIRE attests the calling process (its uid, pid, container) and gives
// it only the SVIDs registered for it. This server does not: whoever can
// open the socket gets every SVID the agent holds. The socket is created
// readable and writable by the agent's user only, so the attestation is
// the file's permissions, which is enough when the agent and its
// consumers share a pod or a user, and not enough to separate workloads
// on one host.
type WorkloadAPI struct {
	workload.UnimplementedSpiffeWorkloadAPIServer
	Source *Source
}

// The Workload API specification requires this header on every call, so
// that a browser or a stray HTTP client cannot reach the API by accident.
const securityHeader = "workload.spiffe.io"

func checkHeader(ctx context.Context) error {
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok || len(md.Get(securityHeader)) != 1 || md.Get(securityHeader)[0] != "true" {
		return status.Error(codes.InvalidArgument, "security header missing from request")
	}
	return nil
}

func concat(cs []*x509.Certificate) []byte {
	var b []byte
	for _, c := range cs {
		b = append(b, c.Raw...)
	}
	return b
}

func (w *WorkloadAPI) x509Response() (*workload.X509SVIDResponse, error) {
	b := w.Source.Bundle()
	vs := w.Source.SVIDs()
	if b == nil || len(vs) == 0 {
		return nil, status.Error(codes.PermissionDenied, "no identity issued")
	}
	resp := &workload.X509SVIDResponse{}
	for _, v := range vs {
		key, err := x509.MarshalPKCS8PrivateKey(v.PrivateKey)
		if err != nil {
			return nil, status.Error(codes.Internal, err.Error())
		}
		resp.Svids = append(resp.Svids, &workload.X509SVID{SpiffeId: v.ID.String(), X509Svid: concat(v.Certificates),
			X509SvidKey: key, Bundle: concat(b.X509Authorities())})
	}
	return resp, nil
}

// FetchX509SVID streams the SVIDs, the default first, and again after
// every rotation, until the caller goes away.
func (w *WorkloadAPI) FetchX509SVID(_ *workload.X509SVIDRequest, stream grpc.ServerStreamingServer[workload.X509SVIDResponse]) error {
	ctx := stream.Context()
	if err := checkHeader(ctx); err != nil {
		return err
	}
	c, stop := w.Source.Watch()
	defer stop()
	for {
		resp, err := w.x509Response()
		if err == nil {
			if err := stream.Send(resp); err != nil {
				return err
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-c:
		}
	}
}

// FetchX509Bundles streams the trust bundle by trust domain.
func (w *WorkloadAPI) FetchX509Bundles(_ *workload.X509BundlesRequest, stream grpc.ServerStreamingServer[workload.X509BundlesResponse]) error {
	ctx := stream.Context()
	if err := checkHeader(ctx); err != nil {
		return err
	}
	c, stop := w.Source.Watch()
	defer stop()
	for {
		if b := w.Source.Bundle(); b != nil {
			if err := stream.Send(&workload.X509BundlesResponse{Bundles: map[string][]byte{b.TrustDomain().IDString(): concat(b.X509Authorities())}}); err != nil {
				return err
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-c:
		}
	}
}

// ServeWorkloadAPI serves the Workload API on a unix socket at path,
// readable and writable by the owner only. Stop the returned server to
// close it.
func ServeWorkloadAPI(path string, src *Source) (*grpc.Server, error) {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return nil, err
	}
	s := grpc.NewServer()
	workload.RegisterSpiffeWorkloadAPIServer(s, &WorkloadAPI{Source: src})
	go s.Serve(ln)
	return s, nil
}
