package webui

import (
	"context"
	"sync"
	"time"

	"github.com/godwit-email/godwit/core"
)

// CalendarService is the calendar subset of core.Service used by CalendarPage.
type CalendarService interface {
	ListCalDAVAccounts(ctx context.Context) ([]core.CalDAVAccount, error)
	ListCalendarEvents(ctx context.Context, start, end time.Time, calendarIDs []int64, query string) ([]core.CalendarEvent, error)
	SetCalendarEnabled(ctx context.Context, calendarID int64, enabled bool) error
	SetCalDAVSyncInterval(ctx context.Context, caldavAccountID int64, intervalSec int) error
	SyncCalDAVAccount(ctx context.Context, caldavAccountID int64) error
	DiscoverAccountDAV(ctx context.Context, accountID int64) (core.DAVDiscoveryStatus, error)
	UpdateCalDAVAuth(ctx context.Context, caldavAccountID int64, overrideURL, username, appPassword string) (core.CalDAVAccount, error)
	CreateCalendarEvent(ctx context.Context, in core.CalendarEventInput) (core.CalendarEvent, error)
	UpdateCalendarEvent(ctx context.Context, eventID int64, in core.CalendarEventInput) (core.CalendarEvent, error)
	DeleteCalendarEvent(ctx context.Context, eventID int64) error
}

// CalendarPage exposes CalDAV operations to the embedded React calendar.html WebView.
type CalendarPage struct {
	mu  sync.RWMutex
	svc CalendarService
}

// NewCalendarPage constructs a CalendarPage (svc may be attached later via SetService).
func NewCalendarPage(svc CalendarService) *CalendarPage {
	return &CalendarPage{svc: svc}
}

// SetService attaches the backend service once connected.
func (p *CalendarPage) SetService(svc CalendarService) {
	p.mu.Lock()
	p.svc = svc
	p.mu.Unlock()
}

func (p *CalendarPage) service() (CalendarService, error) {
	p.mu.RLock()
	svc := p.svc
	p.mu.RUnlock()
	if svc == nil {
		return nil, ErrNotReady
	}
	return svc, nil
}

func (p *CalendarPage) ListAccounts(ctx context.Context) ([]core.CalDAVAccount, error) {
	svc, err := p.service()
	if err != nil {
		return nil, err
	}
	return svc.ListCalDAVAccounts(ctx)
}

func (p *CalendarPage) ListEvents(ctx context.Context, startISO, endISO, query string) ([]core.CalendarEvent, error) {
	svc, err := p.service()
	if err != nil {
		return nil, err
	}
	start, err := time.Parse(time.RFC3339, startISO)
	if err != nil {
		return nil, err
	}
	end, err := time.Parse(time.RFC3339, endISO)
	if err != nil {
		return nil, err
	}
	return svc.ListCalendarEvents(ctx, start, end, nil, query)
}

func (p *CalendarPage) SetCalendarEnabled(ctx context.Context, calendarID int64, enabled bool) error {
	svc, err := p.service()
	if err != nil {
		return err
	}
	return svc.SetCalendarEnabled(ctx, calendarID, enabled)
}

func (p *CalendarPage) SetSyncInterval(ctx context.Context, caldavAccountID int64, intervalSec int) error {
	svc, err := p.service()
	if err != nil {
		return err
	}
	return svc.SetCalDAVSyncInterval(ctx, caldavAccountID, intervalSec)
}

func (p *CalendarPage) SyncAccount(ctx context.Context, caldavAccountID int64) error {
	svc, err := p.service()
	if err != nil {
		return err
	}
	return svc.SyncCalDAVAccount(ctx, caldavAccountID)
}

func (p *CalendarPage) DiscoverAccount(ctx context.Context, accountID int64) (core.DAVDiscoveryStatus, error) {
	svc, err := p.service()
	if err != nil {
		return core.DAVDiscoveryStatus{}, err
	}
	return svc.DiscoverAccountDAV(ctx, accountID)
}

func (p *CalendarPage) UpdateAuth(ctx context.Context, caldavAccountID int64, overrideURL, username, appPassword string) (core.CalDAVAccount, error) {
	svc, err := p.service()
	if err != nil {
		return core.CalDAVAccount{}, err
	}
	return svc.UpdateCalDAVAuth(ctx, caldavAccountID, overrideURL, username, appPassword)
}

func (p *CalendarPage) CreateEvent(ctx context.Context, in core.CalendarEventInput) (core.CalendarEvent, error) {
	svc, err := p.service()
	if err != nil {
		return core.CalendarEvent{}, err
	}
	return svc.CreateCalendarEvent(ctx, in)
}

func (p *CalendarPage) UpdateEvent(ctx context.Context, eventID int64, in core.CalendarEventInput) (core.CalendarEvent, error) {
	svc, err := p.service()
	if err != nil {
		return core.CalendarEvent{}, err
	}
	return svc.UpdateCalendarEvent(ctx, eventID, in)
}

func (p *CalendarPage) DeleteEvent(ctx context.Context, eventID int64) error {
	svc, err := p.service()
	if err != nil {
		return err
	}
	return svc.DeleteCalendarEvent(ctx, eventID)
}
