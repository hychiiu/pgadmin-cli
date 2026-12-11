package state

import (
	"fmt"
	"sync"
	"testing"
)

// Concurrent updates must not overwrite each other: before UpdateGuard, a
// passphrase prompt saving its stale copy could silently undo a `lock`.
func TestUpdateGuardNoLostUpdates(t *testing.T) {
	s := &Store{Dir: t.TempDir()}
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if _, err := s.UpdateGuard(func(g *Guard) error {
				g.SetLocked(fmt.Sprintf("Srv/db%02d", i), true)
				return nil
			}); err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	g, err := s.LoadGuard()
	if err != nil {
		t.Fatal(err)
	}
	if len(g.LockedDBs) != 20 {
		t.Fatalf("got %d locked dbs, want 20: %v", len(g.LockedDBs), g.LockedDBs)
	}
}

func TestUpdateGuardErrorSavesNothing(t *testing.T) {
	s := &Store{Dir: t.TempDir()}
	_, err := s.UpdateGuard(func(g *Guard) error {
		g.SetLocked("Srv/db", true)
		return fmt.Errorf("boom")
	})
	if err == nil {
		t.Fatal("expected error")
	}
	if s.Exists("guard.json") {
		t.Fatal("guard.json written despite error")
	}
}
