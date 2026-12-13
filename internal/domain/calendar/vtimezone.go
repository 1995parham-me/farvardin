package calendar

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/1995parham-me/farvardin/internal/domain/vcf"
)

// zoneID returns the TZID to write for loc: its IANA name. A zone with no
// such name (Go's "Local" when no zone was configured) or UTC has none,
// and times in it are written in UTC.
func zoneID(loc *time.Location) (string, bool) {
	if loc == nil {
		return "", false
	}

	name := loc.String()
	if name == "" || name == "Local" || name == "UTC" {
		return "", false
	}

	if _, err := time.LoadLocation(name); err != nil {
		return "", false
	}

	return name, true
}

// transition is a change of UTC offset.
type transition struct {
	at       time.Time // the instant, in UTC
	from, to int       // offsets in seconds
	name     string    // the abbreviation after it
	dst      bool
}

// transitions returns the offset changes of loc in one year.
func transitions(loc *time.Location, year int) []transition {
	var out []transition

	t := time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC)
	stop := time.Date(year+1, 1, 1, 0, 0, 0, 0, time.UTC)

	for t.Before(stop) {
		next := t.Add(24 * time.Hour)
		_, a := t.In(loc).Zone()
		_, b := next.In(loc).Zone()

		if a != b {
			lo, hi := t, next
			for hi.Sub(lo) > time.Second {
				mid := lo.Add(hi.Sub(lo) / 2)
				if _, o := mid.In(loc).Zone(); o == a {
					lo = mid
				} else {
					hi = mid
				}
			}

			name, _ := hi.In(loc).Zone()
			out = append(out, transition{at: hi, from: a, to: b, name: name, dst: hi.In(loc).IsDST()})
		}

		t = next
	}

	return out
}

// nthWeekday is a rule like "the last Sunday of March".
type nthWeekday struct {
	month time.Month
	day   time.Weekday
	n     int // 1..4, or -1 for the last
}

func ruleOf(t time.Time) nthWeekday {
	n := (t.Day()-1)/7 + 1
	if t.AddDate(0, 0, 7).Month() != t.Month() {
		n = -1
	}

	return nthWeekday{month: t.Month(), day: t.Weekday(), n: n}
}

func (r nthWeekday) date(year int) time.Time {
	if r.n < 0 {
		d := time.Date(year, r.month+1, 0, 0, 0, 0, 0, time.UTC)
		for d.Weekday() != r.day {
			d = d.AddDate(0, 0, -1)
		}

		return d
	}

	d := time.Date(year, r.month, 1, 0, 0, 0, 0, time.UTC)
	for d.Weekday() != r.day {
		d = d.AddDate(0, 0, 1)
	}

	return d.AddDate(0, 0, 7*(r.n-1))
}

func (r nthWeekday) String() string {
	days := [...]string{"SU", "MO", "TU", "WE", "TH", "FR", "SA"}

	return fmt.Sprintf("FREQ=YEARLY;BYMONTH=%d;BYDAY=%d%s", r.month, r.n, days[r.day])
}

// wall is the local time a transition starts at, in the offset before it.
func (tr transition) wall() time.Time {
	return tr.at.In(time.FixedZone("", tr.from))
}

func offset(sec int) string {
	sign := "+"
	if sec < 0 {
		sign, sec = "-", -sec
	}

	return fmt.Sprintf("%s%02d%02d", sign, sec/3600, sec%3600/60)
}

// Timezone builds the VTIMEZONE of an IANA zone around year: a yearly
// rule per observance when the zone follows one ("the last Sunday of
// March"), dates for ten years when it does not, and one STANDARD
// observance for a zone without DST.
func Timezone(loc *time.Location, year int) (*Component, bool) {
	tzid, ok := zoneID(loc)
	if !ok {
		return nil, false
	}

	tz := &Component{Name: "VTIMEZONE", Props: []vcf.Line{prop("TZID", tzid)}, Components: nil}

	trs := transitions(loc, year)
	if len(trs) == 0 {
		name, off := time.Date(year, 1, 1, 0, 0, 0, 0, loc).Zone()
		tz.Components = append(tz.Components, observance("STANDARD", "19700101T000000", off, off, name, "", ""))

		return tz, true
	}

	for _, tr := range trs {
		kind := "STANDARD"
		if tr.dst {
			kind = "DAYLIGHT"
		}

		clock := tr.wall().Format("T150405")
		rule := ruleOf(tr.wall())

		follows := true

		for y := year + 1; y <= year+3; y++ {
			got := slices.IndexFunc(transitions(loc, y), func(o transition) bool {
				return o.dst == tr.dst && o.wall().Format("20060102") == rule.date(y).Format("20060102")
			})
			follows = follows && got >= 0
		}

		if follows {
			tz.Components = append(tz.Components, observance(kind, rule.date(1970).Format("20060102")+clock, tr.from, tr.to, tr.name, rule.String(), ""))

			continue
		}

		var dates []string

		for y := year - 1; y <= year+10; y++ {
			for _, o := range transitions(loc, y) {
				if o.dst == tr.dst {
					dates = append(dates, o.wall().Format("20060102T150405"))
				}
			}
		}

		tz.Components = append(tz.Components, observance(kind, dates[0], tr.from, tr.to, tr.name, "", strings.Join(dates[1:], ",")))
	}

	return tz, true
}

func observance(kind, start string, from, to int, name, rule, rdates string) *Component {
	c := &Component{Name: kind, Props: []vcf.Line{
		prop("DTSTART", start),
		prop("TZOFFSETFROM", offset(from)),
		prop("TZOFFSETTO", offset(to)),
	}, Components: nil}

	if name != "" && !strings.HasPrefix(name, "+") && !strings.HasPrefix(name, "-") {
		c.Props = append(c.Props, prop("TZNAME", name))
	}

	if rule != "" {
		c.Props = append(c.Props, prop("RRULE", rule))
	}

	if rdates != "" {
		c.Props = append(c.Props, prop("RDATE", rdates))
	}

	return c
}

// EnsureTimezones adds a VTIMEZONE for every TZID the calendar's main
// components use and does not define, when the TZID is an IANA name.
// RFC 5545 asks for one, and some clients read nothing else.
func EnsureTimezones(cal *Component) {
	have := map[string]bool{}
	for _, tz := range cal.Children("VTIMEZONE") {
		have[tz.Value("TZID")] = true
	}

	var added []*Component

	for _, m := range cal.Main() {
		year := time.Now().Year()
		if s, _, _, ok := span(m); ok {
			year = s.Year()
		}

		for _, p := range m.Props {
			tzid := firstValue(p.Param("TZID"))
			if tzid == "" || have[tzid] {
				continue
			}

			loc, err := time.LoadLocation(tzid)
			if err != nil {
				continue
			}

			if tz, ok := Timezone(loc, year); ok {
				have[tzid] = true

				added = append(added, tz)
			}
		}
	}

	if len(added) > 0 {
		cal.Components = append(added, cal.Components...)
	}
}
