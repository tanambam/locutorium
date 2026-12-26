package mcpserve

// OVER THE HOURLY CAP THE BELL SLOWS AND NEVER STOPS. The cap used to silence
// a seat until the clock hour turned: its mail waited, nobody was told, and the
// streak spent its tries on rings the breaker would not make.
//
// The clock is pinned and the next-try timer is the schedule's, so a case
// steps through an hour without waiting for it.

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// slowBell has made its hourly cap of rings, one message each, and the seat has
// read them all. It stands at the last of those rings, early in the hour.
func slowBell(t *testing.T, f *fake, now *time.Time) (*bell, *schedule) {
	t.Helper()
	*now = bellRecordClock.Truncate(time.Hour)
	b, sch, _ := retryBell(t, f, func() time.Time { return *now })
	for i := 0; i < defaultBreakerHour; i++ {
		*now = now.Add(11 * time.Second)
		b.arrived("")
		b.fire()
	}
	if got := len(f.bells()); got != defaultBreakerHour {
		t.Fatalf("%d rings before the cap, want %d", got, defaultBreakerHour)
	}
	return b, sch
}

// step runs the try that waits, after the delay it was scheduled for.
func step(t *testing.T, sch *schedule, now *time.Time) time.Duration {
	t.Helper()
	i := len(sch.fn) - 1
	d := sch.delay[i]
	*now = now.Add(d)
	sch.run(t, i)
	return d
}

func TestBell_TheRingAfterTheHourlyCapComesWithinFiveMinutes(t *testing.T) {
	dir := home(t, "provider = none\n")
	var now time.Time
	f := &fake{unread: 1}
	b, sch := slowBell(t, f, &now)

	last := now
	now = now.Add(20 * time.Second)
	b.arrived("")
	b.fire()
	if got := len(f.bells()); got != defaultBreakerHour {
		t.Fatalf("the ring over the cap came at once: %d rings", got)
	}
	f.unread = 4 // three more arrive while it waits
	step(t, sch, &now)
	got := f.bells()
	if len(got) != defaultBreakerHour+1 {
		t.Fatalf("%d rings; the message over the cap was not rung for", len(got))
	}
	if d := now.Sub(last); d != slowGap {
		t.Errorf("the ring came %s after the one before it, want %s", d, slowGap)
	}
	if want := "🔔 4 new → read"; got[len(got)-1] != want {
		t.Errorf("the slow bell said %q, want %q", got[len(got)-1], want)
	}
	record := results(t, dir)
	if want := []string{"1/3 slowed", "1/3 rang"}; !sameStrings(record[len(record)-2:], want) {
		t.Errorf("the record ends with %v, want %v", record[len(record)-2:], want)
	}
	if n := strings.Count(delivery(t, dir), "BELL SLOW"); n != 1 {
		t.Errorf("the slow state was announced %d times, want once in the hour", n)
	}
}

// Mail that is never read is rung for until the hour turns, past the number of
// tries that ends an ordinary streak. Then the ordinary rule is back.
func TestBell_ASlowBellNeverGivesUpBeforeTheHourTurns(t *testing.T) {
	dir := home(t, "provider = none\n")
	var now time.Time
	f := &fake{unread: 2}
	b, sch := slowBell(t, f, &now)
	turn := now.Truncate(time.Hour).Add(time.Hour)
	b.arrived("")
	b.fire()

	at := []time.Time{now}
	for now.Before(turn) {
		before := len(f.bells())
		step(t, sch, &now)
		if len(f.bells()) > before {
			at = append(at, now)
		}
	}
	// The ring at the turn belongs to the new hour.
	slow := at[1 : len(at)-1]
	if len(slow) != 9 {
		t.Errorf("%d slow rings in the 49 minutes that were left, want 9", len(slow))
	}
	for i := 1; i <= len(slow); i++ {
		if d := at[i].Sub(at[i-1]); d < slowGap {
			t.Errorf("two slow rings are %s apart, want at least %s", d, slowGap)
		}
	}
	if !at[len(at)-1].Equal(turn) {
		t.Errorf("the first ring of the new hour came at %s, want %s", at[len(at)-1], turn)
	}
	if got := strings.Join(results(t, dir), " "); strings.Contains(got, "gave-up") {
		t.Error("the bell gave up inside the slow state")
	}
	if d := step(t, sch, &now); d != testGap {
		t.Errorf("after the turn the next try waited %s, want the ordinary %s", d, testGap)
	}
	step(t, sch, &now)
	record := results(t, dir)
	want := []string{"1/3 rang", "2/3 rang", "3/3 rang", "gave-up/3 rang=3 last=rang"}
	if tail := record[len(record)-4:]; !sameStrings(tail, want) {
		t.Errorf("after the turn the record holds %v, want %v", tail, want)
	}
}

func TestBell_ASlowBellRingsNothingForAnEmptyQueue(t *testing.T) {
	home(t, "provider = none\n")
	var now time.Time
	f := &fake{unread: 1}
	b, sch := slowBell(t, f, &now)
	b.arrived("")
	b.fire()
	f.unread = 0
	step(t, sch, &now)
	if got := len(f.bells()); got != defaultBreakerHour {
		t.Errorf("%d rings; a queue that was read needs none over the cap", got)
	}
	if tryArmed(b) {
		t.Error("a try still waits for an empty queue")
	}
}

// New mail does not put the slow ring off: a seat that gets a message every
// minute is still rung once in five.
func TestBell_ArrivalsDoNotPutTheSlowRingOff(t *testing.T) {
	home(t, "provider = none\n")
	var now time.Time
	f := &fake{unread: 1}
	b, sch := slowBell(t, f, &now)
	last := now
	for i := 0; i < 4; i++ {
		now = now.Add(time.Minute)
		b.arrived("")
		b.fire()
	}
	step(t, sch, &now)
	if got := len(f.bells()); got != defaultBreakerHour+1 {
		t.Fatalf("%d rings, want one over the cap", got)
	}
	if d := now.Sub(last); d != slowGap {
		t.Errorf("the slow ring came after %s, want %s", d, slowGap)
	}
}

// A ring that a busy pane refused, or that the courier skipped, reached nobody.
// It is charged nothing, spends no try, and is asked again at the ordinary gap.
func TestBell_ARefusedOrSkippedSlowRingIsAskedAgainSoon(t *testing.T) {
	for _, err := range []error{busy("the pane is in copy mode"), errCourierSkipped} {
		t.Run(fmt.Sprint(err), func(t *testing.T) {
			home(t, "provider = none\n")
			var now time.Time
			f := &fake{unread: 1}
			b, sch := slowBell(t, f, &now)
			b.arrived("")
			b.fire()
			f.nudgeErr = err
			step(t, sch, &now)
			for i := 0; i < testTries+1; i++ {
				if d := step(t, sch, &now); d != testGap {
					t.Fatalf("asked again after %s, want %s", d, testGap)
				}
			}
			if b.hourN != defaultBreakerHour || b.tries != 0 {
				t.Errorf("charged %d rings and %d tries, want %d and 0", b.hourN, b.tries, defaultBreakerHour)
			}
			f.nudgeErr = nil
			before := len(f.bells())
			step(t, sch, &now)
			if got := len(f.bells()); got != before+1 {
				t.Error("the ring did not come once the seat could take it")
			}
		})
	}
}
