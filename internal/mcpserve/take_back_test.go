package mcpserve

// AN OLD BELL LINE IS TAKEN BACK. An agent that reads its mail in the middle of
// a turn leaves the bell's line in Codex's queue; each such line then ran as a
// turn that found nothing.

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// takingNotifier is a codex-like notifier whose queue is a list the test sees.
type takingNotifier struct {
	mu      sync.Mutex
	pending codexState
	queue   []string
	next    int
	took    chan string
	block   chan struct{}
}

func (h *takingNotifier) Ring(_, _, _, _ string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.next++
	id := "line-" + string(rune('0'+h.next))
	h.queue = append(h.queue, id)
	h.pending = codexState{Thread: codexSeatUUID, Queued: id}
	return nil
}
func (h *takingNotifier) HoldsUntilRead() bool { return true }
func (h *takingNotifier) Read(string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pending = codexState{}
}
func (h *takingNotifier) queuedLine() codexState {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.pending
}
func (h *takingNotifier) takeBack(_ string, line codexState) {
	if h.block != nil {
		<-h.block // it has begun
		<-h.block // and may end
	}
	h.mu.Lock()
	kept := h.queue[:0:0]
	for _, id := range h.queue {
		if id != line.Queued {
			kept = append(kept, id)
		}
	}
	h.queue = kept
	h.mu.Unlock()
	h.took <- line.Queued
}
func (h *takingNotifier) lines() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return strings.Join(h.queue, " ")
}

// step lets a blocked takeBack go on by one, and fails when none has begun.
func (h *takingNotifier) step(t *testing.T) {
	t.Helper()
	select {
	case h.block <- struct{}{}:
	case <-time.After(3 * time.Second):
		t.Fatal("no line is being taken back")
	}
}

func takingBell(t *testing.T, f *fake) (*bell, *takingNotifier) {
	t.Helper()
	b, _, _ := retryBell(t, f, func() time.Time { return bellRecordClock })
	h := &takingNotifier{took: make(chan string, 9)}
	b.s.d.Notify = h
	b.holdWarn = time.Hour
	return b, h
}

func setUnread(f *fake, n int, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.unread, f.unreadErr = n, err
}

func tookLine(t *testing.T, h *takingNotifier, want string) {
	t.Helper()
	select {
	case got := <-h.took:
		if got != want {
			t.Fatalf("the line %q was taken back; want %q", got, want)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("no line was taken back; want %q", want)
	}
}

// PLANT: delete the call to takeOld in spent, and three lines wait at the end.
func TestTakeBack_ReadsInOneLongTurnLeaveNoOldLine(t *testing.T) {
	home(t, "provider = none\n")
	f := &fake{}
	b, h := takingBell(t, f)
	h.queue = []string{"a-persons-own-text"}
	for _, want := range []string{"line-1", "line-2", "line-3"} {
		setUnread(f, 1, nil)
		b.arrived("workshop.binder")
		b.fire()
		setUnread(f, 0, nil)
		if _, _, err := b.s.read(false); err != nil {
			t.Fatal(err)
		}
		tookLine(t, h, want)
	}
	if got := h.lines(); got != "a-persons-own-text" {
		t.Fatalf("the queue holds %q; want the person's text alone", got)
	}
}

// A LINE IS KEPT WHILE MAIL MAY WAIT: after a peek, after a read that missed a
// message, and when the count cannot be read.
//
// PLANT: drop the count from takeOld, and all of them take the line.
func TestTakeBack_KeepsTheLineUnlessTheCountIsZero(t *testing.T) {
	for _, tc := range []struct {
		name string
		peek bool
		n    int
		err  error
	}{{"peek", true, 1, nil}, {"missed", false, 1, nil}, {"no count", false, 0, errors.New("no answer")}} {
		t.Run(tc.name, func(t *testing.T) {
			home(t, "provider = none\n")
			f := &fake{unread: 1}
			b, h := takingBell(t, f)
			b.arrived("workshop.binder")
			b.fire()
			setUnread(f, tc.n, tc.err)
			b.takeOld(h, h.queuedLine())
			if _, _, err := b.s.read(tc.peek); err != nil {
				t.Fatal(err)
			}
			select {
			case id := <-h.took:
				t.Fatalf("%s was taken back while mail may wait", id)
			case <-time.After(100 * time.Millisecond):
			}
			if h.lines() != "line-1" {
				t.Fatalf("the queue holds %q", h.lines())
			}
		})
	}
}

// NEW MAIL WHILE THE OLD LINE IS TAKEN BACK KEEPS ITS OWN LINE, and the read does
// not wait for Codex.
func TestTakeBack_NewMailMeanwhileKeepsItsLine(t *testing.T) {
	home(t, "provider = none\n")
	f := &fake{unread: 1}
	b, h := takingBell(t, f)
	h.block = make(chan struct{})
	b.arrived("workshop.binder")
	b.fire()
	setUnread(f, 0, nil)
	read := make(chan error, 1)
	go func() { _, _, err := b.s.read(false); read <- err }()
	select {
	case err := <-read:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the read waited for Codex")
	}
	h.step(t)
	setUnread(f, 1, nil)
	b.arrived("workshop.reeve")
	b.fire()
	if h.lines() != "line-1 line-2" {
		t.Fatalf("the queue holds %q; want both lines before the old one goes", h.lines())
	}
	h.step(t)
	tookLine(t, h, "line-1")
	if h.lines() != "line-2" {
		t.Fatalf("the queue holds %q; want the new line alone", h.lines())
	}
}

// THE REAL NOTIFIER NAMES ITS OWN THREAD AND LINE, and says what came of it.
func TestTakeBack_AsksCodexForItsOwnLineOnly(t *testing.T) {
	for _, tc := range []struct{ name, reply, log string }{
		{"deleted", `{"deleted":true}`, "took back its old line own-line"},
		{"used already", `{"deleted":false}`, ""},
		{"no such call", `null`, "could not take back its old line own-line"},
		{"no answer to it", `{}`, "could not take back its old line own-line"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			proxy, observed := scriptedCodexProxy(t, map[string]string{"thread/queue/delete": tc.reply})
			n, log := codexNotifierFor(t)
			n.pending = codexState{Binary: "fake", Thread: codexSeatUUID, Queued: "own-line"}
			n.query = func(binary string, ask func(codexQueries) error) error {
				if binary != "fake" {
					t.Fatalf("asked %q", binary)
				}
				if err := proxy.initialize(); err != nil {
					return err
				}
				return ask(codexQueries{call: proxy.call})
			}
			n.takeBack(seat, n.queuedLine())
			calls := observed()
			want := `{"id":2,"method":"thread/queue/delete","params":{"queuedSubmissionId":"own-line","threadId":"` + codexSeatUUID + `"}}`
			if len(calls) != 3 || calls[2] != want {
				t.Fatalf("calls %v; want the last to be %s", calls, want)
			}
			if got := strings.Join(*log, "\n"); (tc.log == "") != (got == "") || !strings.Contains(got, tc.log) {
				t.Fatalf("logged %q; want %q", got, tc.log)
			}
		})
	}
}
