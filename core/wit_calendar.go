package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"
	"github.com/godwit-email/godwit/core/ai"
	"github.com/godwit-email/godwit/internal/dav"
)

type witCreateEventArgs struct {
	CalendarID  int64    `json:"calendar_id,omitempty"`
	Summary     string   `json:"summary"`
	Description string   `json:"description,omitempty"`
	Location    string   `json:"location,omitempty"`
	Start       string   `json:"start"` // RFC3339 or YYYY-MM-DD
	End         string   `json:"end"`   // RFC3339 or YYYY-MM-DD
	AllDay      bool     `json:"all_day,omitempty"`
	Timezone    string   `json:"timezone,omitempty"`
	RRule       string   `json:"rrule,omitempty"`
	Attendees   []string `json:"attendees,omitempty"`
}

func (s *Service) registerCalendarWitTools(read func(name, desc string, schema map[string]any, fn func(context.Context, json.RawMessage) (any, error))) {
	read("list_calendar_events",
		"List or search the user's calendar events within a date range (RFC 3339 timestamps, e.g. 2026-12-10T00:00:00Z). Expands recurring events.",
		object(map[string]any{
			"start": map[string]any{"type": "string", "description": "Start of range (RFC3339 or YYYY-MM-DD)"},
			"end":   map[string]any{"type": "string", "description": "End of range (RFC3339 or YYYY-MM-DD)"},
			"query": map[string]any{"type": "string", "description": "Optional text filter on title, location, description, or organizer"},
		}, "start", "end"),
		s.witListCalendarEvents)

	read("check_availability",
		"Check the user's calendar availability (free and busy time slots) for a date range (RFC 3339 timestamps or YYYY-MM-DD).",
		object(map[string]any{
			"start": map[string]any{"type": "string", "description": "Start of range (RFC3339 or YYYY-MM-DD)"},
			"end":   map[string]any{"type": "string", "description": "End of range (RFC3339 or YYYY-MM-DD)"},
		}, "start", "end"),
		s.witCheckAvailability)

	s.mustRegister(toolDesc{
		Spec: ai.ToolSpec{
			Name: "create_calendar_event",
			Description: "Propose creating a new calendar event on the user's CalDAV calendar. " +
				"Requires explicit user approval before writing.",
			Schema: object(map[string]any{
				"calendar_id": intProp,
				"summary":     stringProp,
				"description": stringProp,
				"location":    stringProp,
				"start":       map[string]any{"type": "string", "description": "Start time (RFC3339 or YYYY-MM-DD for all-day)"},
				"end":         map[string]any{"type": "string", "description": "End time (RFC3339 or YYYY-MM-DD for all-day)"},
				"all_day":     map[string]any{"type": "boolean"},
				"timezone":    stringProp,
				"rrule":       map[string]any{"type": "string", "description": "Optional RFC 5545 RRULE, e.g. FREQ=WEEKLY;COUNT=4"},
				"attendees":   map[string]any{"type": "array", "items": stringProp},
			}, "summary", "start", "end"),
		},
		Write: true,
		Exec: &executor{
			Prepare: s.prepareWitCreateEvent,
			Apply:   s.applyWitCreateEvent,
			Outside: true,
		},
	})
}

func parseFlexibleTime(raw string, endOfDay bool) (time.Time, bool, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false, errors.New("empty timestamp")
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, false, nil
	}
	if t, err := time.Parse("2006-01-02T15:04:05", s); err == nil {
		return t.UTC(), false, nil
	}
	if t, err := time.Parse("2006-01-02", s); err == nil {
		if endOfDay {
			return t.AddDate(0, 0, 1).UTC(), true, nil
		}
		return t.UTC(), true, nil
	}
	return time.Time{}, false, fmt.Errorf("invalid timestamp %q (use RFC3339 or YYYY-MM-DD)", raw)
}

func (s *Service) witListCalendarEvents(ctx context.Context, args json.RawMessage) (any, error) {
	var in struct {
		Start string `json:"start"`
		End   string `json:"end"`
		Query string `json:"query"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, err
	}
	start, _, err := parseFlexibleTime(in.Start, false)
	if err != nil {
		return nil, err
	}
	end, _, err := parseFlexibleTime(in.End, true)
	if err != nil {
		return nil, err
	}
	evts, err := s.ListCalendarEvents(ctx, start, end, nil, in.Query)
	if err != nil {
		return nil, err
	}
	return map[string]any{"events": evts, "count": len(evts)}, nil
}

func (s *Service) witCheckAvailability(ctx context.Context, args json.RawMessage) (any, error) {
	var in struct {
		Start string `json:"start"`
		End   string `json:"end"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, err
	}
	start, _, err := parseFlexibleTime(in.Start, false)
	if err != nil {
		return nil, err
	}
	end, _, err := parseFlexibleTime(in.End, true)
	if err != nil {
		return nil, err
	}
	slots, err := s.CheckAvailability(ctx, start, end)
	if err != nil {
		return nil, err
	}
	return map[string]any{"slots": slots}, nil
}

func (s *Service) prepareWitCreateEvent(ctx context.Context, _ Conversation, args json.RawMessage) (prepared, error) {
	var in witCreateEventArgs
	if err := json.Unmarshal(args, &in); err != nil {
		return prepared{}, err
	}
	if strings.TrimSpace(in.Summary) == "" {
		return prepared{}, errors.New("event summary is required")
	}
	start, dateOnlyStart, err := parseFlexibleTime(in.Start, false)
	if err != nil {
		return prepared{}, err
	}
	end, _, err := parseFlexibleTime(in.End, dateOnlyStart || in.AllDay)
	if err != nil {
		return prepared{}, err
	}
	if end.Before(start) {
		return prepared{}, errors.New("event end time must be after start time")
	}
	if in.CalendarID == 0 {
		in.CalendarID = s.defaultWritableCalendarID(ctx, 0)
	}
	if in.CalendarID == 0 {
		return prepared{}, errors.New("no writable CalDAV calendar configured")
	}
	b, err := json.Marshal(in)
	if err != nil {
		return prepared{}, err
	}
	summary := fmt.Sprintf("Create calendar event %q (%s – %s)", in.Summary, start.Format("2006-01-02 15:04"), end.Format("15:04"))
	return prepared{
		Args:       b,
		Summary:    summary,
		TargetKind: "calendar",
		TargetID:   in.CalendarID,
	}, nil
}

func (s *Service) applyWitCreateEvent(ctx context.Context, a Approval) ([]sqlite.Statement, any, any, error) {
	var in witCreateEventArgs
	if err := json.Unmarshal(a.Args, &in); err != nil {
		return nil, nil, nil, err
	}
	start, dateOnlyStart, err := parseFlexibleTime(in.Start, false)
	if err != nil {
		return nil, nil, nil, err
	}
	end, _, err := parseFlexibleTime(in.End, dateOnlyStart || in.AllDay)
	if err != nil {
		return nil, nil, nil, err
	}
	attendees := make([]dav.Attendee, 0, len(in.Attendees))
	for _, em := range in.Attendees {
		if em = strings.TrimSpace(em); em != "" {
			attendees = append(attendees, dav.Attendee{Email: em, PartStat: "NEEDS-ACTION", Role: "REQ-PARTICIPANT"})
		}
	}
	ev, err := s.CreateCalendarEvent(ctx, CalendarEventInput{
		CalendarID:  in.CalendarID,
		Summary:     in.Summary,
		Description: in.Description,
		Location:    in.Location,
		Start:       start,
		End:         end,
		AllDay:      in.AllDay || dateOnlyStart,
		Timezone:    in.Timezone,
		RRule:       in.RRule,
		Attendees:   attendees,
	})
	if err != nil {
		return nil, nil, nil, err
	}
	return nil, ev, map[string]any{"event": ev}, nil
}
