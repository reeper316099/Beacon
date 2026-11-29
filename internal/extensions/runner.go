package extensions

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"runtime/debug"
	"sync"
	"time"
)

// Port is one side of the host <-> extension-process channel.
type Port interface {
	Send(msg map[string]any)
	OnMessage(func(map[string]any))
}

// Serve is the extension-process side: it receives `init` (the code), then `invoke`s, forwards ctx.*
// calls to the host and returns the host's answers. Used by the child process and by tests.
func Serve(port Port, memoryLimit uint64) {
	var mu sync.Mutex
	var sb *Sandbox
	ready := make(chan struct{})
	var loadErr error
	waiting := map[int]chan string{}
	seq := 0
	port.OnMessage(func(m map[string]any) {
		switch m["type"] {
		case "init":
			code, _ := m["code"].(string)
			go func() {
				s, err := NewSandbox(SandboxOptions{Code: code, MemoryLimit: memoryLimit, OnCall: func(op, args string) string {
					mu.Lock()
					seq++
					id := seq
					ch := make(chan string, 1)
					waiting[id] = ch
					mu.Unlock()
					port.Send(map[string]any{"type": "call", "id": id, "op": op, "args": args})
					return <-ch
				}})
				mu.Lock()
				sb, loadErr = s, err
				mu.Unlock()
				close(ready)
				if err != nil {
					port.Send(map[string]any{"type": "load-error", "error": err.Error()})
				} else {
					port.Send(map[string]any{"type": "ready"})
				}
			}()
		case "result":
			id := toInt(m["id"])
			js, _ := m["json"].(string)
			mu.Lock()
			ch := waiting[id]
			delete(waiting, id)
			mu.Unlock()
			if ch != nil {
				ch <- js
			}
		case "invoke":
			id := m["id"]
			method, _ := m["method"].(string)
			args, _ := m["args"].([]any)
			go func() {
				<-ready
				mu.Lock()
				s, err := sb, loadErr
				mu.Unlock()
				if s == nil {
					msg := "extension failed to load"
					if err != nil {
						msg = err.Error()
					}
					port.Send(map[string]any{"type": "invoke-result", "id": id, "ok": false, "error": msg})
					return
				}
				v, err := s.Invoke(method, args)
				if err != nil {
					port.Send(map[string]any{"type": "invoke-result", "id": id, "ok": false, "error": err.Error()})
				} else {
					port.Send(map[string]any{"type": "invoke-result", "id": id, "ok": true, "value": v})
				}
			}()
		}
	})
}

// ---- the real child process: JSON lines over stdin/stdout ----

type stdioPort struct {
	mu  sync.Mutex
	w   io.Writer
	cbs []func(map[string]any)
}

func (p *stdioPort) Send(m map[string]any) {
	b, _ := json.Marshal(m)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.w.Write(append(b, '\n'))
}

func (p *stdioPort) OnMessage(cb func(map[string]any)) { p.cbs = append(p.cbs, cb) }

// ChildMain runs in the extension process (the beacon binary started with the extension-host
// subcommand). It exits when the host closes stdin.
func ChildMain() {
	const limit = 64 << 20
	debug.SetMemoryLimit(limit) // the runtime works hard to stay under it; the sandbox watchdog interrupts first
	port := &stdioPort{w: os.Stdout}
	Serve(port, 32<<20)
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		var m map[string]any
		if json.Unmarshal(sc.Bytes(), &m) == nil {
			for _, cb := range port.cbs {
				cb(m)
			}
		}
	}
	os.Exit(0)
}

// childProc is the host side of a real extension process.
type childProc struct {
	cmd       *exec.Cmd
	in        io.WriteCloser
	mu        sync.Mutex
	onMsg     func(map[string]any)
	onExit    func(int)
	ready     chan struct{} // closed once the host has registered its callbacks
	readyOnce sync.Once
	outbox    chan []byte // ordered writes; a stuck extension never blocks the host
}

// SpawnChild starts exe with args (the extension-host subcommand) as an isolated extension process:
// a minimal environment, no inherited files, its own process group.
func SpawnChild(exe string, args ...string) func(Loaded) Proc {
	return func(Loaded) Proc {
		c := &childProc{ready: make(chan struct{}), outbox: make(chan []byte, 256)}
		cmd := exec.Command(exe, args...)
		cmd.Env = childEnv()
		isolate(cmd)
		c.cmd = cmd
		in, err1 := cmd.StdinPipe()
		out, err2 := cmd.StdoutPipe()
		started := err1 == nil && err2 == nil && cmd.Start() == nil
		if started {
			c.in = in
			go func() {
				for b := range c.outbox {
					if _, err := in.Write(b); err != nil {
						return
					}
				}
			}()
		}
		go func() {
			<-c.ready
			if !started {
				c.exit(1)
				return
			}
			sc := bufio.NewScanner(out)
			sc.Buffer(make([]byte, 1<<20), 16<<20)
			for sc.Scan() {
				var m map[string]any
				if json.Unmarshal(sc.Bytes(), &m) == nil {
					c.mu.Lock()
					cb := c.onMsg
					c.mu.Unlock()
					if cb != nil {
						cb(m)
					}
				}
			}
			code := 0
			if err := cmd.Wait(); err != nil {
				code = 1
				if ee, ok := err.(*exec.ExitError); ok {
					code = ee.ExitCode()
				}
			}
			c.exit(code)
		}()
		return c
	}
}

func (c *childProc) exit(code int) {
	c.mu.Lock()
	cb := c.onExit
	c.mu.Unlock()
	if cb != nil {
		cb(code)
	}
}

func (c *childProc) Send(m map[string]any) {
	b, _ := json.Marshal(m)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.in == nil {
		return
	}
	select {
	case c.outbox <- append(b, '\n'):
	default: // the extension stopped reading; its requests time out
	}
}

func (c *childProc) OnMessage(cb func(map[string]any)) {
	c.mu.Lock()
	c.onMsg = cb
	c.mu.Unlock()
}

func (c *childProc) OnExit(cb func(int)) {
	c.mu.Lock()
	c.onExit = cb
	c.mu.Unlock()
	c.readyOnce.Do(func() { close(c.ready) })
}

func (c *childProc) Kill() {
	c.mu.Lock()
	if c.in != nil {
		close(c.outbox)
		c.in.Close()
		c.in = nil
	}
	c.mu.Unlock()
	if c.cmd.Process != nil {
		p := c.cmd.Process
		time.AfterFunc(500*time.Millisecond, func() { p.Kill() })
	}
}

// childEnv is the extension process's whole environment: nothing from Beacon's own.
func childEnv() []string {
	env := []string{"GOMAXPROCS=2"}
	if v := os.Getenv("BEACON_TEST_EXT_CHILD"); v != "" { // tests re-execute the test binary as the child
		env = append(env, "BEACON_TEST_EXT_CHILD="+v)
	}
	if v := os.Getenv("SYSTEMROOT"); v != "" { // Windows processes need it to start
		env = append(env, "SYSTEMROOT="+v)
	}
	return env
}
