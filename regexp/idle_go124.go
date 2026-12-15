//go:build go1.24

package regexp

import (
	"runtime"
	"sync"
	"sync/atomic"
	"weak"
)

// engStore holds the engines pointer directly on core with no indirection.
type engStore = atomic.Pointer[engines]

var idleState struct {
	keep        atomic.Bool
	mu          sync.Mutex
	kept        []weak.Pointer[core]
	nextCompact int
}

// SetKeepIdleState controls whether compiled expressions keep their matching
// state across idle garbage collections, and returns the previous setting.
//
// By default (false), matching state (compiled programs, lazy DFAs and
// scratch pools) is released after an expression goes unused across a
// collection cycle, keeping idle memory low at the cost of rebuilding that
// state on the next search. Setting keep to true retains matching state
// until the expression itself is garbage collected, avoiding rebuild latency
// in long-lived processes that check patterns intermittently.
//
// Expressions retained by the compile cache also keep their matching state
// while cached; use SetCacheSize to bound or disable that cache.
func SetKeepIdleState(keep bool) bool {
	idleState.mu.Lock()
	defer idleState.mu.Unlock()
	prev := idleState.keep.Swap(keep)
	if !keep && len(idleState.kept) > 0 {
		for _, wp := range idleState.kept {
			if c := wp.Value(); c != nil {
				if e := c.eng.Load(); e != nil {
					watch(c, e)
				}
			}
		}
		idleState.kept = nil
		idleState.nextCompact = 0
	}
	return prev
}

func (c *core) storeAndWatch(e *engines) {
	c.eng.Store(e)
	if !idleState.keep.Load() {
		watch(c, e)
		return
	}
	keepEngine(c, e)
}

func keepEngine(c *core, e *engines) {
	idleState.mu.Lock()
	if !idleState.keep.Load() {
		if c.eng.Load() == e {
			watch(c, e)
		}
		idleState.mu.Unlock()
		return
	}
	if c.eng.Load() == e {
		registerKeptLocked(c)
	}
	idleState.mu.Unlock()
}

func keepFromWatch(c *core, e *engines) bool {
	idleState.mu.Lock()
	if !idleState.keep.Load() {
		idleState.mu.Unlock()
		return false
	}
	e.state.And(^engWatched)
	if c.eng.Load() == e {
		registerKeptLocked(c)
	}
	idleState.mu.Unlock()
	return true
}

func registerKeptLocked(c *core) {
	if len(idleState.kept) >= idleState.nextCompact {
		dst := idleState.kept[:0]
		for _, wp := range idleState.kept {
			if live := wp.Value(); live != nil && live.eng.Load() != nil {
				dst = append(dst, wp)
			}
		}
		clear(dst[len(dst):len(idleState.kept)])
		if cap(dst) > 64 && len(dst) <= cap(dst)/4 {
			fresh := make([]weak.Pointer[core], len(dst), max(2*len(dst), 16))
			copy(fresh, dst)
			dst = fresh
		}
		idleState.kept = dst
		idleState.nextCompact = max(2*len(dst), 16)
	}
	idleState.kept = append(idleState.kept, weak.Make(c))
}

func keptCount() int {
	idleState.mu.Lock()
	defer idleState.mu.Unlock()
	return len(idleState.kept)
}

// gcWatch releases the engines of a pattern once they go unused for a whole
// collection cycle. It is unreachable as soon as it is armed, so its
// finalizer runs after the next collection; while the engines are in use it
// re-arms itself.
type gcWatch struct {
	c *core
	e *engines
}

func watch(c *core, e *engines) {
	if e.state.Or(engWatched)&engWatched == 0 {
		runtime.SetFinalizer(&gcWatch{c, e}, (*gcWatch).collected)
	}
}

func (w *gcWatch) collected() {
	if w.c.eng.Load() != w.e {
		return
	}
	if idleState.keep.Load() && keepFromWatch(w.c, w.e) {
		return
	}
	if w.e.state.And(^engUsed)&engUsed != 0 {
		runtime.SetFinalizer(&gcWatch{w.c, w.e}, (*gcWatch).collected)
		return
	}
	if idleState.keep.Load() && keepFromWatch(w.c, w.e) {
		return
	}
	w.c.eng.CompareAndSwap(w.e, nil)
}
