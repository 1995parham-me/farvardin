package calendar

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	rrulego "github.com/teambition/rrule-go"

	"github.com/1995parham-me/farvardin/internal/domain/vcf"
)

// MaxScan bounds the instances one expansion walks, from the first
// instance on, so a rule that repeats every minute for years cannot stall
// a small board. A daily series is walked for about 55 years.
const MaxScan = 20000

// ErrExpand is returned when a recurrence cannot be expanded: the rule
// does not parse, or it has more instances before the range than MaxScan.
var ErrExpand = errors.New("cannot expand the recurrence")

// Occurrence is one instance of an event or a task.
type Occurrence struct {
	Start  time.Time
	End    time.Time
	AllDay bool
	// Component is the master, or the instance that overrides this one
	// (it has a RECURRENCE-ID): read its title and status from it.
	Component *Component
}

// Occurrences returns the instances of the calendar's main components
// that overlap [from, to), in start order. A zero from or to leaves that
// side open. RRULE (with every BYxxx part, COUNT and UNTIL), RDATE and
// EXDATE are honoured, and an instance a RECURRENCE-ID component
// overrides is replaced by it; a cancelled override removes the instance.
// limit caps the number of instances (0 means MaxScan). The error wraps
// ErrExpand; the instances found before it are still returned.
func Occurrences(cal *Component, from, to time.Time, limit int) ([]Occurrence, error) {
	return expand(cal, to, limit, func(s, e time.Time) bool {
		if !e.After(s) {
			e = s.Add(time.Second)
		}

		return (to.IsZero() || s.Before(to)) && (from.IsZero() || e.After(from))
	})
}

func expand(cal *Component, to time.Time, limit int, keep func(s, e time.Time) bool) ([]Occurrence, error) {
	if limit <= 0 {
		limit = MaxScan
	}

	var (
		master *Component
		out    []Occurrence
		errs   error
	)

	overridden := map[int64]bool{}

	for _, c := range cal.Main() {
		p, ok := c.Get("RECURRENCE-ID")
		if !ok {
			if master == nil {
				master = c
			}

			continue
		}

		if rid, _, err := ParseTime(p); err == nil {
			overridden[rid.Unix()] = true
		}

		if strings.EqualFold(c.Value("STATUS"), "CANCELLED") {
			continue
		}

		if s, e, allDay, ok := span(c); ok && keep(s, e) {
			out = append(out, Occurrence{Start: s, End: e, AllDay: allDay, Component: c})
		}
	}

	if master != nil {
		found, err := expandMaster(master, to, limit, overridden, keep)
		out = append(out, found...)
		errs = err
	}

	sort.SliceStable(out, func(i, j int) bool { return out[i].Start.Before(out[j].Start) })

	if len(out) > limit {
		out = out[:limit]
	}

	return out, errs
}

// span returns the start, end and all-day flag of one component.
func span(c *Component) (time.Time, time.Time, bool, bool) {
	p, ok := c.Get("DTSTART")
	if !ok {
		p, ok = c.Get("DUE")
	}

	if !ok {
		return time.Time{}, time.Time{}, false, false
	}

	s, allDay, err := ParseTime(p)
	if err != nil {
		return time.Time{}, time.Time{}, false, false
	}

	return s, end(c, s, allDay), allDay, true
}

func expandMaster(m *Component, to time.Time, limit int, overridden map[int64]bool, keep func(s, e time.Time) bool) ([]Occurrence, error) {
	start, stop, allDay, ok := span(m)
	if !ok {
		return nil, nil
	}

	_, rrule := m.Get("RRULE")
	_, rdate := m.Get("RDATE")

	if !rrule && !rdate {
		if keep(start, stop) {
			return []Occurrence{{Start: start, End: stop, AllDay: allDay, Component: m}}, nil
		}

		return nil, nil
	}

	set, err := ruleSet(m, start)
	if err != nil {
		return nil, err
	}

	dur := stop.Sub(start)
	days := int((dur + 12*time.Hour) / (24 * time.Hour))

	var out []Occurrence

	next := set.Iterator()

	for n := 0; ; n++ {
		t, ok := next()
		if !ok || (!to.IsZero() && !t.Before(to)) || len(out) >= limit {
			return out, nil
		}

		if n >= MaxScan {
			return out, fmt.Errorf("%w: more than %d instances", ErrExpand, MaxScan)
		}

		if overridden[t.Unix()] {
			continue
		}

		e := t.Add(dur)
		if allDay {
			e = t.AddDate(0, 0, days) // a day is 23 or 25 hours across a DST change
		}

		if keep(t, e) {
			out = append(out, Occurrence{Start: t, End: e, AllDay: allDay, Component: m})
		}
	}
}

// ruleSet builds the recurrence set of a master component. Instances are
// generated in the zone of DTSTART, so they keep their wall-clock time
// across DST changes.
func ruleSet(m *Component, start time.Time) (*rrulego.Set, error) {
	set := &rrulego.Set{}

	if p, ok := m.Get("RRULE"); ok {
		opt, err := rrulego.StrToROptionInLocation(p.Value, start.Location())
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrExpand, err)
		}

		opt.Dtstart = start

		rule, err := rrulego.NewRRule(*opt)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrExpand, err)
		}

		set.RRule(rule)
	}

	// DTSTART is always the first instance (RFC 5545 3.8.5.3), even when
	// the rule would not produce it; the set drops the duplicate.
	set.RDate(start)

	for _, p := range m.Props {
		switch p.Name {
		case "RDATE":
			for _, t := range timeList(p) {
				set.RDate(t)
			}
		case "EXDATE":
			for _, t := range timeList(p) {
				set.ExDate(t)
			}
		}
	}

	return set, nil
}

// timeList reads every entry of an RDATE or EXDATE (a PERIOD counts by
// its start).
func timeList(p vcf.Line) []time.Time {
	var out []time.Time

	for v := range strings.SplitSeq(p.Value, ",") {
		v, _, _ = strings.Cut(strings.TrimSpace(v), "/")
		if v == "" {
			continue
		}

		one := p
		one.Value = v

		if t, _, err := ParseTime(one); err == nil {
			out = append(out, t)
		}
	}

	return out
}

// NextOccurrence returns the first start on or after from. A component
// that does not repeat returns its start, wherever it is. A series that
// has ended before from, or that cannot be expanded, returns its start and
// false.
func NextOccurrence(cal *Component, from time.Time) (time.Time, bool) {
	s, ok := Summarize(cal)
	if !ok {
		return time.Time{}, false
	}

	if !s.Repeats {
		return s.Start, true
	}

	occ, _ := expand(cal, time.Time{}, 1, func(t, _ time.Time) bool { return !t.Before(from) })
	if len(occ) == 0 {
		return s.Start, false
	}

	return occ[0].Start, true
}
