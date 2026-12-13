package edits

import (
	"fmt"
	"slices"
	"time"

	"github.com/1995parham-me/farvardin/internal/domain/contact"
	"github.com/1995parham-me/farvardin/internal/infra/store"
)

// Group cards name their members by UID, so a change that removes a
// card or gives its place to another (delete, merge, restore) rewrites
// the groups that name it. Each group is its own validated write and its
// own commit; a group whose members stay the same is not written.

// GroupChange is what a change did to one group card.
type GroupChange struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Removed and Added are the member UIDs taken out and put in.
	Removed []string `json:"removed,omitempty"`
	Added   []string `json:"added,omitempty"`
	// Error is set when the group could not be written; the change it
	// belongs to still happened.
	Error string `json:"error,omitempty"`
}

// memberKey is the UID a group names a card by: its UID without the
// urn:uuid: prefix, the form contact.Card.Members returns.
func memberKey(c contact.Card) string { return contact.MemberUID(c.UID()) }

// rewriteGroups runs edit on the members of every group card among objs
// and writes back the groups it changed. With dry set nothing is
// written; the changes are still reported.
func (e Editor) rewriteGroups(bookName string, col *store.Collection, objs []store.Object, dry bool, requester string, edit func(members []string) []string) []GroupChange {
	var out []GroupChange

	for _, o := range objs {
		slim, _, err := e.Parse(col, o.ETag)
		if err != nil || slim == nil || !contact.IsGroup(*slim) {
			continue
		}

		before := slim.Members()
		after := edit(slices.Clone(before))

		gc := GroupChange{ID: o.Name, Name: slim.DisplayName(), Removed: nil, Added: nil, Error: ""}

		for _, m := range before {
			if !slices.Contains(after, m) {
				gc.Removed = append(gc.Removed, m)
			}
		}

		for _, m := range after {
			if !slices.Contains(before, m) && !slices.Contains(gc.Added, m) {
				gc.Added = append(gc.Added, m)
			}
		}

		if len(gc.Removed) == 0 && len(gc.Added) == 0 {
			continue
		}

		if !dry {
			if err := e.writeMembers(bookName, col, o, after, requester); err != nil {
				gc.Error = err.Error()
			}
		}

		out = append(out, gc)
	}

	return out
}

// writeMembers stores a group card with new members, under If-Match of
// the ETag it was read at.
func (e Editor) writeMembers(bookName string, col *store.Collection, o store.Object, members []string, requester string) error {
	g, _, err := e.Full(col, o.ETag)
	if err != nil || g == nil {
		return fmt.Errorf("reading %s: %w", o.Name, err)
	}

	out := *g
	out.SetMembers(members)
	out.Touch(time.Now())

	_, err = e.Write(bookName, o.Name, out.Encode(), o.ETag, requester)

	return err
}

// DeleteResult is a deleted card and the groups it was taken out of.
type DeleteResult struct {
	Name    string
	Display string
	Groups  []GroupChange
}

// DeleteContact deletes a card, matching ifMatch ("" deletes the card as
// it is now), and then takes its UID out of every group card that names
// it, so no group keeps a member that is gone. RestoreDeleted puts the
// card back in those groups.
func (e Editor) DeleteContact(bookName, name, ifMatch, requester string) (DeleteResult, error) {
	res := DeleteResult{Name: name, Display: "", Groups: nil}

	col, snap, err := e.book(bookName)
	if err != nil {
		return res, err
	}

	obj, err := current(snap, name, "")
	if err != nil {
		return res, err
	}

	if ifMatch == "" {
		ifMatch = obj.ETag
	}

	c, _, err := e.Parse(col, obj.ETag)
	if err != nil || c == nil {
		return res, fmt.Errorf("reading %s: %w", name, err)
	}

	res.Display = c.DisplayName()

	if err := e.Delete(store.AddressBook, bookName, name, ifMatch, requester); err != nil {
		return res, err
	}

	uid := memberKey(*c)
	if uid == "" {
		return res, nil
	}

	_, after, err := e.book(bookName)
	if err != nil {
		return res, err
	}

	res.Groups = e.rewriteGroups(bookName, col, after.Objects, false, requester, func(members []string) []string {
		return slices.DeleteFunc(members, func(m string) bool { return m == uid })
	})

	return res, nil
}

// PruneMembers lists, for every group card, the member UIDs that no card
// of the book has (a contact deleted by a phone, or before deletes took
// the UID out of its groups). With apply set it also removes them, one
// change per group.
func (e Editor) PruneMembers(bookName string, apply bool, requester string) ([]GroupChange, error) {
	col, snap, err := e.book(bookName)
	if err != nil {
		return nil, err
	}

	live := map[string]bool{}

	for _, o := range snap.Objects {
		if c, _, err := e.Parse(col, o.ETag); err == nil && c != nil {
			if uid := memberKey(*c); uid != "" {
				live[uid] = true
			}
		}
	}

	return e.rewriteGroups(bookName, col, snap.Objects, !apply, requester, func(members []string) []string {
		return slices.DeleteFunc(members, func(m string) bool { return !live[m] })
	}), nil
}
