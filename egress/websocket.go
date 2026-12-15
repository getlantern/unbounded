package egress

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/getlantern/broflake/common"
)

// errorlessWebSocketPacketConn adapts a websocket.Conn for use as a net.PacketConn, and it performs
// one additional trick: if its underlying websocket.Conn is closed such that reads and writes
// return errors, it will intercept and hide those errors from the caller. The purpose of this
// functionality is to enable QUIC connection migration from WebSocket A to B, when B is not yet
// known at the moment that A disconnects. Put another way: if you establish a QUIC connection over
// an errorlessWebSocketPacketConn, the underlying WebSocket can disconnect and go away, but your
// QUIC connection will not close, because its transport sneakily hides the read and write errors.
// This gives you an opportunity to migrate your QUIC connection to a new errorlessWebSocketPacketConn
// at some point in the future. Intercepted *read* errors are sent over the readError channel.
// Currently, intercepted *write* errors are simply discarded.
type errorlessWebSocketPacketConn struct {
	w         *websocket.Conn
	addr      net.Addr
	keepalive time.Duration
	tcpAddr   *net.TCPAddr
	readError chan error

	// stats accumulates this connection's bytes against its donor country. It is
	// a pointer so the read path does a single atomic add against memory it
	// already holds, rather than hashing a map key per packet. Methods on this
	// type use value receivers, so mutable per-session state must be behind a
	// pointer to be shared with the handler.
	stats *countryStats
	// sessionBytes is the handler's per-session byte counter, reported on the
	// session span. Separate from stats.ingressBytes, which the otel callback
	// resets every interval.
	sessionBytes *int64
	// keepaliveFailed is set when a keepalive ping goes unanswered, which is the
	// signature of a wedged peer rather than one that disconnected. The handler
	// reports it as the session's teardown reason.
	keepaliveFailed *atomic.Bool
	// ioSets holds this connection's pre-built proxy.io attribute sets.
	// nil when the conn is constructed outside handleWebsocket (tests),
	// in which case no proxy.io measurements are recorded — the same
	// convention as stats and sessionBytes above. A pointer because the
	// consumer session swaps in identified sets once a stream says who
	// the client is.
	ioSets *atomic.Pointer[proxyIOSets]
	// frameV1 is set once the consumer on the far end of this WebSocket has said, in a control
	// frame, that it reads FrameV1 packet frames; until then packets go as JSON, which every
	// consumer reads. nil, as in tests that construct this type directly, means JSON.
	frameV1 *atomic.Bool
}

// frameBufs holds buffers for FrameV1 packet frames, which a WebSocket write has finished with
// by the time it returns.
var frameBufs = sync.Pool{New: func() any { b := make([]byte, 0, 2048); return &b }}

func (q errorlessWebSocketPacketConn) ReadFrom(p []byte) (n int, addr net.Addr, err error) {
	for {
		b := q.readMessage()
		// A consumer's control frame says what it reads; it isn't a QUIC packet.
		c, isControl, err := common.ParseControlFrame(b)
		if !isControl {
			// quic-go slices its buffer to the count returned, so a message
			// longer than p would panic it. No real packet is that long.
			if len(b) > len(p) {
				slog.Debug("Dropped a message larger than a QUIC packet", "addr", q.addr, "size", len(b), "max", len(p))
				continue
			}
			return q.deliver(p, b)
		}
		if err != nil {
			slog.Debug("Unreadable control frame", "addr", q.addr, "error", err)
			continue
		}
		if c.Capabilities&common.CapFrameV1 != 0 && q.frameV1 != nil && !q.frameV1.Swap(true) {
			slog.Debug("Consumer reads binary packet frames", "addr", q.addr)
		}
	}
}

// readMessage reads the next WebSocket message, keeping the WebSocket alive while it waits. A
// read error ends the calling goroutine (see below).
func (q errorlessWebSocketPacketConn) readMessage() []byte {
	// TODO: The channel and goroutine we fire off here are used to implement serverside keepalive.
	// For as long as we're reading from this WebSocket, if we haven't received any readable data for
	// a while, we send a ping. Keepalive is only desirable to prevent lots of disconnections
	// and reconnections on idle WebSockets, and so it's worth asking whether the cycles added by this
	// keepalive logic are worth the overhead we're saving in reduced discon/recon loops. Ultimately,
	// we'd rather implement keepalive on the client side, but that's a much bigger lift. See:
	// https://github.com/getlantern/broflake/issues/127
	readDone := make(chan struct{})

	go func() {
		for {
			select {
			case <-time.After(q.keepalive):
				slog.Debug("PING", "addr", q.addr)
				// Bound the ping and record its failure. coder/websocket's Ping
				// waits for the matching pong, so with the previous
				// context.Background() a peer that stops answering — the exact
				// signature of a frozen browser widget — wedged this goroutine
				// forever and discarded the error, making a freeze invisible.
				// A timed-out ping is a *positive* freeze signal, as opposed to
				// the mere absence of traffic, which is indistinguishable from a
				// user closing the tab.
				pingCtx, cancel := context.WithTimeout(context.Background(), q.keepalive)
				err := q.w.Ping(pingCtx)
				cancel()
				if err != nil {
					if q.keepaliveFailed != nil {
						q.keepaliveFailed.Store(true)
					}
					slog.Debug("PING failed", "addr", q.addr, "error", err)
					// The read below will fail once the peer is gone; leave
					// teardown to it rather than racing it from here.
				}
			case <-readDone:
				return
			}
		}
	}()

	_, b, err := q.w.Read(context.Background())
	readDone <- struct{}{}

	// Intercept and hide errors from the caller
	// TODO: be more specific about which error(s) to hide?
	if err != nil {
		select {
		case q.readError <- err:
		default:
		}

		// XXX nelson 08/18/2025: This code path remains the source of much confusion. Let me unpack
		// some observations that led us to to the present behavior. First, we observed that if you
		// never return an error from ReadFrom, then quic-go will continue to call ReadFrom on old
		// transports forever -- even if you've switched to a new path *and* closed the old paths, and
		// even if the QUIC connection is *closed completely!* Yes, you read that correctly: when we
		// close a QUIC connection, we discover that some internal process of quic-go is still calling
		// ReadFrom on all of its historical transports, presumably because we never returned an error.
		// However, we never found a way to return an error that worked. We attempted a design wherein
		// ReadFrom would, upon intercepting the first error, block until someone called Close() on the
		// errorlessWebSocketPacketConn, at which point it would return an error of our own choosing. But
		// we discovered that an error returned by transport A is received by the AcceptStream handler
		// of transport B, even after we'd migrated from A to B -- and that an error returned by
		// transport A puts the entire connection in a permanently bad state -- you can no longer call
		// AcceptStream on the connection, as it will forever return a "transport closed" error. So we
		// find ourselves in a pickle: if we do return an error, we bork the connection, and if we don't
		// return an error, we seem to never release the resource. Examining the call stack before the
		// infinite calls to ReadFrom, it looks like runtime.Goexit was implicated, and thus:
		runtime.Goexit()
	}
	return b
}

// deliver copies the QUIC packet b into p and accounts for it. b must fit in p.
func (q errorlessWebSocketPacketConn) deliver(p, b []byte) (int, net.Addr, error) {
	n := copy(p, b)
	// Attribute bytes to this connection's donor country and to its session.
	// Both are nil-checked because migration_test and other callers construct
	// this type directly without the instrumentation fields.
	//
	// The former global nIngressBytes add is gone: ingress-bytes is now observed
	// from the per-country blocks, so incrementing a global nothing reads would
	// be a pointless atomic on the hot read path.
	if q.stats != nil {
		atomic.AddInt64(&q.stats.ingressBytes, int64(len(b)))
	}
	if q.sessionBytes != nil {
		atomic.AddInt64(q.sessionBytes, int64(len(b)))
	}
	if sets := q.proxyIOSets(); sets != nil {
		addProxyIO(int64(len(b)), sets.rx)
	}
	return n, q.tcpAddr, nil
}

func (q errorlessWebSocketPacketConn) WriteTo(p []byte, addr net.Addr) (n int, err error) {
	var b []byte
	if q.frameV1 != nil && q.frameV1.Load() {
		buf := frameBufs.Get().(*[]byte)
		defer frameBufs.Put(buf)
		*buf = common.AppendPacketFrame((*buf)[:0], q.addr.String(), p)
		b = *buf
	} else {
		b, err = json.Marshal(common.UnboundedPacket{SourceAddr: q.addr.String(), Payload: p})
	}
	if err != nil {
		// XXX: it's not clear what the desired behavior is here. Sure, this is an "errorless" PacketConn,
		// but we really only intended to hide errors related to *transport failure* from the caller...
		// *not* serialization errors like this. The right thing is probably to be more specific about
		// which errors to hide, per the comment below. But since we haven't implemented that yet, we'll
		// just hide this error too! I hope you're reading the logs...
		slog.Debug("WriteTo JSON marshaling error, hidden from caller", "error", err)
		return len(p), nil
	}

	err = q.w.Write(context.Background(), websocket.MessageBinary, b)

	// Counted only on a successful write, and counted post-marshal: the
	// number reporting wants is bytes actually pushed through a donor,
	// which is the envelope on the wire, not the payload the caller
	// handed us.
	if sets := q.proxyIOSets(); err == nil && sets != nil {
		addProxyIO(int64(len(b)), sets.tx)
	}

	// Intercept and hide errors from the caller
	// TODO: be more specific about which error(s) to hide?
	err = nil

	return len(p), err
}

// proxyIOSets returns the sets to record this connection's bytes
// against, or nil to record nothing.
func (q errorlessWebSocketPacketConn) proxyIOSets() *proxyIOSets {
	if q.ioSets == nil {
		return nil
	}
	return q.ioSets.Load()
}

func (q errorlessWebSocketPacketConn) Close() error {
	defer slog.Debug("Closed a WebSocket connection", "total", atomic.AddUint64(&nClients, ^uint64(0)))
	return q.w.Close(websocket.StatusNormalClosure, "")
}

func (q errorlessWebSocketPacketConn) LocalAddr() net.Addr {
	return q.addr
}

func (q errorlessWebSocketPacketConn) SetDeadline(t time.Time) error {
	panic("you've discovered the unimplemented SetDeadline")
}

func (q errorlessWebSocketPacketConn) SetReadDeadline(t time.Time) error {
	panic("you've discovered the unimplemented SetReadDeadline")
}

func (q errorlessWebSocketPacketConn) SetWriteDeadline(t time.Time) error {
	panic("you've discovered the unimplemented SetWriteDeadline")
}
