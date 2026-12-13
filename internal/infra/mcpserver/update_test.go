package mcpserver

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/jpeg"
	"strings"
	"testing"

	"github.com/1995parham-me/farvardin/internal/domain/contact"
	"github.com/1995parham-me/farvardin/internal/infra/store"
)

func jpegBytes(t *testing.T, w, h int) []byte {
	t.Helper()

	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{R: uint8(x * 255 / w), G: uint8(y * 255 / h), B: 90, A: 255})
		}
	}

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatal(err)
	}

	return buf.Bytes()
}

func cardWithPhoto(t *testing.T, uid, name string, side int) string {
	t.Helper()

	photo := ""
	if side > 0 {
		photo = "PHOTO;ENCODING=b;TYPE=JPEG:" + base64.StdEncoding.EncodeToString(jpegBytes(t, side, side)) + "\r\n"
	}

	return "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:" + uid + "\r\nFN:" + name + "\r\nN:;" + name + ";;;\r\n" + photo + "END:VCARD\r\n"
}

func phonePolicy() contact.PhotoPolicy {
	return contact.PhotoPolicy{MaxSize: 720, Guard: true, Stabilize: true, ThumbnailSize: 128, Quality: 85}
}

// A whole vCard written over MCP is checked like a phone's: its UID cannot
// change, leaving the photo out does not delete it, and a thumbnail does
// not replace the stored photo.
func TestUpdateWholeCardPhoto(t *testing.T) {
	t.Parallel()

	b, s := backend(t)
	b.Photo = phonePolicy()
	cs := connect(t, b)

	book, _ := s.Collection(store.AddressBook, "addressbook")
	if _, _, err := book.Put("p.vcf", []byte(cardWithPhoto(t, "p", "Parvin", 400)), store.Condition{}, "test"); err != nil {
		t.Fatal(err)
	}

	if _, isErr, msg := call[UpdateContactOut](t, cs, "update_contact", map[string]any{"id": "p.vcf", "vcard": cardWithPhoto(t, "other", "Parvin", 0)}); !isErr || !strings.Contains(msg, "UID") {
		t.Fatalf("a UID change went through: %s", msg)
	}

	got, isErr, msg := call[UpdateContactOut](t, cs, "update_contact", map[string]any{"id": "p.vcf", "vcard": cardWithPhoto(t, "p", "Parvin Rad", 0)})
	if isErr || got.Name != "Parvin Rad" || got.Photo != "400x400" || !strings.Contains(got.PhotoNote, "stored photo was kept") {
		t.Fatalf("no photo: %s %+v", msg, got)
	}

	got, isErr, msg = call[UpdateContactOut](t, cs, "update_contact", map[string]any{"id": "p.vcf", "etag": got.ETag, "vcard": cardWithPhoto(t, "p", "Parvin", 100)})
	if isErr || got.Name != "Parvin" || got.Photo != "400x400" || !strings.Contains(got.PhotoNote, "thumbnail") {
		t.Fatalf("thumbnail: %s %+v", msg, got)
	}

	got, isErr, msg = call[UpdateContactOut](t, cs, "update_contact", map[string]any{"id": "p.vcf", "vcard": cardWithPhoto(t, "p", "Parvin", 1000)})
	if isErr || got.Photo != "720x720" || !strings.Contains(got.PhotoNote, "scaled") {
		t.Fatalf("large: %s %+v", msg, got)
	}
}
