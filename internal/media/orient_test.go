package media

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"testing"
)

// A photograph held upright is stored by the phone on its side, with an EXIF
// tag saying which way to turn it. Save re-encodes and so drops that tag; it
// has to turn the pixels first, or the portrait the owner uploaded is shown on
// the public site lying on its side (SWEEP-3).
//
// The stored picture has four coloured quarters, so each orientation is
// checked by where each colour ends up rather than by trusting the same
// arithmetic the code uses.
func TestAPhotographIsStoredTheRightWayUp(t *testing.T) {
	var (
		red    = color.RGBA{220, 30, 30, 255}
		green  = color.RGBA{30, 200, 30, 255}
		blue   = color.RGBA{30, 30, 220, 255}
		yellow = color.RGBA{230, 220, 30, 255}
	)
	// As stored: red top left, green top right, blue bottom left, yellow
	// bottom right. Wider than tall.
	const w, h = 64, 32

	cases := []struct {
		orientation    int
		order          binary.ByteOrder
		tl, tr, bl, br color.RGBA
	}{
		{1, binary.BigEndian, red, green, blue, yellow},
		{2, binary.LittleEndian, green, red, yellow, blue},
		{3, binary.BigEndian, yellow, blue, green, red},
		{4, binary.LittleEndian, blue, yellow, red, green},
		{5, binary.BigEndian, red, blue, green, yellow},
		{6, binary.LittleEndian, blue, red, yellow, green},
		{7, binary.BigEndian, yellow, green, blue, red},
		{8, binary.LittleEndian, green, yellow, red, blue},
	}
	for _, c := range cases {
		store := newStore(t)

		upload := withOrientation(t, quarters(t, w, h, red, green, blue, yellow), c.order, c.orientation)
		stored, err := store.Save(bytes.NewReader(upload))
		if err != nil {
			t.Fatalf("orientation %d: saving: %v", c.orientation, err)
		}
		got := decodeStored(t, store, stored)

		wantW, wantH := w, h
		if c.orientation >= 5 {
			wantW, wantH = h, w
		}
		if b := got.Bounds(); b.Dx() != wantW || b.Dy() != wantH {
			t.Errorf("orientation %d: stored at %dx%d, want %dx%d", c.orientation, b.Dx(), b.Dy(), wantW, wantH)
			continue
		}

		corners := []struct {
			name string
			x, y int
			want color.RGBA
		}{
			{"top left", wantW / 4, wantH / 4, c.tl},
			{"top right", wantW * 3 / 4, wantH / 4, c.tr},
			{"bottom left", wantW / 4, wantH * 3 / 4, c.bl},
			{"bottom right", wantW * 3 / 4, wantH * 3 / 4, c.br},
		}
		for _, corner := range corners {
			if !near(got.At(corner.x, corner.y), corner.want) {
				t.Errorf("orientation %d: the %s quarter is %v, want %v",
					c.orientation, corner.name, got.At(corner.x, corner.y), corner.want)
			}
		}
	}
}

// A tag that is not there, or that is nonsense, leaves the picture alone
// rather than refusing it or reading past the end of the file.
func TestAMissingOrBrokenOrientationIsIgnored(t *testing.T) {
	plain := quarters(t, 16, 8, color.RGBA{255, 0, 0, 255}, color.RGBA{0, 255, 0, 255},
		color.RGBA{0, 0, 255, 255}, color.RGBA{255, 255, 0, 255})
	if o := orientation(plain); o != 1 {
		t.Errorf("a JPEG with no EXIF reads as orientation %d, want 1", o)
	}

	tagged := withOrientation(t, plain, binary.BigEndian, 6)
	// Every truncation of a tagged file, which is what a hostile or
	// half-written upload looks like to the parser.
	for n := range len(tagged) {
		_ = orientation(tagged[:n])
	}
	if o := orientation(withOrientation(t, plain, binary.BigEndian, 42)); o != 1 {
		t.Errorf("an orientation of 42 reads as %d, want 1", o)
	}
	if o := orientation([]byte("not a jpeg at all")); o != 1 {
		t.Errorf("something that is not a JPEG reads as orientation %d, want 1", o)
	}
}

func quarters(t *testing.T, w, h int, tl, tr, bl, br color.RGBA) []byte {
	t.Helper()

	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			c := tl
			switch {
			case x >= w/2 && y < h/2:
				c = tr
			case x < w/2 && y >= h/2:
				c = bl
			case x >= w/2 && y >= h/2:
				c = br
			}
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatalf("building a test image: %v", err)
	}
	return buf.Bytes()
}

// withOrientation puts an APP1 EXIF segment carrying one Orientation tag
// straight after the JPEG's start-of-image marker, the way a camera writes it.
func withOrientation(t *testing.T, jpg []byte, order binary.ByteOrder, o int) []byte {
	t.Helper()

	var tiff bytes.Buffer
	if order == binary.LittleEndian {
		tiff.WriteString("II")
	} else {
		tiff.WriteString("MM")
	}
	put16 := func(v uint16) { b := make([]byte, 2); order.PutUint16(b, v); tiff.Write(b) }
	put32 := func(v uint32) { b := make([]byte, 4); order.PutUint32(b, v); tiff.Write(b) }
	put16(42)
	put32(8) // IFD0 straight after the header
	put16(2) // two entries, the orientation second
	// An unrelated tag first (ImageWidth, LONG), so the reader has to walk.
	put16(0x0100)
	put16(4)
	put32(1)
	put32(64)
	put16(0x0112)
	put16(3)
	put32(1)
	put16(uint16(o))
	put16(0)
	put32(0) // no next IFD

	payload := append([]byte("Exif\x00\x00"), tiff.Bytes()...)
	segment := []byte{0xFF, 0xE1, 0, 0}
	binary.BigEndian.PutUint16(segment[2:], uint16(len(payload)+2))
	segment = append(segment, payload...)

	out := append([]byte{}, jpg[:2]...)
	out = append(out, segment...)
	return append(out, jpg[2:]...)
}

// near allows for what JPEG does to a flat colour.
func near(got color.Color, want color.RGBA) bool {
	r, g, b, _ := got.RGBA()
	diff := func(a uint32, b uint8) int {
		d := int(a>>8) - int(b)
		if d < 0 {
			d = -d
		}
		return d
	}
	return diff(r, want.R) < 40 && diff(g, want.G) < 40 && diff(b, want.B) < 40
}
