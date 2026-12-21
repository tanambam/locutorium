//go:build !windows

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tdebasis/locutorium/internal/mcpserve"
)

const codexTestUUID = "01a296d6-d89e-7a52-8488-560f99338662"

// THE CODEX BELL, through real processes: the agent holds its seat with the
// `codex` type, a fake codex answers the queue, and `loc status` says what
// waits. THE REAL CODEX IS NEVER RUN.
func TestCodex_StatusSaysWhichCodexAndWhatWaits(t *testing.T) {
	bin := buildLoc(t)
	p := newPresence(t)
	t.Setenv("LOC_LISTENER_TYPE", mcpserve.ListenerCodex)
	t.Setenv("LOC_LISTENER_ADDRESS", codexTestUUID)
	tune(t, p.home, "wake_window_seconds = 1")

	dir := t.TempDir()
	fake := filepath.Join(dir, "codex")
	writeFile(t, fake, "#!/bin/sh\necho \"Queued message m-1 for thread "+codexTestUUID+".\"\n")
	if err := os.Chmod(fake, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LOC_CODEX", fake)

	agent := attended(t, bin, "exec sleep 60")
	defer endAgent(agent)
	status := func(args ...string) string {
		var out strings.Builder
		if code := run(append([]string{"status"}, args...), &out, os.Stderr); code != 0 {
			t.Fatalf("status exits %d", code)
		}
		return out.String()
	}
	if got := status(e1); !strings.Contains(got, "codex:      "+fake+"; no bell queued") {
		t.Errorf("before any mail, status says:\n%s", got)
	}

	mailTo(t, p, "are you there")
	if !waitFor(6*time.Second, func() bool { return strings.Contains(status(e1), "bell m-1 queued") }) {
		t.Fatalf("no bell queued for the message; status says:\n%s", status(e1))
	}

	// A LINE THAT WAITED PAST THE WARNING AGE IS SAID IN THE ALL-SEATS LIST.
	old := time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339)
	writeFile(t, mcpserve.CodexStatePath(e1), fmt.Sprintf(`{"binary":%q,"queued":"m-1","queued_at":%q}`, fake, old))
	if got := status(); !strings.Contains(got, "codex bell queued 120m ago and not read") {
		t.Errorf("a two-hour-old bell, and the all-seats status says:\n%s", got)
	}
}

// A REPORT THAT CANNOT BE READ IS SAID, not taken for an empty one.
func TestCodex_AnUnreadableReportIsSaid(t *testing.T) {
	t.Setenv("LOC_HOME", t.TempDir())
	writeFile(t, mcpserve.CodexStatePath(e1), "not json")
	if got := mcpserve.CodexStatusLine(e1, time.Now()); !strings.Contains(got, "codex:      unknown (could not read") {
		t.Errorf("an unreadable report gives %q", got)
	}
	if got := mcpserve.CodexStale(e1, time.Now()); got != "" {
		t.Errorf("an unreadable report was called stale: %q", got)
	}
}
