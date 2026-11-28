package core

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/godwit-email/godwit/backend/conn"
	"github.com/godwit-email/godwit/core/auth"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// tunnelProxy is an HTTP proxy that opens CONNECT tunnels to the host it
// stands for, records each target, and dials local in its place.
type tunnelProxy struct {
	addr    string
	mu      sync.Mutex
	targets []string
}

func startTunnelProxy(t *testing.T, local string) *tunnelProxy {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { l.Close() })
	p := &tunnelProxy{addr: l.Addr().String()}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go p.serve(c, local)
		}
	}()
	return p
}

func (p *tunnelProxy) serve(c net.Conn, local string) {
	defer c.Close()
	br := bufio.NewReader(c)
	req, err := http.ReadRequest(br)
	if err != nil || req.Method != http.MethodConnect {
		return
	}
	p.mu.Lock()
	p.targets = append(p.targets, req.Host)
	p.mu.Unlock()
	up, err := net.Dial("tcp", local)
	if err != nil {
		io.WriteString(c, "HTTP/1.1 502 Bad Gateway\r\n\r\n")
		return
	}
	defer up.Close()
	io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n")
	go io.Copy(up, br)
	io.Copy(c, up)
}

func (p *tunnelProxy) seen() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.targets...)
}

// #909: with only a system proxy (Clash on Windows), the
// browser reached Google but the token exchange went direct and failed with
// "could not reach the token endpoint". Sign-in and refresh must go through
// the proxy mail uses.
func TestOAuthTokenRequestsUseTheProxy(t *testing.T) {
	e := newOAuthEnv(t, false)
	tok, err := url.Parse(e.oa.TokenURL)
	require.NoError(t, err)
	remote := "oauth.example:" + tok.Port() // a host only the proxy reaches
	setFor(t, &oauthConfig, func(string) (auth.OAuthConfig, error) {
		cfg := e.oa.Config("openid", "email", "offline_access")
		cfg.TokenURL = strings.Replace(cfg.TokenURL, tok.Host, remote, 1)
		return cfg, nil
	})
	p := startTunnelProxy(t, tok.Host)
	setFor(t, &conn.SystemProxy, func(*url.URL) *url.URL { return &url.URL{Scheme: "http", Host: p.addr} })

	e.add(t) // the sign-in's code exchange
	require.Contains(t, p.seen(), remote)
	n := len(p.seen())
	e.expire(t)
	e.sync(t) // a refresh
	assert.Greater(t, len(p.seen()), n, "the refresh goes through the proxy")
	for _, h := range p.seen() {
		assert.Equal(t, remote, h)
	}
}
