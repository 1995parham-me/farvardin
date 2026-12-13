package contact

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/1995parham-me/farvardin/internal/domain/vcf"
)

// Field-level edits beyond the single text properties of edit.go:
// structured addresses, the birthday, the anniversary and other labelled
// dates, related people, categories and nicknames, and adding or removing
// one phone, email or link without replacing the rest. Each edit writes
// the form the card's VERSION wants (vCard 3.0 the way iOS writes it, 4.0
// as RFC 6350 says) and leaves every other line as it was, byte for byte.

// Errors returned by the field edits.
var (
	ErrBadDate   = errors.New("not a date; use YYYY-MM-DD, or --MM-DD without a year")
	ErrNotOnCard = errors.New("not on the card")
)

// Address is a structured ADR. Type is home, work, or a free label.
type Address struct {
	POBox, Extended, Street, Locality, Region, PostalCode, Country string

	Type string
}

// Related is a related person: RELATED in vCard 4.0, Apple's
// X-ABRELATEDNAMES in 3.0. Type is spouse, child, mother, ... or a free
// label.
type Related struct {
	Name string
	Type string
}

// addressTypes go in ADR's TYPE parameter; any other type is a label.
var addressTypes = map[string]bool{"home": true, "work": true, "postal": true, "parcel": true, "dom": true, "intl": true}

// appleRelated are the related-name labels iOS has built in; it writes
// them wrapped as _$!<Mother>!$_.
var appleRelated = []string{"Father", "Mother", "Parent", "Brother", "Sister", "Child", "Friend", "Spouse", "Partner", "Assistant", "Manager", "Other"}

// orphanable are the lines that only describe another line of their group
// (its label, the country format of an address); they go when the group
// has nothing else left.
var orphanable = []string{"X-ABLABEL", "X-ABADR"}

// groups hands out property group names ("item7") a card does not use yet.
type groups struct {
	used map[string]bool
	next int
}

func newGroups(c Card) *groups {
	g := &groups{used: map[string]bool{}, next: 1}

	for _, l := range c.Lines {
		if l.Group != "" {
			g.used[strings.ToLower(l.Group)] = true
		}
	}

	return g
}

func (g *groups) fresh() string {
	for g.used["item"+strconv.Itoa(g.next)] {
		g.next++
	}

	n := "item" + strconv.Itoa(g.next)
	g.used[n] = true

	return n
}

func labelLine(group, label string) vcf.Line {
	return vcf.Line{Group: group, Name: "X-ABLABEL", Params: nil, Value: vcf.Escape(label), Spelling: "X-ABLabel"}
}

// typeCase writes a TYPE value the way the card's version does: upper case
// in 3.0 (as iOS), lower case in 4.0 (as RFC 6350).
func (c Card) typeCase(t string) string {
	if c.Version() == V4 {
		return strings.ToLower(t)
	}

	return strings.ToUpper(t)
}

// typed gives l its type: a known one in TYPE, anything else as an Apple
// X-ABLabel in a fresh group, which the returned lines then include.
func (c Card) typed(l vcf.Line, typ string, known map[string]bool, g *groups) []vcf.Line {
	t := strings.ToLower(strings.TrimSpace(typ))

	switch {
	case t == "":
	case t == "mobile":
		l.SetParam("TYPE", c.typeCase("cell"))
	case known[t]:
		l.SetParam("TYPE", c.typeCase(t))
	default:
		l.Group = g.fresh()

		return []vcf.Line{l, labelLine(l.Group, strings.TrimSpace(typ))}
	}

	return []vcf.Line{l}
}

// removeWhere drops the lines drop matches, and the label lines of groups
// left with nothing else. It returns where the first dropped line was, or
// -1 when nothing matched.
func (c *Card) removeWhere(drop func(vcf.Line) bool) int {
	at := -1
	kept := make([]vcf.Line, 0, len(c.Lines))

	for _, l := range c.Lines {
		if drop(l) {
			if at < 0 {
				at = len(kept)
			}

			continue
		}

		kept = append(kept, l)
	}

	if at < 0 {
		return -1
	}

	live := map[string]bool{}

	for _, l := range kept {
		if l.Group != "" && !slices.Contains(orphanable, l.Name) {
			live[l.Group] = true
		}
	}

	out := kept[:0]

	for i, l := range kept {
		if l.Group != "" && !live[l.Group] && slices.Contains(orphanable, l.Name) {
			if i < at {
				at--
			}

			continue
		}

		out = append(out, l)
	}

	c.Lines = out

	return at
}

// replaceWhere drops the lines drop matches and puts lines where the
// first of them was, or before END.
func (c *Card) replaceWhere(drop func(vcf.Line) bool, lines []vcf.Line) {
	at := c.removeWhere(drop)
	if at < 0 {
		at = len(c.Lines)
		if at > 0 && c.Lines[at-1].Name == "END" {
			at--
		}
	}

	c.Lines = slices.Insert(c.Lines, at, lines...)
}

// insertAfter puts lines after the last line of the property name (and
// that line's group), or before END when the card has none.
func (c *Card) insertAfter(name string, lines []vcf.Line) {
	at := -1

	for i, l := range c.Lines {
		if l.Name == name {
			at = i
		}
	}

	if at < 0 {
		c.replaceWhere(func(vcf.Line) bool { return false }, lines)

		return
	}

	if g := c.Lines[at].Group; g != "" {
		for at+1 < len(c.Lines) && c.Lines[at+1].Group == g {
			at++
		}
	}

	c.Lines = slices.Insert(c.Lines, at+1, lines...)
}

// ---- phones, emails and links, one at a time ------------------------------

// AddLabelled adds values to a multi-valued property (TEL, EMAIL, URL)
// after the ones the card has. A value the card already has (a phone
// number in any form, an email in any case) is skipped.
func (c *Card) AddLabelled(name string, values []Labelled, regions []string) {
	g := newGroups(*c)

	var lines []vcf.Line

	for _, v := range values {
		v.Value = strings.TrimSpace(v.Value)
		if v.Value == "" || c.hasValue(name, v.Value, regions) ||
			slices.ContainsFunc(lines, func(l vcf.Line) bool { return l.Name == name && sameValue(name, l, v.Value, regions) }) {
			continue
		}

		lines = append(lines, c.typed(line(name, vcf.Escape(v.Value)), v.Type, knownTypes, g)...)
	}

	if len(lines) > 0 {
		c.insertAfter(name, lines)
	}
}

func (c Card) hasValue(name, value string, regions []string) bool {
	return slices.ContainsFunc(c.Lines, func(l vcf.Line) bool { return l.Name == name && sameValue(name, l, value, regions) })
}

// RemoveValues removes every line of the property that holds one of
// values (a phone number in any form, an email in any case), with its
// label. It returns the values the card does not have; when there are
// any, the card is left as it was.
func (c *Card) RemoveValues(name string, values []string, regions []string) []string {
	var missing []string

	for _, v := range values {
		if !c.hasValue(name, v, regions) {
			missing = append(missing, v)
		}
	}

	if len(missing) > 0 {
		return missing
	}

	c.removeWhere(func(l vcf.Line) bool {
		return l.Name == name && slices.ContainsFunc(values, func(v string) bool { return sameValue(name, l, v, regions) })
	})

	return nil
}

// ---- addresses ------------------------------------------------------------

// Addresses returns the structured addresses.
func (c Card) Addresses() []Address {
	lines := c.All("ADR")
	out := make([]Address, 0, len(lines))

	for _, l := range lines {
		p := l.Components()
		for len(p) < 7 {
			p = append(p, "")
		}

		a := Address{POBox: p[0], Extended: p[1], Street: p[2], Locality: p[3], Region: p[4], PostalCode: p[5], Country: p[6], Type: c.Label(l)}

		if a.Type == "" {
			a.Type = strings.Join(slices.DeleteFunc(lowered(l.Param("TYPE")), func(t string) bool { return t == "pref" }), ",")
		}

		out = append(out, a)
	}

	return out
}

func lowered(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		out = append(out, strings.ToLower(s))
	}

	return out
}

// SetAddresses replaces every address. An address with every part empty
// is skipped.
func (c *Card) SetAddresses(addrs []Address) {
	g := newGroups(*c)

	var lines []vcf.Line

	for _, a := range addrs {
		parts := []string{a.POBox, a.Extended, a.Street, a.Locality, a.Region, a.PostalCode, a.Country}
		if strings.TrimSpace(strings.Join(parts, "")) == "" {
			continue
		}

		for i := range parts {
			parts[i] = vcf.Escape(strings.TrimSpace(parts[i]))
		}

		lines = append(lines, c.typed(line("ADR", strings.Join(parts, ";")), a.Type, addressTypes, g)...)
	}

	c.replaceWhere(func(l vcf.Line) bool { return l.Name == "ADR" }, lines)
}

// ---- dates ----------------------------------------------------------------

// ReadDate reads a date as the tools take it: YYYY-MM-DD, YYYYMMDD, or
// --MM-DD / --MMDD without a year. The day must exist in the month.
func ReadDate(s string) (Date, error) {
	d, ok := ParseDate(s)
	if !ok || strings.ContainsRune(s, 'T') {
		return Date{}, fmt.Errorf("%q: %w", s, ErrBadDate)
	}

	y := d.Year
	if y == 0 {
		y = 2000 // a leap year, so --02-29 is a date
	}

	if t := time.Date(y, d.Month, d.Day, 0, 0, 0, 0, time.UTC); t.Day() != d.Day {
		return Date{}, fmt.Errorf("%q: %w", s, ErrBadDate)
	}

	return d, nil
}

// dateLine writes d as property name the way the card's version does: in
// 4.0 the basic form of RFC 6350 (19900316, --0316); in 3.0 the extended
// form iOS writes (1990-03-16), and Apple's 1604 with X-APPLE-OMIT-YEAR
// for a date without a year.
func (c Card) dateLine(name string, d Date) vcf.Line {
	if c.Version() == V4 {
		if d.Year == 0 {
			return line(name, fmt.Sprintf("--%02d%02d", int(d.Month), d.Day))
		}

		return line(name, fmt.Sprintf("%04d%02d%02d", d.Year, int(d.Month), d.Day))
	}

	if d.Year == 0 {
		l := line(name, fmt.Sprintf("1604-%02d-%02d", int(d.Month), d.Day))
		l.SetParam("X-APPLE-OMIT-YEAR", "1604")

		return l
	}

	return line(name, fmt.Sprintf("%04d-%02d-%02d", d.Year, int(d.Month), d.Day))
}

// isAnniversary matches every way a card holds its anniversary: 4.0's
// ANNIVERSARY, the X-ANNIVERSARY of other 3.0 writers, and Apple's
// X-ABDATE labelled Anniversary.
func (c Card) isAnniversary(l vcf.Line) bool {
	switch l.Name {
	case "ANNIVERSARY", "X-ANNIVERSARY":
		return true
	case "X-ABDATE":
		return strings.EqualFold(c.Label(l), "Anniversary")
	default:
		return false
	}
}

// SetBirthday sets BDAY; "" removes it.
func (c *Card) SetBirthday(value string) error {
	var lines []vcf.Line

	if value = strings.TrimSpace(value); value != "" {
		d, err := ReadDate(value)
		if err != nil {
			return err
		}

		lines = []vcf.Line{c.dateLine("BDAY", d)}
	}

	c.replaceWhere(func(l vcf.Line) bool { return l.Name == "BDAY" }, lines)

	return nil
}

// SetAnniversary sets the anniversary; "" removes it. A 4.0 card gets
// ANNIVERSARY; a 3.0 card gets the X-ABDATE labelled Anniversary that iOS
// writes and shows. Any other form the card had goes.
func (c *Card) SetAnniversary(value string) error {
	var lines []vcf.Line

	if value = strings.TrimSpace(value); value != "" {
		d, err := ReadDate(value)
		if err != nil {
			return err
		}

		if c.Version() == V4 {
			lines = []vcf.Line{c.dateLine("ANNIVERSARY", d)}
		} else {
			l := c.dateLine("X-ABDATE", d)
			l.Group = newGroups(*c).fresh()
			lines = []vcf.Line{l, labelLine(l.Group, "_$!<Anniversary>!$_")}
		}
	}

	c.replaceWhere(c.isAnniversary, lines)

	return nil
}

// SetOtherDates replaces the labelled dates that are neither the birthday
// nor the anniversary (Apple's X-ABDATE, in both versions). Each value is
// a date; its type is the label ("Other" when empty).
func (c *Card) SetOtherDates(values []Labelled) error {
	g := newGroups(*c)

	var lines []vcf.Line

	for _, v := range values {
		d, err := ReadDate(v.Value)
		if err != nil {
			return err
		}

		label := strings.TrimSpace(v.Type)
		if label == "" || strings.EqualFold(label, "other") {
			label = "_$!<Other>!$_"
		}

		l := c.dateLine("X-ABDATE", d)
		l.Group = g.fresh()
		lines = append(lines, l, labelLine(l.Group, label))
	}

	c.replaceWhere(func(l vcf.Line) bool { return l.Name == "X-ABDATE" && !c.isAnniversary(l) }, lines)

	return nil
}

// ---- related people -------------------------------------------------------

// RelatedPeople returns RELATED and X-ABRELATEDNAMES, with their types or
// labels.
func (c Card) RelatedPeople() []Related {
	var out []Related

	for _, l := range c.Lines {
		if l.Name != "RELATED" && l.Name != "X-ABRELATEDNAMES" {
			continue
		}

		r := Related{Name: l.Text(), Type: c.Label(l)}
		if r.Type == "" {
			r.Type = strings.Join(slices.DeleteFunc(lowered(l.Param("TYPE")), func(t string) bool { return t == "pref" }), ",")
		}

		out = append(out, r)
	}

	return out
}

// SetRelated replaces every related person. A 3.0 card gets Apple's
// X-ABRELATEDNAMES with its label (iOS's own labels wrapped as it writes
// them); a 4.0 card gets RELATED;VALUE=text with an RFC 6350 type, or an
// X-ABLabel for any other.
func (c *Card) SetRelated(people []Related) {
	g := newGroups(*c)

	var lines []vcf.Line

	for _, p := range people {
		name, typ := strings.TrimSpace(p.Name), strings.TrimSpace(p.Type)
		if name == "" {
			continue
		}

		if c.Version() == V4 {
			l := line("RELATED", vcf.Escape(name))
			if !strings.HasPrefix(strings.ToLower(name), memberPrefix) {
				l.SetParam("VALUE", "text")
			}

			if slices.Contains(relatedTypes, strings.ToLower(typ)) {
				l.SetParam("TYPE", strings.ToLower(typ))
				typ = ""
			}

			lines = append(lines, c.typed(l, typ, nil, g)...)

			continue
		}

		l := line("X-ABRELATEDNAMES", vcf.Escape(name))
		if typ == "" {
			lines = append(lines, l)

			continue
		}

		if i := slices.IndexFunc(appleRelated, func(a string) bool { return strings.EqualFold(a, typ) }); i >= 0 {
			typ = "_$!<" + appleRelated[i] + ">!$_"
		}

		l.Group = g.fresh()
		lines = append(lines, l, labelLine(l.Group, typ))
	}

	c.replaceWhere(func(l vcf.Line) bool { return l.Name == "RELATED" || l.Name == "X-ABRELATEDNAMES" }, lines)
}

// ---- lists of text --------------------------------------------------------

// Nicknames returns every NICKNAME value, comma-separated ones split.
func (c Card) Nicknames() []string {
	return c.textList("NICKNAME")
}

func (c Card) textList(name string) []string {
	var out []string

	for _, l := range c.All(name) {
		for _, raw := range vcf.SplitUnescaped(l.Value, ',') {
			if v := strings.TrimSpace(vcf.Unescape(raw)); v != "" && !slices.Contains(out, v) {
				out = append(out, v)
			}
		}
	}

	return out
}

// setTextList writes values as one comma-separated line of name (the
// form both versions define for NICKNAME and CATEGORIES); no values
// removes it.
func (c *Card) setTextList(name string, values []string) {
	var parts []string

	for _, v := range values {
		v = strings.TrimSpace(v)
		if v != "" && !slices.Contains(parts, vcf.Escape(v)) {
			parts = append(parts, vcf.Escape(v))
		}
	}

	var lines []vcf.Line
	if len(parts) > 0 {
		lines = []vcf.Line{line(name, strings.Join(parts, ","))}
	}

	c.replaceWhere(func(l vcf.Line) bool { return l.Name == name }, lines)
}

// SetNicknames replaces the nicknames.
func (c *Card) SetNicknames(values []string) { c.setTextList("NICKNAME", values) }

// SetCategories replaces the categories.
func (c *Card) SetCategories(values []string) { c.setTextList("CATEGORIES", values) }

// ---- how much a card holds --------------------------------------------------

// nameOnly are the properties that name a card or keep its books, not a
// way to reach or know the person.
var nameOnly = map[string]bool{
	"BEGIN": true, "END": true, "VERSION": true, "PRODID": true, "UID": true, "REV": true,
	"FN": true, "N": true, "NICKNAME": true, "SORT-STRING": true, "KIND": true, "X-ADDRESSBOOKSERVER-KIND": true,
	"X-PHONETIC-FIRST-NAME": true, "X-PHONETIC-MIDDLE-NAME": true, "X-PHONETIC-LAST-NAME": true, "X-ABLABEL": true,
}

// Reachable reports whether a card has a phone number or an email address.
func Reachable(c Card) bool {
	return slices.ContainsFunc(c.Lines, func(l vcf.Line) bool {
		return (l.Name == "TEL" || l.Name == "EMAIL") && strings.TrimSpace(l.Text()) != ""
	})
}

// OnlyName reports whether a card holds nothing but its name: no number,
// address, organization, date, note, photo or any other property with a
// value.
func OnlyName(c Card) bool {
	return !slices.ContainsFunc(c.Lines, func(l vcf.Line) bool {
		if nameOnly[l.Name] {
			return false
		}

		// A slim card's photo has no value left, but it is a photo.
		return slices.Contains(binaryProps, l.Name) || strings.Trim(l.Value, " ;,") != ""
	})
}
