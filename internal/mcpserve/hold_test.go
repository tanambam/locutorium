//go:build !windows

package mcpserve

// Hold and ServeTools against the fake verbs. cmd/loc drives both as real
// processes; here each ending and each refusal is arranged on its own.

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	model "github.com/tdebasis/locutorium/internal/presence"
)

// anAgent is a live process to hold a seat for. end stops it and reaps it.
func anAgent(t *testing.T) (pid int, end func()) {
	t.Helper()
	c := exec.Command("/bin/sleep", "60")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	done := false
	end = func() {
		if !done {
			done = true
			_ = c.Process.Kill()
			_ = c.Wait()
		}
	}
	t.Cleanup(end)
	return c.Process.Pid, end
}

func holdDeps(f *fake, pid int) (Deps, chan os.Signal) {
	d := f.deps()
	sig := make(chan os.Signal, 1)
	d.Signals = sig
	d.Ppid = func() int { return pid }
	d.HoldCheck = 10 * time.Millisecond
	d.Stderr = io.Discard
	return d, sig
}

// holding runs Hold until it says ready, and returns what it ends with.
func holding(t *testing.T, d Deps, started func() bool) chan error {
	t.Helper()
	ready, done := make(chan struct{}), make(chan error, 1)
	go func() { done <- Hold(d, func() { close(ready) }, started) }()
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("the seat was never held: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("Hold said nothing")
	}
	return done
}

func ended(t *testing.T, done chan error) {
	t.Helper()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Hold returned %v; a seat that was held ends cleanly", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Hold did not return")
	}
	if _, err := os.Stat(model.ServerPIDFile(seat)); !os.IsNotExist(err) {
		t.Error("the pid file was left behind")
	}
}

func yes() bool { return true }

func TestHold_TheAgentsEndGivesTheSeatUp(t *testing.T) {
	home(t, "provider = none\n")
	pid, end := anAgent(t)
	f := &fake{}
	d, _ := holdDeps(f, pid)
	done := holding(t, d, yes)
	if r := heldNow(t); r == nil || r.Process.PID != pid || r.Holder != model.HolderAttend {
		t.Errorf("the row is %+v", r)
	}
	f.ready(t)
	end()
	ended(t, done)
	if len(f.unsubscribed) != 1 || !strings.Contains(strings.Join(f.unsubscribed[0], " "), "--reason clean") {
		t.Errorf("the agent ended and the seat was given up with %v", f.unsubscribed)
	}
}

// A signal ends the holder and not the agent: before it is known whether the
// agent started, and after.
func TestHold_ASignalLeavesALiveAgentsSeat(t *testing.T) {
	for name, known := range map[string]bool{"after the start": true, "before it": false} {
		t.Run(name, func(t *testing.T) {
			home(t, "provider = none\n")
			pid, _ := anAgent(t)
			f := &fake{unread: 1}
			d, sig := holdDeps(f, pid)
			never := make(chan bool)
			t.Cleanup(func() { close(never) })
			started := func() bool { return <-never }
			if known {
				started = yes
			}
			done := holding(t, d, started)
			if known {
				f.ready(t)
			}
			sig <- syscall.SIGTERM
			ended(t, done)
			leavesTheSeat(t, f)
			if heldNow(t) == nil {
				t.Error("the signal took a live agent's row")
			}
			if !known && len(f.bells()) != 0 {
				t.Errorf("a bell rang before the agent started: %v", f.bells())
			}
		})
	}
}

func TestHold_AnAgentThatNeverStartedKeepsTheQueue(t *testing.T) {
	dir := home(t, "provider = none\n")
	pid, _ := anAgent(t)
	f := &fake{unread: 1, departErr: errors.New("no medium")}
	d, _ := holdDeps(f, pid)
	ended(t, holding(t, d, func() bool { return false }))
	leavesTheSeat(t, f)
	if r := heldNow(t); r != nil {
		t.Errorf("the row stayed: %+v", r)
	}
	if len(f.departed) != 1 || len(f.bells()) != 0 {
		t.Errorf("departures %v, bells %v; want one and none", f.departed, f.bells())
	}
	if !strings.Contains(delivery(t, dir), "not announced: no medium") {
		t.Error("a departure nobody heard was not logged")
	}
}

// EACH REFUSAL ALONE. None of them says ready, and none leaves a row.
func TestHold_Refuses(t *testing.T) {
	for _, c := range []struct {
		name       string
		setup      func(t *testing.T, d *Deps)
		want       string
		subscribed int
	}{
		{"no address", func(t *testing.T, _ *Deps) { t.Setenv("LOC_LISTENER_ADDRESS", "") }, "LOC_LISTENER_ADDRESS not set", 0},
		{"a bad address", func(t *testing.T, _ *Deps) {
			t.Setenv("LOC_LISTENER_TYPE", "herdr")
			t.Setenv("LOC_LISTENER_ADDRESS", "scribe")
		}, "invalid herdr address", 0},
		{"an unknown type", func(t *testing.T, d *Deps) {
			t.Setenv("LOC_LISTENER_TYPE", "pigeon")
			d.Notify = nil
		}, "pigeon", 0},
		{"ps never works", func(t *testing.T, _ *Deps) { t.Setenv("PATH", "/nonexistent") }, "cannot read when pid", 0},
		// ps worked for the holder and then failed for the verb.
		{"the row has no start time", func(_ *testing.T, d *Deps) {
			real := d.Subscribe
			d.Subscribe = func(args []string) (*model.Registration, error) {
				r, err := real(args)
				if err != nil {
					return nil, err
				}
				r.Process.Started = ""
				return r, model.Save(r)
			}
		}, "cannot read when pid", 1},
		{"the queue could not be made", func(_ *testing.T, d *Deps) {
			real := d.Subscribe
			d.Subscribe = func(args []string) (*model.Registration, error) {
				_, _ = real(args)
				return nil, errors.New("no broker")
			}
		}, "no broker", 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			home(t, "provider = none\n")
			pid, _ := anAgent(t)
			f := &fake{}
			d, _ := holdDeps(f, pid)
			c.setup(t, &d)
			// "Never started" makes a Hold that wrongly goes on return at once.
			err := Hold(d, func() { t.Error("it said ready") }, func() bool { return false })
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("it gave %v; want %q", err, c.want)
			}
			if len(f.subscribed) != c.subscribed {
				t.Errorf("it registered %d times; want %d", len(f.subscribed), c.subscribed)
			}
			leavesTheSeat(t, f)
			if r := heldNow(t); r != nil {
				t.Errorf("a row was left behind: %+v", r)
			}
		})
	}
}

// Who may take a marked row: no runtime's own server, and another holder only
// when the agent has certainly left.
func TestHold_WhoMayTakeAMarkedRow(t *testing.T) {
	for _, c := range []struct {
		name  string
		row   func(live, gone int) model.Process
		path  string
		taken bool
	}{
		{"the agent runs", func(live, _ int) model.Process { return model.Process{PID: live, Started: model.StartedAt(live)} }, "", false},
		{"its start cannot be read", func(live, _ int) model.Process {
			return model.Process{PID: live, Started: "2001-01-01T00:00:00.000Z"}
		}, "/nonexistent", false},
		{"its id was reused", func(live, _ int) model.Process {
			return model.Process{PID: live, Started: "2001-01-01T00:00:00.000Z"}
		}, "", true},
		{"it is gone", func(_, gone int) model.Process {
			return model.Process{PID: gone, Started: "2001-01-01T00:00:00.000Z"}
		}, "", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			home(t, "provider = none\n")
			live, _ := anAgent(t)
			gone, end := anAgent(t)
			end()
			if err := model.Save(&model.Registration{Endpoint: seat, Instance: "workshop",
				Process: c.row(live, gone), Registered: model.Now(), Holder: model.HolderAttend}); err != nil {
				t.Fatal(err)
			}
			if c.path != "" {
				t.Setenv("PATH", c.path)
			}
			d := (&fake{}).deps().withDefaults()
			d.Ppid = func() int { return live }

			plain := &server{d: d}
			if err := plain.displaceOrRefuse(); err == nil || !strings.Contains(err.Error(), "loc mcp --tools") {
				t.Errorf("a runtime's own server gave %v", err)
			}
			if h, err := heldByAnother(d); err != nil || h == nil {
				t.Errorf("heldByAnother gave %v, %v; a marked row always bars", h, err)
			}
			err := (&server{d: d, holder: model.HolderAttend}).displaceOrRefuse()
			if c.taken != (err == nil) || c.taken != (heldNow(t) == nil) {
				t.Errorf("a second holder gave %v and left %+v; want taken %v", err, heldNow(t), c.taken)
			}
			if err != nil && !strings.Contains(err.Error(), "end that agent first") {
				t.Errorf("the refusal reads %q", err)
			}
		})
	}
}

func TestServeTools_HoldsNothingAndSaysWhenNobodyDoes(t *testing.T) {
	for _, held := range []bool{true, false} {
		home(t, "provider = none\n")
		pid, _ := anAgent(t)
		if held {
			if _, err := register([]string{seat, "--pid", strconv.Itoa(pid), "--holder", model.HolderAttend}); err != nil {
				t.Fatal(err)
			}
		}
		f := &fake{}
		d := f.deps()
		d.Stderr = io.Discard
		serverT, clientT := mcp.NewInMemoryTransports()
		done := make(chan error, 1)
		go func() { done <- ServeTools(context.Background(), d, serverT) }()
		sess, err := mcp.NewClient(&mcp.Implementation{Name: clientName, Version: clientVer}, nil).
			Connect(context.Background(), clientT, nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{Name: "read"})
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(toolText(t, res), "no 'loc attend' holds"); got == held {
			t.Errorf("held %v: the read tool said so %v", held, got)
		}
		stop(t, sess, done)
		if len(f.subscribed)+len(f.unsubscribed)+len(f.departed)+len(f.bells()) != 0 || (heldNow(t) != nil) != held {
			t.Errorf("held %v: the tools-only server touched the seat: %v, row %+v", held, f.calls, heldNow(t))
		}
	}
}

// A read that failed says both things: what failed, and that nobody holds the seat.
func TestServeTools_AFailedReadSaysNobodyHoldsTheSeat(t *testing.T) {
	home(t, "provider = none\n")
	d := (&fake{}).deps()
	d.Stderr = io.Discard
	d.Read = func(io.Writer, bool) error { return errors.New("no queue") }
	s := &server{d: d.withDefaults(), toolsOnly: true}
	_, _, err := s.read(false)
	if err == nil || !strings.Contains(err.Error(), "no queue") || !strings.Contains(err.Error(), "no 'loc attend' holds") {
		t.Errorf("the read gave %v", err)
	}
}
