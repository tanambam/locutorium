//go:build !windows

package main

import (
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tdebasis/locutorium/internal/mcpserve"
)

// THE BELL THAT TYPES NOTHING, through real processes: the agent holds its seat
// with the `bells` type, `loc bells` runs beside it, and a send prints a line.
func TestBells_ASendPrintsALineAndTheAgentsEndEndsIt(t *testing.T) {
	bin := buildLoc(t)
	p := newPresence(t)
	// The harness's home carries the case's name, and its socket path would
	// pass the limit on macOS.
	home, err := os.MkdirTemp("/tmp", "loc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	conf, err := os.ReadFile(filepath.Join(p.home, "config"))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(home, "config"), string(conf))
	p.home = home
	t.Setenv("LOC_HOME", home)
	t.Setenv("LOC_LISTENER_TYPE", mcpserve.ListenerBells)
	t.Setenv("LOC_LISTENER_ADDRESS", e1)
	tune(t, home, "wake_window_seconds = 1")

	agent := attended(t, bin, "exec sleep 60")
	status := func() string {
		var out strings.Builder
		if code := run([]string{"status", e1}, &out, os.Stderr); code != 0 {
			t.Fatalf("status exits %d", code)
		}
		return out.String()
	}
	// THE SOCKET OPENS A MOMENT AFTER THE SEAT IS REGISTERED (#270), and a
	// status in that gap says `unknown`. Wait for it to answer.
	if !waitFor(5*time.Second, func() bool { return strings.Contains(status(), "bells:      no (") }) {
		t.Errorf("nobody listens, and status says:\n%s", status())
	}

	printed := filepath.Join(home, "printed")
	out, err := os.Create(printed)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	said := func() string { b, _ := os.ReadFile(printed); return string(b) }
	bells := osexec.Command(bin, "bells")
	bells.Stdout, bells.Stderr = out, out
	if err := bells.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- bells.Wait() }()
	t.Cleanup(func() { _ = bells.Process.Kill() })
	if !waitFor(5*time.Second, func() bool { return strings.Contains(status(), "bells:      yes (") }) {
		t.Fatalf("loc bells runs, and status says:\n%s\nit printed %q", status(), said())
	}
	// THE BACKLOG IS COUNTED WHEN loc bells JOINS (#270). Mail that lands
	// before that count rings blind, with no name, so the message is sent
	// only once the delivery log says the join is complete.
	if !waitFor(5*time.Second, func() bool { return strings.Contains(deliveryLog(t, home, e1), "'loc bells' is listening") }) {
		t.Fatalf("the join was never logged; the delivery log says:\n%s", deliveryLog(t, home, e1))
	}

	mailTo(t, p, "are you there")
	if !waitFor(6*time.Second, func() bool { return strings.Contains(said(), "\n🔔 1 new from ") }) {
		t.Fatalf("no line for the message; loc bells printed %q", said())
	}

	endAgent(agent)
	select {
	case err := <-done:
		if err == nil || !strings.Contains(said(), "loc: bells ended: ") {
			t.Errorf("the agent ended; loc bells exits %v having printed %q", err, said())
		}
	case <-time.After(5 * time.Second):
		t.Error("the agent ended and loc bells still runs")
	}
}

func TestBells_RefusesWithNoIdentityOrAnArgument(t *testing.T) {
	newPresenceDeployment(t)
	t.Setenv("LOC_IDENTITY", "")
	var out, errOut strings.Builder
	if code := run([]string{"bells"}, &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "LOC_IDENTITY") {
		t.Errorf("exit %d, %q", code, errOut.String())
	}
	if code := run([]string{"bells", "more"}, &out, &errOut); code != 1 || !strings.Contains(out.String(), "usage: loc") {
		t.Errorf("an argument: exit %d, %q", code, out.String())
	}
}
