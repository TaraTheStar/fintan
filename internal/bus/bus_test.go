// SPDX-License-Identifier: AGPL-3.0-or-later

package bus

import "testing"

// A subscriber that stops reading is sent what fits, then told it has
// fallen behind by its channel closing, and finds the rest by subscribing
// again from the last number it saw.
func TestSubscriberLeftBehindIsCutOffAndCatchesUp(t *testing.T) {
	b := New()
	events, cancel := b.Subscribe(0)
	defer cancel()

	const sent = RingCapacity + 40
	for i := 0; i < sent; i++ {
		b.Publish(KindAssistantDelta, map[string]string{"text": "word"})
	}

	var last uint64
	for ev := range events {
		if ev.Seq != last+1 {
			t.Fatalf("event %d followed %d: a gap was passed on", ev.Seq, last)
		}
		last = ev.Seq
	}
	if last != RingCapacity {
		t.Fatalf("read up to %d before the channel closed, want %d", last, RingCapacity)
	}
	if n := b.Subscribers(); n != 0 {
		t.Fatalf("%d subscribers after the only one was cut off", n)
	}

	again, cancelAgain := b.Subscribe(last)
	defer cancelAgain()
	for i := last + 1; i <= sent; i++ {
		if ev := <-again; ev.Seq != i {
			t.Fatalf("after subscribing again got event %d, want %d", ev.Seq, i)
		}
	}
}

// Cancelling after the bus has already closed the channel does nothing.
func TestCancelAfterBeingCutOff(t *testing.T) {
	b := New()
	_, cancel := b.Subscribe(0)
	for i := 0; i <= RingCapacity; i++ {
		b.Publish(KindAssistantDelta, nil)
	}
	cancel()
}
