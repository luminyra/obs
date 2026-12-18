package oteltrans

import (
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/luminyra/disc"
	"github.com/luminyra/obs/otelresil"
	"github.com/luminyra/obs/telemetry"
	"github.com/luminyra/resil"
	"github.com/luminyra/seal/workload"
	"github.com/luminyra/trans"
)

// HTTPConfig describes the HTTP calls a service makes to another one.
type HTTPConfig struct {
	// Name is the service called, such as "ward": the name its certificate
	// carries, the audience of its service tokens, and the name of the
	// dependency in the retry and breaker metrics.
	Name string
	// Target is "disc:///<service>", the service as Discoverer reports it,
	// or an origin such as "https://ward.example".
	Target string
	// Discoverer resolves a disc:/// Target.
	Discoverer disc.Discoverer
	// Identity, when set, calls with mutual TLS that checks the server is
	// Name, and sends service tokens for Name.
	Identity *workload.Identity
	// Timeout bounds each attempt. Zero means five seconds.
	Timeout time.Duration
	// Retry retries failed idempotent requests, and Breaker opens while
	// calls keep failing, as trans.ClientRetry and trans.ClientBreaker do.
	// Retry.Attempts of one disables retries.
	Retry   resil.Retry
	Breaker resil.BreakerConfig
	// Metrics records the retries and the breaker states. Nil records none.
	Metrics *otelresil.Metrics
}

// HTTPClient is a client for another service and the origin to put before
// the paths of its requests.
type HTTPClient struct {
	*http.Client
	// Origin is the origin of the service: Target, or for a disc:///
	// Target https://<Name>, or http://<Name> without an identity, whose
	// connections go to the instances that Discoverer reports.
	Origin string
	dialer *disc.Dialer
}

// Close stops following the instances of a disc:/// Target.
func (c *HTTPClient) Close() {
	if c.dialer != nil {
		c.dialer.Close()
	}
}

// NewHTTPClient returns a client whose requests get a client span that
// carries the trace, retries of idempotent requests, a circuit breaker and
// a deadline per attempt, outermost in that order, plus the identity's TLS
// and service token.
func NewHTTPClient(ins *telemetry.Instruments, cfg HTTPConfig) (*HTTPClient, error) {
	if cfg.Name == "" {
		return nil, errors.New("oteltrans: HTTPConfig.Name is required")
	}
	base := http.DefaultTransport.(*http.Transport).Clone()
	base.TLSClientConfig = cfg.Identity.ClientTLS(cfg.Name)
	c := &HTTPClient{}
	if service, ok := disc.Target(cfg.Target); ok {
		if cfg.Discoverer == nil {
			return nil, errors.New("oteltrans: a disc:/// target needs a Discoverer")
		}
		c.dialer = disc.NewDialer(cfg.Discoverer, service, disc.FollowConfig{})
		base.DialContext = c.dialer.DialContext
		c.Origin = "http://" + cfg.Name
		if cfg.Identity != nil {
			c.Origin = "https://" + cfg.Name
		}
	} else {
		u, err := url.Parse(cfg.Target)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.Path != "" && u.Path != "/" {
			return nil, errors.New("oteltrans: HTTPConfig.Target must be disc:///<service> or an origin")
		}
		c.Origin = u.Scheme + "://" + u.Host
	}
	retry, breaker := cfg.Retry, cfg.Breaker
	if cfg.Metrics != nil {
		retry = cfg.Metrics.Retry(cfg.Name, retry)
		breaker = cfg.Metrics.BreakerConfig(cfg.Name, breaker)
	}
	var policies []trans.ClientMiddleware
	if retry.Attempts != 1 {
		policies = append(policies, trans.ClientRetry(retry))
	}
	policies = append(policies, trans.ClientBreaker(breaker), trans.ClientTimeout(cfg.Timeout))
	rt := trans.ChainClient(cfg.Identity.Transport(base, cfg.Name), policies...)
	c.Client = &http.Client{
		Transport: ins.HTTPTransport(rt),
		// A service answers itself; it does not send callers elsewhere.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return c, nil
}
