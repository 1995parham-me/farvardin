package edits

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/1995parham-me/farvardin/internal/domain/contact"
	"github.com/1995parham-me/farvardin/internal/domain/vcf"
)

// Errors of the contact form.
var (
	ErrBadInput = errors.New("invalid input")
	ErrGroup    = errors.New("a group card is not edited as a contact")
)

// Form is the whole editable state of a contact, as a form shows it: not
// a change, but what the card should say. Fields that the form leaves as
// they were keep their lines byte for byte.
type Form struct {
	FullName     string
	Prefix       string
	Given        string
	Middle       string
	Family       string
	Suffix       string
	Nickname     string
	Organization string
	Title        string
	// Birthday is YYYY-MM-DD, --MM-DD without a year, or "".
	Birthday string
	Note     string
	Phones   []contact.Labelled
	Emails   []contact.Labelled
	URLs     []contact.Labelled
}

// FormOf reads the editable fields of a card.
func FormOf(c contact.Card) Form {
	n := c.Name()
	f := Form{
		FullName: c.FN(), Prefix: n.Prefix, Given: n.Given, Middle: n.Additional, Family: n.Family, Suffix: n.Suffix,
		Nickname: c.Value("NICKNAME"), Organization: c.Organization(), Title: c.Value("TITLE"),
		Birthday: "", Note: c.Value("NOTE"),
		Phones: labelled(c.Values("TEL")), Emails: labelled(c.Values("EMAIL")), URLs: labelled(c.Values("URL")),
	}

	for _, d := range c.Dates() {
		if d.Kind == contact.Birthday {
			f.Birthday = dateString(d)

			break
		}
	}

	return f
}

func dateString(d contact.Date) string {
	if d.Year == 0 {
		return fmt.Sprintf("--%02d-%02d", int(d.Month), d.Day)
	}

	return fmt.Sprintf("%04d-%02d-%02d", d.Year, int(d.Month), d.Day)
}

// labelled turns values into form rows: the free label when there is one,
// else the first type that says something ("cell", "home", "work").
func labelled(vals []contact.Value) []contact.Labelled {
	out := make([]contact.Labelled, 0, len(vals))

	for _, v := range vals {
		t := v.Label
		if t == "" {
			for _, typ := range v.Types {
				if typ != "internet" && typ != "voice" && typ != "pref" {
					t = typ

					break
				}
			}
		}

		out = append(out, contact.Labelled{Value: v.Value, Type: t})
	}

	return out
}

// Clean trims the form: line breaks as LF, spaces around single-line
// values, and rows without a value dropped.
func (f Form) Clean() Form {
	trim := strings.TrimSpace
	rows := func(in []contact.Labelled) []contact.Labelled {
		out := make([]contact.Labelled, 0, len(in))

		for _, l := range in {
			if v := trim(l.Value); v != "" {
				out = append(out, contact.Labelled{Value: v, Type: trim(l.Type)})
			}
		}

		return out
	}

	return Form{
		FullName: trim(f.FullName), Prefix: trim(f.Prefix), Given: trim(f.Given), Middle: trim(f.Middle),
		Family: trim(f.Family), Suffix: trim(f.Suffix), Nickname: trim(f.Nickname),
		Organization: trim(f.Organization), Title: trim(f.Title), Birthday: trim(f.Birthday),
		Note:   trim(strings.ReplaceAll(strings.ReplaceAll(f.Note, "\r\n", "\n"), "\r", "\n")),
		Phones: rows(f.Phones), Emails: rows(f.Emails), URLs: rows(f.URLs),
	}
}

// displayName is the name the card shows: the full name, else the name
// parts, else the organization.
func (f Form) displayName() string {
	if f.FullName != "" {
		return f.FullName
	}

	if s := strings.Join(strings.Fields(strings.Join([]string{f.Prefix, f.Given, f.Middle, f.Family, f.Suffix}, " ")), " "); s != "" {
		return s
	}

	return f.Organization
}

// check refuses a form that cannot be written. Emails are checked only
// when they are new: one a phone stored on the card is kept as it is,
// so it does not block an edit of another field.
func (f Form) check(old Form) error {
	if f.displayName() == "" {
		return fmt.Errorf("%w: a contact needs a name or an organization", ErrBadInput)
	}

	if f.Birthday != "" {
		if _, err := contact.ReadDate(f.Birthday); err != nil {
			return fmt.Errorf("%w: birthday %w", ErrBadInput, err)
		}
	}

	for _, e := range f.Emails {
		known := slices.ContainsFunc(old.Emails, func(o contact.Labelled) bool { return o.Value == e.Value })
		if !known && !strings.Contains(e.Value, "@") {
			return fmt.Errorf("%w: %q is not an email address", ErrBadInput, e.Value)
		}
	}

	return nil
}

// apply writes to c every field where f differs from old; the lines of
// the others stay as they are.
func (f Form) apply(c *contact.Card, old Form, regions []string) {
	nameParts := func(x Form) [5]string { return [5]string{x.Family, x.Given, x.Middle, x.Prefix, x.Suffix} }

	if f.displayName() != old.displayName() || f.FullName != old.FullName {
		c.SetText("FN", f.displayName())
	}

	if nameParts(f) != nameParts(old) {
		// Commas stay unescaped: in N they separate several values.
		esc := func(s string) string { return strings.ReplaceAll(vcf.Escape(s), `\,`, ",") }
		p := nameParts(f)
		c.Replace("N", []vcf.Line{plain("N", esc(p[0])+";"+esc(p[1])+";"+esc(p[2])+";"+esc(p[3])+";"+esc(p[4]))})
	}

	text := map[string][2]string{
		"NICKNAME": {f.Nickname, old.Nickname}, "TITLE": {f.Title, old.Title}, "NOTE": {f.Note, old.Note},
	}
	for _, name := range []string{"NICKNAME", "TITLE", "NOTE"} {
		if v := text[name]; v[0] != v[1] {
			c.SetText(name, v[0])
		}
	}

	if f.Organization != old.Organization {
		setOrganization(c, f.Organization)
	}

	if f.Birthday != old.Birthday {
		// check has read the date; SetBirthday writes the form of the
		// card's version (Apple's 1604 year in 3.0, --MMDD in 4.0).
		_ = c.SetBirthday(f.Birthday)
	}

	if !slices.Equal(f.Phones, old.Phones) {
		phones := slices.Clone(f.Phones)
		for i := range phones {
			// A number typed in the form goes in as E.164 when it can be
			// read; one a phone wrote its own way keeps it.
			if slices.ContainsFunc(old.Phones, func(o contact.Labelled) bool { return o.Value == phones[i].Value }) {
				continue
			}

			if e164, ok := contact.NormalizeTel(phones[i].Value, regions); ok {
				phones[i].Value = e164
			}
		}

		c.SetLabelled("TEL", phones)
	}

	if !slices.Equal(f.Emails, old.Emails) {
		c.SetLabelled("EMAIL", f.Emails)
	}

	if !slices.Equal(f.URLs, old.URLs) {
		c.SetLabelled("URL", f.URLs)
	}
}

func plain(name, value string) vcf.Line {
	return vcf.Line{Group: "", Name: name, Params: nil, Value: value, Spelling: ""}
}

// setOrganization replaces the company of ORG and keeps its departments;
// "" removes ORG.
func setOrganization(c *contact.Card, org string) {
	if org == "" {
		c.Replace("ORG", nil)

		return
	}

	l, ok := c.Get("ORG")
	if !ok {
		c.Replace("ORG", []vcf.Line{plain("ORG", vcf.Escape(org))})

		return
	}

	parts := l.Components()
	parts[0] = org

	for i := range parts {
		parts[i] = vcf.Escape(parts[i])
	}

	l.Value = strings.Join(parts, ";")
	c.Replace("ORG", []vcf.Line{l})
}

// Create stores a new contact with the fields of the form and returns its
// file name and ETag.
func (e Editor) Create(bookName string, f Form, requester string) (string, string, error) {
	f = f.Clean()
	if err := f.check(Form{}); err != nil { //nolint:exhaustruct // nothing is on a new card
		return "", "", err
	}

	if _, _, err := e.book(bookName); err != nil {
		return "", "", err
	}

	uid := newUID()
	c := contact.New(uid, f.displayName())
	f.apply(&c, FormOf(c).Clean(), e.Regions)
	c.Touch(time.Now())

	name := uid + ".vcf"

	etag, err := e.Write(bookName, name, c.Encode(), "", requester)
	if err != nil {
		return "", "", err
	}

	return name, etag, nil
}

// Update writes the form to a card that must still have the ETag the form
// was filled from. Only the fields that changed are rewritten; when none
// did, nothing is written and the current ETag is returned.
func (e Editor) Update(bookName, name, ifMatch string, f Form, requester string) (string, error) {
	f = f.Clean()

	col, snap, err := e.book(bookName)
	if err != nil {
		return "", err
	}

	if ifMatch == "" {
		return "", fmt.Errorf("%s: %w", name, ErrChanged)
	}

	obj, err := current(snap, name, ifMatch)
	if err != nil {
		return "", err
	}

	c, _, err := e.Full(col, obj.ETag)
	if err != nil || c == nil {
		return "", fmt.Errorf("reading %s: %w", name, err)
	}

	if contact.IsGroup(*c) {
		return "", ErrGroup
	}

	old := FormOf(*c).Clean()
	if err := f.check(old); err != nil {
		return "", err
	}

	before := c.Clone()
	f.apply(c, old, e.Regions)

	if contact.SameExceptRev(before, *c) {
		return obj.ETag, nil
	}

	c.Touch(time.Now())

	return e.Write(bookName, name, c.Encode(), obj.ETag, requester)
}

// Remove deletes a card that must still have the ETag the caller read,
// and takes it out of every group that names it (DeleteContact). The card
// stays in git history and can be restored.
func (e Editor) Remove(bookName, name, ifMatch, requester string) error {
	col, snap, err := e.book(bookName)
	if err != nil {
		return err
	}

	if ifMatch == "" {
		return fmt.Errorf("%s: %w", name, ErrChanged)
	}

	obj, err := current(snap, name, ifMatch)
	if err != nil {
		return err
	}

	if c, _, err := e.Parse(col, obj.ETag); err == nil && c != nil && contact.IsGroup(*c) {
		return ErrGroup
	}

	_, err = e.DeleteContact(bookName, name, obj.ETag, requester)

	return err
}

// newUID is a random (version 4) UUID.
func newUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b)

	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}
