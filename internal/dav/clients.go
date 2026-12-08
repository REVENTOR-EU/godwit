package dav

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/emersion/go-ical"
	"github.com/emersion/go-vcard"
	"github.com/emersion/go-webdav/caldav"
	"github.com/emersion/go-webdav/carddav"
)

// CalendarItem is a single synced calendar resource (.ics) from CalDAV.
type CalendarItem struct {
	Href   string
	ETag   string
	Events []EventData
	RawICS string
}

// CalendarSyncResult is the incremental delta from SyncCalendar.
type CalendarSyncResult struct {
	NextSyncToken string
	FullSync      bool
	Upserted      []CalendarItem
	Deleted       []string
}

// CalDAVClient performs bidirectional CalDAV operations using github.com/emersion/go-webdav/caldav.
type CalDAVClient struct {
	transport http.RoundTripper
	timeout   time.Duration
}

// NewCalDAVClient creates a CalDAVClient with the given transport.
func NewCalDAVClient(transport http.RoundTripper) *CalDAVClient {
	return &CalDAVClient{
		transport: transport,
		timeout:   30 * time.Second,
	}
}

func (c *CalDAVClient) client(endpointURL string, creds Credentials) (*caldav.Client, error) {
	u, err := NormalizeURL(endpointURL)
	if err != nil {
		return nil, err
	}
	d := &Discoverer{Transport: c.transport, Timeout: c.timeout}
	return caldav.NewClient(d.authHTTPClient(u, creds), u.String())
}

// SyncCalendar performs incremental sync via RFC 6578 sync-collection when syncToken
// is present, falling back to a full calendar-query REPORT if syncToken is empty or expired.
func (c *CalDAVClient) SyncCalendar(ctx context.Context, endpointURL, calHref, syncToken string, creds Credentials) (*CalendarSyncResult, error) {
	cl, err := c.client(endpointURL, creds)
	if err != nil {
		return nil, err
	}

	if syncToken != "" {
		resp, err := cl.SyncCollection(ctx, calHref, &caldav.SyncQuery{
			SyncToken: syncToken,
			CompRequest: caldav.CalendarCompRequest{
				Name:     "VCALENDAR",
				AllProps: true,
				Comps: []caldav.CalendarCompRequest{{
					Name:     "VEVENT",
					AllProps: true,
				}},
			},
		})
		if err == nil && resp != nil {
			res := &CalendarSyncResult{
				NextSyncToken: resp.SyncToken,
				FullSync:      false,
				Deleted:       resp.Deleted,
			}
			res.Upserted, err = fetchMissingCalendarObjects(ctx, cl, calHref, resp.Updated)
			if err != nil {
				if isAuthError(err) {
					return nil, ErrAuthFailed
				}
				return nil, err
			}
			return res, nil
		}
		if isAuthError(err) {
			return nil, ErrAuthFailed
		}
		// Fall through to full sync when sync-token is expired or unsupported.
	}

	// Attempt initial sync-collection with empty token first to obtain a sync-token,
	// falling back to QueryCalendar if the server doesn't support RFC 6578.
	if resp, err := cl.SyncCollection(ctx, calHref, &caldav.SyncQuery{
		CompRequest: caldav.CalendarCompRequest{
			Name:     "VCALENDAR",
			AllProps: true,
			Comps: []caldav.CalendarCompRequest{{
				Name:     "VEVENT",
				AllProps: true,
			}},
		},
	}); err == nil && resp != nil {
		res := &CalendarSyncResult{
			NextSyncToken: resp.SyncToken,
			FullSync:      true,
			Deleted:       resp.Deleted,
		}
		res.Upserted, err = fetchMissingCalendarObjects(ctx, cl, calHref, resp.Updated)
		if err != nil {
			if isAuthError(err) {
				return nil, ErrAuthFailed
			}
			return nil, err
		}
		return res, nil
	} else if isAuthError(err) {
		return nil, ErrAuthFailed
	}

	objs, err := cl.QueryCalendar(ctx, calHref, &caldav.CalendarQuery{
		CompRequest: caldav.CalendarCompRequest{
			Name:     "VCALENDAR",
			AllProps: true,
			Comps: []caldav.CalendarCompRequest{{
				Name:     "VEVENT",
				AllProps: true,
			}},
		},
		CompFilter: caldav.CompFilter{
			Name: "VCALENDAR",
			Comps: []caldav.CompFilter{{
				Name: "VEVENT",
			}},
		},
	})
	if err != nil {
		if isAuthError(err) {
			return nil, ErrAuthFailed
		}
		return nil, err
	}

	res := &CalendarSyncResult{FullSync: true}
	for _, obj := range objs {
		if item, ok := convertCalendarObject(obj); ok {
			res.Upserted = append(res.Upserted, item)
		}
	}
	return res, nil
}

func fetchMissingCalendarObjects(ctx context.Context, cl *caldav.Client, calHref string, objs []caldav.CalendarObject) ([]CalendarItem, error) {
	var out []CalendarItem
	var missing []string
	for _, obj := range objs {
		if obj.Data != nil {
			if item, ok := convertCalendarObject(obj); ok {
				out = append(out, item)
			}
		} else if obj.Path != "" {
			missing = append(missing, obj.Path)
		}
	}
	if len(missing) > 0 {
		fetched, err := cl.MultiGetCalendar(ctx, calHref, &caldav.CalendarMultiGet{
			Paths: missing,
			CompRequest: caldav.CalendarCompRequest{
				Name:     "VCALENDAR",
				AllProps: true,
				Comps: []caldav.CalendarCompRequest{{
					Name:     "VEVENT",
					AllProps: true,
				}},
			},
		})
		if err != nil {
			return nil, err
		}
		for _, obj := range fetched {
			if item, ok := convertCalendarObject(obj); ok {
				out = append(out, item)
			}
		}
	}
	return out, nil
}

func convertCalendarObject(obj caldav.CalendarObject) (CalendarItem, bool) {
	if obj.Data == nil {
		return CalendarItem{}, false
	}
	var buf bytes.Buffer
	_ = ical.NewEncoder(&buf).Encode(obj.Data)
	raw := buf.String()
	method, _ := obj.Data.Props.Text(ical.PropMethod)
	var events []EventData
	for _, ev := range obj.Data.Events() {
		events = append(events, parseVEvent(ev, method, raw))
	}
	if len(events) == 0 {
		return CalendarItem{}, false
	}
	return CalendarItem{
		Href:   obj.Path,
		ETag:   strings.Trim(obj.ETag, `"`),
		Events: events,
		RawICS: raw,
	}, true
}

// PutEvent creates or updates a calendar event on the CalDAV server.
// If href is empty, a new path `<calHref>/<uid>.ics` is created.
func (c *CalDAVClient) PutEvent(ctx context.Context, endpointURL, calHref, href string, ev EventData, creds Credentials) (string, string, string, error) {
	cl, err := c.client(endpointURL, creds)
	if err != nil {
		return "", "", "", err
	}
	if ev.UID == "" {
		ev.UID = GenerateUID()
	}
	raw, err := BuildICS(ev)
	if err != nil {
		return "", "", "", err
	}
	cal, err := ical.NewDecoder(strings.NewReader(raw)).Decode()
	if err != nil {
		return "", "", "", err
	}
	target := strings.TrimSpace(href)
	if target == "" {
		target = path.Join(strings.TrimSuffix(calHref, "/"), ev.UID+".ics")
		if !strings.HasPrefix(target, "/") {
			target = "/" + target
		}
	}
	obj, err := cl.PutCalendarObject(ctx, target, cal, nil)
	if err != nil {
		if isAuthError(err) {
			return "", "", "", ErrAuthFailed
		}
		return "", "", "", err
	}
	outHref := target
	outETag := ""
	if obj != nil {
		if obj.Path != "" {
			outHref = obj.Path
		}
		outETag = strings.Trim(obj.ETag, `"`)
	}
	return outHref, outETag, raw, nil
}

// DeleteEvent removes a calendar event from the CalDAV server.
func (c *CalDAVClient) DeleteEvent(ctx context.Context, endpointURL, href string, creds Credentials) error {
	cl, err := c.client(endpointURL, creds)
	if err != nil {
		return err
	}
	if err := cl.RemoveAll(ctx, href, nil); err != nil {
		if isAuthError(err) {
			return ErrAuthFailed
		}
		return err
	}
	return nil
}

// FullContact represents a bidirectional vCard contact with full fields.
type FullContact struct {
	UID    string   `json:"uid"`
	FN     string   `json:"fn"`
	Org    string   `json:"org,omitempty"`
	Title  string   `json:"title,omitempty"`
	Emails []string `json:"emails,omitempty"`
	Phones []string `json:"phones,omitempty"`
	Notes  string   `json:"notes,omitempty"`
}

// ParseFullVCard extracts full vCard fields (FN, ORG, TITLE, EMAIL, TEL, NOTE, UID).
func ParseFullVCard(raw string) (FullContact, error) {
	dec := vcard.NewDecoder(strings.NewReader(raw))
	card, err := dec.Decode()
	if err != nil {
		return FullContact{}, err
	}
	var out FullContact
	out.UID = card.Value(vcard.FieldUID)
	out.FN = strings.TrimSpace(card.Value(vcard.FieldFormattedName))
	out.Org = strings.TrimSpace(strings.ReplaceAll(card.Value(vcard.FieldOrganization), ";", " "))
	out.Title = strings.TrimSpace(card.Value(vcard.FieldTitle))
	out.Notes = strings.TrimSpace(card.Value(vcard.FieldNote))
	for _, f := range card[vcard.FieldEmail] {
		if v := strings.TrimSpace(f.Value); v != "" {
			out.Emails = append(out.Emails, v)
		}
	}
	for _, f := range card[vcard.FieldTelephone] {
		if v := strings.TrimSpace(f.Value); v != "" {
			out.Phones = append(out.Phones, v)
		}
	}
	return out, nil
}

// BuildVCard serializes a FullContact to vCard 3.0.
func BuildVCard(c FullContact) (vcard.Card, string, error) {
	if strings.TrimSpace(c.FN) == "" && len(c.Emails) == 0 {
		return nil, "", errors.New("vcard: name or email is required")
	}
	if c.UID == "" {
		c.UID = GenerateUID()
	}
	card := make(vcard.Card)
	card.SetValue(vcard.FieldVersion, "3.0")
	card.SetValue(vcard.FieldUID, c.UID)
	fn := strings.TrimSpace(c.FN)
	if fn == "" && len(c.Emails) > 0 {
		fn = c.Emails[0]
	}
	card.SetValue(vcard.FieldFormattedName, fn)
	if c.Org != "" {
		card.SetValue(vcard.FieldOrganization, c.Org)
	}
	if c.Title != "" {
		card.SetValue(vcard.FieldTitle, c.Title)
	}
	if c.Notes != "" {
		card.SetValue(vcard.FieldNote, c.Notes)
	}
	for i, email := range c.Emails {
		email = strings.TrimSpace(email)
		if email == "" {
			continue
		}
		f := &vcard.Field{Value: email, Params: vcard.Params{vcard.ParamType: {"INTERNET"}}}
		if i == 0 {
			f.Params.Add(vcard.ParamType, "PREF")
		}
		card.Add(vcard.FieldEmail, f)
	}
	for _, phone := range c.Phones {
		phone = strings.TrimSpace(phone)
		if phone == "" {
			continue
		}
		card.Add(vcard.FieldTelephone, &vcard.Field{Value: phone, Params: vcard.Params{vcard.ParamType: {"VOICE"}}})
	}
	var buf bytes.Buffer
	if err := vcard.NewEncoder(&buf).Encode(card); err != nil {
		return nil, "", err
	}
	return card, buf.String(), nil
}

// CardDAVWriter performs write operations (PUT/DELETE) on a CardDAV address book.
type CardDAVWriter struct {
	transport http.RoundTripper
	timeout   time.Duration
}

// NewCardDAVWriter creates a CardDAVWriter.
func NewCardDAVWriter(transport http.RoundTripper) *CardDAVWriter {
	return &CardDAVWriter{transport: transport, timeout: 30 * time.Second}
}

func (w *CardDAVWriter) client(endpointURL string, creds Credentials) (*carddav.Client, error) {
	u, err := NormalizeURL(endpointURL)
	if err != nil {
		return nil, err
	}
	d := &Discoverer{Transport: w.transport, Timeout: w.timeout}
	return carddav.NewClient(d.authHTTPClient(u, creds), u.String())
}

// PutContact creates or updates a vCard on the CardDAV server.
func (w *CardDAVWriter) PutContact(ctx context.Context, endpointURL, bookHref, href string, c FullContact, creds Credentials) (string, string, string, error) {
	cl, err := w.client(endpointURL, creds)
	if err != nil {
		return "", "", "", err
	}
	if c.UID == "" {
		c.UID = GenerateUID()
	}
	card, raw, err := BuildVCard(c)
	if err != nil {
		return "", "", "", err
	}
	target := strings.TrimSpace(href)
	if target == "" {
		target = path.Join(strings.TrimSuffix(bookHref, "/"), c.UID+".vcf")
		if !strings.HasPrefix(target, "/") {
			target = "/" + target
		}
	}
	obj, err := cl.PutAddressObject(ctx, target, card, nil)
	if err != nil {
		if isAuthError(err) {
			return "", "", "", ErrAuthFailed
		}
		return "", "", "", fmt.Errorf("carddav: put %s: %w", target, err)
	}
	outHref := target
	outETag := ""
	if obj != nil {
		if obj.Path != "" {
			outHref = obj.Path
		}
		outETag = strings.Trim(obj.ETag, `"`)
	}
	return outHref, outETag, raw, nil
}

// DeleteContact removes a vCard from the CardDAV server.
func (w *CardDAVWriter) DeleteContact(ctx context.Context, endpointURL, href string, creds Credentials) error {
	cl, err := w.client(endpointURL, creds)
	if err != nil {
		return err
	}
	// Resolve relative href if needed.
	if u, err := url.Parse(href); err == nil && u.Path != "" {
		href = u.Path
	}
	if err := cl.RemoveAll(ctx, href, nil); err != nil {
		if isAuthError(err) {
			return ErrAuthFailed
		}
		return err
	}
	return nil
}
