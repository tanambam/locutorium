// Package mcpserve is a seat's own MCP server: the one process an agent
// runtime launches for that seat, and therefore the one process that holds the
// seat's process id.
//
// THE HOST IN MINIATURE. docs/PRESENCE.md §The host launches: whoever launches
// an agent is the only party that receives its process id for free, which is
// what makes registration mechanical rather than remembered. A stdio MCP
// server is launched by the runtime with the session and dies with it, so it
// has that same shape at seat scale — it registers the seat with the runtime's
// own pid before it serves a tool, and unregisters when the runtime lets go of
// it. There is no hook to install and no launcher to write.
//
// It is also the ADAPTER — it learns who is calling from the initialize
// handshake, so the event stream can say so — and the LISTENER: it watches the
// seat's own queue subject and rings the pane's bell. DELIVERY IS A BELL AND
// NOTHING ELSE. The line carries a count and no body; the agent fetches the
// bodies through the read tool, whose result opens with a fixed reminder to
// put them on the screen.
//
// Nothing here knows what runtime is on the other end of the pipe. The server
// reads LOC_IDENTITY and LOC_HOME and speaks on stdin and stdout, and the bell
// is a notifier in this binary, chosen by the listener type the seat
// registered with (notify.go). R28 of 2026-09-09 reverses the earlier reading
// of this line, which said the pane-specific last inch stays in a shell hook
// the deployment writes: a shell hook does not cross to Windows and CI runs
// none of it.
package mcpserve

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tdebasis/locutorium/internal/config"
	model "github.com/tdebasis/locutorium/internal/presence"
)

// Deps is everything this package needs from the tool around it.
//
// THE VERBS ARE HANDED IN, NOT REIMPLEMENTED. A tool that answered differently
// from the command line would be a second implementation of the same verb, and
// one of the two would be wrong. Every field below that names a verb is the
// very function `loc` dispatches to.
type Deps struct {
	// Endpoint is the seat, <instance>.<agent>. A bare identity has already
	// been refused by name before this struct is built.
	Endpoint string
	// Version is the loc this is, for the initialize handshake.
	Version string

	// Subscribe is the subscribe verb, handing back the row it wrote: the
	// one way this server can know which registration is its own (register).
	Subscribe   func(args []string) (*model.Registration, error)
	Unsubscribe func(args []string) error
	Send        func(w io.Writer, to, body string) error
	Read        func(w io.Writer, peek bool) error
	Status      func(w io.Writer, endpoint string) error
	Topics      func(w io.Writer) error
	Emit        func(kind, endpoint, tool string)
	// Depart publishes the seat's departure event with the reason given, and
	// does nothing else: it is the announcement the unsubscribe verb makes,
	// without the queue deletion that verb also makes. A dead predecessor is
	// displaced with it (displaceOrRefuse).
	Depart func(reason string) error

	// The medium's listener seam. Watch rings arrived once per message
	// published to the seat's queue subject, reconnected once per
	// re-established connection, and disconnected once per lost one; Unread
	// answers the backlog question at start and after each reconnect.
	Watch  func(endpoint string, arrived func(sender string), reconnected, disconnected func()) (stop func(), err error)
	Unread func(endpoint string) (int, error)

	// Signals is the caller's OWN signal channel, when it has one. The
	// handler belongs at the earliest moment there is, and for cmd/loc that
	// is earlier than this function: resolving the seat runs a hook the
	// deployment wrote and opening the provider is a dial, and both happen
	// before Serve is called. A caller that installed the notification itself
	// hands the channel in so there is ONE registration and one queue, and
	// anything that arrived during its startup is already waiting in it.
	// Left nil — every in-package case, and any caller with nothing to do
	// before serving — Serve installs its own, which is then the earliest
	// moment there is.
	Signals <-chan os.Signal

	// HoldCheck is how often Hold asks whether the agent's process exists.
	// Zero is holdCheck.
	HoldCheck time.Duration

	// Notify rings the seat's bell. Left nil, the server builds the notifier
	// that the seat's LOC_LISTENER_TYPE names.
	Notify Notifier

	// Seams a test replaces. The zero value is the real thing.
	Now  func() time.Time
	Ppid func() int
	Wd   func() (string, error)

	// Where a line goes that the RUNTIME must see. Stdout is the protocol's,
	// byte for byte, so anything said to a human goes here.
	Stderr io.Writer
}

const (
	// handshakeWait is how long the server waits for the client to introduce
	// itself before registering as an anonymous one. It is bounded because a
	// runtime that never sends initialize is still a runtime that launched us,
	// and a seat that stayed unregistered waiting for a courtesy would be
	// invisible to everyone.
	handshakeWait = 3 * time.Second

	// departureWait bounds the unregistration on the way out. The runtime is
	// already gone by then and is not waiting for us; a medium that has gone
	// with it must not turn the exit into a hang.
	departureWait = 2 * time.Second

	// What a client that did not name itself is recorded as. Both are written
	// down rather than left empty, because `subscribe` requires them and an
	// empty type would read as a fact rather than as an absence.
	defaultClientType    = "mcp-client"
	defaultClientVersion = "unknown"
)

// bellLine is the whole of a wake: a count and where to go for the bodies.
// ONE LINE, NO BODY — a pane is not a mailbox, and a bell that carried the
// message would make the read tool optional and the reminder unreachable.
//
// bellLineFrom names the sender as well. A NAME IS NOT A BODY: the rule that a
// bell does not carry the message stands, and what it carries now is who the
// message is from — the one thing a reader looks for on arrival, which the line
// answered with nothing. A tmux endpoint needs it HERE: it has no courier
// session to name, so without it those panes read an anonymous count while
// every other pane reads a sender. The name is the seat and its house, "scribe
// of house workshop" (bellFrom), because two houses can share one bus.
const (
	bellLine     = "🔔 %d new → read"
	bellLineFrom = "🔔 %d new from %s → read"
)

// Serve registers the seat, serves the four tools until the runtime lets go of
// this process, and unregisters. It returns an error only when the server
// could not start; every ordinary ending is a clean one.
func Serve(ctx context.Context, d Deps, t mcp.Transport) error {
	d = d.withDefaults()

	s := &server{d: d, address: os.Getenv("LOC_LISTENER_ADDRESS")}
	if err := s.requireListenerEnv(); err != nil {
		return err
	}
	// AN ADDRESS ITS TYPE MUST REFUSE STOPS THE SERVER HERE, before the
	// handshake and the registration, for the reason a missing one does: the
	// seat would read as attended and every ring would fail.
	if err := ValidListenerAddress(os.Getenv("LOC_LISTENER_TYPE"), s.address); err != nil {
		s.warn(err.Error())
		return err
	}
	if s.d.Notify == nil {
		n, err := newNotifier(os.Getenv("LOC_LISTENER_TYPE"), s.log, s.d.Now)
		if err != nil {
			s.warn(err.Error())
			return err
		}
		s.d.Notify = n
	}

	// THE HANDLER IS INSTALLED BEFORE THERE IS ANYTHING TO GIVE UP.
	//
	// Everything below this line — the preflight, the handshake, the
	// registration, the pid file and the first ring of the bell, which may
	// spawn a courier and wait for it — takes time a signal can
	// arrive in. Notifying only once the server settled down to wait left
	// exactly that stretch with Go's DEFAULT disposition in place: terminate
	// where you stand. A TERM landing there killed a process that had already
	// registered, and the seat stayed in the registry naming a runtime that
	// had gone — the one outcome registering was supposed to make impossible.
	//
	// The channel is buffered, so a signal arriving before anyone is reading
	// it is HELD rather than dropped, and wait finds it the moment it looks.
	// The registration is never abandoned half-made: it finishes, and then
	// the server departs through the one goodbye path there is, which is also
	// the only code that undoes what registering did.
	sig := d.Signals
	if sig == nil {
		c := make(chan os.Signal, 1)
		signal.Notify(c, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
		sig = c
	}

	// PREFLIGHT, BEFORE A BYTE IS SPOKEN. A seat held by a LIVE process that
	// is not the runtime which launched us is not ours to take: two servers
	// draining one queue would each receive part of the mail. Refusing here
	// means the runtime shows this server as failed, which is the truth.
	if held, err := heldByAnother(d); err != nil {
		return err
	} else if held != nil && held.Holder != "" {
		return heldByAttend(d.Endpoint, held)
	} else if held != nil {
		return heldElsewhere(d.Endpoint, held)
	}

	srv := mcp.NewServer(&mcp.Implementation{Name: "loc", Version: d.Version}, nil)
	s.addTools(srv)

	ss, err := srv.Connect(ctx, t, nil)
	if err != nil {
		return err
	}

	// The client names itself in the initialize handshake, which arrives after
	// the connection is up — so the registration waits for it rather than
	// guessing. Only the version is still taken from there; the type is the
	// deployment's own LOC_LISTENER_TYPE (checked above), not whatever the MCP
	// client calls itself.
	_, version := awaitClient(ss)
	if err := s.register(version); err != nil {
		_ = ss.Close()
		return err
	}

	// THE BELL FIRST, THEN THE FILE THAT CLAIMS THERE IS ONE.
	//
	// The pid file says a server is serving this seat. Writing it before the
	// listener exists opens a window where that is a lie: a reader is told the
	// seat is served and the seat is not yet watching its queue. The order
	// makes the file mean what it says.
	//
	// The file used to decide something as well as say it. A sender read it to
	// decide it need not ring, and the two-bells-at-startup cost recorded here
	// belonged to that arrangement. R36 of 2026-09-10 ended it: a send only
	// queues, and this server is the only thing that rings. The order is kept
	// because the file's meaning is worth keeping true, and because an
	// operator looking for the serving process reads it.
	stopBell := s.startBell()
	s.claimPIDFile()
	reason := s.wait(ss, sig)
	stopBell()
	s.logGoodbye(reason)
	s.depart(reason)
	return nil
}

// server is one running seat.
type server struct {
	d Deps
	b *bell
	// held is b for the tools. The bell is made after the server already
	// answers tool calls, so a tool reads it through this pointer, never b.
	held atomic.Pointer[bell]
	// address is where this seat is reached, the deployment's own
	// LOC_LISTENER_ADDRESS. The notifier is handed it on every ring.
	address string
	// own is the registration this server wrote, as the subscribe verb handed
	// it back. Nil until register succeeds, and nil after it when the verb
	// handed back no row; depart treats both the same way (see depart).
	own *tenure
	// holder marks the row this server writes: HolderAttend when Hold runs it,
	// empty when a runtime's own MCP server does.
	holder string
	// toolsOnly says this server holds no seat (ServeTools).
	toolsOnly bool
}

// tenure is what tells one registration of a seat from another: the runtime's
// pid and start time, and when the row was written.
//
// THE PID IS NOT ENOUGH, AND NEITHER IS THE PAIR. A runtime that reconnects
// its MCP server launches a second one with the SAME parent while the first
// may still be running, so two servers can hold rows naming one runtime
// process. Only the registration time tells the earlier row from the later.
type tenure struct {
	pid        int
	started    string
	registered string
}

func tenureOf(r *model.Registration) tenure {
	return tenure{pid: r.Process.PID, started: r.Process.Started, registered: r.Registered}
}

// departReason describes why the server is departing.
type departReason struct {
	kind   string // "eof", "signal", "gone" or "unstarted"
	signal os.Signal
	pid    int // the agent's, for "gone"
}

// wait blocks until the runtime lets go: stdin reaches EOF (the runtime
// exited) or a signal arrives. Either is an ordinary ending. The signal
// channel is handed in rather than made here because it is installed at the
// top of Serve, before there is a registration to strand; a signal that
// arrived during startup is already in it and is taken at once.
func (s *server) wait(ss *mcp.ServerSession, sig <-chan os.Signal) departReason {
	done := make(chan struct{})
	go func() { defer close(done); _ = ss.Wait() }()

	// ONCE THE END IS DECIDED, EVERY LATER SIGNAL IS IGNORED FOR GOOD.
	//
	// Observed under a real runtime: `goodbye ... signal interrupt` and then
	// nothing — no `left`, the registration still in place, the pid file still
	// there. A runtime signals the whole process tree, and the launched
	// process forwards its own copy downward on top of that, so a second
	// signal is not an edge case here, it is the normal delivery. Stopping
	// the notification would put the default disposition back — terminate
	// where you stand — for exactly the stretch that matters: the goodbye
	// line, the unregistration and the pid file all run AFTER this returns.
	// Ignoring instead means no signal from any source can interrupt them,
	// and the process still ends, on its own, a moment later.
	//
	// SIGKILL still wins. Nothing here changes that, and nothing needs to:
	// the two-generation shape in cmd/loc/mcp.go is what survives a kill.
	defer signal.Ignore(syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)

	select {
	case <-done:
		return departReason{kind: "eof"}
	case s := <-sig:
		_ = ss.Close()
		return departReason{kind: "signal", signal: s}
	}
}

// awaitClient reads the client's name and version out of the handshake.
func awaitClient(ss *mcp.ServerSession) (name, version string) {
	deadline := time.Now().Add(handshakeWait)
	for {
		if p := ss.InitializeParams(); p != nil && p.ClientInfo != nil && p.ClientInfo.Name != "" {
			v := p.ClientInfo.Version
			if v == "" {
				v = defaultClientVersion
			}
			return p.ClientInfo.Name, v
		}
		if time.Now().After(deadline) {
			return defaultClientType, defaultClientVersion
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// register puts the seat in the registry with the RUNTIME'S pid — our parent,
// the process that launched this server and whose death ends it. Registering
// our own pid would record the adapter rather than the agent.
//
// --type and --address are the deployment's own LOC_LISTENER_TYPE and
// LOC_LISTENER_ADDRESS (requireListenerEnv already refused to start without
// them): how this seat is reached and where, neither of which the MCP
// handshake knows. Only --version comes from the handshake.
func (s *server) register(clientVersion string) error {
	if err := s.displaceOrRefuse(); err != nil {
		return err
	}
	cwd, err := s.d.Wd()
	if err != nil {
		return err
	}
	args := []string{
		s.d.Endpoint,
		"--pid", strconv.Itoa(s.d.Ppid()),
		"--type", os.Getenv("LOC_LISTENER_TYPE"),
		"--address", os.Getenv("LOC_LISTENER_ADDRESS"),
		"--version", clientVersion,
		"--display", agentToken(s.d.Endpoint),
		"--cwd", cwd,
	}
	if s.holder != "" {
		args = append(args, "--holder", s.holder)
	}
	reg, err := s.d.Subscribe(args)
	if err != nil {
		return err
	}

	// THE SERVER REMEMBERS WHICH REGISTRATION IS ITS OWN. Leaving is undoing
	// this row and no other, and by the time this server leaves the seat may
	// have been taken by somebody else: a later server of the same runtime,
	// or a new runtime after this one's died. The row is the one the verb
	// says it WROTE, never one read back from the ledger: a later server of
	// the same runtime names the same pid and can replace the row between the
	// write and any read, and a read-back would then claim the successor's
	// row and destroy it on the way out. A verb that hands back no row leaves
	// nothing claimed, and the server leaves the seat alone (depart).
	if reg != nil {
		t := tenureOf(reg)
		s.own = &t
	}
	return nil
}

// requireListenerEnv refuses to serve without the deployment's two listener
// facts: LOC_LISTENER_TYPE, how this seat is reached, and LOC_LISTENER_ADDRESS,
// where to reach it. Both are opaque strings the deployment sets; there is no
// default and no fallback, because a seat registered without them would read
// as attended while naming nowhere anybody could actually reach it.
func (s *server) requireListenerEnv() error {
	var missing []string
	if os.Getenv("LOC_LISTENER_TYPE") == "" {
		missing = append(missing, "LOC_LISTENER_TYPE")
	}
	if os.Getenv("LOC_LISTENER_ADDRESS") == "" {
		missing = append(missing, "LOC_LISTENER_ADDRESS")
	}
	if len(missing) == 0 {
		if os.Getenv("LOC_LISTENER_TYPE") != ListenerBells {
			return nil
		}
		err := validBellsSocket(s.d.Endpoint)
		if err != nil {
			s.warn(err.Error())
		}
		return err
	}
	err := fmt.Errorf("%s not set; loc mcp will not start without it, and there is no default",
		strings.Join(missing, " and "))
	s.warn(err.Error())
	return err
}

// displaceOrRefuse clears whoever holds the seat, or refuses to take it.
//
// A DEAD PREDECESSOR IS DISPLACED AND SAID SO. A seat whose last runtime
// crashed left a registration behind that nothing else will clear until a
// sweep runs, and refusing to start over it would make a crash cost a seat.
// The displacement is written to the delivery log with the dead pid, because
// it is the only trace that the previous occupant did not leave cleanly.
//
// WHOEVER HELD THE SEAT, THE ROW GOES AND THE MAIL STAYS. Nothing this server
// does to a predecessor destroys the queue. Only a deliberate `loc
// unsubscribe` does that, because only an agent or an operator can decide a
// seat is finished.
func (s *server) displaceOrRefuse() error {
	held, err := model.Load(s.d.Endpoint)
	if err != nil || held == nil {
		return err
	}
	if held.Holder != "" {
		// A marked row is another holder's. A runtime's own server never takes
		// one, whatever its process looks like. Another holder takes it only
		// when the agent it was held for has certainly left.
		if s.holder == "" {
			return heldByAttend(s.d.Endpoint, held)
		}
		if !agentLeft(held) {
			return attendedElsewhere(s.d.Endpoint, held)
		}
	}
	// Asked once. A process can die between two questions, and the branch
	// taken must be the one the log line below describes.
	alive := held.Alive()
	if alive && held.Process.PID != s.d.Ppid() {
		return heldElsewhere(s.d.Endpoint, held)
	}

	// Only the ledger row is removed — with the ledger's own function, because
	// the unsubscribe verb has no way to keep a queue — and subscribe then
	// adopts the queue, which CreateQueue allows because it is idempotent for
	// a queue of the same shape. A sweep that lands between the two finds a
	// queue with no row, and that it reports and leaves alone (#141).
	if err := model.Remove(s.d.Endpoint); err != nil {
		return err
	}

	// THE SAME RUNTIME, AN EARLIER SERVER. A runtime that reconnects its MCP
	// server launches this one while the last may still be running, and the
	// seat is the runtime's in both cases. What waits in the queue was sent to
	// that runtime, so forcing an unsubscribe here, which destroys the queue,
	// threw away mail its own addressee was about to read (#232). The earlier
	// server, when it goes, finds a row that is not its own and leaves this
	// one standing (depart).
	if alive {
		s.log(fmt.Sprintf("re-took %s from an earlier server of the same runtime, pid %d (registered %s); queue kept",
			s.d.Endpoint, held.Process.PID, held.Registered))
		return nil
	}

	// A DEAD PREDECESSOR'S MAIL IS KEPT FOR WHOEVER TAKES THE SEAT. A crash is
	// not the agent deciding to leave: the mail was sent to the seat, and the
	// seat is usually back, restarted by a person or a supervisor, which is
	// what this server is. The forced unsubscribe this used to run deleted the
	// queue, so a sender was told a message was accepted that its reader never
	// saw (#234). The line keeps its old start, so a grep for a displacement
	// still finds it.
	//
	// THE DEPARTURE IS STILL ANNOUNCED, as `expiry`. The forced unsubscribe
	// published it, and a watcher that saw the dead agent join must see it
	// leave before it sees this server join. The reason is `expiry` because
	// that is the reason that means the process is gone (PRESENCE.md §How an
	// agent leaves); the verb used to say `clean` only because nobody passed
	// it one. A same-runtime re-take, above, announces nothing: that agent
	// did not leave. An announcement that cannot be published is logged and
	// does not cost the seat, as with every other event this server emits.
	if err := s.d.Depart("expiry"); err != nil {
		s.log(fmt.Sprintf("departure of %s not announced: %v", s.d.Endpoint, err))
	}
	s.log(fmt.Sprintf("displaced %s: pid %d is gone; queue kept", s.d.Endpoint, held.Process.PID))
	return nil
}

// heldByAnother returns the registration that bars this server from starting,
// or nil when nothing does.
func heldByAnother(d Deps) (*model.Registration, error) {
	held, err := model.Load(d.Endpoint)
	if err != nil || held == nil {
		return nil, err
	}
	if held.Holder != "" || (held.Alive() && held.Process.PID != d.Ppid()) {
		return held, nil
	}
	return nil, nil
}

// heldElsewhere names the pid. Naming it is the whole point of the refusal:
// the operator needs to tell a crashed predecessor from a running agent, and
// only a process id lets them look.
func heldElsewhere(endpoint string, held *model.Registration) error {
	return fmt.Errorf("endpoint '%s' is held by a LIVE process, pid %d, which did not launch this server; "+
		"a seat has one listener, so this one will not start", endpoint, held.Process.PID)
}

// logGoodbye logs the reason the server is departing.
func (s *server) logGoodbye(reason departReason) {
	if reason.kind == "eof" {
		s.log(fmt.Sprintf("goodbye %s: eof", s.d.Endpoint))
	} else if reason.kind == "signal" {
		s.log(fmt.Sprintf("goodbye %s: signal %s", s.d.Endpoint, reason.signal.String()))
	} else if reason.kind == "unstarted" {
		s.log(fmt.Sprintf("goodbye %s: the agent never started", s.d.Endpoint))
	} else if reason.kind == "gone" {
		s.log(fmt.Sprintf("goodbye %s: pid %d is gone", s.d.Endpoint, reason.pid))
	}
}

// depart frees the seat on the way out, bounded.
//
// IT FREES ONLY ITS OWN SEAT. The unsubscribe it runs removes the row AND
// destroys the queue with whatever mail is in it, so running it over a seat
// somebody else now holds took that seat from under them and threw away their
// mail (#216). The row is read first and compared with the one this server
// wrote; anything else — no row, or a row of another tenure — is left exactly
// as it is, and the log says who holds it.
//
// A SERVER THAT NEVER CONFIRMED ITS ROW FREES NOTHING. It cannot tell its own
// registration from a stranger's, and of the two mistakes leaving a row
// behind is the one that is repaired: a row naming a dead runtime is reaped by
// the sweep, and one naming a live runtime is re-taken by its next server with
// the queue kept. Destroying a stranger's queue is repaired by nothing.
func (s *server) depart(reason departReason) {
	defer s.releasePIDFile()

	if s.own == nil {
		s.log(fmt.Sprintf("left %s: this server never confirmed its registration; registration and queue untouched",
			s.d.Endpoint))
		return
	}
	held, err := model.Load(s.d.Endpoint)
	switch {
	case err != nil:
		s.log(fmt.Sprintf("leave failed %s: %v", s.d.Endpoint, err))
		return
	case held == nil:
		s.log(fmt.Sprintf("left %s: no registration to remove", s.d.Endpoint))
		return
	case tenureOf(held) != *s.own:
		s.log(fmt.Sprintf("left %s: seat now held by pid %d (registered %s); registration and queue untouched",
			s.d.Endpoint, held.Process.PID, held.Registered))
		return
	}

	done := make(chan error, 1)
	go func() {
		// --force because our own pid is alive: it is this very process doing
		// the leaving, and the safe-reconciliation refusal exists to stop
		// somebody ELSE displacing a running agent.
		done <- s.d.Unsubscribe([]string{s.d.Endpoint, "--reason", "clean", "--force"})
	}()

	select {
	case err := <-done:
		if err != nil {
			s.log(fmt.Sprintf("leave failed %s: %v", s.d.Endpoint, err))
		} else {
			s.log(fmt.Sprintf("left %s", s.d.Endpoint))
		}
	case <-time.After(departureWait):
		s.log(fmt.Sprintf("leave timed out %s", s.d.Endpoint))
	}
}

// THE SERVING PROCESS NAMES ITSELF, because nothing else in the deployment
// can. The registration carries the RUNTIME's pid — that is the whole point of
// it, and it is the right answer to "who is at this seat" — which leaves "and
// which process is actually serving it" unanswerable, the more so because the
// server deliberately runs one generation removed from the process the runtime
// launched (cmd/loc/mcp.go). One file, written when the seat is taken and
// removed when it is given up, is what lets an operator find the server, and a
// stale one is worse than none: it would send the next reader to a stranger,
// so its removal is part of departing.
func (s *server) pidFile() string {
	return model.ServerPIDFile(s.d.Endpoint)
}

// claimPIDFile records this process: TWO LINES, the pid and the start time the
// presence model records for it, written with that model's own function so the
// value and the comparison can never drift apart. The pair is the identity —
// the pid alone begins naming a stranger the moment the kernel reuses the
// number, and a reader deciding whether this server is running would then get
// a confident yes about somebody else.
//
// A failure is not fatal: the file is an aid to whoever is looking, not a
// lock, and a seat that could not write it is still a seat being served.
func (s *server) claimPIDFile() {
	if err := os.MkdirAll(filepath.Join(config.Home(), "run"), 0o700); err != nil {
		return
	}
	pid := os.Getpid()
	_ = os.WriteFile(s.pidFile(),
		[]byte(strconv.Itoa(pid)+"\n"+model.StartedAt(pid)+"\n"), 0o600)
}

// releasePIDFile removes it on the way out, IF IT STILL NAMES THIS PROCESS.
// A later server of the same seat writes its own over this one's, and removing
// that would leave a served seat naming no server — the stale-file mistake
// claimPIDFile exists to avoid, made the other way round. The comparison is
// the pair claimPIDFile wrote, computed by the same function.
func (s *server) releasePIDFile() {
	pid := os.Getpid()
	if other, err := model.ReleaseServerPIDIfOwn(s.d.Endpoint, pid, model.StartedAt(pid)); err == nil && other != 0 {
		s.log(fmt.Sprintf("left %s: server pid file names pid %d; left in place", s.d.Endpoint, other))
	}
}

// warn is a line that must not be lost: it goes to the delivery log, where a
// deployment already looks for what was delivered and what was not, AND to the
// runtime's own log, because the delivery log is a file somebody has to think
// to open and a failure nobody reads is a failure nobody fixes. Stdout is the
// protocol's, so the second copy goes to stderr.
func (s *server) warn(line string) {
	s.log(line)
	_, _ = fmt.Fprintf(s.d.Stderr, "loc mcp: %s\n", line)
}

// log appends one line to the seat's delivery log, in the shell listener's
// format and its own file, so a deployment has ONE place to look for what was
// delivered and what was not.
func (s *server) log(line string) {
	dir := filepath.Join(config.Home(), "run")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	f, err := os.OpenFile(filepath.Join(dir, s.d.Endpoint+".delivery.log"),
		os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = fmt.Fprintf(f, "%s %s\n", s.d.Now().UTC().Format("2006-01-02T15:04:05Z"), line)
}

// withDefaults fills the seams a test replaces with the real thing.
func (d Deps) withDefaults() Deps {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Ppid == nil {
		d.Ppid = os.Getppid
	}
	if d.Wd == nil {
		d.Wd = os.Getwd
	}
	if d.HoldCheck == 0 {
		d.HoldCheck = holdCheck
	}
	if d.Stderr == nil {
		d.Stderr = os.Stderr
	}
	return d
}

// agentToken is the part of an endpoint after the dot — the seat's own name
// within its instance, which is what a display name should read as.
func agentToken(endpoint string) string {
	if i := strings.IndexByte(endpoint, '.'); i >= 0 {
		return endpoint[i+1:]
	}
	return endpoint
}
