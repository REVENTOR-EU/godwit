package dav

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildAndParseICS(t *testing.T) {
	start := time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC)
	end := time.Date(2026, 12, 10, 15, 30, 0, 0, time.UTC)

	orig := EventData{
		UID:         "evt-123@godwit",
		Summary:     "Sprint Planning",
		Description: "Discuss Q1 roadmap",
		Location:    "Room 4B",
		Start:       start,
		End:         end,
		RRule:       "FREQ=WEEKLY;COUNT=4",
		Status:      "CONFIRMED",
		Organizer:   "lead@example.com",
		Attendees: []Attendee{
			{Email: "alice@example.com", Name: "Alice", PartStat: "ACCEPTED", Role: "REQ-PARTICIPANT"},
			{Email: "bob@example.com", Name: "Bob", PartStat: "NEEDS-ACTION", Role: "OPT-PARTICIPANT"},
		},
	}

	raw, err := BuildICS(orig)
	require.NoError(t, err)
	assert.Contains(t, raw, "BEGIN:VEVENT")
	assert.Contains(t, raw, "RRULE:FREQ=WEEKLY;COUNT=4")

	parsed, err := ParseICS(raw)
	require.NoError(t, err)
	require.Len(t, parsed, 1)
	got := parsed[0]
	assert.Equal(t, orig.UID, got.UID)
	assert.Equal(t, orig.Summary, got.Summary)
	assert.Equal(t, orig.Description, got.Description)
	assert.Equal(t, orig.Location, got.Location)
	assert.Equal(t, orig.RRule, got.RRule)
	assert.Equal(t, orig.Organizer, got.Organizer)
	assert.True(t, got.Start.Equal(start))
	assert.True(t, got.End.Equal(end))
	require.Len(t, got.Attendees, 2)
	assert.Equal(t, "alice@example.com", got.Attendees[0].Email)
	assert.Equal(t, "ACCEPTED", got.Attendees[0].PartStat)
}

func TestExpandRecurrences(t *testing.T) {
	start := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	end := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	ev := EventData{
		UID:     "standup@godwit",
		Summary: "Daily Standup",
		Start:   start,
		End:     end,
		RRule:   "FREQ=DAILY;COUNT=5",
	}

	// Window covers Dec 2 through Dec 4 (inclusive of start, exclusive of Dec 5 00:00).
	rangeStart := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	rangeEnd := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)

	instances := ExpandRecurrences(ev, rangeStart, rangeEnd)
	require.Len(t, instances, 3)
	assert.Equal(t, 2, instances[0].InstanceStart.Day())
	assert.Equal(t, 3, instances[1].InstanceStart.Day())
	assert.Equal(t, 4, instances[2].InstanceStart.Day())
	assert.True(t, instances[0].Recurring)
}

func TestBuildITIPReply(t *testing.T) {
	invite := EventData{
		UID:       "inv-99@example.com",
		Summary:   "Design Review",
		Start:     time.Date(2026, 12, 12, 16, 0, 0, 0, time.UTC),
		End:       time.Date(2026, 12, 12, 17, 0, 0, 0, time.UTC),
		Organizer: "org@example.com",
		Method:    "REQUEST",
	}

	replyICS, err := BuildITIPReply(invite, "me@example.com", "Me", "ACCEPTED")
	require.NoError(t, err)
	assert.Contains(t, replyICS, "METHOD:REPLY")
	assert.Contains(t, replyICS, "PARTSTAT=ACCEPTED")
	assert.Contains(t, replyICS, "mailto:me@example.com")

	parsed, err := ParseICS(replyICS)
	require.NoError(t, err)
	require.Len(t, parsed, 1)
	assert.Equal(t, "REPLY", parsed[0].Method)
	require.Len(t, parsed[0].Attendees, 1)
	assert.Equal(t, "ACCEPTED", parsed[0].Attendees[0].PartStat)
}
