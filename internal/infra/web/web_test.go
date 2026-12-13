package web_test

import (
	"bytes"
	"encoding/base64"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/1995parham-me/farvardin/internal/domain/contact"
	"github.com/1995parham-me/farvardin/internal/infra/auth"
	"github.com/1995parham-me/farvardin/internal/infra/dav"
	"github.com/1995parham-me/farvardin/internal/infra/store"
	"github.com/1995parham-me/farvardin/internal/infra/web"
)

func jpegB64(t *testing.T, size int) string {
	t.Helper()

	img := image.NewRGBA(image.Rect(0, 0, size, size))
	for y := range size {
		for x := range size {
			img.Set(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: 90, A: 255})
		}
	}

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}

	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func card(photo string) string {
	bday := time.Now().AddDate(0, 0, 10).Format("--0102")

	return "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:a\r\nFN:Alice Example\r\nN:Example;Alice;;;\r\nTEL;TYPE=cell:+15555550100\r\nBDAY:" + bday + "\r\nPHOTO;ENCODING=b;TYPE=JPEG:" + photo + "\r\nEND:VCARD\r\n"
}

func setup(t *testing.T) (*httptest.Server, *http.Client, *store.Collection) {
	t.Helper()

	return setupRegion(t)
}

func setupRegion(t *testing.T, region ...string) (*httptest.Server, *http.Client, *store.Collection) {
	t.Helper()

	root := t.TempDir()

	s, err := store.Open(root, "user", store.Author{Name: "T", Email: "t@example.com"})
	if err != nil {
		t.Fatal(err)
	}

	if err := s.EnsureDefaults(); err != nil {
		t.Fatal(err)
	}

	book, _ := s.Collection(store.AddressBook, "addressbook")

	// History: a big photo from the iPhone, then a thumbnail from DAVx5.
	if _, _, err := book.Put("a.vcf", []byte(card(jpegB64(t, 400))), store.Condition{}, "iOS/27.0.1 (24A446) dataaccessd/1.0"); err != nil {
		t.Fatal(err)
	}

	if _, _, err := book.Put("a.vcf", []byte(card(jpegB64(t, 96))), store.Condition{}, "DAVx5/4.5.10-ose (at.bitfire.davdroid)"); err != nil {
		t.Fatal(err)
	}

	log := slog.New(slog.DiscardHandler)
	d := dav.New(s, dav.Options{
		Prefix: "", UIPath: "/ui/", MaxResourceSize: 1 << 20,
		Photo:     contact.PhotoPolicy{MaxSize: 0, Guard: false, Stabilize: false, ThumbnailSize: 0, Quality: 0},
		Birthdays: true, BirthdayAlarmDays: 0, BirthdayColor: "#FF2D55", AllowCollectionDelete: false, CalendarUserAddress: "", Push: nil,
	}, log, nil)

	hash, err := auth.Hash("s3cret")
	if err != nil {
		t.Fatal(err)
	}

	sessions, err := web.NewSessions(web.SessionOptions{
		Users: map[string]string{"parham": hash}, SecretFile: filepath.Join(root, "ui.key"), TTL: 0, Secure: false, CookiePath: "/ui",
	})
	if err != nil {
		t.Fatal(err)
	}

	ui, err := web.New(s, d.Cache(), d.Birthdays, web.Options{Prefix: "/ui", DAVPrefix: "", Sessions: sessions, Writer: d.WriteCard, Full: d.Full(), ThumbnailCacheBytes: 1 << 20, PhoneRegion: region, Deleter: d.DeleteObject, Push: false, MCP: false}, log)
	if err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	mux.Handle("/ui/", ui)
	mux.Handle("/", d)

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar} //nolint:exhaustruct // test client

	return srv, client, book
}

func get(t *testing.T, c *http.Client, u string) (int, string) {
	t.Helper()

	resp, err := c.Get(u) //nolint:noctx // test
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = resp.Body.Close() }()

	b, _ := io.ReadAll(resp.Body)

	return resp.StatusCode, string(b)
}

func TestLoginPagesAndPhotoRestore(t *testing.T) {
	t.Parallel()

	srv, c, book := setup(t)

	// Not signed in: every page sends you to the login page.
	st, body := get(t, c, srv.URL+"/ui/")
	if st != http.StatusOK || !strings.Contains(body, `name="password"`) {
		t.Fatalf("expected the login page, got %d", st)
	}

	resp, err := c.PostForm(srv.URL+"/ui/login", url.Values{"username": {"parham"}, "password": {"wrong"}, "next": {"/ui/"}}) //nolint:noctx // test
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong password: %d", resp.StatusCode)
	}

	resp, err = c.PostForm(srv.URL+"/ui/login", url.Values{"username": {"parham"}, "password": {"s3cret"}, "next": {"//evil.example/"}}) //nolint:noctx // test
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Request.URL.Host != strings.TrimPrefix(srv.URL, "http://") || resp.Request.URL.Path != "/ui/" {
		t.Fatalf("login: %d at %s", resp.StatusCode, resp.Request.URL)
	}

	pages := map[string][]string{
		"/ui/":                                {"Good ", "Low-res photos", "Android · DAVx5 4.5.10", "Coming up"},
		"/ui/contacts/addressbook/":           {"Alice Example", "Low-res photo", "96px"},
		"/ui/contacts/addressbook/?f=lowres":  {"Alice Example"},
		"/ui/contacts/addressbook/a.vcf":      {"Photo history", "400×400", "96×96", "photo 400×400 → 96×96", "iPhone · iOS 27.0.1", "Restore", "data-copy"},
		"/ui/calendars/birthdays/":            {"Alice Example"},
		"/ui/calendars/calendar/":             {"Nothing in the next 90 days"},
		"/ui/lint":                            {"Lint"},
		"/ui/static/style.css":                {"--pink: #FF69B4"},
		"/ui/photo/addressbook/a.vcf?s=96&v=": {"\xff\xd8"},
	}

	for page, wants := range pages {
		st, body := get(t, c, srv.URL+page)
		if st != http.StatusOK {
			t.Fatalf("%s: %d\n%s", page, st, body)
		}

		for _, w := range wants {
			if !strings.Contains(body, w) {
				t.Fatalf("%s lacks %q", page, w)
			}
		}
	}

	// Restore the 400 px photo. Without a same-origin Origin it is refused.
	revs, _ := book.History("a.vcf", 10)
	snap, _ := book.Snapshot()
	cur, _ := snap.Lookup("a.vcf")
	form := url.Values{"from": {revs[1].ETag}, "if_match": {cur.ETag}}

	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/ui/contacts/addressbook/a.vcf/photo", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err = c.Do(req)
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("restore without Origin: %d", resp.StatusCode)
	}

	req, _ = http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/ui/contacts/addressbook/a.vcf/photo", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", srv.URL)

	resp, err = c.Do(req)
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Request.URL.RawQuery, "restored=1") {
		t.Fatalf("restore: %d at %s", resp.StatusCode, resp.Request.URL)
	}

	data, _, _ := book.Read("a.vcf")

	restored, err := contact.Parse(data)
	if err != nil {
		t.Fatal(err)
	}

	if p, _ := restored.Photo(); p.Width != 400 {
		t.Fatalf("restored photo is %d px", p.Width)
	}

	if after, _ := book.History("a.vcf", 1); !strings.HasPrefix(after[0].Requester, "farvardin web UI (parham)") {
		t.Fatalf("requester %q", after[0].Requester)
	}

	// Sign out ends the session.
	resp, err = c.PostForm(srv.URL+"/ui/logout", nil) //nolint:noctx // test
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	if _, body := get(t, c, srv.URL+"/ui/"); !strings.Contains(body, `name="password"`) {
		t.Fatal("still signed in after logout")
	}
}

func TestPhoneLintAndFix(t *testing.T) {
	t.Parallel()

	srv, c, book := setupRegion(t, "IR")

	const vcard = "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:b\r\nFN:Babak\r\nN:;Babak;;;\r\n" +
		"item1.TEL;type=CELL:0912 345 6789\r\nitem1.X-ABLabel:Persian\r\nEND:VCARD\r\n"

	if _, _, err := book.Put("b.vcf", []byte(vcard), store.Condition{}, "iOS/27.0.1 (24A446) dataaccessd/1.0"); err != nil {
		t.Fatal(err)
	}

	resp, err := c.PostForm(srv.URL+"/ui/login", url.Values{"username": {"parham"}, "password": {"s3cret"}, "next": {"/ui/"}}) //nolint:noctx // test
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	pages := map[string][]string{
		"/ui/lint":                                  {"is not in international form → &#43;989123456789"},
		"/ui/contacts/addressbook/b.vcf":            {"Add country codes (1)", `href="tel:&#43;989123456789"`},
		"/ui/contacts/addressbook/?q=%2B98912345":   {"Babak"},
		"/ui/contacts/addressbook/?q=0912+345+6789": {"Babak"},
	}

	for page, wants := range pages {
		_, body := get(t, c, srv.URL+page)
		for _, want := range wants {
			if !strings.Contains(body, want) {
				t.Errorf("%s lacks %q:\n%s", page, want, body)
			}
		}
	}

	snap, _ := book.Snapshot()
	cur, _ := snap.Lookup("b.vcf")

	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/ui/contacts/addressbook/b.vcf/phones", strings.NewReader(url.Values{"if_match": {cur.ETag}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", srv.URL)

	resp, err = c.Do(req)
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Request.URL.RawQuery, "phones=1") {
		t.Fatalf("fix: %d at %s", resp.StatusCode, resp.Request.URL)
	}

	data, _, _ := book.Read("b.vcf")
	if want := strings.Replace(vcard, "0912 345 6789", "+989123456789", 1); string(data) != want {
		t.Fatalf("stored:\n%s\nwant:\n%s", data, want)
	}

	if _, body := get(t, c, srv.URL+"/ui/lint"); strings.Contains(body, "international form") {
		t.Fatal("still reported after the fix")
	}
}

// post sends a form from the UI's own origin and returns where the
// redirects ended.
func post(t *testing.T, c *http.Client, srv *httptest.Server, path string, form url.Values) *url.URL {
	t.Helper()

	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", srv.URL)

	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	return resp.Request.URL
}

func TestTidy(t *testing.T) {
	t.Parallel()

	srv, c, book := setupRegion(t, "IR", "ES")

	putCard := func(name, uid, fn string, lines ...string) string {
		t.Helper()

		data := "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:" + uid + "\r\nFN:" + fn + "\r\nN:;" + fn + ";;;\r\n" + strings.Join(lines, "\r\n") + "\r\nEND:VCARD\r\n"

		etag, _, err := book.Put(name, []byte(data), store.Condition{}, "DAVx5/4.5.10-ose (at.bitfire.davdroid)")
		if err != nil {
			t.Fatal(err)
		}

		return etag
	}

	ka := putCard("k.vcf", "k", "Kubit", "TEL:0912 352 5311")
	kb := putCard("l.vcf", "l", "Kubit Support", "TEL:+989123525311", "EMAIL:help@kubit.example")
	putCard("m.vcf", "m", "Correos", "TEL:900 400 004")

	resp, err := c.PostForm(srv.URL+"/ui/login", url.Values{"username": {"parham"}, "password": {"s3cret"}, "next": {"/ui/"}}) //nolint:noctx // test
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	// Duplicates, then merge l.vcf into k.vcf.
	if _, body := get(t, c, srv.URL+"/ui/duplicates"); !strings.Contains(body, "same number &#43;989123525311") || !strings.Contains(body, "Kubit Support") {
		t.Fatalf("duplicates page:\n%s", body)
	}

	if u := post(t, c, srv, "/ui/duplicates/merge", url.Values{"book": {"addressbook"}, "keep": {"k.vcf"}, "id": {"k.vcf", "l.vcf"}, "etag": {ka, "stale"}}); !strings.Contains(u.RawQuery, "error=") {
		t.Fatalf("stale merge went through: %s", u)
	}

	u := post(t, c, srv, "/ui/duplicates/merge", url.Values{"book": {"addressbook"}, "keep": {"k.vcf"}, "id": {"k.vcf", "l.vcf"}, "etag": {ka, kb}})
	if u.Path != "/ui/contacts/addressbook/k.vcf" || u.Query().Get("merged") != "1" {
		t.Fatalf("merge: %s", u)
	}

	if data, _, _ := book.Read("k.vcf"); !strings.Contains(string(data), "EMAIL:help@kubit.example") {
		t.Fatalf("merged card:\n%s", data)
	}

	// The merged-away card is listed as deleted and can come back.
	if _, body := get(t, c, srv.URL+"/ui/deleted"); !strings.Contains(body, "Kubit Support") || !strings.Contains(body, "Web UI") {
		t.Fatalf("deleted page:\n%s", body)
	}

	u = post(t, c, srv, "/ui/deleted/restore", url.Values{"book": {"addressbook"}, "name": {"l.vcf"}})
	if u.Path != "/ui/contacts/addressbook/l.vcf" || !strings.Contains(u.RawQuery, "back=1") {
		t.Fatalf("restore deleted: %s", u)
	}

	if data, _, _ := book.Read("l.vcf"); !strings.Contains(string(data), "FN:Kubit Support") {
		t.Fatalf("restored card:\n%s", data)
	}

	// Restore k.vcf to the version before the merge.
	snap, _ := book.Snapshot()
	cur, _ := snap.Lookup("k.vcf")

	if _, body := get(t, c, srv.URL+"/ui/contacts/addressbook/k.vcf"); !strings.Contains(body, `name="from" value="`+ka+`"`) {
		t.Fatalf("no restore button for the earlier version:\n%s", body)
	}

	u = post(t, c, srv, "/ui/contacts/addressbook/k.vcf/restore", url.Values{"from": {ka}, "if_match": {cur.ETag}})
	if !strings.Contains(u.RawQuery, "version=1") {
		t.Fatalf("restore version: %s", u)
	}

	if _, etag, _ := book.Read("k.vcf"); etag != ka {
		t.Fatalf("k.vcf is %s, want the old %s", etag, ka)
	}

	// Fix every number at once: k.vcf (Iranian) and m.vcf (Spanish).
	if _, body := get(t, c, srv.URL+"/ui/lint"); !strings.Contains(body, "Add country codes everywhere (2 on 2 cards)") {
		t.Fatalf("lint page:\n%s", body)
	}

	u = post(t, c, srv, "/ui/lint/phones", nil)
	if q := u.Query(); q.Get("phones") != "2" || q.Get("cards") != "2" || q.Get("error") != "" {
		t.Fatalf("fix all: %s", u)
	}

	if data, _, _ := book.Read("m.vcf"); !strings.Contains(string(data), "TEL:+34900400004\r\n") {
		t.Fatalf("m.vcf:\n%s", data)
	}

	// k.vcf and l.vcf are a group again; mark them as different contacts.
	u = post(t, c, srv, "/ui/duplicates/notsame", url.Values{"book": {"addressbook"}, "id": {"k.vcf", "l.vcf"}})
	if u.Query().Get("notsame") != "1" {
		t.Fatalf("not the same: %s", u)
	}

	if _, body := get(t, c, srv.URL+"/ui/duplicates"); strings.Contains(body, "Kubit Support") || !strings.Contains(body, "1 group marked as different contacts.") {
		t.Fatalf("duplicates page after marking:\n%s", body)
	}

	post(t, c, srv, "/ui/duplicates/showall", nil)

	if _, body := get(t, c, srv.URL+"/ui/duplicates"); !strings.Contains(body, "Kubit Support") {
		t.Fatalf("duplicates page after show all:\n%s", body)
	}

	// Without the Origin check passing, nothing is written.
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/ui/lint/phones", nil)

	resp, err = c.Do(req)
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-site post: %d", resp.StatusCode)
	}
}

func TestGroups(t *testing.T) {
	t.Parallel()

	srv, c, book := setup(t)

	// Bob's UID carries the urn:uuid: prefix (iOS writes it so); the group
	// names him without it.
	const (
		bob   = "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:urn:uuid:bob\r\nFN:Bob Builder\r\nN:Builder;Bob;;;\r\nCATEGORIES:Neighbours\r\nEND:VCARD\r\n"
		group = "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:g1\r\nFN:Home Services\r\nN:Home Services;;;;\r\nX-ADDRESSBOOKSERVER-KIND:group\r\n" +
			"X-ADDRESSBOOKSERVER-MEMBER:urn:uuid:bob\r\nX-ADDRESSBOOKSERVER-MEMBER:urn:uuid:gone\r\nEND:VCARD\r\n"
	)

	for name, data := range map[string]string{"bob.vcf": bob, "g1.vcf": group} {
		if _, _, err := book.Put(name, []byte(data), store.Condition{}, "DAVx5/4.5.10-ose (at.bitfire.davdroid)"); err != nil {
			t.Fatal(err)
		}
	}

	resp, err := c.PostForm(srv.URL+"/ui/login", url.Values{"username": {"parham"}, "password": {"s3cret"}, "next": {"/ui/"}}) //nolint:noctx // test
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	_, list := get(t, c, srv.URL+"/ui/contacts/addressbook/")
	if !strings.Contains(list, `href="?g=Home%20Services"`) || !strings.Contains(list, "Neighbours") || strings.Contains(list, `href="g1.vcf"`) {
		t.Fatalf("list must chip the groups and not list the group card:\n%s", list)
	}

	_, only := get(t, c, srv.URL+"/ui/contacts/addressbook/?g=Home+Services")
	if !strings.Contains(only, "Bob Builder") || strings.Contains(only, "Alice Example") {
		t.Fatalf("group filter:\n%s", only)
	}

	_, page := get(t, c, srv.URL+"/ui/contacts/addressbook/g1.vcf")
	if !strings.Contains(page, "Members") || !strings.Contains(page, `href="bob.vcf"`) || !strings.Contains(page, "1 member(s) no longer have a card") {
		t.Fatalf("group page:\n%s", page)
	}

	_, bobPage := get(t, c, srv.URL+"/ui/contacts/addressbook/bob.vcf")
	if !strings.Contains(bobPage, `href="g1.vcf"`) || !strings.Contains(bobPage, "Neighbours") {
		t.Fatalf("contact page groups:\n%s", bobPage)
	}
}

// Parallel wrong passwords from one address must not all pass the lock
// check before the first one fails: at most five are checked, the rest
// are locked out, and then the right password is locked out too.
func TestLoginLockoutHoldsUnderParallelRequests(t *testing.T) {
	t.Parallel()

	hash, err := auth.Hash("s3cret")
	if err != nil {
		t.Fatal(err)
	}

	sessions, err := web.NewSessions(web.SessionOptions{
		Users: map[string]string{"parham": hash}, SecretFile: filepath.Join(t.TempDir(), "ui.key"), TTL: 0, Secure: false, CookiePath: "/ui",
	})
	if err != nil {
		t.Fatal(err)
	}

	const attempts = 20

	errs := make(chan error, attempts)

	var wg sync.WaitGroup

	for range attempts {
		wg.Go(func() {
			r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/ui/login", nil)
			r.RemoteAddr = "192.0.2.7:4242"

			_, err := sessions.Login(r, "parham", "wrong")
			errs <- err
		})
	}

	wg.Wait()
	close(errs)

	checked := 0

	for err := range errs {
		switch {
		case errors.Is(err, web.ErrBadCredentials):
			checked++
		case errors.Is(err, web.ErrLocked):
		default:
			t.Fatalf("unexpected result: %v", err)
		}
	}

	if checked > 5 {
		t.Fatalf("%d parallel attempts were checked; the limit is 5", checked)
	}

	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/ui/login", nil)
	r.RemoteAddr = "192.0.2.7:4242"

	if _, err := sessions.Login(r, "parham", "s3cret"); !errors.Is(err, web.ErrLocked) {
		t.Fatalf("right password after the lockout: %v", err)
	}
}

func TestStale(t *testing.T) {
	t.Parallel()

	srv, c, book := setup(t)

	for name, data := range map[string]string{
		"b.vcf": "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:b\r\nFN:Bita Bare\r\nN:;Bita Bare;;;\r\nEND:VCARD\r\n",
		"c.vcf": "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:c\r\nFN:Cyrus Noted\r\nN:;Cyrus Noted;;;\r\nNOTE:met in Lisbon\r\nEND:VCARD\r\n",
	} {
		if _, _, err := book.Put(name, []byte(data), store.Condition{}, "test"); err != nil {
			t.Fatal(err)
		}
	}

	resp, err := c.PostForm(srv.URL+"/ui/login", url.Values{"username": {"parham"}, "password": {"s3cret"}, "next": {"/ui/"}}) //nolint:noctx // test
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	status, body := get(t, c, srv.URL+"/ui/stale?years=3")
	if status != http.StatusOK || !strings.Contains(body, "Unchanged for 3 years") {
		t.Fatalf("stale page: %d\n%s", status, body)
	}

	only, rest, _ := strings.Cut(body, "No phone or email")
	if !strings.Contains(only, "/ui/contacts/addressbook/b.vcf") || strings.Contains(only, "Cyrus") ||
		!strings.Contains(rest, "/ui/contacts/addressbook/c.vcf") || strings.Contains(body, "Alice Example") {
		t.Fatalf("stale page lists the wrong cards:\n%s", body)
	}
}

func TestAbout(t *testing.T) {
	t.Parallel()

	srv, c, _ := setup(t)

	resp, err := c.PostForm(srv.URL+"/ui/login", url.Values{"username": {"parham"}, "password": {"s3cret"}, "next": {"/ui/"}}) //nolint:noctx // test
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	status, body := get(t, c, srv.URL+"/ui/about")
	if status != http.StatusOK {
		t.Fatalf("about page: %d\n%s", status, body)
	}

	for _, want := range []string{"<h1>About</h1>", "Version", runtime.Version(), "DAV address", "Address book", "addressbook", "Heap in use", `href="/ui/about"`} {
		if !strings.Contains(body, want) {
			t.Errorf("about page has no %q", want)
		}
	}
}

// postPage sends a form from the UI's own origin and returns the status
// and the page it ended on.
func postPage(t *testing.T, c *http.Client, srv *httptest.Server, path string, form url.Values, origin bool) (int, string, *url.URL) {
	t.Helper()

	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	if origin {
		req.Header.Set("Origin", srv.URL)
	}

	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = resp.Body.Close() }()

	b, _ := io.ReadAll(resp.Body)

	return resp.StatusCode, string(b), resp.Request.URL
}

func TestContactForm(t *testing.T) {
	t.Parallel()

	srv, c, book := setupRegion(t, "IR")

	resp, err := c.PostForm(srv.URL+"/ui/login", url.Values{"username": {"parham"}, "password": {"s3cret"}, "next": {"/ui/"}}) //nolint:noctx // test
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	formCreate(t, c, srv, book)
	formEdit(t, c, srv, book)
	formDelete(t, c, srv, book)
}

// formCreate creates a contact with the form.
func formCreate(t *testing.T, c *http.Client, srv *httptest.Server, book *store.Collection) {
	t.Helper()

	if _, body := get(t, c, srv.URL+"/ui/contacts/addressbook/"); !strings.Contains(body, `href="new"`) {
		t.Fatalf("no New contact button:\n%s", body)
	}

	if st, body := get(t, c, srv.URL+"/ui/contacts/addressbook/new"); st != http.StatusOK || !strings.Contains(body, `name="given"`) || strings.Contains(body, `name="if_match"`) {
		t.Fatalf("new form: %d\n%s", st, body)
	}

	created := url.Values{
		"given": {"Sara"}, "family": {"Ahmadi"}, "organization": {"Snapp"}, "title": {"Engineer"},
		"tel": {"0912 345 6789", "+34 600 111 222", ""}, "tel_type": {"cell", "Persian", ""},
		"email": {"sara@example.com", ""}, "email_type": {"work", ""}, "url": {""}, "url_type": {""},
		"birthday": {"--03-16"}, "note": {"first line\r\nsecond line"},
	}

	// A cross-site post writes nothing.
	if st, _, _ := postPage(t, c, srv, "/ui/contacts/addressbook/new", created, false); st != http.StatusForbidden {
		t.Fatalf("cross-site create: %d", st)
	}

	// The add button gives the form back with one more phone row.
	if st, body, _ := postPage(t, c, srv, "/ui/contacts/addressbook/new", url.Values{"tel": {"0912"}, "tel_type": {""}, "add": {"tel"}}, true); st != http.StatusOK || strings.Count(body, `name="tel"`) != 3 || !strings.Contains(body, `value="0912"`) {
		t.Fatalf("add a row: %d, %d rows\n%s", st, strings.Count(body, `name="tel"`), body)
	}

	if st, body, _ := postPage(t, c, srv, "/ui/contacts/addressbook/new", url.Values{"note": {"no name"}}, true); st != http.StatusUnprocessableEntity || !strings.Contains(body, "needs a name") || !strings.Contains(body, "no name") {
		t.Fatalf("nameless create: %d\n%s", st, body)
	}

	st, body, u := postPage(t, c, srv, "/ui/contacts/addressbook/new", created, true)
	if st != http.StatusOK || u.Query().Get("created") != "1" || !strings.Contains(body, "Contact created") {
		t.Fatalf("create: %d at %s", st, u)
	}

	name := strings.TrimPrefix(u.Path, "/ui/contacts/addressbook/")
	data, _, _ := book.Read(name)

	for _, want := range []string{
		"FN:Sara Ahmadi\r\n", "N:Ahmadi;Sara;;;\r\n", "ORG:Snapp\r\n", "TITLE:Engineer\r\n",
		"TEL;TYPE=CELL:+989123456789\r\n", "TEL:+34600111222\r\n", "X-ABLabel:Persian\r\n", "EMAIL;TYPE=WORK:sara@example.com\r\n",
		"BDAY;X-APPLE-OMIT-YEAR=1604:1604-03-16\r\n", `NOTE:first line\nsecond line`, "UID:" + strings.TrimSuffix(name, ".vcf") + "\r\n",
	} {
		if !strings.Contains(string(data), want) {
			t.Errorf("created card lacks %q:\n%s", want, data)
		}
	}

	if revs, _ := book.History(name, 1); revs[0].Requester != "farvardin web UI (parham)" {
		t.Fatalf("requester %q", revs[0].Requester)
	}
}

// formEdit edits Alice with the form.
func formEdit(t *testing.T, c *http.Client, srv *httptest.Server, book *store.Collection) {
	t.Helper()

	// Edit Alice: the form shows the card, and a save writes only what changed.
	snap, _ := book.Snapshot()
	alice, _ := snap.Lookup("a.vcf")
	bday := time.Now().AddDate(0, 0, 10).Format("--01-02")

	if _, page := get(t, c, srv.URL+"/ui/contacts/addressbook/a.vcf"); !strings.Contains(page, `href="a.vcf/edit"`) || !strings.Contains(page, `href="a.vcf/delete"`) {
		t.Fatalf("contact page lacks Edit and Delete:\n%s", page)
	}

	_, form := get(t, c, srv.URL+"/ui/contacts/addressbook/a.vcf/edit")
	for _, want := range []string{`name="if_match" value="` + alice.ETag + `"`, `name="given" value="Alice"`, `value="&#43;15555550100"`, `value="` + bday + `"`} {
		if !strings.Contains(form, want) {
			t.Fatalf("edit form lacks %q:\n%s", want, form)
		}
	}

	edit := url.Values{
		"if_match": {alice.ETag}, "full_name": {"Alice Example"}, "given": {"Alice"}, "family": {"Example"}, "nickname": {"Ally"},
		"tel": {"+15555550100", ""}, "tel_type": {"cell", ""}, "birthday": {bday},
	}

	before, _, _ := book.Read("a.vcf")

	if st, _, u := postPage(t, c, srv, "/ui/contacts/addressbook/a.vcf/edit", edit, true); st != http.StatusOK || u.Query().Get("saved") != "1" {
		t.Fatalf("edit: %d at %s", st, u)
	}

	after, _, _ := book.Read("a.vcf")
	if !strings.Contains(string(after), "NICKNAME:Ally\r\n") || !strings.Contains(string(after), "TEL;TYPE=cell:+15555550100\r\n") || !strings.Contains(string(after), "PHOTO;ENCODING=b;TYPE=JPEG:") {
		t.Fatalf("edited card:\n%s", after)
	}

	if strings.Count(string(after), "\r\n") != strings.Count(string(before), "\r\n")+2 {
		t.Fatalf("an edit of the nickname must add NICKNAME and REV only:\n%s", after)
	}

	// The form's ETag is now stale: the save is refused and the input kept.
	edit.Set("nickname", "Allie")

	if st, body, _ := postPage(t, c, srv, "/ui/contacts/addressbook/a.vcf/edit", edit, true); st != http.StatusConflict || !strings.Contains(body, "changed on another device") || !strings.Contains(body, `value="Allie"`) {
		t.Fatalf("stale edit: %d\n%s", st, body)
	}

	// The remove button gives the form back without that row.
	edit.Set("remove", "tel:0")

	if _, body, _ := postPage(t, c, srv, "/ui/contacts/addressbook/a.vcf/edit", edit, true); strings.Contains(body, "15555550100") {
		t.Fatalf("removed row still shown:\n%s", body)
	}
}

// formDelete deletes Alice after the confirm page.
func formDelete(t *testing.T, c *http.Client, srv *httptest.Server, book *store.Collection) {
	t.Helper()

	// Delete asks on a page first, then deletes with the ETag it showed.
	snap, _ := book.Snapshot()
	alice, _ := snap.Lookup("a.vcf")

	if _, page := get(t, c, srv.URL+"/ui/contacts/addressbook/a.vcf/delete"); !strings.Contains(page, "Delete Alice Example?") || !strings.Contains(page, `value="`+alice.ETag+`"`) {
		t.Fatalf("delete page:\n%s", page)
	}

	if st, _, _ := postPage(t, c, srv, "/ui/contacts/addressbook/a.vcf/delete", url.Values{"if_match": {alice.ETag}}, false); st != http.StatusForbidden {
		t.Fatalf("cross-site delete: %d", st)
	}

	if _, _, u := postPage(t, c, srv, "/ui/contacts/addressbook/a.vcf/delete", url.Values{"if_match": {"stale"}}, true); u.Query().Get("error") == "" {
		t.Fatalf("stale delete went through: %s", u)
	}

	_, body, u := postPage(t, c, srv, "/ui/contacts/addressbook/a.vcf/delete", url.Values{"if_match": {alice.ETag}}, true)
	if u.Path != "/ui/contacts/addressbook/" || !strings.Contains(body, "Deleted Alice Example") {
		t.Fatalf("delete: %s\n%s", u, body)
	}

	if _, _, err := book.Read("a.vcf"); err == nil {
		t.Fatal("a.vcf is still there")
	}

	if _, body := get(t, c, srv.URL+"/ui/deleted"); !strings.Contains(body, "Alice Example") {
		t.Fatalf("deleted page:\n%s", body)
	}
}
