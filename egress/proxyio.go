package egress

import (
	"context"
	"sync/atomic"

	"github.com/getlantern/semconv"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// proxy.io measures throughput: every proxy in the fleet emits it, the
// telemetry pipeline forwards it to a datastore, and periodic reporting
// aggregates it into per-protocol totals there. Emitting it here is what
// makes Browsers Unbounded traffic exist in that pipeline at all.
//
// It deliberately coexists with ingress-bytes rather than replacing it:
// ingress-bytes keeps per-host identity (proxy.io has it stripped by the
// pipeline) and existing dashboards read it. proxy.io adds the transmit
// direction — the "bandwidth shared" number — which ingress-bytes never
// carried.
//
// Unlike every other instrument in this package, proxy.io is a
// synchronous counter, because the pipeline requires it to arrive as
// DELTA (see counterTemporality in metrics.go) and switching the
// Observable* instruments' temporality would silently change what their
// saved queries mean.

// proxyProtocol is the value downstream reporting surfaces as this
// traffic's protocol, on proxy.io and on proxy.activations alike.
// "unbounded" matches the service name and repo; change it only in
// concert with whoever reads those reports.
const proxyProtocol = "unbounded"

// proxyTrack is the proxy.track value on proxy.io and proxy.activations.
// Every other proxy reports the track it was deployed as; this traffic
// has no track, and without the attribute it shows up as an unlabeled
// series in per-track views and escapes track filters. It is constant,
// so it adds a column but no series.
const proxyTrack = "unbounded"

// proxyIOHandle wraps the counter interface so atomic.Pointer has a
// single concrete type to hold regardless of which implementation is
// installed.
type proxyIOHandle struct{ c metric.Int64Counter }

// proxyIOCounter is read on every WebSocket read and write, concurrent
// with the provider lifecycle in metrics.go tearing instruments down and
// rebuilding them. The other instrument globals get away with plain
// package variables because only the otel callback reads them; this one
// is read from the packet path, so it is an atomic.Pointer. nil until
// initMetrics installs it; addProxyIO drops measurements while nil.
// After the last listener closes, the pointer still holds the old
// provider's counter — Adds against a shut-down provider are discarded
// by the SDK, which is the behavior we want anyway.
var proxyIOCounter atomic.Pointer[proxyIOHandle]

// proxyIOSets carries one connection's pre-built attribute sets, one per
// direction. attribute.NewSet sorts and hashes, which is too much work per
// packet, so sets are built when a WebSocket arrives and again when its
// session is identified, never on the packet path.
type proxyIOSets struct {
	rx attribute.Set
	tx attribute.Set
}

// proxyIOSetsFor builds the attribute sets for a session relayed by a
// volunteer in donorCC, with client nil until the session is identified.
// The attributes here are the whole contract. Spellings are load-bearing
// (downstream storage and reporting match on them) and anything added
// multiplies series cardinality, so additions need the same scrutiny the
// freeze-report attributes got in metrics.go.
//
// Always: proxy.protocol, proxy.track, network.io.direction, and
// broflake.donor_country (the volunteer's country). Identified sessions
// add the client attributes every other proxy reports: client.device_id,
// client.platform, client.is_pro, client.version, and the client's own
// country on geo.country.iso_code when it sent one. client.device_id
// makes this one series per session, as every other proxy already is.
func proxyIOSetsFor(donorCC string, client *clientInfo) *proxyIOSets {
	set := func(direction string) attribute.Set {
		attrs := []attribute.KeyValue{
			semconv.ProxyProtocolKey.String(proxyProtocol),
			semconv.ProxyTrackKey.String(proxyTrack),
			semconv.BroflakeDonorCountryKey.String(donorCC),
			semconv.NetworkIODirectionKey.String(direction),
		}
		if client != nil {
			attrs = append(attrs,
				semconv.ClientDeviceIDKey.String(client.DeviceID),
				semconv.ClientPlatformKey.String(client.Platform),
				semconv.ClientIsProKey.Bool(client.IsPro),
				semconv.ClientVersionKey.String(client.Version),
			)
			if client.CountryCode != "" {
				attrs = append(attrs,
					semconv.GeoCountryISOCodeKey.String(client.CountryCode))
			}
		}
		return attribute.NewSet(attrs...)
	}
	return &proxyIOSets{rx: set("receive"), tx: set("transmit")}
}

// addProxyIO records n bytes against the installed proxy.io counter, or
// drops them if none is installed (tests constructing conns directly,
// and the window before initMetrics runs).
func addProxyIO(n int64, set attribute.Set) {
	h := proxyIOCounter.Load()
	if h == nil {
		return
	}
	h.c.Add(context.Background(), n, metric.WithAttributeSet(set))
}
