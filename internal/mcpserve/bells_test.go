//go:build !windows

package mcpserve

// The `bells` listener over a real socket. cmd/loc drives it as processes.

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	model "github.com/tdebasis/locutorium/internal/presence"
)

// shortHome is a scratch home whose socket path fits: t.TempDir carries the
// case's name and passes the limit on macOS.
func shortHome(t *testing.T) string {
	t.Helper()
	home(t, "provider = none\n")
	dir, err := os.MkdirTemp("/tmp", "loc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if err := os.WriteFile(filepath.Join(dir, "config"), []byte("provider = none\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LOC_HOME", dir)
	t.Setenv("LOC_LISTENER_TYPE", ListenerBells)
	return dir
}

// heardLines collects what `loc bells` prints.
type heardLines struct {
	mu sync.Mutex
	b  strings.Builder
}

func (h *heardLines) Write(p []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.b.Write(p)
}

func (h *heardLines) String() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.b.String()
}

func soon(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("never happened: %s", what)
		}
	}
}

// listen runs Bells for the seat and waits until the holder knows it.
func listen(t *testing.T) (*heardLines, chan error) {
	t.Helper()
	h, done := &heardLines{}, make(chan error, 1)
	go func() { done <- Bells(seat, h) }()
	soon(t, "loc bells is heard", func() bool { yes, err := BellsHeard(seat); return err == nil && yes })
	return h, done
}

func endsWith(t *testing.T, done chan error, want string) {
	t.Helper()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("loc bells ended with %v; want %q", err, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("loc bells hangs; want it to end with %q", want)
	}
}

func opened(t *testing.T, joined func()) *bellsNotifier {
	t.Helper()
	n := &bellsNotifier{log: func(string) {}}
	if err := n.open(seat, joined); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.close)
	return n
}

func TestBells_ALineReachesWhoeverListens(t *testing.T) {
	shortHome(t)
	joined := make(chan struct{}, 4)
	n := opened(t, func() { joined <- struct{}{} })

	// NOBODY LISTENS: busy, so the breaker gives the charge back.
	if err := n.Ring(seat, "", "🔔 early", ""); !errors.Is(err, ErrBusy) {
		t.Errorf("a ring with nobody listening gave %v; want ErrBusy", err)
	}
	if yes, err := BellsHeard(seat); err != nil || yes {
		t.Errorf("heard %v, %v with nobody listening", yes, err)
	}

	h, done := listen(t)
	select {
	case <-joined:
	case <-time.After(5 * time.Second):
		t.Fatal("the bell was never told that somebody listens")
	}
	if err := n.Ring(seat, "", "🔔 1 new from alice → read", ""); err != nil {
		t.Fatal(err)
	}
	soon(t, "the line is printed", func() bool { return strings.HasSuffix(h.String(), "\n🔔 1 new from alice → read\n") })
	if strings.Contains(h.String(), "early") {
		t.Errorf("a refused bell was printed later: %q", h)
	}

	// Asking took nobody's place.
	select {
	case err := <-done:
		t.Fatalf("a question ended the listener: %v", err)
	default:
	}
	n.close()
	endsWith(t, done, "the seat was given up")
	if _, err := os.Lstat(BellsSocket(seat)); !os.IsNotExist(err) {
		t.Errorf("the socket was left behind: %v", err)
	}
}

func TestBells_TheNewestListenerWins(t *testing.T) {
	shortHome(t)
	n := opened(t, func() {})
	old, oldDone := listen(t)
	h, done := &heardLines{}, make(chan error, 1)
	go func() { done <- Bells(seat, h) }()
	endsWith(t, oldDone, "do not start this one again")
	if err := n.Ring(seat, "", "🔔 one", ""); err != nil {
		t.Fatalf("the old listener's end took the new one's place: %v", err)
	}
	soon(t, "the new one prints", func() bool { return strings.Contains(h.String(), "🔔 one") })
	if strings.Contains(old.String(), "🔔") {
		t.Errorf("the old one printed %q", old)
	}
}

func TestBells_AListenerThatIsGoneIsNotRung(t *testing.T) {
	shortHome(t)
	n := opened(t, func() {})
	c, err := net.Dial("unix", BellsSocket(seat))
	if err != nil {
		t.Fatal(err)
	}
	_ = send(c, bellsListen)
	soon(t, "it listens", func() bool { yes, _ := BellsHeard(seat); return yes })
	_ = c.Close()
	soon(t, "it is forgotten", func() bool { yes, err := BellsHeard(seat); return err == nil && !yes })
	if err := n.Ring(seat, "", "🔔 one", ""); !errors.Is(err, ErrBusy) {
		t.Errorf("a ring after the listener left gave %v; want ErrBusy", err)
	}
}

// A holder that is killed says nothing. Its end is still the listener's end.
func TestBells_EndsWhenTheHolderDies(t *testing.T) {
	shortHome(t)
	n := opened(t, func() {})
	_, done := listen(t)
	n.mu.Lock()
	_ = n.listener.Close()
	n.mu.Unlock()
	endsWith(t, done, "the process that holds the seat is gone")
}

func TestBells_TheSocketIsPrivateAndAStaleOneIsReplaced(t *testing.T) {
	shortHome(t)
	if err := os.MkdirAll(filepath.Dir(BellsSocket(seat)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(BellsSocket(seat), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	first := opened(t, func() {})
	info, err := os.Lstat(BellsSocket(seat))
	if err != nil || info.Mode().Perm() != 0o600 || info.Mode()&os.ModeSocket == 0 {
		t.Fatalf("the socket is %v, %v; want a socket with mode 0600", info, err)
	}
	// The first holder's end must not take a later holder's socket with it.
	opened(t, func() {})
	first.close()
	if _, err := BellsHeard(seat); err != nil {
		t.Errorf("the first holder removed the second one's socket: %v", err)
	}
}

func TestBells_APathTooLongIsRefusedBeforeTheSeatIsHeld(t *testing.T) {
	shortHome(t)
	t.Setenv("LOC_HOME", filepath.Join(os.Getenv("LOC_HOME"), strings.Repeat("x", maxSocketPath)))
	pid, _ := anAgent(t)
	f := &fake{}
	d, _ := holdDeps(f, pid)
	done := make(chan error, 1)
	go func() { done <- Hold(d, func() { t.Error("ready was said") }, yes) }()
	endsWith(t, done, "shorter LOC_HOME")
	if len(f.subscribed) != 0 {
		t.Error("the seat was registered")
	}
}

// THE WHOLE BELL: mail that waited rings when somebody begins to listen, and a
// later arrival rings too.
func TestBells_MailThatWaitedRingsWhenSomebodyListens(t *testing.T) {
	dir := shortHome(t)
	pid, _ := anAgent(t)
	f := &fake{unread: 2}
	d, sig := holdDeps(f, pid)
	d.Notify = nil                                      // the real one, from LOC_LISTENER_TYPE
	d.Now = func() time.Time { return bellRecordClock } // the day results reads
	done := holding(t, d, yes)
	soon(t, "the first try is refused", func() bool { r := results(t, dir); return len(r) == 1 && r[0] == "1/3 refused" })

	h, bellsDone := listen(t)
	soon(t, "the waiting mail rings", func() bool { return strings.Contains(h.String(), "🔔 2 new") })

	sig <- os.Interrupt
	ended(t, done)
	endsWith(t, bellsDone, "the seat was given up")
}

// A LISTENER THAT COMES WHILE THE BROKER IS AWAY PROVES NOTHING ABOUT THE
// WATCH. The cut stands, so no later ring names a sender it cannot know.
//
// PLANT: call backlog instead of heard, and both fields change.
func TestBells_AListenerDoesNotEndACut(t *testing.T) {
	home(t, "provider = none\n")
	f := &fake{unread: 1}
	b, _, _ := retryBell(t, f, nil)
	b.arrived("house.alice")
	b.disconnected()
	b.heard()
	b.mu.Lock()
	cut, back := b.cut, b.back
	b.mu.Unlock()
	if !cut || back {
		t.Errorf("cut %v, back %v after a listener came; want true, false", cut, back)
	}
	rung := f.bells()
	if len(rung) != 1 || strings.Contains(rung[0], "alice") {
		t.Errorf("rang %q; want one bell that names nobody", rung)
	}
	// An empty queue, or a count that cannot be read, rings nothing.
	f.unread = 0
	b.heard()
	f.unread, f.unreadErr = 3, errors.New("away")
	b.heard()
	if got := len(f.bells()); got != 1 {
		t.Errorf("%d bells; want still 1", got)
	}
}

// The same through the wiring: what startBell gives the socket to call.
//
// PLANT: hand n.open b.backlog, and the cut is gone.
func TestBells_TheSocketCallsHeardAndNotBacklog(t *testing.T) {
	shortHome(t)
	f := &fake{}
	d := f.deps()
	d.Stderr = io.Discard
	s := &server{d: d.withDefaults()}
	s.d.Notify = &bellsNotifier{log: func(string) {}}
	stopBell := s.startBell()
	t.Cleanup(stopBell)
	f.mu.Lock()
	f.unread = 1
	f.mu.Unlock()
	s.b.disconnected()
	h, _ := listen(t)
	soon(t, "the waiting mail rings", func() bool { return strings.Contains(h.String(), "🔔 1 new") })
	s.b.mu.Lock()
	defer s.b.mu.Unlock()
	if !s.b.cut || s.b.back {
		t.Errorf("cut %v, back %v after a listener came; want true, false", s.b.cut, s.b.back)
	}
}

// With no holder the reason tells the agent to stop trying.
func TestBells_WithNoHolderItSaysNotToStartAgain(t *testing.T) {
	shortHome(t)
	done := make(chan error, 1)
	go func() { done <- Bells(seat, io.Discard) }()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "do not start this again until the seat is held") {
			t.Errorf("got %v", err)
		}
	case <-time.After(bellsConnectWait + 5*time.Second):
		t.Fatal("loc bells hangs with no holder")
	}
}

// THE AGENT IS TOLD, because it is the only one who can start the command.
func TestBells_ReadSaysWhenNobodyListens(t *testing.T) {
	shortHome(t)
	if err := model.Save(&model.Registration{
		Endpoint: seat, Instance: model.Instance(seat),
		Agent:   model.Agent{Type: ListenerBells, Version: clientVer},
		Process: model.Process{PID: os.Getpid(), Started: model.StartedAt(os.Getpid())},
		Holder:  model.HolderAttend,
	}); err != nil {
		t.Fatal(err)
	}
	d := (&fake{}).deps()
	d.Stderr = io.Discard
	s := &server{d: d.withDefaults(), toolsOnly: true}
	said := func() bool {
		res, _, err := s.read(true)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Contains(fmt.Sprint(toolText(t, res)), "nobody runs 'loc bells'")
	}
	opened(t, func() {})
	if !said() {
		t.Error("nobody listens and the read does not say so")
	}
	listen(t)
	if said() {
		t.Error("somebody listens and the read says nobody does")
	}
}
