package mcpserve

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/tdebasis/locutorium/internal/config"
)

// THE BELL RINGS FROM INSIDE THE BINARY.
//
// A shell hook cannot cross to Windows and CI runs none of it. The bell is
// therefore a Go function here, chosen per seat by the listener type the seat
// registered with (R28, 2026-09-09). The product carries no seat names: a
// deployment says how a seat is reached by setting LOC_LISTENER_TYPE, and the
// type is the whole of the selection.
//
// There is NO FALLBACK from one notifier to another, by the ruling of
// 2026-09-07. A bell that could not ring is written to the delivery log and
// the message waits in the queue.

// Notifier rings one seat's bell. The endpoint is the seat, the address is
// what the seat registered as its LOC_LISTENER_ADDRESS, and the bell is the
// one line to deliver.
//
// courier is what the delivering session should be CALLED, which the bell
// works out from the senders (#124). It is a label on the carrier and never
// part of the bell: a notifier that has no session to name ignores it.
type Notifier interface {
	Ring(endpoint, address, bell, courier string) error
}

// The seven listener types. A deployment sets one of these in
// LOC_LISTENER_TYPE, and `subscribe` refuses anything else.
const (
	ListenerTmux    = "tmux"
	ListenerHerdr   = "herdr"
	ListenerClaude  = "claude"
	ListenerWebhook = "webhook"
	ListenerBells   = "bells"
	ListenerCodex   = "codex"
	ListenerNone    = "none"
)

// ListenerTypes is the closed set, in the order a refusal names them.
var ListenerTypes = []string{ListenerTmux, ListenerHerdr, ListenerClaude, ListenerWebhook, ListenerBells, ListenerCodex, ListenerNone}

// ValidListenerType reports whether a registered type has a notifier behind
// it. A type with no notifier is refused at `subscribe`, because a seat
// registered under it would read as reachable and ring nothing.
func ValidListenerType(t string) error {
	for _, v := range ListenerTypes {
		if t == v {
			return nil
		}
	}
	return fmt.Errorf("unknown listener type '%s': the valid types are %s",
		t, strings.Join(ListenerTypes, ", "))
}

// ValidListenerAddress reports whether a type can use an address. It is asked
// before a seat registers, by `subscribe` and by `loc mcp`, because a seat
// registered with an address its bell must refuse would read as reachable and
// every ring would fail.
//
// ONLY THE WEBHOOK, HERDR AND CODEX TYPES HAVE A RULE. A pane target and a pane id
// are opaque to this binary until tmux or the runtime reads them, so the tmux
// and claude types accept any address here and their notifiers refuse an
// empty one at the ring.
func ValidListenerAddress(listenerType, address string) error {
	switch listenerType {
	case ListenerWebhook:
		_, err := webhookURL(address)
		return err
	case ListenerHerdr:
		return validHerdrAddress(address)
	case ListenerCodex:
		return validCodexAddress(address)
	}
	return nil
}

// ErrBusy marks a refusal that a LATER RING CAN REPAIR. The pane was in copy
// mode, or it was not at an empty prompt. Both states say the seat is busy
// right now, and both end on their own, so the bell asks again rather than
// leaving the mail with nothing to announce it. A message waited 3m57s that
// way.
//
// The webhook notifier marks two answers the same way: 429 and 503 are a
// receiver saying it cannot take the request now.
//
// NOTHING ELSE WRAPS IT. A missing pane address, a tmux that cannot be read,
// a courier that exited non-zero and a receiver that cannot be reached are all
// broken rather than busy, and asking again repairs none of them.
var ErrBusy = errors.New("the seat is busy")

// busyRefusal carries ErrBusy under a refusal WHOSE TEXT DOES NOT CHANGE. The
// reason reaches the day's record and `loc transcript` prints it, so the
// marker rides on the type rather than on another word in the string.
type busyRefusal struct{ err error }

func (b busyRefusal) Error() string { return b.err.Error() }

func (b busyRefusal) Unwrap() error { return b.err }

func (busyRefusal) Is(target error) bool { return target == ErrBusy }

// ErrHeld marks a bell THE RECEIVER HAS AND WILL DELIVER LATER (#228). Only the
// webhook notifier returns it, and only for a 202 whose reply carries the
// header below. A receiver that sits between a pane and an agent must wait
// until the person has stopped typing: it has the bell, it cannot pass it on
// yet, and neither "rang" nor "busy" is true of it.
//
// IT IS NOT A RING AND NOT A REFUSAL. The bell records it as `held`, gives the
// breaker its charge back, spends none of the streak's tries, and asks again
// after wake_held_recheck_seconds. A receiver that died in the meantime gives
// no answer to that later try, which is recorded `failed`, so held mail is
// never left silent.
var ErrHeld = errors.New("the receiver holds the bell")

// heldAnswer carries ErrHeld the way busyRefusal carries ErrBusy: the marker
// rides on the type, and the text that reaches the record does not change.
type heldAnswer struct{ err error }

func (h heldAnswer) Error() string { return h.err.Error() }

func (h heldAnswer) Unwrap() error { return h.err }

func (heldAnswer) Is(target error) bool { return target == ErrHeld }

// errCourierSkipped means the cooldown prevented the courier from starting.
var errCourierSkipped = errors.New("courier rate-limited")

// courierWindow is the rate limit under the claude notifier: at most one
// courier spawn per seat per this long (R35c). A courier is a whole Claude
// session, so a queue that fills quickly would otherwise spawn one session per
// arrival. A dropped ring loses nothing, because the message is in the queue
// and the next read finds it.
const courierWindow = 30 * time.Second

// paneSettleWait is the pause between typing the line and submitting it, as
// bin/tmux-msg does. The Enter is a separate send-keys because a pane that
// took the text but not the newline is recoverable, and one that took a
// half-typed line and a newline is not.
const paneSettleWait = 300 * time.Millisecond

// promptMode matches the mode indicator that the shell library's
// pane_is_claude_input requires. Both markers must be present in the pane, and
// they are here for the same reason they are there: either marker alone
// appears in ordinary printed output.
var promptMode = regexp.MustCompile(`(⏵⏵|⏸).*mode on`)

// newNotifier returns the notifier for a registered listener type. The log
// function is the seat's delivery log and now is the server's clock, so a test
// reads what a deployment reads and controls the rate limit's time.
func newNotifier(listenerType string, log func(string), now func() time.Time) (Notifier, error) {
	if err := ValidListenerType(listenerType); err != nil {
		return nil, err
	}
	switch listenerType {
	case ListenerTmux:
		return &tmuxNotifier{log: log}, nil
	case ListenerHerdr:
		return &herdrNotifier{log: log}, nil
	case ListenerClaude:
		return &courierNotifier{log: log, now: now, last: map[string]time.Time{}}, nil
	case ListenerWebhook:
		return newWebhookNotifier(log), nil
	case ListenerBells:
		return &bellsNotifier{log: log}, nil
	case ListenerCodex:
		return &codexNotifier{log: log}, nil
	default:
		return silentNotifier{}, nil
	}
}

// ---------------------------------------------------------------- tmux

// tmuxNotifier types the bell into the seat's pane.
type tmuxNotifier struct{ log func(string) }

// Ring types one line into the pane and submits it.
//
// THE GUARD IS THE ONE PART OF THIS FILE THAT IS NOT OPTIONAL. A pane that has
// dropped to a shell EXECUTES what is typed into it. Two questions are asked
// before a keystroke is written, and both come from the shell library this
// replaces. The first is #{pane_in_mode}: a pane in copy mode passes the
// prompt check and is not a prompt, which was measured on 2026-09-08. The
// second is the prompt marker pair, which is what tells a Claude input box
// from a shell.
//
// THE COPY-MODE CHECK RUNS FIRST ON PURPOSE. Copy mode is how a person reads a
// seat's pane: they scroll back through it. It is therefore the one signal
// this notifier has that a human is reading the pane right now, and the guard
// refuses rather than types over their reading.
//
// WHAT THE GUARD DOES NOT ESTABLISH. Both prompt markers are present while
// Claude is mid-turn, measured 2026-09-05 and recorded in the deployment's
// HOUSE-RULES. The guard therefore cannot see a human who is mid-sentence in
// the input box, and a collision with a half-typed line is accepted by the
// PLAYBOOK's standing ruling rather than prevented here.
//
// THE 30-SECOND THROTTLE BELOW IS THE COURIER'S ALONE. This path is
// unthrottled, by that same ruling.
//
// THE TWO GUARD REFUSALS ARE MARKED ErrBusy and the other three refusals are
// not, so the bell can tell a seat that is busy from a bell that is broken.
func (n *tmuxNotifier) Ring(endpoint, address, bell, _ string) error {
	if address == "" {
		return n.refuse(endpoint, "no pane address")
	}
	mode, err := output("tmux", "display", "-p", "-t", address, "#{pane_in_mode}")
	if err != nil {
		return n.refuse(endpoint, fmt.Sprintf("cannot read pane %s: %v", address, err))
	}
	if strings.TrimSpace(mode) != "0" {
		return busyRefusal{n.refuse(endpoint, "pane_in_mode")}
	}
	pane, err := output("tmux", "capture-pane", "-t", address, "-p")
	if err != nil {
		return n.refuse(endpoint, fmt.Sprintf("cannot capture pane %s: %v", address, err))
	}
	if !isPrompt(pane) {
		return busyRefusal{n.refuse(endpoint, "not a prompt")}
	}
	if err := exec.Command("tmux", "send-keys", "-t", address, "-l", "--", bell).Run(); err != nil {
		return n.fail(endpoint, fmt.Sprintf("send-keys: %v", err))
	}
	time.Sleep(paneSettleWait)
	if err := exec.Command("tmux", "send-keys", "-t", address, "Enter").Run(); err != nil {
		return n.fail(endpoint, fmt.Sprintf("send-keys Enter: %v", err))
	}
	n.log(fmt.Sprintf("nudge %s rang '%s'", endpoint, bell))
	return nil
}

func (n *tmuxNotifier) refuse(endpoint, reason string) error {
	n.log(fmt.Sprintf("nudge %s refused: %s", endpoint, reason))
	return fmt.Errorf("refused: %s", reason)
}

func (n *tmuxNotifier) fail(endpoint, reason string) error {
	n.log(fmt.Sprintf("nudge %s BELL FAILED: %s", endpoint, reason))
	return errors.New(reason)
}

// isPrompt reports whether a captured pane is a Claude input box. It reads the
// last twelve non-blank lines and requires both markers, which is what the
// shell library's pane_is_claude_input requires.
func isPrompt(pane string) bool {
	var lines []string
	for _, l := range strings.Split(pane, "\n") {
		if strings.TrimSpace(l) != "" {
			lines = append(lines, l)
		}
	}
	if len(lines) == 0 {
		return false
	}
	if len(lines) > 12 {
		lines = lines[len(lines)-12:]
	}
	var mode, prompt bool
	for _, l := range lines {
		if promptMode.MatchString(l) {
			mode = true
		}
		if strings.HasPrefix(l, "❯") {
			prompt = true
		}
	}
	return mode && prompt
}

// ---------------------------------------------------------------- claude

// courierNotifier runs a one-shot `claude -p` that delivers the bell through
// the runtime's own session messaging. Nothing is typed into a pane.
type courierNotifier struct {
	log func(string)
	now func() time.Time

	mu   sync.Mutex
	last map[string]time.Time
}

// The prompt carries only the address and the bell.
// Keep named sessions distinct from tmux addresses, as courierOutcome does.
const (
	courierStart = "You are a one-shot wake courier. Call ListAgents. "
	courierSend  = "Use SendMessage to send that session exactly this message: '[LOC] %s — run /read-loc now.'. " +
		"Send to no other session. If no session matches, do nothing. Then stop."
	courierPrompt      = courierStart + "Find the live session whose tmux pane id is '%s'. " + courierSend
	namedCourierPrompt = courierStart + "Find the live session whose name is %q. " +
		"Match the name exactly, before any session id in brackets. " + courierSend
)

// Ring spawns the courier, at most once per seat per courierWindow.
//
// THE TWO ENVIRONMENT GUARDS ARE LOAD-BEARING. The courier is a full Claude
// session. On 2026-08-16 one fired the recipient's own hooks and CONSUMED the
// message it was announcing. LOC_COURIER=1 makes the deployment's ingest hook
// exit early, and a blanked LOC_IDENTITY leaves it nothing to read as. Either
// alone stops that; removing one must not silently reopen the hole.
func (n *courierNotifier) Ring(endpoint, address, bell, courier string) error {
	if address == "" {
		return n.fail(endpoint, "no pane address")
	}
	if !n.take(endpoint) {
		n.log(fmt.Sprintf("nudge %s rate-limited", endpoint))
		return errCourierSkipped
	}
	devnull, err := os.Open(os.DevNull)
	if err != nil {
		return n.fail(endpoint, fmt.Sprintf("open %s: %v", os.DevNull, err))
	}
	defer devnull.Close()

	// THE COURIER IS NAMED AFTER THE SENDER. The receiving pane labels the
	// message with this session's display name, and without -n the runtime
	// generates one, which puts noise in the one field a reader checks for
	// "who is this from" (#124). The bell text is untouched: the name is on
	// the session, not in the line.
	args := make([]string, 0, 12)
	if courier != "" {
		args = append(args, "-n", courier)
	}
	// THE COURIER'S OWN EVENTS ARE THE EVIDENCE (#216). A courier that found
	// no session sends nothing and still exits 0, so the exit code cannot say
	// whether the bell rang. stream-json prints every tool call and its result
	// as one JSON line each, and courierOutcome reads those, never the
	// model's closing prose.
	//
	// THE COURIER'S MODEL IS NAMED ON EVERY CALL (docs/DECISIONS.md entry 8).
	// Without --model the courier runs on whatever the signed-in account
	// defaults to, so a change to the account changes what every bell costs,
	// and an account whose default model is unavailable rings no bell at all.
	// The model is the courier_model key, never the environment.
	//
	// THE COURIER STARTS NO MCP SERVERS (docs/DECISIONS.md entry 20). It runs in
	// the seat's own folder, so without --strict-mcp-config it started every
	// server the seat and the account configure, this one among them, to make
	// two calls that are built into the runtime. With the flag and no
	// --mcp-config there are none.
	prompt := courierPrompt
	if !paneID.MatchString(address) && !paneTarget(address) {
		prompt = namedCourierPrompt
	}
	args = append(args, "-p", fmt.Sprintf(prompt, address, bell),
		"--model", courierModel(),
		"--strict-mcp-config",
		"--allowedTools", "ListAgents,SendMessage",
		"--output-format", "stream-json", "--verbose")
	var stdout, stderr bytes.Buffer
	cmd := exec.Command("claude", args...)
	cmd.Stdin = devnull
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	cmd.Env = append(os.Environ(), "LOC_COURIER=1", "LOC_IDENTITY=")
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return n.fail(endpoint, withSaid(fmt.Sprintf("courier exit %d", ee.ExitCode()), courierSaid(stdout.Bytes(), stderr.Bytes())))
		}
		return n.fail(endpoint, fmt.Sprintf("courier: %v", err))
	}
	reason, strays := courierOutcome(stdout.Bytes(), address)
	if reason != "" {
		return n.fail(endpoint, reason)
	}
	for _, s := range strays {
		n.log(fmt.Sprintf("nudge %s courier also sent to %s, %s", endpoint, s, notAt(address)))
	}
	n.log(fmt.Sprintf("nudge %s rang '%s'", endpoint, bell))
	return nil
}

// courierModel is the model every courier call names: the courier_model key,
// or the table's default when the file does not say.
func courierModel() string {
	if m := strings.TrimSpace(config.Value(config.CourierModel)); m != "" {
		return m
	}
	return config.Default(config.CourierModel)
}

// saidMax bounds the courier's own words in a failure record: one line, enough
// to name the reason, never a transcript.
const saidMax = 200

// courierSaid is the courier's last words when it failed: the last line it
// wrote on stderr, else the result text of its stream, else its last line of
// output when that is plain text. An event of the stream is described and never
// quoted. An exit code alone says that the courier failed and never why; on
// 2026-11-15 a whole account's bells failed for six hours as "courier exit 1"
// while the courier was printing the reason each time.
func courierSaid(stdout, stderr []byte) string {
	if l := lastLine(stderr); l != "" {
		return clip(l)
	}
	l := lastLine(stdout)
	var r struct {
		Type   string `json:"type"`
		Result string `json:"result"`
	}
	if json.Unmarshal([]byte(l), &r) == nil {
		if strings.TrimSpace(r.Result) != "" {
			return clip(lastLine([]byte(r.Result)))
		}
		return rawEvent(r.Type)
	}
	// A stream cut short leaves half an object, which does not parse.
	if strings.HasPrefix(l, "{") {
		return rawEvent("")
	}
	return clip(l)
}

// rawEvent describes a stream event instead of quoting it. A raw event can be
// a ListAgents result, which names every session on the machine, and the
// failure record is no place for them.
func rawEvent(kind string) string {
	if kind == "" {
		return "its output ended in an unreadable event"
	}
	return "its output ended in a '" + short(kind) + "' event with no result text"
}

// withSaid adds what the courier said to a failure reason, when it said
// anything.
func withSaid(reason, said string) string {
	if said == "" {
		return reason
	}
	return reason + ": " + said
}

func lastLine(b []byte) string {
	lines := strings.Split(strings.TrimRight(string(b), "\n\r\t "), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

func clip(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > saidMax {
		return string(r[:saidMax]) + "…"
	}
	return s
}

// take reports whether this seat may spawn now, and records the spawn when it
// may. The stamp is taken BEFORE the courier runs: a session takes seconds to
// start, and a window that opened only once the previous one finished would
// let a burst spawn several at once.
func (n *courierNotifier) take(endpoint string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	now := n.now()
	if last, ok := n.last[endpoint]; ok && now.Sub(last) < courierWindow {
		return false
	}
	n.last[endpoint] = now
	return true
}

func (n *courierNotifier) fail(endpoint, reason string) error {
	n.log(fmt.Sprintf("nudge %s BELL FAILED: %s", endpoint, reason))
	return errors.New(reason)
}

// ---------------------------------------------------------------- webhook

// webhookTimeout is how long the receiver has to answer. The bell is one
// small request to this machine, and the bell loop waits on it, so a receiver
// that holds the connection must not hold the loop.
const webhookTimeout = 5 * time.Second

// THE HELD ANSWER. A receiver says it holds the bell by answering 202 with this
// header set to exactly this value. The header NAME is matched as HTTP matches
// names, without regard to case; the VALUE must be exact. Anything else — a
// plain 202, a misspelled name, another value — is a 2xx and rang, as it was
// before this answer existed, so a receiver that never heard of it is read
// exactly as it always was.
const (
	webhookHeldHeader = "Loc-Bell"
	webhookHeldValue  = "held"
)

// webhookEvent is the event_type of every bell. A receiver that takes several
// kinds of request on one URL selects on it.
const webhookEvent = "loc.bell"

// webhookBell is the body of the request. It carries the seat and the bell
// line and NEVER THE MESSAGE: the seat takes its mail through `read`, as every
// seat does, so the bell gives a receiver nothing to act on except the fact
// that mail arrived.
type webhookBell struct {
	EventType string `json:"event_type"`
	Endpoint  string `json:"endpoint"`
	Bell      string `json:"bell"`
}

// webhookNotifier sends the bell as one HTTP POST to the seat's address.
//
// THE REQUEST STAYS ON THIS MACHINE. The address must be a loopback URL, the
// client follows no redirect, and it uses no proxy. The request is not signed
// and carries no token, which is the broker's own posture on the loopback
// listener (R12): the machine is the boundary. Nothing here is meant to reach
// another computer.
type webhookNotifier struct {
	log    func(string)
	client *http.Client
}

func newWebhookNotifier(log func(string)) *webhookNotifier {
	return &webhookNotifier{log: log, client: &http.Client{
		Timeout: webhookTimeout,
		// A redirect can name another machine. The 3xx answer is returned as
		// it is, and Ring records it as a failed bell.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		// No proxy from the environment: a proxy is another hop, and the
		// loopback rule is about where the request goes.
		Transport: &http.Transport{
			Proxy:       nil,
			DialContext: (&net.Dialer{Timeout: webhookTimeout, Control: loopbackPeer}).DialContext,
		},
	}}
}

// loopbackPeer refuses a dial whose peer is not a loopback address.
//
// THE RULE IN webhookURL IS ON THE NAME, AND THIS ONE IS ON THE ADDRESS. For an
// IP literal the two are the same thing. `localhost` is a name, and it reaches
// this machine only while the resolver says so. This is asked after the name
// was resolved, of the address the connection is about to be made to, so the
// request stays on this machine whatever the resolver answered.
func loopbackPeer(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("refusing to dial '%s': %v", address, err)
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("refusing to dial '%s': it is not a loopback address", host)
	}
	return nil
}

// webhookURL parses a webhook address and applies the loopback rule. The
// refusals name the rule and the host and never the whole address, because an
// address with user information in it holds a password.
func webhookURL(address string) (*url.URL, error) {
	if address == "" {
		return nil, errors.New("invalid webhook address: it is empty")
	}
	u, err := url.Parse(address)
	if err != nil {
		return nil, errors.New("invalid webhook address: it is not a URL")
	}
	if u.Scheme != "http" {
		return nil, fmt.Errorf("invalid webhook address: the scheme is '%s' and must be http", u.Scheme)
	}
	if u.User != nil {
		return nil, errors.New("invalid webhook address: it must not carry user information")
	}
	host := u.Hostname()
	if host == "" {
		return nil, errors.New("invalid webhook address: it names no host")
	}
	if !loopbackHost(host) {
		return nil, fmt.Errorf("invalid webhook address: host '%s' is not loopback, "+
			"and the webhook bell stays on this machine", host)
	}
	return u, nil
}

// loopbackHost reports whether a host name reaches this machine and no other.
// It is the rule `loc start` applies to the broker's own listener.
func loopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Ring posts the bell and reads the status, and nothing else, of the answer.
//
// 2xx rang. 429 and 503 are a receiver that is busy, marked ErrBusy so the
// bell asks again. A 202 that carries `Loc-Bell: held` is a receiver that has
// the bell and will deliver it later, marked ErrHeld. Every other answer, and
// no answer, is a failed bell.
//
// THE HELD ARM COMES FIRST. A 202 is also a 2xx, and checked second it would
// never be reached. Only the receiver at the seat's own loopback address can
// send the header, so only a seat's own receiver can quiet its bell.
//
// THE RESPONSE BODY IS NEVER RECORDED. The reason returned here reaches the
// day's record and `loc transcript` prints it, and a receiver's error page is
// the receiver's text and not this seat's. The status code is the whole of
// what is kept. The transport's own error text is left out for the same
// reason the bell leaves out a client's: it is written by another layer.
func (n *webhookNotifier) Ring(endpoint, address, bell, _ string) error {
	u, err := webhookURL(address)
	if err != nil {
		return n.fail(endpoint, err.Error())
	}
	body, err := json.Marshal(webhookBell{EventType: webhookEvent, Endpoint: endpoint, Bell: bell})
	if err != nil {
		return n.fail(endpoint, "webhook: the bell could not be encoded")
	}
	req, err := http.NewRequest(http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return n.fail(endpoint, "webhook: the request could not be built")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := n.client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) && ue.Timeout() {
			return n.fail(endpoint, fmt.Sprintf("webhook: no answer in %s", n.client.Timeout))
		}
		return n.fail(endpoint, "webhook: the receiver could not be reached")
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))

	switch code := resp.StatusCode; {
	case code == http.StatusAccepted && resp.Header.Get(webhookHeldHeader) == webhookHeldValue:
		n.log(fmt.Sprintf("nudge %s held", endpoint))
		return heldAnswer{fmt.Errorf("webhook status %d, %s: %s", code, webhookHeldHeader, webhookHeldValue)}
	case code >= 200 && code < 300:
		n.log(fmt.Sprintf("nudge %s rang '%s'", endpoint, bell))
		return nil
	case code == http.StatusTooManyRequests || code == http.StatusServiceUnavailable:
		return busyRefusal{n.refuse(endpoint, fmt.Sprintf("webhook status %d", code))}
	default:
		return n.fail(endpoint, fmt.Sprintf("webhook status %d", code))
	}
}

func (n *webhookNotifier) refuse(endpoint, reason string) error {
	n.log(fmt.Sprintf("nudge %s refused: %s", endpoint, reason))
	return fmt.Errorf("refused: %s", reason)
}

func (n *webhookNotifier) fail(endpoint, reason string) error {
	n.log(fmt.Sprintf("nudge %s BELL FAILED: %s", endpoint, reason))
	return errors.New(reason)
}

// ---------------------------------------------------------------- none

// silentNotifier rings nothing. A seat registered as `none` finds its mail on
// its next read. It is a deployment's deliberate choice and never a fallback
// the product picks by itself.
type silentNotifier struct{}

func (silentNotifier) Ring(_, _, _, _ string) error { return nil }

// output runs a command and returns its standard output.
func output(name string, args ...string) (string, error) {
	b, err := exec.Command(name, args...).Output()
	return string(b), err
}
