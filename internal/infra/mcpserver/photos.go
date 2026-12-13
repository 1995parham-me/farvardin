package mcpserver

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/1995parham-me/farvardin/internal/domain/contact"
	"github.com/1995parham-me/farvardin/internal/infra/store"
)

// The photo tools: set or remove a contact's photo, and put back the full
// photos that phones replaced with thumbnails.

func (t tools) registerPhotos(s *mcp.Server, tool func(name, desc string, ann *mcp.ToolAnnotations) *mcp.Tool) {
	// Open world: it fetches from the URL it is given.
	fetches := writes(false)
	fetches.OpenWorldHint = new(true)

	mcp.AddTool(s, tool("set_contact_photo", "Set a contact's photo from base64 image data or an https URL (JPEG, PNG, GIF or WebP; at most 10 MB, public addresses only), or remove it. The photo is scaled like a phone's, and the write is checked and committed like any other. Pass the etag you read.", fetches), t.setPhoto)
	mcp.AddTool(s, tool("restore_low_res_photos", "For every contact whose photo is 128 px or smaller (lint_contacts lists them), find the largest photo in its history and, when it has at least 4 times the pixels, put it back. A dry run by default: pass apply to write. Reports what was found for each contact.", writes(false)), t.restoreLowRes)
}

// lowResSide is the longest side of a photo lint_contacts calls low
// resolution.
const lowResSide = 128

func lowRes(p contact.PhotoInfo) bool {
	return max(p.Width, p.Height) > 0 && max(p.Width, p.Height) <= lowResSide
}

// SetPhotoIn is the input of set_contact_photo.
type SetPhotoIn struct {
	ID     string `json:"id"`
	Book   string `json:"book,omitempty"`
	ETag   string `json:"etag,omitempty"   jsonschema:"the etag you read; the change fails if the contact changed since"`
	Data   string `json:"data,omitempty"   jsonschema:"the image as base64, or as a data: URI"`
	URL    string `json:"url,omitempty"    jsonschema:"an https URL of the image; only public addresses are fetched"`
	Remove bool   `json:"remove,omitempty" jsonschema:"remove the photo instead of setting one"`
}

// SetPhotoOut is the contact after the change.
type SetPhotoOut struct {
	ContactDetail

	PhotoNote string `json:"photo_note,omitempty"`
}

func (t tools) setPhoto(ctx context.Context, req *mcp.CallToolRequest, in SetPhotoIn) (*mcp.CallToolResult, SetPhotoOut, error) {
	given := 0

	for _, set := range []bool{in.Data != "", in.URL != "", in.Remove} {
		if set {
			given++
		}
	}

	if given != 1 {
		return nil, SetPhotoOut{}, fmt.Errorf("%w: pass exactly one of data, url and remove", ErrBadInput)
	}

	book, obj, cur, err := t.load(in.Book, in.ID)
	if err != nil {
		return nil, SetPhotoOut{}, err
	}

	ifMatch := in.ETag
	if ifMatch == "" {
		ifMatch = obj.ETag
	}

	var (
		out  contact.Card
		note string
	)

	if in.Remove {
		if _, ok := cur.PhotoInfo(); !ok {
			return nil, SetPhotoOut{ContactDetail: t.detail(book.Name(), obj, *cur), PhotoNote: "the contact has no photo"}, nil
		}

		out, note = contact.RemovePhoto(*cur), "the photo was removed; contact_history keeps it"
	} else {
		data, err := t.photoBytes(ctx, in)
		if err != nil {
			return nil, SetPhotoOut{}, err
		}

		var action contact.PhotoAction

		out, action, err = contact.SetPhoto(*cur, data, t.b.Photo)
		if err != nil {
			return nil, SetPhotoOut{}, fmt.Errorf("%w: %w", ErrBadInput, err)
		}

		note = photoActionNote(action)
	}

	out.Touch(time.Now())

	if _, err := t.b.WriteCard(book.Name(), in.ID, out.Encode(), ifMatch, requester(req)); err != nil {
		return nil, SetPhotoOut{}, err
	}

	_, obj, stored, err := t.load(book.Name(), in.ID)
	if err != nil {
		return nil, SetPhotoOut{}, err
	}

	return nil, SetPhotoOut{ContactDetail: t.detail(book.Name(), obj, *stored), PhotoNote: note}, nil
}

// photoBytes returns the image of a set_contact_photo call, decoded from
// its data or fetched from its URL.
func (t tools) photoBytes(ctx context.Context, in SetPhotoIn) ([]byte, error) {
	if in.URL != "" {
		client := t.b.PhotoClient
		if client == nil {
			client = publicClient()
		}

		return fetchPhoto(ctx, client, in.URL)
	}

	payload := in.Data
	if strings.HasPrefix(payload, "data:") {
		_, after, ok := strings.Cut(payload, ",")
		if !ok {
			return nil, fmt.Errorf("%w: the data: URI has no comma", ErrBadInput)
		}

		payload = after
	}

	payload = strings.Join(strings.Fields(payload), "")

	data, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		return nil, fmt.Errorf("%w: data is not base64: %w", ErrBadInput, err)
	}

	if len(data) > maxPhotoBytes {
		return nil, fmt.Errorf("%w: the image is larger than %d bytes", ErrBadInput, maxPhotoBytes)
	}

	return data, nil
}

// Limits of a photo fetched from a URL.
const (
	maxPhotoBytes     = 10 << 20
	photoFetchTimeout = 20 * time.Second
	maxPhotoRedirects = 5
)

var (
	errFetch      = errors.New("cannot fetch the photo")
	errNotPublic  = errors.New("the address is not public")
	errHTTPSOnly  = errors.New("only https URLs are fetched")
	notPublicNets = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),       // "this network"; some kernels reach the host
		netip.MustParsePrefix("::/96"),           // IPv4-compatible, can embed private IPv4
		netip.MustParsePrefix("100.64.0.0/10"),   // carrier-grade NAT, Tailscale
		netip.MustParsePrefix("192.0.0.0/24"),    // IETF protocol assignments
		netip.MustParsePrefix("198.18.0.0/15"),   // benchmarking
		netip.MustParsePrefix("240.0.0.0/4"),     // reserved
		netip.MustParsePrefix("64:ff9b::/96"),    // NAT64, can reach private IPv4
		netip.MustParsePrefix("64:ff9b:1::/48"),  // local-use NAT64
		netip.MustParsePrefix("2002::/16"),       // 6to4, can embed private IPv4
		netip.MustParsePrefix("2001::/32"),       // Teredo
		netip.MustParsePrefix("2001:db8::/32"),   // documentation
		netip.MustParsePrefix("fec0::/10"),       // deprecated site-local
		netip.MustParsePrefix("100::/64"),        // discard
		netip.MustParsePrefix("2001:10::/28"),    // ORCHID
		netip.MustParsePrefix("2001:20::/28"),    // ORCHIDv2
		netip.MustParsePrefix("3fff::/20"),       // documentation
		netip.MustParsePrefix("5f00::/16"),       // segment routing
		netip.MustParsePrefix("192.88.99.0/24"),  // 6to4 relay anycast
		netip.MustParsePrefix("203.0.113.0/24"),  // documentation
		netip.MustParsePrefix("198.51.100.0/24"), // documentation
		netip.MustParsePrefix("192.0.2.0/24"),    // documentation
	}
)

// publicAddr reports whether a photo may be fetched from ip: not
// loopback, private, link-local, multicast or another special range, so a
// URL cannot make the server reach its own network.
func publicAddr(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return false
	}

	for _, p := range notPublicNets {
		if p.Contains(ip) {
			return false
		}
	}

	return true
}

// publicClient fetches only over https and only from public addresses.
// The address is checked when the connection is made, after the name is
// resolved, so neither a redirect nor a name that resolves to a private
// address gets through. No proxy is used: it would hide the address. The
// client is made for one fetch, so it keeps no idle connection open
// after it.
func publicClient() *http.Client {
	dialer := &net.Dialer{ //nolint:exhaustruct // the timeouts and the check
		Timeout: 10 * time.Second,
		ControlContext: func(_ context.Context, _, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return fmt.Errorf("%w: %w", errNotPublic, err)
			}

			ip, err := netip.ParseAddr(host)
			if err != nil || !publicAddr(ip) {
				return fmt.Errorf("%w: %s", errNotPublic, host)
			}

			return nil
		},
	}

	transport := &http.Transport{ //nolint:exhaustruct // no proxy, bounded waits
		Proxy:                  nil,
		DisableKeepAlives:      true,
		DialContext:            dialer.DialContext,
		ForceAttemptHTTP2:      true,
		TLSHandshakeTimeout:    10 * time.Second,
		ResponseHeaderTimeout:  10 * time.Second,
		MaxResponseHeaderBytes: 64 << 10,
	}

	return &http.Client{ //nolint:exhaustruct // no cookie jar
		Transport:     transport,
		Timeout:       photoFetchTimeout,
		CheckRedirect: checkPhotoRedirect,
	}
}

func checkPhotoRedirect(req *http.Request, via []*http.Request) error {
	if req.URL.Scheme != "https" {
		return errHTTPSOnly
	}

	if len(via) >= maxPhotoRedirects {
		return fmt.Errorf("%w: more than %d redirects", errFetch, maxPhotoRedirects)
	}

	return nil
}

// fetchPhoto downloads an image over https: at most maxPhotoBytes, within
// photoFetchTimeout, and only a response that says it is an image.
func fetchPhoto(ctx context.Context, client *http.Client, raw string) ([]byte, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("%w: %q is not a URL", ErrBadInput, raw)
	}

	if u.Scheme != "https" {
		return nil, fmt.Errorf("%w: %w", ErrBadInput, errHTTPSOnly)
	}

	if u.User != nil {
		return nil, fmt.Errorf("%w: the URL must not hold a user name or password", ErrBadInput)
	}

	ctx, cancel := context.WithTimeout(ctx, photoFetchTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errFetch, err)
	}

	req.Header.Set("Accept", "image/*")

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errFetch, err)
	}

	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: the server answered %s", errFetch, resp.Status)
	}

	media, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || !strings.HasPrefix(media, "image/") {
		return nil, fmt.Errorf("%w: the URL is not an image (Content-Type %q)", errFetch, resp.Header.Get("Content-Type"))
	}

	if resp.ContentLength > maxPhotoBytes {
		return nil, fmt.Errorf("%w: the image is larger than %d bytes", errFetch, maxPhotoBytes)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxPhotoBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errFetch, err)
	}

	if len(data) > maxPhotoBytes {
		return nil, fmt.Errorf("%w: the image is larger than %d bytes", errFetch, maxPhotoBytes)
	}

	return data, nil
}

// RestoreLowResIn is the input of restore_low_res_photos.
type RestoreLowResIn struct {
	Book  string `json:"book,omitempty"  jsonschema:"one address book; default all"`
	Apply bool   `json:"apply,omitempty" jsonschema:"write the restored photos; without it nothing changes"`
}

// LowResCard is what restore_low_res_photos found for one contact.
type LowResCard struct {
	ID       string `json:"id"`
	Book     string `json:"book"`
	Name     string `json:"name"`
	Current  string `json:"current"            jsonschema:"the size of the photo now"`
	Best     string `json:"best,omitempty"     jsonschema:"the size of the largest photo in its history"`
	Revision string `json:"revision,omitempty" jsonschema:"the revision that photo is from"`
	Action   string `json:"action"             jsonschema:"restored, would restore, kept (no earlier photo with 4 times the pixels), or failed with the reason"`
}

// RestoreLowResOut reports every low-resolution photo.
type RestoreLowResOut struct {
	Cards      []LowResCard `json:"cards"`
	LowRes     int          `json:"low_res"`
	Restorable int          `json:"restorable"`
	Restored   int          `json:"restored"`
	Applied    bool         `json:"applied"`
}

// historyDepth is how many revisions of a card are searched for a photo.
const historyDepth = 200

func (t tools) restoreLowRes(_ context.Context, req *mcp.CallToolRequest, in RestoreLowResIn) (*mcp.CallToolResult, RestoreLowResOut, error) {
	books := t.b.Store.Collections(store.AddressBook)
	if in.Book != "" {
		b, err := t.book(in.Book)
		if err != nil {
			return nil, RestoreLowResOut{}, err
		}

		books = []*store.Collection{b}
	}

	out := RestoreLowResOut{Cards: nil, LowRes: 0, Restorable: 0, Restored: 0, Applied: in.Apply}

	for _, book := range books {
		snap, err := book.Snapshot()
		if err != nil {
			return nil, RestoreLowResOut{}, fmt.Errorf("reading %s: %w", book.Name(), err)
		}

		for _, o := range snap.Objects {
			c, _, err := t.b.Parse(book, o.ETag)
			if err != nil || c == nil {
				continue
			}

			p, ok := c.PhotoInfo()
			if !ok || !lowRes(p) {
				continue
			}

			out.LowRes++

			r := t.restoreOne(req, book, o, *c, p, in.Apply)
			if r.Revision != "" {
				out.Restorable++
			}

			if r.Action == "restored" {
				out.Restored++
			}

			out.Cards = append(out.Cards, r)
		}
	}

	return nil, out, nil
}

// restoreOne finds the largest earlier photo of one low-resolution card
// and, with apply, writes it back.
func (t tools) restoreOne(req *mcp.CallToolRequest, book *store.Collection, o store.Object, c contact.Card, p contact.PhotoInfo, apply bool) LowResCard {
	r := LowResCard{ID: o.Name, Book: book.Name(), Name: c.DisplayName(), Current: fmt.Sprintf("%dx%d", p.Width, p.Height), Best: "", Revision: "", Action: ""}

	revs, err := book.History(o.Name, historyDepth)
	if err != nil {
		r.Action = "failed: reading history: " + err.Error()

		return r
	}

	var best contact.PhotoInfo

	for _, rev := range revs {
		if rev.ETag == "" || rev.ETag == o.ETag {
			continue
		}

		old, _, err := t.b.Parse(book, rev.ETag)
		if err != nil || old == nil {
			continue
		}

		if q, ok := old.PhotoInfo(); ok && q.Width*q.Height > best.Width*best.Height {
			best, r.Revision = q, rev.ETag
		}
	}

	if r.Revision == "" || best.Width*best.Height < 4*p.Width*p.Height {
		r.Revision, r.Action = "", "kept"
		if best.Width > 0 {
			r.Best = fmt.Sprintf("%dx%d", best.Width, best.Height)
		}

		return r
	}

	r.Best = fmt.Sprintf("%dx%d", best.Width, best.Height)

	if !apply {
		r.Action = "would restore"

		return r
	}

	cur, _, err := t.b.Full(book, o.ETag)
	if err != nil || cur == nil {
		r.Action = fmt.Sprintf("failed: reading the contact: %v", err)

		return r
	}

	old, _, err := t.b.Full(book, r.Revision)
	if err != nil || old == nil {
		r.Action = fmt.Sprintf("failed: reading revision %s: %v", r.Revision, err)

		return r
	}

	if _, err := t.b.WriteCard(book.Name(), o.Name, contact.WithPhotoOf(*cur, *old).Encode(), o.ETag, requester(req)); err != nil {
		r.Action = "failed: " + err.Error()

		return r
	}

	r.Action = "restored"

	return r
}
