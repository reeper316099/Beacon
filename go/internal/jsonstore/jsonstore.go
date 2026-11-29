// Package jsonstore persists one JSON document per file: atomic writes, a per-file mutex, schema
// versions with migrations, rolling backups, and recovery from corrupt files.
package jsonstore

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

type Options[T any] struct {
	Path string
	// Defaults is used when the file is missing or unrecoverable.
	Defaults func() T
	// Validate rejects invalid values (and may normalise them in place, like zod defaults).
	Validate func(*T) error
	// Migrate upgrades older on-disk data. version is the stored schemaVersion (0 if absent).
	Migrate func(raw map[string]any, version int) map[string]any
	// Version is written to disk as schemaVersion (0 = none).
	Version int
	// Backups is how many rolling backups to keep (0 = 5).
	Backups int
	OnError func(error)
}

var (
	locksMu sync.Mutex
	locks   = map[string]*sync.Mutex{}
)

// lockFor is the per-path mutex: operations on the same file run strictly one after another.
func lockFor(path string) *sync.Mutex {
	locksMu.Lock()
	defer locksMu.Unlock()
	l := locks[path]
	if l == nil {
		l = &sync.Mutex{}
		locks[path] = l
	}
	return l
}

// AtomicWrite writes tmp → fsync → rename.
func AtomicWrite(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.%d.%d.tmp", path, os.Getpid(), time.Now().UnixNano())
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

type File[T any] struct {
	opts  Options[T]
	mu    sync.RWMutex
	value T
}

func New[T any](opts Options[T]) *File[T] {
	if opts.Backups <= 0 {
		opts.Backups = 5
	}
	return &File[T]{opts: opts, value: opts.Defaults()}
}

func (f *File[T]) Path() string { return f.opts.Path }

// Data returns the current value. Treat it as read-only; change it with Set or Update.
func (f *File[T]) Data() T {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.value
}

func (f *File[T]) backupDir() string { return filepath.Join(filepath.Dir(f.opts.Path), ".backups") }

func (f *File[T]) setValue(v T) T {
	f.mu.Lock()
	f.value = v
	f.mu.Unlock()
	return v
}

// Load reads from disk. Corrupt/invalid files are quarantined and the latest good backup restored.
func (f *File[T]) Load() (T, error) {
	l := lockFor(f.opts.Path)
	l.Lock()
	defer l.Unlock()
	v, missing, err := f.tryRead(f.opts.Path)
	if err == nil {
		return f.setValue(v), nil
	}
	if missing {
		return f.setValue(f.opts.Defaults()), nil
	}
	if f.opts.OnError != nil {
		f.opts.OnError(err)
	}
	_ = os.Rename(f.opts.Path, fmt.Sprintf("%s.corrupt-%d", f.opts.Path, time.Now().UnixMilli()))
	for _, b := range f.listBackups() {
		if v, _, err := f.tryRead(filepath.Join(f.backupDir(), b)); err == nil {
			if data, err := f.marshal(v); err == nil {
				_ = AtomicWrite(f.opts.Path, data)
			}
			return f.setValue(v), nil
		}
	}
	return f.setValue(f.opts.Defaults()), nil
}

func (f *File[T]) marshal(v T) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	if f.opts.Version != 0 {
		var m map[string]any
		if json.Unmarshal(b, &m) == nil && m != nil {
			m["schemaVersion"] = f.opts.Version
			return json.MarshalIndent(m, "", "  ")
		}
	}
	return json.MarshalIndent(v, "", "  ")
}

func (f *File[T]) tryRead(path string) (v T, missing bool, err error) {
	text, err := os.ReadFile(path)
	if err != nil {
		return v, errors.Is(err, fs.ErrNotExist), err
	}
	var raw any
	if err = json.Unmarshal(text, &raw); err != nil {
		return v, false, err
	}
	if m, ok := raw.(map[string]any); ok {
		if f.opts.Migrate != nil {
			ver := 0
			if n, ok := m["schemaVersion"].(float64); ok {
				ver = int(n)
			}
			m = f.opts.Migrate(m, ver)
		}
		delete(m, "schemaVersion")
		raw = m
	}
	b, _ := json.Marshal(raw)
	v = f.opts.Defaults()
	if err = json.Unmarshal(b, &v); err != nil {
		return v, false, err
	}
	if f.opts.Validate != nil {
		if err = f.opts.Validate(&v); err != nil {
			return v, false, err
		}
	}
	return v, false, nil
}

func (f *File[T]) listBackups() []string {
	ents, err := os.ReadDir(f.backupDir())
	if err != nil {
		return nil
	}
	prefix := filepath.Base(f.opts.Path) + "."
	var out []string
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), prefix) {
			out = append(out, e.Name())
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(out)))
	return out
}

// Set validates and persists. Invalid values are rejected without touching memory or disk.
func (f *File[T]) Set(next T) error {
	if f.opts.Validate != nil {
		if err := f.opts.Validate(&next); err != nil {
			return err
		}
	}
	data, err := f.marshal(next)
	if err != nil {
		return err
	}
	l := lockFor(f.opts.Path)
	l.Lock()
	defer l.Unlock()
	prev, prevErr := os.ReadFile(f.opts.Path)
	if err := AtomicWrite(f.opts.Path, data); err != nil {
		return err
	}
	f.setValue(next)
	if prevErr == nil {
		f.rotate(prev)
	}
	return nil
}

// Update applies fn to a deep copy of the current value and persists the result.
func (f *File[T]) Update(fn func(draft T) T) error {
	b, err := json.Marshal(f.Data())
	if err != nil {
		return err
	}
	draft := f.opts.Defaults()
	if err := json.Unmarshal(b, &draft); err != nil {
		return err
	}
	return f.Set(fn(draft))
}

func (f *File[T]) rotate(prev []byte) {
	name := fmt.Sprintf("%s.%019d", filepath.Base(f.opts.Path), time.Now().UnixNano())
	if os.MkdirAll(f.backupDir(), 0o755) != nil {
		return
	}
	_ = os.WriteFile(filepath.Join(f.backupDir(), name), prev, 0o644)
	bs := f.listBackups()
	for i := f.opts.Backups; i < len(bs); i++ {
		_ = os.Remove(filepath.Join(f.backupDir(), bs[i]))
	}
}
