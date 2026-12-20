package otelmoor

import (
	"context"
	"errors"
	"sync"

	"github.com/luminyra/moor"
	"github.com/luminyra/obs/telemetry"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

const scope = "github.com/luminyra/obs/otelmoor"

// Attribute keys of the metrics.
const (
	// TransportKey is the transport of the connection, such as ws or tcp.
	TransportKey = attribute.Key("moor.transport")
	// PlatformKey is the client platform from the connection's identity,
	// limited to Config.Platforms.
	PlatformKey = attribute.Key("moor.platform")
	// EventKey is the event kind: connected, disconnected, refused,
	// overflow or refresh-failed.
	EventKey = attribute.Key("moor.event")
	// ReasonKey is the close reason, such as normal or unauthorized.
	ReasonKey = attribute.Key("moor.close.reason")
)

// Config configures the metrics.
type Config struct {
	// Platforms are the Identity.Platform values that label
	// moor.connections, such as ios, android and web. A connection from
	// another platform counts as "other", and one without a platform as
	// "unknown", which keeps the number of time series bounded whatever
	// clients claim. Nil leaves the platform out.
	Platforms []string
	// Stats, when set, reports connections still authenticating as
	// moor.connections.pending, usually the server's Stats method.
	Stats func() moor.Stats
}

// Metrics records a moor server's events. Create it with New and pass its
// Observe method to the server. It is safe for concurrent use.
type Metrics struct {
	platforms map[string]bool
	events    metric.Int64Counter
	duration  metric.Float64Histogram
	dropped   metric.Int64Counter

	mu    sync.Mutex
	conns map[connKey]int64
	attrs map[eventKey]opts // cached, so that recording does not allocate
}

type connKey struct{ transport, platform string }

// opts are the options of one attribute set, for counters and histograms.
type opts struct {
	add    []metric.AddOption
	record []metric.RecordOption
}

func newOpts(kvs ...attribute.KeyValue) opts {
	o := metric.WithAttributeSet(attribute.NewSet(kvs...))
	return opts{add: []metric.AddOption{o}, record: []metric.RecordOption{o}}
}

type eventKey struct {
	kind      moor.EventKind
	reason    moor.Reason
	transport string
}

// New creates the instruments with the meter provider of ins:
//
//	moor.connections          {connection}  gauge, by moor.transport and, with Config.Platforms, moor.platform
//	moor.connections.pending  {connection}  gauge, with Config.Stats
//	moor.connection.duration  s             histogram of ended connections, by moor.transport and moor.close.reason
//	moor.connection.events    {event}       counter, by moor.event, moor.close.reason and moor.transport
//	moor.messages.dropped     {message}     counter of cross-node messages the inbox dropped
//
// An instrument the provider refuses is reported to the OpenTelemetry
// error handler and records nothing.
func New(ins *telemetry.Instruments, cfg Config) *Metrics {
	meter := ins.MeterProvider().Meter(scope)
	m := &Metrics{conns: map[connKey]int64{}, attrs: map[eventKey]opts{}}
	if cfg.Platforms != nil {
		m.platforms = make(map[string]bool, len(cfg.Platforms))
		for _, p := range cfg.Platforms {
			m.platforms[p] = true
		}
	}
	var errs []error
	var err error
	m.events, err = meter.Int64Counter("moor.connection.events", metric.WithUnit("{event}"),
		metric.WithDescription("Connections admitted, ended, refused or closed for overflow, and failed refreshes."))
	errs = append(errs, err)
	m.duration, err = meter.Float64Histogram("moor.connection.duration", metric.WithUnit("s"),
		metric.WithDescription("How long admitted connections lasted."),
		metric.WithExplicitBucketBoundaries(1, 5, 30, 60, 300, 900, 1800, 3600, 7200, 14400, 43200, 86400))
	errs = append(errs, err)
	m.dropped, err = meter.Int64Counter("moor.messages.dropped", metric.WithUnit("{message}"),
		metric.WithDescription("Cross-node messages that the node's inbox dropped because it fell behind."))
	errs = append(errs, err)
	// Each gauge that the provider accepts is observed, also when another
	// instrument was refused.
	var observables []metric.Observable
	conns, err := meter.Int64ObservableGauge("moor.connections", metric.WithUnit("{connection}"),
		metric.WithDescription("Admitted connections."))
	errs = append(errs, err)
	countConns := err == nil
	if countConns {
		observables = append(observables, conns)
	}
	var pending metric.Int64ObservableGauge
	countPending := false
	if cfg.Stats != nil {
		pending, err = meter.Int64ObservableGauge("moor.connections.pending", metric.WithUnit("{connection}"),
			metric.WithDescription("Connections still authenticating."))
		errs = append(errs, err)
		if countPending = err == nil; countPending {
			observables = append(observables, pending)
		}
	}
	if err := errors.Join(errs...); err != nil {
		otel.Handle(err)
	}
	if len(observables) == 0 {
		return m
	}
	_, err = meter.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		if countConns {
			m.mu.Lock()
			for k, n := range m.conns {
				attrs := []attribute.KeyValue{TransportKey.String(k.transport)}
				if m.platforms != nil {
					attrs = append(attrs, PlatformKey.String(k.platform))
				}
				o.ObserveInt64(conns, n, metric.WithAttributes(attrs...))
			}
			m.mu.Unlock()
		}
		if countPending {
			o.ObserveInt64(pending, int64(cfg.Stats().Pending))
		}
		return nil
	}, observables...)
	if err != nil {
		otel.Handle(err)
	}
	return m
}

// platform returns the label for an identity's platform.
func (m *Metrics) platform(p string) string {
	switch {
	case m.platforms == nil:
		return ""
	case p == "":
		return "unknown"
	case m.platforms[p]:
		return p
	}
	return "other"
}

// Observe records e. Pass it as moor's Server.Observe, or call it from that
// function.
func (m *Metrics) Observe(e moor.Event) {
	ctx := context.Background()
	switch e.Kind {
	case moor.Dropped:
		if m.dropped != nil {
			m.dropped.Add(ctx, int64(e.Count))
		}
		return
	case moor.Connected, moor.Disconnected:
		k := connKey{e.Transport, m.platform(e.Identity.Platform)}
		m.mu.Lock()
		if e.Kind == moor.Connected {
			m.conns[k]++
		} else if m.conns[k]--; m.conns[k] <= 0 {
			delete(m.conns, k) // a transport and platform with no connections reports none
		}
		m.mu.Unlock()
	}
	if m.events != nil {
		m.events.Add(ctx, 1, m.attrSet(e).add...)
	}
	if e.Kind == moor.Disconnected && m.duration != nil {
		m.duration.Record(ctx, e.Duration.Seconds(), m.durationSet(e).record...)
	}
}

func (m *Metrics) attrSet(e moor.Event) opts {
	k := eventKey{e.Kind, e.Reason, e.Transport}
	m.mu.Lock()
	defer m.mu.Unlock()
	if o, ok := m.attrs[k]; ok {
		return o
	}
	kvs := []attribute.KeyValue{EventKey.String(e.Kind.String()), TransportKey.String(e.Transport)}
	if e.Kind != moor.Connected {
		kvs = append(kvs, ReasonKey.String(e.Reason.String()))
	}
	o := newOpts(kvs...)
	m.attrs[k] = o
	return o
}

// durationSet returns the attributes of moor.connection.duration, which
// leave out the event kind.
func (m *Metrics) durationSet(e moor.Event) opts {
	k := eventKey{0, e.Reason, e.Transport}
	m.mu.Lock()
	defer m.mu.Unlock()
	if o, ok := m.attrs[k]; ok {
		return o
	}
	o := newOpts(TransportKey.String(e.Transport), ReasonKey.String(e.Reason.String()))
	m.attrs[k] = o
	return o
}
