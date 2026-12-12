// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"sync"
	"time"

	"gitea.dev/modules/json"
)

// The tools bridge reaches the runner's tools for a turn from an agent that starts its MCP servers itself, as stdio
// programs in the person's sandbox. The runner starts a listener there as the person, on a socket in a folder only
// their account can open; the agent starts the bridge's stub, which connects to it with the turn's token and relays
// its standard input and output; the listener carries each connection to the runner as frames.

// BridgeServerName is the MCP server's name the agent hears.
const BridgeServerName = "anorak"

// BridgeTokenEnv carries the turn's token to the stub.
const BridgeTokenEnv = "ANORAK_BRIDGE_TOKEN"

// Tests shorten these.
var (
	bridgeConns      = 4                // connections at once: an agent starts one per session
	bridgeHelloLimit = 10 * time.Second // for a connection's token
	bridgeReadyLimit = 30 * time.Second // for the listener to listen
	bridgeWaiting    = 32 * 1024 * 1024 // a connection's input waiting to be read, past which it is closed
)

// bridgeLine is the longest line of a connection; a frame carries one escaped, at most 6 bytes for each.
const (
	bridgeLine  = 4 * 1024 * 1024
	bridgeFrame = 6*bridgeLine + 1024
)

// ErrNoBridge is what a sandbox without the tools bridge answers.
var ErrNoBridge = errors.New("the sandbox has no tools bridge")

// BridgeStart is the line the listener reads first from the runner.
type BridgeStart struct {
	Token string `json:"token"`
}

// BridgeFrame is a line between the listener and the runner: the listener listening, a connection opening, a line
// of it either way, or its end either way.
type BridgeFrame struct {
	Ready bool   `json:"ready,omitzero"`
	Conn  int64  `json:"conn,omitzero"`
	Open  bool   `json:"open,omitzero"`
	Data  string `json:"data,omitzero"`
	End   bool   `json:"end,omitzero"`
}

// MCPStdio is a stdio MCP server for the agent to start: its program, arguments and environment.
type MCPStdio struct {
	Name    string
	Command string
	Args    []string
	Env     map[string]string
}

// BridgeWorkspace is a workspace whose sandbox has the tools bridge: StartBridge starts the listener as the person,
// with the token as BridgeStart, for connections from agent's processes only, and answers the stub the agent starts,
// without the token.
type BridgeWorkspace interface {
	StartBridge(ctx context.Context, stderr io.Writer, token string, agent *Process) (*Process, *MCPStdio, error)
}

// frameWriter writes frames one whole line at a time.
type frameWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (f *frameWriter) write(fr *BridgeFrame) error {
	line, err := json.Marshal(fr)
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	_, err = f.w.Write(append(line, '\n'))
	return err
}

// readLine reads a line of at most limit bytes, without its newline; a longer one is an error.
func readLine(r *bufio.Reader, limit int) ([]byte, error) {
	var line []byte
	for {
		part, err := r.ReadSlice('\n')
		line = append(line, part...)
		if len(line) > limit+1 {
			return nil, fmt.Errorf("a line longer than %d bytes", limit)
		}
		switch {
		case err == nil:
			return bytes.TrimSuffix(line, []byte("\n")), nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF) && len(line) > 0:
			return line, nil
		}
		return nil, err
	}
}

// ServeBridge is the listener: it says it is ready once l listens, takes connections that admit lets in (all when nil)
// and that give token first, at most bridgeConns at once, and carries each to the runner as frames on out, and the
// runner's frames from in back to them. It ends when in or ctx ends, closing l and every connection.
func ServeBridge(ctx context.Context, l net.Listener, token string, admit func(net.Conn) bool, in io.Reader, out io.Writer) error {
	fw := &frameWriter{w: out}
	var mu sync.Mutex
	conns := map[int64]net.Conn{}
	var next int64
	var wg sync.WaitGroup
	defer wg.Wait()
	defer func() {
		_ = l.Close()
		mu.Lock()
		for _, c := range conns {
			_ = c.Close()
		}
		mu.Unlock()
	}()
	if err := fw.write(&BridgeFrame{Ready: true}); err != nil {
		return err
	}
	wg.Go(func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			if admit != nil && !admit(c) {
				_ = c.Close()
				continue
			}
			mu.Lock()
			full := len(conns) >= bridgeConns
			if !full {
				next++
				conns[next] = c
			}
			id := next
			mu.Unlock()
			if full {
				_ = c.Close()
				continue
			}
			wg.Go(func() {
				defer func() {
					mu.Lock()
					delete(conns, id)
					mu.Unlock()
					_ = c.Close()
				}()
				r := bufio.NewReaderSize(c, 64*1024)
				_ = c.SetReadDeadline(time.Now().Add(bridgeHelloLimit))
				line, err := readLine(r, bridgeLine)
				var hello BridgeStart
				if err != nil || json.Unmarshal(line, &hello) != nil || subtle.ConstantTimeCompare([]byte(hello.Token), []byte(token)) != 1 {
					return
				}
				_ = c.SetReadDeadline(time.Time{})
				if fw.write(&BridgeFrame{Conn: id, Open: true}) != nil {
					return
				}
				for {
					line, err := readLine(r, bridgeLine)
					if err != nil {
						break
					}
					if fw.write(&BridgeFrame{Conn: id, Data: string(line)}) != nil {
						return
					}
				}
				_ = fw.write(&BridgeFrame{Conn: id, End: true})
			})
		}
	})
	read := make(chan error, 1)
	go func() { // not waited for: a read of the runner's input may outlast ctx
		r := bufio.NewReaderSize(in, 64*1024)
		for {
			line, err := readLine(r, bridgeFrame)
			if err != nil {
				if errors.Is(err, io.EOF) {
					err = nil
				}
				read <- err
				return
			}
			var fr BridgeFrame
			if json.Unmarshal(line, &fr) != nil {
				read <- errors.New("the runner wrote a line that isn't a bridge frame")
				return
			}
			mu.Lock()
			c := conns[fr.Conn]
			mu.Unlock()
			switch {
			case c == nil:
			case fr.End:
				_ = c.Close()
			default:
				if _, err := c.Write([]byte(fr.Data + "\n")); err != nil {
					_ = c.Close()
				}
			}
		}
	}()
	select {
	case err := <-read:
		return err
	case <-ctx.Done():
		return nil
	}
}

// DialBridge is the stub: it gives the listener on c the token, then carries stdin to it and its lines to stdout,
// until the listener ends the connection.
func DialBridge(c net.Conn, token string, stdin io.Reader, stdout io.Writer) error {
	defer c.Close()
	hello, err := json.Marshal(&BridgeStart{Token: token})
	if err != nil {
		return err
	}
	if _, err := c.Write(append(hello, '\n')); err != nil {
		return err
	}
	go func() {
		_, _ = io.Copy(c, stdin)
		if cw, ok := c.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
	}()
	_, err = io.Copy(stdout, c)
	return err
}

// Bridge is the runner's side of a turn's tools bridge: the connections the agent's stubs make.
type Bridge struct {
	server  MCPStdio
	proc    *Process
	fw      *frameWriter
	ready   chan struct{}
	accept  chan *bridgeConn
	done    chan struct{}
	mu      sync.Mutex
	conns   map[int64]*bridgeConn
	stopped sync.Once
}

// StartBridge starts the turn's tools bridge in its sandbox, for the agent's processes, once the listener listens.
func (w *Worktree) StartBridge(ctx context.Context, agent *Process) (*Bridge, error) {
	bw, ok := w.ws.(BridgeWorkspace)
	if !ok {
		return nil, ErrNoBridge
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return nil, err
	}
	token := hex.EncodeToString(raw)
	stderr := io.Discard
	var log *stderrLog
	if !w.quiet {
		log = newStderrLog(w.r, w.log.With("bridge", BridgeServerName))
		stderr = log
	}
	proc, server, err := bw.StartBridge(ctx, stderr, token, agent)
	if err != nil {
		if log != nil {
			log.Close()
		}
		return nil, err
	}
	if log != nil {
		wait := proc.wait
		proc.wait = func() error {
			err := wait()
			log.Close()
			return err
		}
	}
	s := *server
	s.Name = BridgeServerName
	s.Env = map[string]string{BridgeTokenEnv: token}
	maps.Copy(s.Env, server.Env)
	b := newBridge(proc, s)
	timer := time.NewTimer(bridgeReadyLimit)
	defer timer.Stop()
	select {
	case <-b.ready:
		return b, nil
	case <-b.done:
		err = errors.New("the tools bridge ended before it listened")
	case <-timer.C:
		err = errors.New("the tools bridge didn't listen in time")
	case <-ctx.Done():
		err = context.Cause(ctx)
	}
	_ = b.Close()
	return nil, err
}

func newBridge(proc *Process, server MCPStdio) *Bridge {
	b := &Bridge{
		server: server, proc: proc, fw: &frameWriter{w: proc.Stdin}, ready: make(chan struct{}), accept: make(chan *bridgeConn),
		done: make(chan struct{}), conns: map[int64]*bridgeConn{},
	}
	go b.read()
	return b
}

// Server is the stdio MCP server the agent starts to reach the bridge.
func (b *Bridge) Server() MCPStdio { return b.server }

func (b *Bridge) read() {
	defer close(b.done)
	defer func() {
		b.mu.Lock()
		conns := b.conns
		b.conns = map[int64]*bridgeConn{}
		b.mu.Unlock()
		for _, c := range conns {
			c.end()
		}
	}()
	r := bufio.NewReaderSize(b.proc.Stdout, 64*1024)
	readied := false
	for {
		line, err := readLine(r, bridgeFrame)
		if err != nil {
			return
		}
		var fr BridgeFrame
		if json.Unmarshal(line, &fr) != nil {
			return
		}
		switch {
		case fr.Ready && !readied:
			readied = true
			close(b.ready)
		case fr.Conn == 0:
		case fr.Open:
			c := &bridgeConn{b: b, id: fr.Conn}
			c.cond = sync.NewCond(&c.mu)
			b.mu.Lock()
			b.conns[fr.Conn] = c
			b.mu.Unlock()
			select {
			case b.accept <- c:
			case <-time.After(bridgeHelloLimit): // nobody takes connections: refused
				_ = c.Close()
			}
		case fr.End:
			b.mu.Lock()
			c := b.conns[fr.Conn]
			delete(b.conns, fr.Conn)
			b.mu.Unlock()
			if c != nil {
				c.end()
			}
		default:
			b.mu.Lock()
			c := b.conns[fr.Conn]
			b.mu.Unlock()
			if c != nil && !c.push(fr.Data) {
				_ = c.Close()
			}
		}
	}
}

// Accept waits for the agent's next connection to the bridge, until the bridge or ctx ends.
func (b *Bridge) Accept(ctx context.Context) (io.ReadWriteCloser, error) {
	select {
	case c := <-b.accept:
		return c, nil
	case <-b.done:
		return nil, net.ErrClosed
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
}

// Close stops the listener, which ends every connection.
func (b *Bridge) Close() error {
	var err error
	b.stopped.Do(func() {
		_ = b.proc.Stdin.Close()
		err = b.proc.Stop()
		_ = b.proc.Wait()
		<-b.done
	})
	return err
}

// bridgeConn is one of the agent's connections, as lines. What the agent sends waits in it until read, so a
// connection that isn't read holds up no other.
type bridgeConn struct {
	b       *Bridge
	id      int64
	mu      sync.Mutex
	cond    *sync.Cond
	in      bytes.Buffer
	eof     bool // the agent's end closed
	closed  bool // the runner's end closed
	partial []byte
	wmu     sync.Mutex
}

// push adds a line the agent sent, and reports false when too much waits already.
func (c *bridgeConn) push(line string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.in.Len()+len(line) > bridgeWaiting {
		return false
	}
	if !c.closed {
		c.in.WriteString(line + "\n")
		c.cond.Signal()
	}
	return true
}

func (c *bridgeConn) end() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.eof = true
	c.cond.Broadcast()
}

func (c *bridgeConn) Read(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for c.in.Len() == 0 && !c.eof && !c.closed {
		c.cond.Wait()
	}
	if c.closed {
		return 0, net.ErrClosed
	}
	if c.in.Len() == 0 {
		return 0, io.EOF
	}
	return c.in.Read(p)
}

// Write sends whole lines; a line's start waits for its end.
func (c *bridgeConn) Write(p []byte) (int, error) {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	c.partial = append(c.partial, p...)
	for {
		i := bytes.IndexByte(c.partial, '\n')
		if i < 0 {
			break
		}
		line := string(c.partial[:i])
		c.partial = c.partial[i+1:]
		if err := c.b.fw.write(&BridgeFrame{Conn: c.id, Data: line}); err != nil {
			return 0, err
		}
	}
	if len(c.partial) > bridgeLine {
		return 0, fmt.Errorf("a line longer than %d bytes", bridgeLine)
	}
	return len(p), nil
}

func (c *bridgeConn) Close() error {
	c.mu.Lock()
	already := c.closed
	c.closed = true
	c.in.Reset()
	c.cond.Broadcast()
	c.mu.Unlock()
	if already {
		return nil
	}
	c.b.mu.Lock()
	_, open := c.b.conns[c.id]
	delete(c.b.conns, c.id)
	c.b.mu.Unlock()
	if open {
		_ = c.b.fw.write(&BridgeFrame{Conn: c.id, End: true})
	}
	return nil
}
