package media

import (
	"encoding/binary"
	"image"
	"image/draw"
)

// Which way up a photograph goes (SWEEP-3).
//
// A phone does not turn the pixels when it is held upright. It writes them the
// way the sensor saw them and records, in the JPEG's EXIF block, which way the
// picture has to be turned to be seen the right way up. Every browser honours
// that tag on an <img> — and the re-encode in Save drops the EXIF block, so a
// portrait photograph that looked right in the phone's gallery and right in
// the console's file picker landed on the public site lying on its side.
//
// So the tag is read here and applied to the pixels before anything is
// encoded, which makes the stored files right whichever viewer opens them, and
// lets them stay free of metadata (a phone's EXIF also carries where the
// picture was taken).
//
// Only JPEG is read, because that is the format that carries the tag in
// practice: a phone's own photographs, and what Safari sends for one picked
// from the library. Anything this cannot parse is left as it is — a picture the
// wrong way up is the outcome this was already giving, and refusing an upload
// over a malformed tag would be worse.

// orientation is the EXIF Orientation of a JPEG, 1 (as stored) to 8, or 1 when
// there is none or it cannot be read.
func orientation(raw []byte) int {
	// SOI, then a run of marker segments up to the first scan.
	if len(raw) < 4 || raw[0] != 0xFF || raw[1] != 0xD8 {
		return 1
	}
	for at := 2; at+4 <= len(raw); {
		if raw[at] != 0xFF {
			return 1
		}
		marker := raw[at+1]
		switch {
		case marker == 0xFF: // fill byte before a marker
			at++
			continue
		case marker == 0xD8 || marker == 0x01 || (marker >= 0xD0 && marker <= 0xD7):
			at += 2 // standalone markers carry no length
			continue
		case marker == 0xDA || marker == 0xD9: // start of scan, end of image
			return 1
		}

		length := int(binary.BigEndian.Uint16(raw[at+2:]))
		if length < 2 || at+2+length > len(raw) {
			return 1
		}
		segment := raw[at+4 : at+2+length]
		if marker == 0xE1 && len(segment) > 6 && string(segment[:6]) == "Exif\x00\x00" {
			return exifOrientation(segment[6:])
		}
		at += 2 + length
	}
	return 1
}

// exifOrientation reads tag 0x0112 from the first IFD of a TIFF block.
func exifOrientation(tiff []byte) int {
	if len(tiff) < 8 {
		return 1
	}
	var order binary.ByteOrder
	switch string(tiff[:2]) {
	case "II":
		order = binary.LittleEndian
	case "MM":
		order = binary.BigEndian
	default:
		return 1
	}
	if order.Uint16(tiff[2:]) != 42 {
		return 1
	}

	ifd := int(order.Uint32(tiff[4:]))
	if ifd < 8 || ifd+2 > len(tiff) {
		return 1
	}
	count := int(order.Uint16(tiff[ifd:]))
	for i := range count {
		entry := ifd + 2 + 12*i
		if entry+12 > len(tiff) {
			return 1
		}
		if order.Uint16(tiff[entry:]) != 0x0112 {
			continue
		}
		// SHORT, one of them, held in the first two bytes of the value.
		if order.Uint16(tiff[entry+2:]) != 3 {
			return 1
		}
		if o := int(order.Uint16(tiff[entry+8:])); o >= 1 && o <= 8 {
			return o
		}
		return 1
	}
	return 1
}

// upright applies an EXIF orientation to the pixels, so the result is the
// picture as it is meant to be seen. 1, or anything unknown, returns it as it
// is.
func upright(img image.Image, o int) image.Image {
	if o <= 1 || o > 8 {
		return img
	}

	b := img.Bounds()
	src := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(src, src.Bounds(), img, b.Min, draw.Src)
	w, h := b.Dx(), b.Dy()

	// Five to eight swap the sides.
	dw, dh := w, h
	if o >= 5 {
		dw, dh = h, w
	}
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))

	for y := range dh {
		for x := range dw {
			// Where in the stored picture the pixel shown at (x, y) comes from.
			var sx, sy int
			switch o {
			case 2: // mirrored left to right
				sx, sy = w-1-x, y
			case 3: // upside down
				sx, sy = w-1-x, h-1-y
			case 4: // mirrored top to bottom
				sx, sy = x, h-1-y
			case 5: // mirrored across the leading diagonal
				sx, sy = y, x
			case 6: // to be turned a quarter clockwise
				sx, sy = y, h-1-x
			case 7: // mirrored across the other diagonal
				sx, sy = w-1-y, h-1-x
			case 8: // to be turned a quarter anticlockwise
				sx, sy = w-1-y, x
			}
			s := src.PixOffset(sx, sy)
			d := dst.PixOffset(x, y)
			copy(dst.Pix[d:d+4], src.Pix[s:s+4])
		}
	}
	return dst
}
