package mcpserve

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"slices"
	"time"
)

type codexHoldDecision uint8

const (
	codexKeepHolding codexHoldDecision = iota
	codexFindAgain
	codexLineSpent
)

func decideCodexHold(loaded bool, state string, queueKnown, lineQueued bool) codexHoldDecision {
	if !loaded || state == "notLoaded" {
		return codexFindAgain
	}
	if (state == "idle" || state == "systemError") && queueKnown && !lineQueued {
		return codexLineSpent
	}
	return codexKeepHolding
}

var errCodexQuery = errors.New("cannot ask Codex which conversation is open")

type codexQueries struct {
	call func(method string, params any, out any) error
}

func (q codexQueries) loaded() ([]string, error) {
	return codexPages[string](q, "thread/loaded/list", "")
}

func (q codexQueries) state(id string) (string, error) {
	var reply struct {
		Thread struct {
			ID     string
			Status struct{ Type string }
		}
	}
	err := q.call("thread/read", map[string]any{"threadId": id, "includeTurns": false}, &reply)
	if err != nil || reply.Thread.ID != id || reply.Thread.Status.Type == "" {
		return "", errCodexQuery
	}
	return reply.Thread.Status.Type, nil
}

func (q codexQueries) queued(id string) ([]string, error) {
	rows, err := codexPages[struct{ ID string }](q, "thread/queue/list", id)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		if row.ID == "" {
			return nil, errCodexQuery
		}
		ids = append(ids, row.ID)
	}
	return ids, nil
}

func codexPages[T any](q codexQueries, method, id string) ([]T, error) {
	params := map[string]string{}
	if id != "" {
		params["threadId"] = id
	}
	var all []T
	seen := map[string]bool{}
	for {
		var page struct {
			Data       []T
			NextCursor string
		}
		if err := q.call(method, params, &page); err != nil || page.Data == nil {
			return nil, errCodexQuery
		}
		all = append(all, page.Data...)
		if page.NextCursor == "" {
			return all, nil
		}
		if seen[page.NextCursor] {
			return nil, errCodexQuery
		}
		seen[page.NextCursor] = true
		params["cursor"] = page.NextCursor
	}
}

func codexConversationLoaded(bin, id string) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "app-server", "proxy")
	cmd.WaitDelay = time.Second
	in, err := cmd.StdinPipe()
	if err != nil {
		return false, errCodexQuery
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		in.Close()
		return false, errCodexQuery
	}
	if err := cmd.Start(); err != nil {
		in.Close()
		out.Close()
		return false, errCodexQuery
	}
	defer func() {
		in.Close()
		out.Close()
		cancel()
		_ = cmd.Wait()
	}()
	// A wrapper's child can inherit stdout after CommandContext kills the
	// wrapper. Close our pipe ends at the deadline to release blocked I/O.
	stop := context.AfterFunc(ctx, func() {
		_ = in.Close()
		_ = out.Close()
	})
	defer stop()
	peer := codexProxy{in: in, out: bufio.NewReader(out)}
	if err := peer.initialize(); err != nil {
		return false, errCodexQuery
	}
	ids, err := (codexQueries{call: peer.call}).loaded()
	if err != nil {
		return false, errCodexQuery
	}
	for _, found := range ids {
		if !codexUUID.MatchString(found) {
			return false, errCodexQuery
		}
	}
	return slices.Contains(ids, id), nil
}

// The Codex proxy passes WebSocket frames over its own stdin and stdout. It
// is a short-lived, read-only client. Daemon error text never leaves it.
type codexProxy struct {
	in  io.Writer
	out *bufio.Reader
	id  int
}

const codexResponseLimit = 4 << 20

func (p *codexProxy) initialize() error {
	var nonce [16]byte
	rand.Read(nonce[:])
	key := base64.StdEncoding.EncodeToString(nonce[:])
	if _, err := fmt.Fprintf(p.in, "GET / HTTP/1.1\r\nHost: localhost\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n", key); err != nil {
		return errCodexQuery
	}
	response, err := http.ReadResponse(p.out, nil)
	accept := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	if err != nil || response.StatusCode != http.StatusSwitchingProtocols ||
		response.Header.Get("Sec-WebSocket-Accept") != base64.StdEncoding.EncodeToString(accept[:]) {
		return errCodexQuery
	}
	if err := p.call("initialize", map[string]any{
		"clientInfo":   map[string]string{"name": "locutorium", "version": "1"},
		"capabilities": map[string]bool{"experimentalApi": true},
	}, nil); err != nil {
		return errCodexQuery
	}
	return p.writeFrame(1, []byte(`{"method":"initialized"}`))
}

func (p *codexProxy) call(method string, params any, out any) error {
	switch method {
	case "initialize", "thread/loaded/list", "thread/read", "thread/queue/list":
	default:
		return errCodexQuery
	}
	p.id++
	req, err := json.Marshal(map[string]any{"id": p.id, "method": method, "params": params})
	if err != nil || p.writeFrame(1, req) != nil {
		return errCodexQuery
	}
	for {
		body, err := p.readMessage()
		if err != nil {
			return errCodexQuery
		}
		var reply struct {
			ID     *int
			Result json.RawMessage
			Error  json.RawMessage
		}
		if json.Unmarshal(body, &reply) != nil {
			return errCodexQuery
		}
		if reply.ID == nil || *reply.ID != p.id {
			continue
		}
		if len(reply.Error) > 0 || len(reply.Result) == 0 || bytes.Equal(reply.Result, []byte("null")) {
			return errCodexQuery
		}
		if out != nil && json.Unmarshal(reply.Result, out) != nil {
			return errCodexQuery
		}
		return nil
	}
}

func (p *codexProxy) writeFrame(op byte, data []byte) error {
	if len(data) > 65535 {
		return errCodexQuery
	}
	frame := []byte{0x80 | op}
	if len(data) < 126 {
		frame = append(frame, 0x80|byte(len(data)))
	} else {
		frame = binary.BigEndian.AppendUint16(append(frame, 0xfe), uint16(len(data)))
	}
	var mask [4]byte
	rand.Read(mask[:])
	frame = append(frame, mask[:]...)
	for i, b := range data {
		frame = append(frame, b^mask[i%4])
	}
	_, err := p.in.Write(frame)
	return err
}

func (p *codexProxy) readMessage() ([]byte, error) {
	var data []byte
	fragmented := false
	for {
		var hdr [2]byte
		if _, err := io.ReadFull(p.out, hdr[:]); err != nil || hdr[0]&0x70 != 0 || hdr[1]&0x80 != 0 {
			return nil, errCodexQuery
		}
		op, final := hdr[0]&15, hdr[0]&0x80 != 0
		size := uint64(hdr[1])
		var ext [8]byte
		switch size {
		case 126:
			if _, err := io.ReadFull(p.out, ext[:2]); err != nil {
				return nil, errCodexQuery
			}
			size = uint64(binary.BigEndian.Uint16(ext[:2]))
		case 127:
			if _, err := io.ReadFull(p.out, ext[:]); err != nil {
				return nil, errCodexQuery
			}
			size = binary.BigEndian.Uint64(ext[:])
		}
		if size > uint64(codexResponseLimit-len(data)) || (op >= 8 && (!final || size > 125)) {
			return nil, errCodexQuery
		}
		body := make([]byte, int(size))
		if _, err := io.ReadFull(p.out, body); err != nil {
			return nil, errCodexQuery
		}
		switch op {
		case 9:
			if err := p.writeFrame(10, body); err != nil {
				return nil, errCodexQuery
			}
			continue
		case 10:
			continue
		case 1:
			if fragmented {
				return nil, errCodexQuery
			}
		case 0:
			if !fragmented {
				return nil, errCodexQuery
			}
		default:
			return nil, errCodexQuery
		}
		data = append(data, body...)
		if final {
			return data, nil
		}
		fragmented = true
	}
}
