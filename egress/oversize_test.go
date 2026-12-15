package egress

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/getlantern/broflake/common"
)

// quic-go reads with a buffer of its MaxPacketBufferSize and slices it to the
// count ReadFrom returns, so a count past the buffer panics the whole egress.
func TestReadFromDropsAMessageLargerThanTheBuffer(t *testing.T) {
	q, consumer := framesConn(t)
	consumerWrite(t, consumer, bytes.Repeat([]byte{0x40}, 1749))
	consumerWrite(t, consumer, []byte("a quic packet"))

	p := make([]byte, 1452)
	n, _, err := q.ReadFrom(p)
	require.NoError(t, err)
	require.LessOrEqual(t, n, len(p), "never more than the buffer holds")
	assert.Equal(t, "a quic packet", string(p[:n]), "the oversized message is dropped")
}

// A message that exactly fills the buffer is a packet like any other.
func TestReadFromDeliversAMessageThatFillsTheBuffer(t *testing.T) {
	q, consumer := framesConn(t)
	full := bytes.Repeat([]byte{0x40}, 1452)
	consumerWrite(t, consumer, full)

	p := make([]byte, 1452)
	n, _, err := q.ReadFrom(p)
	require.NoError(t, err)
	assert.Equal(t, full, p[:n])
}

// The same message through quic-go's own read loop, as handleWebsocket runs it.
// Before the fix this panicked the test binary.
func TestQUICSurvivesAMessageLargerThanAPacket(t *testing.T) {
	consumer, _ := startTestConsumer(t)
	t.Cleanup(func() { _ = consumer.Close() })
	cm := &connectionManager{
		connections:     map[string]*connectionRecord{},
		tlsConfig:       testClientTLS(),
		migrationWindow: 5 * time.Second,
		probeTimeout:    5 * time.Second,
	}
	t.Cleanup(func() { closeAllRecords(cm) })

	server, peer := newWSPair(t)
	peer.SetReadLimit(1 << 20)
	bridgeToConsumer(t, peer, consumer.LocalAddr())
	wspconn := &errorlessWebSocketPacketConn{
		w:         server,
		addr:      common.DebugAddr("WebSocket connection oversize-test"),
		tcpAddr:   &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1},
		keepalive: time.Minute,
		readError: make(chan error, 1),
	}

	conn, _, err := cm.createOrMigrate("test-csid-oversize", wspconn)
	require.NoError(t, err)
	stream, err := openWritableStream(t, conn)
	require.NoError(t, err)
	_ = stream.Close()

	consumerWrite(t, peer, bytes.Repeat([]byte{0x40}, 1749))
	time.Sleep(200 * time.Millisecond)

	require.NoError(t, conn.Context().Err(), "the connection survived")
	stream, err = openWritableStream(t, conn)
	require.NoError(t, err, "and still carries streams")
	_ = stream.Close()
}

// bridgeToConsumer relays packets between the donor end of a WebSocket and a
// QUIC consumer on loopback UDP, as a donor does.
func bridgeToConsumer(t *testing.T, peer *websocket.Conn, consumer net.Addr) {
	t.Helper()
	udp, err := net.ListenPacket("udp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = udp.Close() })
	go func() {
		for {
			_, b, err := peer.Read(context.Background())
			if err != nil {
				return
			}
			var packet common.UnboundedPacket
			if json.Unmarshal(b, &packet) != nil {
				return
			}
			if _, err := udp.WriteTo(packet.Payload, consumer); err != nil {
				return
			}
		}
	}()
	go func() {
		buf := make([]byte, 65536)
		for {
			n, _, err := udp.ReadFrom(buf)
			if err != nil {
				return
			}
			if peer.Write(context.Background(), websocket.MessageBinary, buf[:n]) != nil {
				return
			}
		}
	}()
}
