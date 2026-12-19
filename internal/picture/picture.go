// SPDX-License-Identifier: AGPL-3.0-or-later

// Package picture turns an image somebody handed over into a JPEG of the
// box's own.
//
// Nothing a person uploads, or a container holds, is passed on as it came:
// it is decoded, turned the right way up, laid on white, scaled down and
// encoded again. So what is kept, shown and sent to the model carries none
// of what came with it, a photograph's location among it, and the decoder of
// the model server only ever reads a file this package wrote.
package picture

import (
	"errors"
	"fmt"
)

const (
	// MaxUpload is the largest file read, in bytes.
	MaxUpload = 20 << 20
	// MaxPixels is the most a file may say it holds. It is read from the
	// header before anything is decoded, since a small file can name any
	// size and have that much memory asked for.
	MaxPixels = 64_000_000
	// MaxProgressive is the same for a JPEG that comes in passes over the
	// whole picture. Every pass has to be held until the last, which takes
	// up to five times what the picture does. Cameras do not write these.
	MaxProgressive = 40_000_000
	// KeptPixels is the most the copy holds. A smaller one is not enlarged.
	KeptPixels = 2_000_000
	// maxAspect is how many times as long as it is wide a picture may be.
	// Past it, the short side of the copy is a few pixels and nothing in it
	// can be read.
	maxAspect = 100
	// PerMessage is how many a person may send at once.
	PerMessage = 4
)

// MIME is what every copy is.
const MIME = "image/jpeg"

// Picture is the box's copy of an image.
type Picture struct {
	JPEG          []byte
	Width, Height int
}

// Tokens is about how much of a model's window a picture of this size takes.
// It is what the models fintan is used with were measured to count, and the
// server's own count takes its place once it arrives.
func Tokens(width, height int) int {
	const side = 32
	return ((width + side - 1) / side) * ((height + side - 1) / side)
}

// Why a file is refused. Each is a sentence for the person who sent it.
var (
	ErrNotPicture = errors.New("that is not a picture this box can read: it takes JPEG, PNG, WebP and GIF")
	ErrHEIC       = errors.New("that is a HEIC picture, which this box cannot read: send it as a JPEG. On an iPhone, Settings, Camera, Formats, Most Compatible has it take JPEGs")
	ErrTooMany    = fmt.Errorf("that picture is larger than %d megapixels: send a smaller one, or crop it", MaxPixels/1_000_000)
	ErrPasses     = fmt.Errorf("that picture is a progressive JPEG larger than %d megapixels: send a smaller one, or save it as an ordinary JPEG", MaxProgressive/1_000_000)
	ErrTooLarge   = fmt.Errorf("that picture is larger than %d MB", MaxUpload>>20)
	ErrShape      = fmt.Errorf("that picture is more than %d times as long as it is wide: crop it", maxAspect)
	ErrBroken     = errors.New("that picture could not be read: it is cut short, damaged, or too large to work on")
)

// Refused reports whether an error is one of those, and so says something to
// the person whose file it was.
func Refused(err error) bool {
	for _, r := range refusals {
		if errors.Is(err, r) {
			return true
		}
	}
	return errors.Is(err, ErrTooLarge) || errors.Is(err, ErrBroken)
}
