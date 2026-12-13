package mcpserver

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/1995parham-me/farvardin/internal/infra/store"
)

func TestSetContactPhoto(t *testing.T) {
	t.Parallel()

	img := jpegBytes(t, 900, 600)

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/face.jpg":
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(img)
		case "/page":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<html></html>"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	b, s := backend(t)
	b.Photo = phonePolicy()
	b.PhotoClient = srv.Client()
	cs := connect(t, b)

	book, _ := s.Collection(store.AddressBook, "addressbook")
	if _, _, err := book.Put("p.vcf", []byte(cardWithPhoto(t, "p", "Parvin", 400)), store.Condition{}, "test"); err != nil {
		t.Fatal(err)
	}

	if _, isErr, _ := call[SetPhotoOut](t, cs, "set_contact_photo", map[string]any{"id": "p.vcf"}); !isErr {
		t.Fatal("no source went through")
	}

	if _, isErr, _ := call[SetPhotoOut](t, cs, "set_contact_photo", map[string]any{"id": "p.vcf", "data": "aGVsbG8=", "remove": true}); !isErr {
		t.Fatal("two sources went through")
	}

	if _, isErr, _ := call[SetPhotoOut](t, cs, "set_contact_photo", map[string]any{"id": "p.vcf", "etag": "0000", "remove": true}); !isErr {
		t.Fatal("a stale etag went through")
	}

	if _, isErr, msg := call[SetPhotoOut](t, cs, "set_contact_photo", map[string]any{"id": "p.vcf", "data": "aGVsbG8="}); !isErr || !strings.Contains(msg, "not a JPEG") {
		t.Fatalf("not an image: %s", msg)
	}

	// A small photo set on purpose replaces the stored one.
	small := base64.StdEncoding.EncodeToString(jpegBytes(t, 60, 60))

	got, isErr, msg := call[SetPhotoOut](t, cs, "set_contact_photo", map[string]any{"id": "p.vcf", "data": "data:image/jpeg;base64," + small})
	if isErr || got.Photo != "60x60" {
		t.Fatalf("data: %s %+v", msg, got)
	}

	got, isErr, msg = call[SetPhotoOut](t, cs, "set_contact_photo", map[string]any{"id": "p.vcf", "etag": got.ETag, "url": srv.URL + "/face.jpg"})
	if isErr || got.Photo != "720x480" || !strings.Contains(got.PhotoNote, "scaled") {
		t.Fatalf("url: %s %+v", msg, got)
	}

	for _, u := range []string{srv.URL + "/page", srv.URL + "/missing", strings.Replace(srv.URL, "https:", "http:", 1) + "/face.jpg"} {
		if _, isErr, _ := call[SetPhotoOut](t, cs, "set_contact_photo", map[string]any{"id": "p.vcf", "url": u}); !isErr {
			t.Fatalf("%s went through", u)
		}
	}

	got, isErr, msg = call[SetPhotoOut](t, cs, "set_contact_photo", map[string]any{"id": "p.vcf", "remove": true})
	if isErr || got.Photo != "" {
		t.Fatalf("remove: %s %+v", msg, got)
	}

	hist, _, _ := call[HistoryOut](t, cs, "contact_history", map[string]any{"id": "p.vcf"})
	if len(hist.Revisions) != 4 {
		t.Fatalf("every change is a commit: %+v", hist)
	}
}

// The default client never reaches the server's own network.
func TestPhotoFetchIsPublicOnly(t *testing.T) {
	t.Parallel()

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
	}))
	t.Cleanup(srv.Close)

	if _, err := fetchPhoto(t.Context(), publicClient(), srv.URL+"/x.jpg"); err == nil || !strings.Contains(err.Error(), "not public") {
		t.Fatalf("loopback fetch: %v", err)
	}

	if tr, ok := publicClient().Transport.(*http.Transport); !ok || !tr.DisableKeepAlives {
		t.Fatal("a client made for one fetch keeps its connection open")
	}

	if _, err := fetchPhoto(t.Context(), publicClient(), "https://user:pw@example.com/x.jpg"); err == nil {
		t.Fatal("a URL with credentials went through")
	}

	for addr, want := range map[string]bool{
		"8.8.8.8": true, "2a00:1450:4001::1": true,
		"127.0.0.1": false, "10.1.2.3": false, "192.168.1.1": false, "172.16.0.1": false, "169.254.169.254": false,
		"100.100.1.1": false, "0.0.0.0": false, "::1": false, "fe80::1": false, "fd00::1": false, "::ffff:127.0.0.1": false,
		"64:ff9b::a00:1": false, "224.0.0.1": false, "0.1.2.3": false, "::7f00:1": false, "::a00:1": false,
	} {
		if got := publicAddr(netip.MustParseAddr(addr)); got != want {
			t.Errorf("publicAddr(%s) = %v", addr, got)
		}
	}
}

func TestRestoreLowResPhotos(t *testing.T) {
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

	// a lost a full photo to a thumbnail; b's earlier photo is not 4x
	// larger; c never had a larger one; d is not low resolution.
	put("a.vcf", cardWithPhoto(t, "a", "Arash", 400))
	put("a.vcf", cardWithPhoto(t, "a", "Arash", 300))
	put("a.vcf", cardWithPhoto(t, "a", "Arash", 64))
	put("b.vcf", cardWithPhoto(t, "b", "Babak", 100))
	put("b.vcf", cardWithPhoto(t, "b", "Babak", 64))
	put("c.vcf", cardWithPhoto(t, "c", "Cyrus", 96))
	put("d.vcf", cardWithPhoto(t, "d", "Dara", 300))

	dry, isErr, msg := call[RestoreLowResOut](t, cs, "restore_low_res_photos", map[string]any{})
	if isErr || dry.Applied || dry.LowRes != 3 || dry.Restorable != 1 || dry.Restored != 0 {
		t.Fatalf("dry run: %s %+v", msg, dry)
	}

	actions := map[string]LowResCard{}
	for _, c := range dry.Cards {
		actions[c.ID] = c
	}

	if a := actions["a.vcf"]; a.Action != "would restore" || a.Best != "400x400" || a.Current != "64x64" {
		t.Fatalf("a: %+v", a)
	}

	if b := actions["b.vcf"]; b.Action != "kept" || b.Best != "100x100" {
		t.Fatalf("b: %+v", b)
	}

	if c := actions["c.vcf"]; c.Action != "kept" || c.Best != "" {
		t.Fatalf("c: %+v", c)
	}

	if got, _, _ := call[ContactDetail](t, cs, "get_contact", map[string]any{"id": "a.vcf"}); got.Photo != "64x64" {
		t.Fatalf("the dry run wrote: %+v", got)
	}

	done, isErr, msg := call[RestoreLowResOut](t, cs, "restore_low_res_photos", map[string]any{"apply": true})
	if isErr || !done.Applied || done.Restored != 1 {
		t.Fatalf("apply: %s %+v", msg, done)
	}

	if got, _, _ := call[ContactDetail](t, cs, "get_contact", map[string]any{"id": "a.vcf"}); got.Photo != "400x400" {
		t.Fatalf("not restored: %+v", got)
	}

	again, _, _ := call[RestoreLowResOut](t, cs, "restore_low_res_photos", map[string]any{})
	if again.LowRes != 2 || again.Restorable != 0 {
		t.Fatalf("after: %+v", again)
	}
}
