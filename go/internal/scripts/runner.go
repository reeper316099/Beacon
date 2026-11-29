package scripts

import (
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// ControlMessage is an SDK protocol message: a stdout line "@@beacon {json}".
type ControlMessage map[string]any

const SDKPrefix = "@@beacon "

type RunOptions struct {
	File      string
	Args      []string
	Cwd       string
	Env       []string
	Timeout   time.Duration
	MaxOutput int
	Grace     time.Duration // between the polite stop and the kill; 0 = 3 s
	Stdin     *string
	OnOutput  func(stream, text string)
	OnControl func(ControlMessage) // stdout lines starting with SDKPrefix are parsed, not shown
}

type RunResult struct {
	ExitCode   *int   `json:"exitCode"`
	Signal     string `json:"signal"`
	DurationMs int64  `json:"durationMs"`
	Truncated  bool   `json:"truncated"`
	TimedOut   bool   `json:"timedOut"`
	Cancelled  bool   `json:"cancelled"`
	Error      string `json:"error,omitempty"`
}

type stream struct {
	isOut   bool
	emit    func(string)
	control func(ControlMessage)
	san     AnsiSanitizer
	buf     []byte
}

func (s *stream) write(b []byte) {
	s.buf = append(s.buf, b...)
	s.drain(false)
}

func (s *stream) end() {
	s.drain(true)
	if rest := s.san.Flush(); rest != "" {
		s.emit(rest)
	}
}

// completeUTF8 is the length of the longest prefix of b that doesn't end in a partial rune.
func completeUTF8(b []byte) int {
	for i := len(b) - 1; i >= 0 && i >= len(b)-utf8.UTFMax; i-- {
		if utf8.RuneStart(b[i]) {
			if !utf8.FullRune(b[i:]) {
				return i
			}
			break
		}
	}
	return len(b)
}

func (s *stream) drain(final bool) {
	for {
		nl := strings.IndexByte(string(s.buf), '\n')
		if nl < 0 {
			break
		}
		line := strings.ToValidUTF8(string(s.buf[:nl]), "�")
		s.buf = s.buf[nl+1:]
		if !s.handleControl(line) {
			s.out(line + "\n")
		}
	}
	if len(s.buf) == 0 {
		return
	}
	// Keep a partial line only while it could still turn out to be an SDK control line.
	str := string(s.buf)
	could := s.isOut && (strings.HasPrefix(SDKPrefix, str) || strings.HasPrefix(str, SDKPrefix))
	if final {
		line := strings.ToValidUTF8(str, "�")
		s.buf = nil
		if !s.handleControl(line) {
			s.out(line)
		}
	} else if !could {
		n := completeUTF8(s.buf)
		line := string(s.buf[:n])
		s.buf = append([]byte{}, s.buf[n:]...)
		if line != "" {
			s.out(line)
		}
	}
}

func (s *stream) handleControl(line string) bool {
	if !s.isOut || !strings.HasPrefix(line, SDKPrefix) {
		return false
	}
	var m ControlMessage
	if json.Unmarshal([]byte(line[len(SDKPrefix):]), &m) == nil && m != nil {
		if _, ok := m["type"].(string); ok && s.control != nil {
			s.control(m)
		}
	} // malformed control lines are dropped
	return true
}

func (s *stream) out(text string) {
	if c := s.san.Push(text); c != "" {
		s.emit(c)
	}
}

// Process is a running script.
type Process struct {
	cancel func()
	done   chan RunResult
}

func (p *Process) Cancel()                { p.cancel() }
func (p *Process) Wait() RunResult        { return <-p.done }
func (p *Process) Done() <-chan RunResult { return p.done }

// RunProcess runs argv (never a shell string), streams sanitized output, and enforces the timeout and
// the output size cap.
func RunProcess(o RunOptions) *Process {
	started := time.Now()
	grace := o.Grace
	if grace <= 0 {
		grace = 3 * time.Second
	}
	var mu sync.Mutex
	var cancelled, timedOut, truncated bool
	sent := 0
	emitFor := func(name string) func(string) {
		return func(s string) {
			mu.Lock()
			if truncated {
				mu.Unlock()
				return
			}
			if sent+len(s) > o.MaxOutput {
				cut := max(0, o.MaxOutput-sent)
				for cut > 0 && !utf8.RuneStart(s[cut]) {
					cut--
				}
				s = s[:cut]
				truncated = true
			}
			sent += len(s)
			mu.Unlock()
			if s != "" {
				o.OnOutput(name, s)
			}
		}
	}
	out := &stream{isOut: true, emit: emitFor("stdout"), control: o.OnControl}
	errS := &stream{emit: emitFor("stderr")}

	p := &Process{done: make(chan RunResult, 1)}
	cmd := exec.Command(o.File, o.Args...)
	cmd.Dir = o.Cwd
	cmd.Env = o.Env
	newGroup(cmd)
	if o.Stdin != nil {
		cmd.Stdin = strings.NewReader(*o.Stdin)
	}
	stdout, err1 := cmd.StdoutPipe()
	stderr, err2 := cmd.StderrPipe()
	finish := func(r RunResult) {
		mu.Lock()
		r.DurationMs = time.Since(started).Milliseconds()
		r.Truncated, r.TimedOut, r.Cancelled = truncated, timedOut, cancelled
		mu.Unlock()
		p.done <- r
	}
	if err := errors.Join(err1, err2); err != nil {
		p.cancel = func() {}
		finish(RunResult{Error: err.Error()})
		return p
	}
	if err := cmd.Start(); err != nil {
		p.cancel = func() {}
		finish(RunResult{Error: err.Error()})
		return p
	}
	var once sync.Once
	stopped := make(chan struct{})
	p.cancel = func() {
		once.Do(func() {
			mu.Lock()
			cancelled = true
			mu.Unlock()
			killTree(cmd, false)
			go func() {
				select {
				case <-time.After(grace):
					killTree(cmd, true)
				case <-stopped:
				}
			}()
		})
	}
	timer := time.AfterFunc(o.Timeout, func() {
		mu.Lock()
		timedOut = true
		mu.Unlock()
		p.cancel()
	})
	var wg sync.WaitGroup
	pump := func(r io.Reader, s *stream) {
		defer wg.Done()
		buf := make([]byte, 32*1024)
		for {
			n, err := r.Read(buf)
			if n > 0 {
				s.write(buf[:n])
			}
			if err != nil {
				return
			}
		}
	}
	wg.Add(2)
	go pump(stdout, out)
	go pump(stderr, errS)
	go func() {
		wg.Wait()
		err := cmd.Wait()
		timer.Stop()
		close(stopped)
		out.end()
		errS.end()
		mu.Lock()
		tr := truncated
		mu.Unlock()
		if tr {
			o.OnOutput("stderr", "\n[output truncated]\n")
		}
		r := RunResult{}
		if st := cmd.ProcessState; st != nil {
			if sig := signalName(st); sig != "" {
				r.Signal = sig
			} else {
				c := st.ExitCode()
				r.ExitCode = &c
			}
		} else if err != nil {
			r.Error = err.Error()
		}
		finish(r)
	}()
	return p
}
