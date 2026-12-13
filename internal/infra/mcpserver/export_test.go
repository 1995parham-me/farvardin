package mcpserver

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/1995parham-me/farvardin/internal/infra/store"
)

func TestExportContacts(t *testing.T) {
	t.Parallel()

	b, s := backend(t)
	cs := connect(t, b)

	book, _ := s.Collection(store.AddressBook, "addressbook")

	put := func(name, data string) {
		t.Helper()

		if _, _, err := book.Put(name, []byte(data), store.Condition{}, "test"); err != nil {
			t.Fatal(err)
		}
	}

	put("a.vcf", cardWithPhoto(t, "a", "Arash", 200))
	put("b.vcf", "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:b\r\nFN:Babak\r\nN:;Babak;;;\r\nCATEGORIES:Work\r\nEND:VCARD\r\n")
	put("g.vcf", "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:g\r\nFN:Family\r\nN:Family;;;;\r\nX-ADDRESSBOOKSERVER-KIND:group\r\nX-ADDRESSBOOKSERVER-MEMBER:urn:uuid:a\r\nEND:VCARD\r\n")

	all, isErr, msg := call[ExportOut](t, cs, "export_contacts", map[string]any{})
	if isErr || all.Format != "vcard3" || all.Count != 2 || all.Truncated || strings.Count(all.Data, "BEGIN:VCARD") != 2 || strings.Contains(all.Data, "PHOTO") || strings.Contains(all.Data, "Family") {
		t.Fatalf("all: %s %+v", msg, all)
	}

	withPhotos, _, _ := call[ExportOut](t, cs, "export_contacts", map[string]any{"group": "family", "format": "vcard4", "photos": true})
	if withPhotos.Count != 1 || !strings.Contains(withPhotos.Data, "VERSION:4.0") || !strings.Contains(withPhotos.Data, "PHOTO:data:image/jpeg;base64,") {
		t.Fatalf("group with photos: %+v", withPhotos)
	}

	cat, _, _ := call[ExportOut](t, cs, "export_contacts", map[string]any{"group": "Work"})
	if cat.Count != 1 || !strings.Contains(cat.Data, "FN:Babak") {
		t.Fatalf("category: %+v", cat)
	}

	js, isErr, msg := call[ExportOut](t, cs, "export_contacts", map[string]any{"ids": []string{"b.vcf", "a.vcf", "nobody.vcf"}, "format": "jscontact"})

	var cards []map[string]any
	if isErr || json.Unmarshal([]byte(js.Data), &cards) != nil || len(cards) != 2 || cards[0]["uid"] != "b" || len(js.Missing) != 1 {
		t.Fatalf("jscontact: %s %+v", msg, js)
	}

	small, _, _ := call[ExportOut](t, cs, "export_contacts", map[string]any{"max_bytes": 150})
	if !small.Truncated || small.Count != 1 || small.Total != 2 {
		t.Fatalf("limit: %+v", small)
	}

	for _, args := range []map[string]any{{"format": "csv"}, {"group": "Nobody"}, {"group": "Family", "ids": []string{"a.vcf"}}} {
		if _, isErr, _ := call[ExportOut](t, cs, "export_contacts", args); !isErr {
			t.Fatalf("%v went through", args)
		}
	}
}
