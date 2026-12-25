package cache

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestExpiryAndEviction(t *testing.T) {
	c := New[string, int](2)
	now := time.Unix(1000, 0)
	c.now = func() time.Time { return now }

	c.Set("a", 1, time.Minute)
	c.Set("b", 2, time.Minute)
	if v, ok := c.Get("a"); !ok || v != 1 {
		t.Fatalf("a = %d, %v", v, ok)
	}
	c.Set("c", 3, time.Minute) // b is the least recently used now
	if _, ok := c.Get("b"); ok {
		t.Fatal("b survived eviction")
	}
	if _, ok := c.Get("a"); !ok {
		t.Fatal("a was evicted although used")
	}
	now = now.Add(time.Minute)
	if _, ok := c.Get("a"); ok {
		t.Fatal("a outlived its ttl")
	}
	c.Set("zero", 1, 0)
	if _, ok := c.Get("zero"); ok {
		t.Fatal("a zero ttl was stored")
	}
}

func TestDoLoadsOnceAndSharesConcurrentLoads(t *testing.T) {
	c := New[string, int](10)
	var loads atomic.Int32
	release := make(chan struct{})
	var wg sync.WaitGroup
	results := make([]int, 20)
	for i := range results {
		wg.Go(func() {
			v, err := c.Do("k", func() (int, time.Duration, error) {
				loads.Add(1)
				<-release
				return 42, time.Minute, nil
			})
			if err != nil {
				t.Error(err)
			}
			results[i] = v
		})
	}
	time.Sleep(20 * time.Millisecond) // let them all queue behind the first load
	close(release)
	wg.Wait()
	if loads.Load() != 1 {
		t.Fatalf("loads = %d, want 1", loads.Load())
	}
	for _, v := range results {
		if v != 42 {
			t.Fatalf("results = %v", results)
		}
	}
	if v, err := c.Do("k", func() (int, time.Duration, error) { t.Fatal("loaded again"); return 0, 0, nil }); v != 42 || err != nil {
		t.Fatalf("cached Do = %d, %v", v, err)
	}
}

func TestErrorsAndPanicsAreNotStored(t *testing.T) {
	c := New[string, int](10)
	boom := errors.New("boom")
	if _, err := c.Do("k", func() (int, time.Duration, error) { return 0, time.Minute, boom }); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	func() {
		defer func() { _ = recover() }()
		_, _ = c.Do("k", func() (int, time.Duration, error) { panic("load") })
	}()
	if _, ok := c.Get("k"); ok {
		t.Fatal("a failed load was stored")
	}
	if v, err := c.Do("k", func() (int, time.Duration, error) { return 7, time.Minute, nil }); v != 7 || err != nil {
		t.Fatalf("Do after failures = %d, %v", v, err)
	}
}
