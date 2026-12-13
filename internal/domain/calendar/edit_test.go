package calendar_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/1995parham-me/farvardin/internal/domain/calendar"
)

func TestNewEventInZone(t *testing.T) {
	t.Parallel()

	madrid, err := time.LoadLocation("Europe/Madrid")
	if err != nil {
		t.Skip("no time zone database")
	}

	start := time.Date(2026, 3, 24, 9, 0, 0, 0, madrid)
	end := start.Add(time.Hour)
	rule := "FREQ=WEEKLY"
	cal := calendar.NewEvent("z", start, calendar.EventFields{Start: &start, End: &end, RRule: &rule, Zone: madrid})

	body := string(cal.Encode())
	for _, want := range []string{
		"DTSTART;TZID=Europe/Madrid:20260324T090000", "DTEND;TZID=Europe/Madrid:20260324T100000",
		"BEGIN:VTIMEZONE", "TZID:Europe/Madrid", "BEGIN:DAYLIGHT", "RRULE:FREQ=YEARLY;BYMONTH=3;BYDAY=-1SU",
		"TZOFFSETFROM:+0100", "TZOFFSETTO:+0200", "BEGIN:STANDARD", "RRULE:FREQ=YEARLY;BYMONTH=10;BYDAY=-1SU",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q:\n%s", want, body)
		}
	}

	// After the DST change the series stays at nine in Madrid.
	next, ok := calendar.NextOccurrence(mustParse(t, body), time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC))
	if !ok || next.In(madrid).Format("2006-01-02 15:04") != "2026-04-07 09:00" {
		t.Fatalf("next %s %v", next.In(madrid), ok)
	}
}

func TestTimezoneWithoutDST(t *testing.T) {
	t.Parallel()

	tehran, err := time.LoadLocation("Asia/Tehran")
	if err != nil {
		t.Skip("no time zone database")
	}

	tz, ok := calendar.Timezone(tehran, 2026)
	if !ok || len(tz.Components) != 1 || tz.Components[0].Name != "STANDARD" || tz.Components[0].Value("TZOFFSETTO") != "+0330" {
		t.Fatalf("tehran: %s", tz.Encode())
	}

	if _, ok := calendar.Timezone(time.UTC, 2026); ok {
		t.Fatal("UTC needs no VTIMEZONE")
	}
}

func TestApplyEventKeepsLength(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	end := start.Add(90 * time.Minute)
	cal := calendar.NewEvent("k", start, calendar.EventFields{Start: &start, End: &end, Zone: time.UTC})

	moved := start.AddDate(0, 0, 3)
	calendar.ApplyEvent(calendar.Master(cal), start, calendar.EventFields{Start: &moved, Zone: time.UTC})

	body := string(cal.Encode())
	if !strings.Contains(body, "DTSTART:20260504T100000Z") || !strings.Contains(body, "DTEND:20260504T113000Z") {
		t.Fatalf("a new start must keep the length:\n%s", body)
	}

	if _, err := calendar.Validate(cal, nil); err != nil {
		t.Fatal(err)
	}

	early := start
	calendar.ApplyEvent(calendar.Master(cal), start, calendar.EventFields{End: &early, Zone: time.UTC})

	if _, err := calendar.Validate(cal, nil); !errors.Is(err, calendar.ErrEndBeforeStart) {
		t.Fatalf("an end before the start must fail: %v", err)
	}
}

func TestReminders(t *testing.T) {
	t.Parallel()

	for in, want := range map[string]string{"15m": "-PT15M", "2h": "-PT2H", "1d": "-P1D", "1W": "-P1W", "-pt10m": "-PT10M", "PT0S": "PT0S"} {
		if got, err := calendar.ParseReminder(in); err != nil || got != want {
			t.Errorf("%s = %q %v; want %q", in, got, err, want)
		}
	}

	for _, in := range []string{"", "soon", "15x", "-P"} {
		if _, err := calendar.ParseReminder(in); err == nil {
			t.Errorf("%q must fail", in)
		}
	}

	start := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	title := "Call"
	alarms := []string{"-PT15M", "-P1D"}
	cal := calendar.NewEvent("r", start, calendar.EventFields{Summary: &title, Start: &start, Reminders: &alarms, Zone: time.UTC})

	ev := calendar.Master(cal)
	if got := calendar.Reminders(ev); !slices.Equal(got, alarms) || ev.Children("VALARM")[0].Value("ACTION") != "DISPLAY" || ev.Children("VALARM")[0].Value("DESCRIPTION") != "Call" {
		t.Fatalf("reminders %v:\n%s", got, cal.Encode())
	}

	none := []string{}
	calendar.ApplyEvent(ev, start, calendar.EventFields{Reminders: &none})

	if len(ev.Children("VALARM")) != 0 {
		t.Fatal("an empty list must remove the alarms")
	}
}

func TestEndOrderSkipsUnknownZones(t *testing.T) {
	t.Parallel()

	// 10:00 in a zone of +14:00 is 20:00 UTC the day before, so the end
	// is an hour later; the TZID is no IANA name, so the start cannot be
	// read in its zone and the order is not checked.
	ics := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:x\r\n" +
		"BEGIN:VTIMEZONE\r\nTZID:Custom Line Islands\r\nBEGIN:STANDARD\r\nDTSTART:19700101T000000\r\nTZOFFSETFROM:+1400\r\nTZOFFSETTO:+1400\r\nEND:STANDARD\r\nEND:VTIMEZONE\r\n" +
		"BEGIN:VEVENT\r\nUID:far\r\nDTSTAMP:20260101T000000Z\r\nDTSTART;TZID=Custom Line Islands:20260101T100000\r\nDTEND:20251231T210000Z\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"

	cal, err := calendar.Parse([]byte(ics))
	if err != nil {
		t.Fatal(err)
	}

	if _, err := calendar.Validate(cal, nil); err != nil {
		t.Fatalf("an event in a zone farvardin does not know was refused: %v", err)
	}
}
