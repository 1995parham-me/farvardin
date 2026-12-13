package calendar_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/1995parham-me/farvardin/internal/domain/calendar"
)

func event(props ...string) string {
	return "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:t\r\n" + strings.Join(props, "\r\n") + "\r\nEND:VCALENDAR\r\n"
}

func starts(occ []calendar.Occurrence) []string {
	out := make([]string, 0, len(occ))
	for _, o := range occ {
		out = append(out, o.Start.UTC().Format("2006-01-02T15:04"))
	}

	return out
}

func TestOccurrencesByDay(t *testing.T) {
	t.Parallel()

	// Tuesdays and Thursdays, four times, without the second one, plus an
	// extra date, with the third one moved by an hour and renamed.
	c := mustParse(t, event(
		"BEGIN:VEVENT", "UID:b", "DTSTART:20260106T090000Z", "DTEND:20260106T100000Z",
		"RRULE:FREQ=WEEKLY;BYDAY=TU,TH;COUNT=4", "EXDATE:20260108T090000Z",
		"RDATE:20260120T090000Z", "SUMMARY:Gym", "END:VEVENT",
		"BEGIN:VEVENT", "UID:b", "RECURRENCE-ID:20260113T090000Z", "DTSTART:20260113T100000Z",
		"DTEND:20260113T110000Z", "SUMMARY:Gym (late)", "END:VEVENT",
	))

	occ, err := calendar.Occurrences(c, time.Time{}, time.Time{}, 0)
	if err != nil {
		t.Fatal(err)
	}

	want := "2026-01-06T09:00 2026-01-13T10:00 2026-01-15T09:00 2026-01-20T09:00"
	if got := strings.Join(starts(occ), " "); got != want {
		t.Fatalf("got %s; want %s", got, want)
	}

	if occ[1].Component.Value("SUMMARY") != "Gym (late)" || !occ[1].End.Equal(occ[1].Start.Add(time.Hour)) {
		t.Fatalf("the override must replace the instance: %+v", occ[1])
	}

	// Only the instances in the range, the ones in progress included.
	occ, _ = calendar.Occurrences(c, date("2026-01-15").Add(9*time.Hour+30*time.Minute), date("2026-01-21"), 0)
	if got := strings.Join(starts(occ), " "); got != "2026-01-15T09:00 2026-01-20T09:00" {
		t.Fatalf("range: %s", got)
	}

	// Wednesday noon falls between the instances (with the slack for
	// unknown zones): no match.
	if calendar.Overlaps(c, date("2026-01-07").Add(12*time.Hour), date("2026-01-07").Add(14*time.Hour)) {
		t.Fatal("a Tuesday/Thursday series must not match a Wednesday")
	}

	next, ok := calendar.NextOccurrence(c, date("2026-01-14"))
	if !ok || next.UTC().Format("2006-01-02") != "2026-01-15" {
		t.Fatalf("next %s %v", next, ok)
	}

	if next, ok := calendar.NextOccurrence(c, date("2026-02-01")); ok {
		t.Fatalf("a finished series has no next occurrence, got %s", next)
	}
}

func TestOccurrencesCancelledAndDST(t *testing.T) {
	t.Parallel()

	if _, err := time.LoadLocation("Europe/Madrid"); err != nil {
		t.Skip("no time zone database")
	}

	c := mustParse(t, event(
		"BEGIN:VEVENT", "UID:d", "DTSTART;TZID=Europe/Madrid:20260324T090000", "DURATION:PT30M",
		"RRULE:FREQ=WEEKLY;BYDAY=TU;UNTIL=20260407T235959Z", "END:VEVENT",
		"BEGIN:VEVENT", "UID:d", "RECURRENCE-ID;TZID=Europe/Madrid:20260331T090000",
		"DTSTART;TZID=Europe/Madrid:20260331T090000", "STATUS:CANCELLED", "END:VEVENT",
	))

	occ, err := calendar.Occurrences(c, time.Time{}, time.Time{}, 0)
	if err != nil {
		t.Fatal(err)
	}

	// Nine o'clock in Madrid is 08:00 UTC before the change and 07:00 after.
	if got := strings.Join(starts(occ), " "); got != "2026-03-24T08:00 2026-04-07T07:00" {
		t.Fatalf("got %s", got)
	}
}

func TestOccurrencesBounded(t *testing.T) {
	t.Parallel()

	c := mustParse(t, event("BEGIN:VEVENT", "UID:s", "DTSTART:20000101T000000Z", "RRULE:FREQ=SECONDLY", "END:VEVENT"))

	if _, err := calendar.Occurrences(c, date("2030-01-01"), date("2030-01-02"), 0); !errors.Is(err, calendar.ErrExpand) {
		t.Fatalf("an endless rule far from the range must stop: %v", err)
	}

	// Matching falls back to a superset.
	if !calendar.Overlaps(c, date("2030-01-01"), date("2030-01-02")) {
		t.Fatal("a rule that cannot be expanded must match")
	}

	bad := mustParse(t, event("BEGIN:VEVENT", "UID:s", "DTSTART:20260101T000000Z", "RRULE:FREQ=SOMETIMES", "END:VEVENT"))
	if !calendar.Overlaps(bad, date("2026-03-01"), date("2026-03-02")) {
		t.Fatal("a rule that does not parse must match")
	}
}
