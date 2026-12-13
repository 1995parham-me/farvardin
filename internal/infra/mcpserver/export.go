package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/1995parham-me/farvardin/internal/domain/contact"
	"github.com/1995parham-me/farvardin/internal/infra/store"
)

func (t tools) registerExport(s *mcp.Server, tool func(name, desc string, ann *mcp.ToolAnnotations) *mcp.Tool) {
	mcp.AddTool(s, tool("export_contacts", "Export contacts as text: one group (its name or id), a list of ids, or everyone, as vCard 3.0, vCard 4.0 or JSContact. Photos are left out unless you ask for them, and the export stops at a size limit; truncated says whether it did.", readOnly()), t.exportContacts)
}

// Export size limits, in bytes.
const (
	defaultExportBytes = 512 << 10
	maxExportBytes     = 10 << 20
)

// ExportIn is the input of export_contacts.
type ExportIn struct {
	Group    string   `json:"group,omitempty"     jsonschema:"export the members of this group (its name or id), or of this category"`
	IDs      []string `json:"ids,omitempty"       jsonschema:"export these contacts; without group or ids every contact is exported (group cards are not)"`
	Book     string   `json:"book,omitempty"      jsonschema:"address book name; default the first"`
	Format   string   `json:"format,omitempty"    jsonschema:"vcard3 (default), vcard4 or jscontact"`
	Photos   bool     `json:"photos,omitempty"    jsonschema:"include photos, which can be large; default they are left out"`
	MaxBytes int      `json:"max_bytes,omitempty" jsonschema:"stop before the export is larger than this (default 524288, at most 10485760)"`
}

// ExportOut is the exported text.
type ExportOut struct {
	Format    string   `json:"format"`
	Count     int      `json:"count"             jsonschema:"contacts in data"`
	Total     int      `json:"total"             jsonschema:"contacts selected"`
	Truncated bool     `json:"truncated"         jsonschema:"the size limit stopped the export before every selected contact"`
	Missing   []string `json:"missing,omitempty" jsonschema:"ids that are not in the address book or do not parse"`
	Data      string   `json:"data"`
}

func (t tools) exportContacts(_ context.Context, _ *mcp.CallToolRequest, in ExportIn) (*mcp.CallToolResult, ExportOut, error) {
	format := strings.ToLower(strings.TrimSpace(in.Format))
	switch format {
	case "":
		format = "vcard3"
	case "vcard3", "vcard4", "jscontact":
	default:
		return nil, ExportOut{}, fmt.Errorf("%w: format must be vcard3, vcard4 or jscontact", ErrBadInput)
	}

	limit := in.MaxBytes
	if limit <= 0 {
		limit = defaultExportBytes
	}

	limit = min(limit, maxExportBytes)

	if strings.TrimSpace(in.Group) != "" && len(in.IDs) > 0 {
		return nil, ExportOut{}, fmt.Errorf("%w: pass a group or ids, not both", ErrBadInput)
	}

	gi, err := t.groups(in.Book)
	if err != nil {
		return nil, ExportOut{}, err
	}

	objs, missing, err := t.exportSelection(gi, in)
	if err != nil {
		return nil, ExportOut{}, err
	}

	out := ExportOut{Format: format, Count: 0, Total: len(objs), Truncated: false, Missing: missing, Data: ""}

	var (
		parts []string
		size  int
	)

	for _, o := range objs {
		text, err := t.exportOne(gi.book, o, gi.cards[o.Name], format, in.Photos)
		if err != nil {
			out.Missing = append(out.Missing, o.Name)
			out.Total--

			continue
		}

		// A JSON array adds a separator per card.
		if size+len(text)+2 > limit {
			out.Truncated = true

			break
		}

		parts = append(parts, text)
		size += len(text) + 2
		out.Count++
	}

	if format == "jscontact" {
		out.Data = "[" + strings.Join(parts, ",\n") + "]"
	} else {
		out.Data = strings.Join(parts, "")
	}

	return nil, out, nil
}

// exportSelection returns the objects an export covers, in address book
// order (or the order of the ids given), and the ids that are not there.
func (t tools) exportSelection(gi *groupIndex, in ExportIn) ([]store.Object, []string, error) {
	var (
		objs    []store.Object
		missing []string
	)

	if len(in.IDs) > 0 {
		for _, id := range in.IDs {
			o, ok := gi.snap.Lookup(id)
			if !ok || gi.cards[id] == nil {
				missing = append(missing, id)

				continue
			}

			objs = append(objs, o)
		}

		return objs, missing, nil
	}

	keep := func(contact.Card) bool { return true }

	if ref := strings.TrimSpace(in.Group); ref != "" {
		if g, err := gi.find(ref); err == nil {
			members := g.card.Members()
			keep = func(c contact.Card) bool { return slices.Contains(members, memberKey(c)) }
		} else if gi.hasCategory(ref) {
			keep = func(c contact.Card) bool {
				return slices.ContainsFunc(c.Categories(), func(s string) bool { return strings.EqualFold(s, ref) })
			}
		} else {
			return nil, nil, err
		}
	}

	for _, o := range gi.snap.Objects {
		c, ok := gi.cards[o.Name]
		if !ok || contact.IsGroup(*c) || !keep(*c) {
			continue
		}

		objs = append(objs, o)
	}

	return objs, nil, nil
}

// hasCategory reports whether a contact has the category, ignoring case
// as the export's selection does.
func (gi *groupIndex) hasCategory(name string) bool {
	for cat := range gi.categories {
		if strings.EqualFold(cat, name) {
			return true
		}
	}

	return false
}

// exportOne writes one card in the export's format. slim is the cached
// card; the full one is read only when its media values are needed.
func (t tools) exportOne(book *store.Collection, o store.Object, slim *contact.Card, format string, photos bool) (string, error) {
	c := *slim

	if photos || c.HasKey() {
		full, _, err := t.b.Full(book, o.ETag)
		if err != nil || full == nil {
			return "", fmt.Errorf("%s does not parse: %w", o.Name, err)
		}

		c = *full
	}

	if !photos {
		c = contact.WithoutMedia(c)
	}

	switch format {
	case "jscontact":
		js, err := json.Marshal(contact.ToJSContact(c, photos))
		if err != nil {
			return "", fmt.Errorf("converting %s: %w", o.Name, err)
		}

		return string(js), nil
	case "vcard4":
		c4, err := contact.Convert(c, contact.V4)
		if err != nil {
			return "", fmt.Errorf("converting %s: %w", o.Name, err)
		}

		return string(c4.Encode()), nil
	default:
		c3, err := contact.Convert(c, contact.V3)
		if err != nil {
			return "", fmt.Errorf("converting %s: %w", o.Name, err)
		}

		return string(c3.Encode()), nil
	}
}
