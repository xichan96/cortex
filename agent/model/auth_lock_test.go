package model

import (
	"sync"
	"testing"
)

func TestLockForPathIsStable(t *testing.T) {
	a := lockForPath("/tmp/cortex-cred-a.json")
	b := lockForPath("/tmp/cortex-cred-a.json")
	if a != b {
		t.Fatal("same path must map to the same shard")
	}
	if a == nil {
		t.Fatal("lockForPath returned nil")
	}
}

func TestLockForPathSerializesSameShard(t *testing.T) {
	mu := lockForPath("/tmp/cortex-cred-serialized.json")
	var (
		wg      sync.WaitGroup
		inside  int
		maxSeen int
	)
	var guard sync.Mutex
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			mu.Lock()
			defer mu.Unlock()
			guard.Lock()
			inside++
			if inside > maxSeen {
				maxSeen = inside
			}
			guard.Unlock()
			guard.Lock()
			inside--
			guard.Unlock()
		}()
	}
	wg.Wait()
	if maxSeen != 1 {
		t.Fatalf("max concurrent holders = %d, want 1", maxSeen)
	}
}
