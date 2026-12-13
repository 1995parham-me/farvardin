package mcpserver

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func instant(t *testing.T, s string) time.Time {
	t.Helper()

	tm, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}

	return tm.UTC()
}

func TestRepeatingEventTools(t *testing.T) {
	t.Parallel()

	b, _ := backend(t)
	cs := connect(t, b)

	ev, isErr, msg := call[EventDetail](t, cs, "create_event", map[string]any{
		"summary": "Gym", "start": "2030-01-01T18:00:00Z", "end": "2030-01-01T19:30:00Z",
		"rrule": "FREQ=WEEKLY;BYDAY=TU,TH;COUNT=5", "reminders": []string{"15m", "-P1D"},
	})
	if isErr || !slices.Equal(ev.Reminders, []string{"-PT15M", "-P1D"}) || !strings.Contains(ev.Data, "BEGIN:VALARM") {
		t.Fatalf("create: %s %+v", msg, ev)
	}

	// Every Tuesday and Thursday is listed, not only the next one, and the
	// series stops after five.
	list, _, _ := call[EventsOut](t, cs, "list_events", map[string]any{"from": "2029-12-30", "to": "2030-02-01"})
	if len(list.Events) != 5 || instant(t, list.Events[1].Start) != instant(t, "2030-01-03T18:00:00Z") {
		t.Fatalf("list: %+v", list)
	}

	if _, isErr, _ := call[EventDetail](t, cs, "create_event", map[string]any{"summary": "x", "start": "2030-01-01T10:00:00Z", "reminders": []string{"soon"}}); !isErr {
		t.Fatal("a bad reminder must fail")
	}

	// A new start alone keeps the length.
	upd, isErr, msg := call[EventDetail](t, cs, "update_event", map[string]any{"id": ev.ID, "etag": ev.ETag, "start": "2030-01-08T08:00:00Z"})
	if isErr || instant(t, upd.End) != instant(t, "2030-01-08T09:30:00Z") || len(upd.Reminders) != 2 {
		t.Fatalf("update: %s %+v", msg, upd)
	}

	if _, isErr, _ := call[EventDetail](t, cs, "update_event", map[string]any{"id": ev.ID, "etag": upd.ETag, "end": "2030-01-01T00:00:00Z"}); !isErr {
		t.Fatal("an end before the start must fail")
	}
}

func TestSearchEvents(t *testing.T) {
	t.Parallel()

	b, _ := backend(t)
	cs := connect(t, b)

	ics := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:t\r\nBEGIN:VEVENT\r\nUID:meet\r\nDTSTAMP:20300101T000000Z\r\n" +
		"DTSTART:20300105T100000Z\r\nDTEND:20300105T110000Z\r\nSUMMARY:Planning\r\n" +
		"ATTENDEE;CN=Sara Ahmadi:mailto:sara@example.com\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
	if _, err := b.WriteEvent("calendar", "meet.ics", []byte(ics), "", true, "test"); err != nil {
		t.Fatal(err)
	}

	for _, s := range []map[string]any{
		{"summary": "Lunch with Sara", "start": "2030-02-01T12:00:00Z"},
		{"summary": "Dentist", "start": "2030-03-01T12:00:00Z"},
		{"summary": "Weekly sync", "description": "with sara", "start": "2029-01-01T09:00:00Z", "rrule": "FREQ=WEEKLY"},
	} {
		if _, isErr, msg := call[EventDetail](t, cs, "create_event", s); isErr {
			t.Fatal(msg)
		}
	}

	found, _, _ := call[SearchEventsOut](t, cs, "search_events", map[string]any{"query": "sara"})
	if found.Total != 3 || found.Events[0].Title != "Lunch with Sara" || found.Events[1].Title != "Planning" {
		t.Fatalf("all time: %+v", found)
	}

	// In a range, a series is shown at its latest occurrence there.
	found, _, _ = call[SearchEventsOut](t, cs, "search_events", map[string]any{"query": "SARA", "from": "2030-01-01", "to": "2030-01-20"})
	if found.Total != 2 || found.Events[0].Title != "Weekly sync" || found.Events[1].ID != "meet.ics" {
		t.Fatalf("range: %+v", found)
	}

	if _, isErr, _ := call[SearchEventsOut](t, cs, "search_events", map[string]any{"query": " "}); !isErr {
		t.Fatal("an empty query must fail")
	}
}

func TestFreeBusy(t *testing.T) {
	t.Parallel()

	b, _ := backend(t)
	cs := connect(t, b)

	for _, s := range []map[string]any{
		{"summary": "A", "start": "2030-01-07T11:00:00Z", "end": "2030-01-07T12:00:00Z"},
		{"summary": "B", "start": "2030-01-07T11:30:00Z", "end": "2030-01-07T12:15:00Z"},
		{"summary": "Daily", "start": "2030-01-01T13:00:00Z", "end": "2030-01-01T13:15:00Z", "rrule": "FREQ=DAILY"},
	} {
		if _, isErr, msg := call[EventDetail](t, cs, "create_event", s); isErr {
			t.Fatal(msg)
		}
	}

	fb, isErr, msg := call[FreeBusyOut](t, cs, "free_busy", map[string]any{"from": "2030-01-07T10:00:00Z", "to": "2030-01-07T15:00:00Z", "duration": "50m"})
	if isErr || len(fb.Busy) != 2 {
		t.Fatalf("free_busy: %s %+v", msg, fb)
	}

	if instant(t, fb.Busy[0].Start) != instant(t, "2030-01-07T11:00:00Z") || instant(t, fb.Busy[0].End) != instant(t, "2030-01-07T12:15:00Z") || !slices.Equal(fb.Busy[0].Events, []string{"A", "B"}) {
		t.Fatalf("overlapping events must merge: %+v", fb.Busy[0])
	}

	// 10:00-11:00 and 13:15-15:00 are long enough; 12:15-13:00 is not.
	if len(fb.Free) != 2 || instant(t, fb.Free[0].End) != instant(t, "2030-01-07T11:00:00Z") || instant(t, fb.Free[1].Start) != instant(t, "2030-01-07T13:15:00Z") {
		t.Fatalf("free: %+v", fb.Free)
	}

	if _, isErr, _ := call[FreeBusyOut](t, cs, "free_busy", map[string]any{"from": "2030-01-01", "to": "2031-01-01"}); !isErr {
		t.Fatal("a range of a year must fail")
	}
}
