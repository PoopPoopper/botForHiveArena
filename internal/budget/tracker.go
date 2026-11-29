package budget

import (
	"sync"
	"time"
)

const (
	// DefaultTotalBudget matches the ladder's 5-minute cumulative time limit.
	DefaultTotalBudget = 5 * time.Minute
	// DefaultTurnTimeout matches the server's per-turn timeout.
	DefaultTurnTimeout = 2 * time.Second
	// DefaultSafetyReserve is kept unspent to absorb clock/network drift and prevent
	// ever tripping the server's cumulative time limit.
	DefaultSafetyReserve = 15 * time.Second
	// DefaultCriticalReserve is the ultra-low remaining budget threshold inside the
	// safety reserve where the client skips extra HTTP round-trips (GET /game) and
	// posts empty orders directly so the safety reserve is protected.
	DefaultCriticalReserve = 5 * time.Second
	// DefaultPerTurnMargin is added to every locally measured turn duration to cover
	// server-side TurnStart -> WebSocket arrival latency we cannot observe directly.
	DefaultPerTurnMargin = 12 * time.Millisecond
	// DefaultMaxTurnCompute caps compute time on any single turn well below TurnTimeout.
	DefaultMaxTurnCompute = 750 * time.Millisecond
	// DefaultTurnHardCap is the total wall-clock cap per turn (fetch + compute + post)
	// so we never hit the 2s TurnTimeout penalty.
	DefaultTurnHardCap = 1500 * time.Millisecond
	// DefaultMinComputeForNormal is the minimum compute allowance before switching
	// into instant fast-path mode.
	DefaultMinComputeForNormal = 5 * time.Millisecond
	// DefaultFallbackMaxTurns is used if Rules.MaxTurns is 0 (unlimited).
	DefaultFallbackMaxTurns uint = 1000
)

// Config controls how the cumulative budget tracker allocates per-turn compute time.
type Config struct {
	TotalBudget      time.Duration
	TurnTimeout      time.Duration
	SafetyReserve    time.Duration
	CriticalReserve  time.Duration
	PerTurnMargin    time.Duration
	MaxTurnCompute   time.Duration
	TurnHardCap      time.Duration
	MinCompute       time.Duration
	FallbackMaxTurns uint
	Now              func() time.Time
}

// DefaultConfig returns safe defaults tuned for the 5-minute ladder budget.
func DefaultConfig() Config {
	return Config{
		TotalBudget:      DefaultTotalBudget,
		TurnTimeout:      DefaultTurnTimeout,
		SafetyReserve:    DefaultSafetyReserve,
		CriticalReserve:  DefaultCriticalReserve,
		PerTurnMargin:    DefaultPerTurnMargin,
		MaxTurnCompute:   DefaultMaxTurnCompute,
		TurnHardCap:      DefaultTurnHardCap,
		MinCompute:       DefaultMinComputeForNormal,
		FallbackMaxTurns: DefaultFallbackMaxTurns,
		Now:              time.Now,
	}
}

// TurnAllocation describes the time budget granted to a single turn's decision phase.
type TurnAllocation struct {
	ComputeBudget time.Duration
	Deadline      time.Time
	FastPath      bool
	Critical      bool
	Remaining     time.Duration
}

// Tracker conservatively estimates cumulative server-charged time across a match
// and derives safe per-turn compute deadlines.
type Tracker struct {
	mu            sync.Mutex
	cfg           Config
	estimatedUsed time.Duration
	ewmaIO        time.Duration
	hasIO         bool
	turnsRecorded int
}

// NewTracker constructs a Tracker with zero-valued fields filled from DefaultConfig.
func NewTracker(cfg Config) *Tracker {
	def := DefaultConfig()
	if cfg.TotalBudget <= 0 {
		cfg.TotalBudget = def.TotalBudget
	}
	if cfg.TurnTimeout <= 0 {
		cfg.TurnTimeout = def.TurnTimeout
	}
	if cfg.SafetyReserve < 0 {
		cfg.SafetyReserve = 0
	} else if cfg.SafetyReserve == 0 {
		cfg.SafetyReserve = def.SafetyReserve
	}
	if cfg.SafetyReserve >= cfg.TotalBudget {
		cfg.SafetyReserve = cfg.TotalBudget / 5
	}
	if cfg.CriticalReserve < 0 {
		cfg.CriticalReserve = 0
	} else if cfg.CriticalReserve == 0 {
		cfg.CriticalReserve = def.CriticalReserve
	}
	if cfg.SafetyReserve > 0 && cfg.CriticalReserve >= cfg.SafetyReserve {
		cfg.CriticalReserve = cfg.SafetyReserve / 2
	} else if cfg.SafetyReserve == 0 && cfg.CriticalReserve >= cfg.TotalBudget {
		cfg.CriticalReserve = cfg.TotalBudget / 10
	}
	if cfg.PerTurnMargin <= 0 {
		cfg.PerTurnMargin = def.PerTurnMargin
	}
	if cfg.MaxTurnCompute <= 0 {
		cfg.MaxTurnCompute = def.MaxTurnCompute
	}
	if cfg.TurnHardCap <= 0 {
		cfg.TurnHardCap = def.TurnHardCap
	}
	if cfg.MinCompute <= 0 {
		cfg.MinCompute = def.MinCompute
	}
	if cfg.FallbackMaxTurns == 0 {
		cfg.FallbackMaxTurns = def.FallbackMaxTurns
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Tracker{
		cfg:    cfg,
		ewmaIO: 25 * time.Millisecond,
	}
}

// AllocateTurn computes how much time the strategy may spend deciding on currentTurn.
// turnStart is the local timestamp when the WebSocket turn notification arrived.
func (t *Tracker) AllocateTurn(turnStart time.Time, currentTurn, maxTurns uint) TurnAllocation {
	t.mu.Lock()
	defer t.mu.Unlock()

	now := t.cfg.Now()
	if maxTurns == 0 {
		maxTurns = t.cfg.FallbackMaxTurns
	}

	remainingTurns := uint(1)
	if maxTurns > currentTurn {
		remainingTurns = maxTurns - currentTurn
	}

	usableTotal := t.cfg.TotalBudget - t.cfg.SafetyReserve
	usableRemaining := usableTotal - t.estimatedUsed
	remaining := max(time.Duration(0), t.cfg.TotalBudget-t.estimatedUsed)
	critical := remaining <= t.cfg.CriticalReserve

	// Leave room for the upcoming POST /orders round-trip and per-turn server margin.
	postEstimate := t.ewmaIO/2 + 10*time.Millisecond
	alreadyElapsed := max(time.Duration(0), now.Sub(turnStart))

	// Cap by per-turn hard ceiling so we never hit the 2s TurnTimeout.
	turnCap := t.cfg.TurnHardCap - alreadyElapsed - postEstimate

	if critical || usableRemaining <= 0 || turnCap < t.cfg.MinCompute {
		return TurnAllocation{
			ComputeBudget: 0,
			Deadline:      now,
			FastPath:      true,
			Critical:      critical,
			Remaining:     remaining,
		}
	}

	// Fair-share cumulative budget across remaining turns, subtracting expected
	// I/O and server-side overhead for this turn.
	fairShareTotal := usableRemaining / time.Duration(remainingTurns)
	fairShareCompute := fairShareTotal - alreadyElapsed - postEstimate - t.cfg.PerTurnMargin

	compute := min(fairShareCompute, min(t.cfg.MaxTurnCompute, turnCap))
	if compute < t.cfg.MinCompute {
		return TurnAllocation{
			ComputeBudget: 0,
			Deadline:      now,
			FastPath:      true,
			Critical:      false,
			Remaining:     remaining,
		}
	}

	return TurnAllocation{
		ComputeBudget: compute,
		Deadline:      now.Add(compute),
		FastPath:      false,
		Critical:      false,
		Remaining:     remaining,
	}
}

// RecordTurn records a completed turn's observed wall-clock duration (from WS receive
// until POST /orders finishes) and network I/O duration (GET /game + POST /orders).
func (t *Tracker) RecordTurn(totalElapsed, ioElapsed time.Duration) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if totalElapsed < 0 {
		totalElapsed = 0
	}
	if ioElapsed < 0 {
		ioElapsed = 0
	}

	// Server charges time.Since(TurnStart) on first valid POST; add PerTurnMargin
	// to conservatively account for WS delivery delay before our local turnStart.
	charged := totalElapsed + t.cfg.PerTurnMargin
	if charged > t.cfg.TurnTimeout {
		charged = t.cfg.TurnTimeout
	}
	t.estimatedUsed += charged
	t.turnsRecorded++

	if !t.hasIO {
		t.ewmaIO = max(ioElapsed, 10*time.Millisecond)
		t.hasIO = true
	} else {
		// Smooth EWMA (alpha = 0.25) so transient spikes don't destabilize budgets.
		t.ewmaIO = (t.ewmaIO*3 + ioElapsed) / 4
		if t.ewmaIO < 10*time.Millisecond {
			t.ewmaIO = 10 * time.Millisecond
		}
	}
}

// RecordMissedTurn charges the full TurnTimeout penalty, matching the server's
// chargeTime() behavior when orders fail to arrive in time.
func (t *Tracker) RecordMissedTurn() {
	t.mu.Lock()
	defer t.mu.Unlock()

	t.estimatedUsed += t.cfg.TurnTimeout
	t.turnsRecorded++
}

// Snapshot returns the current estimated used time, remaining budget, and turns recorded.
type Snapshot struct {
	EstimatedUsed time.Duration
	Remaining     time.Duration
	TurnsRecorded int
	AvgIO         time.Duration
}

// Snapshot returns a thread-safe view of budget consumption for logging/metrics.
func (t *Tracker) Snapshot() Snapshot {
	t.mu.Lock()
	defer t.mu.Unlock()

	rem := t.cfg.TotalBudget - t.estimatedUsed
	if rem < 0 {
		rem = 0
	}
	return Snapshot{
		EstimatedUsed: t.estimatedUsed,
		Remaining:     rem,
		TurnsRecorded: t.turnsRecorded,
		AvgIO:         t.ewmaIO,
	}
}
