// SPDX-License-Identifier: AGPL-3.0-or-later

package person

import (
	"errors"
	"fmt"
)

// Refusal is the store turning down what it was asked, for a reason the
// person asking can act on and in words written for them. Any other error
// the store returns is its own failure, which is for the log and not the
// page: it may name a file, or say that the disk is full.
type Refusal struct{ Reason string }

func (r *Refusal) Error() string { return r.Reason }

func refuse(format string, args ...any) error {
	return &Refusal{fmt.Sprintf(format, args...)}
}

// refused marks as a Refusal the error of a check that reads only what it
// is given, and so can fail only because of that.
func refused(err error) error {
	var r *Refusal
	if err == nil || errors.As(err, &r) {
		return err
	}
	return &Refusal{err.Error()}
}
