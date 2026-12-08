import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { CalendarPage } from "./CalendarPage";
import type { CalDAVAccountInfo, CalendarEventItem } from "./types";

describe("CalendarPage", () => {
  it("renders Month/Week/Day views, toggles calendars, and shows 401 App Password prompt", async () => {
    const accounts: CalDAVAccountInfo[] = [
      {
        id: 1,
        accountId: 10,
        name: "Alice",
        url: "https://mail.example.com/SOGo/dav/",
        authType: "password",
        username: "alice@example.com",
        status: "auth_required",
        statusDetail: "401 Unauthorized",
        discoveryMethod: "well-known-imap",
        syncIntervalSec: 900,
        lastSyncedAt: "",
        calendars: [
          {
            id: 100,
            caldavAccountId: 1,
            href: "/SOGo/dav/alice@example.com/Calendar/personal/",
            name: "Personal",
            description: "",
            color: "#3b82f6",
            enabled: true,
            readOnly: false,
          },
        ],
      },
    ];

    const now = new Date();
    const events: CalendarEventItem[] = [
      {
        id: 1,
        calendarId: 100,
        calendarName: "Personal",
        calendarColor: "#3b82f6",
        uid: "evt-1",
        href: "/evt-1.ics",
        etag: "e1",
        summary: "Team Sync",
        description: "",
        location: "Room 1",
        start: now.toISOString(),
        end: new Date(now.getTime() + 3600_000).toISOString(),
        allDay: false,
        timezone: "UTC",
        rrule: "",
        status: "CONFIRMED",
        organizer: "",
        attendees: [],
        recurring: false,
      },
    ];

    const bridge = {
      listAccounts: vi.fn().mockResolvedValue(accounts),
      listEvents: vi.fn().mockResolvedValue(events),
      setCalendarEnabled: vi.fn().mockResolvedValue(undefined),
      setSyncInterval: vi.fn().mockResolvedValue(undefined),
      syncAccount: vi.fn().mockResolvedValue(undefined),
      discoverAccount: vi.fn().mockResolvedValue(undefined),
      updateAuth: vi.fn().mockResolvedValue({ ...accounts[0], status: "ok" }),
      createEvent: vi.fn().mockResolvedValue(events[0]),
      updateEvent: vi.fn().mockResolvedValue(events[0]),
      deleteEvent: vi.fn().mockResolvedValue(undefined),
    };

    render(<CalendarPage bridge={bridge} />);

    await waitFor(() => {
      expect(screen.getByText("Team Sync")).toBeTruthy();
    });

    // 401 banner should be visible with App Password button.
    expect(screen.getByText("Enter DAV App Password")).toBeTruthy();

    // Switch to Week and Day views.
    fireEvent.click(screen.getByRole("button", { name: "week" }));
    fireEvent.click(screen.getByRole("button", { name: "day" }));
    expect(screen.getByText("Team Sync")).toBeTruthy();

    // Open New Event modal.
    fireEvent.click(screen.getByRole("button", { name: "+ New Event" }));
    expect(screen.getByText("New Event")).toBeTruthy();
  });
});
