package coord

import (
	"context"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Two gateways are two handles on one coord.db: the limit holds across them.
func TestTurnSlotsHoldAcrossProcesses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "coord.db")
	a, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if ok, _, _ := a.TryTurnSlot("a/1", "a", 2, time.Minute); !ok {
		t.Fatal("first slot refused")
	}
	if ok, _, _ := b.TryTurnSlot("b/1", "b", 2, time.Minute); !ok {
		t.Fatal("second slot refused")
	}
	if ok, held, _ := b.TryTurnSlot("b/2", "b", 2, time.Minute); ok || held != 2 {
		t.Fatalf("third slot given (held %d)", held)
	}
	_ = a.ReleaseTurnSlot("a/1")
	if ok, _, _ := b.TryTurnSlot("b/2", "b", 2, time.Minute); !ok {
		t.Fatal("a released slot was not reusable")
	}
}

// A holder that died without releasing frees its slot when the lease ends.
func TestADeadHoldersSlotExpires(t *testing.T) {
	db := testDB(t)
	if ok, _, _ := db.TryTurnSlot("dead/1", "x", 1, 50*time.Millisecond); !ok {
		t.Fatal("refused")
	}
	if ok, _, _ := db.TryTurnSlot("live/1", "x", 1, time.Minute); ok {
		t.Fatal("given while the lease ran")
	}
	time.Sleep(80 * time.Millisecond)
	if ok, _, _ := db.TryTurnSlot("live/1", "x", 1, time.Minute); !ok {
		t.Fatal("expired lease not reclaimed")
	}
}

// Many turns through the gate: never more than Max at once, all of them run,
// and the ones that waited were told.
func TestTurnGateQueuesInsteadOfOverrunning(t *testing.T) {
	path := filepath.Join(t.TempDir(), "coord.db")
	var dbs []*DB
	for i := 0; i < 3; i++ {
		db, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		dbs = append(dbs, db)
	}
	var running, peak, done, waits int32
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		g := &TurnGate{DB: dbs[i%3], Agent: "agent", Max: 3, Poll: 5 * time.Millisecond,
			OnWait: func(int) { atomic.AddInt32(&waits, 1) }}
		wg.Add(1)
		go func() {
			defer wg.Done()
			release, err := g.Acquire(context.Background())
			if err != nil {
				t.Error(err)
				return
			}
			n := atomic.AddInt32(&running, 1)
			for {
				p := atomic.LoadInt32(&peak)
				if n <= p || atomic.CompareAndSwapInt32(&peak, p, n) {
					break
				}
			}
			time.Sleep(30 * time.Millisecond)
			atomic.AddInt32(&running, -1)
			release()
			atomic.AddInt32(&done, 1)
		}()
	}
	wg.Wait()
	if peak > 3 || done != 12 || waits == 0 {
		t.Fatalf("peak %d (max 3), done %d/12, waits %d", peak, done, waits)
	}
}

func TestATurnWaitingForASlotCanBeCancelled(t *testing.T) {
	db := testDB(t)
	_, _, _ = db.TryTurnSlot("busy", "x", 1, time.Minute)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := (&TurnGate{DB: db, Agent: "x", Max: 1, Poll: 5 * time.Millisecond}).Acquire(ctx); err == nil {
		t.Fatal("acquired a slot that was held")
	}
}

func TestAutoTurnSlots(t *testing.T) {
	for gb, want := range map[uint64]int{2: 2, 4: 3, 8: 19, 16: 52} {
		if got := AutoTurnSlots(gb << 30); got != want {
			t.Errorf("%d GB: %d slots, want %d", gb, got, want)
		}
	}
	if MachineTurnSlots(-1) != 0 || MachineTurnSlots(7) != 7 {
		t.Error("MachineTurnSlots does not resolve the config")
	}
	// Auto sizes from the machine's memory; where it cannot be read
	// (memtotal_other.go: Windows and the rest) there is no machine limit.
	if auto := MachineTurnSlots(0); (memTotal() > 0 && auto < 2) || (memTotal() == 0 && auto != 0) {
		t.Errorf("auto: %d slots with %d bytes of memory", auto, memTotal())
	}
}

// A turn that must wait says so through its own context (the bot turns it
// into "đang xếp hàng" in the person's reply); one that gets a slot at once
// says nothing.
func TestAWaitingTurnIsToldItWaits(t *testing.T) {
	db := testDB(t)
	g := &TurnGate{DB: db, Agent: "x", Max: 1, Poll: 5 * time.Millisecond}
	quiet := false
	rel, _ := g.Acquire(WithTurnWait(context.Background(), func(int) { quiet = true }))
	if quiet {
		t.Fatal("told to wait with a slot free")
	}
	told := make(chan int, 1)
	go func() {
		time.Sleep(40 * time.Millisecond)
		rel()
	}()
	rel2, err := g.Acquire(WithTurnWait(context.Background(), func(held int) { told <- held }))
	if err != nil {
		t.Fatal(err)
	}
	defer rel2()
	select {
	case held := <-told:
		if held != 1 {
			t.Fatalf("held %d, want 1", held)
		}
	default:
		t.Fatal("a turn that waited was not told")
	}
}
