package coord

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log"
	"time"
)

// Turn slots: how many agent turns run at once on this machine, counted
// across every gateway that shares this database.
//
// Each turn is a CLI process of its own (claude, codex, opencode), ~160 MB
// at the least (measured 2026-12-08) and far more with tools. Each gateway
// capped itself at 3, but three gateways and their task lanes had no cap
// together: on a small VPS a burst of users became swap, then the OOM killer
// picking a turn at random. A slot is a row here, leased: the holder renews
// it while its turn runs, and a holder that died without releasing frees it
// when the lease runs out. A turn without a slot waits — a few seconds of
// queue instead of a machine that stops answering everyone.

const turnSlotsSchema = `CREATE TABLE IF NOT EXISTS turn_slots (
	holder      TEXT PRIMARY KEY,
	agent       TEXT NOT NULL,
	acquired_at TEXT NOT NULL,
	expires_at  TEXT NOT NULL
)`

// TryTurnSlot takes a slot for holder if fewer than max are held, dropping
// expired leases first. It reports whether it got one and how many were held
// before the call.
func (db *DB) TryTurnSlot(holder, agent string, max int, ttl time.Duration) (bool, int, error) {
	tx, err := db.conn.Begin()
	if err != nil {
		return false, 0, err
	}
	defer tx.Rollback()
	now := time.Now()
	if _, err := tx.Exec(`DELETE FROM turn_slots WHERE expires_at < ?`, ts(now)); err != nil {
		return false, 0, err
	}
	var held int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM turn_slots`).Scan(&held); err != nil {
		return false, 0, err
	}
	if held >= max {
		return false, held, tx.Commit()
	}
	if _, err := tx.Exec(`INSERT INTO turn_slots (holder, agent, acquired_at, expires_at) VALUES (?, ?, ?, ?)`,
		holder, agent, ts(now), ts(now.Add(ttl))); err != nil {
		return false, held, err
	}
	return true, held, tx.Commit()
}

// RenewTurnSlot extends a held slot's lease. False: it was lost (expired and
// taken), which the holder can only log — its turn is already running.
func (db *DB) RenewTurnSlot(holder string, ttl time.Duration) (bool, error) {
	res, err := db.conn.Exec(`UPDATE turn_slots SET expires_at = ? WHERE holder = ?`, ts(time.Now().Add(ttl)), holder)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// ReleaseTurnSlot frees a slot.
func (db *DB) ReleaseTurnSlot(holder string) error {
	_, err := db.conn.Exec(`DELETE FROM turn_slots WHERE holder = ?`, holder)
	return err
}

// TurnSlotsHeld counts the live slots, per agent.
func (db *DB) TurnSlotsHeld() (map[string]int, error) {
	rows, err := db.conn.Query(`SELECT agent, COUNT(*) FROM turn_slots WHERE expires_at >= ? GROUP BY agent`, ts(time.Now()))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var a string
		var n int
		if err := rows.Scan(&a, &n); err != nil {
			return nil, err
		}
		out[a] = n
	}
	return out, rows.Err()
}

// TurnGate hands out the machine's turn slots to one agent's turns.
type TurnGate struct {
	DB    *DB
	Agent string
	Max   int           // slots on the machine
	TTL   time.Duration // lease; renewed every TTL/3 while the turn runs
	Poll  time.Duration // how often a waiting turn tries again
	// OnWait is called once when a turn has to wait, with how many slots
	// are held: the place to tell the person their turn is queued.
	OnWait func(held int)
}

// Acquire blocks until a slot is free or ctx ends, and returns its release.
// A database error lets the turn run: the gate is there to spare memory, and
// refusing every user because coord.db is busy would be the larger failure.
func (g *TurnGate) Acquire(ctx context.Context) (func(), error) {
	if g == nil || g.DB == nil || g.Max <= 0 {
		return func() {}, nil
	}
	ttl, poll := g.TTL, g.Poll
	if ttl <= 0 {
		ttl = 2 * time.Minute
	}
	if poll <= 0 {
		poll = 500 * time.Millisecond
	}
	var b [6]byte
	_, _ = rand.Read(b[:])
	holder := fmt.Sprintf("%s/%s", g.Agent, hex.EncodeToString(b[:]))
	waited := false
	start := time.Now()
	for {
		ok, held, err := g.DB.TryTurnSlot(holder, g.Agent, g.Max, ttl)
		if err != nil {
			log.Printf("turn slots: %v — running without a slot", err)
			return func() {}, nil
		}
		if ok {
			if waited {
				log.Printf("turn slots: %s waited %s for a slot (%d/%d held)", g.Agent, time.Since(start).Round(time.Millisecond), held+1, g.Max)
			}
			break
		}
		if !waited {
			waited = true
			if g.OnWait != nil {
				g.OnWait(held)
			}
			if f := turnWaitNotice(ctx); f != nil {
				f(held)
			}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(poll):
		}
	}
	stop := make(chan struct{})
	go func() {
		t := time.NewTicker(ttl / 3)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				if ok, err := g.DB.RenewTurnSlot(holder, ttl); err != nil || !ok {
					log.Printf("turn slots: renew %s: ok=%v err=%v", holder, ok, err)
				}
			}
		}
	}()
	return func() {
		close(stop)
		if err := g.DB.ReleaseTurnSlot(holder); err != nil {
			log.Printf("turn slots: release %s: %v", holder, err)
		}
	}, nil
}

// Sizing, from measurements on 2026-12-08: a bare `claude -p` turn peaks at
// ~160 MB RSS, one that runs Bash and Read at ~185 MB. perTurn leaves room
// for a turn's MCP servers and a long context. reserve is what the machine
// keeps for itself: OS, the gateways and dashboard, SQLite's cache, and the
// runtime supervisor's apps (capped at 2 GB on Linux).
const (
	turnReserve = 3200 << 20
	turnPerTurn = 250 << 20
	turnMinimum = 2
)

// AutoTurnSlots is how many turns fit in a machine with total bytes of
// memory: 8 GB gives 19.
func AutoTurnSlots(total uint64) int {
	if total <= turnReserve {
		return turnMinimum
	}
	n := int((total - turnReserve) / turnPerTurn)
	if n < turnMinimum {
		n = turnMinimum
	}
	return n
}

// MachineTurnSlots resolves the configured limit: 0 = from memory,
// negative = none (0 returned).
func MachineTurnSlots(configured int) int {
	switch {
	case configured < 0:
		return 0
	case configured > 0:
		return configured
	}
	total := memTotal()
	if total == 0 {
		return 0
	}
	return AutoTurnSlots(total)
}

type turnWaitKey struct{}

// WithTurnWait attaches to a turn's context what to do when its turn has to
// wait for a machine slot: tell the person, through the turn's own sink.
func WithTurnWait(ctx context.Context, notice func(held int)) context.Context {
	return context.WithValue(ctx, turnWaitKey{}, notice)
}

func turnWaitNotice(ctx context.Context) func(int) {
	f, _ := ctx.Value(turnWaitKey{}).(func(int))
	return f
}
