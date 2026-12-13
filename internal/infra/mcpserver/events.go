package mcpserver

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/1995parham-me/farvardin/internal/domain/calendar"
	"github.com/1995parham-me/farvardin/internal/infra/store"
)

// calendars returns one calendar, or all of them.
func (t tools) calendars(name string) ([]*store.Collection, error) {
	if name == "" {
		return t.b.Store.Collections(store.Calendar), nil
	}

	c, err := t.calendar(name)
	if err != nil {
		return nil, err
	}

	return []*store.Collection{c}, nil
}

// eachEvent calls fn with every event that parses in the calendars.
func (t tools) eachEvent(cals []*store.Collection, fn func(col *store.Collection, o store.Object, c *calendar.Component)) {
	for _, col := range cals {
		snap, err := col.Snapshot()
		if err != nil {
			continue
		}

		for _, o := range snap.Objects {
			if _, c, err := t.b.Parse(col, o.ETag); err == nil && c != nil {
				fn(col, o, c)
			}
		}
	}
}

// ---- search_events ---------------------------------------------------------

// SearchEventsIn is the input of search_events.
type SearchEventsIn struct {
	Query    string `json:"query"              jsonschema:"text to find in the title, description, location or attendees (names and email addresses)"`
	Calendar string `json:"calendar,omitempty" jsonschema:"one calendar; default all"`
	From     string `json:"from,omitempty"     jsonschema:"start date YYYY-MM-DD; default all time"`
	To       string `json:"to,omitempty"       jsonschema:"end date YYYY-MM-DD, exclusive; default all time"`
	Limit    int    `json:"limit,omitempty"    jsonschema:"at most this many events (default 20, at most 200)"`
}

// SearchEventsOut lists the events found, newest first.
type SearchEventsOut struct {
	Events []EventSummary `json:"events"`
	Total  int            `json:"total"`
}

// eventMatches reports whether any part of the event holds q (lower case).
func eventMatches(c *calendar.Component, q string) bool {
	for _, m := range c.Main() {
		for _, p := range m.Props {
			var text string

			switch p.Name {
			case "SUMMARY", "DESCRIPTION", "LOCATION":
				text = p.Text()
			case "ATTENDEE", "ORGANIZER":
				text = strings.Join(p.Param("CN"), " ") + " " + p.Value
			default:
				continue
			}

			if strings.Contains(strings.ToLower(text), q) {
				return true
			}
		}
	}

	return false
}

func (t tools) searchEvents(_ context.Context, _ *mcp.CallToolRequest, in SearchEventsIn) (*mcp.CallToolResult, SearchEventsOut, error) {
	q := strings.ToLower(strings.TrimSpace(in.Query))
	if q == "" {
		return nil, SearchEventsOut{}, fmt.Errorf("%w: a query is needed", ErrBadInput)
	}

	from, err := parseDay(in.From, time.Time{})
	if err != nil {
		return nil, SearchEventsOut{}, err
	}

	to, err := parseDay(in.To, time.Time{})
	if err != nil {
		return nil, SearchEventsOut{}, err
	}

	cals, err := t.calendars(in.Calendar)
	if err != nil {
		return nil, SearchEventsOut{}, err
	}

	type found struct {
		at time.Time
		ev EventSummary
	}

	var hits []found

	ranged := !from.IsZero() || !to.IsZero()

	t.eachEvent(cals, func(col *store.Collection, o store.Object, c *calendar.Component) {
		if !eventMatches(c, q) {
			return
		}

		s, _ := calendar.Summarize(c)
		if !ranged {
			hits = append(hits, found{at: s.Start, ev: eventSummary(col.Name(), o, c, nil)})

			return
		}

		occ, err := calendar.Occurrences(c, from, to, maxListed)

		switch {
		case len(occ) > 0:
			// The latest occurrence in the range.
			last := occ[len(occ)-1]
			hits = append(hits, found{at: last.Start, ev: eventSummary(col.Name(), o, c, &last)})
		case err != nil && calendar.Overlaps(c, from, to):
			hits = append(hits, found{at: s.Start, ev: eventSummary(col.Name(), o, c, nil)})
		}
	})

	sort.SliceStable(hits, func(i, j int) bool { return hits[i].at.After(hits[j].at) })

	limit := in.Limit
	if limit <= 0 {
		limit = 20
	}

	limit = min(limit, maxListed)
	out := SearchEventsOut{Events: nil, Total: len(hits)}

	for _, h := range hits[:min(limit, len(hits))] {
		out.Events = append(out.Events, h.ev)
	}

	return nil, out, nil
}

// ---- free_busy -------------------------------------------------------------

// maxFreeBusyDays bounds the range free_busy expands.
const maxFreeBusyDays = 92

// FreeBusyIn is the input of free_busy.
type FreeBusyIn struct {
	From     string   `json:"from,omitempty"      jsonschema:"start: RFC 3339 time, YYYY-MM-DDTHH:MM in the owner's zone, or YYYY-MM-DD (default now)"`
	To       string   `json:"to,omitempty"        jsonschema:"end, exclusive, in the same forms (default 7 days after from; at most 92 days after it)"`
	Calendar string   `json:"calendar,omitempty"  jsonschema:"one calendar; default all"`
	Duration string   `json:"duration,omitempty"  jsonschema:"also list free slots at least this long: 30m, 1h30m or PT45M"`
	DayStart string   `json:"day_start,omitempty" jsonschema:"free slots start no earlier than this, HH:MM in the owner's zone (default 00:00)"`
	DayEnd   string   `json:"day_end,omitempty"   jsonschema:"free slots end no later than this, HH:MM (default 24:00)"`
	Days     []string `json:"days,omitempty"      jsonschema:"days free slots may fall on, as MO TU WE TH FR SA SU (default every day)"`
}

// Interval is a busy or free span.
type Interval struct {
	Start  string   `json:"start"`
	End    string   `json:"end"`
	Events []string `json:"events,omitempty" jsonschema:"titles of the events that make the span busy"`
}

// FreeBusyOut holds the merged busy spans and, when a duration was given,
// the free slots.
type FreeBusyOut struct {
	Busy []Interval `json:"busy"`
	Free []Interval `json:"free,omitempty"`
}

type span struct {
	start, end time.Time
	titles     []string
}

// parseMoment reads a free_busy bound; a date is midnight in the owner's
// zone.
func parseMoment(s string, def time.Time) (time.Time, error) {
	if strings.TrimSpace(s) == "" {
		return def, nil
	}

	t, dateOnly, err := parseWhen(s)
	if err != nil {
		return time.Time{}, err
	}

	if dateOnly {
		t = time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.Local) //nolint:gosmopolitan // a day in the owner's zone
	}

	return t, nil
}

// clock reads HH:MM as minutes after midnight; 24:00 is the end of the day.
func clock(s string, def int) (int, error) {
	if strings.TrimSpace(s) == "" {
		return def, nil
	}

	var h, m int
	if _, err := fmt.Sscanf(strings.TrimSpace(s), "%d:%d", &h, &m); err != nil || h < 0 || m < 0 || m > 59 || h*60+m > 24*60 {
		return 0, fmt.Errorf("%w: %q is not HH:MM", ErrBadInput, s)
	}

	return h*60 + m, nil
}

func parseLength(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}

	d, err := time.ParseDuration(strings.ToLower(s))
	if err != nil {
		d, err = calendar.ParseDuration(s)
	}

	if err != nil || d <= 0 {
		return 0, fmt.Errorf("%w: %q is not a duration such as 30m or PT30M", ErrBadInput, s)
	}

	return d, nil
}

// busy returns the opaque, not cancelled event spans inside [from, to),
// merged where they overlap or touch.
func (t tools) busy(cals []*store.Collection, from, to time.Time) []span {
	var spans []span

	t.eachEvent(cals, func(_ *store.Collection, _ store.Object, c *calendar.Component) {
		occ, _ := calendar.Occurrences(c, from, to, calendar.MaxScan)

		for _, o := range occ {
			m := o.Component
			if m.Name != "VEVENT" || strings.EqualFold(m.Value("STATUS"), "CANCELLED") || strings.EqualFold(m.Value("TRANSP"), "TRANSPARENT") {
				continue
			}

			s, e := maxTime(o.Start, from), minTime(o.End, to)
			if e.After(s) {
				spans = append(spans, span{start: s, end: e, titles: []string{m.Value("SUMMARY")}})
			}
		}
	})

	sort.Slice(spans, func(i, j int) bool { return spans[i].start.Before(spans[j].start) })

	var merged []span

	for _, s := range spans {
		if n := len(merged); n > 0 && !s.start.After(merged[n-1].end) {
			last := &merged[n-1]
			last.end = maxTime(last.end, s.end)

			for _, title := range s.titles {
				if !slices.Contains(last.titles, title) {
					last.titles = append(last.titles, title)
				}
			}

			continue
		}

		merged = append(merged, s)
	}

	return merged
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}

	return b
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}

	return b
}

// workDays reads two-letter day names; none means every day.
func workDays(names []string) (map[time.Weekday]bool, error) {
	codes := map[string]time.Weekday{"SU": time.Sunday, "MO": time.Monday, "TU": time.Tuesday, "WE": time.Wednesday, "TH": time.Thursday, "FR": time.Friday, "SA": time.Saturday}
	days := map[time.Weekday]bool{}

	for _, n := range names {
		name := strings.ToUpper(strings.TrimSpace(n))
		if len(name) > 2 {
			name = name[:2] // Monday reads as MO
		}

		d, ok := codes[name]
		if !ok {
			return nil, fmt.Errorf("%w: %q is not a day (MO, TU, ...)", ErrBadInput, n)
		}

		days[d] = true
	}

	if len(days) == 0 {
		for _, d := range codes {
			days[d] = true
		}
	}

	return days, nil
}

// free returns the gaps of at least length between the busy spans, inside
// [from, to), the working hours (minutes after midnight) and the days.
func free(busy []span, from, to time.Time, length time.Duration, dayStart, dayEnd int, days map[time.Weekday]bool) []span {
	var out []span

	local := from.Local() //nolint:gosmopolitan // working hours are in the owner's zone
	day := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, local.Location())

	for ; day.Before(to) && len(out) < maxListed; day = day.AddDate(0, 0, 1) {
		if !days[day.Weekday()] {
			continue
		}

		// time.Date keeps the wall clock across a DST change.
		ws := maxTime(time.Date(day.Year(), day.Month(), day.Day(), 0, dayStart, 0, 0, day.Location()), from)
		we := minTime(time.Date(day.Year(), day.Month(), day.Day(), 0, dayEnd, 0, 0, day.Location()), to)

		cursor := ws

		for _, b := range busy {
			if !b.end.After(cursor) || !b.start.Before(we) {
				continue
			}

			if b.start.Sub(cursor) >= length {
				out = append(out, span{start: cursor, end: b.start, titles: nil})
			}

			cursor = maxTime(cursor, b.end)
		}

		if we.Sub(cursor) >= length {
			out = append(out, span{start: cursor, end: we, titles: nil})
		}
	}

	return out
}

func intervals(spans []span) []Interval {
	out := make([]Interval, 0, len(spans))
	for _, s := range spans {
		out = append(out, Interval{Start: timeString(s.start, false), End: timeString(s.end, false), Events: s.titles})
	}

	return out
}

func (t tools) freeBusy(_ context.Context, _ *mcp.CallToolRequest, in FreeBusyIn) (*mcp.CallToolResult, FreeBusyOut, error) {
	from, err := parseMoment(in.From, time.Now().Truncate(time.Minute))
	if err != nil {
		return nil, FreeBusyOut{}, err
	}

	to, err := parseMoment(in.To, from.AddDate(0, 0, 7))
	if err != nil {
		return nil, FreeBusyOut{}, err
	}

	if !to.After(from) || to.Sub(from) > maxFreeBusyDays*24*time.Hour {
		return nil, FreeBusyOut{}, fmt.Errorf("%w: to must be after from and at most %d days later", ErrBadInput, maxFreeBusyDays)
	}

	length, err := parseLength(in.Duration)
	if err != nil {
		return nil, FreeBusyOut{}, err
	}

	dayStart, err := clock(in.DayStart, 0)
	if err != nil {
		return nil, FreeBusyOut{}, err
	}

	dayEnd, err := clock(in.DayEnd, 24*60)
	if err != nil {
		return nil, FreeBusyOut{}, err
	}

	if dayEnd <= dayStart {
		return nil, FreeBusyOut{}, fmt.Errorf("%w: day_end must be after day_start", ErrBadInput)
	}

	days, err := workDays(in.Days)
	if err != nil {
		return nil, FreeBusyOut{}, err
	}

	cals, err := t.calendars(in.Calendar)
	if err != nil {
		return nil, FreeBusyOut{}, err
	}

	busy := t.busy(cals, from, to)
	out := FreeBusyOut{Busy: intervals(busy), Free: nil}

	if length > 0 {
		out.Free = intervals(free(busy, from, to, length, dayStart, dayEnd, days))
	}

	return nil, out, nil
}
