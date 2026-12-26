package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/tdebasis/locutorium/internal/config"
	"github.com/tdebasis/locutorium/internal/loc"
	"github.com/tdebasis/locutorium/internal/mcpserve"
	// Aliased: the frozen integration suite in this package already declares a
	// type called `presence` for its scratch deployment, and a package name and
	// a type name cannot both be that word here.
	model "github.com/tdebasis/locutorium/internal/presence"
	"github.com/tdebasis/locutorium/internal/provider"
)

// The presence verbs. Each one is a THIN skin: it reads the arguments, asks
// internal/presence what the model says, and asks the medium for the one thing
// only the medium can do. Nothing here decides what a fact means.

// presenceOpener yields one presence extension to one verb. It is the shape of
// withPresence.
//
// IT IS A PARAMETER SO THE DAEMON CAN PIN ITS BROKER. withPresence reads
// nats_url every time it is called, which is right for a CLI process and wrong
// for a daemon that runs a broker of its own: see ownBroker in daemon.go.
type presenceOpener func(fn func(provider.Presence) error) error

// withPresence opens the configured provider and hands its presence extension
// to one verb. A medium that carries messages but not presence is named in the
// refusal, because "this provider cannot" and "you typed it wrong" are
// different answers and only one of them is fixed by reading the usage.
func withPresence(fn func(provider.Presence) error) error {
	name := config.Value(config.Provider)
	p, err := provider.Open(name)
	if err != nil {
		return err
	}
	defer p.Close()
	pr, ok := p.(provider.Presence)
	if !ok {
		return fmt.Errorf("provider '%s' does not support presence", name)
	}
	return fn(pr)
}

// parseFlags reads `--name value` pairs and bare switches out of args, in any
// order. Anything it does not know is a usage error rather than a silent
// ignore: a misspelled flag that changes nothing is the failure a caller does
// not notice.
//
// A FLAG GIVEN WITH AN EMPTY VALUE IS REFUSED, so that absent and empty stay
// different facts. Every optional field here is stored `omitempty` and read
// back as a plain string, so `--cwd ""` and no `--cwd` at all are byte
// identical on the wire and identical after unmarshal. That tolerance is
// harmless while a field is decorative — an empty cwd only means nobody said
// where an agent works — and stops being harmless the moment something
// depends on the value. An empty delivery address is not a missing detail. It
// is an endpoint nothing can reach, recorded as though it had been configured,
// and a registration outlives the process that wrote it.
//
// The check lives HERE, where a flag name is matched, rather than in a caller
// scanning args for the flag it cares about. "The string `--address` appears
// in args" is a different question from "`--address` was given as a flag" —
// `--cwd --address` satisfies the first and not the second — and a guard that
// answers the adjacent question fires when it should not.
func parseFlags(args []string, values map[string]*string, switches map[string]*bool) error {
	for i := 0; i < len(args); i++ {
		if p, ok := switches[args[i]]; ok {
			*p = true
			continue
		}
		p, ok := values[args[i]]
		if !ok || i+1 >= len(args) {
			return errUsage
		}
		if args[i+1] == "" {
			return fmt.Errorf("%s was given with no value; omit the flag to leave it unset", args[i])
		}
		*p = args[i+1]
		i++
	}
	return nil
}

// leadingWord takes an optional positional argument off the front of args,
// which is how `[<instance>]` is spelled in front of flags.
func leadingWord(args []string) (string, []string) {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		return args[0], args[1:]
	}
	return "", args
}

// instanceOf resolves an omitted instance to the CALLER'S OWN, read from its
// configured identity. There is no "every instance": each one is a separate
// subject with its own supervisor, so asking for all of them is undefined.
func instanceOf(given string) (string, error) {
	if given != "" {
		return given, nil
	}
	id, err := loc.Identity()
	if err != nil {
		return "", err
	}
	if model.ValidEndpoint(id) != nil {
		return "", fmt.Errorf("no instance given, and the caller's identity '%s' is not "+
			"an endpoint of the form <instance>.<agent> to take one from", id)
	}
	return model.Instance(id), nil
}

// incumbent names who holds an endpoint, concretely enough for the caller to
// tell a crashed predecessor from a running agent — which is the entire point
// of refusing rather than replacing.
func incumbent(reg *model.Registration) string {
	if reg.Process.Started != "" {
		return fmt.Sprintf("pid %d (started %s)", reg.Process.PID, reg.Process.Started)
	}
	// A predecessor already gone when it was registered has no start time of
	// its own; when the registration was written is what dates it instead.
	return fmt.Sprintf("pid %d (started unknown; registered %s)", reg.Process.PID, reg.Registered)
}

// ------------------------------------------------------------------ subscribe

// subscribeVerb registers an agent instance, creates its queue, and announces
// it.
//
// An endpoint holds ONE INSTANCE AT A TIME, and a held one is REFUSED. The
// incumbent keeps its queue; displacing it is a deliberate act by whoever
// knows the old process is finished, not a side effect of somebody else
// subscribing. What must not persist is two instances draining one queue, each
// receiving part of the mail.
func subscribeVerb(args []string) error {
	_, err := subscribe(args)
	return err
}

// subscribe is the verb, handing back the row it wrote.
//
// THE ROW IS HANDED BACK, NOT LEFT TO BE READ. A seat's own MCP server needs to
// know which registration is its own, so that leaving undoes that one and no
// other (internal/mcpserve, #216). Reading the ledger back after the write
// cannot tell it: a later server of the same runtime names the same pid, and
// may have replaced the row in between. Only the writer knows what it wrote.
func subscribe(args []string) (*model.Registration, error) {
	if len(args) == 0 {
		return nil, errUsage
	}
	endpoint := args[0]
	if err := model.ValidEndpoint(endpoint); err != nil {
		return nil, err
	}
	var pidArg, agentType, version, display, role, cwd, address, holder string
	if err := parseFlags(args[1:], map[string]*string{
		"--pid": &pidArg, "--type": &agentType, "--version": &version,
		"--display": &display, "--role": &role, "--cwd": &cwd, "--address": &address,
		"--holder": &holder,
	}, nil); err != nil {
		return nil, err
	}
	if pidArg == "" || agentType == "" || version == "" {
		return nil, errUsage
	}
	// THE TYPE IS A CLOSED SET, because it chooses the notifier that rings
	// this seat (internal/mcpserve/notify.go, R28). A type with no notifier
	// behind it would register a seat that reads as reachable and rings
	// nothing, and the deployment would find that out by being told nothing.
	if err := mcpserve.ValidListenerType(agentType); err != nil {
		return nil, err
	}
	// The address is checked for the same reason, where its type has a rule.
	if err := mcpserve.ValidListenerAddress(agentType, address); err != nil {
		return nil, err
	}
	if holder != "" && holder != model.HolderAttend {
		return nil, fmt.Errorf("invalid --holder '%s': only '%s' is known", holder, model.HolderAttend)
	}
	pid, err := strconv.Atoi(pidArg)
	if err != nil || pid <= 0 {
		return nil, fmt.Errorf("invalid --pid '%s': a process id is a positive number", pidArg)
	}

	held, err := model.Load(endpoint)
	if err != nil {
		return nil, err
	}
	if held != nil {
		return nil, fmt.Errorf("endpoint '%s' is held by %s; free it with 'loc unsubscribe %s'",
			endpoint, incumbent(held), endpoint)
	}

	// A pid that is ALREADY GONE is registered anyway, with no start time. The
	// supervisor is reporting what it launched; noticing that it did not
	// survive is the sweep's job, and refusing here would leave the caller
	// with an endpoint in no state at all.
	reg := &model.Registration{
		Endpoint:   endpoint,
		Instance:   model.Instance(endpoint),
		Agent:      model.Agent{Type: agentType, Version: version},
		Process:    model.Process{PID: pid, Started: model.StartedAt(pid)},
		Cwd:        cwd,
		Address:    address,
		Registered: model.Now(),
		Holder:     holder,
	}
	// Either half stands on its own: a deployment may name its agents without
	// saying what they are for, or say what they are for without renaming them.
	if display != "" || role != "" {
		reg.Display = &model.Display{Name: display, Role: role}
	}

	// THE ROW IS WRITTEN FIRST, AND THE ORDER IS THE WHOLE SAFETY ARGUMENT.
	// Two writes make a subscribe, and a beat can land between them. Write the
	// row first and the gap is a row with no queue, which the sweep's repair
	// pass FILLS. Create the queue first and the gap is a queue with no row,
	// which the sweep only reports (#141) — survivable now, and repaired by
	// nothing. The rule is general: order the two writes so the gap falls
	// where the reconciler's action matches the caller's intent. Here the
	// row's presence is what "arrived" means.
	err = withPresence(func(pr provider.Presence) error {
		if err := model.Save(reg); err != nil {
			return err
		}
		betweenSubscribeWrites()
		if err := pr.CreateQueue(endpoint); err != nil {
			return err
		}
		return emitJoin(pr, reg)
	})
	if err != nil {
		return nil, err
	}
	return reg, nil
}

// emitJoin publishes the one heavy event. Everything a consumer knows about an
// agent comes from here or from the registry, so it carries the whole
// registration and later events need repeat none of it.
func emitJoin(pr provider.Presence, reg *model.Registration) error {
	ev := model.NewEvent(model.KindSubscribe, reg.Endpoint)
	ev.Instance = reg.Instance
	ev.Agent = &reg.Agent
	ev.Process = &reg.Process
	ev.Display = reg.Display
	ev.Cwd = reg.Cwd
	ev.Address = reg.Address
	return emitEvent(pr, ev)
}

// emitDeparture publishes the leaving event. Leaving cleanly and leaving by
// expiry are the SAME OCCURRENCE with different causes, so they are one event
// with a reason rather than two kinds.
func emitDeparture(pr provider.Presence, endpoint, reason string) error {
	ev := model.NewEvent(model.KindUnsubscribe, endpoint)
	ev.Reason = reason
	return emitEvent(pr, ev)
}

func emitEvent(pr provider.Presence, ev model.Event) error {
	payload, err := ev.Marshal()
	if err != nil {
		return err
	}
	return pr.Emit(model.Instance(ev.Endpoint), payload)
}

// ---------------------------------------------------------------- unsubscribe

// unsubscribeVerb removes a registration, destroys the queue, and announces
// the departure.
//
// Plain unsubscribe is SAFE RECONCILIATION: an empty endpoint is a no-op, a
// dead incumbent is cleared, and a LIVE one is refused. That is what lets a
// supervisor relaunch an agent with an unconditional unsubscribe-then-
// subscribe — a crashed predecessor is cleared, a running one makes the
// unsubscribe refuse, and a restart can never displace a working agent by
// accident. --force is the deliberate displacement, and it is a separate word
// because it is a separate decision.
func unsubscribeVerb(args []string) error {
	if len(args) == 0 {
		return errUsage
	}
	endpoint := args[0]
	if err := model.ValidEndpoint(endpoint); err != nil {
		return err
	}
	reason, force := "clean", false
	if err := parseFlags(args[1:],
		map[string]*string{"--reason": &reason},
		map[string]*bool{"--force": &force}); err != nil {
		return err
	}
	if reason != "clean" && reason != "expiry" {
		return fmt.Errorf("invalid --reason '%s': a departure is 'clean' or 'expiry'", reason)
	}

	reg, err := model.Load(endpoint)
	if err != nil {
		return err
	}
	if reg != nil && reg.Alive() && !force {
		return fmt.Errorf("endpoint '%s' is held by a LIVE agent, %s; stop that process first, "+
			"or displace it deliberately with 'loc unsubscribe %s --force'",
			endpoint, incumbent(reg), endpoint)
	}

	return withPresence(func(pr provider.Presence) error {
		attended, err := pr.QueueExists(endpoint)
		if err != nil {
			return err
		}
		if reg == nil && !attended {
			// Nothing was here. A no-op says nothing and announces nothing:
			// there was no departure to report.
			return nil
		}
		// The row goes first, for subscribe's reason read backwards. Delete
		// the queue first and the gap is a row with no queue, which the sweep
		// repairs — the daemon rebuilding a queue the caller just asked to be
		// destroyed, and undoing its own work on the next beat. Remove the row
		// first and the gap is a queue with no row, which no sweep finishes
		// and no sweep undoes (#141). An unsubscribe abandoned in that gap
		// leaves the queue standing: `loc unsubscribe <endpoint>` again
		// removes it, and a later `subscribe` adopts it with the mail in it.
		if err := model.Remove(endpoint); err != nil {
			return err
		}
		betweenUnsubscribeWrites()
		if err := pr.DeleteQueue(endpoint); err != nil {
			return err
		}
		// WHICH OF THE THREE DEPARTURES THIS WAS. The verb already knows, and
		// nothing downstream can work it out: the queue is gone, and the row
		// went with it. `--reason expiry` is a registration that aged out.
		// A `--force` over a live incumbent is one agent taking a seat from
		// another, which is the case somebody comes looking for when a seat
		// stops receiving mail it was sent. Everything else is an agent
		// leaving its own seat, which is the ordinary end of a session.
		why := "left"
		switch {
		case reason == "expiry":
			why = "expired"
		case force && reg != nil && reg.Alive():
			why = "displaced"
		}
		loc.LogQueueDeleted(endpoint, why, time.Now().UTC())
		return emitDeparture(pr, endpoint, reason)
	})
}

// ---------------------------------------------------------------------- sweep

// betweenSubscribeWrites and betweenUnsubscribeWrites are the seam the F1
// cases need. A subscribe and an unsubscribe are each two writes with a gap
// between them, and the gap is where a beat does damage if the writes are
// ordered wrongly; a test cannot land a beat in a gap it cannot reach. They do
// nothing in the shipped binary.
var (
	betweenSubscribeWrites   = func() {}
	betweenUnsubscribeWrites = func() {}
)

// sweepVerb reconciles the three records a seat has: its ledger row, its queue
// and its process.
//
// IT DELETES NO QUEUE. The ledger holds a row, the row names a process, and
// the process is gone: the row is reaped and the queue stays, with the mail in
// it. A dead process is evidence that the agent stopped; it is not evidence
// that the mail is unwanted, and the seat is usually started again (#234). A
// queue no row claims is PRINTED and left alone, whatever instance it is in.
// Deleting on the absence of a row destroys mail on evidence that cannot tell
// a departed agent from a lost row (#141). Only a deliberate `loc unsubscribe`
// deletes a queue.
//
// IT TAKES NO ARGUMENT. A process id means something only on the machine that
// holds it, so a sweep is a machine-wide act by nature. It returns the number
// of changes it made so the daemon can write that number in its heartbeat log.
// A printed queue is not a change.
//
// IT PUBLISHES NOTHING. A departure event says an agent left; a reap says a
// record was wrong. Emitting one for the other told every listener that an
// agent had just gone at the moment a stale record was tidied, which is a
// different fact and, for a record that had been stale for a day, a false one.
//
// It is silent when it has nothing to change and nothing to report, which is
// what makes it safe to run every five minutes. A queue with no row is
// reported on every beat until somebody removes it or an agent adopts it.
func sweepVerb(w io.Writer, args []string) (changes int, err error) {
	if len(args) > 0 {
		return 0, errUsage
	}
	return sweep(w, withPresence)
}

// sweep is the reconciliation itself, against whatever broker open yields. The
// daemon hands in an opener pinned to the broker it runs; every other caller
// hands in withPresence, which reads the deployment's config.
func sweep(w io.Writer, open presenceOpener) (changes int, err error) {
	rows, unreadable, err := model.ListAll()
	if err != nil {
		return 0, err
	}
	err = open(func(pr provider.Presence) error {
		// QUEUES AND NOTHING ELSE. A queue whose name is not an endpoint is in
		// the other listing, and the sweep does not read that listing and
		// never will: the name does not say which deployment made the queue,
		// and a cleanup touches only its own house. `loc status` reports one;
		// nothing here removes one (#136).
		queues, err := pr.Queues()
		if err != nil {
			return err
		}
		findings := model.Findings(rows, unreadable, queues)
		for _, f := range findings {
			switch f.Kind {
			case model.DeadPID:
				// THE ROW GOES AND THE QUEUE STAYS. The row outlived the
				// process it named, and nobody unsubscribed, so no agent
				// decided the seat was finished. Destroying the queue here
				// threw away mail a crashed seat would have read when it came
				// back (#234). From the next beat the queue is a queue with no
				// row, which this sweep and `status` report in their own
				// words and a later subscribe adopts. No queue-deleted record
				// is written, because no queue was deleted; the printed line
				// is the record, in the daemon's log. The reap is one change:
				// the row and its pidfile are two halves of one stale fact.
				if err := model.Remove(f.Endpoint); err != nil {
					return err
				}
				if err := model.ReleaseServerPID(f.Endpoint); err != nil {
					return err
				}
				changes++
				if _, err := fmt.Fprintf(w, "%s: reaped, the process is gone; queue kept\n", f.Endpoint); err != nil {
					return err
				}
			case model.QueueNoRow:
				// NOTHING HAPPENS HERE, AND THE LINE IS THE WHOLE PASS. The
				// sweep deletes no queue. An absent row is not evidence of
				// anything about the mail: it cannot tell an agent that left
				// without finishing from a row this deployment lost, or from
				// a seat whose process died and whose row the sweep itself
				// reaped. So the operator is told, in the words `status`
				// uses, and the queue stays until a person removes it or a
				// later subscribe adopts it. It is not a change, so it is not
				// counted.
				if _, err := fmt.Fprint(w, queueNoRowLine(f.Endpoint)); err != nil {
					return err
				}
			case model.MissingQueue:
				// The row is not rewritten. The row was right; the medium had
				// lost the queue, and the repair is the queue alone.
				if err := pr.CreateQueue(f.Endpoint); err != nil {
					return err
				}
				changes++
				if _, err := fmt.Fprintf(w, "%s: queue recreated\n", f.Endpoint); err != nil {
					return err
				}
			case model.UnreadableRow:
				if _, err := fmt.Fprintf(w, "%s: row unreadable: %v\n", f.Endpoint, f.Err); err != nil {
					return err
				}
			}
		}
		return nil
	})
	return changes, err
}

// queueNoRowLine is the one sentence both the sweep and `status` print for a
// queue no row claims. There is ONE wording, because the sweep and the report
// are saying the same thing about the same object, and a reader who saw two
// sentences would look for a difference between them.
func queueNoRowLine(endpoint string) string {
	return fmt.Sprintf("%s: queue with no row; nothing removes it; "+
		"remove it with loc unsubscribe %s\n", endpoint, endpoint)
}

// ----------------------------------------------------------------------- emit

// emitVerb publishes one lifecycle or activity event.
//
// THIS IS THE ONE VERB THAT DOES NOT REPORT AN UNREACHABLE MEDIUM. An adapter
// runs inside the agent's own lifecycle hook, so anything it waits on the
// agent waits on, and anything it fails at the agent fails at. A presence
// system that cannot say what an agent is doing is a display problem; an agent
// that cannot work is a real one. So the event is dropped and the exit is
// clean. Every other verb treats an unreachable medium as the failure it is.
func emitVerb(args []string) error {
	if len(args) < 2 {
		return errUsage
	}
	kind, endpoint := args[0], args[1]
	if !model.ValidKind(kind) {
		return errUsage
	}
	if err := model.ValidEndpoint(endpoint); err != nil {
		return err
	}
	var ts, tool, refs string
	if err := parseFlags(args[2:], map[string]*string{
		"--ts": &ts, "--tool": &tool, "--refs": &refs,
	}, nil); err != nil {
		return err
	}

	ev := model.NewEvent(kind, endpoint)
	if ts != "" {
		// Carried VERBATIM. The timestamp is when the thing happened, stamped
		// by whoever it happened to — not when this process got round to
		// publishing it, which is the only thing this process could know.
		ev.TS = ts
	}
	ev.Tool = tool
	if refs != "" {
		ev.Refs = strings.Split(refs, ",")
	}

	// The local record is updated whether or not the medium can be reached: an
	// event that could not be published still happened, and a reader asking
	// later deserves the truth about it.
	if model.RecordsActivity(kind) {
		if _, err := model.ApplyActivity(endpoint, ev.TS, kind); err != nil {
			return err
		}
	}
	payload, err := ev.Marshal()
	if err != nil {
		return err
	}
	_ = withPresence(func(pr provider.Presence) error { return pr.Emit(model.Instance(endpoint), payload) })
	return nil
}

// -------------------------------------------------------------------- registry

// registryVerb prints the whole registration record of every agent registered
// on this machine, grouped by instance.
//
// IT READS THE LEDGER AND ASKS NOTHING OVER THE BUS. It used to send a request
// on `registry.<instance>` and wait two seconds for a host process to answer
// it. No production code ever answered that subject — each seat runs its own
// server and no supervisor holds the registrations — so the verb printed `no
// host is answering` on every deployment it ever ran on. The registrations are
// on this machine, in the ledger the subscribe wrote, so the answer is read
// from there and the verb works with the broker down.
//
// IT NEEDS NO IDENTITY. With no argument it means every instance on this
// machine, which is a question the ledger can answer and the bus could not:
// there is no subject that means "every instance". So there is nothing here to
// resolve an omitted instance from, and the report is the same with
// LOC_IDENTITY unset.
//
// IT REPORTS NO HEALTH FACT. Process liveness, queue attendance and unread
// mail are `loc status`'s answers. Two commands that answer one question from
// two kinds of evidence will disagree one day, and neither output says which
// of them is wrong.
func registryVerb(w io.Writer, args []string) error {
	instance, rest := leadingWord(args)
	asJSON := false
	if err := parseFlags(rest, nil, map[string]*bool{"--json": &asJSON}); err != nil {
		return err
	}
	// An instance that is not a name is a typing error and is refused. An
	// instance that is a name and holds nobody is an empty answer, not a
	// refusal: the caller asked who is registered there and has been told.
	if instance != "" {
		if err := model.ValidInstance(instance); err != nil {
			return err
		}
	}
	rows, unreadable, err := model.ListAll()
	if err != nil {
		return err
	}
	if asJSON {
		b, err := model.RegistryJSON(instance, rows, unreadable)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(w, string(b))
		return err
	}
	_, err = io.WriteString(w, model.Registry(instance, rows, unreadable))
	return err
}

// ---------------------------------------------------------------------- watch

// watchVerb follows an instance's events, read-only, until the connection ends.
func watchVerb(w io.Writer, args []string) error {
	instance, rest := leadingWord(args)
	if len(rest) > 0 {
		return errUsage
	}
	instance, err := instanceOf(instance)
	if err != nil {
		return err
	}
	if err := model.ValidInstance(instance); err != nil {
		return err
	}
	return withPresence(func(pr provider.Presence) error { return pr.Watch(instance, w) })
}

// --------------------------------------------------------------------- status

// statusEndpoint reports one agent's four facts: registered, attending,
// process, activity.
//
// THREE OF THE FOUR ARE HELD LOCALLY and the medium cannot take them away.
// The fourth, attending, is the one question only the broker can answer, so
// this verb asks it. Every failure to ask becomes the `unknown` state and not
// an error. The other three lines still print and the verb still exits 0 when
// the broker is the thing that is wrong, which is the property that made this
// verb worth having on the day the bus was down.
func statusEndpoint(w io.Writer, endpoint string) error {
	if err := model.ValidEndpoint(endpoint); err != nil {
		return err
	}
	reg, err := model.Load(endpoint)
	if err != nil {
		return err
	}
	act, err := model.LoadActivity(endpoint)
	if err != nil {
		return err
	}
	window, err := time.ParseDuration(config.Value(config.IdleTimeout))
	if err != nil {
		return fmt.Errorf("invalid idle_timeout in this deployment's config: %v", err)
	}
	// An unregistered endpoint is a truthful answer to a fair question, not a
	// failure: the caller asked whether anyone is there, and nobody is.
	_, err = io.WriteString(w, model.Derive(endpoint, reg, askAttendance(endpoint), act, time.Now(), window)+bellsLine(endpoint, reg))
	return err
}

// bellsLine is a fifth fact, and only a seat of the `bells` type has it: whether
// anybody runs `loc bells` for it. Without that the seat is registered and
// attending, and no message wakes it.
func bellsLine(endpoint string, reg *model.Registration) string {
	if reg != nil && reg.Agent.Type == mcpserve.ListenerCodex {
		// A codex seat's fifth fact: which codex rings it, whether a bell is
		// queued in its session and not read yet, and the last failure.
		return mcpserve.CodexStatusLine(endpoint, time.Now())
	}
	if reg == nil || reg.Agent.Type != mcpserve.ListenerBells {
		return ""
	}
	heard, err := mcpserve.BellsHeard(endpoint)
	switch {
	case err != nil:
		return fmt.Sprintf("  bells:      unknown (could not ask: %v)\n", err)
	case heard:
		return "  bells:      yes ('loc bells' is listening)\n"
	default:
		return "  bells:      no (nobody runs 'loc bells'; no message wakes this agent)\n"
	}
}

// askAttendance puts the send path's own question to the medium: is there a
// queue for this endpoint?
//
// IT RETURNS NO ERROR. Three things stop the question — no provider opens, the
// provider carries no presence, or the broker refuses to answer — and none of
// them is a fact about the endpoint. Each becomes `unknown` with the reason
// attached, so that the caller can still print the three local facts.
//
// The ask is as bounded as the provider's own open is, and no more. A dead
// broker can hold the shared provider open for about 13 seconds (PR #153
// measured it and left it alone). This verb does not add a timeout of its own,
// because a second clock over a mechanism that already has one gives a
// deployment two answers about how long it waits.
func askAttendance(endpoint string) model.Attendance {
	var att model.Attendance
	err := withPresence(func(pr provider.Presence) error {
		exists, err := pr.QueueExists(endpoint)
		if err != nil {
			return err
		}
		att = model.Asked(exists)
		return nil
	})
	if err != nil {
		return model.NotAsked(err.Error())
	}
	return att
}

// --------------------------------------------------------------- bare status

// statusVerb is the deployment's report: the daemon, then every seat, then the
// mail waiting for each of them.
//
// IT IS A DRY RUN OF THE NEXT BEAT, and it performs none of it. It reads the
// same findings the sweep acts on, so the two can never disagree about what is
// wrong, and it writes nothing at all — no queue created, no row removed, no
// sweep triggered. A read that repairs what it reports is an instrument that
// destroys its own evidence: the operator asks twice and gets two different
// answers, neither of which is the state that was there when they asked.
func statusVerb(w io.Writer) error {
	// THE REPORT IS COMPOSED BEFORE ANY OF IT IS PRINTED. A verb that fails
	// writes nothing to standard out — the rule every other verb here keeps —
	// and a status report is three sections deep, so streaming it would leave
	// a caller holding the first section of a report that failed at the third.
	var report strings.Builder
	if _, err := io.WriteString(&report, daemonLine()); err != nil {
		return err
	}
	if err := statusBody(&report); err != nil {
		return err
	}
	_, err := io.WriteString(w, report.String())
	return err
}

// statusBody writes the two sections that need the medium: what the next beat
// would repair, and what mail is waiting.
func statusBody(w io.Writer) error {
	name := config.Value(config.Provider)
	p, err := provider.Open(name)
	if err != nil {
		return err
	}
	defer p.Close()
	// A medium that carries mail without carrying presence has no queues to
	// compare the rows against, so the per-seat findings are simply absent.
	// The unread report below is the message plane's and does not need them.
	if pr, ok := p.(provider.Presence); ok {
		if err := seatLines(w, pr); err != nil {
			return err
		}
	}
	return p.Status(w)
}

// daemonLine is the first line of the report: whether the Locutorium's own
// daemon is running, and when it last beat.
//
// BOTH FILES MAY BE ABSENT AND NEITHER ABSENCE IS AN ERROR. The daemon writes
// them; on a deployment where it has never run there is nothing to read, and
// "not running" is the true answer rather than a failure to look.
func daemonLine() string {
	pid, started, ok := readDaemonPID()
	if !ok || !model.Alive(pid, started) {
		return "daemon: not running\n"
	}
	return fmt.Sprintf("daemon: running, pid %d, last beat %s\n", pid, lastBeat())
}

// readDaemonPID reads the two lines the daemon's pidfile holds: its pid and
// its start time, the same shape a seat's server pidfile has.
func readDaemonPID() (pid int, started string, ok bool) {
	b, err := os.ReadFile(model.DaemonPIDFile())
	if err != nil {
		return 0, "", false
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	pid, err = strconv.Atoi(strings.TrimSpace(lines[0]))
	if err != nil || pid <= 0 {
		return 0, "", false
	}
	if len(lines) > 1 {
		started = strings.TrimSpace(lines[1])
	}
	return pid, started, true
}

// lastBeat is the final line of today's heartbeat log, or a plain statement
// that there is not one yet. A daemon that has started and not yet beaten is a
// real state, and it is not the same as a daemon that is not running.
func lastBeat() string {
	path := filepath.Join(config.Home(), "run", "heartbeat", time.Now().Format("2006-01-02")+".log")
	b, err := os.ReadFile(path)
	if err != nil {
		return "no beat yet"
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	last := strings.TrimSpace(lines[len(lines)-1])
	if last == "" {
		return "no beat yet"
	}
	return last
}

// seatLines prints one line per seat, then one per queue that no seat claims,
// saying what the next beat would do about it — including, for a queue with no
// row, that it would do nothing.
//
// EVERY MISMATCH BETWEEN THE LEDGER AND THE QUEUES IS NAMED, in every
// instance. The report holds nothing back, because the next beat destroys
// nothing it merely reports, and a queue the operator is not told about is one
// they cannot remove.
//
// Last come the queues whose name is not an endpoint at all. The next beat
// would not touch one of those either, and it CANNOT: it never sees them
// (#136). They are reported here because a report is the only thing this tool
// may do about them.
func seatLines(w io.Writer, pr provider.Presence) error {
	rows, unreadable, err := model.ListAll()
	if err != nil {
		return err
	}
	queues, err := pr.Queues()
	if err != nil {
		return err
	}
	// BOTH LISTINGS ARE TAKEN BEFORE ANYTHING IS PRINTED, so a failure of
	// either leaves the report unwritten. A failure here is the failure
	// `status` has always given for a listing it could not complete; there is
	// no new failure mode.
	unqualified, err := pr.UnqualifiedQueues()
	if err != nil {
		return err
	}
	bells := bellStreaks(rows)
	trouble := map[string]string{}
	var noRow []string
	for _, f := range model.Findings(rows, unreadable, queues) {
		switch f.Kind {
		case model.DeadPID:
			trouble[f.Endpoint] = "pid dead, next beat reaps the row; queue kept"
		case model.MissingQueue:
			trouble[f.Endpoint] = "queue missing, next beat repairs it"
		case model.UnreadableRow:
			trouble[f.Endpoint] = fmt.Sprintf("row unreadable: %v", f.Err)
		case model.QueueNoRow:
			noRow = append(noRow, f.Endpoint)
		}
	}
	// Every seat the ledger names, readable or not, in one order.
	seats := make([]string, 0, len(rows)+len(unreadable))
	for _, r := range rows {
		seats = append(seats, r.Endpoint)
	}
	for _, u := range unreadable {
		seats = append(seats, u.Endpoint)
	}
	sort.Strings(seats)
	for _, e := range seats {
		state, wrong := trouble[e]
		if !wrong {
			state = "row ok, queue ok"
		}
		// The bell field is appended to whatever the row already says. A seat
		// can have a missing queue AND mail nobody could announce, and the
		// operator needs both: the next beat repairs the one and repairs
		// nothing about the other.
		if s, ok := bells[e]; ok {
			state += ", " + s.words()
		}
		// A CODEX BELL THAT WAITED TOO LONG IS SAID HERE, where people look,
		// and not only in the seat's delivery log (#267).
		if w := mcpserve.CodexStale(e, time.Now()); w != "" {
			state += ", " + w
		}
		if _, err := fmt.Fprintf(w, "%s: %s\n", e, state); err != nil {
			return err
		}
	}
	for _, q := range noRow {
		if _, err := fmt.Fprint(w, queueNoRowLine(q)); err != nil {
			return err
		}
	}
	// The raw object name, because there is no endpoint to print. The line
	// names the broker's tool rather than the sweep: an unqualified name does
	// not say which deployment made the queue, so this one must not remove it.
	for _, q := range unqualified {
		if _, err := fmt.Fprintf(w, "%s: queue with an unqualified name; the sweep cannot see it; remove it with the broker's own tool\n", q); err != nil {
			return err
		}
	}
	return nil
}

// bellState is what the record says about one seat's bell, said in one field.
type bellState struct {
	try, of int
	result  string
	reason  string
	ts      string

	// The end of the streak. stopped says the bell made all its tries. rang
	// is how many of them reached the pane and last is the final try's
	// result, both from the give-up line. A give-up line from before those
	// two fields existed leaves last empty, and the row says what it can.
	stopped bool
	rang    int
	last    string

	// heldSince is the stamp of the first `held` try in the run of them that
	// the latest try ends, or "" when the latest try was not held. A receiver
	// that still holds the bell answers `held` at every recheck, and "since"
	// is when it first said so, not when it last did.
	heldSince string

	// slow says that the seat's bell is over its hourly cap now.
	slow bool
}

// words is the field as the row prints it.
//
// IT LEADS WITH THE MAIL AND NOT WITH THE BELL. What the operator has to act
// on is mail nobody has read; how far a bell got is the detail under it.
//
// A FINISHED STREAK SAYS HOW MANY TRIES RANG. "Gave up" read as "the seat was
// never told", which is one of the two states a finished streak can be in. A
// bell that rang and was not answered is a different fact from a bell that
// never rang, and they want different repairs: the first is a seat that is not
// looking, the second is a bell that is broken or a pane that is busy.
//
// A HELD STREAK IS NOT AN UNANSWERED ONE (#228). The seat's own receiver has
// the bell and is waiting until it is safe to deliver it. "Not answered" and
// "none rang" would both send the operator after a broken bell that is not
// broken, so the row says who holds it and since when.
//
// A SLOW BELL SAYS SO, whatever its last try came to: mail that waits a few
// minutes for a ring is then expected.
func (s bellState) words() string {
	if s.slow {
		return s.state() + "; the bell is slow: over the hourly cap, one ring in 5 minutes"
	}
	return s.state()
}

// state is words without the slow state.
func (s bellState) state() string {
	if !s.stopped && s.result == "held" {
		return fmt.Sprintf("mail unread, held by the seat's receiver since %s", s.heldSince)
	}
	if !s.stopped && s.result == "slowed" {
		return fmt.Sprintf("mail unread, no ring at %s, retry pending", s.ts)
	}
	if !s.stopped && s.result == "skipped" {
		return fmt.Sprintf("mail unread, bell %s at %s, retry pending", s.lastWords(), s.ts)
	}
	if !s.stopped {
		return fmt.Sprintf("mail unread, bell tried %d of %d, last %s at %s",
			s.try, s.of, s.lastWords(), s.ts)
	}
	if s.last == "" {
		// A give-up line that does not carry the two fields. It knows only
		// that the streak ended, which is the old wording exactly.
		return fmt.Sprintf("mail unread, bell gave up at %s after %d tries", s.ts, s.of)
	}
	rang := fmt.Sprintf("%d rang", s.rang)
	if s.rang == 0 {
		rang = "none rang"
	}
	return fmt.Sprintf("mail unread, bell made %d of %d tries, %s, last %s at %s; no more until new mail",
		s.of, s.of, rang, s.lastWords(), s.ts)
}

// lastWords is the final try's result, with the notifier's own reason under it
// where there is one. A try that rang has no reason.
//
// THE GIVE-UP LINE CARRIES THE WORD AND NOT THE REASON, so the reason comes
// from the try line before it, and only when the two words agree.
func (s bellState) lastWords() string {
	word, reason := s.result, s.reason
	if s.last != "" {
		word = s.last
		if s.last != s.result {
			reason = ""
		}
	}
	if reason != "" {
		return fmt.Sprintf("%s (%s)", word, reason)
	}
	return word
}

// bellStreaks is the THIRD FACT of the report: for each registered seat, the
// bell streak that still stands.
//
// `row ok, queue ok` answers two questions — the registry row exists, and the
// queue exists. Neither of them says the seat's operator can be told that mail
// arrived. On 2026-09-11 two seats were registered and attending with a dead
// bell, and `status` said nothing was wrong (#79). The message log carries the
// bell's seat events, and this reads them.
//
// THE FIELD IS THERE ONLY WHILE THE SEAT HAS UNREAD MAIL, and the record is
// what says so: the bell rang for mail, and no `read` by that seat came after
// the last try. A seat that read its mail loses the field, whatever the bell
// did — which is the same read bound the failure field had, now carrying the
// whole of the meaning (#144).
//
// A streak also has to be LATER THAN THE REGISTRATION. That bound drops a
// streak from a previous occupant of the endpoint, whose bell is not this
// seat's bell.
//
// The last line wins, and "last" is the order the lines were appended in
// rather than the order of their stamps. The log is append-only and every
// writer stamps a line as it writes it, so the two agree; where a clock has
// stepped, the record's own order is the one this reports.
//
// AN OLD `bell-failed` LINE IS IGNORED. No build writes one, it carries no
// count, and the state it reported — a streak that ended — is not a state this
// field has any more.
func bellStreaks(rows []*model.Registration) map[string]bellState {
	out := map[string]bellState{}
	// A LOG THAT CANNOT BE READ ADDS NOTHING AND FAILS NOTHING. An absent
	// directory, an unreadable one — the report still owes the operator the
	// two facts it has always given, and a deployment that has never sent a
	// message has no log at all. Losing the field is the right cost here;
	// losing the report is not.
	events, err := loc.ReadEvents(loc.LogDir())
	if err != nil {
		return out
	}
	streak := map[string]bellState{}
	lastRead := map[string]time.Time{}
	slow, now := map[string]bool{}, time.Now()
	for _, ev := range events {
		at, ok := ev.At()
		if !ok {
			continue
		}
		switch {
		case ev.Seat != "" && ev.Status == "bell-try":
			// A try replaces whatever stood, including a give-up: a new streak
			// opens at try 1 and the bell is trying again.
			prev := streak[ev.Seat]
			next := bellState{
				try: ev.Try, of: ev.Of, result: ev.Result, reason: ev.Reason, ts: ev.TS,
			}
			// A HELD TRY AFTER A HELD TRY keeps the first one's stamp: the
			// receiver has held the bell since then.
			if ev.Result == "held" {
				next.heldSince = ev.TS
				if !prev.stopped && prev.result == "held" && prev.heldSince != "" {
					next.heldSince = prev.heldSince
				}
			}
			streak[ev.Seat] = next
		case ev.SlowAt(now):
			slow[ev.Seat] = true
		case ev.Seat != "" && ev.Status == "bell-gave-up":
			s := streak[ev.Seat]
			s.stopped, s.of, s.ts = true, ev.After, ev.TS
			s.rang, s.last = ev.Rang, ev.Last
			streak[ev.Seat] = s
		case ev.UID != "" && ev.Status == "read" && ev.By != "":
			if at.After(lastRead[ev.By]) {
				lastRead[ev.By] = at
			}
		}
	}
	for _, r := range rows {
		s, ok := streak[r.Endpoint]
		if !ok {
			continue
		}
		at, _ := loc.Event{TS: s.ts}.At() // parsed above; a line that failed it is not in the map
		// A registration this code cannot parse is not a bound it can apply,
		// so the streak is not reported rather than reported unbounded.
		reg, err := time.Parse(time.RFC3339, r.Registered)
		if err != nil {
			continue
		}
		// THE TWO STAMPS HAVE DIFFERENT PRECISION. A registration is written
		// in milliseconds; a bell line in whole seconds. The server registers
		// and then rings the backlog with no window, so a notifier that is
		// dead at startup fails within the same second, and a strict "after
		// the registration" comparison hides exactly the failure #79 was
		// opened for (Assayer F1, 2026-09-16: 82ms after → hidden). So the
		// streak is hidden only when it is before the registration's own
		// second.
		if at.Before(reg.Truncate(time.Second)) {
			continue
		}
		if lastRead[r.Endpoint].After(at) {
			continue
		}
		s.slow = slow[r.Endpoint]
		out[r.Endpoint] = s
	}
	return out
}
