package oteldove

import (
	"context"

	"github.com/luminyra/obs/telemetry"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// Connection is a broker connection that reports whether it is up, as the
// *nats.Conn that dove's nats.Connect returns does.
type Connection interface{ IsConnected() bool }

// ObserveConnection records whether conn is up on each collection, as the
// gauge messaging.client.connected: 1 while connected and 0 while not. Alert
// on it in place of a readiness check for a service that works on without its
// broker, with its events in an outbox. system is the messaging.system
// attribute, such as "nats".
//
// A service with several connections to one system must tell them apart by an
// attribute in attrs, such as messaging.client.id with a name for each:
// connections with the same attributes share one series, which shows only one
// of them and hides the outage of the others.
//
// Call Unregister on the result when conn is closed before the meter
// provider.
func ObserveConnection(ins *telemetry.Instruments, system string, conn Connection, attrs ...attribute.KeyValue) (metric.Registration, error) {
	meter := ins.MeterProvider().Meter(doveScope)
	gauge, err := meter.Int64ObservableGauge("messaging.client.connected", metric.WithUnit("{connection}"),
		metric.WithDescription("Connections to the message broker that are up: 1 while connected, 0 while not."))
	if err != nil {
		return nil, err
	}
	set := metric.WithAttributeSet(attribute.NewSet(append([]attribute.KeyValue{attribute.String("messaging.system", system)}, attrs...)...))
	return meter.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		up := int64(0)
		if conn.IsConnected() {
			up = 1
		}
		o.ObserveInt64(gauge, up, set)
		return nil
	}, gauge)
}
