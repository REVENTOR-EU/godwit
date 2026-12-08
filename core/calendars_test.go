package core

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/godwit-email/godwit/internal/dav"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"
)

type statefulDAVServer struct {
	mu       sync.Mutex
	user     string
	pass     string
	events   map[string]string // href -> raw ics
	contacts map[string]string // href -> raw vcard
}

func newStatefulMailcowServer(t *testing.T, user, pass string) (*httptest.Server, *statefulDAVServer) {
	t.Helper()
	st := &statefulDAVServer{
		user: user,
		pass: pass,
		events: map[string]string{
			"/SOGo/dav/" + user + "/Calendar/personal/seed-1.ics": "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//Test//EN\r\nBEGIN:VEVENT\r\nUID:seed-1@example.com\r\nDTSTART:20261215T090000Z\r\nDTEND:20261215T100000Z\r\nRRULE:FREQ=DAILY;COUNT=3\r\nSUMMARY:Morning Standup\r\nLOCATION:Meet\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n",
		},
		contacts: map[string]string{},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/caldav", "/.well-known/carddav":
			w.Header().Set("Location", "/SOGo/dav/")
			w.WriteHeader(http.StatusMovedPermanently)
			return
		}

		st.mu.Lock()
		expectedUser, expectedPass := st.user, st.pass
		st.mu.Unlock()

		u, p, ok := r.BasicAuth()
		if !ok || u != expectedUser || p != expectedPass {
			w.Header().Set("WWW-Authenticate", `Basic realm="SOGo"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}

		calPrefix := "/SOGo/dav/" + expectedUser + "/Calendar/personal/"
		cardPrefix := "/SOGo/dav/" + expectedUser + "/Contacts/personal/"

		switch {
		case r.URL.Path == "/SOGo/dav/":
			w.Header().Set("Content-Type", "application/xml; charset=utf-8")
			w.WriteHeader(http.StatusMultiStatus)
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?>
<D:multistatus xmlns:D="DAV:">
  <D:response><D:href>/SOGo/dav/</D:href><D:propstat><D:prop>
    <D:current-user-principal><D:href>/SOGo/dav/` + expectedUser + `/</D:href></D:current-user-principal>
  </D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response>
</D:multistatus>`))

		case r.URL.Path == "/SOGo/dav/"+expectedUser+"/":
			w.Header().Set("Content-Type", "application/xml; charset=utf-8")
			w.WriteHeader(http.StatusMultiStatus)
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?>
<D:multistatus xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav" xmlns:CR="urn:ietf:params:xml:ns:carddav">
  <D:response><D:href>/SOGo/dav/` + expectedUser + `/</D:href><D:propstat><D:prop>
    <D:current-user-principal><D:href>/SOGo/dav/` + expectedUser + `/</D:href></D:current-user-principal>
    <C:calendar-home-set><D:href>/SOGo/dav/` + expectedUser + `/Calendar/</D:href></C:calendar-home-set>
    <CR:addressbook-home-set><D:href>/SOGo/dav/` + expectedUser + `/Contacts/</D:href></CR:addressbook-home-set>
  </D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response>
</D:multistatus>`))

		case r.URL.Path == "/SOGo/dav/"+expectedUser+"/Calendar/":
			w.Header().Set("Content-Type", "application/xml; charset=utf-8")
			w.WriteHeader(http.StatusMultiStatus)
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?>
<D:multistatus xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav" xmlns:A="http://apple.com/ns/ical/">
  <D:response><D:href>/SOGo/dav/` + expectedUser + `/Calendar/</D:href><D:propstat><D:prop><D:resourcetype><D:collection/></D:resourcetype></D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response>
  <D:response><D:href>` + calPrefix + `</D:href><D:propstat><D:prop>
    <D:resourcetype><D:collection/><C:calendar/></D:resourcetype>
    <D:displayname>Personal</D:displayname>
    <A:calendar-color>#2563eb</A:calendar-color>
    <C:supported-calendar-component-set><C:comp name="VEVENT"/></C:supported-calendar-component-set>
  </D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response>
</D:multistatus>`))

		case r.URL.Path == "/SOGo/dav/"+expectedUser+"/Contacts/":
			w.Header().Set("Content-Type", "application/xml; charset=utf-8")
			w.WriteHeader(http.StatusMultiStatus)
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?>
<D:multistatus xmlns:D="DAV:" xmlns:CR="urn:ietf:params:xml:ns:carddav">
  <D:response><D:href>/SOGo/dav/` + expectedUser + `/Contacts/</D:href><D:propstat><D:prop><D:resourcetype><D:collection/></D:resourcetype></D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response>
  <D:response><D:href>` + cardPrefix + `</D:href><D:propstat><D:prop>
    <D:resourcetype><D:collection/><CR:addressbook/></D:resourcetype>
    <D:displayname>Contacts</D:displayname>
  </D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response>
</D:multistatus>`))

		case r.URL.Path == calPrefix && r.Method == "REPORT":
			t.Logf("mock REPORT %s events=%d", r.URL.Path, len(st.events))
			st.mu.Lock()
			var b strings.Builder
			b.WriteString(`<?xml version="1.0" encoding="utf-8"?><D:multistatus xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav">`)
			for href, raw := range st.events {
				b.WriteString(`<D:response><D:href>`)
				b.WriteString(href)
				b.WriteString(`</D:href><D:propstat><D:prop><D:getetag>"etag-1"</D:getetag><C:calendar-data>`)
				b.WriteString(raw)
				b.WriteString(`</C:calendar-data></D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response>`)
			}
			b.WriteString(`<D:sync-token>sync-tok-1</D:sync-token></D:multistatus>`)
			st.mu.Unlock()
			w.Header().Set("Content-Type", "application/xml; charset=utf-8")
			w.WriteHeader(http.StatusMultiStatus)
			_, _ = w.Write([]byte(b.String()))

		case strings.HasPrefix(r.URL.Path, calPrefix) && r.Method == "PUT":
			body, _ := io.ReadAll(r.Body)
			st.mu.Lock()
			st.events[r.URL.Path] = string(body)
			st.mu.Unlock()
			w.Header().Set("ETag", `"etag-put"`)
			w.WriteHeader(http.StatusCreated)

		case strings.HasPrefix(r.URL.Path, calPrefix) && r.Method == "DELETE":
			st.mu.Lock()
			delete(st.events, r.URL.Path)
			st.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)

		case r.URL.Path == cardPrefix && (r.Method == "PROPFIND" || r.Method == "REPORT"):
			w.Header().Set("Content-Type", "application/xml; charset=utf-8")
			w.WriteHeader(http.StatusMultiStatus)
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?><D:multistatus xmlns:D="DAV:" xmlns:CR="urn:ietf:params:xml:ns:carddav"><D:response><D:href>` + cardPrefix + `</D:href><D:propstat><D:prop><D:resourcetype><D:collection/><CR:addressbook/></D:resourcetype></D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response></D:multistatus>`))

		case strings.HasPrefix(r.URL.Path, cardPrefix) && r.Method == "PUT":
			body, _ := io.ReadAll(r.Body)
			st.mu.Lock()
			st.contacts[r.URL.Path] = string(body)
			st.mu.Unlock()
			w.Header().Set("ETag", `"vcard-put"`)
			w.WriteHeader(http.StatusCreated)

		case strings.HasPrefix(r.URL.Path, cardPrefix) && r.Method == "DELETE":
			st.mu.Lock()
			delete(st.contacts, r.URL.Path)
			st.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)

		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	return srv, st
}

func TestCalendarsDiscoverySyncAndCRUD(t *testing.T) {
	keyring.MockInit()
	srv, st := newStatefulMailcowServer(t, "alice@example.com", "imap-pass")
	defer srv.Close()

	u, err := url.Parse(srv.URL)
	require.NoError(t, err)

	SetDAVTestHooksForTest(t, func() *dav.Discoverer {
		return &dav.Discoverer{Transport: srv.Client().Transport, Scheme: "http"}
	}, func() http.RoundTripper {
		return srv.Client().Transport
	})

	svc := newCardDAVService(t, t.TempDir(), false)
	ctx := context.Background()

	// Insert a mail account row and keychain entry directly for testing discovery.
	res, err := svc.db.Execute(ctx, `INSERT INTO accounts(email, name, recv_auth, send_auth, status, username, recv_protocol, recv_host, recv_port, recv_security, send_protocol, send_host, send_port, send_security, created_at, provider)
		VALUES ('alice@example.com', 'Alice', 'password', 'password', 'ok', 'alice@example.com', 'imap', ?, 993, 'tls', 'smtp', ?, 465, 'tls', ?, 'other')`,
		u.Host, u.Host, time.Now().Unix())
	require.NoError(t, err)
	accID := res.LastInsertID
	require.NoError(t, keychainSet(svc.keyringUser(accID), "imap-pass"))

	// 1. Auto-discover CalDAV & CardDAV using IMAP credentials.
	discStatus, err := svc.DiscoverAccountDAV(ctx, accID)
	require.NoError(t, err)
	require.NotNil(t, discStatus.CalDAV)
	assert.Equal(t, "ok", discStatus.CalDAV.Status, "detail: %s", discStatus.CalDAV.StatusDetail)
	assert.Equal(t, "well-known-imap", discStatus.CalDAV.DiscoveryMethod)
	require.Len(t, discStatus.CalDAV.Calendars, 1)
	calID := discStatus.CalDAV.Calendars[0].ID

	// 2. Verify RRULE expansion on synced event (3 daily instances Dec 15-17).
	evts, err := svc.ListCalendarEvents(ctx,
		time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC),
		nil, "")
	require.NoError(t, err)
	require.Len(t, evts, 3)
	assert.Equal(t, "Morning Standup", evts[0].Summary)
	assert.True(t, evts[0].Recurring)

	// 3. Check availability slots for Dec 15 (9:00-10:00 busy, rest free).
	slots, err := svc.CheckAvailability(ctx,
		time.Date(2026, 12, 15, 8, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	require.Len(t, slots, 3)
	assert.False(t, slots[0].Busy)
	assert.True(t, slots[1].Busy)
	assert.Equal(t, "Morning Standup", slots[1].Summary)
	assert.False(t, slots[2].Busy)

	// 4. Bidirectional CRUD: Create -> Update -> Delete.
	created, err := svc.CreateCalendarEvent(ctx, CalendarEventInput{
		CalendarID: calID,
		Summary:    "Architecture Review",
		Location:   "Berlin",
		Start:      time.Date(2026, 12, 16, 14, 0, 0, 0, time.UTC),
		End:        time.Date(2026, 12, 16, 15, 0, 0, 0, time.UTC),
	})
	require.NoError(t, err)
	assert.NotEmpty(t, created.Href)

	st.mu.Lock()
	_, existsOnServer := st.events[created.Href]
	st.mu.Unlock()
	assert.True(t, existsOnServer, "created event must be PUT to CalDAV server")

	updated, err := svc.UpdateCalendarEvent(ctx, created.ID, CalendarEventInput{
		CalendarID: calID,
		Summary:    "Architecture Review (Updated)",
		Location:   "Munich",
		Start:      time.Date(2026, 12, 16, 14, 0, 0, 0, time.UTC),
		End:        time.Date(2026, 12, 16, 15, 30, 0, 0, time.UTC),
	})
	require.NoError(t, err)
	assert.Equal(t, "Architecture Review (Updated)", updated.Summary)

	require.NoError(t, svc.DeleteCalendarEvent(ctx, created.ID))
	st.mu.Lock()
	_, stillOnServer := st.events[created.Href]
	st.mu.Unlock()
	assert.False(t, stillOnServer, "deleted event must be removed from CalDAV server")

	// 5. Bidirectional CardDAV contact creation -> immediately appears in Compose autocomplete.
	require.NotNil(t, discStatus.CardDAV)
	require.Len(t, discStatus.CardDAV.Collections, 1)
	cardID, err := svc.CreateCardDAVContact(ctx, CardDAVContactInput{
		CollectionID: discStatus.CardDAV.Collections[0].ID,
		FN:           "Clara Schmidt",
		Org:          "Reventor",
		Title:        "CTO",
		Emails:       []string{"clara@reventor.example"},
		Phones:       []string{"+49 30 123456"},
		Notes:        "VIP partner",
	})
	require.NoError(t, err)
	assert.Positive(t, cardID)

	hits, err := svc.CompleteContacts(ctx, "clara", 10)
	require.NoError(t, err)
	require.Len(t, hits, 1)
	assert.Equal(t, "Clara Schmidt", hits[0].Name)
	assert.Equal(t, "clara@reventor.example", hits[0].Address)
}

func TestCalDAV401AppPasswordFallback(t *testing.T) {
	keyring.MockInit()
	srv, _ := newStatefulMailcowServer(t, "alice@example.com", "dedicated-dav-app-pw")
	defer srv.Close()

	u, err := url.Parse(srv.URL)
	require.NoError(t, err)

	SetDAVTestHooksForTest(t, func() *dav.Discoverer {
		return &dav.Discoverer{Transport: srv.Client().Transport, Scheme: "http"}
	}, func() http.RoundTripper {
		return srv.Client().Transport
	})

	svc := newCardDAVService(t, t.TempDir(), false)
	ctx := context.Background()

	res, err := svc.db.Execute(ctx, `INSERT INTO accounts(email, name, recv_auth, send_auth, status, username, recv_protocol, recv_host, recv_port, recv_security, send_protocol, send_host, send_port, send_security, created_at, provider)
		VALUES ('alice@example.com', 'Alice', 'password', 'password', 'ok', 'alice@example.com', 'imap', ?, 993, 'tls', 'smtp', ?, 465, 'tls', ?, 'other')`,
		u.Host, u.Host, time.Now().Unix())
	require.NoError(t, err)
	accID := res.LastInsertID
	require.NoError(t, keychainSet(svc.keyringUser(accID), "imap-only-password"))

	// Discovery hits 401 -> saves status='auth_required' and discovered URL.
	discStatus, err := svc.DiscoverAccountDAV(ctx, accID)
	require.NoError(t, err)
	assert.True(t, discStatus.CalDAVAuthRequired)
	require.NotNil(t, discStatus.CalDAV)
	assert.Equal(t, "auth_required", discStatus.CalDAV.Status)
	assert.True(t, strings.HasSuffix(discStatus.CalDAV.URL, "/SOGo/dav/"))

	// User supplies dedicated DAV App Password -> succeeds and syncs!
	updated, err := svc.UpdateCalDAVAuth(ctx, discStatus.CalDAV.ID, "", "", "dedicated-dav-app-pw")
	require.NoError(t, err)
	assert.Equal(t, "ok", updated.Status)
	require.Len(t, updated.Calendars, 1)
}
