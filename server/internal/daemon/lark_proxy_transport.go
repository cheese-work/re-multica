package daemon

import (
	"crypto/rand"
	"io"
	"math/big"
	"net"
	"sync"
)

const (
	larkSidecarMaxBodyBytes = 25 << 20
	hdrLarkMCPUAT           = "X-Lark-MCP-UAT"
)

var allowedLarkSidecarHosts = map[string]bool{
	"open.feishu.cn":     true,
	"mcp.feishu.cn":      true,
	"open.larksuite.com": true,
	"mcp.larksuite.com":  true,
}

var allowedLarkSidecarHostList = []string{
	"open.feishu.cn",
	"mcp.feishu.cn",
	"open.larksuite.com",
	"mcp.larksuite.com",
}

func randomCertSerial() (*big.Int, error) {
	limit := new(big.Int).Lsh(big.NewInt(1), 128)
	return rand.Int(rand.Reader, limit)
}

// singleConnListener hands one pre-established TLS connection to http.Server
// and then signals EOF on the next Accept once that connection closes.
type singleConnListener struct {
	connCh   chan net.Conn
	closedCh chan struct{}
	once     sync.Once
	addr     net.Addr
}

func newSingleConnListener(conn net.Conn) *singleConnListener {
	l := &singleConnListener{
		connCh:   make(chan net.Conn, 1),
		closedCh: make(chan struct{}),
		addr:     conn.LocalAddr(),
	}
	l.connCh <- &notifyCloseConn{Conn: conn, onClose: l.closeDone}
	return l
}

func (l *singleConnListener) closeDone() {
	l.once.Do(func() { close(l.closedCh) })
}

func (l *singleConnListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.connCh:
		return c, nil
	case <-l.closedCh:
		return nil, io.EOF
	}
}

func (l *singleConnListener) Close() error {
	l.closeDone()
	return nil
}

func (l *singleConnListener) Addr() net.Addr { return l.addr }

type notifyCloseConn struct {
	net.Conn
	onClose func()
}

func (c *notifyCloseConn) Close() error {
	err := c.Conn.Close()
	c.onClose()
	return err
}
