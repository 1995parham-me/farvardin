package mcpserver

import (
	"strings"
	"testing"

	"github.com/1995parham-me/farvardin/internal/infra/store"
)

func TestGroupTools(t *testing.T) {
	t.Parallel()

	b, _ := backend(t)
	cs := connect(t, b)

	mk := func(name string) ContactDetail {
		c, isErr, msg := call[ContactDetail](t, cs, "create_contact", map[string]any{"full_name": name, "phones": []map[string]string{{"value": "+98912" + strings.Repeat("1", 7), "type": "cell"}}})
		if isErr {
			t.Fatalf("create %s: %s", name, msg)
		}

		return c
	}

	hamid, amin, sara := mk("Hamid"), mk("Amin"), mk("Sara")

	g, isErr, msg := call[Group](t, cs, "create_group", map[string]any{"name": "Home Services", "members": []string{hamid.ID, amin.ID}})
	if isErr || g.Name != "Home Services" || len(g.Members) != 2 || g.Members[0].Name != "Amin" {
		t.Fatalf("create_group: %s %+v", msg, g)
	}

	if _, isErr, _ := call[Group](t, cs, "create_group", map[string]any{"name": "home services"}); !isErr {
		t.Fatal("a second group of the same name must be refused")
	}

	if _, isErr, _ := call[Group](t, cs, "add_to_group", map[string]any{"group": "Home Services", "contacts": []string{g.ID}}); !isErr {
		t.Fatal("a group cannot be a member")
	}

	// Members carry their groups; group cards stay out of contact search.
	all, _, _ := call[SearchOut](t, cs, "search_contacts", map[string]any{"query": ""})
	if all.Total != 3 {
		t.Fatalf("search lists the group card: %+v", all)
	}

	only, _, _ := call[SearchOut](t, cs, "search_contacts", map[string]any{"query": "", "group": "home services"})
	if only.Total != 2 || len(only.Contacts[0].Groups) != 1 || only.Contacts[0].Groups[0] != "Home Services" {
		t.Fatalf("group filter: %+v", only)
	}

	g, isErr, msg = call[Group](t, cs, "add_to_group", map[string]any{"group": g.ID, "contacts": []string{sara.ID, hamid.ID}, "etag": g.ETag})
	if isErr || len(g.Members) != 3 {
		t.Fatalf("add_to_group: %s %+v", msg, g)
	}

	g, isErr, msg = call[Group](t, cs, "remove_from_group", map[string]any{"group": "Home Services", "contacts": []string{hamid.ID}})
	if isErr || len(g.Members) != 2 {
		t.Fatalf("remove_from_group: %s %+v", msg, g)
	}

	got, _, _ := call[ContactDetail](t, cs, "get_contact", map[string]any{"id": sara.ID})
	if len(got.Groups) != 1 {
		t.Fatalf("get_contact groups: %+v", got.Groups)
	}

	g, isErr, msg = call[Group](t, cs, "rename_group", map[string]any{"group": "Home Services", "name": "House"})
	if isErr || g.Name != "House" {
		t.Fatalf("rename_group: %s %+v", msg, g)
	}

	raw, _, _ := call[ContactDetail](t, cs, "get_contact", map[string]any{"id": g.ID, "format": "vcard"})
	if !strings.Contains(raw.Data, "N:House;;;;") || !strings.Contains(raw.Data, "X-ADDRESSBOOKSERVER-KIND:group") {
		t.Fatalf("renamed card:\n%s", raw.Data)
	}

	list, _, _ := call[GroupsOut](t, cs, "list_groups", map[string]any{})
	if len(list.Groups) != 1 || list.Groups[0].Name != "House" || len(list.Groups[0].Members) != 2 {
		t.Fatalf("list_groups: %+v", list)
	}

	// A member deleted elsewhere (a phone) is counted, not hidden.
	if err := b.Delete(store.AddressBook, "addressbook", amin.ID, "", "phone"); err != nil {
		t.Fatal(err)
	}

	list, _, _ = call[GroupsOut](t, cs, "list_groups", map[string]any{})
	if list.Groups[0].Missing != 1 {
		t.Fatalf("missing member: %+v", list.Groups[0])
	}

	done, isErr, msg := call[Done](t, cs, "delete_group", map[string]any{"group": "House"})
	if isErr || !done.OK {
		t.Fatalf("delete_group: %s", msg)
	}

	if got, _, _ := call[ContactDetail](t, cs, "get_contact", map[string]any{"id": sara.ID}); len(got.Groups) != 0 || got.Name != "Sara" {
		t.Fatalf("after delete_group: %+v", got)
	}
}

func TestDeleteContactLeavesGroups(t *testing.T) {
	t.Parallel()

	b, _ := backend(t)
	cs := connect(t, b)

	amin, isErr, msg := call[ContactDetail](t, cs, "create_contact", map[string]any{"full_name": "Amin"})
	if isErr {
		t.Fatalf("create: %s", msg)
	}

	if _, isErr, msg := call[Group](t, cs, "create_group", map[string]any{"name": "House", "members": []string{amin.ID}}); isErr {
		t.Fatalf("create_group: %s", msg)
	}

	// delete_contact takes the contact out of its groups.
	if done, isErr, msg := call[Done](t, cs, "delete_contact", map[string]any{"id": amin.ID}); isErr || !strings.Contains(done.Message, "taken out of House") {
		t.Fatalf("delete: %s %+v", msg, done)
	}

	list, _, _ := call[GroupsOut](t, cs, "list_groups", map[string]any{})
	if len(list.Groups[0].Members) != 0 || list.Groups[0].Missing != 0 {
		t.Fatalf("after delete_contact: %+v", list.Groups[0])
	}

	// restore_contact puts it back.
	if _, isErr, msg := call[ContactDetail](t, cs, "restore_contact", map[string]any{"id": amin.ID}); isErr {
		t.Fatalf("restore: %s", msg)
	}

	list, _, _ = call[GroupsOut](t, cs, "list_groups", map[string]any{})
	if len(list.Groups[0].Members) != 1 || list.Groups[0].Members[0].ID != amin.ID {
		t.Fatalf("after restore_contact: %+v", list.Groups[0])
	}
}

func TestGroupsURNUUID(t *testing.T) {
	t.Parallel()

	b, s := backend(t)
	cs := connect(t, b)

	// iOS and some importers write the UID itself with the urn:uuid:
	// prefix; group members never carry it.
	card := "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:urn:uuid:AB-12\r\nFN:Reza\r\nN:;Reza;;;\r\nEND:VCARD\r\n"
	if _, err := b.WriteCard("addressbook", "reza.vcf", []byte(card), "", "test"); err != nil {
		t.Fatal(err)
	}

	g, isErr, msg := call[Group](t, cs, "create_group", map[string]any{"name": "Family", "members": []string{"reza.vcf"}})
	if isErr || len(g.Members) != 1 || g.Members[0].ID != "reza.vcf" || g.Missing != 0 {
		t.Fatalf("create_group: %s %+v", msg, g)
	}

	got, _, _ := call[ContactDetail](t, cs, "get_contact", map[string]any{"id": "reza.vcf"})
	if len(got.Groups) != 1 || got.Groups[0] != "Family" {
		t.Fatalf("get_contact groups: %+v", got.Groups)
	}

	book, err := s.Collection(store.AddressBook, "addressbook")
	if err != nil {
		t.Fatal(err)
	}

	commits := func() int {
		revs, err := book.Recent(100)
		if err != nil {
			t.Fatal(err)
		}

		return len(revs)
	}

	// Adding a member already in, or removing one not in, writes nothing.
	before := commits()

	if g2, isErr, msg := call[Group](t, cs, "add_to_group", map[string]any{"group": "Family", "contacts": []string{"reza.vcf"}}); isErr || g2.ETag != g.ETag {
		t.Fatalf("add again: %s %+v", msg, g2)
	}

	if n := commits(); n != before {
		t.Fatalf("a no-op add committed: %d -> %d", before, n)
	}

	g, isErr, msg = call[Group](t, cs, "remove_from_group", map[string]any{"group": "Family", "contacts": []string{"reza.vcf"}})
	if isErr || len(g.Members) != 0 {
		t.Fatalf("remove_from_group: %s %+v", msg, g)
	}

	before = commits()

	if _, isErr, msg := call[Group](t, cs, "remove_from_group", map[string]any{"group": "Family", "contacts": []string{"reza.vcf"}}); isErr {
		t.Fatalf("remove again: %s", msg)
	}

	if n := commits(); n != before {
		t.Fatalf("a no-op remove committed: %d -> %d", before, n)
	}
}

func TestPruneGroupMembers(t *testing.T) {
	t.Parallel()

	b, _ := backend(t)
	cs := connect(t, b)

	group := "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:g1\r\nFN:Gym\r\nN:Gym;;;;\r\nX-ADDRESSBOOKSERVER-KIND:group\r\n" +
		"X-ADDRESSBOOKSERVER-MEMBER:urn:uuid:gone-1\r\nX-ADDRESSBOOKSERVER-MEMBER:urn:uuid:gone-2\r\nX-ADDRESSBOOKSERVER-MEMBER:urn:uuid:here\r\nEND:VCARD\r\n"
	for name, data := range map[string]string{
		"g1.vcf":   group,
		"here.vcf": "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:here\r\nFN:Here\r\nN:;Here;;;\r\nEND:VCARD\r\n",
	} {
		if _, err := b.WriteCard("addressbook", name, []byte(data), "", "test"); err != nil {
			t.Fatal(err)
		}
	}

	// A member whose contact is gone is removed by its UID.
	g, isErr, msg := call[Group](t, cs, "remove_from_group", map[string]any{"group": "Gym", "contacts": []string{"gone-1"}})
	if isErr || len(g.Members) != 2 || g.Missing != 1 {
		t.Fatalf("remove a dangling member: %s %+v", msg, g)
	}

	if _, isErr, _ := call[Group](t, cs, "remove_from_group", map[string]any{"group": "Gym", "contacts": []string{"never-a-member"}}); !isErr {
		t.Fatal("an unknown id must still be refused")
	}

	dry, isErr, msg := call[PruneOut](t, cs, "prune_group_members", map[string]any{})
	if isErr || dry.Applied || len(dry.Groups) != 1 || dry.Groups[0].Name != "Gym" || strings.Join(dry.Groups[0].Removed, ",") != "gone-2" {
		t.Fatalf("dry run: %s %+v", msg, dry)
	}

	if list, _, _ := call[GroupsOut](t, cs, "list_groups", map[string]any{}); list.Groups[0].Missing != 1 {
		t.Fatalf("the dry run wrote: %+v", list.Groups[0])
	}

	done, isErr, msg := call[PruneOut](t, cs, "prune_group_members", map[string]any{"apply": true})
	if isErr || !done.Applied || len(done.Groups) != 1 || done.Groups[0].Error != "" {
		t.Fatalf("apply: %s %+v", msg, done)
	}

	list, _, _ := call[GroupsOut](t, cs, "list_groups", map[string]any{})
	if len(list.Groups[0].Members) != 1 || list.Groups[0].Members[0].ID != "here.vcf" || list.Groups[0].Missing != 0 {
		t.Fatalf("after prune: %+v", list.Groups[0])
	}

	if again, _, _ := call[PruneOut](t, cs, "prune_group_members", map[string]any{}); len(again.Groups) != 0 {
		t.Fatalf("second run: %+v", again)
	}
}
