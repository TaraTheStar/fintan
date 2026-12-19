// SPDX-License-Identifier: AGPL-3.0-or-later

package picture

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/draw"
	"image/gif"
	"image/jpeg"
	"image/png"
	"math"
	"runtime"

	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/webp"
)

// quality keeps small print in a screenshot readable after scaling.
const quality = 90

type format struct {
	config func(*bytes.Reader) (image.Config, error)
	decode func(*bytes.Reader) (image.Image, error)
	exif   func([]byte) []byte
}

// formatOf tells a file by how it begins, never by its name or by what its
// sender said it was.
func formatOf(b []byte) (format, error) {
	has := func(at int, s string) bool { return len(b) >= at+len(s) && string(b[at:at+len(s)]) == s }
	switch {
	case has(0, "\xff\xd8\xff"):
		return format{
			func(r *bytes.Reader) (image.Config, error) { return jpeg.DecodeConfig(r) },
			func(r *bytes.Reader) (image.Image, error) { return jpeg.Decode(r) }, jpegExif}, nil
	case has(0, "\x89PNG\r\n\x1a\n"):
		return format{
			func(r *bytes.Reader) (image.Config, error) { return png.DecodeConfig(r) },
			func(r *bytes.Reader) (image.Image, error) { return png.Decode(r) }, pngExif}, nil
	case has(0, "RIFF") && has(8, "WEBP"):
		return format{
			func(r *bytes.Reader) (image.Config, error) { return webp.DecodeConfig(r) },
			func(r *bytes.Reader) (image.Image, error) { return webp.Decode(r) }, webpExif}, nil
	case has(0, "GIF87a"), has(0, "GIF89a"):
		// Decode reads the first frame and stops.
		return format{
			func(r *bytes.Reader) (image.Config, error) { return gif.DecodeConfig(r) },
			func(r *bytes.Reader) (image.Image, error) { return gif.Decode(r) }, nil}, nil
	case has(4, "ftyp"):
		for _, brand := range []string{"heic", "heix", "heim", "heis", "hevc", "hevx", "mif1", "msf1"} {
			if has(8, brand) {
				return format{}, ErrHEIC
			}
		}
	}
	return format{}, ErrNotPicture
}

// check refuses a size by what it would cost, or come to.
func check(w, h int) error {
	switch {
	case w <= 0 || h <= 0:
		return ErrBroken
	case int64(w)*int64(h) > MaxPixels:
		return ErrTooMany
	case max(w, h) > maxAspect*min(w, h):
		return ErrShape
	}
	return nil
}

// convert makes the box's copy of a file. It is run in a process apart, and
// takes the file as the only thing that will hold it: what it has finished
// with it lets go of.
func convert(b []byte) (Picture, error) {
	f, err := formatOf(b)
	if err != nil {
		return Picture{}, err
	}
	cfg, err := f.config(bytes.NewReader(b))
	if err != nil {
		return Picture{}, ErrBroken
	}
	if err := check(cfg.Width, cfg.Height); err != nil {
		return Picture{}, err
	}
	if cfg.Width*cfg.Height > MaxProgressive && progressive(b) {
		return Picture{}, ErrPasses
	}
	src, err := f.decode(bytes.NewReader(b))
	if err != nil {
		return Picture{}, ErrBroken
	}
	// What decoding used is as much again as the picture, and the kernel's
	// limit counts it until it is collected.
	runtime.GC()
	// A WebP says its size twice, and the two may differ.
	canvas := image.Rect(0, 0, cfg.Width, cfg.Height)
	if s := src.Bounds().Size(); s.X > cfg.Width || s.Y > cfg.Height {
		return Picture{}, ErrBroken
	}
	turn := 1
	if f.exif != nil {
		turn = orientation(f.exif(b))
	}
	out := upright(shrink(&src, canvas), turn)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, out, &jpeg.Options{Quality: quality}); err != nil {
		return Picture{}, err
	}
	return Picture{JPEG: buf.Bytes(), Width: out.Rect.Dx(), Height: out.Rect.Dy()}, nil
}

// fit is the size of the copy of a picture of this size.
func fit(w, h int) (int, int) {
	if w*h <= KeptPixels {
		return w, h
	}
	by := math.Sqrt(KeptPixels / (float64(w) * float64(h)))
	return max(1, int(float64(w)*by)), max(1, int(float64(h)*by))
}

// shrink lays src on white and brings it down to the size of the copy.
//
// It goes in two steps, because a good scaler holds a whole strip of the
// source as floating point, which for the largest picture is more than the
// process may have. First whole squares of pixels are averaged, a few rows
// at a time, to between one and two times the size wanted; then the scaler
// does the rest.
//
// What src points at is let go of after the first.
func shrink(src *image.Image, canvas image.Rectangle) *image.RGBA {
	w, h := canvas.Dx(), canvas.Dy()
	tw, th := fit(w, h)
	by := max(1, min(w/tw, h/th))
	half := image.NewRGBA(image.Rect(0, 0, (w+by-1)/by, (h+by-1)/by))
	strip := image.NewRGBA(image.Rect(0, 0, w, by))
	white := image.NewUniform(color.White)
	sums := make([][4]uint32, half.Rect.Dx()) // red, green, blue, and how many
	for y := range half.Rect.Dy() {
		rows := min(by, h-y*by)
		at := image.Rect(0, 0, w, rows)
		draw.Draw(strip, at, white, image.Point{}, draw.Src)
		draw.Draw(strip, at, *src, image.Pt(0, y*by), draw.Over)
		clear(sums)
		for row := range rows {
			line := strip.Pix[row*strip.Stride:][:4*w]
			for x := range w {
				s, p := &sums[x/by], line[4*x:4*x+4]
				s[0] += uint32(p[0])
				s[1] += uint32(p[1])
				s[2] += uint32(p[2])
				s[3]++
			}
		}
		line := half.Pix[y*half.Stride:]
		for x, s := range sums {
			n := s[3]
			line[4*x], line[4*x+1], line[4*x+2], line[4*x+3] = byte((s[0]+n/2)/n), byte((s[1]+n/2)/n), byte((s[2]+n/2)/n), 0xff
		}
	}
	if half.Rect.Dx() == tw && half.Rect.Dy() == th {
		return half
	}
	*src, strip = nil, nil
	runtime.GC()
	out := image.NewRGBA(image.Rect(0, 0, tw, th))
	xdraw.CatmullRom.Scale(out, out.Rect, half, half.Rect, xdraw.Src, nil)
	return out
}

// upright undoes the turn a camera recorded in place of turning the
// picture. The eight are EXIF's; anything else is none.
func upright(m *image.RGBA, turn int) *image.RGBA {
	if turn < 2 || turn > 8 {
		return m
	}
	w, h := m.Rect.Dx(), m.Rect.Dy()
	ow, oh := w, h
	if turn >= 5 {
		ow, oh = h, w
	}
	out := image.NewRGBA(image.Rect(0, 0, ow, oh))
	for y := range h {
		for x := range w {
			var ox, oy int
			switch turn {
			case 2:
				ox, oy = w-1-x, y
			case 3:
				ox, oy = w-1-x, h-1-y
			case 4:
				ox, oy = x, h-1-y
			case 5:
				ox, oy = y, x
			case 6:
				ox, oy = h-1-y, x
			case 7:
				ox, oy = h-1-y, w-1-x
			case 8:
				ox, oy = y, w-1-x
			}
			copy(out.Pix[oy*out.Stride+4*ox:][:4], m.Pix[y*m.Stride+4*x:][:4])
		}
	}
	return out
}

// ---- what a file says of itself ----

// segments calls each with every marker segment of a JPEG before the
// picture's own data, until each says to stop.
func segments(b []byte, each func(kind byte, body []byte) bool) {
	for at := 2; at+4 <= len(b) && b[at] == 0xff; {
		kind := b[at+1]
		if kind == 0xff { // padding
			at++
			continue
		}
		if kind == 0xda || kind == 0xd9 { // the picture itself, or the end
			return
		}
		size := int(binary.BigEndian.Uint16(b[at+2:]))
		if size < 2 || at+2+size > len(b) || !each(kind, b[at+4:at+2+size]) {
			return
		}
		at += 2 + size
	}
}

// progressive reports whether a file is a JPEG that comes in passes.
func progressive(b []byte) (yes bool) {
	if !bytes.HasPrefix(b, []byte("\xff\xd8\xff")) {
		return false
	}
	segments(b, func(kind byte, _ []byte) bool {
		yes = yes || kind == 0xc2
		return !yes
	})
	return yes
}

// jpegExif, pngExif and webpExif find the block a camera wrote about a
// picture. Nothing is read from it but which way up the picture is.

func jpegExif(b []byte) (found []byte) {
	segments(b, func(kind byte, body []byte) bool {
		if rest, ok := bytes.CutPrefix(body, []byte("Exif\x00\x00")); ok && kind == 0xe1 {
			found = rest
		}
		return found == nil
	})
	return found
}

func pngExif(b []byte) []byte {
	for at := 8; at+12 <= len(b); {
		size := int64(binary.BigEndian.Uint32(b[at:]))
		if int64(at)+12+size > int64(len(b)) {
			return nil
		}
		if string(b[at+4:at+8]) == "eXIf" {
			return b[at+8 : at+8+int(size)]
		}
		at += 12 + int(size)
	}
	return nil
}

func webpExif(b []byte) []byte {
	for at := 12; at+8 <= len(b); {
		size := int64(binary.LittleEndian.Uint32(b[at+4:]))
		if int64(at)+8+size > int64(len(b)) {
			return nil
		}
		if string(b[at:at+4]) == "EXIF" {
			return bytes.TrimPrefix(b[at+8:at+8+int(size)], []byte("Exif\x00\x00"))
		}
		at += 8 + int(size+size%2)
	}
	return nil
}

// orientation reads the one entry wanted from the first directory of an
// EXIF block, or answers 1, which is upright.
func orientation(b []byte) int {
	if len(b) < 8 {
		return 1
	}
	var order binary.ByteOrder
	switch string(b[:4]) {
	case "II*\x00":
		order = binary.LittleEndian
	case "MM\x00*":
		order = binary.BigEndian
	default:
		return 1
	}
	at := int64(order.Uint32(b[4:]))
	if at+2 > int64(len(b)) {
		return 1
	}
	count := int64(order.Uint16(b[at:]))
	for i := range count {
		entry := at + 2 + 12*i
		if entry+12 > int64(len(b)) {
			return 1
		}
		if order.Uint16(b[entry:]) == 0x0112 {
			if v := int(order.Uint16(b[entry+8:])); v >= 1 && v <= 8 {
				return v
			}
			return 1
		}
	}
	return 1
}
