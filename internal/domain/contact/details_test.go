package contact_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/1995parham-me/farvardin/internal/domain/contact"
)

const v4card = "BEGIN:VCARD\r\nVERSION:4.0\r\nUID:v4\r\nFN:Ali\r\nN:;Ali;;;\r\nEND:VCARD\r\n"

func TestSetDatesPerVersion(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, in string
		want     []string
	}{
		{"3.0", apple, []string{
			"BDAY:1990-03-16\r\n",
			"item2.X-ABDATE;X-APPLE-OMIT-YEAR=1604:1604-06-01\r\nitem2.X-ABLabel:_$!<Anniversary>!$_\r\n",
			"item1.X-ABDATE:2020-01-02\r\nitem1.X-ABLabel:Moved to Madrid\r\n",
		}},
		{"4.0", v4card, []string{
			"BDAY:19900316\r\n",
			"ANNIVERSARY:--0601\r\n",
			"item1.X-ABDATE:20200102\r\nitem1.X-ABLabel:Moved to Madrid\r\n",
		}},
	} {
		c := mustParse(t, tc.in)

		if err := c.SetBirthday("1990-03-16"); err != nil {
			t.Fatal(err)
		}

		if err := c.SetAnniversary("--06-01"); err != nil {
			t.Fatal(err)
		}

		if err := c.SetOtherDates([]contact.Labelled{{Value: "20200102", Type: "Moved to Madrid"}}); err != nil {
			t.Fatal(err)
		}

		out := string(c.Encode())
		for _, w := range tc.want {
			if !strings.Contains(out, w) {
				t.Fatalf("%s: missing %q in\n%s", tc.name, w, out)
			}
		}

		// The old anniversary (item1) went with its label; nothing is doubled.
		if strings.Count(out, "Anniversary") > 1 || strings.Count(out, "BDAY") != 1 {
			t.Fatalf("%s: old dates left:\n%s", tc.name, out)
		}

		dates := c.Dates()
		i := slices.IndexFunc(dates, func(d contact.Date) bool { return d.Kind == contact.Anniversary })

		if len(dates) != 3 || i < 0 || dates[i].Year != 0 || dates[i].Month != 6 || dates[2].Label != "Moved to Madrid" {
			t.Fatalf("%s: dates %+v", tc.name, dates)
		}

		if issues := contact.Validate(mustParse(t, out)); len(issues) != 0 {
			t.Fatalf("%s: %v", tc.name, issues)
		}
	}
}

func TestReadDate(t *testing.T) {
	t.Parallel()

	for _, s := range []string{"1990-03-16", "19900316", "--03-16", "--0229"} {
		if _, err := contact.ReadDate(s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}

	for _, s := range []string{"1990-02-30", "16/03/1990", "--13-01", "1990-03-16T10:00:00Z", ""} {
		if _, err := contact.ReadDate(s); !errors.Is(err, contact.ErrBadDate) {
			t.Fatalf("%s: %v", s, err)
		}
	}
}

func TestAddressesRelatedAndLists(t *testing.T) {
	t.Parallel()

	in := strings.Replace(apple, "UID:me\r\n", "item5.ADR;type=HOME:;;Old St;Tehran;;;Iran\r\nitem5.X-ABADR:ir\r\nUID:me\r\n", 1)
	c := mustParse(t, in)

	c.SetAddresses([]contact.Address{
		{Street: "Calle Mayor 1, 2º", Locality: "Madrid", PostalCode: "28013", Country: "Spain", Type: "work"},
		{Street: "Summer house", Type: "Cottage"},
	})
	c.SetRelated([]contact.Related{{Name: "Sara", Type: "mother"}, {Name: "Omid", Type: "Climbing buddy"}})
	c.SetNicknames([]string{"Jani", "J, the second", "Jani"})
	c.SetCategories([]string{"Family", "Madrid"})

	out := string(c.Encode())
	for _, w := range []string{
		"ADR;TYPE=WORK:;;Calle Mayor 1\\, 2º;Madrid;;28013;Spain\r\n",
		"item2.ADR:;;Summer house;;;;\r\nitem2.X-ABLabel:Cottage\r\n",
		"item3.X-ABRELATEDNAMES:Sara\r\nitem3.X-ABLabel:_$!<Mother>!$_\r\n",
		"item4.X-ABRELATEDNAMES:Omid\r\nitem4.X-ABLabel:Climbing buddy\r\n",
		"NICKNAME:Jani,J\\, the second\r\n",
		"CATEGORIES:Family,Madrid\r\n",
	} {
		if !strings.Contains(out, w) {
			t.Fatalf("missing %q in\n%s", w, out)
		}
	}

	if strings.Contains(out, "Old St") || strings.Contains(out, "X-ABADR") {
		t.Fatalf("old address left:\n%s", out)
	}

	addrs := c.Addresses()
	if len(addrs) != 2 || addrs[0].Street != "Calle Mayor 1, 2º" || addrs[0].Type != "work" || addrs[1].Type != "Cottage" {
		t.Fatalf("addresses %+v", addrs)
	}

	if r := c.RelatedPeople(); len(r) != 2 || r[0].Type != "Mother" || r[1].Name != "Omid" {
		t.Fatalf("related %+v", r)
	}

	if n := c.Nicknames(); !slices.Equal(n, []string{"Jani", "J, the second"}) {
		t.Fatalf("nicknames %q", n)
	}

	// In 4.0, an RFC 6350 relation is a TYPE; another is an Apple label.
	v4 := mustParse(t, v4card)
	v4.SetRelated([]contact.Related{{Name: "Sara", Type: "Spouse"}, {Name: "urn:uuid:abc", Type: ""}, {Name: "Omid", Type: "Coach"}})

	out = string(v4.Encode())
	for _, w := range []string{"RELATED;VALUE=text;TYPE=spouse:Sara\r\n", "RELATED:urn:uuid:abc\r\n", "item1.RELATED;VALUE=text:Omid\r\nitem1.X-ABLabel:Coach\r\n"} {
		if !strings.Contains(out, w) {
			t.Fatalf("missing %q in\n%s", w, out)
		}
	}
}

func TestAddAndRemoveValues(t *testing.T) {
	t.Parallel()

	in := strings.Replace(apple, "UID:me\r\n", "item3.TEL:0912 345 6789\r\nitem3.X-ABLabel:Irancell\r\nUID:me\r\n", 1)
	c := mustParse(t, in)
	regions := []string{"IR"}

	if missing := c.RemoveValues("TEL", []string{"+98 912 345 6789", "+1 000"}, regions); !slices.Equal(missing, []string{"+1 000"}) {
		t.Fatalf("missing %q", missing)
	}

	if string(c.Encode()) != in {
		t.Fatal("a remove with a missing value changed the card")
	}

	// One number goes, with its label, in another form than it was written.
	if missing := c.RemoveValues("TEL", []string{"+98 912 345 6789"}, regions); missing != nil {
		t.Fatalf("missing %q", missing)
	}

	c.AddLabelled("TEL", []contact.Labelled{{Value: "+15555550100", Type: "cell"}, {Value: "+34600000000", Type: "Spain"}, {Value: "+34600000000", Type: ""}}, regions)
	c.AddLabelled("EMAIL", []contact.Labelled{{Value: "JANE@example.com", Type: ""}, {Value: "jd@work.example", Type: "work"}}, regions)

	// The added lines follow the ones of their property, in a group the
	// card does not use (item1 is the anniversary); the rest keep their
	// bytes.
	out := string(c.Encode())
	want := strings.Replace(apple, "TEL;type=CELL;type=VOICE;type=pref:+15555550100\r\n",
		"TEL;type=CELL;type=VOICE;type=pref:+15555550100\r\nitem2.TEL:+34600000000\r\nitem2.X-ABLabel:Spain\r\n", 1)
	want = strings.Replace(want, "EMAIL;type=INTERNET;type=HOME;type=pref:jane@example.com\r\n",
		"EMAIL;type=INTERNET;type=HOME;type=pref:jane@example.com\r\nEMAIL;TYPE=WORK:jd@work.example\r\n", 1)

	if out != want {
		t.Fatalf("got\n%s\nwant\n%s", out, want)
	}
}

func TestOnlyNameAndReachable(t *testing.T) {
	t.Parallel()

	bare := mustParse(t, "BEGIN:VCARD\r\nVERSION:3.0\r\nPRODID:x\r\nUID:b\r\nFN:Bare\r\nN:;Bare;;;\r\nNICKNAME:B\r\nORG:;\r\nREV:2020-01-01T00:00:00Z\r\nEND:VCARD\r\n")
	if !contact.OnlyName(bare) || contact.Reachable(bare) {
		t.Fatal("bare card")
	}

	noted := mustParse(t, strings.Replace(v4card, "END:VCARD", "NOTE:met in Lisbon\r\nEND:VCARD", 1))
	if contact.OnlyName(noted) || contact.Reachable(noted) {
		t.Fatal("card with a note")
	}

	if c := mustParse(t, apple); contact.OnlyName(c) || !contact.Reachable(c) {
		t.Fatal("full card")
	}

	photo := mustParse(t, strings.Replace(v4card, "END:VCARD", "PHOTO:data:image/jpeg;base64,AAAA\r\nEND:VCARD", 1)).Slim()
	if contact.OnlyName(photo) {
		t.Fatal("a slim card with a photo is more than a name")
	}
}

// Two labelled lists set one after the other get groups of their own, so
// the email's label is not read as the phone's.
func TestSetLabelledGroupsDoNotCollide(t *testing.T) {
	t.Parallel()

	c := mustParse(t, apple)
	c.SetLabelled("TEL", []contact.Labelled{{Value: "+34600000000", Type: "Spain"}})
	c.SetLabelled("EMAIL", []contact.Labelled{{Value: "j@uni.example", Type: "University"}})

	tel, email := c.Values("TEL"), c.Values("EMAIL")
	if len(tel) != 1 || tel[0].Label != "Spain" || len(email) != 1 || email[0].Label != "University" {
		t.Fatalf("tel %+v, email %+v", tel, email)
	}
}
