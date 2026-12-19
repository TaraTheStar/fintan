// SPDX-License-Identifier: AGPL-3.0-or-later

package picture

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"slices"
	"time"

	"github.com/TaraTheStar/fintan/internal/apart"
)

const readerName = "fintan-read-picture"

// copyCap is more than a copy of noise at its largest comes to.
const copyCap = 16 << 20

// readerTime is how long a picture is given.
var readerTime = 30 * time.Second

// refusals are the answers the process apart gives in place of a copy, each
// by where it stands here.
var refusals = []error{ErrNotPicture, ErrHEIC, ErrTooMany, ErrPasses, ErrShape, ErrBroken}

const headSize = 16

func init() {
	// In goes the file's length and the file, so that it is held once. Out
	// comes what went wrong, or zero; the copy's width, height and length;
	// and the copy.
	apart.Handle(readerName, func(in io.Reader, out io.Writer) error {
		var size uint32
		if err := binary.Read(in, binary.BigEndian, &size); err != nil {
			return err
		}
		b := make([]byte, min(size, MaxUpload))
		if _, err := io.ReadFull(in, b); err != nil {
			return err
		}
		p, err := convert(b)
		var head [headSize]byte
		if err != nil {
			at := slices.Index(refusals, err)
			if at < 0 {
				return err
			}
			binary.BigEndian.PutUint32(head[0:], uint32(at+1))
		}
		binary.BigEndian.PutUint32(head[4:], uint32(p.Width))
		binary.BigEndian.PutUint32(head[8:], uint32(p.Height))
		binary.BigEndian.PutUint32(head[12:], uint32(len(p.JPEG)))
		if _, err := out.Write(head[:]); err != nil {
			return err
		}
		_, err = out.Write(p.JPEG)
		return err
	})
}

// one is held while a picture is decoded. Each takes as much memory as a
// process apart may have, and the household has one machine.
var one = make(chan struct{}, 1)

// Read makes the box's copy of an image, in a process apart. It reads no
// more of r than a picture may be, and waits for any other being read.
func Read(ctx context.Context, r io.Reader) (Picture, error) {
	b, err := io.ReadAll(io.LimitReader(r, MaxUpload+1))
	if err != nil {
		return Picture{}, err
	}
	if len(b) > MaxUpload {
		return Picture{}, ErrTooLarge
	}
	select {
	case one <- struct{}{}:
		defer func() { <-one }()
	case <-ctx.Done():
		return Picture{}, ctx.Err()
	}
	in := io.MultiReader(bytes.NewReader(binary.BigEndian.AppendUint32(nil, uint32(len(b)))), bytes.NewReader(b))
	out, err := apart.Do(ctx, readerName, in, readerTime, copyCap)
	if errors.Is(err, apart.ErrGivenUp) {
		if ctx.Err() != nil {
			return Picture{}, ctx.Err()
		}
		return Picture{}, ErrBroken
	}
	if err != nil {
		return Picture{}, err
	}
	if len(out) < headSize {
		return Picture{}, ErrBroken
	}
	at := func(i int) int { return int(binary.BigEndian.Uint32(out[i:])) }
	if why := at(0); why != 0 {
		if why > len(refusals) {
			return Picture{}, ErrBroken
		}
		return Picture{}, refusals[why-1]
	}
	p := Picture{JPEG: out[headSize:], Width: at(4), Height: at(8)}
	if len(p.JPEG) == 0 || len(p.JPEG) != at(12) {
		return Picture{}, ErrBroken
	}
	return p, nil
}
