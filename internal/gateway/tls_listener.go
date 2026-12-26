package gateway

import (
	"crypto/tls"
	"io"
	"net"
	"time"
)

const (
	tlsRecordTypeHandshake = 0x16
	sniffReadTimeout       = 5 * time.Second
)

type protocolSniffListener struct {
	net.Listener
	tlsConfig *tls.Config
}

func newHTTPOrTLSListener(inner net.Listener, tlsConfig *tls.Config) net.Listener {
	return &protocolSniffListener{Listener: inner, tlsConfig: tlsConfig}
}

func (l *protocolSniffListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		first, isTLS, err := peekFirstByte(conn)
		if err != nil {
			_ = conn.Close()
			continue
		}
		wrapped := &prefixConn{Conn: conn, prefix: first}
		if isTLS {
			return tls.Server(wrapped, l.tlsConfig), nil
		}
		return wrapped, nil
	}
}

func peekFirstByte(conn net.Conn) (data []byte, isTLS bool, err error) {
	var buf [1]byte
	if setErr := conn.SetReadDeadline(time.Now().Add(sniffReadTimeout)); setErr != nil {
		return nil, false, setErr
	}
	n, readErr := conn.Read(buf[:])
	if clearErr := conn.SetReadDeadline(time.Time{}); readErr == nil && clearErr != nil {
		return nil, false, clearErr
	}
	if n == 0 {
		if readErr == nil {
			return nil, false, io.ErrNoProgress
		}
		return nil, false, readErr
	}
	return []byte{buf[0]}, buf[0] == tlsRecordTypeHandshake, nil
}

type prefixConn struct {
	net.Conn
	prefix []byte
}

func (c *prefixConn) Read(p []byte) (int, error) {
	if len(c.prefix) > 0 {
		n := copy(p, c.prefix)
		c.prefix = c.prefix[n:]
		return n, nil
	}
	return c.Conn.Read(p)
}
