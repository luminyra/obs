package otelresil

import (
	"context"
	"errors"
	"iter"
	"sync"
	"time"

	"github.com/luminyra/obs/telemetry"
	"github.com/luminyra/resil"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

const scope = "github.com/luminyra/obs/otelresil"

// Attribute keys of the metrics.
const (
	// PolicyKey is the name given to the method that observes a policy.
	PolicyKey = attribute.Key("resil.policy")
	// OutcomeKey is success, error, timeout, canceled or rejected on
	// resil.calls.
	OutcomeKey = attribute.Key("resil.outcome")
	// ReasonKey says why a call was rejected: open, full, limited,
	// overloaded, banned or other.
	ReasonKey = attribute.Key("resil.reason")
	// StateKey is closed, open or half-open on the breaker metrics.
	StateKey = attribute.Key("resil.breaker.state")
)

// Metrics records the metrics of resil policies with one meter. Create it
// with New. It is safe for concurrent use.
type Metrics struct {
	meter       metric.Meter
	calls       metric.Int64Counter
	transitions metric.Int64Counter
	retries     metric.Int64Counter
	ejections   metric.Int64Counter
	bans        metric.Int64Counter
	storeErrors metric.Int64Counter
	breakers    metric.Int64ObservableGauge
	limits      metric.Int64ObservableGauge
	inflight    metric.Int64ObservableGauge
	usage       metric.Float64ObservableGauge

	mu    sync.Mutex
	attrs map[attrKey][]metric.AddOption // cached attribute sets, so that recording does not allocate
	regs  map[regKey]metric.Registration // the callback observing each named policy

	// regMu serializes keyed registrations and Forget, so that the last
	// policy created under a name is the one observed. It is not mu: the
	// SDK may run callbacks, which take mu, while RegisterCallback waits.
	regMu sync.Mutex
}

type attrKey struct{ policy, outcome, reason, state string }

// regKey names the callback of one policy: a breaker, adaptive limiter or
// shedder may share a name.
type regKey struct{ kind, name string }

// New creates the instruments with the meter provider of ins. An
// instrument the provider refuses is reported to the OpenTelemetry error
// handler and records nothing, as with the other obs modules.
func New(ins *telemetry.Instruments) *Metrics {
	m := &Metrics{meter: ins.MeterProvider().Meter(scope), attrs: map[attrKey][]metric.AddOption{}, regs: map[regKey]metric.Registration{}}
	var errs []error
	counter := func(name, unit, desc string) metric.Int64Counter {
		c, err := m.meter.Int64Counter(name, metric.WithUnit(unit), metric.WithDescription(desc))
		errs = append(errs, err)
		return c
	}
	gauge := func(name, unit, desc string) metric.Int64ObservableGauge {
		g, err := m.meter.Int64ObservableGauge(name, metric.WithUnit(unit), metric.WithDescription(desc))
		errs = append(errs, err)
		return g
	}
	m.calls = counter("resil.calls", "{call}", "Calls through a guarded policy, by outcome and rejection reason.")
	m.transitions = counter("resil.breaker.transitions", "{transition}", "Breaker state changes, by the state entered.")
	m.retries = counter("resil.retries", "{retry}", "Attempts that failed and were retried.")
	m.ejections = counter("resil.outlier.ejections", "{ejection}", "Keys an outlier detector ejected.")
	m.bans = counter("resil.bans", "{ban}", "Bans started, including longer bans for repeat offenders.")
	m.storeErrors = counter("resil.store.errors", "{error}", "Errors from the store of a shared limiter or of bans.")
	m.breakers = gauge("resil.breaker.state", "{state}", "1 for the breaker's current state and 0 for the others.")
	m.limits = gauge("resil.adaptive.limit", "{call}", "The concurrency limit an adaptive limiter has found.")
	m.inflight = gauge("resil.adaptive.inflight", "{call}", "Calls holding a permit of an adaptive limiter.")
	var err error
	m.usage, err = m.meter.Float64ObservableGauge("resil.shedder.usage", metric.WithUnit("1"),
		metric.WithDescription("The smoothed CPU usage of the process that a shedder compares with its threshold."))
	if err := errors.Join(append(errs, err)...); err != nil {
		otel.Handle(err)
	}
	return m
}

// attrSet returns the cached attribute option for policy, outcome and reason,
// each of which may be empty.
func (m *Metrics) attrSet(policy, outcome, reason string) []metric.AddOption {
	k := attrKey{policy: policy, outcome: outcome, reason: reason}
	m.mu.Lock()
	defer m.mu.Unlock()
	if o, ok := m.attrs[k]; ok {
		return o
	}
	kvs := []attribute.KeyValue{PolicyKey.String(policy)}
	if outcome != "" {
		kvs = append(kvs, OutcomeKey.String(outcome))
	}
	if reason != "" {
		kvs = append(kvs, ReasonKey.String(reason))
	}
	o := []metric.AddOption{metric.WithAttributeSet(attribute.NewSet(kvs...))}
	m.attrs[k] = o
	return o
}

// Count records a call to the policy named policy that returned err in
// resil.calls, and returns err. Use it where Guard does not fit, such as
// for a KeyedLimiter, SharedLimiter or Bans, whose Do takes a key:
//
//	err := m.Count(ctx, "sends", limiter.Do(ctx, userID, send))
func (m *Metrics) Count(ctx context.Context, policy string, err error) error {
	outcome, reason := Classify(err)
	if m.calls != nil {
		m.calls.Add(ctx, 1, m.attrSet(policy, outcome, reason)...)
	}
	return err
}

// Classify returns the outcome and rejection reason that Count records for
// err: success, timeout (resil.ErrTimeout), canceled (context.Canceled),
// rejected with open, full, limited, overloaded, banned or other
// (resil.ErrRejected), or error.
func Classify(err error) (outcome, reason string) {
	switch {
	case err == nil:
		return "success", ""
	case errors.Is(err, resil.ErrOpen):
		return "rejected", "open"
	case errors.Is(err, resil.ErrFull):
		return "rejected", "full"
	case errors.Is(err, resil.ErrLimited):
		return "rejected", "limited"
	case errors.Is(err, resil.ErrOverloaded):
		return "rejected", "overloaded"
	case errors.Is(err, resil.ErrBanned):
		return "rejected", "banned"
	case errors.Is(err, resil.ErrRejected):
		return "rejected", "other"
	case errors.Is(err, resil.ErrTimeout):
		return "timeout", ""
	case errors.Is(err, context.Canceled):
		return "canceled", ""
	}
	return "error", ""
}

// Policy is what Guard wraps: any resil building block, or a composition
// of them, with a Do method that takes no key.
type Policy interface {
	Do(ctx context.Context, op func(context.Context) error) error
}

// Guarded is a policy whose calls are counted in resil.calls.
type Guarded struct {
	m      *Metrics
	name   string
	policy Policy
}

// Guard returns p with each call counted in resil.calls under name. The
// outcome is that of the whole policy: with a Retry around a Breaker, a call
// rejected on its last attempt counts as rejected.
func (m *Metrics) Guard(name string, p Policy) *Guarded {
	return &Guarded{m: m, name: name, policy: p}
}

// Do runs op through the policy and counts the outcome.
func (g *Guarded) Do(ctx context.Context, op func(context.Context) error) error {
	return g.m.Count(ctx, g.name, g.policy.Do(ctx, op))
}

// Get runs op through the policy, counts the outcome and returns op's value.
func (g *Guarded) Get[T any](ctx context.Context, op func(context.Context) (T, error)) (T, error) {
	var value T
	err := g.Do(ctx, func(ctx context.Context) error {
		v, err := op(ctx)
		if err == nil {
			value = v
		}
		return err
	})
	return value, err
}

// NewBreaker returns a breaker for cfg whose state changes are counted in
// resil.breaker.transitions and whose state is reported by
// resil.breaker.state. cfg.OnStateChange, if set, still runs. A later
// breaker with the same name replaces this one in resil.breaker.state, as
// when a configuration reloads; [Metrics.Forget] stops reporting it.
func (m *Metrics) NewBreaker(name string, cfg resil.BreakerConfig) (*resil.Breaker, error) {
	b, err := resil.NewBreaker(m.BreakerConfig(name, cfg))
	if err != nil {
		return nil, err
	}
	m.register(regKey{"breaker", name}, m.observeBreakers(func() iter.Seq2[string, *resil.Breaker] {
		return func(yield func(string, *resil.Breaker) bool) { yield(name, b) }
	}), m.breakers)
	return b, nil
}

// BreakerConfig returns cfg with each state change counted in
// resil.breaker.transitions under name. cfg.OnStateChange, if set, still
// runs. Use it with ObserveBreakers for breakers that come and go.
func (m *Metrics) BreakerConfig(name string, cfg resil.BreakerConfig) resil.BreakerConfig {
	next := cfg.OnStateChange
	cfg.OnStateChange = func(from, to resil.State) {
		if m.transitions != nil {
			m.transitions.Add(context.Background(), 1, m.stateSet(name, to)...)
		}
		if next != nil {
			next(from, to)
		}
	}
	return cfg
}

// breakerStates are the states resil.breaker.state reports, in order.
var breakerStates = []resil.State{resil.Closed, resil.Open, resil.HalfOpen}

// ObserveBreakers reports the state of the breakers that breakers yields,
// by name, in resil.breaker.state on each collection, until the provider
// shuts down. Use it where breakers come and go, such as per route of a
// gateway whose configuration reloads; give each breaker its own name.
func (m *Metrics) ObserveBreakers(breakers func() iter.Seq2[string, *resil.Breaker]) {
	m.register(regKey{}, m.observeBreakers(breakers), m.breakers)
}

func (m *Metrics) observeBreakers(breakers func() iter.Seq2[string, *resil.Breaker]) metric.Callback {
	return func(_ context.Context, o metric.Observer) error {
		for name, b := range breakers() {
			current := b.State()
			for _, st := range breakerStates {
				v := int64(0)
				if st == current {
					v = 1
				}
				o.ObserveInt64(m.breakers, v, metric.WithAttributeSet(
					attribute.NewSet(PolicyKey.String(name), StateKey.String(st.String()))))
			}
		}
		return nil
	}
}

func (m *Metrics) stateSet(name string, s resil.State) []metric.AddOption {
	k := attrKey{policy: name, state: s.String()}
	m.mu.Lock()
	defer m.mu.Unlock()
	if o, ok := m.attrs[k]; ok {
		return o
	}
	o := []metric.AddOption{metric.WithAttributeSet(attribute.NewSet(PolicyKey.String(name), StateKey.String(s.String())))}
	m.attrs[k] = o
	return o
}

// register adds an observation callback, reporting a failure to the
// OpenTelemetry error handler. A callback with a key replaces the one
// registered before with that key, so that a policy rebuilt on each
// configuration reload is observed once, and the one it replaces can be
// released.
func (m *Metrics) register(key regKey, f metric.Callback, instruments ...metric.Observable) {
	for _, i := range instruments {
		if i == nil {
			return // the instrument was refused; New reported it
		}
	}
	if key != (regKey{}) {
		m.regMu.Lock()
		defer m.regMu.Unlock()
	}
	reg, err := m.meter.RegisterCallback(f, instruments...)
	if err != nil {
		otel.Handle(err)
	}
	if key == (regKey{}) {
		return
	}
	m.mu.Lock()
	old := m.regs[key]
	if reg != nil {
		m.regs[key] = reg
	} else {
		delete(m.regs, key)
	}
	m.mu.Unlock()
	unregister(old)
}

// Forget stops reporting the breaker, adaptive limiter and shedder created
// with name by [Metrics.NewBreaker], [Metrics.NewAdaptiveLimiter] and
// [Metrics.NewShedder]. Call it when a configuration reload removes the
// policy; one created again with the same name replaces it without Forget.
func (m *Metrics) Forget(name string) {
	m.regMu.Lock()
	defer m.regMu.Unlock()
	m.mu.Lock()
	var old []metric.Registration
	for _, kind := range []string{"breaker", "adaptive", "shedder"} {
		if reg, ok := m.regs[regKey{kind, name}]; ok {
			old = append(old, reg)
			delete(m.regs, regKey{kind, name})
		}
	}
	m.mu.Unlock()
	for _, reg := range old {
		unregister(reg)
	}
}

func unregister(reg metric.Registration) {
	if reg == nil {
		return
	}
	if err := reg.Unregister(); err != nil {
		otel.Handle(err)
	}
}

// Retry returns r with each retry counted in resil.retries under name.
// r.OnRetry, if set, still runs.
func (m *Metrics) Retry(name string, r resil.Retry) resil.Retry {
	next := r.OnRetry
	r.OnRetry = func(attempt int, err error, wait time.Duration) {
		if m.retries != nil {
			m.retries.Add(context.Background(), 1, m.attrSet(name, "", "")...)
		}
		if next != nil {
			next(attempt, err, wait)
		}
	}
	return r
}

// NewAdaptiveLimiter returns an adaptive limiter for cfg whose limit and
// calls in flight are reported by resil.adaptive.limit and
// resil.adaptive.inflight. A later limiter with the same name replaces
// this one in the metrics; [Metrics.Forget] stops reporting it.
func (m *Metrics) NewAdaptiveLimiter(name string, cfg resil.AdaptiveLimiterConfig) (*resil.AdaptiveLimiter, error) {
	l, err := resil.NewAdaptiveLimiter(cfg)
	if err != nil {
		return nil, err
	}
	attrs := metric.WithAttributeSet(attribute.NewSet(PolicyKey.String(name)))
	m.register(regKey{"adaptive", name}, func(_ context.Context, o metric.Observer) error {
		o.ObserveInt64(m.limits, int64(l.Limit()), attrs)
		o.ObserveInt64(m.inflight, int64(l.Inflight()), attrs)
		return nil
	}, m.limits, m.inflight)
	return l, nil
}

// NewShedder returns a shedder for cfg whose CPU usage is reported by
// resil.shedder.usage. A later shedder with the same name replaces this
// one in the metric; [Metrics.Forget] stops reporting it.
func (m *Metrics) NewShedder(name string, cfg resil.ShedderConfig) (*resil.Shedder, error) {
	s, err := resil.NewShedder(cfg)
	if err != nil {
		return nil, err
	}
	attrs := metric.WithAttributeSet(attribute.NewSet(PolicyKey.String(name)))
	m.register(regKey{"shedder", name}, func(_ context.Context, o metric.Observer) error {
		o.ObserveFloat64(m.usage, s.Usage(), attrs)
		return nil
	}, m.usage)
	return s, nil
}

// OutlierConfig returns cfg with each ejection counted in
// resil.outlier.ejections under name. cfg.OnEject, if set, still runs.
// Ejections are counted per detector, not per key, which would add a time
// series for every endpoint.
func (m *Metrics) OutlierConfig[K comparable](name string, cfg resil.OutlierConfig[K]) resil.OutlierConfig[K] {
	next := cfg.OnEject
	cfg.OnEject = func(key K, d time.Duration) {
		if m.ejections != nil {
			m.ejections.Add(context.Background(), 1, m.attrSet(name, "", "")...)
		}
		if next != nil {
			next(key, d)
		}
	}
	return cfg
}

// BanConfig returns cfg with each ban counted in resil.bans and each store
// error in resil.store.errors under name. The hooks of cfg, if set, still
// run.
func (m *Metrics) BanConfig(name string, cfg resil.BanConfig) resil.BanConfig {
	onBan, onErr := cfg.OnBan, cfg.OnStoreError
	cfg.OnBan = func(key string, d time.Duration) {
		if m.bans != nil {
			m.bans.Add(context.Background(), 1, m.attrSet(name, "", "")...)
		}
		if onBan != nil {
			onBan(key, d)
		}
	}
	cfg.OnStoreError = m.storeError(name, onErr)
	return cfg
}

// SharedLimiterConfig returns cfg with each store error counted in
// resil.store.errors under name. cfg.OnStoreError, if set, still runs.
func (m *Metrics) SharedLimiterConfig(name string, cfg resil.SharedLimiterConfig) resil.SharedLimiterConfig {
	cfg.OnStoreError = m.storeError(name, cfg.OnStoreError)
	return cfg
}

func (m *Metrics) storeError(name string, next func(error)) func(error) {
	return func(err error) {
		if m.storeErrors != nil {
			m.storeErrors.Add(context.Background(), 1, m.attrSet(name, "", "")...)
		}
		if next != nil {
			next(err)
		}
	}
}
