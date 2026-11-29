package core

import (
	"context"
	"encoding/json"
	"sync"
)

// ClientMessage is a UI → engine message. Same JSON shape as the TypeScript protocol.
type ClientMessage struct {
	Type        string            `json:"type"` // query | cancel | pin | forget | activate | script-run | script-cancel
	ID          int               `json:"id"`
	Text        string            `json:"text,omitempty"`
	Item        *ResultItem       `json:"item,omitempty"`
	ProviderID  string            `json:"providerId,omitempty"`
	ItemID      string            `json:"itemId,omitempty"`
	ActionID    string            `json:"actionId,omitempty"`
	Query       string            `json:"query,omitempty"`
	FrecencyKey string            `json:"frecencyKey,omitempty"`
	RunID       string            `json:"runId,omitempty"`
	ScriptID    string            `json:"scriptId,omitempty"`
	Args        map[string]string `json:"args,omitempty"`
	TrustHash   string            `json:"trustHash,omitempty"`
	Confirmed   bool              `json:"confirmed,omitempty"`
	Selection   string            `json:"selection,omitempty"`
}

// ServerMessage is an engine → UI message.
type ServerMessage struct {
	Type       string         `json:"type"` // batch | done | activated | pinned | script-event | forgotten
	ID         int            `json:"id"`
	ProviderID string         `json:"providerId,omitempty"`
	Items      []ResultItem   `json:"items,omitempty"`
	Error      string         `json:"error,omitempty"`
	OK         *bool          `json:"ok,omitempty"`
	Pinned     *bool          `json:"pinned,omitempty"`
	RunID      string         `json:"runId,omitempty"`
	Event      map[string]any `json:"event,omitempty"`
}

// MarshalJSON always includes items on batches (the UI expects an array, even empty).
func (m ServerMessage) MarshalJSON() ([]byte, error) {
	type plain ServerMessage
	if m.Type == "batch" {
		items := m.Items
		if items == nil {
			items = []ResultItem{}
		}
		return json.Marshal(struct {
			plain
			Items []ResultItem `json:"items"`
		}{plain(m), items})
	}
	return json.Marshal(plain(m))
}

// ServiceHooks are optional handlers for messages the engine itself doesn't own.
type ServiceHooks struct {
	Pin          func(item ResultItem) bool
	ScriptRun    func(msg ClientMessage, post func(event map[string]any))
	ScriptCancel func(runID string)
}

// Service attaches the search engine to one client. A new query cancels the previous one
// (cancel-on-next-keystroke).
type Service struct {
	engine *SearchEngine
	post   func(ServerMessage)
	hooks  ServiceHooks

	mu      sync.Mutex
	running map[int]context.CancelFunc
	gen     map[int]int // run generation per id, so a re-run never clears the newer run's entry
	last    *ClientMessage
	unsub   func()
	closed  bool
}

func ptr[T any](v T) *T { return &v }

// Attach starts a service; post must be safe to call from any goroutine.
func Attach(engine *SearchEngine, post func(ServerMessage), hooks ServiceHooks) *Service {
	s := &Service{engine: engine, post: post, hooks: hooks, running: map[int]context.CancelFunc{}, gen: map[int]int{}}
	// The index (or another provider's data) changed under a query that already ran: run it again
	// under the same id so the late results stream in like any slow provider's would.
	s.unsub = engine.OnInvalidate(func() {
		s.mu.Lock()
		last := s.last
		s.mu.Unlock()
		if last != nil {
			s.runQuery(last.ID, last.Text)
		}
	})
	return s
}

// Close detaches the service and cancels running queries.
func (s *Service) Close() {
	s.unsub()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	for _, c := range s.running {
		c()
	}
	s.running = map[int]context.CancelFunc{}
}

func (s *Service) runQuery(id int, text string) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.last = &ClientMessage{ID: id, Text: text}
	for _, c := range s.running {
		c()
	}
	s.running = map[int]context.CancelFunc{}
	ctx, cancel := context.WithCancel(context.Background())
	s.running[id] = cancel
	s.gen[id]++
	g := s.gen[id]
	s.mu.Unlock()
	go func() {
		s.engine.Search(ctx, text, func(b Batch) {
			s.post(ServerMessage{Type: "batch", ID: id, ProviderID: b.ProviderID, Items: b.Items, Error: b.Error})
		})
		if ctx.Err() == nil {
			s.post(ServerMessage{Type: "done", ID: id})
		}
		s.mu.Lock()
		if s.gen[id] == g {
			delete(s.running, id)
		}
		s.mu.Unlock()
		cancel()
	}()
}

// Handle processes one client message.
func (s *Service) Handle(msg ClientMessage) {
	e := s.engine
	switch msg.Type {
	case "query":
		s.runQuery(msg.ID, msg.Text)
	case "cancel":
		s.mu.Lock()
		if c := s.running[msg.ID]; c != nil {
			c()
			delete(s.running, msg.ID)
		}
		s.mu.Unlock()
	case "script-run":
		if s.hooks.ScriptRun != nil {
			s.hooks.ScriptRun(msg, func(ev map[string]any) {
				s.post(ServerMessage{Type: "script-event", RunID: msg.RunID, Event: ev})
			})
		}
	case "script-cancel":
		if s.hooks.ScriptCancel != nil {
			s.hooks.ScriptCancel(msg.RunID)
		}
	case "pin":
		go func() {
			pinned := false
			if s.hooks.Pin != nil && msg.Item != nil {
				pinned = s.hooks.Pin(*msg.Item)
			}
			s.post(ServerMessage{Type: "pinned", ID: msg.ID, Pinned: ptr(pinned)})
		}()
	case "forget":
		go func() {
			key := msg.FrecencyKey
			if key == "" {
				key = msg.ItemID
			}
			if e.Opts.Frecency != nil {
				e.Opts.Frecency.Forget(key)
			}
			if f, ok := e.Get(msg.ProviderID).(Forgetter); ok {
				_ = f.Forget(msg.ItemID)
			}
			s.post(ServerMessage{Type: "forgotten", ID: msg.ID})
		}()
	case "activate":
		go func() {
			a, ok := e.Get(msg.ProviderID).(Activator)
			if !ok {
				s.post(ServerMessage{Type: "activated", ID: msg.ID, OK: ptr(false), Error: "unsupported"})
				return
			}
			if err := a.Activate(context.Background(), msg.ItemID, msg.ActionID, e.Ctx()); err != nil {
				s.post(ServerMessage{Type: "activated", ID: msg.ID, OK: ptr(false), Error: err.Error()})
				return
			}
			if e.Opts.Frecency != nil {
				key := msg.FrecencyKey
				if key == "" {
					key = msg.ItemID
				}
				e.Opts.Frecency.Record(msg.Query, key)
			}
			s.post(ServerMessage{Type: "activated", ID: msg.ID, OK: ptr(true)})
		}()
	}
}
