package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"
	"github.com/godwit-email/godwit/backend/conn"
	"github.com/godwit-email/godwit/core/events"
	gomail "github.com/godwit-email/godwit/core/mail"
	"github.com/godwit-email/godwit/core/store"
	"github.com/godwit-email/godwit/internal/dav"
)

const (
	DefaultCalDAVSyncIntervalSec = 900 // 15 minutes
)

var (
	ErrCalDAVNotFound        = errors.New("CalDAV account not found")
	ErrCalendarNotFound      = errors.New("calendar not found")
	ErrCalendarEventNotFound = errors.New("calendar event not found")
	ErrCalendarReadOnly      = errors.New("calendar is read-only")
)

// CalDAVAccount represents a linked or standalone CalDAV server connection.
type CalDAVAccount struct {
	ID              int64      `json:"id"`
	AccountID       int64      `json:"accountId"`
	Name            string     `json:"name"`
	URL             string     `json:"url"`
	AuthType        string     `json:"authType"`
	Username        string     `json:"username"`
	Status          string     `json:"status"` // ok, auth_required, error
	StatusDetail    string     `json:"statusDetail"`
	DiscoveryMethod string     `json:"discoveryMethod"`
	SyncIntervalSec int        `json:"syncIntervalSec"`
	LastSyncedAt    time.Time  `json:"lastSyncedAt"`
	Calendars       []Calendar `json:"calendars"`
}

// Calendar is one CalDAV calendar collection.
type Calendar struct {
	ID              int64  `json:"id"`
	CalDAVAccountID int64  `json:"caldavAccountId"`
	Href            string `json:"href"`
	Name            string `json:"name"`
	Description     string `json:"description"`
	Color           string `json:"color"`
	Enabled         bool   `json:"enabled"`
	ReadOnly        bool   `json:"readOnly"`
}

// CalendarEvent is a concrete (or expanded recurring) event instance.
type CalendarEvent struct {
	ID            int64          `json:"id"`
	CalendarID    int64          `json:"calendarId"`
	CalendarName  string         `json:"calendarName"`
	CalendarColor string         `json:"calendarColor"`
	UID           string         `json:"uid"`
	Href          string         `json:"href"`
	ETag          string         `json:"etag"`
	Summary       string         `json:"summary"`
	Description   string         `json:"description"`
	Location      string         `json:"location"`
	Start         time.Time      `json:"start"`
	End           time.Time      `json:"end"`
	AllDay        bool           `json:"allDay"`
	Timezone      string         `json:"timezone"`
	RRule         string         `json:"rrule"`
	Status        string         `json:"status"`
	Organizer     string         `json:"organizer"`
	Attendees     []dav.Attendee `json:"attendees"`
	Recurring     bool           `json:"recurring"`
}

// CalendarEventInput holds fields for creating or updating a calendar event.
type CalendarEventInput struct {
	CalendarID  int64          `json:"calendarId"`
	Summary     string         `json:"summary"`
	Description string         `json:"description"`
	Location    string         `json:"location"`
	Start       time.Time      `json:"start"`
	End         time.Time      `json:"end"`
	AllDay      bool           `json:"allDay"`
	Timezone    string         `json:"timezone"`
	RRule       string         `json:"rrule"`
	Attendees   []dav.Attendee `json:"attendees"`
}

// DAVDiscoveryStatus summarizes automatic CalDAV + CardDAV discovery for a mail account.
type DAVDiscoveryStatus struct {
	AccountID           int64          `json:"accountId"`
	CalDAV              *CalDAVAccount `json:"caldav,omitempty"`
	CardDAV             *AddressBook   `json:"carddav,omitempty"`
	CalDAVAuthRequired  bool           `json:"caldavAuthRequired"`
	CardDAVAuthRequired bool           `json:"carddavAuthRequired"`
	CalDAVError         string         `json:"caldavError,omitempty"`
	CardDAVError        string         `json:"carddavError,omitempty"`
}

// AvailabilitySlot represents a busy or free time window.
type AvailabilitySlot struct {
	Start   time.Time `json:"start"`
	End     time.Time `json:"end"`
	Busy    bool      `json:"busy"`
	Summary string    `json:"summary,omitempty"`
}

// CardDAVContactInput holds full vCard fields for creating or updating a CardDAV contact.
type CardDAVContactInput struct {
	CollectionID int64    `json:"collectionId"`
	FN           string   `json:"fn"`
	Org          string   `json:"org"`
	Title        string   `json:"title"`
	Emails       []string `json:"emails"`
	Phones       []string `json:"phones"`
	Notes        string   `json:"notes"`
}

// Test hooks for injecting mock DAV transport/resolver without touching real networks.
var (
	davTestDiscoverer func() *dav.Discoverer
	davTestTransport  func() http.RoundTripper
)

// SetDAVTestHooksForTest overrides DAV discovery and transport for unit tests.
func SetDAVTestHooksForTest(t interface{ Cleanup(func()) }, disc func() *dav.Discoverer, tr func() http.RoundTripper) {
	prevD, prevT := davTestDiscoverer, davTestTransport
	davTestDiscoverer, davTestTransport = disc, tr
	t.Cleanup(func() {
		davTestDiscoverer, davTestTransport = prevD, prevT
	})
}

func (s *Service) davDiscoverer() *dav.Discoverer {
	if davTestDiscoverer != nil {
		return davTestDiscoverer()
	}
	return dav.NewDiscoverer(conn.HTTPTransport())
}

func (s *Service) davTransport() http.RoundTripper {
	if davTestTransport != nil {
		return davTestTransport()
	}
	return conn.HTTPTransport()
}

func (s *Service) caldavKeyringUser(id int64) string {
	return s.installID + "/caldav:" + strconv.FormatInt(id, 10)
}

func (s *Service) notifyCalendarsChanged() {
	s.bus.Publish(events.Event{Type: events.CalendarsChanged})
}

func (s *Service) resolveCalDAVCredentials(ctx context.Context, acc CalDAVAccount) (dav.Credentials, error) {
	// 1. Prefer a dedicated DAV App Password if saved.
	if pw, err := keychainGet(s.caldavKeyringUser(acc.ID)); err == nil && pw != "" {
		return dav.Credentials{Username: acc.Username, Password: pw}, nil
	}
	// 2. Fallback to the linked mail account's IMAP credentials.
	if acc.AccountID != 0 {
		pw, err := keychainGet(s.keyringUser(acc.AccountID))
		if err != nil {
			return dav.Credentials{}, fmt.Errorf("read linked account credentials: %w", err)
		}
		return dav.Credentials{Username: acc.Username, Password: pw}, nil
	}
	return dav.Credentials{}, errors.New("no CalDAV credentials available")
}

// autoDiscoverAccountDAV runs non-blocking zero-config CalDAV + CardDAV discovery
// after a new email account is added.
func (s *Service) autoDiscoverAccountDAV(accountID int64) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	if _, err := s.DiscoverAccountDAV(ctx, accountID); err != nil {
		slog.Debug("auto DAV discovery completed with notice", "account_id", accountID, "err", err)
	}
}

// DiscoverAccountDAV runs cascading RFC 6764 + Mailcow/SOGo discovery for both
// CalDAV and CardDAV on an existing email account, reusing its IMAP credentials.
// On HTTP 401 Unauthorized, it persists status='auth_required' along with the
// discovered URL so the UI can show a non-blocking DAV App Password prompt.
func (s *Service) DiscoverAccountDAV(ctx context.Context, accountID int64) (DAVDiscoveryStatus, error) {
	ctx, end, err := s.begin(ctx, 0)
	if err != nil {
		return DAVDiscoveryStatus{}, err
	}
	defer end()

	acc, err := s.accountByID(ctx, accountID)
	if err != nil {
		return DAVDiscoveryStatus{}, err
	}

	pw, _ := keychainGet(s.keyringUser(acc.ID))
	username := acc.Username
	if username == "" {
		username = acc.Email
	}
	creds := dav.Credentials{Username: username, Password: pw}
	disc := s.davDiscoverer()

	status := DAVDiscoveryStatus{AccountID: acc.ID}

	// 1. Discover CalDAV.
	calRes, calErr := disc.Discover(ctx, dav.DiscoverInput{
		Kind:     dav.KindCalDAV,
		Email:    acc.Email,
		IMAPHost: acc.Receiving.Host,
		Creds:    creds,
	})
	if calErr == nil {
		calAcc, err := s.upsertDiscoveredCalDAV(ctx, acc, calRes)
		if err == nil {
			status.CalDAV = &calAcc
			if syncErr := s.syncCalDAVAccountLocked(ctx, calAcc); syncErr != nil {
				slog.Warn("initial CalDAV sync failed", "account_id", acc.ID, "err", syncErr)
				status.CalDAVError = syncErr.Error()
			}
			if refreshed, rerr := s.getCalDAVAccount(ctx, calAcc.ID); rerr == nil {
				status.CalDAV = &refreshed
			}
		} else {
			status.CalDAVError = err.Error()
		}
	} else {
		var authErr *dav.AuthRequiredError
		if errors.As(calErr, &authErr) {
			status.CalDAVAuthRequired = true
			status.CalDAVError = authErr.Error()
			if calAcc, err := s.upsertCalDAVAuthRequired(ctx, acc, authErr.EndpointURL, authErr.Method); err == nil {
				status.CalDAV = &calAcc
			}
		} else {
			status.CalDAVError = calErr.Error()
		}
	}

	// 2. Discover CardDAV (auto-link to Godwit's Contacts & compose autocomplete).
	cardRes, cardErr := disc.Discover(ctx, dav.DiscoverInput{
		Kind:     dav.KindCardDAV,
		Email:    acc.Email,
		IMAPHost: acc.Receiving.Host,
		Creds:    creds,
	})
	if cardErr == nil {
		ab, err := s.upsertDiscoveredCardDAV(ctx, acc, cardRes)
		if err == nil {
			status.CardDAV = &ab
			_ = s.SyncAddressBook(ctx, ab.ID)
			if refreshed, rerr := s.addressBookByID(ctx, ab.ID); rerr == nil {
				status.CardDAV = &refreshed
			}
		} else {
			status.CardDAVError = err.Error()
		}
	} else {
		var authErr *dav.AuthRequiredError
		if errors.As(cardErr, &authErr) {
			status.CardDAVAuthRequired = true
			status.CardDAVError = authErr.Error()
			if ab, err := s.upsertCardDAVAuthRequired(ctx, acc, authErr.EndpointURL); err == nil {
				status.CardDAV = &ab
			}
		} else {
			status.CardDAVError = cardErr.Error()
		}
	}

	s.notifyCalendarsChanged()
	return status, nil
}

func (s *Service) accountByID(ctx context.Context, id int64) (Account, error) {
	accs, err := s.ListAccounts(ctx)
	if err != nil {
		return Account{}, err
	}
	for _, a := range accs {
		if a.ID == id {
			return a, nil
		}
	}
	return Account{}, ErrAccountNotFound
}

func (s *Service) upsertDiscoveredCalDAV(ctx context.Context, acc Account, res *dav.DiscoverResult) (CalDAVAccount, error) {
	name := acc.Name
	if name == "" {
		name = acc.Email
	}
	username := acc.Username
	if username == "" {
		username = acc.Email
	}
	now := time.Now().Unix()

	rows, err := s.db.Query(ctx, "SELECT id FROM caldav_accounts WHERE account_id = ?", acc.ID)
	if err != nil {
		return CalDAVAccount{}, err
	}
	var calAccID int64
	if len(rows.Values) > 0 {
		calAccID = store.Int(rows.Values[0][0])
		if _, err := s.db.Execute(ctx, `UPDATE caldav_accounts
			SET name = ?, url = ?, username = ?, status = 'ok', status_detail = '', discovery_method = ?
			WHERE id = ?`, name, res.EndpointURL, username, res.Method, calAccID); err != nil {
			return CalDAVAccount{}, err
		}
	} else {
		r, err := s.db.Execute(ctx, `INSERT INTO caldav_accounts(account_id, name, url, auth_type, username, status, status_detail, discovery_method, sync_interval_sec, created_at)
			VALUES (?, ?, ?, 'password', ?, 'ok', '', ?, ?, ?)`,
			acc.ID, name, res.EndpointURL, username, res.Method, DefaultCalDAVSyncIntervalSec, now)
		if err != nil {
			return CalDAVAccount{}, err
		}
		calAccID = r.LastInsertID
	}

	var stmts []sqlite.Statement
	for _, col := range res.Collections {
		colName := col.Name
		if colName == "" {
			colName = col.Href
		}
		color := col.Color
		if color == "" {
			color = "#3b82f6"
		}
		stmts = append(stmts, sqlite.Statement{
			SQL: `INSERT INTO calendars(caldav_account_id, href, name, description, color, enabled, read_only)
				VALUES (?, ?, ?, ?, ?, 1, ?)
				ON CONFLICT(caldav_account_id, href) DO UPDATE SET
					name = excluded.name,
					description = excluded.description,
					color = excluded.color,
					read_only = excluded.read_only`,
			Args: []any{calAccID, col.Href, colName, col.Description, color, b2i(col.ReadOnly)},
		})
	}
	if len(stmts) > 0 {
		if _, err := s.db.Transaction(ctx, stmts); err != nil {
			return CalDAVAccount{}, err
		}
	}
	return s.getCalDAVAccount(ctx, calAccID)
}

func (s *Service) upsertCalDAVAuthRequired(ctx context.Context, acc Account, discoveredURL, method string) (CalDAVAccount, error) {
	name := acc.Name
	if name == "" {
		name = acc.Email
	}
	username := acc.Username
	if username == "" {
		username = acc.Email
	}
	detail := "Authentication required (401). Enter a dedicated DAV App Password or override URL."
	rows, err := s.db.Query(ctx, "SELECT id FROM caldav_accounts WHERE account_id = ?", acc.ID)
	if err != nil {
		return CalDAVAccount{}, err
	}
	var calAccID int64
	if len(rows.Values) > 0 {
		calAccID = store.Int(rows.Values[0][0])
		if _, err := s.db.Execute(ctx, `UPDATE caldav_accounts
			SET url = ?, status = 'auth_required', status_detail = ?, discovery_method = ?
			WHERE id = ?`, discoveredURL, detail, method, calAccID); err != nil {
			return CalDAVAccount{}, err
		}
	} else {
		r, err := s.db.Execute(ctx, `INSERT INTO caldav_accounts(account_id, name, url, auth_type, username, status, status_detail, discovery_method, sync_interval_sec, created_at)
			VALUES (?, ?, ?, 'password', ?, 'auth_required', ?, ?, ?, ?)`,
			acc.ID, name, discoveredURL, username, detail, method, DefaultCalDAVSyncIntervalSec, time.Now().Unix())
		if err != nil {
			return CalDAVAccount{}, err
		}
		calAccID = r.LastInsertID
	}
	return s.getCalDAVAccount(ctx, calAccID)
}

func (s *Service) upsertDiscoveredCardDAV(ctx context.Context, acc Account, res *dav.DiscoverResult) (AddressBook, error) {
	name := acc.Name
	if name == "" {
		name = acc.Email
	}
	username := acc.Username
	if username == "" {
		username = acc.Email
	}
	abURL := res.EndpointURL
	if res.HomeSetPath != "" {
		if base, perr := dav.NormalizeURL(res.EndpointURL); perr == nil {
			if resolved, rerr := base.Parse(res.HomeSetPath); rerr == nil {
				abURL = resolved.String()
			}
		}
	}
	rows, err := s.db.Query(ctx, "SELECT id FROM address_books WHERE account_id = ?", acc.ID)
	if err != nil {
		return AddressBook{}, err
	}
	var abID int64
	if len(rows.Values) > 0 {
		abID = store.Int(rows.Values[0][0])
		if _, err := s.db.Execute(ctx, `UPDATE address_books SET url = ?, username = ?, status = 'ok', status_detail = '' WHERE id = ?`,
			abURL, username, abID); err != nil {
			return AddressBook{}, err
		}
	} else {
		r, err := s.db.Execute(ctx, `INSERT INTO address_books(preset, name, url, auth_type, username, sort_order, status, status_detail, created_at, account_id)
			VALUES ('custom', ?, ?, 'password', ?, 0, 'ok', '', ?, ?)`,
			name, abURL, username, time.Now().Unix(), acc.ID)
		if err != nil {
			return AddressBook{}, err
		}
		abID = r.LastInsertID
	}

	var stmts []sqlite.Statement
	for _, col := range res.Collections {
		colName := col.Name
		if colName == "" {
			colName = col.Href
		}
		stmts = append(stmts, sqlite.Statement{
			SQL: `INSERT INTO address_book_collections(address_book_id, href, name, enabled)
				VALUES (?, ?, ?, 1)
				ON CONFLICT(address_book_id, href) DO UPDATE SET name = excluded.name`,
			Args: []any{abID, col.Href, colName},
		})
	}
	if len(stmts) > 0 {
		if _, err := s.db.Transaction(ctx, stmts); err != nil {
			return AddressBook{}, err
		}
	}
	s.notifyAddressBooksChanged(ctx)
	return s.addressBookByID(ctx, abID)
}

func (s *Service) upsertCardDAVAuthRequired(ctx context.Context, acc Account, discoveredURL string) (AddressBook, error) {
	name := acc.Name
	if name == "" {
		name = acc.Email
	}
	username := acc.Username
	if username == "" {
		username = acc.Email
	}
	detail := "Authentication required (401). Enter a dedicated DAV App Password or override URL."
	rows, err := s.db.Query(ctx, "SELECT id FROM address_books WHERE account_id = ?", acc.ID)
	if err != nil {
		return AddressBook{}, err
	}
	var abID int64
	if len(rows.Values) > 0 {
		abID = store.Int(rows.Values[0][0])
		_, _ = s.db.Execute(ctx, `UPDATE address_books SET url = ?, status = 'auth_required', status_detail = ? WHERE id = ?`,
			discoveredURL, detail, abID)
	} else {
		r, err := s.db.Execute(ctx, `INSERT INTO address_books(preset, name, url, auth_type, username, sort_order, status, status_detail, created_at, account_id)
			VALUES ('custom', ?, ?, 'password', ?, 0, 'auth_required', ?, ?, ?)`,
			name, discoveredURL, username, detail, time.Now().Unix(), acc.ID)
		if err != nil {
			return AddressBook{}, err
		}
		abID = r.LastInsertID
	}
	s.notifyAddressBooksChanged(ctx)
	return s.addressBookByID(ctx, abID)
}

func (s *Service) addressBookByID(ctx context.Context, id int64) (AddressBook, error) {
	books, err := s.ListAddressBooks(ctx)
	if err != nil {
		return AddressBook{}, err
	}
	for _, b := range books {
		if b.ID == id {
			return b, nil
		}
	}
	return AddressBook{}, ErrAddressBookNotFound
}

// ListCalDAVAccounts returns all configured CalDAV accounts and their calendars.
func (s *Service) ListCalDAVAccounts(ctx context.Context) ([]CalDAVAccount, error) {
	ctx, end, err := s.begin(ctx, 0)
	if err != nil {
		return nil, err
	}
	defer end()

	rows, err := s.db.Query(ctx, `SELECT id, COALESCE(account_id, 0), name, url, auth_type, username, status, status_detail, discovery_method, sync_interval_sec, last_synced_at
		FROM caldav_accounts ORDER BY id`)
	if err != nil {
		return nil, err
	}
	out := make([]CalDAVAccount, 0, len(rows.Values))
	for _, r := range rows.Values {
		acc := scanCalDAVAccount(r)
		cals, err := s.listCalendarsForAccount(ctx, acc.ID)
		if err != nil {
			return nil, err
		}
		acc.Calendars = cals
		out = append(out, acc)
	}
	return out, nil
}

func (s *Service) getCalDAVAccount(ctx context.Context, id int64) (CalDAVAccount, error) {
	rows, err := s.db.Query(ctx, `SELECT id, COALESCE(account_id, 0), name, url, auth_type, username, status, status_detail, discovery_method, sync_interval_sec, last_synced_at
		FROM caldav_accounts WHERE id = ?`, id)
	if err != nil {
		return CalDAVAccount{}, err
	}
	if len(rows.Values) == 0 {
		return CalDAVAccount{}, ErrCalDAVNotFound
	}
	acc := scanCalDAVAccount(rows.Values[0])
	cals, err := s.listCalendarsForAccount(ctx, acc.ID)
	if err != nil {
		return CalDAVAccount{}, err
	}
	acc.Calendars = cals
	return acc, nil
}

func scanCalDAVAccount(r []any) CalDAVAccount {
	var syncedAt time.Time
	if ts := store.Int(r[10]); ts > 0 {
		syncedAt = time.Unix(ts, 0)
	}
	return CalDAVAccount{
		ID:              store.Int(r[0]),
		AccountID:       store.Int(r[1]),
		Name:            store.Str(r[2]),
		URL:             store.Str(r[3]),
		AuthType:        store.Str(r[4]),
		Username:        store.Str(r[5]),
		Status:          store.Str(r[6]),
		StatusDetail:    store.Str(r[7]),
		DiscoveryMethod: store.Str(r[8]),
		SyncIntervalSec: int(store.Int(r[9])),
		LastSyncedAt:    syncedAt,
	}
}

func (s *Service) listCalendarsForAccount(ctx context.Context, caldavAccountID int64) ([]Calendar, error) {
	rows, err := s.db.Query(ctx, `SELECT id, caldav_account_id, href, name, description, color, enabled, read_only
		FROM calendars WHERE caldav_account_id = ? ORDER BY id`, caldavAccountID)
	if err != nil {
		return nil, err
	}
	out := make([]Calendar, 0, len(rows.Values))
	for _, r := range rows.Values {
		out = append(out, Calendar{
			ID:              store.Int(r[0]),
			CalDAVAccountID: store.Int(r[1]),
			Href:            store.Str(r[2]),
			Name:            store.Str(r[3]),
			Description:     store.Str(r[4]),
			Color:           store.Str(r[5]),
			Enabled:         store.Int(r[6]) != 0,
			ReadOnly:        store.Int(r[7]) != 0,
		})
	}
	return out, nil
}

// UpdateCalDAVAuth saves a dedicated DAV App Password and/or overrides the URL
// (e.g. after a 401 Unauthorized on Mailcow with 2FA), re-discovers collections, and syncs.
func (s *Service) UpdateCalDAVAuth(ctx context.Context, caldavAccountID int64, overrideURL, username, appPassword string) (CalDAVAccount, error) {
	ctx, end, err := s.begin(ctx, 0)
	if err != nil {
		return CalDAVAccount{}, err
	}
	defer end()

	acc, err := s.getCalDAVAccount(ctx, caldavAccountID)
	if err != nil {
		return CalDAVAccount{}, err
	}
	if strings.TrimSpace(overrideURL) != "" {
		acc.URL = strings.TrimSpace(overrideURL)
	}
	if strings.TrimSpace(username) != "" {
		acc.Username = strings.TrimSpace(username)
	}
	if appPassword != "" {
		if err := keychainSet(s.caldavKeyringUser(acc.ID), appPassword); err != nil {
			return CalDAVAccount{}, fmt.Errorf("save DAV app password: %w", err)
		}
	}

	creds, err := s.resolveCalDAVCredentials(ctx, acc)
	if err != nil {
		return CalDAVAccount{}, err
	}

	res, err := s.davDiscoverer().Discover(ctx, dav.DiscoverInput{
		Kind:        dav.KindCalDAV,
		OverrideURL: acc.URL,
		Creds:       creds,
	})
	if err != nil {
		status := "error"
		if errors.Is(err, dav.ErrAuthFailed) {
			status = "auth_required"
		}
		_, _ = s.db.Execute(ctx, `UPDATE caldav_accounts SET url = ?, username = ?, status = ?, status_detail = ? WHERE id = ?`,
			acc.URL, acc.Username, status, err.Error(), acc.ID)
		s.notifyCalendarsChanged()
		return CalDAVAccount{}, err
	}

	if _, err := s.db.Execute(ctx, `UPDATE caldav_accounts SET url = ?, username = ?, status = 'ok', status_detail = '', discovery_method = ? WHERE id = ?`,
		res.EndpointURL, acc.Username, res.Method, acc.ID); err != nil {
		return CalDAVAccount{}, err
	}
	for _, col := range res.Collections {
		colName := col.Name
		if colName == "" {
			colName = col.Href
		}
		color := col.Color
		if color == "" {
			color = "#3b82f6"
		}
		_, _ = s.db.Execute(ctx, `INSERT INTO calendars(caldav_account_id, href, name, description, color, enabled, read_only)
			VALUES (?, ?, ?, ?, ?, 1, ?)
			ON CONFLICT(caldav_account_id, href) DO UPDATE SET name = excluded.name, color = excluded.color, read_only = excluded.read_only`,
			acc.ID, col.Href, colName, col.Description, color, b2i(col.ReadOnly))
	}

	updated, err := s.getCalDAVAccount(ctx, acc.ID)
	if err != nil {
		return CalDAVAccount{}, err
	}
	if err := s.syncCalDAVAccountLocked(ctx, updated); err != nil {
		return updated, err
	}
	s.notifyCalendarsChanged()
	return s.getCalDAVAccount(ctx, acc.ID)
}

// SetCalDAVSyncInterval updates the background sync interval (seconds, minimum 60).
func (s *Service) SetCalDAVSyncInterval(ctx context.Context, caldavAccountID int64, intervalSec int) error {
	ctx, end, err := s.begin(ctx, 0)
	if err != nil {
		return err
	}
	defer end()

	if intervalSec < 60 {
		intervalSec = 60
	}
	_, err = s.db.Execute(ctx, `UPDATE caldav_accounts SET sync_interval_sec = ? WHERE id = ?`, intervalSec, caldavAccountID)
	if err == nil {
		s.notifyCalendarsChanged()
	}
	return err
}

// SetCalendarEnabled toggles whether a calendar is visible and synced.
func (s *Service) SetCalendarEnabled(ctx context.Context, calendarID int64, enabled bool) error {
	ctx, end, err := s.begin(ctx, 0)
	if err != nil {
		return err
	}
	defer end()

	_, err = s.db.Execute(ctx, `UPDATE calendars SET enabled = ? WHERE id = ?`, b2i(enabled), calendarID)
	if err == nil {
		s.notifyCalendarsChanged()
	}
	return err
}

// SyncCalDAVAccount performs incremental sync (RFC 6578 sync-collection / ETag) for a CalDAV account.
func (s *Service) SyncCalDAVAccount(ctx context.Context, caldavAccountID int64) error {
	ctx, end, err := s.begin(ctx, 0)
	if err != nil {
		return err
	}
	defer end()

	acc, err := s.getCalDAVAccount(ctx, caldavAccountID)
	if err != nil {
		return err
	}
	err = s.syncCalDAVAccountLocked(ctx, acc)
	s.notifyCalendarsChanged()
	return err
}

func (s *Service) syncCalDAVAccountLocked(ctx context.Context, acc CalDAVAccount) error {
	creds, err := s.resolveCalDAVCredentials(ctx, acc)
	if err != nil {
		_, _ = s.db.Execute(ctx, `UPDATE caldav_accounts SET status = 'auth_required', status_detail = ? WHERE id = ?`, err.Error(), acc.ID)
		return err
	}

	client := dav.NewCalDAVClient(s.davTransport())

	rows, err := s.db.Query(ctx, `SELECT id, href, sync_token FROM calendars WHERE caldav_account_id = ? AND enabled = 1`, acc.ID)
	if err != nil {
		return err
	}

	for _, r := range rows.Values {
		calID := store.Int(r[0])
		calHref := store.Str(r[1])
		syncToken := store.Str(r[2])

		res, err := client.SyncCalendar(ctx, acc.URL, calHref, syncToken, creds)
		if err != nil {
			status := "error"
			if errors.Is(err, dav.ErrAuthFailed) {
				status = "auth_required"
			}
			_, _ = s.db.Execute(ctx, `UPDATE caldav_accounts SET status = ?, status_detail = ? WHERE id = ?`, status, err.Error(), acc.ID)
			return err
		}

		var stmts []sqlite.Statement
		if res.FullSync {
			// Track seen hrefs so removed events are pruned on full sync.
			seen := make(map[string]struct{}, len(res.Upserted))
			for _, item := range res.Upserted {
				seen[item.Href] = struct{}{}
			}
			existing, qerr := s.db.Query(ctx, `SELECT href FROM calendar_events WHERE calendar_id = ?`, calID)
			if qerr == nil {
				for _, er := range existing.Values {
					h := store.Str(er[0])
					if _, ok := seen[h]; !ok {
						stmts = append(stmts, sqlite.Statement{
							SQL:  `DELETE FROM calendar_events WHERE calendar_id = ? AND href = ?`,
							Args: []any{calID, h},
						})
					}
				}
			}
		}

		for _, delHref := range res.Deleted {
			stmts = append(stmts, sqlite.Statement{
				SQL:  `DELETE FROM calendar_events WHERE calendar_id = ? AND href = ?`,
				Args: []any{calID, delHref},
			})
		}

		now := time.Now().Unix()
		for _, item := range res.Upserted {
			if len(item.Events) == 0 {
				continue
			}
			ev := item.Events[0]
			attJSON, _ := json.Marshal(ev.Attendees)
			stmts = append(stmts, sqlite.Statement{
				SQL: `INSERT INTO calendar_events(calendar_id, uid, href, etag, summary, description, location, start_at, end_at, all_day, timezone, rrule, status, organizer, attendees_json, raw_ics, updated_at)
					VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
					ON CONFLICT(calendar_id, href) DO UPDATE SET
						uid = excluded.uid,
						etag = excluded.etag,
						summary = excluded.summary,
						description = excluded.description,
						location = excluded.location,
						start_at = excluded.start_at,
						end_at = excluded.end_at,
						all_day = excluded.all_day,
						timezone = excluded.timezone,
						rrule = excluded.rrule,
						status = excluded.status,
						organizer = excluded.organizer,
						attendees_json = excluded.attendees_json,
						raw_ics = excluded.raw_ics,
						updated_at = excluded.updated_at`,
				Args: []any{
					calID, ev.UID, item.Href, item.ETag, ev.Summary, ev.Description, ev.Location,
					ev.Start.Unix(), ev.End.Unix(), b2i(ev.AllDay), ev.Timezone, ev.RRule,
					ev.Status, ev.Organizer, string(attJSON), item.RawICS, now,
				},
			})
		}

		if res.NextSyncToken != "" {
			stmts = append(stmts, sqlite.Statement{
				SQL:  `UPDATE calendars SET sync_token = ? WHERE id = ?`,
				Args: []any{res.NextSyncToken, calID},
			})
		}

		if len(stmts) > 0 {
			if _, err := s.db.Transaction(ctx, stmts); err != nil {
				return err
			}
		}
	}

	_, err = s.db.Execute(ctx, `UPDATE caldav_accounts SET status = 'ok', status_detail = '', last_synced_at = ? WHERE id = ?`,
		time.Now().Unix(), acc.ID)
	return err
}

// ListCalendarEvents returns all events overlapping [start, end), expanding RRULE recurrences.
func (s *Service) ListCalendarEvents(ctx context.Context, start, end time.Time, calendarIDs []int64, query string) ([]CalendarEvent, error) {
	ctx, endFn, err := s.begin(ctx, 0)
	if err != nil {
		return nil, err
	}
	defer endFn()

	sqlQ := `SELECT e.id, e.calendar_id, c.name, c.color, e.uid, e.href, e.etag,
			e.summary, e.description, e.location, e.start_at, e.end_at, e.all_day,
			e.timezone, e.rrule, e.status, e.organizer, e.attendees_json
		FROM calendar_events e
		JOIN calendars c ON c.id = e.calendar_id
		WHERE c.enabled = 1
		  AND (e.rrule != '' OR (e.end_at > ? AND e.start_at < ?))`
	args := []any{start.Unix(), end.Unix()}

	rows, err := s.db.Query(ctx, sqlQ, args...)
	if err != nil {
		return nil, err
	}

	qLower := strings.ToLower(strings.TrimSpace(query))
	var out []CalendarEvent
	for _, r := range rows.Values {
		calID := store.Int(r[1])
		if len(calendarIDs) > 0 && !slices.Contains(calendarIDs, calID) {
			continue
		}
		var attendees []dav.Attendee
		_ = json.Unmarshal([]byte(store.Str(r[17])), &attendees)

		ed := dav.EventData{
			UID:         store.Str(r[4]),
			Summary:     store.Str(r[7]),
			Description: store.Str(r[8]),
			Location:    store.Str(r[9]),
			Start:       time.Unix(store.Int(r[10]), 0).UTC(),
			End:         time.Unix(store.Int(r[11]), 0).UTC(),
			AllDay:      store.Int(r[12]) != 0,
			Timezone:    store.Str(r[13]),
			RRule:       store.Str(r[14]),
			Status:      store.Str(r[15]),
			Organizer:   store.Str(r[16]),
			Attendees:   attendees,
		}
		if qLower != "" {
			haystack := strings.ToLower(ed.Summary + " " + ed.Description + " " + ed.Location + " " + ed.Organizer)
			if !strings.Contains(haystack, qLower) {
				continue
			}
		}

		instances := dav.ExpandRecurrences(ed, start, end)
		for _, inst := range instances {
			out = append(out, CalendarEvent{
				ID:            store.Int(r[0]),
				CalendarID:    calID,
				CalendarName:  store.Str(r[2]),
				CalendarColor: store.Str(r[3]),
				UID:           ed.UID,
				Href:          store.Str(r[5]),
				ETag:          store.Str(r[6]),
				Summary:       ed.Summary,
				Description:   ed.Description,
				Location:      ed.Location,
				Start:         inst.InstanceStart,
				End:           inst.InstanceEnd,
				AllDay:        ed.AllDay,
				Timezone:      ed.Timezone,
				RRule:         ed.RRule,
				Status:        ed.Status,
				Organizer:     ed.Organizer,
				Attendees:     ed.Attendees,
				Recurring:     inst.Recurring,
			})
		}
	}

	slices.SortFunc(out, func(a, b CalendarEvent) int {
		if a.Start.Before(b.Start) {
			return -1
		}
		if a.Start.After(b.Start) {
			return 1
		}
		return strings.Compare(a.Summary, b.Summary)
	})
	return out, nil
}

// CheckAvailability computes busy blocks and free slots within [start, end).
func (s *Service) CheckAvailability(ctx context.Context, start, end time.Time) ([]AvailabilitySlot, error) {
	evts, err := s.ListCalendarEvents(ctx, start, end, nil, "")
	if err != nil {
		return nil, err
	}
	var slots []AvailabilitySlot
	cursor := start
	for _, ev := range evts {
		if strings.EqualFold(ev.Status, "CANCELLED") {
			continue
		}
		evStart := ev.Start
		if evStart.Before(start) {
			evStart = start
		}
		evEnd := ev.End
		if evEnd.After(end) {
			evEnd = end
		}
		if evStart.After(cursor) {
			slots = append(slots, AvailabilitySlot{Start: cursor, End: evStart, Busy: false})
		}
		slots = append(slots, AvailabilitySlot{Start: evStart, End: evEnd, Busy: true, Summary: ev.Summary})
		if evEnd.After(cursor) {
			cursor = evEnd
		}
	}
	if cursor.Before(end) {
		slots = append(slots, AvailabilitySlot{Start: cursor, End: end, Busy: false})
	}
	return slots, nil
}

// CreateCalendarEvent creates a new event on the CalDAV server and caches it locally.
func (s *Service) CreateCalendarEvent(ctx context.Context, in CalendarEventInput) (CalendarEvent, error) {
	ctx, end, err := s.begin(ctx, 0)
	if err != nil {
		return CalendarEvent{}, err
	}
	defer end()

	cal, acc, creds, err := s.resolveCalendarTarget(ctx, in.CalendarID)
	if err != nil {
		return CalendarEvent{}, err
	}
	if cal.ReadOnly {
		return CalendarEvent{}, ErrCalendarReadOnly
	}

	ed := dav.EventData{
		UID:         dav.GenerateUID(),
		Summary:     strings.TrimSpace(in.Summary),
		Description: in.Description,
		Location:    in.Location,
		Start:       in.Start,
		End:         in.End,
		AllDay:      in.AllDay,
		Timezone:    in.Timezone,
		RRule:       in.RRule,
		Status:      "CONFIRMED",
		Attendees:   in.Attendees,
	}

	client := dav.NewCalDAVClient(s.davTransport())
	href, etag, rawICS, err := client.PutEvent(ctx, acc.URL, cal.Href, "", ed, creds)
	if err != nil {
		return CalendarEvent{}, err
	}

	attJSON, _ := json.Marshal(ed.Attendees)
	r, err := s.db.Execute(ctx, `INSERT INTO calendar_events(calendar_id, uid, href, etag, summary, description, location, start_at, end_at, all_day, timezone, rrule, status, organizer, attendees_json, raw_ics, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		cal.ID, ed.UID, href, etag, ed.Summary, ed.Description, ed.Location,
		ed.Start.Unix(), ed.End.Unix(), b2i(ed.AllDay), ed.Timezone, ed.RRule,
		ed.Status, ed.Organizer, string(attJSON), rawICS, time.Now().Unix())
	if err != nil {
		return CalendarEvent{}, err
	}

	s.notifyCalendarsChanged()
	return CalendarEvent{
		ID:            r.LastInsertID,
		CalendarID:    cal.ID,
		CalendarName:  cal.Name,
		CalendarColor: cal.Color,
		UID:           ed.UID,
		Href:          href,
		ETag:          etag,
		Summary:       ed.Summary,
		Description:   ed.Description,
		Location:      ed.Location,
		Start:         ed.Start,
		End:           ed.End,
		AllDay:        ed.AllDay,
		Timezone:      ed.Timezone,
		RRule:         ed.RRule,
		Status:        ed.Status,
		Attendees:     ed.Attendees,
		Recurring:     ed.RRule != "",
	}, nil
}

// UpdateCalendarEvent updates an existing event on the CalDAV server and local SQLite cache.
func (s *Service) UpdateCalendarEvent(ctx context.Context, eventID int64, in CalendarEventInput) (CalendarEvent, error) {
	ctx, end, err := s.begin(ctx, 0)
	if err != nil {
		return CalendarEvent{}, err
	}
	defer end()

	rows, err := s.db.Query(ctx, `SELECT calendar_id, uid, href FROM calendar_events WHERE id = ?`, eventID)
	if err != nil {
		return CalendarEvent{}, err
	}
	if len(rows.Values) == 0 {
		return CalendarEvent{}, ErrCalendarEventNotFound
	}
	calID := store.Int(rows.Values[0][0])
	uid := store.Str(rows.Values[0][1])
	href := store.Str(rows.Values[0][2])

	cal, acc, creds, err := s.resolveCalendarTarget(ctx, calID)
	if err != nil {
		return CalendarEvent{}, err
	}
	if cal.ReadOnly {
		return CalendarEvent{}, ErrCalendarReadOnly
	}

	ed := dav.EventData{
		UID:         uid,
		Summary:     strings.TrimSpace(in.Summary),
		Description: in.Description,
		Location:    in.Location,
		Start:       in.Start,
		End:         in.End,
		AllDay:      in.AllDay,
		Timezone:    in.Timezone,
		RRule:       in.RRule,
		Status:      "CONFIRMED",
		Attendees:   in.Attendees,
	}

	client := dav.NewCalDAVClient(s.davTransport())
	newHref, etag, rawICS, err := client.PutEvent(ctx, acc.URL, cal.Href, href, ed, creds)
	if err != nil {
		return CalendarEvent{}, err
	}

	attJSON, _ := json.Marshal(ed.Attendees)
	if _, err := s.db.Execute(ctx, `UPDATE calendar_events
		SET href = ?, etag = ?, summary = ?, description = ?, location = ?, start_at = ?, end_at = ?, all_day = ?, timezone = ?, rrule = ?, attendees_json = ?, raw_ics = ?, updated_at = ?
		WHERE id = ?`,
		newHref, etag, ed.Summary, ed.Description, ed.Location,
		ed.Start.Unix(), ed.End.Unix(), b2i(ed.AllDay), ed.Timezone, ed.RRule,
		string(attJSON), rawICS, time.Now().Unix(), eventID); err != nil {
		return CalendarEvent{}, err
	}

	s.notifyCalendarsChanged()
	return CalendarEvent{
		ID:            eventID,
		CalendarID:    cal.ID,
		CalendarName:  cal.Name,
		CalendarColor: cal.Color,
		UID:           uid,
		Href:          newHref,
		ETag:          etag,
		Summary:       ed.Summary,
		Description:   ed.Description,
		Location:      ed.Location,
		Start:         ed.Start,
		End:           ed.End,
		AllDay:        ed.AllDay,
		Timezone:      ed.Timezone,
		RRule:         ed.RRule,
		Status:        ed.Status,
		Attendees:     ed.Attendees,
		Recurring:     ed.RRule != "",
	}, nil
}

// DeleteCalendarEvent deletes an event from the CalDAV server and local SQLite cache.
func (s *Service) DeleteCalendarEvent(ctx context.Context, eventID int64) error {
	ctx, end, err := s.begin(ctx, 0)
	if err != nil {
		return err
	}
	defer end()

	rows, err := s.db.Query(ctx, `SELECT calendar_id, href FROM calendar_events WHERE id = ?`, eventID)
	if err != nil {
		return err
	}
	if len(rows.Values) == 0 {
		return ErrCalendarEventNotFound
	}
	calID := store.Int(rows.Values[0][0])
	href := store.Str(rows.Values[0][1])

	cal, acc, creds, err := s.resolveCalendarTarget(ctx, calID)
	if err != nil {
		return err
	}
	if cal.ReadOnly {
		return ErrCalendarReadOnly
	}

	client := dav.NewCalDAVClient(s.davTransport())
	if err := client.DeleteEvent(ctx, acc.URL, href, creds); err != nil {
		return err
	}
	if _, err := s.db.Execute(ctx, `DELETE FROM calendar_events WHERE id = ?`, eventID); err != nil {
		return err
	}
	s.notifyCalendarsChanged()
	return nil
}

func (s *Service) resolveCalendarTarget(ctx context.Context, calendarID int64) (Calendar, CalDAVAccount, dav.Credentials, error) {
	rows, err := s.db.Query(ctx, `SELECT id, caldav_account_id, href, name, description, color, enabled, read_only FROM calendars WHERE id = ?`, calendarID)
	if err != nil {
		return Calendar{}, CalDAVAccount{}, dav.Credentials{}, err
	}
	if len(rows.Values) == 0 {
		return Calendar{}, CalDAVAccount{}, dav.Credentials{}, ErrCalendarNotFound
	}
	r := rows.Values[0]
	cal := Calendar{
		ID:              store.Int(r[0]),
		CalDAVAccountID: store.Int(r[1]),
		Href:            store.Str(r[2]),
		Name:            store.Str(r[3]),
		Description:     store.Str(r[4]),
		Color:           store.Str(r[5]),
		Enabled:         store.Int(r[6]) != 0,
		ReadOnly:        store.Int(r[7]) != 0,
	}
	acc, err := s.getCalDAVAccount(ctx, cal.CalDAVAccountID)
	if err != nil {
		return Calendar{}, CalDAVAccount{}, dav.Credentials{}, err
	}
	creds, err := s.resolveCalDAVCredentials(ctx, acc)
	if err != nil {
		return Calendar{}, CalDAVAccount{}, dav.Credentials{}, err
	}
	return cal, acc, creds, nil
}

// CreateCardDAVContact creates a new contact on the CardDAV server and caches it
// into address_book_cards + address_book_emails (immediately available in Contacts & Compose).
func (s *Service) CreateCardDAVContact(ctx context.Context, in CardDAVContactInput) (int64, error) {
	ctx, end, err := s.begin(ctx, 0)
	if err != nil {
		return 0, err
	}
	defer end()

	colHref, abURL, creds, err := s.resolveAddressBookTarget(ctx, in.CollectionID)
	if err != nil {
		return 0, err
	}

	writer := dav.NewCardDAVWriter(s.davTransport())
	fc := dav.FullContact{
		UID:    dav.GenerateUID(),
		FN:     strings.TrimSpace(in.FN),
		Org:    strings.TrimSpace(in.Org),
		Title:  strings.TrimSpace(in.Title),
		Emails: in.Emails,
		Phones: in.Phones,
		Notes:  in.Notes,
	}
	href, etag, rawVCard, err := writer.PutContact(ctx, abURL, colHref, "", fc, creds)
	if err != nil {
		return 0, err
	}

	phonesJSON, _ := json.Marshal(fc.Phones)
	r, err := s.db.Execute(ctx, `INSERT INTO address_book_cards(collection_id, href, etag, fn, org, title, phones_json, notes, raw_vcard)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		in.CollectionID, href, etag, fc.FN, fc.Org, fc.Title, string(phonesJSON), fc.Notes, rawVCard)
	if err != nil {
		return 0, err
	}
	cardID := r.LastInsertID
	for i, em := range fc.Emails {
		key := gomail.AddrKey(em)
		if key == "" {
			continue
		}
		_, _ = s.db.Execute(ctx, `INSERT OR REPLACE INTO address_book_emails(card_id, pos, addr_key, pref) VALUES (?, ?, ?, ?)`,
			cardID, i, key, b2i(i == 0))
	}
	s.notifyAddressBooksChanged(ctx)
	return cardID, nil
}

// DeleteCardDAVContact deletes a contact from the CardDAV server and local SQLite cache.
func (s *Service) DeleteCardDAVContact(ctx context.Context, cardID int64) error {
	ctx, end, err := s.begin(ctx, 0)
	if err != nil {
		return err
	}
	defer end()

	rows, err := s.db.Query(ctx, `SELECT collection_id, href FROM address_book_cards WHERE id = ?`, cardID)
	if err != nil {
		return err
	}
	if len(rows.Values) == 0 {
		return errors.New("contact card not found")
	}
	colID := store.Int(rows.Values[0][0])
	href := store.Str(rows.Values[0][1])

	_, abURL, creds, err := s.resolveAddressBookTarget(ctx, colID)
	if err != nil {
		return err
	}
	writer := dav.NewCardDAVWriter(s.davTransport())
	if err := writer.DeleteContact(ctx, abURL, href, creds); err != nil {
		return err
	}
	if _, err := s.db.Execute(ctx, `DELETE FROM address_book_cards WHERE id = ?`, cardID); err != nil {
		return err
	}
	s.notifyAddressBooksChanged(ctx)
	return nil
}

func (s *Service) resolveAddressBookTarget(ctx context.Context, collectionID int64) (string, string, dav.Credentials, error) {
	rows, err := s.db.Query(ctx, `SELECT c.href, ab.id, ab.url, ab.username, COALESCE(ab.account_id, 0)
		FROM address_book_collections c
		JOIN address_books ab ON ab.id = c.address_book_id
		WHERE c.id = ?`, collectionID)
	if err != nil {
		return "", "", dav.Credentials{}, err
	}
	if len(rows.Values) == 0 {
		return "", "", dav.Credentials{}, ErrAddressBookNotFound
	}
	colHref := store.Str(rows.Values[0][0])
	abID := store.Int(rows.Values[0][1])
	abURL := store.Str(rows.Values[0][2])
	username := store.Str(rows.Values[0][3])
	accID := store.Int(rows.Values[0][4])

	var pw string
	if v, err := keychainGet(s.addressBookKeyringUser(abID)); err == nil && v != "" {
		pw = v
	} else if accID != 0 {
		pw, _ = keychainGet(s.keyringUser(accID))
	}
	return colHref, abURL, dav.Credentials{Username: username, Password: pw}, nil
}
