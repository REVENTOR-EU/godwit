import { useEffect, useState } from "react";
import type { CalendarEventDraft, CalendarEventItem, CalendarInfo } from "./types";

interface EventModalProps {
  open: boolean;
  calendars: CalendarInfo[];
  event?: CalendarEventItem | null;
  initialStart?: Date;
  onClose: () => void;
  onSave: (draft: CalendarEventDraft, eventId?: number) => Promise<void>;
  onDelete?: (eventId: number) => Promise<void>;
}

const RRULE_PRESETS = [
  { label: "Does not repeat", value: "" },
  { label: "Daily", value: "FREQ=DAILY" },
  { label: "Weekly", value: "FREQ=WEEKLY" },
  { label: "Monthly", value: "FREQ=MONTHLY" },
  { label: "Yearly", value: "FREQ=YEARLY" },
];

function toLocalDateTimeInput(d: Date): string {
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

function toLocalDateInput(d: Date): string {
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}`;
}

export function EventModal({
  open,
  calendars,
  event,
  initialStart,
  onClose,
  onSave,
  onDelete,
}: EventModalProps) {
  const writableCalendars = calendars.filter((c) => !c.readOnly);
  const [calendarId, setCalendarId] = useState<number>(writableCalendars[0]?.id ?? 0);
  const [summary, setSummary] = useState("");
  const [location, setLocation] = useState("");
  const [description, setDescription] = useState("");
  const [allDay, setAllDay] = useState(false);
  const [startStr, setStartStr] = useState("");
  const [endStr, setEndStr] = useState("");
  const [timezone, setTimezone] = useState(Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC");
  const [rrule, setRRule] = useState("");
  const [attendeesText, setAttendeesText] = useState("");
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState("");

  useEffect(() => {
    if (!open) return;
    setError("");
    if (event) {
      setCalendarId(event.calendarId);
      setSummary(event.summary);
      setLocation(event.location || "");
      setDescription(event.description || "");
      setAllDay(event.allDay);
      const s = new Date(event.start);
      const e = new Date(event.end);
      setStartStr(event.allDay ? toLocalDateInput(s) : toLocalDateTimeInput(s));
      setEndStr(event.allDay ? toLocalDateInput(e) : toLocalDateTimeInput(e));
      setTimezone(event.timezone || Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC");
      setRRule(event.rrule || "");
      setAttendeesText((event.attendees || []).map((a) => a.email).join(", "));
    } else {
      const start = initialStart ? new Date(initialStart) : new Date();
      start.setMinutes(0, 0, 0);
      const end = new Date(start.getTime() + 60 * 60 * 1000);
      setCalendarId(writableCalendars[0]?.id ?? 0);
      setSummary("");
      setLocation("");
      setDescription("");
      setAllDay(false);
      setStartStr(toLocalDateTimeInput(start));
      setEndStr(toLocalDateTimeInput(end));
      setTimezone(Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC");
      setRRule("");
      setAttendeesText("");
    }
  }, [open, event, initialStart, writableCalendars.length]);

  if (!open) return null;

  async function handleSubmit(e: React.FormEvent) {
    e.preventDefault();
    if (!summary.trim()) {
      setError("Title is required.");
      return;
    }
    if (!calendarId) {
      setError("Select a writable calendar.");
      return;
    }
    setSaving(true);
    setError("");
    try {
      const startDate = allDay ? new Date(`${startStr}T00:00:00Z`) : new Date(startStr);
      const endDate = allDay ? new Date(`${endStr}T00:00:00Z`) : new Date(endStr);
      const attendees = attendeesText
        .split(",")
        .map((s) => s.trim())
        .filter(Boolean)
        .map((email) => ({ email, partStat: "NEEDS-ACTION", role: "REQ-PARTICIPANT" }));

      await onSave(
        {
          calendarId,
          summary: summary.trim(),
          location: location.trim(),
          description: description.trim(),
          start: startDate.toISOString(),
          end: endDate.toISOString(),
          allDay,
          timezone,
          rrule,
          attendees,
        },
        event?.id,
      );
      onClose();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setSaving(false);
    }
  }

  async function handleDelete() {
    if (!event || !onDelete) return;
    setSaving(true);
    setError("");
    try {
      await onDelete(event.id);
      onClose();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setSaving(false);
    }
  }

  return (
    <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/40 p-4 backdrop-blur-[1px]">
      <div className="w-full max-w-lg rounded-xl border border-border bg-card text-card-foreground shadow-xl">
        <div className="flex items-center justify-between border-b border-border px-5 py-3.5">
          <h2 className="text-sm font-semibold">{event ? "Edit Event" : "New Event"}</h2>
          <button
            type="button"
            onClick={onClose}
            className="rounded-md px-2 py-1 text-xs text-muted-foreground hover:bg-muted hover:text-foreground"
          >
            ✕
          </button>
        </div>

        <form onSubmit={handleSubmit} className="space-y-3.5 p-5 text-sm">
          {error && (
            <div className="rounded-md border border-destructive/40 bg-destructive/10 px-3 py-2 text-xs text-destructive">
              {error}
            </div>
          )}

          <div>
            <input
              type="text"
              placeholder="Event title"
              value={summary}
              onChange={(e) => setSummary(e.target.value)}
              className="w-full rounded-md border border-input bg-background px-3 py-2 text-sm font-medium focus:outline-none focus:ring-2 focus:ring-ring"
              autoFocus
            />
          </div>

          <div className="grid grid-cols-2 gap-3">
            <div>
              <label className="mb-1 block text-xs text-muted-foreground">Calendar</label>
              <select
                value={calendarId}
                onChange={(e) => setCalendarId(Number(e.target.value))}
                disabled={Boolean(event)}
                className="w-full rounded-md border border-input bg-background px-2.5 py-1.5 text-xs"
              >
                {writableCalendars.map((c) => (
                  <option key={c.id} value={c.id}>
                    {c.name}
                  </option>
                ))}
              </select>
            </div>
            <div className="flex items-end pb-1.5">
              <label className="flex cursor-pointer items-center gap-2 text-xs">
                <input
                  type="checkbox"
                  checked={allDay}
                  onChange={(e) => {
                    const checked = e.target.checked;
                    setAllDay(checked);
                    if (checked) {
                      setStartStr(startStr.slice(0, 10));
                      setEndStr(endStr.slice(0, 10));
                    } else {
                      setStartStr(`${startStr.slice(0, 10)}T09:00`);
                      setEndStr(`${endStr.slice(0, 10)}T10:00`);
                    }
                  }}
                />
                All-day event
              </label>
            </div>
          </div>

          <div className="grid grid-cols-2 gap-3">
            <div>
              <label className="mb-1 block text-xs text-muted-foreground">Start</label>
              <input
                type={allDay ? "date" : "datetime-local"}
                value={startStr}
                onChange={(e) => setStartStr(e.target.value)}
                className="w-full rounded-md border border-input bg-background px-2.5 py-1.5 text-xs"
              />
            </div>
            <div>
              <label className="mb-1 block text-xs text-muted-foreground">End</label>
              <input
                type={allDay ? "date" : "datetime-local"}
                value={endStr}
                onChange={(e) => setEndStr(e.target.value)}
                className="w-full rounded-md border border-input bg-background px-2.5 py-1.5 text-xs"
              />
            </div>
          </div>

          <div className="grid grid-cols-2 gap-3">
            <div>
              <label className="mb-1 block text-xs text-muted-foreground">Timezone</label>
              <input
                type="text"
                value={timezone}
                onChange={(e) => setTimezone(e.target.value)}
                placeholder="Europe/Berlin"
                className="w-full rounded-md border border-input bg-background px-2.5 py-1.5 text-xs"
              />
            </div>
            <div>
              <label className="mb-1 block text-xs text-muted-foreground">Repeat</label>
              <select
                value={RRULE_PRESETS.some((p) => p.value === rrule) ? rrule : "custom"}
                onChange={(e) => {
                  if (e.target.value !== "custom") setRRule(e.target.value);
                }}
                className="w-full rounded-md border border-input bg-background px-2.5 py-1.5 text-xs"
              >
                {RRULE_PRESETS.map((p) => (
                  <option key={p.label} value={p.value}>
                    {p.label}
                  </option>
                ))}
                {!RRULE_PRESETS.some((p) => p.value === rrule) && (
                  <option value="custom">Custom ({rrule})</option>
                )}
              </select>
            </div>
          </div>

          <div>
            <label className="mb-1 block text-xs text-muted-foreground">Location</label>
            <input
              type="text"
              placeholder="Meeting room or video link"
              value={location}
              onChange={(e) => setLocation(e.target.value)}
              className="w-full rounded-md border border-input bg-background px-2.5 py-1.5 text-xs"
            />
          </div>

          <div>
            <label className="mb-1 block text-xs text-muted-foreground">
              Attendees (comma-separated emails)
            </label>
            <input
              type="text"
              placeholder="alice@example.com, bob@example.com"
              value={attendeesText}
              onChange={(e) => setAttendeesText(e.target.value)}
              className="w-full rounded-md border border-input bg-background px-2.5 py-1.5 text-xs"
            />
          </div>

          <div>
            <label className="mb-1 block text-xs text-muted-foreground">Description</label>
            <textarea
              rows={3}
              placeholder="Agenda or notes"
              value={description}
              onChange={(e) => setDescription(e.target.value)}
              className="w-full rounded-md border border-input bg-background px-2.5 py-1.5 text-xs"
            />
          </div>

          <div className="flex items-center justify-between border-t border-border pt-3">
            <div>
              {event && onDelete && (
                <button
                  type="button"
                  disabled={saving}
                  onClick={handleDelete}
                  className="rounded-md px-3 py-1.5 text-xs font-medium text-destructive hover:bg-destructive/10"
                >
                  Delete
                </button>
              )}
            </div>
            <div className="flex items-center gap-2">
              <button
                type="button"
                onClick={onClose}
                className="rounded-md border border-border px-3 py-1.5 text-xs hover:bg-muted"
              >
                Cancel
              </button>
              <button
                type="submit"
                disabled={saving}
                className="rounded-md bg-primary px-3.5 py-1.5 text-xs font-medium text-primary-foreground hover:opacity-90 disabled:opacity-50"
              >
                {saving ? "Saving..." : event ? "Save Changes" : "Create Event"}
              </button>
            </div>
          </div>
        </form>
      </div>
    </div>
  );
}
