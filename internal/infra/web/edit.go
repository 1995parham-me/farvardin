package web

import (
	"cmp"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/1995parham-me/farvardin/internal/domain/contact"
	"github.com/1995parham-me/farvardin/internal/infra/edits"
	"github.com/1995parham-me/farvardin/internal/infra/store"
)

// The contact form: a new contact, editing one, and deleting one after a
// confirm page. Every write goes through h.edit, the validated write path
// that MCP and the phones use, with the ETag the page was rendered from.

// rowKinds are the multi-valued fields of the form, by their form name.
var rowKinds = []string{"tel", "email", "url"}

// rowTypes are the labels the form suggests for each kind of row; any
// other text becomes an Apple label.
var rowTypes = map[string][]string{
	"tel":   {"cell", "home", "work", "main", "iphone", "fax", "other"},
	"email": {"home", "work", "other"},
	"url":   {"home", "work", "other"},
}

// editRow is one phone, email or link row of the form.
type editRow struct {
	Kind  string
	Index int
	Value string
	Type  string
}

// formRows lists the rows of one kind, with a blank row at the end to add
// a value without another round trip.
func formRows(kind string, vals []contact.Labelled) []editRow {
	out := make([]editRow, 0, len(vals)+1)

	for i, v := range vals {
		out = append(out, editRow{Kind: kind, Index: i, Value: v.Value, Type: v.Type})
	}

	return append(out, editRow{Kind: kind, Index: len(vals), Value: "", Type: ""})
}

// rows returns the rows of the form for kind.
func rows(f *edits.Form, kind string) *[]contact.Labelled {
	switch kind {
	case "email":
		return &f.Emails
	case "url":
		return &f.URLs
	default:
		return &f.Phones
	}
}

// postedForm reads the contact form; rows without a value stay, so a
// re-rendered form keeps what was typed.
func postedForm(r *http.Request) edits.Form {
	p := r.PostForm
	f := edits.Form{
		FullName: p.Get("full_name"), Prefix: p.Get("prefix"), Given: p.Get("given"), Middle: p.Get("middle"),
		Family: p.Get("family"), Suffix: p.Get("suffix"), Nickname: p.Get("nickname"),
		Organization: p.Get("organization"), Title: p.Get("title"), Birthday: p.Get("birthday"), Note: p.Get("note"),
		Phones: nil, Emails: nil, URLs: nil,
	}

	for _, kind := range rowKinds {
		vals, types := p[kind], p[kind+"_type"]
		out := rows(&f, kind)

		for i, v := range vals {
			t := ""
			if i < len(types) {
				t = types[i]
			}

			if strings.TrimSpace(v) != "" || strings.TrimSpace(t) != "" {
				*out = append(*out, contact.Labelled{Value: v, Type: t})
			}
		}
	}

	return f
}

// rowAction applies the form's "add" or "remove" button, the way to add
// and remove rows without the script; it reports whether one was pressed.
func rowAction(r *http.Request, f *edits.Form) bool {
	if kind := r.PostForm.Get("add"); slices.Contains(rowKinds, kind) {
		// The blank row the page adds is the new one; keep the typed rows.
		out := rows(f, kind)
		*out = append(*out, contact.Labelled{Value: "", Type: ""})

		return true
	}

	kind, idx, ok := strings.Cut(r.PostForm.Get("remove"), ":")
	if !ok || !slices.Contains(rowKinds, kind) {
		return false
	}

	// Indexes count every posted row, blank ones included.
	vals, types := r.PostForm[kind], r.PostForm[kind+"_type"]
	i, err := strconv.Atoi(idx)

	out := rows(f, kind)
	*out = nil

	for j, v := range vals {
		if err == nil && j == i {
			continue
		}

		t := ""
		if j < len(types) {
			t = types[j]
		}

		if strings.TrimSpace(v) != "" || strings.TrimSpace(t) != "" {
			*out = append(*out, contact.Labelled{Value: v, Type: t})
		}
	}

	return true
}

// canEdit is the guard of every form write: writes enabled and the form
// posted from this site.
func (h *Handler) canEdit(w http.ResponseWriter, r *http.Request, del bool) bool {
	if h.write == nil || (del && h.edit.Delete == nil) || !sameOrigin(r) {
		http.Error(w, "forbidden", http.StatusForbidden)

		return false
	}

	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)

		return false
	}

	return true
}

// cardOf reads a card for the form, answering 404 itself.
func (h *Handler) cardOf(w http.ResponseWriter, r *http.Request) (*store.Collection, store.Object, *contact.Card, bool) {
	book, err := h.store.Collection(store.AddressBook, r.PathValue("book"))
	if err != nil {
		http.NotFound(w, r)

		return nil, store.Object{}, nil, false
	}

	snap, err := book.Snapshot()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)

		return nil, store.Object{}, nil, false
	}

	obj, ok := snap.Lookup(r.PathValue("name"))
	if !ok {
		http.NotFound(w, r)

		return nil, store.Object{}, nil, false
	}

	c, _, err := h.parse(book, obj.ETag)
	if err != nil || c == nil {
		http.Error(w, "the card does not parse", http.StatusUnprocessableEntity)

		return nil, store.Object{}, nil, false
	}

	return book, obj, c, true
}

// renderForm shows the contact form; file is "" for a new contact.
func (h *Handler) renderForm(w http.ResponseWriter, r *http.Request, status int, book, file, etag string, f edits.Form, failed string) {
	title := "New contact"
	if file != "" {
		title = "Edit " + cmp.Or(strings.TrimSpace(f.FullName), "contact")
	}

	h.renderStatus(w, r, status, "edit.html", map[string]any{
		"Title": title, "Book": book, "File": file, "ETag": etag, "Form": f, "Failed": failed,
		"Phones": formRows("tel", f.Phones), "Emails": formRows("email", f.Emails), "URLs": formRows("url", f.URLs),
		"Types": rowTypes,
	})
}

// writeStatus is the status of a form whose write failed.
func writeStatus(err error) int {
	switch {
	case errors.Is(err, edits.ErrChanged), errors.Is(err, store.ErrPrecondition):
		return http.StatusConflict
	case errors.Is(err, edits.ErrNotFound):
		return http.StatusNotFound
	default:
		return http.StatusUnprocessableEntity
	}
}

func writeMessage(err error) string {
	if errors.Is(err, edits.ErrChanged) || errors.Is(err, store.ErrPrecondition) {
		return "The card changed on another device since this form was opened. Open the form again to see the change; what you typed is below."
	}

	return err.Error()
}

func (h *Handler) newContactPage(w http.ResponseWriter, r *http.Request) {
	if _, err := h.store.Collection(store.AddressBook, r.PathValue("book")); err != nil || h.write == nil {
		http.NotFound(w, r)

		return
	}

	h.renderForm(w, r, http.StatusOK, r.PathValue("book"), "", "", edits.Form{}, "") //nolint:exhaustruct // an empty form
}

func (h *Handler) createContact(w http.ResponseWriter, r *http.Request) {
	if !h.canEdit(w, r, false) {
		return
	}

	bookName := r.PathValue("book")
	f := postedForm(r)

	if rowAction(r, &f) {
		h.renderForm(w, r, http.StatusOK, bookName, "", "", f, "")

		return
	}

	name, _, err := h.edit.Create(bookName, f, h.requester(r))
	if err != nil {
		h.renderForm(w, r, writeStatus(err), bookName, "", "", f, writeMessage(err))

		return
	}

	h.log.Info("contact created", "card", name, "user", userFrom(r.Context()))
	http.Redirect(w, r, h.prefix+"/contacts/"+url.PathEscape(bookName)+"/"+url.PathEscape(name)+"?created=1", http.StatusSeeOther)
}

func (h *Handler) editContactPage(w http.ResponseWriter, r *http.Request) {
	if h.write == nil {
		http.NotFound(w, r)

		return
	}

	book, obj, c, ok := h.cardOf(w, r)
	if !ok {
		return
	}

	if contact.IsGroup(*c) {
		http.Error(w, edits.ErrGroup.Error(), http.StatusBadRequest)

		return
	}

	h.renderForm(w, r, http.StatusOK, book.Name(), obj.Name, obj.ETag, edits.FormOf(*c), "")
}

func (h *Handler) updateContact(w http.ResponseWriter, r *http.Request) {
	if !h.canEdit(w, r, false) {
		return
	}

	bookName, name, etag := r.PathValue("book"), r.PathValue("name"), r.PostForm.Get("if_match")
	f := postedForm(r)

	if rowAction(r, &f) {
		h.renderForm(w, r, http.StatusOK, bookName, name, etag, f, "")

		return
	}

	if _, err := h.edit.Update(bookName, name, etag, f, h.requester(r)); err != nil {
		h.renderForm(w, r, writeStatus(err), bookName, name, etag, f, writeMessage(err))

		return
	}

	h.log.Info("contact edited", "card", name, "user", userFrom(r.Context()))
	http.Redirect(w, r, h.prefix+"/contacts/"+url.PathEscape(bookName)+"/"+url.PathEscape(name)+"?saved=1", http.StatusSeeOther)
}

// deletePage asks before a contact is deleted: a page, not a dialog, so
// it works without the script.
func (h *Handler) deletePage(w http.ResponseWriter, r *http.Request) {
	if h.write == nil || h.edit.Delete == nil {
		http.NotFound(w, r)

		return
	}

	book, obj, c, ok := h.cardOf(w, r)
	if !ok {
		return
	}

	if contact.IsGroup(*c) {
		http.Error(w, edits.ErrGroup.Error(), http.StatusBadRequest)

		return
	}

	_, hasPhoto := c.Get("PHOTO")

	h.render(w, r, "delete.html", map[string]any{
		"Title": "Delete " + c.DisplayName(), "Name": c.DisplayName(), "Book": book.Name(), "File": obj.Name, "ETag": obj.ETag,
		"HasPhoto": hasPhoto, "Org": c.Organization(), "Fields": fields(*c, h.region),
	})
}

func (h *Handler) deleteContact(w http.ResponseWriter, r *http.Request) {
	if !h.canEdit(w, r, true) {
		return
	}

	bookName, name := r.PathValue("book"), r.PathValue("name")
	display := name

	if book, err := h.store.Collection(store.AddressBook, bookName); err == nil {
		if snap, err := book.Snapshot(); err == nil {
			if obj, ok := snap.Lookup(name); ok {
				if c, _, err := h.parse(book, obj.ETag); err == nil && c != nil {
					display = c.DisplayName()
				}
			}
		}
	}

	if err := h.edit.Remove(bookName, name, r.PostForm.Get("if_match"), h.requester(r)); err != nil {
		http.Redirect(w, r, h.prefix+"/contacts/"+url.PathEscape(bookName)+"/"+url.PathEscape(name)+"?error="+url.QueryEscape(writeMessage(err)), http.StatusSeeOther)

		return
	}

	h.log.Info("contact deleted", "card", name, "user", userFrom(r.Context()))
	http.Redirect(w, r, h.prefix+"/contacts/"+url.PathEscape(bookName)+"/?deleted="+url.QueryEscape(display), http.StatusSeeOther)
}
