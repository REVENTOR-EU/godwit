export interface Attendee {
  email: string;
  name?: string;
  partStat?: string;
  role?: string;
}

export interface CalendarInfo {
  id: number;
  caldavAccountId: number;
  href: string;
  name: string;
  description: string;
  color: string;
  enabled: boolean;
  readOnly: boolean;
}

export interface CalDAVAccountInfo {
  id: number;
  accountId: number;
  name: string;
  url: string;
  authType: string;
  username: string;
  status: string; // "ok" | "auth_required" | "error"
  statusDetail: string;
  discoveryMethod: string;
  syncIntervalSec: number;
  lastSyncedAt: string;
  calendars: CalendarInfo[];
}

export interface CalendarEventItem {
  id: number;
  calendarId: number;
  calendarName: string;
  calendarColor: string;
  uid: string;
  href: string;
  etag: string;
  summary: string;
  description: string;
  location: string;
  start: string; // ISO 8601
  end: string; // ISO 8601
  allDay: boolean;
  timezone: string;
  rrule: string;
  status: string;
  organizer: string;
  attendees: Attendee[];
  recurring: boolean;
}

export interface CalendarEventDraft {
  calendarId: number;
  summary: string;
  description: string;
  location: string;
  start: string;
  end: string;
  allDay: boolean;
  timezone: string;
  rrule: string;
  attendees: Attendee[];
}

export type CalendarViewMode = "month" | "week" | "day";
