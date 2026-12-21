package mcpserve

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/tdebasis/locutorium/internal/config"
)

// A BELL THAT TYPES NOTHING.
//
// The tmux and herdr notifiers type into the agent's input box, so a bell can
// join a person's unsent draft and submit both, or land inside a sentence they
// are typing. Some runtimes offer another way in: a command the agent runs in
// the background wakes it when the command prints a line.
//
// `loc bells` is that command, and this notifier is its other end. The process
// that holds the seat opens a Unix socket; `loc bells` connects and prints
// each line it is handed. CONNECTED MEANS SOMEBODY IS LISTENING, and nothing
// else has to be kept in step with that: no lock, no file of old lines, no pid.
// The policy stays where it was. The window, the tries, the breaker and the
// record are the bell's (bell.go), whoever prints the line.

// What goes over the socket. The client says one of the first two, once. The
// holder then sends lines: a bell, or the reason it is hanging up.
const (
	bellsListen = "listen"
	bellsAsk    = "ask"

	bellsYes = "yes"
	bellsNo  = "no"

	bellsRing = "ring "
	bellsEnd  = "end "
)

// bellsWait bounds every step of the exchange that the other side answers at
// once, so that a stuck process on one side cannot hang the other.
const bellsWait = 2 * time.Second

// bellsConnectWait is how long `loc bells` keeps trying to connect. The agent
// can start it in the moment before the holder has opened the socket.
const bellsConnectWait = 5 * time.Second

// maxSocketPath is the longest path every supported system takes. macOS has
// room for 104 bytes with the ending zero; Linux has 108.
const maxSocketPath = 103

// errNobodyListens is a refusal a later ring can repair, so it is busy and not
// broken: the breaker gives the charge back, and the ring made when somebody
// connects cannot be suppressed by tries that nobody heard.
var errNobodyListens = errors.New("refused: nobody runs 'loc bells' for this seat")

// BellsSocket is the path of one seat's socket.
func BellsSocket(endpoint string) string {
	return filepath.Join(config.Home(), "run", endpoint+".bells")
}

// validBellsSocket refuses a path the system cannot bind, before the seat is
// registered. Registered first, the seat would read as reachable and no bell
// could ever reach it.
func validBellsSocket(endpoint string) error {
	if p := BellsSocket(endpoint); len(p) > maxSocketPath {
		return fmt.Errorf("the 'bells' listener cannot open %s: the path has %d bytes and a socket path holds %d; use a shorter LOC_HOME",
			p, len(p), maxSocketPath)
	}
	return nil
}

type bellsNotifier struct {
	log func(string)

	mu       sync.Mutex
	ln       net.Listener
	file     os.FileInfo
	path     string
	listener net.Conn
	closed   bool
}

// open makes the socket and answers on it until close. joined is called each
// time somebody begins to listen, because mail may have waited until then.
func (n *bellsNotifier) open(endpoint string, joined func()) error {
	path := BellsSocket(endpoint)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	// A HOLDER THAT WAS KILLED LEAVES ITS SOCKET BEHIND, and a bind to a path
	// that exists fails. The seat is registered to this process by now, so
	// whatever is there has no owner.
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	// Closing removes the file only when it is still this one (close).
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	if err := os.Chmod(path, 0o600); err != nil {
		_ = ln.Close()
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		_ = ln.Close()
		return err
	}
	n.mu.Lock()
	n.ln, n.file, n.path = ln, info, path
	n.mu.Unlock()
	go n.accept(ln, endpoint, joined)
	return nil
}

func (n *bellsNotifier) accept(ln net.Listener, endpoint string, joined func()) {
	for {
		c, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			// Out of descriptors, or an interrupted call. It passes.
			time.Sleep(100 * time.Millisecond)
			continue
		}
		go n.serve(c, endpoint, joined)
	}
}

func (n *bellsNotifier) serve(c net.Conn, endpoint string, joined func()) {
	_ = c.SetReadDeadline(time.Now().Add(bellsWait))
	in := bufio.NewReader(c)
	word, _ := in.ReadString('\n')
	switch strings.TrimSpace(word) {
	case bellsAsk:
		answer := bellsNo
		n.mu.Lock()
		if n.listener != nil {
			answer = bellsYes
		}
		n.mu.Unlock()
		_ = send(c, answer)
		_ = c.Close()
	case bellsListen:
		if !n.join(c) {
			return
		}
		// THE LINE IS WRITTEN AFTER joined() HAS READ THE BACKLOG, so a reader
		// of the log who sees it knows that mail sent from now on is an
		// arrival with a sender, not part of a blind count.
		joined()
		n.log(fmt.Sprintf("bells %s: 'loc bells' is listening", endpoint))
		// IT HAS NOTHING MORE TO SAY, so a read returns only when it is gone.
		_ = c.SetReadDeadline(time.Time{})
		_, _ = io.Copy(io.Discard, in)
		if n.leave(c) {
			n.log(fmt.Sprintf("bells %s: 'loc bells' ended; nothing wakes this agent until it runs again", endpoint))
		}
	default:
		_ = c.Close()
	}
}

// join makes c the one listener. THE NEWEST WINS. A runtime can open a new
// conversation and leave the old one's background command running. Refusing the
// new one would ring a conversation nobody is in.
func (n *bellsNotifier) join(c net.Conn) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.closed {
		hangUp(c, "the seat was given up")
		return false
	}
	if n.listener != nil {
		hangUp(n.listener, "a newer 'loc bells' took over; do not start this one again")
	}
	n.listener = c
	return true
}

// leave forgets c, and reports whether it was still the listener.
func (n *bellsNotifier) leave(c net.Conn) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	_ = c.Close()
	if n.listener != c {
		return false
	}
	n.listener = nil
	return !n.closed
}

// Ring hands the line to whoever listens. "Rang" therefore means that
// `loc bells` was given the line, and not that the agent began a turn.
func (n *bellsNotifier) Ring(endpoint, _, bell, _ string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.listener == nil {
		n.log(fmt.Sprintf("nudge %s %v", endpoint, errNobodyListens))
		return busyRefusal{errNobodyListens}
	}
	if err := send(n.listener, bellsRing+bell); err != nil {
		_ = n.listener.Close()
		n.listener = nil
		n.log(fmt.Sprintf("nudge %s refused: 'loc bells' did not take the line: %v", endpoint, err))
		return busyRefusal{errors.New("refused: 'loc bells' did not take the line")}
	}
	n.log(fmt.Sprintf("nudge %s rang '%s' (through 'loc bells')", endpoint, bell))
	return nil
}

func (n *bellsNotifier) close() {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.closed = true
	if n.listener != nil {
		hangUp(n.listener, "the seat was given up")
		n.listener = nil
	}
	if n.ln == nil {
		return
	}
	_ = n.ln.Close()
	// A later holder of the same seat may have put its own socket here.
	if now, err := os.Lstat(n.path); err == nil && os.SameFile(now, n.file) {
		_ = os.Remove(n.path)
	}
}

func send(c net.Conn, line string) error {
	_ = c.SetWriteDeadline(time.Now().Add(bellsWait))
	_, err := io.WriteString(c, line+"\n")
	return err
}

func hangUp(c net.Conn, why string) {
	_ = send(c, bellsEnd+why)
	_ = c.Close()
}

// Bells connects to the seat's holder and writes each bell to w, one line
// each, until the holder hangs up. It returns why it ended, always as an
// error. An agent that is still running starts it again, unless the reason says
// not to: each start costs the agent a turn, and with no holder it would go on
// for ever.
func Bells(endpoint string, w io.Writer) error {
	c, err := dialBells(endpoint, bellsConnectWait)
	if err != nil {
		return fmt.Errorf("no bells for '%s': nothing holds this seat with LOC_LISTENER_TYPE=%s; do not start this again until the seat is held (%v)", endpoint, ListenerBells, err)
	}
	defer c.Close()
	if err := send(c, bellsListen); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "listening for %s\n", endpoint); err != nil {
		return err
	}
	in := bufio.NewReader(c)
	for {
		line, err := in.ReadString('\n')
		if err != nil {
			return errors.New("bells ended: the process that holds the seat is gone")
		}
		line = strings.TrimSuffix(line, "\n")
		if why, ok := strings.CutPrefix(line, bellsEnd); ok {
			return fmt.Errorf("bells ended: %s", why)
		}
		if bell, ok := strings.CutPrefix(line, bellsRing); ok {
			if _, err := fmt.Fprintln(w, bell); err != nil {
				return err
			}
		}
	}
}

func dialBells(endpoint string, wait time.Duration) (net.Conn, error) {
	for deadline := time.Now().Add(wait); ; time.Sleep(100 * time.Millisecond) {
		c, err := net.DialTimeout("unix", BellsSocket(endpoint), bellsWait)
		if err == nil || !time.Now().Before(deadline) {
			return c, err
		}
	}
}

// BellsHeard asks the holder whether anybody runs `loc bells` for the seat. An
// error means the question could not be put, which is not a no.
func BellsHeard(endpoint string) (bool, error) {
	c, err := dialBells(endpoint, 0)
	if err != nil {
		return false, err
	}
	defer c.Close()
	if err := send(c, bellsAsk); err != nil {
		return false, err
	}
	_ = c.SetReadDeadline(time.Now().Add(bellsWait))
	answer, err := bufio.NewReader(c).ReadString('\n')
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(answer) == bellsYes, nil
}
