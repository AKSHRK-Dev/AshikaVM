package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"
)

// qmp: QEMU's control socket. Replies are matched by id; events go to events.
type qmp struct {
	conn    net.Conn
	mu      sync.Mutex
	nextID  int
	waiting map[string]chan qmpReply
	events  chan qmpEvent
	closed  chan struct{}
}

type qmpReply struct {
	Return json.RawMessage `json:"return"`
	Error  *struct {
		Class string `json:"class"`
		Desc  string `json:"desc"`
	} `json:"error"`
	ID    string          `json:"id"`
	Event string          `json:"event"`
	Data  json.RawMessage `json:"data"`
}

type qmpEvent struct {
	Name string
	Data json.RawMessage
}

// dialUnix: QEMU makes its sockets right after it starts; wait for them while it runs.
func dialUnix(path string, alive func() bool, wait time.Duration) (net.Conn, error) {
	deadline := time.Now().Add(wait)
	for {
		conn, err := net.Dial("unix", path)
		if err == nil {
			return conn, nil
		}
		if time.Now().After(deadline) || !alive() {
			return nil, err
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func dialQMP(path string, alive func() bool) (*qmp, error) {
	conn, err := dialUnix(path, alive, 30*time.Second)
	if err != nil {
		return nil, err
	}
	q := &qmp{conn: conn, waiting: map[string]chan qmpReply{}, events: make(chan qmpEvent, 64), closed: make(chan struct{})}
	r := bufio.NewReaderSize(conn, 1<<16)
	if _, err := r.ReadBytes('\n'); err != nil { // greeting
		conn.Close()
		return nil, err
	}
	go q.read(r)
	if _, err := q.call("qmp_capabilities", nil); err != nil {
		conn.Close()
		return nil, err
	}
	return q, nil
}

func (q *qmp) read(r *bufio.Reader) {
	defer close(q.closed)
	for {
		b, err := r.ReadBytes('\n')
		if err != nil {
			return
		}
		var m qmpReply
		if json.Unmarshal(b, &m) != nil {
			continue
		}
		if m.Event != "" {
			select {
			case q.events <- qmpEvent{m.Event, m.Data}:
			default:
			}
			continue
		}
		q.mu.Lock()
		ch := q.waiting[m.ID]
		delete(q.waiting, m.ID)
		q.mu.Unlock()
		if ch != nil {
			ch <- m
		}
	}
}

func (q *qmp) call(cmd string, args any) (json.RawMessage, error) {
	q.mu.Lock()
	q.nextID++
	id := fmt.Sprintf("avm-%d", q.nextID)
	ch := make(chan qmpReply, 1)
	q.waiting[id] = ch
	q.mu.Unlock()
	msg := map[string]any{"execute": cmd, "id": id}
	if args != nil {
		msg["arguments"] = args
	}
	b, _ := json.Marshal(msg)
	q.mu.Lock()
	_, err := q.conn.Write(append(b, '\n'))
	q.mu.Unlock()
	if err != nil {
		return nil, err
	}
	select {
	case m := <-ch:
		if m.Error != nil {
			return nil, fmt.Errorf("%s: %s", cmd, m.Error.Desc)
		}
		return m.Return, nil
	case <-q.closed:
		return nil, errors.New("QEMU closed the control socket")
	case <-time.After(30 * time.Second):
		return nil, fmt.Errorf("%s: no reply", cmd)
	}
}

func (q *qmp) close() { q.conn.Close() }

const maxLine = 1 << 20

// lineChannel: a virtio serial port seen from the host (one line per message).
// The guest side may not be listening yet (or ever); every call has a time limit.
type lineChannel struct {
	conn net.Conn
	r    *bufio.Reader
	mu   sync.Mutex
}

func dialChannel(path string, alive func() bool) (*lineChannel, error) {
	conn, err := dialUnix(path, alive, 30*time.Second)
	if err != nil {
		return nil, err
	}
	return &lineChannel{conn: conn, r: bufio.NewReaderSize(conn, 1<<16)}, nil
}

func (l *lineChannel) readLine(wait time.Duration) (string, error) {
	if wait > 0 {
		_ = l.conn.SetReadDeadline(time.Now().Add(wait))
	} else {
		_ = l.conn.SetReadDeadline(time.Time{})
	}
	// the guest writes these lines: never hold more than maxLine of one in memory
	var buf []byte
	for {
		part, err := l.r.ReadSlice('\n')
		buf = append(buf, part...)
		if err == nil {
			break
		}
		if err != bufio.ErrBufferFull {
			return "", err
		}
		if len(buf) > maxLine {
			return "", errors.New("line too long")
		}
	}
	b := string(buf)
	if n := len(b); n > 0 && b[n-1] == '\n' {
		b = b[:n-1]
	}
	if n := len(b); n > 0 && b[n-1] == '\r' {
		b = b[:n-1]
	}
	return b, nil
}

func (l *lineChannel) writeLine(s string) error {
	_ = l.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	_, err := l.conn.Write([]byte(s + "\n"))
	return err
}

// agentCall: send one command to the guest agent and collect its reply lines until ".END".
func (l *lineChannel) agentCall(cmd string, wait time.Duration) ([]string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	// drop anything left from an earlier call that timed out
	for {
		_ = l.conn.SetReadDeadline(time.Now().Add(time.Millisecond))
		if _, err := l.r.ReadSlice('\n'); err != nil && err != bufio.ErrBufferFull {
			break
		}
	}
	if err := l.writeLine(cmd); err != nil {
		return nil, err
	}
	var out []string
	deadline := time.Now().Add(wait)
	for {
		left := time.Until(deadline)
		if left <= 0 {
			return out, errors.New("the guest agent did not answer")
		}
		s, err := l.readLine(left)
		if err != nil {
			return out, err
		}
		if s == ".END" {
			return out, nil
		}
		out = append(out, s)
	}
}
