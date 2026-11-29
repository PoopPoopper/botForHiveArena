package budget

import (
	"testing"
	"time"
)

func TestTrackerNormalAllocationAndAccounting(t *testing.T) {
	now := time.Date(2026, 11, 27, 18, 0, 0, 0, time.UTC)
	cfg := DefaultConfig()
	cfg.Now = func() time.Time { return now }

	tr := NewTracker(cfg)

	// Turn 0 of 1000: 285s usable / 1000 = 285ms/turn minus I/O + margin => healthy positive compute budget.
	turnStart := now.Add(-15 * time.Millisecond)
	alloc := tr.AllocateTurn(turnStart, 0, 1000)
	if alloc.FastPath {
		t.Fatalf("expected normal mode on turn 0, got FastPath (alloc=%+v)", alloc)
	}
	if alloc.ComputeBudget <= 100*time.Millisecond || alloc.ComputeBudget > cfg.MaxTurnCompute {
		t.Fatalf("unexpected compute budget on turn 0: %s", alloc.ComputeBudget)
	}

	tr.RecordTurn(40*time.Millisecond, 20*time.Millisecond)
	snap := tr.Snapshot()
	wantUsed := 40*time.Millisecond + cfg.PerTurnMargin
	if snap.EstimatedUsed != wantUsed {
		t.Fatalf("EstimatedUsed = %s, want %s", snap.EstimatedUsed, wantUsed)
	}
	if snap.TurnsRecorded != 1 {
		t.Fatalf("TurnsRecorded = %d, want 1", snap.TurnsRecorded)
	}
}

func TestTrackerEntersFastPathWhenBudgetTight(t *testing.T) {
	now := time.Date(2026, 11, 27, 18, 0, 0, 0, time.UTC)
	cfg := DefaultConfig()
	cfg.TotalBudget = 60 * time.Second
	cfg.SafetyReserve = 10 * time.Second
	cfg.Now = func() time.Time { return now }

	tr := NewTracker(cfg)

	// Consume 25 missed turns (25 * 2s = 50s == usable budget).
	for range 25 {
		tr.RecordMissedTurn()
	}

	alloc := tr.AllocateTurn(now, 25, 1000)
	if !alloc.FastPath {
		t.Fatalf("expected FastPath once usable budget exhausted, got %+v", alloc)
	}
	if alloc.ComputeBudget != 0 {
		t.Fatalf("expected 0 compute budget in FastPath, got %s", alloc.ComputeBudget)
	}
}

func TestTrackerEntersFastPathWhenTurnAlreadySlow(t *testing.T) {
	now := time.Date(2026, 11, 27, 18, 0, 0, 0, time.UTC)
	cfg := DefaultConfig()
	cfg.Now = func() time.Time { return now }

	tr := NewTracker(cfg)

	// Suppose GET /game already consumed 1.49s of the 1.5s hard cap.
	turnStart := now.Add(-1490 * time.Millisecond)
	alloc := tr.AllocateTurn(turnStart, 5, 1000)
	if !alloc.FastPath {
		t.Fatalf("expected FastPath when turn nearly at TurnHardCap, got %+v", alloc)
	}
}

func TestTrackerFiveMinuteCumulativeLifecycleAndFallback(t *testing.T) {
	now := time.Date(2026, 11, 27, 18, 0, 0, 0, time.UTC)
	cfg := DefaultConfig()
	cfg.Now = func() time.Time { return now }

	if cfg.TotalBudget != 5*time.Minute {
		t.Fatalf("DefaultTotalBudget = %s, want 5m", cfg.TotalBudget)
	}

	tr := NewTracker(cfg)

	// Phase 1: Normal play over 400 turns averaging 300ms + 12ms margin = 312ms/turn (~124.8s).
	firstAlloc := tr.AllocateTurn(now.Add(-10*time.Millisecond), 0, 1000)
	if firstAlloc.FastPath || firstAlloc.ComputeBudget <= 0 {
		t.Fatalf("turn 0 should allocate normal compute budget, got %+v", firstAlloc)
	}

	for turn := uint(0); turn < 400; turn++ {
		tr.RecordTurn(300*time.Millisecond, 20*time.Millisecond)
	}
	midSnap := tr.Snapshot()
	if midSnap.TurnsRecorded != 400 {
		t.Fatalf("TurnsRecorded = %d, want 400", midSnap.TurnsRecorded)
	}
	if midSnap.EstimatedUsed >= cfg.TotalBudget-cfg.SafetyReserve {
		t.Fatalf("expected usable budget remaining at turn 400, estUsed=%s", midSnap.EstimatedUsed)
	}

	// Phase 2: Heavy turns + missed-turn 2s penalties push estimatedUsed past TotalBudget - SafetyReserve (4m45s).
	enteredFastPathTurn := -1
	for turn := uint(400); turn < 1000; turn++ {
		alloc := tr.AllocateTurn(now.Add(-10*time.Millisecond), turn, 1000)
		if alloc.FastPath {
			enteredFastPathTurn = int(turn)
			// Safety reserve must still remain unspent when entering FastPath.
			if alloc.Remaining <= 0 {
				t.Fatalf("expected positive safety reserve remaining upon entering FastPath, got %s", alloc.Remaining)
			}
			break
		}
		if turn%5 == 0 {
			tr.RecordMissedTurn() // 2s server penalty
		} else {
			tr.RecordTurn(500*time.Millisecond, 25*time.Millisecond)
		}
	}

	if enteredFastPathTurn < 0 {
		t.Fatalf("expected tracker to enter FastPath before exhausting 5m budget; final snap=%+v", tr.Snapshot())
	}

	// Phase 3: Deplete remaining usable budget past TotalBudget - SafetyReserve (4m45s).
	for tr.Snapshot().Remaining > cfg.SafetyReserve {
		tr.RecordMissedTurn()
	}

	// Edge cases: negative durations, zero maxTurns fallback, and currentTurn >= maxTurns must not panic
	// and must stay in FastPath once usable budget is completely depleted.
	tr.RecordTurn(-50*time.Millisecond, -10*time.Millisecond)
	edgeAlloc := tr.AllocateTurn(now.Add(10*time.Millisecond), 1200, 0)
	if !edgeAlloc.FastPath || edgeAlloc.ComputeBudget != 0 {
		t.Fatalf("expected FastPath with 0 compute once usable budget is depleted, got %+v", edgeAlloc)
	}
}

func TestTrackerCriticalReserveGuard(t *testing.T) {
	now := time.Date(2026, 11, 27, 18, 0, 0, 0, time.UTC)
	cfg := DefaultConfig()
	cfg.TotalBudget = 60 * time.Second
	cfg.SafetyReserve = 12 * time.Second
	cfg.CriticalReserve = 4 * time.Second
	cfg.Now = func() time.Time { return now }

	tr := NewTracker(cfg)

	// 48s used -> 12s remaining (== SafetyReserve, > CriticalReserve): FastPath without Critical.
	for range 24 {
		tr.RecordMissedTurn()
	}
	fastAlloc := tr.AllocateTurn(now, 24, 1000)
	if !fastAlloc.FastPath || fastAlloc.Critical {
		t.Fatalf("expected FastPath=true Critical=false at SafetyReserve boundary, got %+v", fastAlloc)
	}

	// 56s used -> 4s remaining (<= CriticalReserve): Critical guard engaged.
	for range 4 {
		tr.RecordMissedTurn()
	}
	critAlloc := tr.AllocateTurn(now, 28, 1000)
	if !critAlloc.FastPath || !critAlloc.Critical || critAlloc.ComputeBudget != 0 {
		t.Fatalf("expected FastPath=true Critical=true ComputeBudget=0 at CriticalReserve, got %+v", critAlloc)
	}
	if critAlloc.Remaining != 4*time.Second {
		t.Fatalf("Remaining = %s, want 4s", critAlloc.Remaining)
	}

	// Small custom SafetyReserve clamps default CriticalReserve below SafetyReserve.
	smallCfg := Config{
		TotalBudget:   20 * time.Second,
		SafetyReserve: 4 * time.Second,
		Now:           func() time.Time { return now },
	}
	smallTr := NewTracker(smallCfg)
	// 16s used -> 4s remaining: FastPath, not yet Critical (clamped CriticalReserve = 2s).
	for range 8 {
		smallTr.RecordMissedTurn()
	}
	a1 := smallTr.AllocateTurn(now, 8, 1000)
	if !a1.FastPath || a1.Critical {
		t.Fatalf("expected FastPath=true Critical=false at 4s remaining with clamped CriticalReserve=2s, got %+v", a1)
	}
	// 18s used -> 2s remaining: Critical engaged.
	smallTr.RecordMissedTurn()
	a2 := smallTr.AllocateTurn(now, 9, 1000)
	if !a2.FastPath || !a2.Critical {
		t.Fatalf("expected Critical=true at 2s remaining, got %+v", a2)
	}
}
