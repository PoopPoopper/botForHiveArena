package bot

import (
	"context"
	"math/rand/v2"
	"testing"
	"time"

	"NPC/internal/arena"
)

func TestSimStateRulesFidelity(t *testing.T) {
	rules := defaultTestRules()
	state := &arena.GameState{
		NumPlayers:      2,
		Turn:            39,
		Rules:           rules,
		PlayerResources: []uint{20, 10},
		Hexes: map[arena.Coords]*arena.Hex{
			{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
			{Row: 4, Col: 12}: {Terrain: arena.TerrainField, Resources: 4, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0, HasFlower: true}},
			{Row: 4, Col: 14}: {Terrain: arena.TerrainEmpty},
			{Row: 4, Col: 16}: {Terrain: arena.TerrainField, Resources: 5},
			{Row: 4, Col: 8}:  {Terrain: arena.TerrainEmpty},
			{Row: 3, Col: 11}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 1, HasFlower: true}},
			{Row: 5, Col: 11}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0, HasFlower: false}},
			{Row: 4, Col: 20}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 1}},
		},
	}

	s := buildSimLayoutAndState(state, nil, 0, []arena.Coords{{Row: 4, Col: 10}})
	s.rebuildUnits()

	// Player 0 deposits at (4,12), spawns onto (4,8), moves spawned bee E or steals from (3,11).
	p0Orders := arenaOrdersToSim(s, 0, []*arena.Order{
		{Type: arena.OrderForage, Player: 0, Coords: arena.Coords{Row: 4, Col: 12}},
		{Type: arena.OrderSpawn, Player: 0, Coords: arena.Coords{Row: 4, Col: 10}, Direction: arena.DirW},
		{Type: arena.OrderAttack, Player: 0, Coords: arena.Coords{Row: 5, Col: 11}, Direction: arena.DirNW},
	})
	var ord [6][]simOrder
	ord[0] = p0Orders
	rng := rand.New(rand.NewPCG(42, 99))
	s.step(ord, rng)

	if s.turn != 40 {
		t.Fatalf("expected turn 40, got %d", s.turn)
	}
	// Regrowth should increment (4,12) from 4 -> 5 and (4,16) from 5 -> 6 at Turn 40.
	if got := s.cells[s.layout.index(arena.Coords{Row: 4, Col: 12})].resources; got != 5 {
		t.Fatalf("expected regrowth at (4,12) to 5, got %d", got)
	}
	if got := s.cells[s.layout.index(arena.Coords{Row: 4, Col: 16})].resources; got != 6 {
		t.Fatalf("expected regrowth at (4,16) to 6, got %d", got)
	}
	// Player 0 had 20 + 1 (deposit) - 6 (spawn) = 15.
	if s.resources[0] != 15 {
		t.Fatalf("expected player 0 resources 15, got %d", s.resources[0])
	}
	// Spawned bee must exist at (4,8).
	spawnCell := s.cells[s.layout.index(arena.Coords{Row: 4, Col: 8})]
	if spawnCell.entType != simEntBee || spawnCell.player != 0 {
		t.Fatalf("expected spawned bee at (4,8), got %+v", spawnCell)
	}
}

func TestBotLookaheadRespectsHardDeadline(t *testing.T) {
	state := buildRealisticMidGameState()
	b := New()

	ctx, cancel := context.WithTimeout(context.Background(), 65*time.Millisecond)
	defer cancel()

	start := time.Now()
	orders := b.Decide(ctx, state, 0)
	elapsed := time.Since(start)

	if len(orders) == 0 {
		t.Fatalf("expected non-empty legal fallback/lookahead orders")
	}
	if elapsed > 110*time.Millisecond {
		t.Fatalf("Decide exceeded bounded deadline tolerance: took %s", elapsed)
	}
	for _, o := range orders {
		if !o.IsValid() {
			t.Fatalf("invalid order returned under tight deadline: %+v", o)
		}
	}
}

func TestBotEndgameExactLookaheadSavesCarrierAndDenies(t *testing.T) {
	rules := defaultTestRules()
	rules.MaxTurns = 1000
	state := &arena.GameState{
		NumPlayers:      2,
		Turn:            996, // 4 turns remaining!
		Rules:           rules,
		PlayerResources: []uint{10, 10},
		Hexes: map[arena.Coords]*arena.Hex{
			{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
			{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty},
			{Row: 4, Col: 14}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0, HasFlower: true}},
			{Row: 3, Col: 11}: {Terrain: arena.TerrainField, Resources: 4},
			{Row: 5, Col: 11}: {Terrain: arena.TerrainEmpty},
			{Row: 4, Col: 8}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0, HasFlower: true}},
			{Row: 4, Col: 20}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 1}},
			{Row: 4, Col: 18}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 1, HasFlower: true}},
		},
	}

	b := New()
	orders := b.Decide(context.Background(), state, 0)
	if len(orders) == 0 {
		t.Fatalf("expected non-empty endgame orders")
	}
	deposited := false
	movedWest := false
	for _, o := range orders {
		if o.Type == arena.OrderForage && o.Coords == (arena.Coords{Row: 4, Col: 8}) {
			deposited = true
		}
		if o.Type == arena.OrderMove && o.Coords == (arena.Coords{Row: 4, Col: 14}) && o.Direction == arena.DirW {
			movedWest = true
		}
	}
	if !deposited || !movedWest {
		t.Fatalf("expected carrier at (4,8) to deposit and (4,14) to sprint W toward hive, got %+v", orders)
	}
}

func TestBotSeedOverrideDeterminism(t *testing.T) {
	t.Setenv("NPC_RNG_SEED", "42")
	state := buildRealisticMidGameState()
	b1 := New()
	b2 := New()

	o1 := b1.Decide(context.Background(), state, 0)
	o2 := b2.Decide(context.Background(), state, 0)
	if !ordersEqual(o1, o2) {
		t.Fatalf("expected identical orders under NPC_RNG_SEED=42:\n%v\nvs\n%v", o1, o2)
	}

	b3 := NewWithSeed(77)
	b4 := NewWithSeed(77)
	o3 := b3.Decide(context.Background(), state, 0)
	o4 := b4.Decide(context.Background(), state, 0)
	if !ordersEqual(o3, o4) {
		t.Fatalf("expected identical orders under NewWithSeed(77)")
	}
}

func TestBotCryptoRandMixingNoBlunder(t *testing.T) {
	t.Setenv("NPC_RNG_SEED", "")
	b1 := New()
	b2 := New()
	if b1.rng == nil || b2.rng == nil {
		t.Fatalf("expected non-nil crypto/rand PRNGs on New()")
	}
	if b1.rng.Uint64() == b2.rng.Uint64() && b1.rng.Uint64() == b2.rng.Uint64() {
		t.Fatalf("expected distinct crypto/rand RNG streams across bots")
	}

	// Best=50.0 (tol=min(1.5, 2.5)=1.5); idx=1 (+49.6) is within tol; idx=2 (+49.2) is within tol;
	// idx=3 (+40.0) is a -10.0 blunder and must NEVER be selected.
	ranked := []scoredCandidate{
		{idx: 0, score: 50.0, heroAbsEval: 50.0},
		{idx: 1, score: 49.6, heroAbsEval: 49.6},
		{idx: 2, score: 49.2, heroAbsEval: 49.2},
		{idx: 3, score: 40.0, heroAbsEval: 40.0},
	}
	counts := make(map[int]int, 4)
	for i := 0; i < 500; i++ {
		pick := b1.selectCandidateIndex(ranked, 2.5)
		if pick == 3 {
			t.Fatalf("blunder candidate idx=3 was selected on iteration %d", i)
		}
		counts[pick]++
	}
	if len(counts) < 2 {
		t.Fatalf("expected softmax plan mixing across >= 2 top contenders, got counts=%v", counts)
	}
}
