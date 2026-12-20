package oteltrans

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/luminyra/disc"
	"github.com/luminyra/mint"
	"github.com/luminyra/obs/otelresil"
	"github.com/luminyra/obs/telemetry"
	"github.com/luminyra/resil"
	"github.com/luminyra/seal/workload"
	"github.com/luminyra/trans/rpc"
	"go.opentelemetry.io/otel/sdk/metric"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/peer"
)

// identities issues certificates of one authority for the services.
func identities(t *testing.T, services ...string) map[string]*workload.Identity {
	t.Helper()
	ca, err := mint.NewCA("test")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write := func(name string, data []byte) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	caFile := write("ca.pem", ca.PEM())
	ids := map[string]*workload.Identity{}
	for _, s := range services {
		pair, err := ca.Issue(mint.Leaf{Hosts: []string{s, workload.ID("test.internal", s)}, TTL: 90 * 24 * time.Hour})
		if err != nil {
			t.Fatal(err)
		}
		id, err := workload.New(workload.Config{
			Enabled: true, TrustDomain: "test.internal", ClientCerts: "require",
			CertFile: write(s+".pem", pair.Cert), KeyFile: write(s+"-key.pem", pair.Key), CAFile: caFile,
		}, s, nil)
		if err != nil {
			t.Fatal(err)
		}
		ids[s] = id
	}
	return ids
}

// A gRPC call with an identity uses mutual TLS that names both sides.
func TestClientIdentity(t *testing.T) {
	ids := identities(t, "ward", "bell")
	ins := telemetry.New(telemetry.WithMeterProvider(metric.NewMeterProvider()))
	var caller atomic.Value
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := grpc.NewServer(grpc.Creds(credentials.NewTLS(ids["ward"].ServerTLS())), grpc.UnaryInterceptor(
		func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
			ctx, err := ids["ward"].Authenticate(ctx, tlsState(ctx), "")
			if c, ok := workload.CallerOf(ctx); ok && err == nil {
				caller.Store(c.Service)
			}
			return h(ctx, req)
		}))
	healthpb.RegisterHealthServer(s, &health{})
	go s.Serve(lis)
	t.Cleanup(s.Stop)

	directory := disc.NewStatic(disc.Instance{Service: "ward", Addr: lis.Addr().String()})
	opts := Client(ins, ClientConfig{Name: "ward", Discoverer: directory, Identity: ids["bell"]})
	if opts.TLS == nil || len(opts.DialOptions) != 0 {
		t.Fatal("no TLS, or token credentials without a secret")
	}
	conn, err := rpc.Dial("disc:///ward", opts)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := healthpb.NewHealthClient(conn).Check(t.Context(), &healthpb.HealthCheckRequest{}); err != nil {
		t.Fatal(err)
	}
	if caller.Load() != "bell" {
		t.Fatal("caller", caller.Load())
	}
	// A client that expects another service refuses ward.
	wrong, _ := rpc.Dial("disc:///ward", Client(ins, ClientConfig{Name: "lark", Discoverer: directory, Identity: ids["bell"], Retry: resil.Retry{Attempts: 1}}))
	defer wrong.Close()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, err := healthpb.NewHealthClient(wrong).Check(ctx, &healthpb.HealthCheckRequest{}); err == nil {
		t.Fatal("ward was taken for lark")
	}
}

func TestHTTPClient(t *testing.T) {
	ids := identities(t, "coffer", "ward")
	ins := telemetry.New(telemetry.WithMeterProvider(metric.NewMeterProvider()))
	var calls atomic.Int32
	server := httptest.NewUnstartedServer(ids["coffer"].HTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, _ := workload.CallerOf(r.Context())
		if calls.Add(1) == 1 && r.Method == http.MethodGet {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		io.WriteString(w, c.Service+" "+r.Host)
	})))
	server.TLS = ids["coffer"].ServerTLS()
	server.StartTLS()
	defer server.Close()
	addr := strings.TrimPrefix(server.URL, "https://")

	metrics := otelresil.New(ins)
	client, err := NewHTTPClient(ins, HTTPConfig{
		Name: "coffer", Target: "disc:///coffer", Identity: ids["ward"], Metrics: metrics,
		Discoverer: disc.NewStatic(disc.Instance{Service: "coffer", Addr: addr}),
		Retry:      resil.Retry{Delay: time.Millisecond},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if client.Origin != "https://coffer" {
		t.Fatal(client.Origin)
	}
	res, err := client.Get(client.Origin + "/v1/credentials")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	// The 503 was retried; the caller is ward, proven by its certificate.
	if string(body) != "ward coffer" || calls.Load() != 2 {
		t.Fatal(string(body), calls.Load())
	}

	plain, err := NewHTTPClient(ins, HTTPConfig{Name: "coffer", Target: "https://coffer.example/", Retry: resil.Retry{Attempts: 1}})
	if err != nil || plain.Origin != "https://coffer.example" {
		t.Fatal(plain, err)
	}
	plain.Close()
	nameless, err := NewHTTPClient(ins, HTTPConfig{Name: "coffer", Target: "disc:///coffer", Discoverer: disc.NewStatic()})
	if err != nil || nameless.Origin != "http://coffer" {
		t.Fatal(err)
	}
	nameless.Close()
	for _, cfg := range []HTTPConfig{{Target: "https://x"}, {Name: "x", Target: "disc:///x"}, {Name: "x", Target: "ftp://x"}, {Name: "x", Target: "https://x/path"}} {
		if _, err := NewHTTPClient(ins, cfg); err == nil {
			t.Fatal("accepted", cfg)
		}
	}
	// A redirect is returned, not followed.
	redirect := httptest.NewServer(http.RedirectHandler("https://elsewhere.example/", http.StatusFound))
	defer redirect.Close()
	direct, _ := NewHTTPClient(ins, HTTPConfig{Name: "x", Target: redirect.URL})
	res, err = direct.Get(direct.Origin)
	if err != nil || res.StatusCode != http.StatusFound {
		t.Fatal(res, err)
	}
	res.Body.Close()
}

func tlsState(ctx context.Context) *tls.ConnectionState {
	p, ok := peer.FromContext(ctx)
	if !ok {
		return nil
	}
	info, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok {
		return nil
	}
	return &info.State
}

// An identity calls the service Name: without one the server check and the
// token audience would be empty.
func TestClientIdentityRequiresName(t *testing.T) {
	ids := identities(t, "bell")
	ins := telemetry.New()
	defer func() {
		if v := recover(); v == nil {
			t.Fatal("Client accepted an identity without a name")
		}
	}()
	Client(ins, ClientConfig{Identity: ids["bell"]})
}
