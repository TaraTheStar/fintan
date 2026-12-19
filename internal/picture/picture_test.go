// SPDX-License-Identifier: AGPL-3.0-or-later

package picture

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/TaraTheStar/fintan/internal/apart"
)

var (
	red  = color.NRGBA{255, 0, 0, 255}
	blue = color.NRGBA{0, 0, 255, 255}
)

// flag is a blue picture with its top left corner red, so that which way up
// it is can be told.
func flag(w, h int) *image.NRGBA {
	m := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			c := blue
			if x < w/3 && y < h/2 {
				c = red
			}
			m.SetNRGBA(x, y, c)
		}
	}
	return m
}

func asJPEG(t testing.TB, m image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, m, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func asPNG(t testing.TB, m image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, m); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func asGIF(t testing.TB, m image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := gif.Encode(&b, m, nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func unbase64(s string) []byte {
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		panic(err)
	}
	return b
}

// The flag at 48 by 32, as the other programs that write WebP do. The second
// and third have their bottom right corner transparent, and the last says it
// is to be turned.
var (
	webpLossy    = unbase64("UklGRnAAAABXRUJQVlA4IGQAAAAQBQCdASowACAAPi0QhkKhoQ1SAAwBYliAMjHXvgH4AfsB/VeQC7AfsBnfYXb4Lb2AAP74fLP/2u1UIoz7//IrWwb3hZ/jHOjoX2UR2Vnns79j8/8Y5yXOl9c49aL2DIDWAAAA")
	webpLossless = unbase64("UklGRjIAAABXRUJQVlA4TCUAAAAvL8AHEBcQ8y8gKPJ/tPkP+IBI22Ymb3I+R48j+j8BqsvPGuAzAA==")
	webpAlpha    = unbase64("UklGRqgAAABXRUJQVlA4WAoAAAAQAAAALwAAHwAAQUxQSBUAAAABDzD/ERFCSED4f9oBekT/J8BFKAMAVlA4IGwAAACwBQCdASowACAAPikOhUKhh1QGAKEswBgiqC/APwA1QrgH4AfsB/YOcM0C7AfsBnfYcaptjwAA/vlOk9ErEU+R/3t81w/3ihqnQyPwhCOA0xX+8UMvDmd5a2SOAoGP5zDRJaasoMU88ekAAAA=")
	webpTurned   = unbase64("UklGRqQAAABXRUJQVlA4WAoAAAAIAAAALwAAHwAAVlA4IGQAAAAQBQCdASowACAAPi0QhkKhoQ1SAAwBYliAMjHXvgH4AfsB/VeQC7AfsBnfYXb4Lb2AAP74fLP/2u1UIoz7//IrWwb3hZ/jHOjoX2UR2Vnns79j8/8Y5yXOl9c49aL2DIDWAAAARVhJRhoAAABNTQAqAAAACAABARIAAwAAAAEABgAAAAAAAA==")
)

// seen makes the copy of a file, in this process, and opens it.
func seen(t *testing.T, b []byte) (Picture, image.Image) {
	t.Helper()
	p, err := convert(b)
	if err != nil {
		t.Fatal(err)
	}
	m, err := jpeg.Decode(bytes.NewReader(p.JPEG))
	if err != nil {
		t.Fatalf("the copy is not a JPEG: %v", err)
	}
	if s := m.Bounds().Size(); s.X != p.Width || s.Y != p.Height {
		t.Fatalf("the copy is %v and said to be %d by %d", s, p.Width, p.Height)
	}
	return p, m
}

func near(got color.Color, want color.NRGBA) bool {
	r, g, b, _ := got.RGBA()
	off := func(a uint32, b uint8) bool { d := int(a>>8) - int(b); return d > 40 || d < -40 }
	return !off(r, want.R) && !off(g, want.G) && !off(b, want.B)
}

func TestEachFormatIsReadAndComesOutAsAJPEG(t *testing.T) {
	m := flag(48, 32)
	for name, b := range map[string][]byte{
		"jpeg": asJPEG(t, m), "png": asPNG(t, m), "gif": asGIF(t, m), "webp": webpLossy, "lossless webp": webpLossless,
	} {
		t.Run(name, func(t *testing.T) {
			p, got := seen(t, b)
			if p.Width != 48 || p.Height != 32 {
				t.Fatalf("%d by %d", p.Width, p.Height)
			}
			if apart, err := Read(context.Background(), bytes.NewReader(b)); err != nil || apart.Width != 48 || apart.Height != 32 || !bytes.Equal(apart.JPEG, p.JPEG) {
				t.Errorf("read apart it is %d by %d, %v", apart.Width, apart.Height, err)
			}
			if !near(got.At(4, 4), red) || !near(got.At(40, 4), blue) || !near(got.At(4, 28), blue) {
				t.Errorf("corners are %v %v %v", got.At(4, 4), got.At(40, 4), got.At(4, 28))
			}
		})
	}
}

func TestAnAnimationGivesItsFirstFrameOnItsWholeCanvas(t *testing.T) {
	pal := color.Palette{color.NRGBA{}, red, blue}
	first := image.NewPaletted(image.Rect(20, 10, 40, 20), pal)
	for i := range first.Pix {
		first.Pix[i] = 1
	}
	second := image.NewPaletted(image.Rect(0, 0, 60, 30), pal)
	for i := range second.Pix {
		second.Pix[i] = 2
	}
	var b bytes.Buffer
	if err := gif.EncodeAll(&b, &gif.GIF{Image: []*image.Paletted{first, second}, Delay: []int{1, 1}, Config: image.Config{ColorModel: pal, Width: 60, Height: 30}}); err != nil {
		t.Fatal(err)
	}
	p, got := seen(t, b.Bytes())
	if p.Width != 60 || p.Height != 30 || !near(got.At(30, 15), red) || !near(got.At(4, 4), color.NRGBA{255, 255, 255, 255}) {
		t.Fatalf("%d by %d, %v in the middle and %v beside it", p.Width, p.Height, got.At(30, 15), got.At(4, 4))
	}
}

func TestWhatIsTransparentIsWhite(t *testing.T) {
	m := flag(48, 32)
	for y := 16; y < 32; y++ {
		for x := 32; x < 48; x++ {
			m.SetNRGBA(x, y, color.NRGBA{})
		}
	}
	for name, b := range map[string][]byte{"png": asPNG(t, m), "lossless webp": webpLossless, "webp": webpAlpha} {
		_, got := seen(t, b)
		if !near(got.At(42, 26), color.NRGBA{255, 255, 255, 255}) || !near(got.At(4, 4), red) {
			t.Errorf("%s: transparent came out %v and red %v", name, got.At(42, 26), got.At(4, 4))
		}
	}
}

// exif is a block that says which way up, and where, as a phone's does.
func exif(order binary.AppendByteOrder, turn uint16) []byte {
	b := []byte("II*\x00")
	if order == binary.AppendByteOrder(binary.BigEndian) {
		b = []byte("MM\x00*")
	}
	b = order.AppendUint32(b, 8)
	b = order.AppendUint16(b, 2)
	for _, e := range []struct {
		tag, kind uint16
		n         uint32
		v         []byte
	}{
		{0x010f, 2, 4, []byte("AAA\x00")},
		{0x0112, 3, 1, order.AppendUint16(nil, turn)},
	} {
		b = order.AppendUint16(b, e.tag)
		b = order.AppendUint16(b, e.kind)
		b = order.AppendUint32(b, e.n)
		b = append(b, append(e.v, 0, 0, 0, 0)[:4]...)
	}
	b = order.AppendUint32(b, 0)
	return append(b, "GPS 53.3498N 6.2603W"...)
}

func withSegment(b []byte, kind byte, body string) []byte {
	out := append([]byte{}, b[:2]...)
	out = append(out, 0xff, kind)
	out = binary.BigEndian.AppendUint16(out, uint16(len(body)+2))
	return append(append(out, body...), b[2:]...)
}

func chunk(kind string, body []byte) []byte {
	out := binary.BigEndian.AppendUint32(nil, uint32(len(body)))
	out = append(append(out, kind...), body...)
	return binary.BigEndian.AppendUint32(out, crc32.ChecksumIEEE(out[4:]))
}

func withChunk(b []byte, kind string, body []byte) []byte {
	const head = 8 + 25 // the signature and IHDR
	return append(append(append([]byte{}, b[:head]...), chunk(kind, body)...), b[head:]...)
}

func TestEachRotationComesOutUpright(t *testing.T) {
	// Where the red corner of the stored picture belongs.
	corners := map[uint16][2]bool{ // right, bottom
		1: {false, false}, 2: {true, false}, 3: {true, true}, 4: {false, true},
		5: {false, false}, 6: {true, false}, 7: {true, true}, 8: {false, true},
	}
	stored := asJPEG(t, flag(60, 30))
	for turn, at := range corners {
		for _, order := range []binary.AppendByteOrder{binary.LittleEndian, binary.BigEndian} {
			p, got := seen(t, withSegment(stored, 0xe1, "Exif\x00\x00"+string(exif(order, turn))))
			w, h := 60, 30
			if turn >= 5 {
				w, h = 30, 60
			}
			if p.Width != w || p.Height != h {
				t.Errorf("turn %d: %d by %d", turn, p.Width, p.Height)
				continue
			}
			for _, right := range []bool{false, true} {
				for _, bottom := range []bool{false, true} {
					x, y, want := 4, 4, blue
					if right {
						x = w - 5
					}
					if bottom {
						y = h - 5
					}
					if at == [2]bool{right, bottom} {
						want = red
					}
					if !near(got.At(x, y), want) {
						t.Errorf("turn %d: %d,%d is %v", turn, x, y, got.At(x, y))
					}
				}
			}
		}
	}
	if p, _ := seen(t, withChunk(asPNG(t, flag(60, 30)), "eXIf", exif(binary.BigEndian, 6))); p.Width != 30 {
		t.Errorf("a PNG was not turned: %d by %d", p.Width, p.Height)
	}
	if p, _ := seen(t, webpTurned); p.Width != 32 || p.Height != 48 {
		t.Errorf("a WebP was not turned: %d by %d", p.Width, p.Height)
	}
}

func TestNothingOfWhatCameWithAPictureIsKept(t *testing.T) {
	j := asJPEG(t, flag(60, 30))
	j = withSegment(j, 0xe1, "Exif\x00\x00"+string(exif(binary.LittleEndian, 6)))
	j = withSegment(j, 0xe1, "http://ns.adobe.com/xap/1.0/\x00<x>GPS 53.3498N 6.2603W</x>")
	j = withSegment(j, 0xe2, "ICC_PROFILE\x00GPS 53.3498N 6.2603W")
	j = withSegment(j, 0xfe, "GPS 53.3498N 6.2603W")
	j = append(j, "GPS 53.3498N 6.2603W"...)
	p := withChunk(asPNG(t, flag(60, 30)), "tEXt", []byte("Comment\x00GPS 53.3498N 6.2603W"))
	p = withChunk(p, "eXIf", exif(binary.BigEndian, 1))
	for name, b := range map[string][]byte{"jpeg": j, "png": p} {
		if !bytes.Contains(b, []byte("53.3498N")) {
			t.Fatalf("%s: the location is not in what went in", name)
		}
		got, _ := seen(t, b)
		for _, x := range []string{"53.3498", "GPS", "Exif", "ICC_PROFILE", "adobe", "AAA"} {
			if bytes.Contains(got.JPEG, []byte(x)) {
				t.Errorf("%s: %q came out", name, x)
			}
		}
		segments(got.JPEG, func(kind byte, _ []byte) bool {
			if kind >= 0xe1 && kind <= 0xef || kind == 0xfe {
				t.Errorf("%s: the copy has a %x segment", name, kind)
			}
			return true
		})
	}
}

func TestALargePictureIsScaledDownAndASmallOneLeft(t *testing.T) {
	p, got := seen(t, asJPEG(t, flag(3000, 2000)))
	if n := p.Width * p.Height; n > KeptPixels || n < KeptPixels*98/100 || p.Width*2 < p.Height*3-3 || p.Width*2 > p.Height*3+3 {
		t.Errorf("3000 by 2000 came out %d by %d", p.Width, p.Height)
	}
	if !near(got.At(10, 10), red) || !near(got.At(p.Width-10, 10), blue) || !near(got.At(10, p.Height-10), blue) {
		t.Error("the corners are not where they were")
	}
	if n := Tokens(p.Width, p.Height); n < 1900 || n > 2100 {
		t.Errorf("it counts as %d tokens", n)
	}
	if p, _ := seen(t, asPNG(t, flag(30, 20))); p.Width != 30 || p.Height != 20 {
		t.Errorf("30 by 20 came out %d by %d", p.Width, p.Height)
	}
	if n := Tokens(1536, 1152); n != 1728 {
		t.Errorf("1536 by 1152 counts as %d tokens", n)
	}
}

func TestWhatIsNotAPictureIsRefused(t *testing.T) {
	whole := asJPEG(t, flag(400, 300))
	wide := asPNG(t, image.NewGray(image.Rect(0, 0, 1010, 10)))
	claims := func(w, h uint32) []byte {
		b := asPNG(t, flag(4, 4))
		head := binary.BigEndian.AppendUint32(nil, w)
		head = append(binary.BigEndian.AppendUint32(head, h), b[24:29]...)
		return append(append([]byte{}, b[:8]...), append(chunk("IHDR", head), b[33:]...)...)
	}
	for name, c := range map[string]struct {
		in   []byte
		want error
	}{
		"nothing":            {nil, ErrNotPicture},
		"text":               {[]byte("<svg xmlns='http://www.w3.org/2000/svg'/>"), ErrNotPicture},
		"a video":            {[]byte("\x00\x00\x00\x18ftypisom\x00\x00\x00\x00"), ErrNotPicture},
		"an iPhone's HEIC":   {[]byte("\x00\x00\x00\x24ftypheic\x00\x00\x00\x00mif1heic"), ErrHEIC},
		"cut short":          {whole[:len(whole)/2], ErrBroken},
		"only a beginning":   {whole[:20], ErrBroken},
		"too many pixels":    {claims(8001, 8000), ErrTooMany},
		"a great many":       {claims(60000, 60000), ErrTooMany},
		"no size":            {claims(0, 10), ErrBroken},
		"a ribbon":           {wide, ErrShape},
		"a progressive JPEG": {plainJPEG(8000, 5001, true), ErrPasses},
		"a size it has not":  {claims(4000, 4000), ErrBroken},
	} {
		if _, err := convert(c.in); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
	// The reason comes out of the process apart.
	if _, err := Read(context.Background(), strings.NewReader("\x00\x00\x00\x24ftypheic\x00\x00\x00\x00mif1heic")); !errors.Is(err, ErrHEIC) {
		t.Errorf("read apart: %v", err)
	}
	if _, err := Read(context.Background(), io.LimitReader(zeros{}, MaxUpload+1)); !errors.Is(err, ErrTooLarge) {
		t.Errorf("a file past the limit: %v", err)
	}
}

type zeros struct{}

func (zeros) Read(b []byte) (int, error) { clear(b); return len(b), nil }

func TestAPictureWaitsForTheOneBeforeItAndCanStopWaiting(t *testing.T) {
	one <- struct{}{}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := Read(ctx, bytes.NewReader(webpLossy))
	<-one
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v", err)
	}
}

// plainJPEG is one even grey, in full colour, at any size: every block is
// the shortest code there is, so it is written without anything that size
// being held.
func plainJPEG(w, h int, passes bool) []byte {
	seg := func(kind byte, body ...byte) []byte {
		return append([]byte{0xff, kind, byte((len(body) + 2) >> 8), byte(len(body) + 2)}, body...)
	}
	b := []byte{0xff, 0xd8}
	b = append(b, seg(0xdb, append([]byte{0}, bytes.Repeat([]byte{1}, 64)...)...)...)
	sof := byte(0xc0)
	if passes {
		sof = 0xc2
	}
	b = append(b, seg(sof, 8, byte(h>>8), byte(h), byte(w>>8), byte(w), 3, 1, 0x11, 0, 2, 0x11, 0, 3, 0x11, 0)...)
	// One code in each table, a single zero bit that stands for zero.
	for _, table := range []byte{0x00, 0x10} {
		b = append(b, seg(0xc4, append([]byte{table, 1}, make([]byte, 16)...)...)...)
	}
	blocks := ((w + 7) / 8) * ((h + 7) / 8) * 3
	if passes {
		b = append(b, seg(0xda, 3, 1, 0, 2, 0, 3, 0, 0, 0, 0)...)
		b = append(b, make([]byte, (blocks+7)/8)...)
	} else {
		b = append(b, seg(0xda, 3, 1, 0, 2, 0, 3, 0, 0, 63, 0)...)
		b = append(b, make([]byte, (blocks*2+7)/8)...)
	}
	return append(b, 0xff, 0xd9)
}

// plainPNG is the same as a PNG with transparency, depth bits to a sample.
func plainPNG(w, h int, depth byte) []byte {
	var z bytes.Buffer
	c, _ := zlib.NewWriterLevel(&z, zlib.BestSpeed)
	row := make([]byte, 1+w*4*int(depth)/8)
	for range h {
		c.Write(row)
	}
	c.Close()
	head := binary.BigEndian.AppendUint32(nil, uint32(w))
	head = append(binary.BigEndian.AppendUint32(head, uint32(h)), depth, 6, 0, 0, 0)
	b := []byte("\x89PNG\r\n\x1a\n")
	b = append(b, chunk("IHDR", head)...)
	b = append(b, chunk("IDAT", z.Bytes())...)
	return append(b, chunk("IEND", nil)...)
}

// The largest of each kind fits in what the process apart may hold. The
// limit is the kernel's, and the race detector cannot run under it, so
// `make test` runs this one apart.
func TestTheLargestPictureIsNotTooMuchMemory(t *testing.T) {
	if apart.RaceDetector {
		t.Skip("needs a build without the race detector")
	}
	const side = 8000
	for name, b := range map[string][]byte{
		"a JPEG":             plainJPEG(side, side, false),
		"a progressive JPEG": plainJPEG(side, MaxProgressive/side, true),
		"a PNG":              plainPNG(side, side, 8),
		"a deep PNG":         plainPNG(side, side, 16),
	} {
		start := time.Now()
		p, err := Read(context.Background(), bytes.NewReader(b))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if n := p.Width * p.Height; n > KeptPixels || n < KeptPixels*98/100 {
			t.Errorf("%s came out %d by %d", name, p.Width, p.Height)
		}
		t.Logf("%s took %v", name, time.Since(start).Round(time.Millisecond))
	}
}

// A file can say it is small and hold a great deal.
func TestAPictureThatTakesTooMuchMemoryIsGivenUp(t *testing.T) {
	if apart.RaceDetector {
		t.Skip("needs a build without the race detector")
	}
	// A WebP says its size twice.
	b := append([]byte{}, webpLossless...)
	const at = 12 + 8 + 1 // past RIFF, the chunk's head and its signature
	binary.LittleEndian.PutUint32(b[at:], 0x0fffffff)
	grown := []byte("RIFF\x00\x00\x00\x00WEBPVP8X\x0a\x00\x00\x00\x00\x00\x00\x00\x2f\x00\x00\x1f\x00\x00")
	grown = append(grown, b[12:]...)
	binary.LittleEndian.PutUint32(grown[4:], uint32(len(grown)-8))
	if _, err := Read(context.Background(), bytes.NewReader(grown)); !errors.Is(err, ErrBroken) {
		t.Fatalf("got %v", err)
	}
}

func TestARefusalSaysWhatToDo(t *testing.T) {
	if !strings.Contains(ErrTooMany.Error(), "64 megapixels") || !strings.Contains(ErrTooLarge.Error(), "20 MB") || !strings.Contains(ErrPasses.Error(), "40 megapixels") {
		t.Errorf("%v\n%v\n%v", ErrTooMany, ErrTooLarge, ErrPasses)
	}
}
