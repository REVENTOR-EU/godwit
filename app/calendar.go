package app

import (
	"github.com/egoist/mygo/ui"
	"github.com/godwit-email/godwit/core/events"
	"github.com/godwit-email/godwit/internal/kit"
	"github.com/godwit-email/godwit/internal/theme"
)

// calendarPage hosts the embedded React CalDAV Calendar page (web/calendar.html).
type calendarPage struct {
	a *App
}

func newCalendarPage(a *App) *calendarPage { return &calendarPage{a: a} }

func (p *calendarPage) refresh(_ []events.Event) {}

func (p *calendarPage) Title() (string, string) {
	return "Calendar", ""
}

func (p *calendarPage) Sidebar(c *ui.Context) {
	a := p.a
	t, th := theme.Of(c), c.Theme()
	a.sidebarHead(c)
	kit.Text(c, "CalDAV calendars and sync status are shown in the Calendar view.", t.Text.Xs).
		TextColor(t.Muted).Padding(th.Space(2), th.Space(2)+sidebarInset(c), th.Space(2), th.Space(2))
}

func (p *calendarPage) Content(c *ui.Context) {
	if v := p.a.calendarView; v != nil {
		kit.WebView(c, v).Grow(1)
		return
	}
	t, th := theme.Of(c), c.Theme()
	kit.Panel(c, panelRadius(c)).Grow(1).Children(func() {
		ui.Column(c).Grow(1).Center().Gap(th.Space(2)).Padding(th.Space(6)).Children(func() {
			ui.Text(c, "Calendar").FontWeight(600)
			ui.Text(c, "Loading CalDAV calendar view...").TextColor(t.Muted)
		})
	})
}

// SetCalendarPage attaches the embedded calendar.html WebView to the main window.
func (a *App) SetCalendarPage(v ui.NativeWebView) {
	a.calendarView = v
}
