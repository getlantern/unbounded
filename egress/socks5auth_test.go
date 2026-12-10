package egress

import (
	"bytes"
	"context"
	"io"
	"net"
	"testing"
	"time"

	"github.com/armon/go-socks5"
)

// sessionWriter stands in for the stream conn go-socks5 hands the
// authenticator as its writer: it carries a session and records replies.
type sessionWriter struct {
	bytes.Buffer
	session *consumerSession
}

func (w *sessionWriter) consumerSession() *consumerSession { return w.session }

// subnegotiation encodes an RFC 1929 username/password request.
func subnegotiation(user, pass string) []byte {
	b := []byte{1, byte(len(user))}
	b = append(b, user...)
	b = append(b, byte(len(pass)))
	return append(b, pass...)
}

// authReply is what the authenticator writes on success: the method
// selection go-socks5 leaves to it, then the subnegotiation status.
var authReply = []byte{5, socks5.UserPassAuth, 1, 0}

func authenticate(t *testing.T, user, pass string) (*sessionWriter, *socks5.AuthContext) {
	t.Helper()
	w := &sessionWriter{session: &consumerSession{}}
	ctx, err := clientInfoAuthenticator{}.Authenticate(
		bytes.NewReader(subnegotiation(user, pass)), w)
	if err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	if !bytes.Equal(w.Bytes(), authReply) {
		t.Errorf("wrote %v, want %v", w.Bytes(), authReply)
	}
	return w, ctx
}

func TestClientInfoAuthenticator_IdentifiesSession(t *testing.T) {
	raw, info := fixtureClientInfo(t)
	w, ctx := authenticate(t, info.DeviceID, raw)
	if got := w.session.client(); got == nil || *got != info {
		t.Errorf("session client = %+v, want %+v", got, info)
	}
	if ctx.Method != socks5.UserPassAuth {
		t.Errorf("AuthContext.Method = %d, want %d", ctx.Method, socks5.UserPassAuth)
	}
	if ctx.Payload["Username"] != info.DeviceID {
		t.Errorf("AuthContext.Payload[Username] = %q, want %q", ctx.Payload["Username"], info.DeviceID)
	}
}

func TestClientInfoAuthenticator_MalformedPasswordStillSucceeds(t *testing.T) {
	w, _ := authenticate(t, "dev-1", "{")
	if got := w.session.client(); got == nil || got.DeviceID != "dev-1" {
		t.Errorf("session client = %+v, want DeviceID dev-1", got)
	}
}

func TestClientInfoAuthenticator_EmptyCredentialsSucceedUnidentified(t *testing.T) {
	w, _ := authenticate(t, "", "")
	if got := w.session.client(); got != nil {
		t.Errorf("session client = %+v, want unidentified", got)
	}
}

func TestClientInfoAuthenticator_MaxLengthJunkSucceeds(t *testing.T) {
	junk := string(bytes.Repeat([]byte{0xff}, 255))
	authenticate(t, junk, junk)
}

func TestClientInfoAuthenticator_WriterWithoutSessionSucceeds(t *testing.T) {
	var w bytes.Buffer
	_, err := clientInfoAuthenticator{}.Authenticate(
		bytes.NewReader(subnegotiation("dev-1", "{}")), &w)
	if err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	if !bytes.Equal(w.Bytes(), authReply) {
		t.Errorf("wrote %v, want %v", w.Bytes(), authReply)
	}
}

func TestClientInfoAuthenticator_BadVersionErrors(t *testing.T) {
	in := subnegotiation("dev-1", "{}")
	in[0] = 5
	_, err := clientInfoAuthenticator{}.Authenticate(bytes.NewReader(in), &sessionWriter{})
	if err == nil {
		t.Error("Authenticate accepted subnegotiation version 5")
	}
}

// Old clients offer only no-auth and must be served exactly as before;
// new clients offer user/pass first and get it.
func TestSOCKS5Server_ServesOldAndNewClients(t *testing.T) {
	connectReq := []byte{5, 1, 0, 1, 127, 0, 0, 1, 0, 80}
	for _, tc := range []struct {
		name     string
		greeting []byte
		reply    []byte
		auth     []byte
	}{
		{"old client", []byte{5, 1, 0}, []byte{5, 0}, nil},
		{"new client", []byte{5, 2, 2, 0}, []byte{5, 2}, subnegotiation("dev-1", "{}")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, err := socks5.New(&socks5.Config{
				AuthMethods: SOCKS5AuthMethods(),
				Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
					c, _ := net.Pipe()
					return fakeAddrConn{c}, nil
				},
			})
			if err != nil {
				t.Fatalf("socks5.New: %v", err)
			}
			client, srv := net.Pipe()
			t.Cleanup(func() { _ = client.Close() })
			go func() { _ = server.ServeConn(srv) }()
			_ = client.SetDeadline(time.Now().Add(5 * time.Second))

			if _, err := client.Write(tc.greeting); err != nil {
				t.Fatalf("writing greeting: %v", err)
			}
			got := make([]byte, 2)
			if _, err := io.ReadFull(client, got); err != nil {
				t.Fatalf("reading method selection: %v", err)
			}
			if !bytes.Equal(got, tc.reply) {
				t.Fatalf("method selection = %v, want %v", got, tc.reply)
			}
			if tc.auth != nil {
				if _, err := client.Write(tc.auth); err != nil {
					t.Fatalf("writing subnegotiation: %v", err)
				}
				if _, err := io.ReadFull(client, got); err != nil {
					t.Fatalf("reading auth status: %v", err)
				}
				if !bytes.Equal(got, []byte{1, 0}) {
					t.Fatalf("auth status = %v, want [1 0]", got)
				}
			}
			if _, err := client.Write(connectReq); err != nil {
				t.Fatalf("writing CONNECT: %v", err)
			}
			resp := make([]byte, 10)
			if _, err := io.ReadFull(client, resp); err != nil {
				t.Fatalf("reading CONNECT reply: %v", err)
			}
			if resp[0] != 5 || resp[1] != 0 {
				t.Errorf("CONNECT reply = %v, want success", resp)
			}
		})
	}
}

// fakeAddrConn gives a net.Pipe end a TCP local address, which go-socks5
// writes into its CONNECT reply.
type fakeAddrConn struct{ net.Conn }

func (fakeAddrConn) LocalAddr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1}
}

// carrierConn is a pipe end that carries a session, as sessionStreamConn
// does for a real QUIC stream.
type carrierConn struct {
	net.Conn
	session *consumerSession
}

func (c carrierConn) consumerSession() *consumerSession { return c.session }

// go-socks5 must hand the accepted conn itself to the authenticator, or
// no session is ever identified and every other test here stays green.
// Junk credentials must still leave a working stream.
func TestSOCKS5Server_CredentialsReachSession(t *testing.T) {
	raw, info := fixtureClientInfo(t)
	junk := string(bytes.Repeat([]byte{0xff}, 255))
	for _, tc := range []struct {
		name       string
		user, pass string
		want       *clientInfo
	}{
		{"fixture", info.DeviceID, raw, &info},
		// Invalid UTF-8 is stripped to nothing, so the session stays
		// unidentified, but the stream is still served.
		{"junk", junk, junk, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, err := socks5.New(&socks5.Config{
				AuthMethods: SOCKS5AuthMethods(),
				Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
					c, _ := net.Pipe()
					return fakeAddrConn{c}, nil
				},
			})
			if err != nil {
				t.Fatalf("socks5.New: %v", err)
			}
			client, srv := net.Pipe()
			t.Cleanup(func() { _ = client.Close() })
			session := &consumerSession{}
			go func() { _ = server.ServeConn(carrierConn{srv, session}) }()
			_ = client.SetDeadline(time.Now().Add(5 * time.Second))

			req := append([]byte{5, 2, 2, 0}, subnegotiation(tc.user, tc.pass)...)
			req = append(req, 5, 1, 0, 1, 127, 0, 0, 1, 0, 80)
			if _, err := client.Write(req); err != nil {
				t.Fatalf("writing request: %v", err)
			}
			resp := make([]byte, 2+2+10)
			if _, err := io.ReadFull(client, resp); err != nil {
				t.Fatalf("reading replies: %v", err)
			}
			if resp[4] != 5 || resp[5] != 0 {
				t.Errorf("CONNECT reply = %v, want success", resp[4:])
			}
			got := session.client()
			switch {
			case tc.want == nil && got != nil:
				t.Errorf("session client = %+v, want unidentified", got)
			case tc.want != nil && got == nil:
				t.Error("session not identified")
			case tc.want != nil && *got != *tc.want:
				t.Errorf("session client = %+v, want %+v", got, tc.want)
			}
		})
	}
}
