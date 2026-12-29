package tui

import (
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/yoebuild/yoe/internal/source"
	yoestar "github.com/yoebuild/yoe/internal/starlark"
)

// sourceTarget distinguishes a unit-side dev clone from a module-side
// dev clone. The watcher tracks both with the same machinery; the TUI
// dispatches the resulting refresh message to the appropriate cache.
type sourceTarget int

const (
	targetUnit sourceTarget = iota
	targetModule
)

// sourceStateChangedMsg is delivered to the Bubble Tea program when
// the watcher detects a transition (e.g. `git commit` flipped a unit
// from dev → dev-mod). The model's Update handler invalidates the
// cached state so the next render re-reads it.
type sourceStateChangedMsg struct {
	ref   sourceRef
	state source.State
}

// sourceRef names one dev clone: a unit as built for one distro, or a
// module. A unit built for two distros has two clones, one per build
// directory, so a unit is named by its key and not by its name alone.
type sourceRef struct {
	target sourceTarget
	unit   yoestar.UnitKey // set when target is targetUnit
	module string          // set when target is targetModule
}

func unitRef(key yoestar.UnitKey) sourceRef { return sourceRef{target: targetUnit, unit: key} }

func moduleRef(name string) sourceRef { return sourceRef{target: targetModule, module: name} }

// watchedSource is one tracked dev* clone. `dir` is the directory
// passed to source.DetectState; for units that's the unit's `src`
// directory, for modules it's the module's clone dir. `last` is the
// most recently observed state. `lastInputs` is the result of
// source.SrcHashInputs at the last observation — needed because the
// state token (dev-dirty) doesn't change when the user edits a
// different file or modifies a different line, but the diff sha
// inside SrcHashInputs does. Comparing both lets the watcher catch
// content drift within dev-dirty in addition to state transitions.
type watchedSource struct {
	ref        sourceRef
	dir        string
	last       source.State
	lastInputs string
}

// sourceWatcher polls a fixed set of dev* clones for state changes.
// It deliberately watches only items the TUI has explicitly armed
// (i.e. items currently in dev* state) — polling every unit in a
// large project every couple seconds would burn CPU for no benefit.
//
// Polling-only for now: a future revision can layer fsnotify on top
// for sub-second feedback, but a 2-second poll already produces the
// "save the file, see the column flip" experience the requirements
// call for.
type sourceWatcher struct {
	mu       sync.Mutex
	items    map[sourceRef]*watchedSource
	stop     chan struct{}
	interval time.Duration

	// send is the function the watcher calls to deliver messages to
	// the Bubble Tea program. In production this is
	// tuiProgram.Send; tests inject a buffer-collecting closure.
	send func(tea.Msg)
}

// newSourceWatcher returns an unarmed watcher with a sensible default
// poll interval. Caller must set `send` and call Start before any
// arm / disarm calls take effect.
func newSourceWatcher() *sourceWatcher {
	return &sourceWatcher{
		items:    make(map[sourceRef]*watchedSource),
		stop:     make(chan struct{}),
		interval: 2 * time.Second,
	}
}

// Start spawns the polling goroutine. Safe to call once. The send
// callback receives the message inside the goroutine — keep it
// non-blocking (tea.Program.Send is, internally).
func (w *sourceWatcher) Start(send func(tea.Msg)) {
	w.mu.Lock()
	w.send = send
	w.mu.Unlock()
	go w.run()
}

// Stop signals the polling goroutine to exit. Idempotent: a second
// Stop on the same watcher is a no-op (the channel is closed under
// the lock to avoid the close-twice panic).
func (w *sourceWatcher) Stop() {
	w.mu.Lock()
	defer w.mu.Unlock()
	select {
	case <-w.stop:
		return // already stopped
	default:
		close(w.stop)
	}
}

func (w *sourceWatcher) run() {
	t := time.NewTicker(w.interval)
	defer t.Stop()
	for {
		select {
		case <-w.stop:
			return
		case <-t.C:
			w.tick()
		}
	}
}

// tick walks the watched set once, reading DetectState for each item
// outside the lock so a slow git invocation can't block arm / disarm.
// State changes are written back to the cached `last` field so the
// next tick only fires on the next change, and the message is sent
// to the program.
func (w *sourceWatcher) tick() {
	w.mu.Lock()
	send := w.send
	snapshot := make([]watchedSource, 0, len(w.items))
	for _, it := range w.items {
		snapshot = append(snapshot, *it)
	}
	w.mu.Unlock()

	for _, it := range snapshot {
		// Pass `it.last` as the cached state so DetectState can
		// distinguish pin from clean dev (their git state is identical
		// when origin is set, which is now the default for pin too).
		cur, _ := source.DetectState(it.dir, it.last)
		// Compute SrcHashInputs too — for dev-dirty the state token
		// stays the same when the user edits a different file or
		// modifies a different line, but the inputs (which fold in
		// the diff sha) change. Comparing both catches content drift
		// within dev-dirty in addition to state transitions.
		curInputs := source.SrcHashInputs(it.dir, cur)
		if cur == it.last && curInputs == it.lastInputs {
			continue
		}
		w.mu.Lock()
		if cached, ok := w.items[it.ref]; ok {
			cached.last = cur
			cached.lastInputs = curInputs
		}
		w.mu.Unlock()
		if send != nil {
			send(sourceStateChangedMsg{ref: it.ref, state: cur})
		}
	}
}

// Arm starts watching a unit/module clone. Calling Arm on an already
// armed item updates its directory and last-known state — handy when
// the dev clone moves between scope dirs (e.g. machine switch).
//
// Seeds lastInputs alongside the state token so the first poll has a
// baseline to diff against. Without this, the watcher would compute
// the (non-empty) SrcHashInputs on the first poll, compare to the
// zero-value "", and fire a spurious state-change event.
func (w *sourceWatcher) Arm(ref sourceRef, dir string, current source.State) {
	w.mu.Lock()
	w.items[ref] = &watchedSource{
		ref:        ref,
		dir:        dir,
		last:       current,
		lastInputs: source.SrcHashInputs(dir, current),
	}
	w.mu.Unlock()
}

// Disarm stops watching a unit/module. No-op if not armed.
func (w *sourceWatcher) Disarm(ref sourceRef) {
	w.mu.Lock()
	delete(w.items, ref)
	w.mu.Unlock()
}

// IsArmed returns true if the named target is currently being polled.
// Used by tests; the TUI never has a reason to ask.
func (w *sourceWatcher) IsArmed(ref sourceRef) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, ok := w.items[ref]
	return ok
}
