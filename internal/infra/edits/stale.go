package edits

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/1995parham-me/farvardin/internal/domain/contact"
)

// DefaultStaleYears is how long a card must go unchanged to be reported
// as stale when the caller names no other span.
const DefaultStaleYears = 5

// StaleCard is one card of the stale report.
type StaleCard struct {
	ID      string
	ETag    string
	Display string
	// Changed is when the card last changed, from the history index; zero
	// when the history does not reach it.
	Changed time.Time
}

// StaleReport lists the cards worth a look: they cannot be used to reach
// anyone, hold nothing but a name, or have not changed in years.
type StaleReport struct {
	// OnlyName are cards with a name and nothing else.
	OnlyName []StaleCard
	// NoPhoneOrEmail are the other cards without a phone number or an
	// email address.
	NoPhoneOrEmail []StaleCard
	// Unchanged are cards not changed in Years, oldest first.
	Unchanged []StaleCard
	Years     int
}

// Stale reports the stale cards of an address book; it only reads. Group
// cards are left out. The last change of each card comes from the
// collection's history index (built once, then extended), so the report
// reads no git history per card; a card is checked as of now.
func (e Editor) Stale(bookName string, years int, now time.Time) (StaleReport, error) {
	if years <= 0 {
		years = DefaultStaleYears
	}

	col, snap, err := e.book(bookName)
	if err != nil {
		return StaleReport{}, err
	}

	if err := col.IndexHistory(); err != nil {
		return StaleReport{}, fmt.Errorf("reading history: %w", err)
	}

	out := StaleReport{OnlyName: nil, NoPhoneOrEmail: nil, Unchanged: nil, Years: years}
	cutoff := now.AddDate(-years, 0, 0)

	for _, o := range snap.Objects {
		c, _, err := e.Parse(col, o.ETag)
		if err != nil || c == nil || contact.IsGroup(*c) {
			continue
		}

		sc := StaleCard{ID: o.Name, ETag: o.ETag, Display: c.DisplayName(), Changed: time.Time{}}
		if revs, err := col.History(o.Name, 1); err == nil && len(revs) > 0 {
			sc.Changed = revs[0].When
		}

		switch {
		case contact.OnlyName(*c):
			out.OnlyName = append(out.OnlyName, sc)
		case !contact.Reachable(*c):
			out.NoPhoneOrEmail = append(out.NoPhoneOrEmail, sc)
		}

		if !sc.Changed.IsZero() && sc.Changed.Before(cutoff) {
			out.Unchanged = append(out.Unchanged, sc)
		}
	}

	byName := func(cards []StaleCard) {
		sort.SliceStable(cards, func(i, j int) bool { return strings.ToLower(cards[i].Display) < strings.ToLower(cards[j].Display) })
	}

	byName(out.OnlyName)
	byName(out.NoPhoneOrEmail)
	sort.SliceStable(out.Unchanged, func(i, j int) bool { return out.Unchanged[i].Changed.Before(out.Unchanged[j].Changed) })

	return out, nil
}
