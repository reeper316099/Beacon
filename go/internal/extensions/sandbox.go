package extensions

import (
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"time"

	"github.com/dop251/goja"
)

// The bootstrap builds the frozen ctx object from one host function, __call, which it then removes
// from the global scope. Extension code sees only `module`, `exports` and the standard library.
const bootstrap = `
(function () {
  const raw = globalThis.__call;
  delete globalThis.__call;
  const call = async (op, args) => {
    const r = JSON.parse(await raw(op, JSON.stringify(args === undefined ? [] : args)));
    if (!r.ok) throw new Error(String(r.error));
    return r.value;
  };
  const ctx = Object.freeze({
    clipboard: Object.freeze({ read: () => call('clipboard.read'), write: (t) => call('clipboard.write', [String(t)]) }),
    notify: (title, body) => call('notify', [String(title), body === undefined ? undefined : String(body)]),
    storage: Object.freeze({ get: (k) => call('storage.get', [String(k)]), set: (k, v) => call('storage.set', [String(k), v]) }),
    fs: Object.freeze({ read: (p) => call('fs.read', [String(p)]), write: (p, d) => call('fs.write', [String(p), String(d)]) }),
    exec: (file, args) => call('exec', [String(file), (args || []).map(String)]),
    fetch: (url, opts) => call('fetch', [String(url), opts || {}]),
  });
  const module = { exports: {} };
  globalThis.__ctx = ctx;
  globalThis.__module = module;
  globalThis.__invoke = (method, argsJson, ok, fail) => {
    (async () => {
      const e = globalThis.__ext;
      if (!e || typeof e[method] !== 'function') return JSON.stringify({ missing: true });
      const v = await e[method](...JSON.parse(argsJson), ctx);
      return JSON.stringify({ value: v === undefined ? null : v });
    })().then(ok, (err) => fail(err && err.message !== undefined ? String(err.message) : String(err)));
  };
})();
`

type SandboxOptions struct {
	Code string // CommonJS-style: assign to module.exports
	// OnCall is the host side of ctx.* calls. It returns a JSON string {ok:true,value} or {ok:false,error}.
	// It is called on its own goroutine.
	OnCall        func(op, argsJSON string) string
	MemoryLimit   uint64        // heap growth allowed while extension code runs; 0 = 32 MB
	InvokeTimeout time.Duration // 0 = 2 s
}

type invokeReq struct {
	method string
	args   string
	reply  chan invokeRes
}

type invokeRes struct {
	value any
	err   error
}

// Sandbox runs extension code in goja: no Node or host APIs, no filesystem, no network. The only way
// out is ctx.*, which the host checks against granted permissions. Run time is bounded by an interrupt
// and memory by a heap watchdog; in production each extension also lives in its own process.
type Sandbox struct {
	o      SandboxOptions
	vm     *goja.Runtime
	jobs   chan func()
	queue  chan invokeReq
	done   chan struct{}
	closed sync.Once
}

// NewSandbox loads the code; it fails cleanly on a syntax error or a load-time exception.
func NewSandbox(o SandboxOptions) (*Sandbox, error) {
	if o.MemoryLimit == 0 {
		o.MemoryLimit = 32 << 20
	}
	if o.InvokeTimeout == 0 {
		o.InvokeTimeout = 2 * time.Second
	}
	s := &Sandbox{o: o, vm: goja.New(), jobs: make(chan func(), 64), queue: make(chan invokeReq, 64), done: make(chan struct{})}
	s.vm.SetMaxCallStackSize(2000)
	s.vm.Set("__call", s.hostCall)
	load := func(code, name string) error {
		stop := s.guard(2 * time.Second)
		defer stop()
		_, err := s.vm.RunScript(name, code)
		return err
	}
	if err := load(bootstrap, "bootstrap.js"); err != nil {
		return nil, fmt.Errorf("extension failed to load: %v", err)
	}
	wrapped := "(function (module, exports) {\n" + o.Code + "\n})(globalThis.__module, globalThis.__module.exports); globalThis.__ext = globalThis.__module.exports;"
	if err := load(wrapped, "extension.js"); err != nil {
		return nil, fmt.Errorf("extension failed to load: %s", errText(err))
	}
	go s.loop()
	return s, nil
}

func errText(err error) string {
	var ex *goja.Exception
	if errors.As(err, &ex) {
		if o, ok := ex.Value().(*goja.Object); ok {
			if m := o.Get("message"); m != nil && !goja.IsUndefined(m) {
				return m.String()
			}
		}
		return ex.Value().String()
	}
	var ie *goja.InterruptedError
	if errors.As(err, &ie) {
		return fmt.Sprint(ie.Value())
	}
	return err.Error()
}

func heapInUse() uint64 {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.HeapAlloc
}

// guard interrupts the VM after d, or when the heap grows past the memory limit. Call stop when the
// JavaScript returns.
func (s *Sandbox) guard(d time.Duration) (stop func()) {
	base := heapInUse()
	quit := make(chan struct{})
	go func() {
		deadline := time.After(d)
		tick := time.NewTicker(10 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-quit:
				return
			case <-deadline:
				s.vm.Interrupt("extension timed out")
				return
			case <-tick.C:
				if h := heapInUse(); h > base && h-base > s.o.MemoryLimit {
					s.vm.Interrupt("extension exceeded its memory limit")
					return
				}
			}
		}
	}()
	return func() { close(quit); s.vm.ClearInterrupt() }
}

// hostCall is __call(op, argsJson): it returns a promise resolved when the host answers.
func (s *Sandbox) hostCall(op, args string) *goja.Promise {
	p, resolve, _ := s.vm.NewPromise()
	go func() {
		out := s.o.OnCall(op, args)
		s.post(func() { resolve(out) })
	}()
	return p
}

func (s *Sandbox) post(f func()) {
	select {
	case s.jobs <- f:
	case <-s.done:
	}
}

// run executes f on the VM goroutine and drains the promise job queue under the time guard.
func (s *Sandbox) run(f func()) {
	stop := s.guard(s.o.InvokeTimeout)
	defer stop()
	f()
	_, _ = s.vm.RunString("void 0") // flush microtasks queued by Go-side resolves
}

// loop owns the VM: invocations run one at a time, interleaved with host replies.
func (s *Sandbox) loop() {
	var cur *invokeReq
	var timer <-chan time.Time
	finish := func(r invokeRes) {
		if cur != nil {
			cur.reply <- r
			cur, timer = nil, nil
		}
	}
	start := func(req invokeReq) {
		cur = &req
		timer = time.After(s.o.InvokeTimeout)
		ok := func(js string) {
			var out struct {
				Value   any  `json:"value"`
				Missing bool `json:"missing"`
			}
			if err := json.Unmarshal([]byte(js), &out); err != nil {
				finish(invokeRes{err: errors.New("extension returned invalid data")})
			} else if out.Missing {
				finish(invokeRes{err: fmt.Errorf("extension does not implement %s()", req.method)})
			} else {
				finish(invokeRes{value: out.Value})
			}
		}
		fail := func(msg string) { finish(invokeRes{err: errors.New(msg)}) }
		var err error
		s.run(func() {
			fn, _ := goja.AssertFunction(s.vm.Get("__invoke"))
			_, err = fn(goja.Undefined(), s.vm.ToValue(req.method), s.vm.ToValue(req.args), s.vm.ToValue(ok), s.vm.ToValue(fail))
		})
		if err != nil {
			finish(invokeRes{err: errors.New(errText(err))})
		}
	}
	for {
		if cur == nil {
			select {
			case <-s.done:
				return
			case req := <-s.queue:
				start(req)
			case f := <-s.jobs:
				s.run(f)
			}
			continue
		}
		select {
		case <-s.done:
			finish(invokeRes{err: errors.New("extension stopped")})
			return
		case f := <-s.jobs:
			var err error
			s.run(func() {
				defer func() {
					if r := recover(); r != nil {
						err = fmt.Errorf("%v", r)
					}
				}()
				f()
			})
			if err != nil {
				finish(invokeRes{err: err})
			}
		case <-timer:
			finish(invokeRes{err: errors.New("extension timed out")})
		}
	}
}

// Invoke calls module.exports[method](...args, ctx). One invocation runs at a time.
func (s *Sandbox) Invoke(method string, args []any) (any, error) {
	if args == nil {
		args = []any{}
	}
	b, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	req := invokeReq{method: method, args: string(b), reply: make(chan invokeRes, 1)}
	select {
	case s.queue <- req:
	case <-s.done:
		return nil, errors.New("extension stopped")
	}
	select {
	case r := <-req.reply:
		return r.value, r.err
	case <-s.done:
		return nil, errors.New("extension stopped")
	}
}

func (s *Sandbox) Close() { s.closed.Do(func() { close(s.done) }) }
