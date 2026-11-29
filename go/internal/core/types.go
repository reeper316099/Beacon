// Package core holds Beacon's search engine: query parsing, ranking, frecency, the stable result
// list and the message protocol the UI talks to.
package core

import (
	"context"
	"time"
)

// AppName is the one place the product name lives.
const AppName = "Beacon"

// Action kinds.
const (
	KindOpen     = "open"
	KindReveal   = "reveal"
	KindCopy     = "copy"
	KindPaste    = "paste"
	KindRun      = "run"
	KindURL      = "url"
	KindDeeplink = "deeplink"
	KindCustom   = "custom"
)

type Action struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Kind     string `json:"kind"`
	Payload  any    `json:"payload"`
	Confirm  bool   `json:"confirm,omitempty"`
	Shortcut string `json:"shortcut,omitempty"`
}

type Preview struct {
	Type  string `json:"type"` // markdown | image | text
	Value string `json:"value"`
}

type ResultItem struct {
	ID          string   `json:"id"`
	ProviderID  string   `json:"providerId"`
	Title       string   `json:"title"`
	Subtitle    string   `json:"subtitle,omitempty"`
	Icon        string   `json:"icon,omitempty"`
	Kind        string   `json:"kind"`
	Score       float64  `json:"score"`
	Keywords    []string `json:"keywords,omitempty"`
	Preview     *Preview `json:"preview,omitempty"`
	Primary     Action   `json:"primary"`
	Actions     []Action `json:"actions,omitempty"`
	FrecencyKey string   `json:"frecencyKey,omitempty"`
	Sensitive   bool     `json:"sensitive,omitempty"`
}

type ParsedQuery struct {
	Raw     string            `json:"raw"`
	Trigger string            `json:"trigger,omitempty"` // matched trigger prefix ("cb "), if any
	Text    string            `json:"text"`              // free text after trigger and filters
	Terms   []string          `json:"terms"`
	Filters map[string]string `json:"filters"`
	Command string            `json:"command,omitempty"` // first term when a trigger is present
	Args    []string          `json:"args"`
}

// Effects are side effects that happen outside the search engine (clipboard, browser, notifications).
type Effects interface {
	Copy(text string) error
	OpenURL(url string) error
	Notify(title, body string) error
	ReadClipboard() (string, error)
	OpenPath(path string) error
	OpenDeepLink(url string) error
	Reveal(path string) error
	CopyImage(hash string) error
	BindHotkey(accelerator, providerID, itemID, title string) error
}

// Context is what providers get from the engine.
type Context struct {
	Now     func() time.Time
	Effects Effects
}

const (
	ModeGlobal     = "global"
	ModePrefixOnly = "prefix-only"
)

// ProviderInfo describes a provider.
type ProviderInfo struct {
	ID       string
	Name     string
	Icon     string
	Triggers []string
	Mode     string        // ModeGlobal or ModePrefixOnly
	Timeout  time.Duration // 0 = the engine's default
	Weight   float64       // 0 = 1
}

// Provider answers queries. Optional behaviour lives in Activator, Forgetter and Refresher.
type Provider interface {
	Info() ProviderInfo
	Query(ctx context.Context, q ParsedQuery, pc *Context) ([]ResultItem, error)
}

// Activator executes an item's action (empty actionID = primary).
type Activator interface {
	Activate(ctx context.Context, itemID, actionID string, pc *Context) error
}

// Forgetter removes an item from the provider's own history.
type Forgetter interface{ Forget(itemID string) error }

// Refresher reloads provider data.
type Refresher interface {
	Refresh(ctx context.Context) error
}
