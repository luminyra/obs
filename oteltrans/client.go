package oteltrans

import (
	"time"

	"github.com/luminyra/disc"
	"github.com/luminyra/obs/otelresil"
	"github.com/luminyra/obs/telemetry"
	"github.com/luminyra/resil"
	"github.com/luminyra/seal/workload"
	"github.com/luminyra/trans/rpc"
	"github.com/luminyra/trans/rpc/mw"
	"google.golang.org/grpc"
	"google.golang.org/grpc/stats"
)

// ClientConfig describes the calls a service makes to another one.
type ClientConfig struct {
	// Name names the dependency in the retry and breaker metrics, such as
	// "ward". Empty uses "rpc". It is required with Identity, which checks
	// the server and asks for service tokens by it.
	Name string
	// Discoverer resolves disc:///name targets, such as the one that
	// github.com/luminyra/disc/consul.Join returns. Nil leaves only plain
	// gRPC targets such as host:port and dns:///host:port.
	Discoverer disc.Discoverer
	// Timeout is the deadline of a unary call whose context has none. Zero
	// means five seconds.
	Timeout time.Duration
	// Retry retries Unavailable failures of the methods that the contract
	// marks idempotent or free of side effects. The zero value makes three
	// attempts, waiting 100ms and then 200ms; Attempts of one disables it.
	Retry resil.Retry
	// Breaker opens per target and method while calls keep failing with
	// Internal, Unknown, DeadlineExceeded or Unavailable. The zero value opens
	// after five consecutive failures and probes again after a cooldown.
	Breaker resil.BreakerConfig
	// Metrics records the retries and the breaker states. Nil records none.
	Metrics *otelresil.Metrics
	// Identity, when set, calls as the service it names: with mutual TLS
	// that checks the server is the service Name, and with a service token
	// for Name when the identity has a ward secret. Nil calls without it.
	Identity *workload.Identity
}

// Client returns the options of a connection to another Luminyra service,
// for rpc.Dial or the Connect of a service's SDK, such as
// github.com/luminyra/ward/sdk/go. Every call gets a client span that continues
// the caller's trace and carries it to the server, a deadline when it has
// none, retries of idempotent methods and a circuit breaker, outermost in
// that order, so that the deadline bounds the retries and the breaker
// counts each attempt. A disc:///name target follows the instances that
// cfg.Discoverer reports, balanced round robin. With cfg.Identity the
// connection uses its TLS, so a service SDK's Connect keeps it unless told
// to connect insecurely.
//
// Client panics when cfg.Identity is set and cfg.Name is empty: the server
// would be checked only against the host dialed, and the service tokens
// would name no audience.
func Client(ins *telemetry.Instruments, cfg ClientConfig) rpc.ClientOptions {
	if cfg.Identity != nil && cfg.Name == "" {
		panic("oteltrans: ClientConfig.Name is required with an Identity")
	}
	name := cfg.Name
	if name == "" {
		name = "rpc"
	}
	retry, breaker := cfg.Retry, cfg.Breaker
	if cfg.Metrics != nil {
		retry = cfg.Metrics.Retry(name, retry)
		breaker = cfg.Metrics.BreakerConfig(name, breaker)
	}
	policies := []mw.Client{mw.Timeout(cfg.Timeout)}
	if retry.Attempts != 1 {
		policies = append(policies, mw.Retry(retry))
	}
	policies = append(policies, mw.Breaker(breaker))
	unary, stream := mw.ClientChain(policies...)
	opts := rpc.ClientOptions{
		Discoverer:         cfg.Discoverer,
		UnaryInterceptors:  unary,
		StreamInterceptors: stream,
		StatsHandlers:      []stats.Handler{ins.GRPCClientHandler()},
		TLS:                cfg.Identity.ClientTLS(cfg.Name),
	}
	if creds := cfg.Identity.Credentials(cfg.Name); creds != nil {
		opts.DialOptions = []grpc.DialOption{grpc.WithPerRPCCredentials(creds)}
	}
	return opts
}
