package mcpserve

// ONE LINE PER UNREAD SPELL (#267). Every line queued in a Codex session is
// one turn, so the bell holds after one line until the seat's unread count is
// 0. A hold never ends on a timer; a line that waits too long is said once.

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// holdingNotifier stands for the codex listener: it counts rings and reads.
type holdingNotifier struct {
	rings, reads int
	// during, when set, runs inside the next Ring, before it answers.
	during func()
	err    error
}

type recheckingNotifier struct {
	*holdingNotifier
	decision codexHoldDecision
}

func (h *recheckingNotifier) recheckCodex() codexHoldDecision { return h.decision }

func TestCodexBell_RechecksNewMailAndSpacesRepeatedReminders(t *testing.T) {
	home(t, "provider = none\n")
	f := &fake{unread: 1}
	now := bellRecordClock
	b, sch, h, _ := holdingBell(t, f, func() time.Time { return now })
	b.heldGap = 5 * time.Minute
	check := &recheckingNotifier{holdingNotifier: h}
	b.s.d.Notify = check

	b.arrived("workshop.binder")
	b.fire()
	b.arrived("workshop.binder")
	b.fire()
	if h.rings != 1 {
		t.Fatal("new mail queued another line while the first was still held")
	}
	check.decision = codexLineSpent
	now = now.Add(5 * time.Minute)
	sch.run(t, len(sch.delays())-1)
	if h.rings != 2 {
		t.Fatalf("the first spent line gave %d total rings; want 2", h.rings)
	}
	now = now.Add(5 * time.Minute)
	sch.run(t, len(sch.delays())-1)
	if h.rings != 2 {
		t.Fatal("a repeated reminder rang before 30 minutes")
	}
	b.arrived("workshop.reeve")
	b.fire()
	if h.rings != 3 {
		t.Fatal("new mail did not ring immediately after the old line was spent")
	}
}

func TestCodexBell_AbsentConversationKeepsAskingPastTryLimit(t *testing.T) {
	dir := home(t, "provider = none\n")
	f := &fake{unread: 1}
	now := bellRecordClock
	b, sch, h, _ := holdingBell(t, f, func() time.Time { return now })
	b.heldGap = 5 * time.Minute
	b.s.d.Notify = &recheckingNotifier{holdingNotifier: h, decision: codexFindAgain}

	b.arrived("workshop.binder")
	b.fire()
	h.err = errors.New("no open Codex conversation; bell not delivered")
	for i := 0; i < 6; i++ {
		now = now.Add(b.heldGap)
		sch.run(t, len(sch.delays())-1)
		want := b.heldGap
		if i == 0 {
			want = b.gap // the failure is try 2, so try 3 keeps the ordinary gap
		}
		if got := sch.delays()[len(sch.delays())-1]; got != want {
			t.Fatalf("delay after failed try %d: got %s, want %s", i+2, got, want)
		}
	}
	if got := results(t, dir); !sameStrings(got, []string{"1/3 rang", "2/3 failed"}) {
		t.Fatalf("history repeated or mislabeled an absent conversation: %v", got)
	}
	h.err = nil
	now = now.Add(b.heldGap)
	sch.run(t, len(sch.delays())-1)
	if got := results(t, dir); !sameStrings(got, []string{"1/3 rang", "2/3 failed", "3/3 rang"}) {
		t.Fatalf("history after a new conversation opened: %v", got)
	}
}

func TestCodexBell_ReplacementConversationStartsWithFirstReminderGap(t *testing.T) {
	home(t, "provider = none\n")
	f := &fake{unread: 1}
	now := bellRecordClock
	b, sch, h, _ := holdingBell(t, f, func() time.Time { return now })
	b.heldGap = 5 * time.Minute
	check := &recheckingNotifier{holdingNotifier: h, decision: codexLineSpent}
	b.s.d.Notify = check
	b.arrived("workshop.binder")
	b.fire()
	recheck := func() {
		now = now.Add(b.heldGap)
		sch.run(t, len(sch.delays())-1)
	}
	recheck() // first reminder of the first conversation
	check.decision = codexFindAgain
	recheck() // the conversation closed, and the replacement accepted a fresh line
	check.decision = codexLineSpent
	recheck()
	if h.rings != 4 {
		t.Fatalf("the replacement conversation did not get its first reminder after five minutes: %d rings", h.rings)
	}
}

func (h *holdingNotifier) Ring(_, _, _, _ string) error {
	h.rings++
	if f := h.during; f != nil {
		h.during = nil
		f()
	}
	return h.err
}
func (h *holdingNotifier) HoldsUntilRead() bool { return true }
func (h *holdingNotifier) Read(string)          { h.reads++ }

func holdingBell(t *testing.T, f *fake, now func() time.Time) (*bell, *schedule, *holdingNotifier, func() string) {
	t.Helper()
	b, sch, stderr := retryBell(t, f, now)
	h := &holdingNotifier{}
	b.s.d.Notify = h
	b.holdWarn = time.Hour
	return b, sch, h, stderr.String
}

// A SECOND ARRIVAL BEFORE THE SEAT READS QUEUES NOTHING.
//
// PLANT: in ring, never set b.queuedAt after a ring, and the second arrival
// rings again.
func TestCodexBell_OneLineUntilTheSeatReads(t *testing.T) {
	dir := home(t, "provider = none\n")
	f := &fake{unread: 1}
	b, _, h, _ := holdingBell(t, f, func() time.Time { return bellRecordClock })

	b.arrived("workshop.binder")
	b.fire()
	b.arrived("workshop.binder")
	b.fire()
	b.arrived("workshop.reeve")
	b.fire()

	if h.rings != 1 {
		t.Fatalf("three arrivals before a read queued %d lines; want 1", h.rings)
	}
	got := results(t, dir)
	if len(got) != 3 || got[0] != "1/3 rang" || got[1] != "1/3 held" || got[2] != "1/3 held" {
		t.Errorf("the record reads %v; want one ring and two held tries", got)
	}
	b.mu.Lock()
	minN := b.minuteN
	b.mu.Unlock()
	if minN != 1 {
		t.Errorf("the breaker was charged %d times; a held try is not charged", minN)
	}
	if log := delivery(t, dir); !strings.Contains(log, "bell "+seat+" held until the seat reads") {
		t.Errorf("the delivery log does not say why the bell is held: %q", log)
	}
}

// THE HOLD ENDS WHEN THE COUNT IS 0, and the next arrival queues a new line.
//
// PLANT: in again, drop the call to spent, and the arrival after the read is
// held.
func TestCodexBell_AReadEndsTheHold(t *testing.T) {
	home(t, "provider = none\n")
	f := &fake{unread: 1}
	b, sch, h, _ := holdingBell(t, f, func() time.Time { return bellRecordClock })

	b.arrived("workshop.binder")
	b.fire()
	f.mu.Lock()
	f.unread = 0
	f.mu.Unlock()
	sch.run(t, len(sch.delays())-1)
	if h.reads != 1 {
		t.Fatalf("the count reached 0 and the notifier was told %d times; want 1", h.reads)
	}
	f.mu.Lock()
	f.unread = 1
	f.mu.Unlock()
	b.arrived("workshop.binder")
	b.fire()
	if h.rings != 2 {
		t.Errorf("an arrival after the read queued %d lines in all; want 2", h.rings)
	}
}

// A HOLD NEVER EXPIRES ON A TIMER (N1), and a line that waits past the
// warning age is said once.
//
// PLANT: re-queue when the line is older than holdWarn, and rings becomes 2.
func TestCodexBell_ALongWaitWarnsOnceAndQueuesNothing(t *testing.T) {
	home(t, "provider = none\n")
	f := &fake{unread: 1}
	now := bellRecordClock
	b, sch, h, stderr := holdingBell(t, f, func() time.Time { return now })

	b.arrived("workshop.binder")
	b.fire()
	for i := 0; i < 3; i++ {
		now = now.Add(45 * time.Minute)
		sch.run(t, len(sch.delays())-1)
	}
	if h.rings != 1 {
		t.Fatalf("a line that waited over two hours was queued again: %d lines", h.rings)
	}
	if n := strings.Count(stderr(), "still not read"); n != 1 {
		t.Errorf("the long wait was said %d times; want once: %q", n, stderr())
	}
	if !tryArmed(b) {
		t.Error("a held bell stopped asking")
	}
}

// A NOTIFIER THAT DOES NOT HOLD IS UNCHANGED: each arrival rings.
func TestCodexBell_OtherListenersNeverHold(t *testing.T) {
	home(t, "provider = none\n")
	f := &fake{unread: 1}
	b, _, _ := retryBell(t, f, func() time.Time { return bellRecordClock })

	b.arrived("workshop.binder")
	b.fire()
	b.arrived("workshop.binder")
	b.fire()

	f.mu.Lock()
	n := len(f.nudged)
	f.mu.Unlock()
	if n != 2 {
		t.Errorf("two arrivals rang %d times on a listener that does not hold; want 2", n)
	}
}

// A READ WHILE THE LINE IS BEING QUEUED LEAVES NO HOLD (the Arbiter's N5).
// `codex queue` takes about a second, and a seat already awake can read in it.
//
// PLANT: set b.queuedAt after Notify.Ring returns instead of before, and the
// next arrival is held for ever.
func TestCodexBell_AReadDuringTheRingLeavesNoHold(t *testing.T) {
	home(t, "provider = none\n")
	f := &fake{unread: 1}
	b, _, h, _ := holdingBell(t, f, func() time.Time { return bellRecordClock })
	h.during = func() {
		f.mu.Lock()
		f.unread = 0
		f.mu.Unlock()
		b.spent()
	}
	b.arrived("workshop.binder")
	b.fire()
	f.mu.Lock()
	f.unread = 1
	f.mu.Unlock()
	b.arrived("workshop.binder")
	b.fire()
	if h.rings != 2 {
		t.Fatalf("after a read during the ring, the next arrival queued %d lines in all; want 2", h.rings)
	}
}

// A RING THAT FAILED LEAVES NO HOLD: nothing is queued, so the next try rings.
func TestCodexBell_AFailedRingLeavesNoHold(t *testing.T) {
	home(t, "provider = none\n")
	f := &fake{unread: 1}
	b, _, h, _ := holdingBell(t, f, func() time.Time { return bellRecordClock })
	h.err = errors.New("codex queue exit 1")
	b.arrived("workshop.binder")
	b.fire()
	h.err = nil
	b.arrived("workshop.binder")
	b.fire()
	if h.rings != 2 {
		t.Fatalf("after a failed ring the next arrival rang %d times in all; want 2", h.rings)
	}
}

// ONE BELL, ONE READ, THEN A NEW MESSAGE RINGS AGAIN (#272). This is what a
// seat does all day: a single message, the agent reads it, and nothing else
// is unread, so no retry runs to see the count at 0. The read itself must end
// the hold.
//
// PLANT: delete the call to spent() in server.read, and the third arrival
// below is held: one line in all.
func TestCodexBell_ASeatsReadEndsTheHold(t *testing.T) {
	for _, peek := range []bool{false, true} {
		dir := home(t, "provider = none\n")
		f := &fake{unread: 1}
		b, _, h, _ := holdingBell(t, f, func() time.Time { return bellRecordClock })

		b.arrived("workshop.binder")
		b.fire()
		if _, _, err := b.s.read(peek); err != nil {
			t.Fatal(err)
		}
		b.arrived("workshop.reeve")
		b.fire()
		if h.rings != 2 {
			t.Fatalf("peek=%v: a read, then a new message, queued %d lines in all; want 2. The record: %v", peek, h.rings, results(t, dir))
		}
		if h.reads != 1 {
			t.Errorf("peek=%v: the notifier was told of %d reads; want 1", peek, h.reads)
		}
	}
}
