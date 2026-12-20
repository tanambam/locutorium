package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	osexec "os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/tdebasis/locutorium/internal/mcpserve"
)

// The internal forms of `attend`. Nobody types them.
const (
	spawnFlag = "--spawn"
	holdFlag  = "--hold"
)

// attendWait is how long `loc attend` waits for the seat to be held before it
// gives up and starts nothing.
const attendWait = 10 * time.Second

// holderReady is what the holder writes when the seat is held. Anything else
// it writes is the reason it is not.
const holderReady = "ready"

// The holder's two pipes, on the first descriptors after the standard three. It
// answers on readyFD. On startFD it learns whether the agent started.
const (
	readyFD = 3
	startFD = 4
)

// WHETHER THE AGENT STARTED, SAID SO THAT SILENCE MEANS NO. `loc attend` writes
// starting just before it becomes the agent, and the pipe closes as it does. If
// it could not, it writes startFailed as well. If it gave up, was interrupted
// or was killed before that, it wrote nothing. Only starting alone means the
// agent runs, and only an agent that ran may take the queue with it.
const (
	starting    = "starting"
	startFailed = " failed"
)

// attendVerb starts an agent and holds its seat for as long as it runs (#260).
//
// THE AGENT REPLACES THIS PROCESS. The seat is registered under this process's
// id, and then this process becomes the agent (startAgent), which keeps the id
// and the start time. So the row names the agent itself, and the terminal, the
// signals and the exit code are the agent's own. Nothing stands in between.
//
// THE HOLDER IS NOT THE AGENT'S CHILD. Replacing this process keeps its
// children, so a holder started directly from here would be a child the agent
// never started, and an agent that kills its children as it ends would kill
// the one process that gives up its seat. A step in between starts the holder
// and exits, and the holder passes to process 1.
func attendVerb(args []string) error {
	switch {
	case len(args) >= 2 && args[0] == "--":
		return attend(args[1:])
	case len(args) == 3 && args[0] == spawnFlag && args[1] == pidFlag:
		return spawnHolder(args[2])
	case len(args) == 3 && args[0] == holdFlag && args[1] == pidFlag:
		pid, err := strconv.Atoi(args[2])
		if err != nil || pid <= 0 {
			return errUsage
		}
		return hold(pid, os.NewFile(readyFD, "ready"), os.NewFile(startFD, "start"))
	default:
		return errUsage
	}
}

// attendSelf names the program that attend starts again. It is a seam for the
// reason selfCommand is one: in a test binary, os.Executable is the tests.
var attendSelf = os.Executable

func attend(command []string) error {
	// FOUND BEFORE ANYTHING IS HELD, so a mistyped command costs no seat.
	path, err := osexec.LookPath(command[0])
	if err != nil {
		return fmt.Errorf("cannot start the agent: %v", err)
	}
	if err := canStartAgent(); err != nil {
		return err
	}
	self, err := attendSelf()
	if err != nil {
		return err
	}
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	defer r.Close()
	startR, startW, err := os.Pipe()
	if err != nil {
		return err
	}
	defer startW.Close()

	step := osexec.Command(self, "attend", spawnFlag, pidFlag, strconv.Itoa(os.Getpid()))
	step.ExtraFiles = []*os.File{w, startR}
	detach(step)
	err = step.Run()
	_ = w.Close()
	_ = startR.Close()
	if err != nil {
		return fmt.Errorf("cannot start the process that holds the seat: %v", err)
	}
	if err := awaitHolder(r, attendWait); err != nil {
		return err
	}
	if _, err := io.WriteString(startW, starting); err != nil {
		return fmt.Errorf("the process that holds the seat is gone; the agent was not started: %v", err)
	}
	err = startAgent(path, command)
	_, _ = io.WriteString(startW, startFailed)
	return err
}

// agentStarted blocks until `loc attend` has become the agent or has ended.
func agentStarted(start *os.File) bool {
	b, _ := io.ReadAll(start)
	return string(b) == starting
}

// awaitHolder reads the holder's one answer. When this returns an error the
// process ends without becoming an agent, and a holder that was only slow then
// reads that nothing started, and takes back its row.
func awaitHolder(r *os.File, wait time.Duration) error {
	_ = r.SetReadDeadline(time.Now().Add(wait))
	b, err := io.ReadAll(r)
	said := strings.TrimSpace(string(b))
	switch {
	case said == holderReady:
		return nil
	case said != "":
		return errors.New(said)
	case errors.Is(err, os.ErrDeadlineExceeded):
		return fmt.Errorf("the seat was not held within %s; the agent was not started", wait)
	default:
		return errors.New("the process that holds the seat ended without an answer; the agent was not started")
	}
}

// spawnHolder is the step in between: it starts the holder and exits.
func spawnHolder(pid string) error {
	self, err := attendSelf()
	if err != nil {
		return err
	}
	cmd := osexec.Command(self, "attend", holdFlag, pidFlag, pid)
	cmd.ExtraFiles = []*os.File{os.NewFile(readyFD, "ready"), os.NewFile(startFD, "start")}
	detach(cmd)
	return cmd.Start()
}

// hold is the holder. It has no terminal and no output: what it has to say
// before the seat is held goes down the pipe, and everything after goes to the
// seat's delivery log.
func hold(pid int, answer, start *os.File) error {
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	defer signal.Stop(sig)

	say := func(what string) {
		_, _ = io.WriteString(answer, what)
		_ = answer.Close()
	}
	d, release, err := mcpDeps()
	if err != nil {
		say(err.Error())
		return err
	}
	defer release()
	d.Signals = sig
	d.Ppid = func() int { return pid }
	if err := mcpserve.Hold(d, func() { say(holderReady) }, func() bool { return agentStarted(start) }); err != nil {
		say(err.Error())
		return err
	}
	return nil
}
