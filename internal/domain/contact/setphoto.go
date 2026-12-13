package contact

import (
	"bytes"
	"encoding/base64"
	"errors"
	"image"
	"slices"

	"github.com/1995parham-me/farvardin/internal/domain/vcf"
)

// ErrNotImage refuses photo data that is not an image farvardin can read.
var ErrNotImage = errors.New("not a JPEG, PNG, GIF or WebP image")

// SetPhoto returns c with its photo replaced by the image data, set on
// purpose (by the owner, not by a phone's sync). Apple's X-IMAGEHASH,
// X-IMAGETYPE and crop rectangle of the old photo go with it. JPEG and PNG
// are kept as they are; GIF and WebP, which phones do not all show, are
// written as JPEG. The policy then scales a photo larger than MaxSize.
// Guard and Stabilize do not apply: they protect a stored photo from a
// phone's thumbnail or re-encode, and this photo is meant to replace it.
func SetPhoto(c Card, data []byte, policy PhotoPolicy) (Card, PhotoAction, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return Card{}, PhotoUnchanged, errors.Join(ErrNotImage, err)
	}

	if cfg.Width <= 0 || cfg.Height <= 0 {
		return Card{}, PhotoUnchanged, ErrNotImage
	}

	if int64(cfg.Width)*int64(cfg.Height) > MaxPixels {
		return Card{}, PhotoUnchanged, ErrTooLarge
	}

	typ := "JPEG"

	switch format {
	case "jpeg", "png":
		// A header can be valid while the rest is not; decode it all.
		if _, err := decodeImage(data); err != nil {
			return Card{}, PhotoUnchanged, errors.Join(ErrNotImage, err)
		}

		if format == "png" {
			typ = "PNG"
		}
	default:
		data, err = scale(Photo{Data: data, MediaType: "", Width: cfg.Width, Height: cfg.Height}, max(cfg.Width, cfg.Height), policy.Quality)
		if err != nil {
			return Card{}, PhotoUnchanged, errors.Join(ErrNotImage, err)
		}
	}

	photo := line("PHOTO", base64.StdEncoding.EncodeToString(data))
	photo.SetParam("ENCODING", "b")
	photo.SetParam("TYPE", typ)

	// WithPhotoOf writes the line the way c's VERSION wants it.
	out := WithPhotoOf(c, Card{Lines: []vcf.Line{photo}, slim: nil})
	out, action := ApplyPhotoPolicy(out, nil, policy)

	return out, action, nil
}

// RemovePhoto returns c without its photo (PHOTO, X-IMAGEHASH and
// X-IMAGETYPE). Every other line keeps its bytes.
func RemovePhoto(c Card) Card {
	return WithPhotoOf(c, Card{Lines: nil, slim: nil})
}

// KeepStoredPhoto returns incoming with the photo of stored when incoming
// has no photo that decodes as an image and stored has one, and whether
// it did. A card written whole (by an assistant that read the card
// without its photo bytes) must not drop the photo by leaving it out.
func KeepStoredPhoto(incoming, stored Card) (Card, bool) {
	if p, err := stored.Photo(); err != nil || len(p.Data) == 0 {
		return incoming, false
	}

	if p, err := incoming.Photo(); err == nil && p.Width > 0 {
		return incoming, false
	}

	return WithPhotoOf(incoming, stored), true
}

// WithoutMedia returns c without its inline media: PHOTO, LOGO and SOUND,
// with Apple's photo hash and type. KEY stays. It works on a slim card,
// whose media values were dropped, so the result can be encoded.
func WithoutMedia(c Card) Card {
	out := Card{Lines: make([]vcf.Line, 0, len(c.Lines)), slim: nil}

	for _, l := range c.Lines {
		if photoLines[l.Name] || (l.Name != "KEY" && slices.Contains(binaryProps, l.Name)) {
			continue
		}

		out.Lines = append(out.Lines, l)
	}

	return out
}

// HasKey reports whether the card has a KEY line, whose value a slim card
// does not keep.
func (c Card) HasKey() bool {
	_, ok := c.Get("KEY")

	return ok
}
