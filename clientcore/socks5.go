package clientcore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"strconv"
	"time"
)

type SOCKS5Dialer func(ctx context.Context, network, addr string) (net.Conn, error)

// SOCKS5Credentials returns the username and password a dial offers the
// egress. It is called once per dial. An empty user or pass means none.
type SOCKS5Credentials func() (user, pass string)

func CreateSOCKS5Dialer(c ReliableStreamLayer) SOCKS5Dialer {
	return CreateSOCKS5DialerWithCredentials(c, nil)
}

// CreateSOCKS5DialerWithCredentials is CreateSOCKS5Dialer, but each dial also
// offers username/password auth when creds yields usable credentials. An
// egress that doesn't support it picks no-auth instead, and the dial proceeds
// as without credentials.
func CreateSOCKS5DialerWithCredentials(c ReliableStreamLayer, creds SOCKS5Credentials) SOCKS5Dialer {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, portString, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}

		port, err := strconv.Atoi(portString)
		if err != nil {
			return nil, err
		}

		connectReq := []byte{
			0x05, // VER
			0x01, // CMD
			0x00, // RESERVED
		}

		// Determine and set ATYP (domain, IPv4 addr, or IPv6 addr)
		ip := net.ParseIP(host)
		if ip == nil {
			// Domain
			connectReq = append(connectReq, 0x03)
			connectReq = append(connectReq, byte(len(host)))
			connectReq = append(connectReq, []byte(host)...)
		} else if ip.To4() != nil {
			// IPv4
			connectReq = append(connectReq, 0x01)
			ip4 := ip.To4()
			connectReq = append(connectReq, ip4...)
		} else if ip.To16() != nil {
			// IPv6
			connectReq = append(connectReq, 0x04)
			ip6 := ip.To16()
			connectReq = append(connectReq, ip6...)
		} else {
			slog.Debug("Congratulations, you found the unimplemented handler for malformed SOCKS5 hosts!")
		}

		// Port as big endian
		connectReq = append(connectReq, byte(port>>8), byte(port&0xFF))

		var user, pass string
		if creds != nil {
			user, pass = creds()
		}

		conn, err := c.DialContext(ctx)
		if err != nil {
			return nil, err
		}
		if err := socks5Handshake(ctx, conn, connectReq, user, pass); err != nil {
			conn.Close()
			if isNoPathReset(err) {
				return nil, ErrNoConnectedPath
			}
			return nil, err
		}
		return conn, nil
	}
}

// socks5Handshake runs the client side of a SOCKS5 CONNECT on conn.
// It offers username/password auth ahead of no-auth when user and pass are
// both set and each fits RFC 1929's 255-byte limit, and otherwise no-auth only.
//
// Its reads block until the egress answers, so ctx bounds them: ctx's deadline
// is applied to conn, and cancelling ctx expires it. Without that a stalled
// egress holds the dial (and its stream) for as long as the QUIC connection
// lives. On success the deadline is cleared so the caller gets an unbounded
// conn.
func socks5Handshake(ctx context.Context, conn net.Conn, connectReq []byte, user, pass string) (err error) {
	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetDeadline(deadline); err != nil {
			return err
		}
	}
	stop := context.AfterFunc(ctx, func() { conn.SetDeadline(time.Now()) })
	defer func() {
		if !stop() {
			// ctx ended during the handshake and has expired conn's deadline;
			// report that rather than whichever read or write tripped on it.
			err = ctx.Err()
			return
		}
		if err != nil {
			switch {
			case ctx.Err() != nil:
				err = ctx.Err()
			case errors.Is(err, os.ErrDeadlineExceeded):
				// The only deadline on conn is ctx's, and it can expire a
				// read a moment before ctx itself reports done.
				err = context.DeadlineExceeded
			}
			return
		}
		err = conn.SetDeadline(time.Time{})
	}()

	// Send greeting. The egress takes the first method in our list that it
	// supports, so user/pass goes ahead of no-auth.
	withCreds := user != "" && pass != "" && len(user) <= 255 && len(pass) <= 255
	greeting := []byte{
		0x05, // VER
		0x01, // NMETHODS
		0x00, // METHODS
	}
	if withCreds {
		greeting = []byte{0x05, 0x02, 0x02, 0x00}
	}
	if _, err := conn.Write(greeting); err != nil {
		return err
	}

	// Handle greeting response
	res := make([]byte, 2)
	if _, err := io.ReadFull(conn, res); err != nil {
		return err
	}
	if res[0] != 0x05 {
		return fmt.Errorf("bad SOCKS version: %v", res[0])
	}
	switch {
	case res[1] == 0x00:
	case res[1] == 0x02 && withCreds:
		if err := socks5UserPassAuth(conn, user, pass); err != nil {
			return err
		}
	default:
		return fmt.Errorf("server requires unsupported auth method: %v", res[1])
	}

	// Send CONNECT req
	if _, err := conn.Write(connectReq); err != nil {
		return err
	}

	// Handle CONNECT response: VER, REP, RSV, ATYP, then BND.ADDR and BND.PORT
	header := make([]byte, 4)
	if _, err := io.ReadFull(conn, header); err != nil {
		return err
	}
	if header[0] != 0x05 {
		return fmt.Errorf("bad SOCKS version: %v", header[0])
	}
	if header[1] != 0x00 {
		return fmt.Errorf("received non-success response to CONNECT request: %v", header[1])
	}

	// Consume and discard BND.ADDR and BND.PORT
	var addrLen int
	switch header[3] {
	case 0x01:
		// IPv4
		addrLen = 4
	case 0x04:
		// IPv6
		addrLen = 16
	case 0x03:
		// Domain, prefixed with its length
		l := make([]byte, 1)
		if _, err := io.ReadFull(conn, l); err != nil {
			return err
		}
		addrLen = int(l[0])
	default:
		return fmt.Errorf("unsupported address type in CONNECT response: %v", header[3])
	}
	_, err = io.ReadFull(conn, make([]byte, addrLen+2))
	return err
}

// socks5UserPassAuth runs the client side of RFC 1929 username/password
// subnegotiation on conn.
func socks5UserPassAuth(conn net.Conn, user, pass string) error {
	req := make([]byte, 0, 3+len(user)+len(pass))
	req = append(req, 0x01, byte(len(user)))
	req = append(req, user...)
	req = append(req, byte(len(pass)))
	req = append(req, pass...)
	if _, err := conn.Write(req); err != nil {
		return err
	}

	res := make([]byte, 2)
	if _, err := io.ReadFull(conn, res); err != nil {
		return err
	}
	if res[0] != 0x01 {
		return fmt.Errorf("bad SOCKS auth version: %v", res[0])
	}
	if res[1] != 0x00 {
		return fmt.Errorf("SOCKS auth rejected: %v", res[1])
	}
	return nil
}
