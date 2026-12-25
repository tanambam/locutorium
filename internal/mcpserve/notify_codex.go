package mcpserve

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/tdebasis/locutorium/internal/config"
)

// ---------------------------------------------------------------- codex

// codexNotifier rings a Codex CLI session by queueing one line in it:
//
//	codex queue --thread <session uuid> --message <line>
//
// Codex runs an interactive session on a shared local daemon, and `codex
// queue` talks to the same daemon. A queued line starts a turn when the
// session is idle and waits for the end of the turn when it is busy. NOTHING
// IS TYPED into the session's input box, so unsent text there stays as it was
// (measured on Codex CLI 0.179.0, issue #267).
//
// EVERY QUEUED LINE IS ONE TURN. Three lines queued during one busy turn ran
// as three more turns, one after another. So this notifier says it holds the
// bell until the seat reads (holdsUntilRead), and the bell queues one line per
// unread spell instead of one per try.
//
// A QUEUED LINE IS RECORDED AS A USER TURN, the same as typed text. So the
// line is the bell's own fixed text and nothing else: it must match codexLine,
// which admits only a count and checked names, or the fixed fallback is sent
// instead. A sender's free text can never reach --message.
//
// A CLOSED WINDOW STILL GETS TURNS. While the daemon holds the session loaded,
// a queued line runs a full turn with nobody watching. No --resume is passed,
// so a session the daemon has not loaded is not started by a bell.
type codexNotifier struct {
	log    func(string)
	loaded func(binary, id string) (bool, error)

	// timeout bounds one `codex queue`. It answered in under a second in every
	// measurement; a daemon that does not answer is a broken bell, not a busy one.
	timeout time.Duration

	mu sync.Mutex
}

// codexQueueTimeout is how long one `codex queue` may take.
const codexQueueTimeout = 20 * time.Second

// codexFallbackLine is sent when the bell's line does not match codexLine.
const codexFallbackLine = "[LOC] 🔔 new mail → read"

// codexUUID is the only address shape this listener takes. A session NAME is a
// label any window can set (`/rename`, or the app server's thread/name/set), so
// a scratch window renamed like a seat would take that seat's bells. The UUID
// of a session the seat resumes does not change.
var codexUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// codexName is the shape a sender or house must have to appear in a line.
const codexName = `[a-z0-9][a-z0-9._-]{0,63}`

// codexLine is the whole of what may be queued, after the "[LOC] " mark: the
// count, and optionally one sender of one house and a count of the rest.
var codexLine = regexp.MustCompile(`^🔔 [0-9]{1,9} new( from ` + codexName + `( of house ` + codexName + `)?( and [0-9]{1,9} more)?)? → read$`)

// codexQueued is Codex's answer to a queue: the message id and the thread it
// went to.
var codexQueued = regexp.MustCompile(`(?m)^Queued message (\S+) for thread ([0-9a-f-]{36})\.?\s*$`)

// validCodexAddress refuses anything but a canonical session UUID.
func validCodexAddress(address string) error {
	if !codexUUID.MatchString(address) {
		return fmt.Errorf("the 'codex' listener needs the Codex session's UUID as LOC_LISTENER_ADDRESS (lowercase, 8-4-4-4-12), not %q: a session name can be set by any window", address)
	}
	return nil
}

// codexBinary is the codex the bell runs: LOC_CODEX, which must be an absolute
// path, or the first `codex` on PATH. A holder started by launchd or a
// terminal multiplexer can have a smaller PATH than the person's shell, or a
// different codex first on it, so a seat names its binary in LOC_CODEX.
func codexBinary() (string, error) {
	if p := os.Getenv("LOC_CODEX"); p != "" {
		if !filepath.IsAbs(p) {
			return "", fmt.Errorf("LOC_CODEX must be an absolute path, not %q", p)
		}
		return p, nil
	}
	p, err := exec.LookPath("codex")
	if err != nil {
		return "", fmt.Errorf("no codex on PATH and LOC_CODEX is not set")
	}
	return p, nil
}

// codexMessage is what goes to --message: "[LOC] " and the bell's line when the
// line has the bell's shape, the fixed fallback otherwise.
func codexMessage(bell string) string {
	if codexLine.MatchString(bell) {
		return "[LOC] " + bell
	}
	return codexFallbackLine
}

// HoldsUntilRead says that every ring of this notifier is one more turn for
// the agent, so the bell must not ring again until the seat has read.
func (n *codexNotifier) HoldsUntilRead() bool { return true }

// Ring queues one line in the seat's Codex session.
func (n *codexNotifier) Ring(endpoint, address, bell, _ string) error {
	if err := validCodexAddress(address); err != nil {
		return n.fail(endpoint, err.Error())
	}
	bin, err := codexBinary()
	if err != nil {
		return n.fail(endpoint, err.Error())
	}
	ask := n.loaded
	if ask == nil {
		ask = codexConversationLoaded
	}
	open, checkErr := ask(bin, address)
	if checkErr == nil && !open {
		return n.fail(endpoint, fmt.Sprintf("Codex conversation %s is not open", address))
	}
	timeout := n.timeout
	if timeout <= 0 {
		timeout = codexQueueTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	// NO SHELL: the address and the line are argv elements. NO --resume: a
	// session the daemon has not loaded is not started by a bell.
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, bin, "queue", "--thread", address, "--message", codexMessage(bell))
	cmd.Stdin = nil
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return n.fail(endpoint, fmt.Sprintf("codex queue did not answer in %s", timeout))
	}
	if runErr != nil {
		var ee *exec.ExitError
		if errors.As(runErr, &ee) {
			return n.fail(endpoint, withSaid(fmt.Sprintf("codex queue exit %d", ee.ExitCode()), lastLine(stderr.Bytes())))
		}
		return n.fail(endpoint, fmt.Sprintf("codex queue: %v", runErr))
	}
	m := codexQueued.FindStringSubmatch(stdout.String())
	if m == nil {
		return n.fail(endpoint, "codex queue exited 0 without saying which thread it queued for")
	}
	// THE THREAD IS CHECKED. Codex resolves --thread itself, and a bell that
	// landed in another session must not read as rung.
	if m[2] != address {
		return n.fail(endpoint, fmt.Sprintf("codex queued for thread %s, not the seat's %s", m[2], address))
	}
	note := ""
	if checkErr != nil {
		note = " (rang, not checked that it is open)"
	}
	n.log(fmt.Sprintf("nudge %s queued %s in codex thread %s%s", endpoint, m[1], address, note))
	n.record(endpoint, codexState{Binary: bin, Thread: address, OpenUnchecked: checkErr != nil, Queued: m[1], QueuedAt: time.Now().UTC()})
	return nil
}

// Read is told by the bell that the seat's unread count reached 0, so the line
// queued for it has been spent.
func (n *codexNotifier) Read(endpoint string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	st, _ := readCodexState(endpoint)
	st.Queued, st.QueuedAt, st.OpenUnchecked = "", time.Time{}, false
	writeCodexState(endpoint, st)
}

func (n *codexNotifier) fail(endpoint, reason string) error {
	n.log(fmt.Sprintf("nudge %s failed: %s", endpoint, reason))
	n.mu.Lock()
	st, _ := readCodexState(endpoint)
	st.Failure, st.FailedAt = clip(reason), time.Now().UTC()
	writeCodexState(endpoint, st)
	n.mu.Unlock()
	return errors.New(reason)
}

func (n *codexNotifier) record(endpoint string, st codexState) {
	n.mu.Lock()
	defer n.mu.Unlock()
	old, _ := readCodexState(endpoint)
	st.Failure, st.FailedAt = old.Failure, old.FailedAt
	writeCodexState(endpoint, st)
}

// codexState is what `loc status` can show about a codex seat's bell, written
// by the holder beside the seat's other run files. It is a report, never the
// bell's memory: the hold lives in the bell, and a restarted holder starts
// with none.
type codexState struct {
	Thread        string    `json:"thread,omitempty"`
	OpenUnchecked bool      `json:"open_unchecked,omitempty"`
	Binary        string    `json:"binary,omitempty"`
	Queued        string    `json:"queued,omitempty"`
	QueuedAt      time.Time `json:"queued_at,omitempty"`
	Failure       string    `json:"failure,omitempty"`
	FailedAt      time.Time `json:"failed_at,omitempty"`
}

// CodexStatePath is where a codex seat's report lives.
func CodexStatePath(endpoint string) string {
	return filepath.Join(config.Home(), "run", endpoint+".codex")
}

// ReadCodexState returns a codex seat's report; a missing file is an empty one.
func ReadCodexState(endpoint string) (CodexReport, error) {
	st, err := readCodexState(endpoint)
	return CodexReport(st), err
}

// CodexReport is codexState for readers outside this package.
type CodexReport codexState

func readCodexState(endpoint string) (codexState, error) {
	var st codexState
	b, err := os.ReadFile(CodexStatePath(endpoint))
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	err = json.Unmarshal(b, &st)
	return st, err
}

// writeCodexState writes the report by rename, so a reader never sees half of
// it. A report that cannot be written loses nothing but the report.
func writeCodexState(endpoint string, st codexState) {
	p := CodexStatePath(endpoint)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return
	}
	b, err := json.Marshal(st)
	if err != nil {
		return
	}
	// A FRESH TEMPORARY FILE, never a fixed name: CreateTemp makes it with
	// O_EXCL, so a link planted in the run folder is not followed.
	f, err := os.CreateTemp(filepath.Dir(p), filepath.Base(p)+".*.tmp")
	if err != nil {
		return
	}
	tmp := f.Name()
	_, werr := f.Write(b)
	cerr := f.Close()
	if werr != nil || cerr != nil || os.Rename(tmp, p) != nil {
		_ = os.Remove(tmp)
	}
}

// codexAge says how long ago a time was, in whole minutes.
func codexAge(t, now time.Time) string {
	m := int(now.Sub(t).Minutes())
	if m < 1 {
		return "under a minute"
	}
	return fmt.Sprintf("%dm", m)
}

// CodexStatusLine is the line `loc status <endpoint>` prints for a codex seat.
func CodexStatusLine(endpoint string, now time.Time) string {
	st, err := readCodexState(endpoint)
	if err != nil {
		return fmt.Sprintf("  codex:      unknown (could not read %s: %v)\n", CodexStatePath(endpoint), err)
	}
	bin := st.Binary
	if bin == "" {
		if b, err := codexBinary(); err == nil {
			bin = b
		} else {
			bin = "no codex found (" + err.Error() + ")"
		}
	}
	var parts []string
	if st.Thread != "" {
		parts = append(parts, "last thread "+st.Thread)
	}
	if st.OpenUnchecked {
		parts = append(parts, "rang, not checked that it is open")
	}
	if st.Queued != "" {
		parts = append(parts, fmt.Sprintf("bell %s queued %s ago, not read yet", st.Queued, codexAge(st.QueuedAt, now)))
	} else {
		parts = append(parts, "no bell queued")
	}
	if st.Failure != "" {
		parts = append(parts, fmt.Sprintf("last failure %s ago: %s", codexAge(st.FailedAt, now), st.Failure))
	}
	return fmt.Sprintf("  codex:      %s; %s\n", bin, strings.Join(parts, "; "))
}

// CodexStale is the warning the all-seats status adds when a codex seat's
// queued bell is older than codex_hold_warn_minutes, or "".
func CodexStale(endpoint string, now time.Time) string {
	st, err := readCodexState(endpoint)
	if err != nil || st.Queued == "" {
		return ""
	}
	limit := time.Duration(tableInt(config.CodexHoldWarnMinutes)) * time.Minute
	if now.Sub(st.QueuedAt) < limit {
		return ""
	}
	return fmt.Sprintf("codex bell queued %s ago and not read: check the session is alive", codexAge(st.QueuedAt, now))
}
