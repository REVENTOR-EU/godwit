package dav

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type mockDNS struct {
	srvs map[string][]*net.SRV
	txts map[string][]string
}

func (m *mockDNS) LookupSRV(_ context.Context, service, proto, name string) (string, []*net.SRV, error) {
	key := "_" + service + "._" + proto + "." + name
	if recs, ok := m.srvs[key]; ok {
		return key, recs, nil
	}
	return "", nil, &net.DNSError{IsNotFound: true}
}

func (m *mockDNS) LookupTXT(_ context.Context, name string) ([]string, error) {
	if recs, ok := m.txts[name]; ok {
		return recs, nil
	}
	return nil, &net.DNSError{IsNotFound: true}
}

// newMockMailcowServer simulates a Mailcow + Nginx + SOGo server:
// - /.well-known/caldav and /.well-known/carddav -> 301 /SOGo/dav/
// - /SOGo/dav/ -> PROPFIND returns current-user-principal /SOGo/dav/alice@example.com/
// - /SOGo/dav/alice@example.com/ -> PROPFIND returns calendar-home-set and addressbook-home-set
// - /SOGo/dav/alice@example.com/Calendar/ -> lists Personal & Work calendars
// - /SOGo/dav/alice@example.com/Contacts/ -> lists Personal Address Book
func newMockMailcowServer(t *testing.T, expectedUser, expectedPass string, disableWellKnown bool) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/caldav", "/.well-known/carddav":
			if disableWellKnown {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Location", "/SOGo/dav/")
			w.WriteHeader(http.StatusMovedPermanently)
			return
		}

		// Authenticate all /SOGo/dav/ requests.
		user, pass, ok := r.BasicAuth()
		if !ok || user != expectedUser || pass != expectedPass {
			w.Header().Set("WWW-Authenticate", `Basic realm="SOGo"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}

		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		switch r.URL.Path {
		case "/SOGo/dav/":
			w.WriteHeader(http.StatusMultiStatus)
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?>
<D:multistatus xmlns:D="DAV:">
  <D:response>
    <D:href>/SOGo/dav/</D:href>
    <D:propstat>
      <D:prop>
        <D:current-user-principal>
          <D:href>/SOGo/dav/` + expectedUser + `/</D:href>
        </D:current-user-principal>
      </D:prop>
      <D:status>HTTP/1.1 200 OK</D:status>
    </D:propstat>
  </D:response>
</D:multistatus>`))

		case "/SOGo/dav/" + expectedUser + "/":
			w.WriteHeader(http.StatusMultiStatus)
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?>
<D:multistatus xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav" xmlns:CR="urn:ietf:params:xml:ns:carddav">
  <D:response>
    <D:href>/SOGo/dav/` + expectedUser + `/</D:href>
    <D:propstat>
      <D:prop>
        <D:current-user-principal>
          <D:href>/SOGo/dav/` + expectedUser + `/</D:href>
        </D:current-user-principal>
        <C:calendar-home-set>
          <D:href>/SOGo/dav/` + expectedUser + `/Calendar/</D:href>
        </C:calendar-home-set>
        <CR:addressbook-home-set>
          <D:href>/SOGo/dav/` + expectedUser + `/Contacts/</D:href>
        </CR:addressbook-home-set>
      </D:prop>
      <D:status>HTTP/1.1 200 OK</D:status>
    </D:propstat>
  </D:response>
</D:multistatus>`))

		case "/SOGo/dav/" + expectedUser + "/Calendar/":
			w.WriteHeader(http.StatusMultiStatus)
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?>
<D:multistatus xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav" xmlns:A="http://apple.com/ns/ical/">
  <D:response>
    <D:href>/SOGo/dav/` + expectedUser + `/Calendar/</D:href>
    <D:propstat>
      <D:prop><D:resourcetype><D:collection/></D:resourcetype></D:prop>
      <D:status>HTTP/1.1 200 OK</D:status>
    </D:propstat>
  </D:response>
  <D:response>
    <D:href>/SOGo/dav/` + expectedUser + `/Calendar/personal/</D:href>
    <D:propstat>
      <D:prop>
        <D:resourcetype><D:collection/><C:calendar/></D:resourcetype>
        <D:displayname>Personal Calendar</D:displayname>
        <A:calendar-color>#3b82f6ff</A:calendar-color>
        <C:supported-calendar-component-set>
          <C:comp name="VEVENT"/>
          <C:comp name="VTODO"/>
        </C:supported-calendar-component-set>
      </D:prop>
      <D:status>HTTP/1.1 200 OK</D:status>
    </D:propstat>
  </D:response>
  <D:response>
    <D:href>/SOGo/dav/` + expectedUser + `/Calendar/tasks-only/</D:href>
    <D:propstat>
      <D:prop>
        <D:resourcetype><D:collection/><C:calendar/></D:resourcetype>
        <D:displayname>Tasks Only</D:displayname>
        <C:supported-calendar-component-set>
          <C:comp name="VTODO"/>
        </C:supported-calendar-component-set>
      </D:prop>
      <D:status>HTTP/1.1 200 OK</D:status>
    </D:propstat>
  </D:response>
</D:multistatus>`))

		case "/SOGo/dav/" + expectedUser + "/Contacts/":
			w.WriteHeader(http.StatusMultiStatus)
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?>
<D:multistatus xmlns:D="DAV:" xmlns:CR="urn:ietf:params:xml:ns:carddav">
  <D:response>
    <D:href>/SOGo/dav/` + expectedUser + `/Contacts/</D:href>
    <D:propstat>
      <D:prop><D:resourcetype><D:collection/></D:resourcetype></D:prop>
      <D:status>HTTP/1.1 200 OK</D:status>
    </D:propstat>
  </D:response>
  <D:response>
    <D:href>/SOGo/dav/` + expectedUser + `/Contacts/personal/</D:href>
    <D:propstat>
      <D:prop>
        <D:resourcetype><D:collection/><CR:addressbook/></D:resourcetype>
        <D:displayname>Personal Address Book</D:displayname>
      </D:prop>
      <D:status>HTTP/1.1 200 OK</D:status>
    </D:propstat>
  </D:response>
</D:multistatus>`))

		default:
			http.NotFound(w, r)
		}
	}))
}

func TestDiscoverMailcowWellKnownRedirect(t *testing.T) {
	srv := newMockMailcowServer(t, "alice@example.com", "secret-imap-pass", false)
	defer srv.Close()

	u, err := url.Parse(srv.URL)
	require.NoError(t, err)

	d := &Discoverer{
		Transport: srv.Client().Transport,
		Resolver:  &mockDNS{},
		Scheme:    "http",
	}

	calRes, err := d.Discover(context.Background(), DiscoverInput{
		Kind:     KindCalDAV,
		Email:    "alice@example.com",
		IMAPHost: u.Host,
		Creds:    Credentials{Username: "alice@example.com", Password: "secret-imap-pass"},
	})
	require.NoError(t, err)
	assert.Equal(t, "well-known-imap", calRes.Method)
	assert.True(t, strings.HasSuffix(calRes.EndpointURL, "/SOGo/dav/"))
	assert.Equal(t, "/SOGo/dav/alice@example.com/", calRes.PrincipalPath)
	assert.Equal(t, "/SOGo/dav/alice@example.com/Calendar/", calRes.HomeSetPath)
	require.Len(t, calRes.Collections, 1, "tasks-only calendar without VEVENT should be filtered out")
	assert.Equal(t, "Personal Calendar", calRes.Collections[0].Name)
	assert.Equal(t, "#3b82f6ff", calRes.Collections[0].Color)

	cardRes, err := d.Discover(context.Background(), DiscoverInput{
		Kind:     KindCardDAV,
		Email:    "alice@example.com",
		IMAPHost: u.Host,
		Creds:    Credentials{Username: "alice@example.com", Password: "secret-imap-pass"},
	})
	require.NoError(t, err)
	assert.Equal(t, "well-known-imap", cardRes.Method)
	assert.Equal(t, "/SOGo/dav/alice@example.com/Contacts/", cardRes.HomeSetPath)
	require.Len(t, cardRes.Collections, 1)
	assert.Equal(t, "Personal Address Book", cardRes.Collections[0].Name)
}

func TestDiscoverMailcowSOGoFallback(t *testing.T) {
	srv := newMockMailcowServer(t, "alice@example.com", "secret-imap-pass", true)
	defer srv.Close()

	u, err := url.Parse(srv.URL)
	require.NoError(t, err)

	d := &Discoverer{
		Transport: srv.Client().Transport,
		Resolver:  &mockDNS{},
		Scheme:    "http",
	}

	res, err := d.Discover(context.Background(), DiscoverInput{
		Kind:     KindCalDAV,
		Email:    "alice@example.com",
		IMAPHost: u.Host,
		Creds:    Credentials{Username: "alice@example.com", Password: "secret-imap-pass"},
	})
	require.NoError(t, err)
	assert.Equal(t, "sogo-fallback", res.Method)
	require.Len(t, res.Collections, 1)
	assert.Equal(t, "Personal Calendar", res.Collections[0].Name)
}

func TestDiscoverDNSSRVAndTXTPath(t *testing.T) {
	srv := newMockMailcowServer(t, "alice@example.com", "secret", false)
	defer srv.Close()

	u, err := url.Parse(srv.URL)
	require.NoError(t, err)
	host, portStr, err := net.SplitHostPort(u.Host)
	require.NoError(t, err)
	var port uint16
	_, _ = net.LookupPort("tcp", portStr)
	for _, c := range portStr {
		port = port*10 + uint16(c-'0')
	}

	dns := &mockDNS{
		srvs: map[string][]*net.SRV{
			"_caldavs._tcp.example.com": {{Target: host + ".", Port: port, Priority: 10, Weight: 1}},
		},
		txts: map[string][]string{
			"_caldavs._tcp.example.com": {"path=/SOGo/dav/"},
		},
	}

	d := &Discoverer{
		Transport: srv.Client().Transport,
		Resolver:  dns,
		Scheme:    "http",
	}

	res, err := d.Discover(context.Background(), DiscoverInput{
		Kind:  KindCalDAV,
		Email: "alice@example.com",
		Creds: Credentials{Username: "alice@example.com", Password: "secret"},
	})
	require.NoError(t, err)
	assert.Equal(t, "srv", res.Method)
	assert.True(t, strings.HasSuffix(res.EndpointURL, "/SOGo/dav/"))
	require.Len(t, res.Collections, 1)
}

func TestDiscover401ReturnsAuthRequiredWithDiscoveredURL(t *testing.T) {
	srv := newMockMailcowServer(t, "alice@example.com", "dav-app-password", false)
	defer srv.Close()

	u, err := url.Parse(srv.URL)
	require.NoError(t, err)

	d := &Discoverer{
		Transport: srv.Client().Transport,
		Resolver:  &mockDNS{},
		Scheme:    "http",
	}

	_, err = d.Discover(context.Background(), DiscoverInput{
		Kind:     KindCalDAV,
		Email:    "alice@example.com",
		IMAPHost: u.Host,
		Creds:    Credentials{Username: "alice@example.com", Password: "wrong-imap-password"},
	})
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrAuthFailed)

	var authErr *AuthRequiredError
	require.True(t, errors.As(err, &authErr))
	assert.Equal(t, "well-known-imap", authErr.Method)
	assert.True(t, strings.HasSuffix(authErr.EndpointURL, "/SOGo/dav/"), "got %s", authErr.EndpointURL)
}
