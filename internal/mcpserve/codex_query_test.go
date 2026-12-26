package mcpserve

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCodexQueueRecheckTable(t *testing.T) {
	for _, tc := range []struct {
		name, state           string
		loaded, known, queued bool
		want                  codexHoldDecision
	}{
		{"gone", "", false, false, false, codexFindAgain},
		{"not loaded", "notLoaded", true, false, false, codexFindAgain},
		{"active", "active", true, true, false, codexKeepHolding},
		{"idle and queued", "idle", true, true, true, codexKeepHolding},
		{"idle and spent", "idle", true, true, false, codexLineSpent},
		{"error and spent", "systemError", true, true, false, codexLineSpent},
		{"idle and unknown", "idle", true, false, false, codexKeepHolding},
		{"unrecognized", "next", true, true, false, codexKeepHolding},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := decideCodexHold(tc.loaded, tc.state, tc.known, tc.queued); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestCodexFixedAddressChecksLoadedBeforeQueueing(t *testing.T) {
	for _, tc := range []struct {
		name   string
		loaded bool
		err    error
	}{
		{"open", true, nil},
		{"closed", false, nil},
		{"unavailable", false, errors.New("private probe detail")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin, rec := fakeCodex(t, 0, queuedFor(codexSeatUUID), "", 0)
			t.Setenv("LOC_CODEX", bin)
			n, logged := codexNotifierFor(t)
			n.loaded = func(_, _ string) (bool, error) { return tc.loaded, tc.err }
			err := n.Ring(seat, codexSeatUUID, codexBell, "")
			if !tc.loaded && tc.err == nil {
				if err == nil || !strings.Contains(err.Error(), "not open") {
					t.Fatalf("closed thread: %v", err)
				}
				if _, err := os.Stat(rec); !os.IsNotExist(err) {
					t.Fatal("the closed thread was sent a line")
				}
				return
			}
			if err != nil || argv(t, rec)[0] != "queue" {
				t.Fatalf("the fixed address did not queue: %v", err)
			}
			report, err := ReadCodexState(seat)
			if err != nil || report.OpenUnchecked != (tc.err != nil) {
				t.Fatalf("unchecked queue state: %+v, %v", report, err)
			}
			line := CodexStatusLine(seat, time.Now())
			if strings.Contains(line, "not checked that it is open") != (tc.err != nil) {
				t.Fatalf("unchecked queue status: %q", line)
			}
			log := strings.Join(*logged, "\n")
			if strings.Contains(log, "private probe detail") || strings.Contains(log, "not checked that it is open") != (tc.err != nil) {
				t.Fatalf("checked status or privacy wrong: %q", log)
			}
		})
	}
}

func TestCodexQuestionsPageAndDiscardPrivateText(t *testing.T) {
	var requests []string
	s := codexQueries{call: func(method string, params any, out any) error {
		b, err := json.Marshal(params)
		if err != nil {
			return err
		}
		requests = append(requests, method+" "+string(b))
		replies := []string{
			`{"data":["` + codexOtherUUID + `"],"nextCursor":"second"}`,
			`{"data":["` + codexSeatUUID + `"],"nextCursor":null}`,
			`{"thread":{"id":"` + codexSeatUUID + `","status":{"type":"idle"},"preview":"PRIVATE_FIXTURE"}}`,
			`{"data":[{"id":"line-one","text":"PRIVATE_FIXTURE"}],"nextCursor":"more"}`,
			`{"data":[{"id":"line-two"}]}`,
		}
		return json.Unmarshal([]byte(replies[len(requests)-1]), out)
	}}
	loaded, err := s.loaded()
	if err != nil || !sameStrings(loaded, []string{codexOtherUUID, codexSeatUUID}) {
		t.Fatalf("loaded: %v, %v", loaded, err)
	}
	state, err := s.state(codexSeatUUID)
	if err != nil || state != "idle" {
		t.Fatalf("state: %v, %v", state, err)
	}
	lines, err := s.queued(codexSeatUUID)
	if err != nil || !sameStrings(lines, []string{"line-one", "line-two"}) {
		t.Fatalf("queued: %v, %v", lines, err)
	}
	if !strings.Contains(requests[1], `"cursor":"second"`) ||
		!strings.Contains(requests[2], `"includeTurns":false`) ||
		!strings.Contains(requests[4], `"cursor":"more"`) ||
		strings.Contains(strings.Join(requests, "\n"), "PRIVATE_FIXTURE") {
		t.Fatalf("unexpected requests: %v", requests)
	}
}

func TestCodexFolderSelectsOnlyOneOpenRoot(t *testing.T) {
	folder := t.TempDir()
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(folder, alias); err != nil {
		t.Fatal(err)
	}
	replies := map[string]map[string]any{
		codexSeatUUID: {"id": codexSeatUUID, "cwd": folder, "status": map[string]string{"type": "idle"}, "ephemeral": false, "source": "cli"},
		codexOtherUUID: {"id": codexOtherUUID, "cwd": alias, "status": map[string]string{"type": "idle"},
			"ephemeral": false, "source": map[string]any{"subAgent": map[string]any{"thread_spawn": map[string]any{"parent_thread_id": codexSeatUUID}}}},
	}
	q := codexQueries{call: func(method string, params any, out any) error {
		switch method {
		case "thread/loaded/list":
			return json.Unmarshal([]byte(`{"data":["`+codexSeatUUID+`","`+codexOtherUUID+`"]}`), out)
		case "thread/read":
			id := params.(map[string]any)["threadId"].(string)
			data, err := json.Marshal(map[string]any{"thread": replies[id]})
			if err != nil {
				return err
			}
			return json.Unmarshal(data, out)
		default:
			t.Fatalf("unexpected method %q", method)
			return nil
		}
	}}
	if id, err := q.folderThread(alias); err != nil || id != codexSeatUUID {
		t.Fatalf("symlink and child: %q, %v", id, err)
	}
	other := replies[codexOtherUUID]
	replies[codexOtherUUID] = nil
	if _, err := q.folderThread(folder); err == nil || !strings.Contains(err.Error(), "could not read loaded conversation "+codexOtherUUID) {
		t.Fatalf("failed thread/read should withhold selection: %v", err)
	}
	replies[codexOtherUUID] = other
	replies[codexOtherUUID]["source"] = "cli"
	if _, err := q.folderThread(folder); err == nil || !strings.Contains(err.Error(), codexOtherUUID) {
		t.Fatalf("two open root sessions: %v", err)
	}
	replies[codexOtherUUID]["ephemeral"] = true
	replies[codexSeatUUID]["status"] = map[string]string{"type": "notLoaded"}
	if _, err := q.folderThread(folder); err == nil || !strings.Contains(err.Error(), "no open") {
		t.Fatalf("only ephemeral or unloaded sessions: %v", err)
	}
}

func scriptedCodexProxy(t *testing.T, replies map[string]string) (*codexProxy, func() []string) {
	t.Helper()
	client, server := net.Pipe()
	t.Cleanup(func() { client.Close(); server.Close() })
	_ = client.SetDeadline(time.Now().Add(3 * time.Second))
	_ = server.SetDeadline(time.Now().Add(3 * time.Second))
	observed := make(chan []string, 1)
	go func() {
		var calls []string
		defer func() { observed <- calls; server.Close() }()
		reader := bufio.NewReader(server)
		req, err := http.ReadRequest(reader)
		if err != nil {
			return
		}
		input := req.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
		accept := sha1.Sum([]byte(input))
		fmt.Fprintf(server, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", base64.StdEncoding.EncodeToString(accept[:]))
		for range 2 + len(replies) {
			var head [2]byte
			if _, err := io.ReadFull(reader, head[:]); err != nil || head[0] != 0x81 || head[1]&0x80 == 0 {
				return
			}
			size := int(head[1] & 127)
			if size == 126 {
				var extended [2]byte
				if _, err := io.ReadFull(reader, extended[:]); err != nil {
					return
				}
				size = int(binary.BigEndian.Uint16(extended[:]))
			} else if size == 127 {
				return
			}
			var mask [4]byte
			if _, err := io.ReadFull(reader, mask[:]); err != nil {
				return
			}
			message := make([]byte, size)
			if _, err := io.ReadFull(reader, message); err != nil {
				return
			}
			for i := range message {
				message[i] ^= mask[i%4]
			}
			calls = append(calls, string(message))
			var call struct {
				ID     int
				Method string
			}
			if json.Unmarshal(message, &call) != nil {
				return
			}
			if call.Method == "initialized" {
				continue
			}
			result := replies[call.Method]
			if call.Method == "initialize" {
				result = "{}"
			}
			if result == "" {
				return
			}
			body := fmt.Sprintf(`{"id":%d,"result":%s}`, call.ID, result)
			frame := []byte{0x81}
			if len(body) < 126 {
				frame = append(frame, byte(len(body)))
			} else {
				frame = binary.BigEndian.AppendUint16(append(frame, 126), uint16(len(body)))
			}
			if _, err := server.Write(append(frame, body...)); err != nil {
				return
			}
		}
	}()
	return &codexProxy{in: client, out: bufio.NewReader(client)}, func() []string {
		client.Close()
		return <-observed
	}
}

func TestCodexProxyRefusesCallsItDoesNotNeed(t *testing.T) {
	proxy, observed := scriptedCodexProxy(t, map[string]string{"thread/loaded/list": `{"data":[]}`})
	if err := proxy.initialize(); err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"turn/start", "thread/queue/add", "thread/queue/start", "thread/queue/update", "thread/queue/reorder"} {
		if err := proxy.call(method, nil, nil); !errors.Is(err, errCodexQuery) {
			t.Fatalf("%s returned %v", method, err)
		}
	}
	if _, err := (codexQueries{call: proxy.call}).loaded(); err != nil {
		t.Fatal(err)
	}
	want := []string{
		`{"id":1,"method":"initialize","params":{"capabilities":{"experimentalApi":true},"clientInfo":{"name":"locutorium","version":"1"}}}`,
		`{"method":"initialized"}`,
		`{"id":2,"method":"thread/loaded/list","params":{}}`,
	}
	if got := observed(); !sameStrings(got, want) {
		t.Fatalf("requests: %v, want %v", got, want)
	}
}

func TestCodexNotifierRechecksItsQueuedLineThroughAppServer(t *testing.T) {
	const own = "known-line"
	loaded := `{"data":["` + codexSeatUUID + `"]}`
	state := func(s string) string {
		return `{"thread":{"id":"` + codexSeatUUID + `","status":{"type":"` + s + `"},"preview":"PRIVATE_FIXTURE"}}`
	}
	for _, tc := range []struct {
		name, loaded, state, queue string
		want                       codexHoldDecision
	}{
		{"own line queued", loaded, state("idle"), `{"data":[{"id":"` + own + `","text":"PRIVATE_FIXTURE"}]}`, codexKeepHolding},
		{"only a different line queued", loaded, state("idle"), `{"data":[{"id":"other-line"}]}`, codexLineSpent},
		{"not listed", `{"data":[]}`, "", "", codexFindAgain},
		{"not loaded", loaded, state("notLoaded"), "", codexFindAgain},
		{"active", loaded, state("active"), "", codexKeepHolding},
		{"unknown queue", loaded, state("systemError"), `{"error":"PRIVATE_FIXTURE"}`, codexKeepHolding},
		{"broken thread", loaded, `{}`, "", codexKeepHolding},
	} {
		t.Run(tc.name, func(t *testing.T) {
			replies := map[string]string{"thread/loaded/list": tc.loaded}
			methods := []string{"initialize", "initialized", "thread/loaded/list"}
			for _, reply := range []struct{ method, data string }{
				{"thread/read", tc.state}, {"thread/queue/list", tc.queue},
			} {
				if reply.data != "" {
					replies[reply.method] = reply.data
					methods = append(methods, reply.method)
				}
			}
			proxy, observed := scriptedCodexProxy(t, replies)
			n, log := codexNotifierFor(t)
			n.pending = codexState{Binary: "fake", Thread: codexSeatUUID, Queued: own}
			n.query = func(binary string, ask func(codexQueries) error) error {
				if binary != "fake" {
					t.Fatalf("recheck targeted binary %q", binary)
				}
				if err := proxy.initialize(); err != nil {
					return err
				}
				return ask(codexQueries{call: proxy.call})
			}
			if got := n.recheckCodex(); got != tc.want {
				t.Fatalf("decision %v, want %v", got, tc.want)
			}
			var got []string
			for _, data := range observed() {
				var call struct {
					Method string
					Params struct {
						ThreadID     string
						IncludeTurns *bool
					}
				}
				if err := json.Unmarshal([]byte(data), &call); err != nil {
					t.Fatal(err)
				}
				got = append(got, call.Method)
				if (call.Method == "thread/read" || call.Method == "thread/queue/list") && call.Params.ThreadID != codexSeatUUID {
					t.Fatalf("recheck targeted wrong thread: %s", data)
				}
				if call.Method == "thread/read" && (call.Params.IncludeTurns == nil || *call.Params.IncludeTurns) {
					t.Fatalf("recheck asked for turn contents: %s", data)
				}
			}
			if !sameStrings(got, methods) || len(*log) != 0 {
				t.Fatalf("calls %v, want %v; log %v", got, methods, *log)
			}
		})
	}
}

func TestCodexBell_FolderRecoveryDoesNotQueueUntilAConversationOpens(t *testing.T) {
	dir := home(t, "provider = none\n")
	f := &fake{unread: 1}
	b, sch, _ := retryBell(t, f, func() time.Time { return bellRecordClock })
	folder := t.TempDir()
	b.s.address = "folder:" + folder
	bin, rec := filepath.Join(folder, "codex"), filepath.Join(folder, "calls")
	script := `#!/bin/sh
[ "$1" = queue ] || exit 1
printf '%s\n' "$3" >> "$CODEX_QUEUE_FIXTURE_LOG"
printf 'Queued message one for thread %s.\n' "$3"
`
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LOC_CODEX", bin)
	t.Setenv("CODEX_QUEUE_FIXTURE_LOG", rec)
	thread := codexSeatUUID
	n := &codexNotifier{log: func(string) {}, folder: func(_, _ string) (string, error) {
		if thread == "" {
			return "", errors.New("no open Codex conversation; bell not delivered")
		}
		return thread, nil
	}}
	proxy, observed := scriptedCodexProxy(t, map[string]string{"thread/loaded/list": `{"data":[]}`})
	n.query = func(_ string, ask func(codexQueries) error) error {
		if err := proxy.initialize(); err != nil {
			return err
		}
		return ask(codexQueries{call: proxy.call})
	}
	b.s.d.Notify = n
	b.arrived("workshop.binder")
	b.fire()
	thread = ""
	sch.run(t, len(sch.delays())-1)
	if got := observed(); len(got) != 3 {
		t.Fatalf("unloaded conversation needed only one read-only query: %v", got)
	}
	if got := argv(t, rec); !sameStrings(got, []string{codexSeatUUID}) {
		t.Fatalf("queued to a closed conversation: %v", got)
	}
	if got := results(t, dir); !sameStrings(got, []string{"1/3 rang", "2/3 failed"}) {
		t.Fatalf("unloaded conversation did not record a failed try: %v", got)
	}
	thread = codexOtherUUID
	sch.run(t, len(sch.delays())-1)
	if got := argv(t, rec); !sameStrings(got, []string{codexSeatUUID, codexOtherUUID}) {
		t.Fatalf("replacement conversation did not receive the next bell: %v", got)
	}
}

func TestCodexLoadedRejectsMissingData(t *testing.T) {
	q := codexQueries{call: func(_ string, _ any, out any) error {
		return json.Unmarshal([]byte(`{"nextCursor":null}`), out)
	}}
	if _, err := q.loaded(); !errors.Is(err, errCodexQuery) {
		t.Fatalf("missing data was accepted: %v", err)
	}
}

func TestCodexQueryDeadlineClosesWrapperPipes(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "codex")
	// The child inherits stdout, so killing only its wrapper does not give
	// the WebSocket reader EOF.
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nsleep 7 &\nwait\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_, err := codexConversationLoaded(bin, codexSeatUUID)
	if elapsed := time.Since(start); !errors.Is(err, errCodexQuery) || elapsed > 6*time.Second {
		t.Fatalf("wrapper held the proxy pipes past their deadline: %v, %v", elapsed, err)
	}
}
