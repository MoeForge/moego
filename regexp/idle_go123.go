//go:build !go1.24

package regexp

import (
	"runtime"
	"sync"
	"sync/atomic"
)

// On Go 1.23 (before the weak package), engStore keeps the engines pointer
// directly on core in default mode so searches incur no indirection or extra
// allocation. When idle-state retention is enabled, engines move into a
// separate engCell tracked by idleState.kept without keeping core alive;
// when core is collected, engOwner's finalizer clears the cell and marks it
// dead so the engines are collected and compaction drops the cell.
type engStore struct {
	direct atomic.Pointer[engines]
	cell   atomic.Pointer[engCell]
	owner  atomic.Pointer[engOwner]
}

type engCell struct {
	eng  atomic.Pointer[engines]
	dead atomic.Bool
}

type engOwner struct {
	cell *engCell
}

func (o *engOwner) finalize() {
	o.cell.dead.Store(true)
	o.cell.eng.Store(nil)
}

func (s *engStore) Load() *engines {
	if e := s.direct.Load(); e != nil {
		return e
	}
	if cell := s.cell.Load(); cell != nil {
		return cell.eng.Load()
	}
	return nil
}

func (s *engStore) ensureCell() *engCell {
	if cell := s.cell.Load(); cell != nil {
		return cell
	}
	cell := new(engCell)
	if s.cell.CompareAndSwap(nil, cell) {
		return cell
	}
	return s.cell.Load()
}

func (s *engStore) ensureOwner(cell *engCell) {
	if s.owner.Load() != nil {
		return
	}
	o := &engOwner{cell: cell}
	if s.owner.CompareAndSwap(nil, o) {
		runtime.SetFinalizer(o, (*engOwner).finalize)
	}
}

var idleState struct {
	keep        atomic.Bool
	mu          sync.Mutex
	kept        []*engCell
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
		for _, cell := range idleState.kept {
			if !cell.dead.Load() {
				if e := cell.eng.Load(); e != nil {
					watchCell(cell, e)
				}
			}
		}
		idleState.kept = nil
		idleState.nextCompact = 0
	}
	return prev
}

func (c *core) storeAndWatch(e *engines) {
	if !idleState.keep.Load() {
		c.eng.direct.Store(e)
		watchDirect(c, e)
		return
	}
	cell := c.eng.ensureCell()
	c.eng.ensureOwner(cell)
	cell.eng.Store(e)
	keepCell(cell, e)
	runtime.KeepAlive(c)
}

func keepCell(cell *engCell, e *engines) {
	idleState.mu.Lock()
	if !idleState.keep.Load() {
		if cell.eng.Load() == e {
			watchCell(cell, e)
		}
		idleState.mu.Unlock()
		return
	}
	if !cell.dead.Load() && cell.eng.Load() == e {
		registerKeptCellLocked(cell)
	}
	idleState.mu.Unlock()
}

func keepCellFromWatch(cell *engCell, e *engines) bool {
	idleState.mu.Lock()
	if !idleState.keep.Load() {
		idleState.mu.Unlock()
		return false
	}
	e.state.And(^engWatched)
	if !cell.dead.Load() && cell.eng.Load() == e {
		registerKeptCellLocked(cell)
	}
	idleState.mu.Unlock()
	return true
}

func keepDirectFromWatch(c *core, e *engines) bool {
	cell := c.eng.ensureCell()
	c.eng.ensureOwner(cell)
	idleState.mu.Lock()
	if !idleState.keep.Load() {
		idleState.mu.Unlock()
		return false
	}
	e.state.And(^engWatched)
	if c.eng.direct.Load() == e {
		// Publish in cell before clearing direct so concurrent Load never sees nil.
		cell.eng.Store(e)
		c.eng.direct.CompareAndSwap(e, nil)
		if !cell.dead.Load() {
			registerKeptCellLocked(cell)
		}
	}
	idleState.mu.Unlock()
	runtime.KeepAlive(c)
	return true
}

func registerKeptCellLocked(cell *engCell) {
	if len(idleState.kept) >= idleState.nextCompact {
		dst := idleState.kept[:0]
		for _, x := range idleState.kept {
			if !x.dead.Load() && x.eng.Load() != nil {
				dst = append(dst, x)
			}
		}
		clear(dst[len(dst):len(idleState.kept)])
		if cap(dst) > 64 && len(dst) <= cap(dst)/4 {
			fresh := make([]*engCell, len(dst), max(2*len(dst), 16))
			copy(fresh, dst)
			dst = fresh
		}
		idleState.kept = dst
		idleState.nextCompact = max(2*len(dst), 16)
	}
	idleState.kept = append(idleState.kept, cell)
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
	c    *core
	cell *engCell // nil when watching c.eng.direct
	e    *engines
}

func watchDirect(c *core, e *engines) {
	if e.state.Or(engWatched)&engWatched == 0 {
		runtime.SetFinalizer(&gcWatch{c: c, e: e}, (*gcWatch).collected)
	}
}

func watchCell(cell *engCell, e *engines) {
	if e.state.Or(engWatched)&engWatched == 0 {
		runtime.SetFinalizer(&gcWatch{cell: cell, e: e}, (*gcWatch).collected)
	}
}

func (w *gcWatch) collected() {
	if w.cell != nil {
		if w.cell.eng.Load() != w.e {
			return
		}
		if idleState.keep.Load() && keepCellFromWatch(w.cell, w.e) {
			return
		}
		if w.e.state.And(^engUsed)&engUsed != 0 {
			runtime.SetFinalizer(&gcWatch{cell: w.cell, e: w.e}, (*gcWatch).collected)
			return
		}
		if idleState.keep.Load() && keepCellFromWatch(w.cell, w.e) {
			return
		}
		w.cell.eng.CompareAndSwap(w.e, nil)
		return
	}
	if w.c.eng.direct.Load() != w.e {
		return
	}
	if idleState.keep.Load() && keepDirectFromWatch(w.c, w.e) {
		return
	}
	if w.e.state.And(^engUsed)&engUsed != 0 {
		runtime.SetFinalizer(&gcWatch{c: w.c, e: w.e}, (*gcWatch).collected)
		return
	}
	if idleState.keep.Load() && keepDirectFromWatch(w.c, w.e) {
		return
	}
	w.c.eng.direct.CompareAndSwap(w.e, nil)
}
