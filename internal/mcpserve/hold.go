package mcpserve

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tdebasis/locutorium/internal/loc"
	model "github.com/tdebasis/locutorium/internal/presence"
)

// A SEAT HELD FROM OUTSIDE THE RUNTIME (#260).
//
// Serve ties the seat to the runtime's MCP server: the server's end is the
// agent's goodbye. That is wrong for a runtime that replaces its servers
// while the session runs: the seat, the queue and the mail would go each time.
// It is wrong again for one that starts them where ps cannot run. The row then
// carries no start time, reads as dead, and is swept from under a live agent.
//
// Hold is the other shape. `loc attend` starts it beside the agent, not below
// it, and it keeps the seat for as long as the agent's process exists. The
// runtime's own server then runs as ServeTools, which holds nothing.

// holdCheck is how often the holder asks whether the agent's process exists.
const holdCheck = time.Second

// startReadWait is how long Hold keeps asking for the agent's start time.
const startReadWait = 3 * time.Second

// Hold registers the seat for the process d.Ppid names, rings its bell, and
// gives the seat up when that process is gone. ready is called once, when the
// seat is held. started is called after it, and blocks until it is known
// whether the agent really started. An error means the seat was never held.
func Hold(d Deps, ready func(), started func() bool) error {
	d = d.withDefaults()
	s := &server{d: d, address: os.Getenv("LOC_LISTENER_ADDRESS"), holder: model.HolderAttend}
	if err := s.requireListenerEnv(); err != nil {
		return err
	}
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

	// A ROW WITH NO START TIME READS AS DEAD, so a sender would be refused and
	// a sweep would remove it, under an agent that works. One failed ps is
	// asked again; if it stays unreadable, no agent is started.
	if !startReadable(s.d.Ppid(), startReadWait) {
		return unreadableStart(s.d.Ppid())
	}

	// No handshake reaches this process, so the agent's version is not known.
	if err := s.register(defaultClientVersion); err != nil {
		s.unmark()
		return err
	}
	// The verb reads the start time for itself, and that reading can fail too.
	if held, err := model.Load(s.d.Endpoint); err == nil && held != nil && held.Process.Started == "" {
		s.neverStarted()
		return unreadableStart(s.d.Ppid())
	}
	s.claimPIDFile()
	ready()

	// NO BELL BEFORE THE AGENT. startBell rings at once for mail that already
	// waits, and returns when that ring is over. Before the agent runs, the
	// ring would type into the terminal it is about to take, and a slow one
	// would outlast the wait for ready, at every start after a crash.
	reason, ok := s.awaitStart(started)
	if ok {
		stopBell := s.startBell()
		reason = s.watchAgent(s.d.Ppid())
		stopBell()
	}
	s.logGoodbye(reason)
	switch {
	case reason.kind == "unstarted":
		s.neverStarted()
		s.releasePIDFile()
	case reason.kind == "signal" && !loc.PidGone(s.d.Ppid()):
		// THE HOLDER WAS ENDED, NOT THE AGENT. Its seat and its mail are its
		// own; only the bell goes.
		s.log(fmt.Sprintf("left %s: pid %d still runs; registration and queue untouched, and no bell rings",
			s.d.Endpoint, s.d.Ppid()))
		s.releasePIDFile()
	default:
		s.depart(reason)
	}
	return nil
}

func startReadable(pid int, wait time.Duration) bool {
	for deadline := time.Now().Add(wait); ; time.Sleep(100 * time.Millisecond) {
		if model.StartedAt(pid) != "" {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
	}
}

func unreadableStart(pid int) error {
	return fmt.Errorf("cannot read when pid %d started (is ps on PATH?); without it the seat would read as dead", pid)
}

// neverStarted takes back the row for an agent that did not start. THE QUEUE
// STAYS: it may hold mail for the agent that had the seat before, and an agent
// that never ran has not decided anything about it. The joining was announced,
// so the leaving is too.
func (s *server) neverStarted() {
	s.unmark()
	if err := s.d.Depart("expiry"); err != nil {
		s.log(fmt.Sprintf("departure of %s not announced: %v", s.d.Endpoint, err))
	}
	s.log(fmt.Sprintf("left %s: the agent never started; queue kept", s.d.Endpoint))
}

// unmark removes this holder's row and nothing else. Subscribe writes the row
// and then makes the queue, so a registration that failed halfway, with the
// broker down, leaves one behind too. Another holder's row names another
// process and is not touched.
func (s *server) unmark() {
	held, err := model.Load(s.d.Endpoint)
	if err == nil && held != nil && held.Holder == s.holder && held.Process.PID == s.d.Ppid() {
		_ = model.Remove(s.d.Endpoint)
	}
}

// awaitStart blocks until it is known whether the agent started. When it did
// not, or a signal came first, the reason says which.
//
// It is known before the process is watched. An agent that never started and
// one that ended both leave no process, and only the second gives up the queue.
func (s *server) awaitStart(started func() bool) (departReason, bool) {
	known := make(chan bool, 1)
	go func() { known <- started() }()
	select {
	case sig := <-s.d.Signals:
		return departReason{kind: "signal", signal: sig}, false
	case ok := <-known:
		return departReason{kind: "unstarted"}, ok
	}
}

// watchAgent blocks until the agent's process is gone or a signal arrives.
//
// ONLY "NO SUCH PROCESS" ENDS THE SEAT. Leaving deletes the queue, so a check
// that could not be made must never read as an ending. The question is signal
// 0, which starts no program; the start time is not asked for, because it is
// read by running ps, and a machine too busy to run ps would look like an
// agent that left.
func (s *server) watchAgent(pid int) departReason {
	tick := time.NewTicker(s.d.HoldCheck)
	defer tick.Stop()
	for {
		select {
		case sig := <-s.d.Signals:
			return departReason{kind: "signal", signal: sig}
		case <-tick.C:
			if loc.PidGone(pid) {
				return departReason{kind: "gone", pid: pid}
			}
		}
	}
}

// ServeTools serves the four tools and holds nothing: no registration, no
// bell, no pid file, and no goodbye that could take the seat's queue with it.
func ServeTools(ctx context.Context, d Deps, t mcp.Transport) error {
	s := &server{d: d.withDefaults(), toolsOnly: true}
	if n := s.notHeld(); n != "" {
		s.warn(n)
	}
	srv := mcp.NewServer(&mcp.Implementation{Name: "loc", Version: d.Version}, nil)
	s.addTools(srv)
	ss, err := srv.Connect(ctx, t, nil)
	if err != nil {
		return err
	}
	// The client going away is the ordinary ending, however it is reported.
	_ = ss.Wait()
	return nil
}

// notHeld is what a tools-only server says when nothing holds its seat, or ""
// when `loc attend` does. Without it an agent started the plain way would look
// right, and would never be told that mail to it is refused.
func (s *server) notHeld() string {
	if !s.toolsOnly {
		return ""
	}
	held, err := model.Load(s.d.Endpoint)
	if err != nil || (held != nil && held.Holder != "") {
		return ""
	}
	return fmt.Sprintf("no 'loc attend' holds '%s', so no bell rings for it; start the agent with 'loc attend -- <command>'",
		s.d.Endpoint)
}

// notHeard is what the server says when the seat's bell goes to `loc bells` and
// nobody runs it, or "". The agent is the one who can start it, and nothing
// else tells it: no bell can.
func (s *server) notHeard() string {
	held, err := model.Load(s.d.Endpoint)
	if err != nil || held == nil || held.Agent.Type != ListenerBells {
		return ""
	}
	if heard, err := BellsHeard(s.d.Endpoint); err != nil || heard {
		return ""
	}
	return "nobody runs 'loc bells' for this seat, so no message can wake you; start it in the background now"
}

// heldByAttend refuses a seat that `loc attend` holds. The row's mark decides
// and nothing about its process does. Inside a sandbox that cannot run ps, a
// live agent reads as dead; and a server the agent itself started has the
// registered process as its parent, which otherwise means "the same runtime".
// Either would take the seat here and delete its queue on the way out.
func heldByAttend(endpoint string, held *model.Registration) error {
	return fmt.Errorf("endpoint '%s' is held by 'loc attend', for pid %d; run this server as 'loc mcp --tools'",
		endpoint, held.Process.PID)
}

// attendedElsewhere is the same refusal, said by a second `loc attend`.
func attendedElsewhere(endpoint string, held *model.Registration) error {
	return fmt.Errorf("endpoint '%s' is held by 'loc attend', for pid %d; end that agent first", endpoint, held.Process.PID)
}

// agentLeft reports whether the process a marked row names is certainly not
// its agent any more: it does not exist, or its id now belongs to a process
// that started at another time, as after a power cut. A start time that cannot
// be read proves nothing.
func agentLeft(held *model.Registration) bool {
	if loc.PidGone(held.Process.PID) {
		return true
	}
	now := model.StartedAt(held.Process.PID)
	return now != "" && now != held.Process.Started
}
