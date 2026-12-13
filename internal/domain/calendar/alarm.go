package calendar

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/1995parham-me/farvardin/internal/domain/vcf"
)

// ErrBadReminder is returned for a reminder that is neither a duration
// nor a short form such as 15m.
var ErrBadReminder = errors.New("bad reminder")

// ParseReminder reads an alarm trigger relative to the start: an RFC 5545
// duration (-PT15M is fifteen minutes before, PT0S at the start) or a
// short form for a time before the start: 15m, 2h, 1d, 1w. It returns the
// RFC 5545 duration.
func ParseReminder(s string) (string, error) {
	s = strings.ToUpper(strings.TrimSpace(s))

	if strings.Contains(s, "P") {
		if _, err := ParseDuration(s); err != nil {
			return "", fmt.Errorf("%w %q: %w", ErrBadReminder, s, err)
		}

		return s, nil
	}

	if len(s) < 2 {
		return "", fmt.Errorf("%w %q", ErrBadReminder, s)
	}

	n, err := strconv.Atoi(s[:len(s)-1])
	if err != nil || n < 0 {
		return "", fmt.Errorf("%w %q", ErrBadReminder, s)
	}

	switch s[len(s)-1] {
	case 'M':
		return fmt.Sprintf("-PT%dM", n), nil
	case 'H':
		return fmt.Sprintf("-PT%dH", n), nil
	case 'D':
		return fmt.Sprintf("-P%dD", n), nil
	case 'W':
		return fmt.Sprintf("-P%dW", n), nil
	default:
		return "", fmt.Errorf("%w %q", ErrBadReminder, s)
	}
}

// setReminders replaces the alarms of an event with one DISPLAY alarm per
// trigger.
func setReminders(ev *Component, triggers []string) {
	kept := ev.Components[:0]

	for _, c := range ev.Components {
		if c.Name != "VALARM" {
			kept = append(kept, c)
		}
	}

	ev.Components = kept

	text := "Reminder"
	if p, ok := ev.Get("SUMMARY"); ok && p.Value != "" {
		text = p.Value // already escaped
	}

	for _, t := range triggers {
		ev.Components = append(ev.Components, &Component{Name: "VALARM", Props: []vcf.Line{
			prop("ACTION", "DISPLAY"),
			prop("DESCRIPTION", text),
			prop("TRIGGER", t),
		}, Components: nil})
	}
}

// Reminders lists the alarm triggers of an event: a duration relative to
// the start (-PT15M), followed by " from the end" when it is relative to
// the end, or an absolute time in RFC 3339.
func Reminders(ev *Component) []string {
	var out []string

	for _, a := range ev.Children("VALARM") {
		p, ok := a.Get("TRIGGER")
		if !ok {
			continue
		}

		switch {
		case strings.EqualFold(firstValue(p.Param("VALUE")), "DATE-TIME"):
			if t, _, err := ParseTime(p); err == nil {
				out = append(out, t.Format(time.RFC3339))
			}
		case strings.EqualFold(firstValue(p.Param("RELATED")), "END"):
			out = append(out, p.Value+" from the end")
		default:
			out = append(out, p.Value)
		}
	}

	return out
}
