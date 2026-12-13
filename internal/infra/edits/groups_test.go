package edits_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/1995parham-me/farvardin/internal/domain/contact"
	"github.com/1995parham-me/farvardin/internal/infra/edits"
	"github.com/1995parham-me/farvardin/internal/infra/store"
)

func group(uid, fn string, members ...string) string {
	lines := make([]string, 0, 1+len(members))
	lines = append(lines, "X-ADDRESSBOOKSERVER-KIND:group")

	for _, m := range members {
		lines = append(lines, "X-ADDRESSBOOKSERVER-MEMBER:urn:uuid:"+m)
	}

	return "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:" + uid + "\r\nFN:" + fn + "\r\nN:" + fn + ";;;;\r\n" + strings.Join(lines, "\r\n") + "\r\nEND:VCARD\r\n"
}

func members(t *testing.T, book *store.Collection, name string) []string {
	t.Helper()

	c, err := contact.Parse([]byte(read(t, book, name)))
	if err != nil {
		t.Fatal(err)
	}

	m := c.Members()
	slices.Sort(m)

	return m
}

func TestMergeInheritsGroups(t *testing.T) {
	t.Parallel()

	e, book := setup(t)
	ka := put(t, e, "a.vcf", vcard("urn:uuid:a", "Ali", "TEL:+989123456789"), "")
	kb := put(t, e, "b.vcf", vcard("b", "Ali Work", "TEL:+989123456789"), "")
	put(t, e, "c.vcf", vcard("c", "Cyrus"), "")
	put(t, e, "work.vcf", group("work", "Work", "b", "c"), "")
	put(t, e, "both.vcf", group("both", "Both", "a", "b"), "")
	other := put(t, e, "other.vcf", group("other", "Other", "c"), "")

	res, err := e.Merge("addressbook", edits.Card{ID: "a.vcf", ETag: ka}, []edits.Card{{ID: "b.vcf", ETag: kb}}, who)
	if err != nil || len(res.Merged) != 1 || len(res.Groups) != 2 {
		t.Fatalf("merge %+v %v", res, err)
	}

	// The kept card (its UID has the urn:uuid: prefix) takes b's place.
	if got := strings.Join(members(t, book, "work.vcf"), ","); got != "a,c" {
		t.Errorf("work members %s", got)
	}

	if got := strings.Join(members(t, book, "both.vcf"), ","); got != "a" {
		t.Errorf("both members %s", got)
	}

	if _, etag, _ := book.Read("other.vcf"); etag != other {
		t.Error("a group without the merged cards was written")
	}
}

func TestDeleteAndRestoreGroups(t *testing.T) {
	t.Parallel()

	e, book := setup(t)
	put(t, e, "a.vcf", vcard("urn:uuid:a", "Ali"), "")
	put(t, e, "b.vcf", vcard("b", "Bita"), "")
	put(t, e, "family.vcf", group("family", "Family", "a", "b"), "")
	put(t, e, "work.vcf", group("work", "Work", "a"), "")
	gym := put(t, e, "gym.vcf", group("gym", "Gym", "b"), "")

	if _, err := e.DeleteContact("addressbook", "a.vcf", "stale", who); err == nil {
		t.Fatal("a stale etag must be refused")
	}

	res, err := e.DeleteContact("addressbook", "a.vcf", "", who)
	if err != nil || res.Display != "Ali" || len(res.Groups) != 2 {
		t.Fatalf("delete %+v %v", res, err)
	}

	if got := strings.Join(members(t, book, "family.vcf"), ","); got != "b" {
		t.Errorf("family after delete: %s", got)
	}

	if got := members(t, book, "work.vcf"); len(got) != 0 {
		t.Errorf("work after delete: %v", got)
	}

	if _, etag, _ := book.Read("gym.vcf"); etag != gym {
		t.Error("a group without the card was written")
	}

	// A group deleted in between is not brought back.
	if err := e.Delete(store.AddressBook, "addressbook", "work.vcf", "", who); err != nil {
		t.Fatal(err)
	}

	back, err := e.RestoreDeleted("addressbook", "a.vcf", who)
	if err != nil || back.ETag == "" || len(back.Groups) != 1 || back.Groups[0].ID != "family.vcf" {
		t.Fatalf("restore %+v %v", back, err)
	}

	if got := strings.Join(members(t, book, "family.vcf"), ","); got != "a,b" {
		t.Errorf("family after restore: %s", got)
	}
}

func TestPruneMembers(t *testing.T) {
	t.Parallel()

	e, book := setup(t)
	put(t, e, "a.vcf", vcard("a", "Ali"), "")
	put(t, e, "g.vcf", group("g", "Gym", "a", "gone"), "")

	dry, err := e.PruneMembers("addressbook", false, who)
	if err != nil || len(dry) != 1 || strings.Join(dry[0].Removed, ",") != "gone" {
		t.Fatalf("dry run %+v %v", dry, err)
	}

	if got := strings.Join(members(t, book, "g.vcf"), ","); got != "a,gone" {
		t.Fatalf("the dry run wrote: %s", got)
	}

	if _, err := e.PruneMembers("addressbook", true, who); err != nil {
		t.Fatal(err)
	}

	if got := strings.Join(members(t, book, "g.vcf"), ","); got != "a" {
		t.Fatalf("after prune: %s", got)
	}
}

// Remove, the web UI's delete, takes the card out of its groups too.
func TestRemoveLeavesGroups(t *testing.T) {
	t.Parallel()

	e, book := setup(t)
	ka := put(t, e, "a.vcf", vcard("urn:uuid:a", "Ali"), "")
	put(t, e, "b.vcf", vcard("b", "Bita"), "")
	put(t, e, "family.vcf", group("family", "Family", "a", "b"), "")

	if err := e.Remove("addressbook", "a.vcf", ka, who); err != nil {
		t.Fatal(err)
	}

	if got := strings.Join(members(t, book, "family.vcf"), ","); got != "b" {
		t.Errorf("family members %s", got)
	}
}
