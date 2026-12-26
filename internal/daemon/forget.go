// SPDX-License-Identifier: AGPL-3.0-or-later

package daemon

import "github.com/TaraTheStar/fintan/internal/bank"

// KindForgetting says what waits to be forgotten in a conversation has
// changed. It carries no memory; the page asks.
const KindForgetting = "forgetting"

// forgetting is the seam the forget tool holds. It asks and does nothing
// else: there is no path from here to a memory being removed.
type forgetting struct{ home *Home }

func (f forgetting) AskForget(conversation string, record int64) (bank.Record, error) {
	rec, err := f.home.Store.AskForget(conversation, record)
	if err != nil {
		return bank.Record{}, err
	}
	f.home.Bus.PublishFor(conversation, KindForgetting, map[string]any{})
	return rec, nil
}
