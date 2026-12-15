package egress

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// quic-go reads with a buffer of its MaxPacketBufferSize and slices it to the
// count ReadFrom returns, so a count past the buffer panics the whole egress.
// Any client that reaches /ws can send such a message.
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
