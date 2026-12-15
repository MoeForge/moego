package regexp

import (
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// collectUntil runs collections until cond holds or a deadline passes.
func collectUntil(cond func() bool) bool {
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		runtime.GC()
		time.Sleep(time.Millisecond) // let finalizers run
		if cond() {
			return true
		}
	}
	return false
}

func TestEnginesReleasedWhenIdle(t *testing.T) {
	re := MustCompile(`[a-z]+@[a-z]+\.com`)
	s := "write to bob@example.com today"
	want := []int{9, 24}
	if got := re.FindStringIndex(s); !equalInts(got, want) {
		t.Fatalf("FindStringIndex = %v, want %v", got, want)
	}
	if re.c.eng.Load() == nil {
		t.Fatal("engines not built")
	}
	if !collectUntil(func() bool { return re.c.eng.Load() == nil }) {
		t.Fatal("engines still held after idle collections")
	}
	if got := re.FindStringIndex(s); !equalInts(got, want) {
		t.Fatalf("after release: FindStringIndex = %v, want %v", got, want)
	}
	if re.c.eng.Load() == nil {
		t.Fatal("engines not rebuilt")
	}
}

func TestEnginesKeptWhileUsed(t *testing.T) {
	re := MustCompile(`\w+@\w+`)
	re.MatchString("a@b")
	e := re.c.eng.Load()
	for i := 0; i < 5; i++ {
		re.MatchString("x@y")
		runtime.GC()
		time.Sleep(time.Millisecond)
	}
	if re.c.eng.Load() != e {
		t.Fatal("engines released while in use")
	}
}

// TestEnginesConcurrentGC searches from several goroutines while
// collections release and rebuild the engines.
func TestEnginesConcurrentGC(t *testing.T) {
	pats := []string{`[a-z]+@[a-z]+\.com`, `(?i)error|warn`, `\b\d{3}-\d{4}\b`, `x[^y]*y$`}
	in := "Error: call 555-1234 or mail bob@example.com; warn x..y"
	var res []string
	for _, p := range pats {
		res = append(res, sprint(MustCompile(p).FindAllStringIndex(in, -1)))
	}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				runtime.GC()
			}
		}
	}()
	var errs sync.Map
	var work sync.WaitGroup
	for g := 0; g < 4; g++ {
		work.Add(1)
		go func() {
			defer work.Done()
			res2 := make([]*Regexp, len(pats))
			for i, p := range pats {
				res2[i] = MustCompile(p)
			}
			for k := 0; k < 2000; k++ {
				i := k % len(pats)
				if got := sprint(res2[i].FindAllStringIndex(in, -1)); got != res[i] {
					errs.Store(pats[i], [2]string{got, res[i]})
				}
			}
		}()
	}
	work.Wait()
	close(stop)
	wg.Wait()
	errs.Range(func(k, v any) bool {
		t.Errorf("%s: got/want %v", k, v)
		return true
	})
}

func equalInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func sprint(m [][]int) string {
	b := []byte{}
	for _, x := range m {
		for _, v := range x {
			b = append(b, byte('0'+v/10), byte('0'+v%10), ',')
		}
		b = append(b, ';')
	}
	return string(b)
}

var gcTestSeq atomic.Int64

func runIdleGCs(n int) {
	for i := 0; i < n; i++ {
		runtime.GC()
		time.Sleep(2 * time.Millisecond)
	}
}

func TestKeepIdleState(t *testing.T) {
	defer SetKeepIdleState(SetKeepIdleState(false))
	if prev := SetKeepIdleState(true); prev {
		t.Fatal("default SetKeepIdleState = true, want false")
	}
	if prev := SetKeepIdleState(true); !prev {
		t.Fatal("second SetKeepIdleState(true) returned false, want true")
	}

	re := MustCompile(`[a-z]+@[a-z]+\.org`)
	s := "mail alice@example.org now"
	want := []int{5, 22}
	if got := re.FindStringIndex(s); !equalInts(got, want) {
		t.Fatalf("FindStringIndex = %v, want %v", got, want)
	}
	e := re.c.eng.Load()
	if e == nil {
		t.Fatal("engines not built")
	}

	set := MustCompileSet([]string{
		`(?i)\brm\s+-[a-z]*rf\b`,
		`[a-z]+@[a-z]+\.org`,
	})
	if !set.MatchString(s) {
		t.Fatal("Set.MatchString = false, want true")
	}
	if got := set.MatchesString(s); !equalInts(got, []int{1}) {
		t.Fatalf("Set.MatchesString = %v, want [1]", got)
	}
	setUnionE := set.union.c.eng.Load()
	if setUnionE == nil {
		t.Fatal("Set union engines not built")
	}
	setResE := make([]*engines, len(set.res))
	for i, r := range set.res {
		setResE[i] = r.c.eng.Load()
		if setResE[i] == nil {
			t.Fatalf("Set res[%d] engines not built", i)
		}
	}

	runIdleGCs(6)
	if re.c.eng.Load() != e {
		t.Fatal("Regexp engines released or rebuilt while keep idle state is on")
	}
	if set.union.c.eng.Load() != setUnionE {
		t.Fatal("Set union engines released or rebuilt while keep idle state is on")
	}
	for i, r := range set.res {
		if r.c.eng.Load() != setResE[i] {
			t.Fatalf("Set res[%d] engines released or rebuilt while keep idle state is on", i)
		}
	}

	if prev := SetKeepIdleState(false); !prev {
		t.Fatal("SetKeepIdleState(false) returned false, want true")
	}
	if !collectUntil(func() bool { return re.c.eng.Load() == nil }) {
		t.Fatal("Regexp engines not released after disabling keep idle state")
	}
	if !collectUntil(func() bool { return set.union.c.eng.Load() == nil }) {
		t.Fatal("Set union engines not released after disabling keep idle state")
	}
	for i, r := range set.res {
		if !collectUntil(func() bool { return r.c.eng.Load() == nil }) {
			t.Fatalf("Set res[%d] engines not released after disabling keep idle state", i)
		}
	}
	if got := re.FindStringIndex(s); !equalInts(got, want) {
		t.Fatalf("after release: FindStringIndex = %v, want %v", got, want)
	}
	if got := set.MatchesString(s); !equalInts(got, []int{1}) {
		t.Fatalf("after release: Set.MatchesString = %v, want [1]", got)
	}
	runtime.KeepAlive(re)
	runtime.KeepAlive(set)
}

func TestKeepIdleStatePreexisting(t *testing.T) {
	defer SetKeepIdleState(SetKeepIdleState(false))
	re := MustCompile(`preexist-[a-z]+\d+`)
	if !re.MatchString("preexist-abc123") {
		t.Fatal("MatchString = false, want true")
	}
	e := re.c.eng.Load()
	if e == nil {
		t.Fatal("engines not built")
	}
	// Enable keep after gcWatch is already armed.
	SetKeepIdleState(true)
	runIdleGCs(6)
	if re.c.eng.Load() != e {
		t.Fatal("preexisting engines released after enabling keep idle state")
	}
	// Disable keep again; engines should now release when idle.
	SetKeepIdleState(false)
	if !collectUntil(func() bool { return re.c.eng.Load() == nil }) {
		t.Fatal("preexisting engines not released after disabling keep idle state")
	}
	runtime.KeepAlive(re)
}

func TestKeepIdleStateToggle(t *testing.T) {
	defer SetKeepIdleState(SetKeepIdleState(false))
	defer SetCacheSize(SetCacheSize(DefaultCacheSize))

	// Test both an uncached pattern and a cached pattern across repeated toggles.
	id := gcTestSeq.Add(1)
	uncached := MustCompile(fmt.Sprintf(`toggle-uncached-%d-[a-z]+-\d+`, id))
	cachedPat := fmt.Sprintf(`toggle-cached-%d-[a-z]+-\d+`, id)
	_ = MustCompile(cachedPat)
	cached := MustCompile(cachedPat)
	cases := []struct {
		name string
		re   *Regexp
		in   string
	}{
		{"uncached", uncached, fmt.Sprintf("toggle-uncached-%d-ab-42", id)},
		{"cached", cached, fmt.Sprintf("toggle-cached-%d-ab-42", id)},
	}

	for _, tc := range cases {
		// Phase 1: OFF -> release
		if !tc.re.MatchString(tc.in) {
			t.Fatalf("%s: match failed", tc.name)
		}
		if !collectUntil(func() bool { return tc.re.c.eng.Load() == nil }) {
			t.Fatalf("%s: phase 1 (off) did not release", tc.name)
		}

		// Phase 2: ON -> keep across idle GCs
		SetKeepIdleState(true)
		if !tc.re.MatchString(tc.in) {
			t.Fatalf("%s: match failed", tc.name)
		}
		e2 := tc.re.c.eng.Load()
		runIdleGCs(5)
		if tc.re.c.eng.Load() != e2 {
			t.Fatalf("%s: phase 2 (on) released engines", tc.name)
		}

		// Phase 3: OFF -> release
		SetKeepIdleState(false)
		if !collectUntil(func() bool { return tc.re.c.eng.Load() == nil }) {
			t.Fatalf("%s: phase 3 (off) did not release", tc.name)
		}

		// Phase 4: ON -> rapid toggle OFF -> ON -> OFF without GC between middle steps
		SetKeepIdleState(true)
		if !tc.re.MatchString(tc.in) {
			t.Fatalf("%s: match failed", tc.name)
		}
		e4 := tc.re.c.eng.Load()
		SetKeepIdleState(false)
		SetKeepIdleState(true)
		runIdleGCs(5)
		if tc.re.c.eng.Load() != e4 {
			t.Fatalf("%s: phase 4 (rapid toggle back on) released engines", tc.name)
		}

		// Phase 5: OFF -> release
		SetKeepIdleState(false)
		if !collectUntil(func() bool { return tc.re.c.eng.Load() == nil }) {
			t.Fatalf("%s: phase 5 (off) did not release", tc.name)
		}
	}
	runtime.KeepAlive(uncached)
	runtime.KeepAlive(cached)
}

func TestKeepIdleStateConcurrentToggle(t *testing.T) {
	defer SetKeepIdleState(SetKeepIdleState(false))
	pats := []string{
		`[a-z]+@[a-z]+\.net`,
		`(?i)alert|critical`,
		`\b\d{4}-\d{2}-\d{2}\b`,
		`k[a-z]+=[0-9]+$`,
	}
	in := "Alert: 2026-12-14 mail ops@example.net; critical kfoo=99"
	res := make([]*Regexp, len(pats))
	want := make([]string, len(pats))
	for i, p := range pats {
		res[i] = MustCompile(p)
		want[i] = sprint(res[i].FindAllStringIndex(in, -1))
	}

	stop := make(chan struct{})
	var bg sync.WaitGroup
	bg.Add(2)
	go func() {
		defer bg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				runtime.GC()
			}
		}
	}()
	go func() {
		defer bg.Done()
		for keep := true; ; keep = !keep {
			select {
			case <-stop:
				return
			default:
				SetKeepIdleState(keep)
				runtime.Gosched()
			}
		}
	}()

	var errs sync.Map
	var work sync.WaitGroup
	for g := 0; g < 4; g++ {
		work.Add(1)
		go func(g int) {
			defer work.Done()
			local := make([]*Regexp, len(pats))
			for i, p := range pats {
				local[i] = MustCompile(p)
			}
			for k := 0; k < 1000; k++ {
				i := (k + g) % len(pats)
				if got := sprint(res[i].FindAllStringIndex(in, -1)); got != want[i] {
					errs.Store(pats[i], [2]string{got, want[i]})
				}
				if got := sprint(local[i].FindAllStringIndex(in, -1)); got != want[i] {
					errs.Store("local:"+pats[i], [2]string{got, want[i]})
				}
			}
		}(g)
	}
	work.Wait()
	close(stop)
	bg.Wait()
	errs.Range(func(k, v any) bool {
		t.Errorf("%s: got/want %v", k, v)
		return true
	})

	// After turning off, every pattern must still release cleanly when idle.
	SetKeepIdleState(false)
	for i, r := range res {
		if !collectUntil(func() bool { return r.c.eng.Load() == nil }) {
			t.Fatalf("pat[%d] engines not released after concurrent toggling ended", i)
		}
	}
	runtime.KeepAlive(res)
}

func TestKeepIdleStateNoLeak(t *testing.T) {
	defer SetKeepIdleState(SetKeepIdleState(false))
	defer SetCacheSize(SetCacheSize(DefaultCacheSize))
	SetKeepIdleState(true)

	t.Run("uncached", func(t *testing.T) {
		var reFreed, engFreed atomic.Bool
		id := gcTestSeq.Add(1)
		pat := fmt.Sprintf(`noleak-uncached-%d-[a-z]+-\d+`, id)
		in := fmt.Sprintf("noleak-uncached-%d-xyz-123", id)
		func() {
			// Compiled once, so not admitted to the compile cache.
			re := MustCompile(pat)
			if !re.MatchString(in) {
				t.Fatal("MatchString = false, want true")
			}
			e := re.c.eng.Load()
			if e == nil {
				t.Fatal("engines not built")
			}
			runtime.SetFinalizer(re, func(*Regexp) { reFreed.Store(true) })
			runtime.SetFinalizer(e, func(*engines) { engFreed.Store(true) })
		}()
		if !collectUntil(func() bool { return reFreed.Load() && engFreed.Load() }) {
			t.Fatalf("dropped uncached Regexp leaked while keep idle state is on: reFreed=%v engFreed=%v",
				reFreed.Load(), engFreed.Load())
		}
	})

	t.Run("cache-reset", func(t *testing.T) {
		SetCacheSize(DefaultCacheSize)
		var reFreed, engFreed atomic.Bool
		id := gcTestSeq.Add(1)
		pat := fmt.Sprintf(`noleak-cached-%d-[a-z]+-\d+`, id)
		in := fmt.Sprintf("noleak-cached-%d-abc-99", id)
		func() {
			_ = MustCompile(pat)
			re := MustCompile(pat) // admitted to compile cache
			if !re.MatchString(in) {
				t.Fatal("MatchString = false, want true")
			}
			e := re.c.eng.Load()
			if e == nil {
				t.Fatal("engines not built")
			}
			runtime.SetFinalizer(re, func(*Regexp) { reFreed.Store(true) })
			runtime.SetFinalizer(e, func(*engines) { engFreed.Store(true) })
		}()
		// Still pinned by the compile cache.
		runIdleGCs(4)
		if engFreed.Load() {
			t.Fatal("cached engines freed before cache eviction/reset")
		}
		// Resetting cache drops the cache reference; both core and engines must collect even with keep == true.
		SetCacheSize(DefaultCacheSize)
		if !collectUntil(func() bool { return reFreed.Load() && engFreed.Load() }) {
			t.Fatalf("evicted cached Regexp leaked while keep idle state is on: reFreed=%v engFreed=%v",
				reFreed.Load(), engFreed.Load())
		}
	})

	t.Run("registry-compaction", func(t *testing.T) {
		SetCacheSize(0)
		id := gcTestSeq.Add(1)
		for batch := 0; batch < 10; batch++ {
			for i := 0; i < 40; i++ {
				p := fmt.Sprintf(`compact-%d-%d-%d-[a-z]+\d+`, id, batch, i)
				re := MustCompile(p)
				if !re.MatchString(fmt.Sprintf("compact-%d-%d-%d-ab1", id, batch, i)) {
					t.Fatal("MatchString = false, want true")
				}
			}
			runIdleGCs(3)
		}
		// Trigger one more registration so compaction runs after the last batch was collected.
		last := MustCompile(fmt.Sprintf(`compact-final-%d-[a-z]+\d+`, id))
		last.MatchString(fmt.Sprintf("compact-final-%d-z9", id))
		if n := keptCount(); n >= 100 {
			t.Fatalf("kept registry not compacted: len=%d after 400 dropped patterns", n)
		}
		runtime.KeepAlive(last)
	})
}

func TestKeepIdleStateCacheIsolation(t *testing.T) {
	defer SetKeepIdleState(SetKeepIdleState(false))
	defer SetCacheSize(SetCacheSize(DefaultCacheSize))

	id := gcTestSeq.Add(1)
	pat := fmt.Sprintf(`cache-iso-%d-[a-z]+-\d+`, id)
	in := fmt.Sprintf("cache-iso-%d-ok-7", id)
	func() {
		defer SetKeepIdleState(SetKeepIdleState(true))
		_ = MustCompile(pat)
		re := MustCompile(pat) // admitted to compile cache
		if !re.MatchString(in) {
			t.Fatal("MatchString = false, want true")
		}
		runIdleGCs(4)
		if re.c.eng.Load() == nil {
			t.Fatal("cached engines released while keep was on")
		}
	}()

	// Now keep is false again; fetching the same cached core must release when idle.
	re2 := MustCompile(pat)
	if !collectUntil(func() bool { return re2.c.eng.Load() == nil }) {
		t.Fatal("cached pattern remained pinned after restoring SetKeepIdleState(false)")
	}
	runtime.KeepAlive(re2)
}
