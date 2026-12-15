package egress

import (
	"fmt"
	"io"

	"github.com/armon/go-socks5"

	"github.com/getlantern/broflake/common"
)

// sessionStreamConn is a QUIC stream as the listener hands it to the
// SOCKS5 server, carrying the consumer session it belongs to. go-socks5
// passes the conn to the authenticator as its writer, which is how a
// stream's credentials reach the session.
type sessionStreamConn struct {
	common.QUICStreamNetConn
	session *consumerSession
}

func (c sessionStreamConn) consumerSession() *consumerSession { return c.session }

// sessionCarrier is what the authenticator looks for on its writer.
type sessionCarrier interface {
	consumerSession() *consumerSession
}

// clientInfoAuthenticator takes the client info a consumer sends as
// SOCKS5 username/password credentials (RFC 1929) and binds it to the
// stream's consumer session. It never refuses: credentials are a report,
// not a password, and a missing or malformed one must not cost the user
// their connection.
type clientInfoAuthenticator struct{}

func (clientInfoAuthenticator) GetCode() uint8 { return socks5.UserPassAuth }

func (clientInfoAuthenticator) Authenticate(reader io.Reader, writer io.Writer) (*socks5.AuthContext, error) {
	// go-socks5 leaves the method selection reply to the authenticator.
	if _, err := writer.Write([]byte{5, socks5.UserPassAuth}); err != nil {
		return nil, fmt.Errorf("writing method selection: %w", err)
	}

	user, pass, err := readUserPass(reader)
	if err != nil {
		return nil, err
	}

	if c, ok := writer.(sessionCarrier); ok && c.consumerSession() != nil {
		if info, ok := parseClientInfo(user, pass); ok {
			c.consumerSession().identify(info)
		}
	}

	if _, err := writer.Write([]byte{1, 0}); err != nil {
		return nil, fmt.Errorf("writing auth status: %w", err)
	}
	return &socks5.AuthContext{
		Method:  socks5.UserPassAuth,
		Payload: map[string]string{"Username": user},
	}, nil
}

// readUserPass reads an RFC 1929 request:
// VER(0x01) ULEN UNAME PLEN PASSWD.
func readUserPass(r io.Reader) (user, pass string, err error) {
	header := make([]byte, 2)
	if _, err := io.ReadFull(r, header); err != nil {
		return "", "", fmt.Errorf("reading auth header: %w", err)
	}
	if header[0] != 1 {
		return "", "", fmt.Errorf("unsupported auth version: %d", header[0])
	}
	b := make([]byte, int(header[1])+1)
	if _, err := io.ReadFull(r, b); err != nil {
		return "", "", fmt.Errorf("reading username: %w", err)
	}
	user = string(b[:header[1]])
	b = make([]byte, int(b[header[1]]))
	if _, err := io.ReadFull(r, b); err != nil {
		return "", "", fmt.Errorf("reading password: %w", err)
	}
	return user, string(b), nil
}

// SOCKS5AuthMethods is the auth configuration for the SOCKS5 server
// behind the egress listener. Old consumers offer only no-auth and are
// served as before; new ones offer user/pass first to send client info.
func SOCKS5AuthMethods() []socks5.Authenticator {
	return []socks5.Authenticator{socks5.NoAuthAuthenticator{}, clientInfoAuthenticator{}}
}
