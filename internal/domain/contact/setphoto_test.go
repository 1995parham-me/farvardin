package contact_test

import (
	"bytes"
	"encoding/base64"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"strings"
	"testing"

	"github.com/1995parham-me/farvardin/internal/domain/contact"
)

func encoded(t *testing.T, w, h int, enc func(*bytes.Buffer, image.Image) error) []byte {
	t.Helper()

	img := image.NewPaletted(image.Rect(0, 0, w, h), []color.Color{color.Black, color.White})
	for y := range h {
		for x := range w {
			img.SetColorIndex(x, y, uint8((x/8+y/8)%2))
		}
	}

	var buf bytes.Buffer
	if err := enc(&buf, img); err != nil {
		t.Fatal(err)
	}

	return buf.Bytes()
}

func pngOf(t *testing.T, w, h int) []byte {
	t.Helper()

	return encoded(t, w, h, func(b *bytes.Buffer, img image.Image) error { return png.Encode(b, img) })
}

func TestSetPhoto(t *testing.T) {
	t.Parallel()

	policy := contact.PhotoPolicy{MaxSize: 720, Guard: true, Stabilize: true, ThumbnailSize: 128, Quality: 85}
	big := mustParse(t, withPhoto(jpegOf(t, 400, 400, 10, 90)))

	// A small photo set on purpose replaces a large one: the guard is for
	// phones' thumbnails.
	out, action, err := contact.SetPhoto(big, pngOf(t, 64, 64), policy)
	if err != nil || action != contact.PhotoUnchanged {
		t.Fatalf("set: %v %q", err, action)
	}

	p, err := out.Photo()
	if err != nil || p.Width != 64 || p.MediaType != "image/png" {
		t.Fatalf("photo: %v %+v", err, p)
	}

	// Too large: scaled by the policy.
	out, action, err = contact.SetPhoto(big, pngOf(t, 1440, 960), policy)
	if p, _ := out.Photo(); err != nil || action != contact.PhotoScaled || p.Width != 720 || p.Height != 480 {
		t.Fatalf("scaled: %v %q %dx%d", err, action, p.Width, p.Height)
	}

	// GIF is written as JPEG.
	g := encoded(t, 50, 40, func(b *bytes.Buffer, img image.Image) error { return gif.Encode(b, img, nil) })
	if out, _, err = contact.SetPhoto(big, g, policy); err != nil {
		t.Fatal(err)
	}

	if p, _ := out.Photo(); p.MediaType != "image/jpeg" || p.Width != 50 {
		t.Fatalf("gif: %+v", p)
	}

	// A 4.0 card gets a data: URI.
	v4 := mustParse(t, "BEGIN:VCARD\r\nVERSION:4.0\r\nUID:x\r\nFN:X\r\nEND:VCARD\r\n")
	if out, _, err = contact.SetPhoto(v4, pngOf(t, 20, 20), policy); err != nil || !strings.Contains(string(out.Encode()), "PHOTO:data:image/png;base64,") {
		t.Fatalf("4.0: %v\n%s", err, out.Encode())
	}

	if _, _, err := contact.SetPhoto(big, []byte("<html>"), policy); !errors.Is(err, contact.ErrNotImage) {
		t.Fatalf("not an image: %v", err)
	}

	// A truncated PNG has a valid header but does not decode.
	whole := pngOf(t, 64, 64)
	if _, _, err := contact.SetPhoto(big, whole[:len(whole)/2], policy); !errors.Is(err, contact.ErrNotImage) {
		t.Fatalf("truncated: %v", err)
	}
}

func TestRemoveAndKeepPhoto(t *testing.T) {
	t.Parallel()

	stored := mustParse(t, "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:p\r\nFN:P\r\nPHOTO;ENCODING=b;TYPE=JPEG:"+jpegOf(t, 300, 300, 10, 90)+"\r\nX-IMAGEHASH:abc\r\nLOGO;ENCODING=b;TYPE=PNG:"+base64.StdEncoding.EncodeToString(pngOf(t, 8, 8))+"\r\nKEY:https://example.com/key.asc\r\nEND:VCARD\r\n")

	removed := contact.RemovePhoto(stored)
	if _, ok := removed.PhotoInfo(); ok || strings.Contains(string(removed.Encode()), "X-IMAGEHASH") {
		t.Fatalf("remove:\n%s", removed.Encode())
	}

	// A card without a photo keeps the stored one; so does a card whose
	// photo does not decode.
	for _, in := range []string{
		"BEGIN:VCARD\r\nVERSION:3.0\r\nUID:p\r\nFN:Q\r\nEND:VCARD\r\n",
		"BEGIN:VCARD\r\nVERSION:3.0\r\nUID:p\r\nFN:Q\r\nPHOTO;ENCODING=b;TYPE=JPEG:\r\nEND:VCARD\r\n",
	} {
		kept, ok := contact.KeepStoredPhoto(mustParse(t, in), stored)
		if p, err := kept.Photo(); !ok || err != nil || p.Width != 300 || kept.FN() != "Q" {
			t.Fatalf("keep %q: %v %v", in, ok, err)
		}
	}

	// A new photo that decodes stays.
	in := mustParse(t, withPhoto(jpegOf(t, 50, 50, 10, 90)))
	if _, ok := contact.KeepStoredPhoto(in, stored); ok {
		t.Fatal("a decodable photo was replaced")
	}

	// Nothing to keep.
	if _, ok := contact.KeepStoredPhoto(in, removed); ok {
		t.Fatal("kept a photo the stored card does not have")
	}

	bare := string(contact.WithoutMedia(stored.Slim()).Encode())
	if strings.Contains(bare, "PHOTO") || strings.Contains(bare, "LOGO") || strings.Contains(bare, "X-IMAGEHASH") || !strings.Contains(bare, "KEY:") {
		t.Fatalf("without media:\n%s", bare)
	}
}
