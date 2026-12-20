//go:build !windows

package main

// `loc attend` through real processes, because processes are the subject: who
// the seat names, whose child the holder is, and what is left when one of them
// ends. The agent is a shell. The broker is the harness's own.

import (
	"context"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tdebasis/locutorium/internal/loctest"
	model "github.com/tdebasis/locutorium/internal/presence"
)

// attended starts `loc attend` around a shell running script and returns the
// launched process, which becomes the shell. It is ended with the case.
func attended(t *testing.T, bin, script string) *osexec.Cmd {
	t.Helper()
	t.Setenv("LOC_IDENTITY", e1)
	cmd := osexec.Command(bin, "attend", "--", "/bin/sh", "-c", script)
	var errOut strings.Builder
	cmd.Stderr = &errOut
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start loc attend: %v", err)
	}
	t.Cleanup(func() { endAgent(cmd); seatGone(t) })
	if !waitFor(attendWait, func() bool { return registration(t, e1) != nil }) {
		t.Fatalf("no seat was held; stderr: %s", errOut.String())
	}
	// The row comes before the queue. The holder names itself after both.
	if !waitFor(attendWait, func() bool { _, err := os.Stat(mcpPIDPath(os.Getenv("LOC_HOME"), e1)); return err == nil }) {
		t.Fatalf("the holder never finished registering; stderr: %s", errOut.String())
	}
	return cmd
}

// endAgent ends the agent and takes its status, as a parent does. A process
// nobody waited for still exists to the kernel.
func endAgent(cmd *osexec.Cmd) {
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
}

func seatGone(t *testing.T) bool {
	t.Helper()
	return waitFor(3*time.Second, func() bool { return registration(t, e1) == nil })
}

func parentOf(t *testing.T, pid int) int {
	t.Helper()
	out, err := osexec.Command("/bin/ps", "-o", "ppid=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		t.Fatalf("ask for the parent of %d: %v", pid, err)
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		t.Fatalf("the parent of %d reads %q", pid, out)
	}
	return n
}

func mailTo(t *testing.T, p *presence, body string) {
	t.Helper()
	p.as(t, "host")
	if code := run([]string{"send", e1, body}, os.Stdout, os.Stderr); code != 0 {
		t.Fatalf("the send was refused with %d; the seat should be held", code)
	}
	p.as(t, e1)
}

func queued(t *testing.T) int {
	t.Helper()
	var out strings.Builder
	if code := run([]string{"unread", e1}, &out, os.Stderr); code != 0 {
		return -1
	}
	n, err := strconv.Atoi(strings.TrimSpace(out.String()))
	if err != nil {
		return -1
	}
	return n
}

// #260. THE RUNTIME STARTS AND ENDS ITS SERVER THREE TIMES, as one does that
// replaces its servers while the session runs. The seat, the queue and the mail stay, and
// the bell rings while no server runs at all.
func TestAttend_TheSeatOutlivesTheRuntimesServers(t *testing.T) {
	bin := buildLoc(t)
	p := newPresence(t)
	tune(t, p.home, "wake_window_seconds = 1")
	spool := bellSpool(t, p.home)

	cmd := attended(t, bin, "exec sleep 60")
	reg := registration(t, e1)
	if reg.Process.PID != cmd.Process.Pid {
		t.Errorf("the seat names pid %d; the agent is %d", reg.Process.PID, cmd.Process.Pid)
	}
	if got := model.StartedAt(cmd.Process.Pid); got != reg.Process.Started {
		t.Errorf("the seat was registered as started %q; the agent reads %q", reg.Process.Started, got)
	}
	if reg.Holder != model.HolderAttend {
		t.Errorf("the row's holder is %q; want %q", reg.Holder, model.HolderAttend)
	}
	holder := servingPID(t, p.home, e1)

	mailTo(t, p, "are you there")
	if !waitFor(6*time.Second, func() bool { return len(bells(t, spool)) == 1 }) {
		t.Fatalf("no bell rang with no server running; bells: %q", bells(t, spool))
	}

	for i := range 3 {
		srv := osexec.Command(bin, "mcp", "--tools")
		srv.Env = append(os.Environ(), "LOC_LISTENER_TYPE=", "LOC_LISTENER_ADDRESS=")
		client := mcp.NewClient(&mcp.Implementation{Name: testClientName, Version: testClientVersion}, nil)
		sess, err := client.Connect(context.Background(), &mcp.CommandTransport{Command: srv}, nil)
		if err != nil {
			t.Fatalf("server %d: connect: %v", i+1, err)
		}
		res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{Name: "read", Arguments: map[string]any{"peek": true}})
		if err != nil || res.IsError {
			t.Fatalf("server %d: read: %v %+v", i+1, err, res)
		}
		if got := res.Content[0].(*mcp.TextContent).Text; !strings.Contains(got, "are you there") || strings.Contains(got, "no 'loc attend'") {
			t.Errorf("server %d: the read tool said:\n%s", i+1, got)
		}
		_ = sess.Close()
		if now := registration(t, e1); now == nil || *now != *withDisplay(reg, now) {
			t.Fatalf("server %d changed the seat's row: %+v", i+1, now)
		}
		if n := queued(t); n != 1 {
			t.Fatalf("after server %d the queue holds %d; want the 1 message", i+1, n)
		}
		if got := servingPID(t, p.home, e1); got != holder {
			t.Errorf("server %d left the pid file naming %d; the holder is %d", i+1, got, holder)
		}
	}

	// ── the agent ends, and the seat goes with it ──
	endAgent(cmd)
	if !seatGone(t) {
		t.Fatal("the agent ended and its seat was still held three seconds later")
	}
	if !waitFor(2*time.Second, func() bool { return !alive(holder) }) {
		t.Error("the holder outlived the seat it held")
	}
	if n := queued(t); n != -1 {
		t.Errorf("the seat was given up and its queue still answers %d", n)
	}
	if _, err := os.Stat(mcpPIDPath(p.home, e1)); !os.IsNotExist(err) {
		t.Error("the holder left its pid file behind")
	}
}

// withDisplay compares two rows by value: Display is a pointer, and reading a
// row twice gives two of them.
func withDisplay(want, got *model.Registration) *model.Registration {
	c := *want
	if want.Display != nil && got.Display != nil && *want.Display == *got.Display {
		c.Display = got.Display
	}
	return &c
}

// THE HOLDER IS NOBODY'S CHILD BUT THE SYSTEM'S, and has a session of its own,
// so neither an agent that ends its own children nor a Ctrl-C in its terminal
// reaches it.
func TestAttend_TheHolderIsOutOfTheAgentsReach(t *testing.T) {
	bin := buildLoc(t)
	p := newPresence(t)
	dir := t.TempDir()
	// The agent survives the interrupt, as an agent with a prompt does.
	cmd := attended(t, bin, "trap ': > "+dir+"/int' INT; : > "+dir+"/up; while :; do sleep 0.1; done")
	holder := servingPID(t, p.home, e1)
	if !waitFor(5*time.Second, func() bool { _, err := os.Stat(dir + "/up"); return err == nil }) {
		t.Fatal("the agent never ran")
	}

	if got := parentOf(t, holder); got != 1 {
		t.Errorf("the holder's parent is %d; want 1. The agent is %d", got, cmd.Process.Pid)
	}
	// To the whole group, as a terminal sends it.
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	if !waitFor(5*time.Second, func() bool { _, err := os.Stat(dir + "/int"); return err == nil }) {
		t.Fatal("the agent never saw the interrupt; the case proves nothing")
	}
	time.Sleep(1500 * time.Millisecond) // past one check of the holder's
	if !alive(holder) || registration(t, e1) == nil {
		t.Fatal("an interrupt in the agent's terminal took the seat")
	}

	// The agent takes its whole group with it.
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	_ = cmd.Wait()
	if !seatGone(t) {
		t.Error("the agent ended its own group and the seat stayed")
	}
}

// WHAT THE AGENT IS HANDED: its own exit code, and the broken-pipe signal as a
// shell would have left it. This tool ignores that signal, and an ignored
// signal would pass to the agent and to everything it starts.
func TestAttend_TheAgentIsStartedAsAShellWouldStartIt(t *testing.T) {
	bin := buildLoc(t)
	newPresence(t)
	t.Setenv("LOC_IDENTITY", e1)
	perl, err := osexec.LookPath("perl")
	if err != nil {
		t.Skip("no perl to read a signal's disposition with")
	}
	out, err := osexec.Command(bin, "attend", "--", perl, "-e",
		`print defined $SIG{PIPE} ? $SIG{PIPE} : "default"; exit 7`).CombinedOutput()
	var ee *osexec.ExitError
	if !asExit(err, &ee) || ee.ExitCode() != 7 {
		t.Errorf("the agent exited 7; `loc attend` gave %v: %s", err, out)
	}
	if string(out) != "default" {
		t.Errorf("the agent reads the broken-pipe signal as %q; want default", out)
	}
	if !seatGone(t) {
		t.Error("the agent ended and the seat stayed")
	}
}

func asExit(err error, into **osexec.ExitError) bool {
	ee, ok := err.(*osexec.ExitError)
	*into = ee
	return ok
}

// WHEN THE SEAT CANNOT BE HELD THE AGENT IS NOT STARTED, and the reason is on
// the terminal.
func TestAttend_StartsNoAgentWithoutItsSeat(t *testing.T) {
	bin := buildLoc(t)
	for _, c := range []struct {
		name  string
		setup func(t *testing.T, p *presence)
		cmd   string
		want  string
	}{
		{"held by a live process", func(t *testing.T, p *presence) {
			if err := subscribeVerb([]string{e1, "--pid", strconv.Itoa(os.Getpid()), "--type", "none", "--version", "1"}); err != nil {
				t.Fatal(err)
			}
		}, "touch", "is held by a LIVE process, pid " + strconv.Itoa(os.Getpid())},
		{"held by another loc attend", func(t *testing.T, p *presence) {
			if err := subscribeVerb([]string{e1, "--pid", strconv.Itoa(os.Getpid()), "--type", "none", "--version", "1", "--holder", "attend"}); err != nil {
				t.Fatal(err)
			}
		}, "touch", "is held by 'loc attend', for pid " + strconv.Itoa(os.Getpid())},
		{"no broker", func(t *testing.T, p *presence) {
			loctest.Write(t, filepath.Join(p.home, "config"), "provider = nats\nnats_url = "+loctest.ClosedPort(t)+"\n")
		}, "touch", "loc: "},
		{"no listener address", func(t *testing.T, p *presence) { t.Setenv("LOC_LISTENER_ADDRESS", "") },
			"touch", "LOC_LISTENER_ADDRESS not set"},
		{"no such command", func(*testing.T, *presence) {}, "no-such-agent-here", "cannot start the agent"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := newPresence(t)
			p.as(t, e1)
			c.setup(t, p)
			before := registration(t, e1)
			ran := filepath.Join(t.TempDir(), "ran")
			out, err := osexec.Command(bin, "attend", "--", c.cmd, ran).CombinedOutput()
			var ee *osexec.ExitError
			if !asExit(err, &ee) || ee.ExitCode() != 1 {
				t.Errorf("exit %v; want 1", err)
			}
			if !strings.Contains(string(out), c.want) {
				t.Errorf("it said %q; want %q", out, c.want)
			}
			if _, err := os.Stat(ran); err == nil {
				t.Error("the agent was started without its seat")
			}
			after := registration(t, e1)
			if (before == nil) != (after == nil) || (before != nil && before.Registered != after.Registered) {
				t.Errorf("the refused start changed the seat: %+v, then %+v", before, after)
			}
		})
	}
}

// THE ONE FORGOTTEN WORD. `loc mcp` without --tools, for a seat `loc attend`
// holds, must not take it: the server's end would delete the queue. Both ways
// it could are here: the registered process is the server's own parent, and
// its start time cannot be read, as inside a sandbox with no ps.
func TestAttend_APlainServerNeverTakesTheSeat(t *testing.T) {
	bin := buildLoc(t)
	for _, c := range []struct{ name, path string }{
		{"its parent is the registered process", os.Getenv("PATH")},
		{"and ps cannot run", "/nonexistent"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := newPresence(t)
			p.as(t, e1)
			if err := subscribeVerb([]string{e1, "--pid", strconv.Itoa(os.Getpid()), "--type", "none", "--version", "1", "--holder", "attend"}); err != nil {
				t.Fatal(err)
			}
			mailTo(t, p, "keep me")
			srv := osexec.Command(bin, "mcp")
			srv.Env = append(os.Environ(), "PATH="+c.path)
			srv.Stdin = strings.NewReader("")
			out, err := srv.CombinedOutput()
			if err == nil || !strings.Contains(string(out), "loc mcp --tools") {
				t.Errorf("the plain server gave %v and said %q; want a refusal that names --tools", err, out)
			}
			if registration(t, e1) == nil || queued(t) != 1 {
				t.Errorf("the plain server took the seat: row %+v, queue %d", registration(t, e1), queued(t))
			}
		})
	}
}

// A TOOLS-ONLY SERVER WITH NO HOLDER SAYS SO in the read tool's answer.
func TestAttend_ToolsWithNoHolderSaySo(t *testing.T) {
	bin := buildLoc(t)
	p := newPresence(t)
	p.as(t, e1)
	if err := subscribeVerb([]string{e1, "--pid", strconv.Itoa(os.Getpid()), "--type", "none", "--version", "1"}); err != nil {
		t.Fatal(err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: testClientName, Version: testClientVersion}, nil)
	sess, err := client.Connect(context.Background(), &mcp.CommandTransport{Command: osexec.Command(bin, "mcp", "--tools")}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{Name: "read"})
	if err != nil {
		t.Fatal(err)
	}
	if got := res.Content[0].(*mcp.TextContent).Text; !strings.Contains(got, "no 'loc attend' holds '"+e1+"'") {
		t.Errorf("the read tool did not say that nothing holds the seat:\n%s", got)
	}
}

// A HOLDER THAT NEVER ANSWERS DOES NOT HANG THE TERMINAL.
func TestAttend_TheWaitForTheHolderEnds(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	if err := awaitHolder(r, 50*time.Millisecond); err == nil || !strings.Contains(err.Error(), "was not held within") {
		t.Errorf("awaitHolder gave %v", err)
	}
	r2, w2, _ := os.Pipe()
	defer r2.Close()
	_ = w2.Close()
	if err := awaitHolder(r2, time.Second); err == nil || !strings.Contains(err.Error(), "ended without an answer") {
		t.Errorf("a holder that died gave %v", err)
	}
}

// kept leaves the seat as a crash does: no row, and one message in the queue.
func kept(t *testing.T, p *presence) {
	t.Helper()
	p.as(t, e1)
	if err := subscribeVerb([]string{e1, "--pid", strconv.Itoa(os.Getpid()), "--type", "none", "--version", "1"}); err != nil {
		t.Fatal(err)
	}
	mailTo(t, p, "from before")
	if err := model.Remove(e1); err != nil {
		t.Fatal(err)
	}
}

// ENDING THE HOLDER IS NOT ENDING THE AGENT. A plain kill stops the bell; the
// seat and the mail are the agent's, and it still runs.
func TestAttend_AKilledHolderLeavesTheAgentsMail(t *testing.T) {
	bin := buildLoc(t)
	p := newPresence(t)
	attended(t, bin, "exec sleep 60")
	mailTo(t, p, "keep me")
	holder := servingPID(t, p.home, e1)
	if err := syscall.Kill(holder, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if !waitFor(5*time.Second, func() bool { return !alive(holder) }) {
		t.Fatal("the holder did not end")
	}
	if registration(t, e1) == nil || queued(t) != 1 {
		t.Errorf("ending the holder took the seat: row %+v, queue %d", registration(t, e1), queued(t))
	}
	if _, err := os.Stat(mcpPIDPath(p.home, e1)); !os.IsNotExist(err) {
		t.Error("the ended holder left its pid file behind")
	}
}

// AN AGENT THAT NEVER STARTED COSTS NO MAIL: a command the kernel will not run,
// and a `loc attend` that ended before the holder was ready.
func TestAttend_AnAgentThatNeverStartedCostsNoMail(t *testing.T) {
	bin := buildLoc(t)
	after := func(t *testing.T) {
		t.Helper()
		if !seatGone(t) {
			t.Error("the row stayed for an agent that never ran")
		}
		time.Sleep(300 * time.Millisecond) // a queue that goes, goes after the row
		if n := queued(t); n != 1 {
			t.Errorf("the queue holds %d; want the 1 message from before", n)
		}
	}
	t.Run("it cannot be run", func(t *testing.T) {
		p := newPresence(t)
		kept(t, p)
		bad := filepath.Join(t.TempDir(), "agent")
		loctest.Write(t, bad, "\x00\x01 not a program")
		if err := os.Chmod(bad, 0o700); err != nil {
			t.Fatal(err)
		}
		out, err := osexec.Command(bin, "attend", "--", bad).CombinedOutput()
		if err == nil || !strings.Contains(string(out), "cannot start the agent") {
			t.Errorf("gave %v and said %q", err, out)
		}
		after(t)
	})
	t.Run("loc attend ended first", func(t *testing.T) {
		p := newPresence(t)
		kept(t, p)
		gone := osexec.Command("/bin/sleep", "60")
		if err := gone.Start(); err != nil {
			t.Fatal(err)
		}
		defer endAgent(gone)
		readyR, readyW, _ := os.Pipe()
		startR, startW, _ := os.Pipe()
		h := osexec.Command(bin, "attend", holdFlag, pidFlag, strconv.Itoa(gone.Process.Pid))
		h.ExtraFiles = []*os.File{readyW, startR}
		if err := h.Start(); err != nil {
			t.Fatal(err)
		}
		_, _ = readyW.Close(), startR.Close()
		if err := awaitHolder(readyR, attendWait); err != nil {
			t.Fatal(err)
		}
		endAgent(gone)
		_ = startW.Close() // and nothing was written
		_ = h.Wait()
		after(t)
	})
}

// fakePs puts a ps first on PATH that fails the first n times.
func fakePs(t *testing.T, n int) {
	t.Helper()
	dir := t.TempDir()
	loctest.Write(t, filepath.Join(dir, "ps"), `#!/bin/sh
echo x >> `+dir+`/calls
[ $(wc -l < `+dir+`/calls) -le `+strconv.Itoa(n)+` ] && exit 1
exec /bin/ps "$@"
`)
	if err := os.Chmod(filepath.Join(dir, "ps"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// A SEAT WITH NO START TIME READS AS DEAD, so nothing could be sent to it. One
// failed ps is asked again; a ps that never works starts no agent.
func TestAttend_ReadsTheStartTimeOrStartsNothing(t *testing.T) {
	bin := buildLoc(t)
	t.Run("ps fails twice", func(t *testing.T) {
		p := newPresence(t)
		fakePs(t, 2)
		attended(t, bin, "exec sleep 60")
		if registration(t, e1).Process.Started == "" {
			t.Fatal("the seat was registered with no start time")
		}
		mailTo(t, p, "are you there")
	})
	t.Run("ps never works", func(t *testing.T) {
		p := newPresence(t)
		kept(t, p)
		fakePs(t, 1000000)
		ran := filepath.Join(t.TempDir(), "ran")
		out, err := osexec.Command(bin, "attend", "--", "/usr/bin/touch", ran).CombinedOutput()
		if err == nil || !strings.Contains(string(out), "cannot read when pid") {
			t.Errorf("gave %v and said %q", err, out)
		}
		if _, err := os.Stat(ran); err == nil {
			t.Error("the agent was started")
		}
		if registration(t, e1) != nil || queued(t) != 1 {
			t.Errorf("row %+v, queue %d; want no row and the 1 message", registration(t, e1), queued(t))
		}
	})
}

// AFTER A POWER CUT the row's process id can belong to a stranger. The seat's
// own agent takes it back at once, with the mail; a plain server still may not.
func TestAttend_TakesASeatWhoseIdWasReused(t *testing.T) {
	bin := buildLoc(t)
	p := newPresence(t)
	kept(t, p)
	if err := model.Save(&model.Registration{
		Endpoint: e1, Instance: model.Instance(e1), Agent: model.Agent{Type: "none", Version: "1"},
		Process:    model.Process{PID: os.Getpid(), Started: "2001-01-01T00:00:00.000Z"},
		Registered: model.Now(), Holder: model.HolderAttend,
	}); err != nil {
		t.Fatal(err)
	}
	if out, err := osexec.Command(bin, "mcp").CombinedOutput(); err == nil || !strings.Contains(string(out), "loc mcp --tools") {
		t.Errorf("a plain server gave %v and said %q", err, out)
	}
	cmd := osexec.Command(bin, "attend", "--", "/bin/sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { endAgent(cmd); seatGone(t) })
	if !waitFor(attendWait, func() bool { r := registration(t, e1); return r != nil && r.Process.PID == cmd.Process.Pid }) {
		t.Fatalf("the seat was not taken: %+v", registration(t, e1))
	}
	if n := queued(t); n != 1 {
		t.Errorf("the queue holds %d; want the 1 message from before", n)
	}
}

// THE FIRST RING COMES AFTER THE AGENT. Mail kept from before a crash rings at
// once, and here the bell program takes longer than `loc attend` waits. The
// fake tmux writes down what is running at each call, then takes its time.
func TestAttend_NoBellBeforeTheAgent(t *testing.T) {
	bin := buildLoc(t)
	p := newPresence(t)
	kept(t, p)
	dir := t.TempDir()
	loctest.Write(t, filepath.Join(dir, "tmux"), `#!/bin/sh
/bin/ps -axo pid=,args= > `+dir+`/part && mv `+dir+`/part `+dir+`/seen.$$
sleep 12
exit 1
`)
	if err := os.Chmod(filepath.Join(dir, "tmux"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	cmd := osexec.Command(bin, "attend", "--", "/bin/sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		endAgent(cmd)
		waitFor(20*time.Second, func() bool { return registration(t, e1) == nil }) // the ring ends first
	})
	var seen []string
	if !waitFor(attendWait, func() bool { seen, _ = filepath.Glob(dir + "/seen.*"); return len(seen) > 0 }) {
		t.Fatal("no bell rang for the mail that waits")
	}
	b, err := os.ReadFile(seen[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) > 1 && f[0] == strconv.Itoa(cmd.Process.Pid) {
			if f[1] != "/bin/sleep" {
				t.Errorf("at the first ring the agent's process was still %q", line)
			}
			return
		}
	}
	t.Error("the agent's process was not running at the first ring")
}

// ── the same verbs, called in this process ──────────────────────────────────

// attendAs makes `attend` start the built binary. In a test binary the real
// answer is the tests themselves.
func attendAs(t *testing.T, path string) {
	t.Helper()
	prev := attendSelf
	attendSelf = func() (string, error) { return path, nil }
	t.Cleanup(func() { attendSelf = prev })
}

func TestAttend_ACommandTheKernelWillNotRun(t *testing.T) {
	bin := buildLoc(t)
	p := newPresence(t)
	p.as(t, e1)
	bad := filepath.Join(t.TempDir(), "agent")
	loctest.Write(t, bad, "\x00\x01 not a program")
	if err := os.Chmod(bad, 0o700); err != nil {
		t.Fatal(err)
	}

	attendAs(t, bin)
	code, _, errOut := exec("attend", "--", bad)
	if code != 1 || !strings.Contains(errOut, "cannot start the agent: "+bad) {
		t.Errorf("exit %d, and it said %q", code, errOut)
	}
	if !seatGone(t) {
		t.Error("the row stayed for an agent that never ran")
	}

	attendAs(t, filepath.Join(t.TempDir(), "no-such-loc"))
	code, _, errOut = exec("attend", "--", "/bin/sleep", "1")
	if code != 1 || !strings.Contains(errOut, "cannot start the process that holds the seat") {
		t.Errorf("with no holder to start: exit %d, and it said %q", code, errOut)
	}
}

func TestAttend_Usage(t *testing.T) {
	newPresence(t)
	for _, args := range [][]string{{"attend"}, {"attend", "--"}, {"attend", "sleep"},
		{"attend", holdFlag, pidFlag, "x"}, {"attend", holdFlag, pidFlag, "0"}} {
		if code, out, _ := exec(args...); code != 1 || !strings.HasPrefix(out, "usage: loc") {
			t.Errorf("%v: exit %d, and it said %q", args, code, out)
		}
	}
}

// The holder in this process: the seat is held, the agent ends, the seat goes.
// And a holder with no identity says why, down the pipe.
func TestAttend_TheHolderAnswersDownThePipe(t *testing.T) {
	p := newPresence(t)
	p.as(t, e1)
	stampVersion(t, "1.4.2")
	agent := osexec.Command("/bin/sleep", "60")
	if err := agent.Start(); err != nil {
		t.Fatal(err)
	}
	defer endAgent(agent)

	start := func() (chan error, *os.File, *os.File) {
		readyR, readyW, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		startR, startW, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- hold(agent.Process.Pid, readyW, startR) }()
		return done, readyR, startW
	}
	ends := func(done chan error) error {
		select {
		case err := <-done:
			return err
		case <-time.After(10 * time.Second):
			t.Fatal("the holder did not end")
			return nil
		}
	}

	done, readyR, startW := start()
	if err := awaitHolder(readyR, attendWait); err != nil {
		t.Fatal(err)
	}
	if r := registration(t, e1); r == nil || r.Process.PID != agent.Process.Pid {
		t.Errorf("the row is %+v", r)
	}
	if _, err := startW.WriteString(starting); err != nil {
		t.Fatal(err)
	}
	_ = startW.Close()

	// A second holder is refused while the first one's agent runs.
	second, readyR2, _ := start()
	if err := awaitHolder(readyR2, attendWait); err == nil || !strings.Contains(err.Error(), "end that agent first") {
		t.Errorf("a second holder answered %v", err)
	}
	if ends(second) == nil {
		t.Error("the refused holder ended as if it had held the seat")
	}

	endAgent(agent)
	if err := ends(done); err != nil {
		t.Errorf("the holder ended with %v", err)
	}
	if registration(t, e1) != nil {
		t.Error("the agent ended and the seat stayed")
	}

	p.as(t, "bare")
	third, readyR3, _ := start()
	if err := awaitHolder(readyR3, attendWait); err == nil || !strings.Contains(err.Error(), "bare") {
		t.Errorf("a holder with a bare identity answered %v", err)
	}
	_ = ends(third)
}

func TestMCPTools_InThisProcess(t *testing.T) {
	p := newPresence(t)
	p.as(t, e1)
	stampVersion(t, "1.4.2")
	in, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_ = w.Close() // the runtime lets go at once
	prev := os.Stdin
	os.Stdin = in
	t.Cleanup(func() { os.Stdin = prev; _ = in.Close() })
	if code, _, errOut := exec("mcp", toolsFlag); code != 0 {
		t.Errorf("exit %d: %s", code, errOut)
	}
	if registration(t, e1) != nil {
		t.Error("a tools-only server registered the seat")
	}
}
