package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/godwit-email/godwit/core/store"
	"github.com/godwit-email/godwit/internal/dav"
)

// CalendarInvite represents an .ics / text/calendar invitation attached to an email.
type CalendarInvite struct {
	MessageID       int64          `json:"messageId"`
	AttachmentID    int64          `json:"attachmentId"`
	UID             string         `json:"uid"`
	Summary         string         `json:"summary"`
	Description     string         `json:"description"`
	Location        string         `json:"location"`
	Start           time.Time      `json:"start"`
	End             time.Time      `json:"end"`
	AllDay          bool           `json:"allDay"`
	Timezone        string         `json:"timezone"`
	RRule           string         `json:"rrule"`
	Organizer       string         `json:"organizer"`
	Attendees       []dav.Attendee `json:"attendees"`
	Method          string         `json:"method"`
	Sequence        int            `json:"sequence"`
	CurrentPartStat string         `json:"currentPartStat"`
}

// CalendarInviteResponse is returned after responding (Accept/Tentative/Decline) to an .ics invite.
type CalendarInviteResponse struct {
	Event    *CalendarEvent `json:"event,omitempty"`
	PartStat string         `json:"partStat"`
	ReplyICS string         `json:"replyIcs"`
}

// MessageCalendarInvites detects and parses .ics / text/calendar attachments on a message.
func (s *Service) MessageCalendarInvites(ctx context.Context, messageID int64) ([]CalendarInvite, error) {
	ctx, end, err := s.begin(ctx, 0)
	if err != nil {
		return nil, err
	}
	defer end()

	rows, err := s.db.Query(ctx, `SELECT a.id, a.filename, a.content_type, m.account_id
		FROM attachments a
		JOIN messages m ON m.id = a.message_id
		WHERE a.message_id = ?`, messageID)
	if err != nil {
		return nil, err
	}

	var accountEmail string
	var out []CalendarInvite
	for _, r := range rows.Values {
		attID := store.Int(r[0])
		filename := strings.ToLower(strings.TrimSpace(store.Str(r[1])))
		ct := strings.ToLower(strings.TrimSpace(store.Str(r[2])))
		accID := store.Int(r[3])

		if !strings.HasSuffix(filename, ".ics") && !strings.Contains(ct, "text/calendar") && !strings.Contains(ct, "application/ics") {
			continue
		}
		if accountEmail == "" && accID != 0 {
			if acc, err := s.accountByID(ctx, accID); err == nil {
				accountEmail = strings.ToLower(strings.TrimSpace(acc.Email))
			}
		}

		path, _, err := s.GetAttachment(ctx, attID)
		if err != nil {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		evts, err := dav.ParseICS(string(data))
		if err != nil {
			continue
		}
		for _, ev := range evts {
			partStat := currentUserPartStat(ev.Attendees, accountEmail)
			out = append(out, CalendarInvite{
				MessageID:       messageID,
				AttachmentID:    attID,
				UID:             ev.UID,
				Summary:         ev.Summary,
				Description:     ev.Description,
				Location:        ev.Location,
				Start:           ev.Start,
				End:             ev.End,
				AllDay:          ev.AllDay,
				Timezone:        ev.Timezone,
				RRule:           ev.RRule,
				Organizer:       ev.Organizer,
				Attendees:       ev.Attendees,
				Method:          ev.Method,
				Sequence:        ev.Sequence,
				CurrentPartStat: partStat,
			})
		}
	}
	return out, nil
}

// RespondToCalendarInvite accepts, tentatively accepts, or declines an .ics invitation:
// updates the user's CalDAV calendar (or removes/marks declined) and generates the
// RFC 5546 iTIP METHOD:REPLY .ics response.
func (s *Service) RespondToCalendarInvite(ctx context.Context, messageID int64, uid, partStat string, calendarID int64) (CalendarInviteResponse, error) {
	ctx, end, err := s.begin(ctx, 0)
	if err != nil {
		return CalendarInviteResponse{}, err
	}
	defer end()

	ps := strings.ToUpper(strings.TrimSpace(partStat))
	switch ps {
	case "ACCEPTED", "TENTATIVE", "DECLINED":
	default:
		return CalendarInviteResponse{}, fmt.Errorf("invalid RSVP status %q (expected ACCEPTED, TENTATIVE, or DECLINED)", partStat)
	}

	invites, err := s.MessageCalendarInvites(ctx, messageID)
	if err != nil {
		return CalendarInviteResponse{}, err
	}
	var target *CalendarInvite
	for i := range invites {
		if uid == "" || invites[i].UID == uid {
			target = &invites[i]
			break
		}
	}
	if target == nil {
		return CalendarInviteResponse{}, errors.New("calendar invitation not found on message")
	}

	// Resolve account email/name for the message.
	var accEmail, accName string
	var accID int64
	if mrows, err := s.db.Query(ctx, `SELECT account_id FROM messages WHERE id = ?`, messageID); err == nil && len(mrows.Values) > 0 {
		accID = store.Int(mrows.Values[0][0])
		if acc, err := s.accountByID(ctx, accID); err == nil {
			accEmail = acc.Email
			accName = acc.Name
		}
	}

	// Pick default writable calendar if none specified.
	if calendarID == 0 {
		calendarID = s.defaultWritableCalendarID(ctx, accID)
	}

	// Update attendee status in event data.
	updatedAttendees := make([]dav.Attendee, len(target.Attendees))
	copy(updatedAttendees, target.Attendees)
	foundSelf := false
	for i := range updatedAttendees {
		if strings.EqualFold(updatedAttendees[i].Email, accEmail) {
			updatedAttendees[i].PartStat = ps
			foundSelf = true
		}
	}
	if !foundSelf && accEmail != "" {
		updatedAttendees = append(updatedAttendees, dav.Attendee{
			Email:    accEmail,
			Name:     accName,
			PartStat: ps,
			Role:     "REQ-PARTICIPANT",
		})
	}

	evData := dav.EventData{
		UID:         target.UID,
		Summary:     target.Summary,
		Description: target.Description,
		Location:    target.Location,
		Start:       target.Start,
		End:         target.End,
		AllDay:      target.AllDay,
		Timezone:    target.Timezone,
		RRule:       target.RRule,
		Organizer:   target.Organizer,
		Attendees:   updatedAttendees,
		Sequence:    target.Sequence,
		Status:      "CONFIRMED",
	}
	if ps == "TENTATIVE" {
		evData.Status = "TENTATIVE"
	} else if ps == "DECLINED" {
		evData.Status = "CANCELLED"
	}

	replyICS, err := dav.BuildITIPReply(evData, accEmail, accName, ps)
	if err != nil {
		return CalendarInviteResponse{}, err
	}

	var savedEvent *CalendarEvent
	if calendarID != 0 {
		// Check if event with this UID already exists in the calendar.
		erows, _ := s.db.Query(ctx, `SELECT id, href FROM calendar_events WHERE calendar_id = ? AND uid = ? LIMIT 1`, calendarID, target.UID)
		cal, acc, creds, cerr := s.resolveCalendarTarget(ctx, calendarID)
		if cerr == nil && !cal.ReadOnly {
			var existingID int64
			var existingHref string
			if len(erows.Values) > 0 {
				existingID = store.Int(erows.Values[0][0])
				existingHref = store.Str(erows.Values[0][1])
			}
			client := dav.NewCalDAVClient(s.davTransport())
			href, etag, rawICS, perr := client.PutEvent(ctx, acc.URL, cal.Href, existingHref, evData, creds)
			if perr == nil {
				attJSON, _ := json.Marshal(evData.Attendees)
				if existingID != 0 {
					_, _ = s.db.Execute(ctx, `UPDATE calendar_events SET href = ?, etag = ?, summary = ?, description = ?, location = ?, start_at = ?, end_at = ?, all_day = ?, timezone = ?, rrule = ?, status = ?, organizer = ?, attendees_json = ?, raw_ics = ?, updated_at = ? WHERE id = ?`,
						href, etag, evData.Summary, evData.Description, evData.Location,
						evData.Start.Unix(), evData.End.Unix(), b2i(evData.AllDay), evData.Timezone, evData.RRule,
						evData.Status, evData.Organizer, string(attJSON), rawICS, time.Now().Unix(), existingID)
				} else {
					res, ierr := s.db.Execute(ctx, `INSERT INTO calendar_events(calendar_id, uid, href, etag, summary, description, location, start_at, end_at, all_day, timezone, rrule, status, organizer, attendees_json, raw_ics, updated_at)
						VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
						cal.ID, evData.UID, href, etag, evData.Summary, evData.Description, evData.Location,
						evData.Start.Unix(), evData.End.Unix(), b2i(evData.AllDay), evData.Timezone, evData.RRule,
						evData.Status, evData.Organizer, string(attJSON), rawICS, time.Now().Unix())
					if ierr == nil {
						existingID = res.LastInsertID
					}
				}
				s.notifyCalendarsChanged()
				savedEvent = &CalendarEvent{
					ID:            existingID,
					CalendarID:    cal.ID,
					CalendarName:  cal.Name,
					CalendarColor: cal.Color,
					UID:           evData.UID,
					Href:          href,
					ETag:          etag,
					Summary:       evData.Summary,
					Description:   evData.Description,
					Location:      evData.Location,
					Start:         evData.Start,
					End:           evData.End,
					AllDay:        evData.AllDay,
					Timezone:      evData.Timezone,
					RRule:         evData.RRule,
					Status:        evData.Status,
					Organizer:     evData.Organizer,
					Attendees:     evData.Attendees,
				}
			}
		}
	}

	return CalendarInviteResponse{
		Event:    savedEvent,
		PartStat: ps,
		ReplyICS: replyICS,
	}, nil
}

func (s *Service) defaultWritableCalendarID(ctx context.Context, accountID int64) int64 {
	if accountID != 0 {
		rows, err := s.db.Query(ctx, `SELECT c.id FROM calendars c
			JOIN caldav_accounts a ON a.id = c.caldav_account_id
			WHERE a.account_id = ? AND c.enabled = 1 AND c.read_only = 0
			ORDER BY c.id LIMIT 1`, accountID)
		if err == nil && len(rows.Values) > 0 {
			return store.Int(rows.Values[0][0])
		}
	}
	rows, err := s.db.Query(ctx, `SELECT id FROM calendars WHERE enabled = 1 AND read_only = 0 ORDER BY id LIMIT 1`)
	if err == nil && len(rows.Values) > 0 {
		return store.Int(rows.Values[0][0])
	}
	return 0
}

func currentUserPartStat(attendees []dav.Attendee, email string) string {
	if email == "" {
		return ""
	}
	for _, a := range attendees {
		if strings.EqualFold(a.Email, email) {
			return a.PartStat
		}
	}
	return ""
}
