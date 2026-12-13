package dav

import (
	"errors"
	"fmt"
	"strings"

	"github.com/1995parham-me/farvardin/internal/domain/contact"
	"github.com/1995parham-me/farvardin/internal/infra/store"
)

// ErrInvalidCard is returned by WriteCard for a card that fails
// validation.
var ErrInvalidCard = errors.New("invalid card")

// WriteCard stores a card on behalf of the web UI, through the same checks
// a client write gets: it must parse, validate, keep its UID unique, and
// match ifMatch (the ETag it was edited from). Subscribers are pushed.
// The photo policy is not applied: the UI writes a photo on purpose.
func (h *Handler) WriteCard(book, name string, data []byte, ifMatch, requester string) (string, error) {
	col, err := h.store.Collection(store.AddressBook, book)
	if err != nil {
		return "", fmt.Errorf("address book %s: %w", book, err)
	}

	card, err := contact.Parse(data)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalidCard, err)
	}

	if issues := contact.Validate(card); contact.HasErrors(issues) {
		var msgs []string

		for _, i := range issues {
			if i.Severity == contact.Error {
				msgs = append(msgs, i.Message)
			}
		}

		return "", fmt.Errorf("%w: %s", ErrInvalidCard, strings.Join(msgs, "; "))
	}

	// The UI and MCP write a photo on purpose, so the photo policy is not
	// applied, but a binary line in the other version's form is still
	// rewritten: DAVx5 drops a 3.0 photo line in a 4.0 card.
	if fitted, changed := contact.FitBinary(card); changed {
		card = fitted
		data = fitted.Encode()
	}

	// The UID is checked under the collection's lock, so a client's
	// write of the same UID cannot land between the check and the commit.
	etag, _, err := col.PutChecked(name, data, store.Condition{IfMatch: ifMatch, IfNoneMatch: ifMatch == ""}, requester, h.uidFree(col, card.UID(), name))

	var conflict *uidConflictError

	switch {
	case errors.As(err, &conflict):
		return "", fmt.Errorf("%w: %w", ErrInvalidCard, conflict)
	case errors.Is(err, store.ErrWorktree):
		h.log.Warn("write committed; worktree not refreshed", "object", name, "error", err)
	case err != nil:
		return "", fmt.Errorf("storing %s: %w", name, err)
	}

	h.metrics.Write(string(store.AddressBook), "modified")
	h.pushChange(col)

	return etag, nil
}
