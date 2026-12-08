package dav

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/emersion/go-ical"
	"github.com/teambition/rrule-go"
)

// Attendee represents a calendar event participant (RFC 5545 ATTENDEE).
type Attendee struct {
	Email    string `json:"email"`
	Name     string `json:"name,omitempty"`
	PartStat string `json:"partStat,omitempty"` // NEEDS-ACTION, ACCEPTED, DECLINED, TENTATIVE
	Role     string `json:"role,omitempty"`     // REQ-PARTICIPANT, OPT-PARTICIPANT, CHAIR
}

// EventData is the normalized representation of a VEVENT.
type EventData struct {
	UID         string     `json:"uid"`
	Summary     string     `json:"summary"`
	Description string     `json:"description,omitempty"`
	Location    string     `json:"location,omitempty"`
	Start       time.Time  `json:"start"`
	End         time.Time  `json:"end"`
	AllDay      bool       `json:"allDay"`
	Timezone    string     `json:"timezone,omitempty"`
	RRule       string     `json:"rrule,omitempty"`
	Status      string     `json:"status,omitempty"` // CONFIRMED, TENTATIVE, CANCELLED
	Organizer   string     `json:"organizer,omitempty"`
	Attendees   []Attendee `json:"attendees,omitempty"`
	Method      string     `json:"method,omitempty"` // REQUEST, REPLY, CANCEL
	Sequence    int        `json:"sequence,omitempty"`
	RawICS      string     `json:"rawIcs,omitempty"`
}

// EventInstance is a concrete occurrence of an EventData (including RRULE expansions).
type EventInstance struct {
	EventData
	InstanceStart time.Time `json:"instanceStart"`
	InstanceEnd   time.Time `json:"instanceEnd"`
	Recurring     bool      `json:"recurring"`
}

// GenerateUID creates a globally unique iCalendar UID.
func GenerateUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b) + "@godwit"
}

// ParseICS parses one or more VEVENTs from an iCalendar (.ics) string.
func ParseICS(raw string) ([]EventData, error) {
	dec := ical.NewDecoder(strings.NewReader(raw))
	cal, err := dec.Decode()
	if err != nil {
		return nil, fmt.Errorf("ical: decode: %w", err)
	}
	if cal == nil {
		return nil, errors.New("ical: empty calendar")
	}

	method, _ := cal.Props.Text(ical.PropMethod)
	var out []EventData
	for _, ev := range cal.Events() {
		ed := parseVEvent(ev, method, raw)
		out = append(out, ed)
	}
	return out, nil
}

func parseVEvent(ev ical.Event, method, raw string) EventData {
	var ed EventData
	ed.Method = strings.ToUpper(strings.TrimSpace(method))
	ed.RawICS = raw
	ed.UID, _ = ev.Props.Text(ical.PropUID)
	ed.Summary, _ = ev.Props.Text(ical.PropSummary)
	ed.Description, _ = ev.Props.Text(ical.PropDescription)
	ed.Location, _ = ev.Props.Text(ical.PropLocation)
	ed.Status, _ = ev.Props.Text(ical.PropStatus)
	if rruleProp := ev.Props.Get(ical.PropRecurrenceRule); rruleProp != nil {
		ed.RRule = strings.TrimSpace(rruleProp.Value)
	}
	if seqProp := ev.Props.Get(ical.PropSequence); seqProp != nil {
		if n, err := seqProp.Int(); err == nil {
			ed.Sequence = n
		}
	}

	// Start time & AllDay / Timezone detection.
	if dtStartProp := ev.Props.Get(ical.PropDateTimeStart); dtStartProp != nil {
		ed.Timezone = dtStartProp.Params.Get(ical.PropTimezoneID)
		if strings.EqualFold(dtStartProp.Params.Get(ical.ParamValue), "DATE") || (len(dtStartProp.Value) == 8 && !strings.Contains(dtStartProp.Value, "T")) {
			ed.AllDay = true
		}
		loc := resolveLocation(ed.Timezone)
		if t, err := ev.DateTimeStart(loc); err == nil {
			ed.Start = t
		}
	}

	// End time (or DTSTART + DURATION / +1d for all-day / +1h default).
	if dtEndProp := ev.Props.Get(ical.PropDateTimeEnd); dtEndProp != nil {
		loc := resolveLocation(dtEndProp.Params.Get(ical.PropTimezoneID))
		if ed.Timezone == "" {
			ed.Timezone = dtEndProp.Params.Get(ical.PropTimezoneID)
		}
		if t, err := ev.DateTimeEnd(loc); err == nil {
			ed.End = t
		}
	} else if durProp := ev.Props.Get(ical.PropDuration); durProp != nil {
		if d, err := durProp.Duration(); err == nil && !ed.Start.IsZero() {
			ed.End = ed.Start.Add(d)
		}
	}
	if ed.End.IsZero() && !ed.Start.IsZero() {
		if ed.AllDay {
			ed.End = ed.Start.AddDate(0, 0, 1)
		} else {
			ed.End = ed.Start.Add(time.Hour)
		}
	}

	// Organizer.
	if orgProp := ev.Props.Get(ical.PropOrganizer); orgProp != nil {
		ed.Organizer = stripMailto(orgProp.Value)
	}

	// Attendees.
	for _, prop := range ev.Props.Values(ical.PropAttendee) {
		email := stripMailto(prop.Value)
		if email == "" {
			continue
		}
		ed.Attendees = append(ed.Attendees, Attendee{
			Email:    email,
			Name:     prop.Params.Get(ical.ParamCommonName),
			PartStat: prop.Params.Get(ical.ParamParticipationStatus),
			Role:     prop.Params.Get(ical.ParamRole),
		})
	}

	return ed
}

// BuildICS serializes an EventData into a valid RFC 5545 VCALENDAR string.
func BuildICS(ed EventData) (string, error) {
	if ed.UID == "" {
		ed.UID = GenerateUID()
	}
	if ed.Start.IsZero() {
		return "", errors.New("ical: start time is required")
	}
	if ed.End.IsZero() || ed.End.Before(ed.Start) {
		if ed.AllDay {
			ed.End = ed.Start.AddDate(0, 0, 1)
		} else {
			ed.End = ed.Start.Add(time.Hour)
		}
	}

	cal := ical.NewCalendar()
	cal.Props.SetText(ical.PropProductID, "-//Godwit//CalDAV//EN")
	cal.Props.SetText(ical.PropVersion, "2.0")
	if ed.Method != "" {
		cal.Props.SetText(ical.PropMethod, strings.ToUpper(ed.Method))
	}

	ev := ical.NewEvent()
	ev.Props.SetText(ical.PropUID, ed.UID)
	ev.Props.SetDateTime(ical.PropDateTimeStamp, time.Now().UTC())
	ev.Props.SetText(ical.PropSummary, ed.Summary)
	if ed.Description != "" {
		ev.Props.SetText(ical.PropDescription, ed.Description)
	}
	if ed.Location != "" {
		ev.Props.SetText(ical.PropLocation, ed.Location)
	}
	if ed.Status != "" {
		ev.Props.SetText(ical.PropStatus, strings.ToUpper(ed.Status))
	} else {
		ev.Props.SetText(ical.PropStatus, "CONFIRMED")
	}
	if ed.Sequence > 0 {
		seq := ical.NewProp(ical.PropSequence)
		seq.Value = strconv.Itoa(ed.Sequence)
		ev.Props.Set(seq)
	}

	if ed.AllDay {
		ev.Props.SetDate(ical.PropDateTimeStart, ed.Start)
		ev.Props.SetDate(ical.PropDateTimeEnd, ed.End)
	} else if ed.Timezone != "" && ed.Timezone != "UTC" {
		loc := resolveLocation(ed.Timezone)
		startProp := ical.NewProp(ical.PropDateTimeStart)
		startProp.Params.Set(ical.PropTimezoneID, ed.Timezone)
		startProp.Value = ed.Start.In(loc).Format("20060102T150405")
		ev.Props.Set(startProp)

		endProp := ical.NewProp(ical.PropDateTimeEnd)
		endProp.Params.Set(ical.PropTimezoneID, ed.Timezone)
		endProp.Value = ed.End.In(loc).Format("20060102T150405")
		ev.Props.Set(endProp)
	} else {
		ev.Props.SetDateTime(ical.PropDateTimeStart, ed.Start.UTC())
		ev.Props.SetDateTime(ical.PropDateTimeEnd, ed.End.UTC())
	}

	if strings.TrimSpace(ed.RRule) != "" {
		rp := ical.NewProp(ical.PropRecurrenceRule)
		rp.Value = strings.TrimPrefix(strings.TrimSpace(ed.RRule), "RRULE:")
		ev.Props.Set(rp)
	}

	if ed.Organizer != "" {
		org := ical.NewProp(ical.PropOrganizer)
		org.Value = ensureMailto(ed.Organizer)
		ev.Props.Set(org)
	}

	for _, att := range ed.Attendees {
		if strings.TrimSpace(att.Email) == "" {
			continue
		}
		p := ical.NewProp(ical.PropAttendee)
		p.Value = ensureMailto(att.Email)
		if att.Name != "" {
			p.Params.Set(ical.ParamCommonName, att.Name)
		}
		if att.PartStat != "" {
			p.Params.Set(ical.ParamParticipationStatus, strings.ToUpper(att.PartStat))
		} else {
			p.Params.Set(ical.ParamParticipationStatus, "NEEDS-ACTION")
		}
		if att.Role != "" {
			p.Params.Set(ical.ParamRole, strings.ToUpper(att.Role))
		} else {
			p.Params.Set(ical.ParamRole, "REQ-PARTICIPANT")
		}
		ev.Props.Add(p)
	}

	cal.Children = append(cal.Children, ev.Component)

	var buf bytes.Buffer
	if err := ical.NewEncoder(&buf).Encode(cal); err != nil {
		return "", fmt.Errorf("ical: encode: %w", err)
	}
	return buf.String(), nil
}

// BuildITIPReply generates an RFC 5546 iTIP METHOD:REPLY .ics response for an invitation.
// partStat must be one of "ACCEPTED", "TENTATIVE", or "DECLINED".
func BuildITIPReply(invite EventData, attendeeEmail, attendeeName, partStat string) (string, error) {
	ps := strings.ToUpper(strings.TrimSpace(partStat))
	switch ps {
	case "ACCEPTED", "TENTATIVE", "DECLINED":
	default:
		return "", fmt.Errorf("ical: invalid RSVP status %q", partStat)
	}
	reply := EventData{
		UID:       invite.UID,
		Summary:   invite.Summary,
		Location:  invite.Location,
		Start:     invite.Start,
		End:       invite.End,
		AllDay:    invite.AllDay,
		Timezone:  invite.Timezone,
		Organizer: invite.Organizer,
		Sequence:  invite.Sequence,
		Method:    "REPLY",
		Status:    "CONFIRMED",
		Attendees: []Attendee{{
			Email:    attendeeEmail,
			Name:     attendeeName,
			PartStat: ps,
			Role:     "REQ-PARTICIPANT",
		}},
	}
	return BuildICS(reply)
}

// ExpandRecurrences returns all occurrences of ev overlapping [rangeStart, rangeEnd).
func ExpandRecurrences(ev EventData, rangeStart, rangeEnd time.Time) []EventInstance {
	dur := ev.End.Sub(ev.Start)
	if dur <= 0 {
		if ev.AllDay {
			dur = 24 * time.Hour
		} else {
			dur = time.Hour
		}
	}

	if strings.TrimSpace(ev.RRule) == "" {
		if ev.End.After(rangeStart) && ev.Start.Before(rangeEnd) {
			return []EventInstance{{
				EventData:     ev,
				InstanceStart: ev.Start,
				InstanceEnd:   ev.Start.Add(dur),
				Recurring:     false,
			}}
		}
		return nil
	}

	ruleStr := strings.TrimPrefix(strings.TrimSpace(ev.RRule), "RRULE:")
	opt, err := rrule.StrToROption(ruleStr)
	if err != nil {
		// Fallback to single occurrence if RRULE is malformed.
		if ev.End.After(rangeStart) && ev.Start.Before(rangeEnd) {
			return []EventInstance{{
				EventData:     ev,
				InstanceStart: ev.Start,
				InstanceEnd:   ev.Start.Add(dur),
				Recurring:     true,
			}}
		}
		return nil
	}
	opt.Dtstart = ev.Start
	r, err := rrule.NewRRule(*opt)
	if err != nil {
		return nil
	}

	// Query slightly earlier than rangeStart by dur so multi-hour/multi-day instances
	// that started before rangeStart but end inside the window are included.
	queryStart := rangeStart.Add(-dur)
	occurrences := r.Between(queryStart, rangeEnd, true)
	out := make([]EventInstance, 0, len(occurrences))
	for _, occ := range occurrences {
		occEnd := occ.Add(dur)
		if occEnd.After(rangeStart) && occ.Before(rangeEnd) {
			out = append(out, EventInstance{
				EventData:     ev,
				InstanceStart: occ,
				InstanceEnd:   occEnd,
				Recurring:     true,
			})
		}
	}
	return out
}

func resolveLocation(tz string) *time.Location {
	if tz == "" {
		return time.UTC
	}
	if loc, err := time.LoadLocation(tz); err == nil {
		return loc
	}
	return time.UTC
}

func stripMailto(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 7 && strings.EqualFold(s[:7], "mailto:") {
		return strings.TrimSpace(s[7:])
	}
	return s
}

func ensureMailto(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if len(s) >= 7 && strings.EqualFold(s[:7], "mailto:") {
		return s
	}
	return "mailto:" + s
}
