package bot

import (
	"context"
	"testing"

	"NPC/internal/arena"
)

func defaultTestRules() arena.Rules {
	return arena.Rules{
		FieldFlowers:     8,
		RegrowInterval:   40,
		BeeCost:          6,
		HiveCost:         16,
		WallCost:         1,
		WallAttackChance: 1.0 / 6.0,
		StunChance:       0.5,
		FieldOfView:      4,
		MaxTurns:         1000,
	}
}

func TestBotBFSPathfindsAroundRockBarrier(t *testing.T) {
	// Bee at (4,10) wants to reach FIELD at (4,14), but direct east hex (4,12) and
	// SE/NE hexes block the straight path except a northern detour via (3,9)->(2,10)->(2,12)->(3,13)->(4,14).
	// A greedy hex-distance bot would get stuck at (4,10) because (3,9) increases hex distance to (4,14).
	state := &arena.GameState{
		NumPlayers:      1,
		Turn:            0,
		Rules:           defaultTestRules(),
		PlayerResources: []uint{0},
		Hexes: map[arena.Coords]*arena.Hex{
			{Row: 4, Col: 8}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
			{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			// Rock barrier blocking E, NE, SE, SW from (4,10)
			{Row: 4, Col: 12}: {Terrain: arena.TerrainRock},
			{Row: 3, Col: 11}: {Terrain: arena.TerrainRock},
			{Row: 5, Col: 11}: {Terrain: arena.TerrainRock},
			{Row: 5, Col: 9}:  {Terrain: arena.TerrainRock},
			// Northern detour corridor around rocks to FIELD at (4,14)
			{Row: 3, Col: 9}:  {Terrain: arena.TerrainEmpty},
			{Row: 2, Col: 10}: {Terrain: arena.TerrainEmpty},
			{Row: 2, Col: 12}: {Terrain: arena.TerrainEmpty},
			{Row: 3, Col: 13}: {Terrain: arena.TerrainEmpty},
			{Row: 4, Col: 14}: {Terrain: arena.TerrainField, Resources: 8},
		},
	}

	b := New()
	orders := b.Decide(context.Background(), state, 0)
	if len(orders) != 1 {
		t.Fatalf("expected 1 order, got %d: %+v", len(orders), orders)
	}
	if orders[0].Type != arena.OrderMove || orders[0].Direction != arena.DirNW {
		t.Fatalf("expected BFS detour MOVE NW to (3,9), got %+v", orders[0])
	}
}

func TestBotSustainableRegrowthHarvestingAndEndgameDrain(t *testing.T) {
	// Bee standing on a FIELD with 1 flower remaining.
	makeState := func(turn uint, enemyNear bool) *arena.GameState {
		hexes := map[arena.Coords]*arena.Hex{
			{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
			{Row: 4, Col: 12}: {Terrain: arena.TerrainField, Resources: 1, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			{Row: 4, Col: 14}: {Terrain: arena.TerrainEmpty},
		}
		if enemyNear {
			hexes[arena.Coords{Row: 4, Col: 14}].Entity = &arena.Entity{Type: arena.EntityBee, Player: 1}
		}
		return &arena.GameState{
			NumPlayers:      2,
			Turn:            turn,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{0, 0},
			Hexes:           hexes,
		}
	}

	// Early game (turn 30, many regrowth ticks left) with no enemy nearby: preserve the last seed flower!
	b1 := New()
	orders := b1.Decide(context.Background(), makeState(30, false), 0)
	for _, o := range orders {
		if o.Type == arena.OrderForage {
			t.Fatalf("expected bot to preserve last flower at turn 30 for regrowth, but got FORAGE: %+v", o)
		}
	}

	// Early game (turn 30, many regrowth ticks left) with an enemy bee adjacent (distance 1):
	// our bee is already occupying and guarding our home seed (depDist=0), so it must NOT
	// panic-kill the seed and forfeit 24 future regrowth flowers.
	b2 := New()
	orders = b2.Decide(context.Background(), makeState(30, true), 0)
	for _, o := range orders {
		if o.Type == arena.OrderForage {
			t.Fatalf("expected bot to preserve and guard home 1-flower seed at turn 30 instead of panic-killing it, got %+v", orders)
		}
	}

	// Endgame (turn 980 of 1000, no useful regrowth ticks remain): drain the final flower!
	b3 := New()
	orders = b3.Decide(context.Background(), makeState(980, false), 0)
	if len(orders) != 1 || orders[0].Type != arena.OrderForage {
		t.Fatalf("expected bot to drain final flower in endgame (turn 980), got %+v", orders)
	}
}

func TestBotAttacksFlowerCarryingEnemyAndEvadesWhenCarrying(t *testing.T) {
	t.Run("EmptyBeeStealsFromAdjacentEnemyCarryingFlower", func(t *testing.T) {
		state := &arena.GameState{
			NumPlayers:      2,
			Turn:            10,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{0, 0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 4, Col: 14}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 1, HasFlower: true}},
				{Row: 5, Col: 11}: {Terrain: arena.TerrainEmpty},
			},
		}

		b := New()
		orders := b.Decide(context.Background(), state, 0)
		if len(orders) != 1 || orders[0].Type != arena.OrderAttack || orders[0].Direction != arena.DirE {
			t.Fatalf("expected ATTACK E against flower-carrying enemy bee, got %+v", orders)
		}
	})

	t.Run("CarryingBeeChoosesSafeRouteToHiveOverEnemyAdjacentHex", func(t *testing.T) {
		// Carrying bee at (4,14) wants to reach deposit hex next to hive at (4,10).
		// Both NW=(3,13) and SW=(5,13) are distance 1 from deposit hexes (3,11)/(5,11),
		// but enemy empty bee at (3,15) threatens (3,13). Lookahead should prefer safe SW=(5,13).
		state := &arena.GameState{
			NumPlayers:      2,
			Turn:            15,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{0, 0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 12}: {Terrain: arena.TerrainRock},
				{Row: 3, Col: 11}: {Terrain: arena.TerrainEmpty},
				{Row: 5, Col: 11}: {Terrain: arena.TerrainEmpty},
				{Row: 3, Col: 13}: {Terrain: arena.TerrainEmpty},
				{Row: 5, Col: 13}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 14}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0, HasFlower: true}},
				{Row: 3, Col: 15}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 1}},
			},
		}

		b := New()
		orders := b.Decide(context.Background(), state, 0)
		if len(orders) != 1 || orders[0].Type != arena.OrderMove || orders[0].Direction != arena.DirSW {
			t.Fatalf("expected carrying bee to pick safe SW detour away from enemy, got %+v", orders)
		}
	})
}

func TestBotChainMoveOrderingAvoidsTrafficJam(t *testing.T) {
	// Single-file corridor: Hive at (4,8), Bee A at (4,10), Bee B at (4,12), empty (4,14), FIELD at (4,16).
	// Pass 1 moves Bee B (4,12)->(4,14); Pass 2 follows with Bee A (4,10)->(4,12).
	// Order list MUST emit Bee B's move BEFORE Bee A's move so both succeed on the same turn.
	state := &arena.GameState{
		NumPlayers:      1,
		Turn:            5,
		Rules:           defaultTestRules(),
		PlayerResources: []uint{0},
		Hexes: map[arena.Coords]*arena.Hex{
			{Row: 4, Col: 8}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
			{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			{Row: 4, Col: 14}: {Terrain: arena.TerrainEmpty},
			{Row: 4, Col: 16}: {Terrain: arena.TerrainField, Resources: 8},
		},
	}

	b := New()
	orders := b.Decide(context.Background(), state, 0)
	if len(orders) != 2 {
		t.Fatalf("expected 2 chained MOVE orders, got %d: %+v", len(orders), orders)
	}
	if orders[0].Coords != (arena.Coords{Row: 4, Col: 12}) || orders[0].Direction != arena.DirE {
		t.Fatalf("first order must vacate (4,12) East, got %+v", orders[0])
	}
	if orders[1].Coords != (arena.Coords{Row: 4, Col: 10}) || orders[1].Direction != arena.DirE {
		t.Fatalf("second order must follow into (4,12) East, got %+v", orders[1])
	}
}

func TestBotSpawnROIEndgameCutoffAndSameTurnActivation(t *testing.T) {
	t.Run("RefusesUnprofitableEndgameSpawn", func(t *testing.T) {
		state := &arena.GameState{
			NumPlayers:      2,
			Turn:            990, // Only 10 turns left: new bee cannot repay BeeCost=6!
			Rules:           defaultTestRules(),
			PlayerResources: []uint{12, 0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 14}: {Terrain: arena.TerrainField, Resources: 8},
				{Row: 4, Col: 8}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			},
		}

		b := New()
		orders := b.Decide(context.Background(), state, 0)
		for _, o := range orders {
			if o.Type == arena.OrderSpawn {
				t.Fatalf("should not spawn bee at turn 990/1000, got %+v", o)
			}
		}
	})

	t.Run("SpawnsEarlyWhenProfitableAndActivatesOnField", func(t *testing.T) {
		state := &arena.GameState{
			NumPlayers:      2,
			Turn:            10,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{6, 0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 12}: {Terrain: arena.TerrainField, Resources: 8},
				{Row: 4, Col: 14}: {Terrain: arena.TerrainField, Resources: 8},
				{Row: 3, Col: 13}: {Terrain: arena.TerrainField, Resources: 8},
				{Row: 5, Col: 13}: {Terrain: arena.TerrainField, Resources: 8},
				{Row: 4, Col: 8}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 4, Col: 6}:  {Terrain: arena.TerrainField, Resources: 8},
				{Row: 3, Col: 7}:  {Terrain: arena.TerrainField, Resources: 8},
				{Row: 5, Col: 7}:  {Terrain: arena.TerrainField, Resources: 8},
				{Row: 4, Col: 4}:  {Terrain: arena.TerrainField, Resources: 8},
			},
		}

		b := New()
		orders := b.Decide(context.Background(), state, 0)
		spawnIdx := -1
		forageAtSpawnIdx := -1
		for i, o := range orders {
			if o.Type == arena.OrderSpawn && o.Direction == arena.DirE {
				spawnIdx = i
			}
			if o.Type == arena.OrderForage && o.Coords == (arena.Coords{Row: 4, Col: 12}) {
				forageAtSpawnIdx = i
			}
		}
		if spawnIdx < 0 {
			t.Fatalf("expected early-game SPAWN E onto adjacent field, got %+v", orders)
		}
		if forageAtSpawnIdx <= spawnIdx {
			t.Fatalf("expected same-turn FORAGE for newly spawned bee after SPAWN, got %+v", orders)
		}
	})

	t.Run("RefusesSpawnOnLowRemainingFlowersDespiteManyTurnsLeft", func(t *testing.T) {
		// Turn 120 of 1000 (remTurns=880): previously phantom regrowth up to MaxTurns inflated
		// 18 remaining flowers into >100 and triggered unprofitable spawns.
		for _, numPlayers := range []int{2, 4} {
			res := make([]uint, numPlayers)
			res[0] = 18
			state := &arena.GameState{
				NumPlayers:      numPlayers,
				Turn:            120,
				Rules:           defaultTestRules(),
				PlayerResources: res,
				Hexes: map[arena.Coords]*arena.Hex{
					{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
					{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty},
					{Row: 4, Col: 8}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
					{Row: 3, Col: 9}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
					{Row: 5, Col: 9}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
					{Row: 4, Col: 14}: {Terrain: arena.TerrainField, Resources: 6},
					{Row: 3, Col: 13}: {Terrain: arena.TerrainField, Resources: 6},
					{Row: 5, Col: 13}: {Terrain: arena.TerrainField, Resources: 6},
				},
			}
			orders := New().Decide(context.Background(), state, 0)
			for _, o := range orders {
				if o.Type == arena.OrderSpawn {
					t.Fatalf("players=%d: must not spawn with only 18 remaining flowers at turn 120, got %+v", numPlayers, o)
				}
			}
		}
	})

	t.Run("MultiplayerShareScalingGatingBySupplyAndPlayerCount", func(t *testing.T) {
		// Build a 14-field map (112 flowers) with 5 existing bees at turn 60 (explored, no frontiers).
		// With 2 players and 5 bees, 112 flowers cannot repay BeeCost=6 on marginal share gain once
		// split against opponent harvesting, whereas an early 2P map with 3 bees and 144 flowers can.
		makeMap := func(numPlayers, beeCount, fieldCount int, turn uint) *arena.GameState {
			hexes := map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty}, // open spawn hex
			}
			beePositions := []arena.Coords{
				{Row: 4, Col: 8}, {Row: 3, Col: 9}, {Row: 5, Col: 9},
				{Row: 3, Col: 11}, {Row: 5, Col: 11}, {Row: 4, Col: 6},
				{Row: 3, Col: 7}, {Row: 5, Col: 7}, {Row: 2, Col: 8},
			}
			for i := 0; i < beeCount && i < len(beePositions); i++ {
				hexes[beePositions[i]] = &arena.Hex{
					Terrain: arena.TerrainEmpty,
					Entity:  &arena.Entity{Type: arena.EntityBee, Player: 0},
				}
			}
			fieldPositions := []arena.Coords{
				{Row: 4, Col: 14}, {Row: 3, Col: 13}, {Row: 5, Col: 13},
				{Row: 2, Col: 12}, {Row: 6, Col: 12}, {Row: 2, Col: 10},
				{Row: 6, Col: 10}, {Row: 1, Col: 11}, {Row: 7, Col: 11},
				{Row: 1, Col: 9}, {Row: 7, Col: 9}, {Row: 2, Col: 6},
				{Row: 6, Col: 6}, {Row: 4, Col: 4}, {Row: 3, Col: 5},
				{Row: 5, Col: 5}, {Row: 2, Col: 14}, {Row: 6, Col: 14},
			}
			for i := 0; i < fieldCount && i < len(fieldPositions); i++ {
				hexes[fieldPositions[i]] = &arena.Hex{Terrain: arena.TerrainField, Resources: 8}
			}
			res := make([]uint, numPlayers)
			res[0] = 12
			return &arena.GameState{
				NumPlayers:      numPlayers,
				Turn:            turn,
				Rules:           defaultTestRules(),
				PlayerResources: res,
				Hexes:           hexes,
			}
		}

		hasSpawn := func(orders []*arena.Order) bool {
			for _, o := range orders {
				if o.Type == arena.OrderSpawn {
					return true
				}
			}
			return false
		}

		// Rich early 2P map (3 bees, 18 fields = 144 flowers): marginal share gain exceeds BeeCost=6 -> spawn.
		if !hasSpawn(New().Decide(context.Background(), makeMap(2, 3, 18, 25), 0)) {
			t.Fatalf("expected SPAWN on rich early 2P map (3 bees, 144 flowers)")
		}

		// Same 144 flowers split across 4 players when bot already has 6 bees -> supply-scaled cap / marginal ROI rejects spawn.
		if hasSpawn(New().Decide(context.Background(), makeMap(4, 6, 18, 80), 0)) {
			t.Fatalf("expected no SPAWN in 4P with 6 bees and only 144 flowers split 4 ways")
		}
	})

	t.Run("NoLateMatchOverSpawningWithExistingSwarmAndDepletingMap", func(t *testing.T) {
		// Reproduces baseline loss pattern (e.g. seeds 31, 93, 32): turn 125, bot already has 9 bees,
		// only 64 flowers remain across 8 explored fields (no frontiers). Must not burn flowers on bee #10.
		for _, numPlayers := range []int{2, 4} {
			hexes := map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty},
			}
			bees := []arena.Coords{
				{Row: 4, Col: 8}, {Row: 3, Col: 9}, {Row: 5, Col: 9},
				{Row: 3, Col: 11}, {Row: 5, Col: 11}, {Row: 4, Col: 6},
				{Row: 3, Col: 7}, {Row: 5, Col: 7}, {Row: 2, Col: 8},
			}
			for _, bp := range bees {
				hexes[bp] = &arena.Hex{Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}}
			}
			fields := []arena.Coords{
				{Row: 4, Col: 14}, {Row: 3, Col: 13}, {Row: 5, Col: 13}, {Row: 2, Col: 12},
				{Row: 6, Col: 12}, {Row: 2, Col: 10}, {Row: 6, Col: 10}, {Row: 4, Col: 4},
			}
			for _, fp := range fields {
				hexes[fp] = &arena.Hex{Terrain: arena.TerrainField, Resources: 8}
			}
			res := make([]uint, numPlayers)
			res[0] = 24
			state := &arena.GameState{
				NumPlayers:      numPlayers,
				Turn:            125,
				Rules:           defaultTestRules(),
				PlayerResources: res,
				Hexes:           hexes,
			}
			orders := New().Decide(context.Background(), state, 0)
			for _, o := range orders {
				if o.Type == arena.OrderSpawn {
					t.Fatalf("players=%d: must not over-spawn bee #10 at turn 125 with 64 flowers left, got %+v", numPlayers, o)
				}
			}
		}
	})
}

func TestBotPersistentFogOfWarMemoryAndRegrowthSimulation(t *testing.T) {
	b := New()
	rules := defaultTestRules()
	rules.FieldOfView = 2

	// Turn 38: Bee sees FIELD at (4,14) with 1 flower, then moves away out of FOV.
	turn38 := &arena.GameState{
		NumPlayers:      1,
		Turn:            38,
		Rules:           rules,
		PlayerResources: []uint{0},
		Hexes: map[arena.Coords]*arena.Hex{
			{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty},
			{Row: 4, Col: 14}: {Terrain: arena.TerrainField, Resources: 1},
		},
	}
	b.Decide(context.Background(), turn38, 0)

	// Turn 41: Bee is far west at (4,4); (4,14) is outside FOV, but RegrowInterval=40 ticked at turn 40!
	turn41 := &arena.GameState{
		NumPlayers:      1,
		Turn:            41,
		Rules:           rules,
		PlayerResources: []uint{0},
		Hexes: map[arena.Coords]*arena.Hex{
			{Row: 4, Col: 2}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
			{Row: 4, Col: 4}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			{Row: 4, Col: 6}: {Terrain: arena.TerrainEmpty},
			{Row: 4, Col: 8}: {Terrain: arena.TerrainEmpty},
		},
	}
	b.Decide(context.Background(), turn41, 0)

	kh, ok := b.mem.known[arena.Coords{Row: 4, Col: 14}]
	if !ok {
		t.Fatalf("expected remembered out-of-FOV field at (4,14)")
	}
	if kh.resources != 2 {
		t.Fatalf("remembered field resources after turn-40 regrowth = %d, want 2", kh.resources)
	}
}

func TestBotRespectsCanceledContextAndDecideFast(t *testing.T) {
	state := &arena.GameState{
		NumPlayers:      1,
		Turn:            990,
		Rules:           defaultTestRules(),
		PlayerResources: []uint{0},
		Hexes: map[arena.Coords]*arena.Hex{
			{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
			{Row: 4, Col: 12}: {Terrain: arena.TerrainField, Resources: 3, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	b := New()
	if got := b.Decide(ctx, state, 0); len(got) != 0 {
		t.Fatalf("expected 0 orders on already-canceled ctx, got %d", len(got))
	}

	fastOrders := b.DecideFast(state, 0)
	if len(fastOrders) != 1 || fastOrders[0].Type != arena.OrderForage {
		t.Fatalf("DecideFast = %+v, want single FORAGE order", fastOrders)
	}
}

func TestBotDeterminism(t *testing.T) {
	state := &arena.GameState{
		NumPlayers:      2,
		Turn:            20,
		Rules:           defaultTestRules(),
		PlayerResources: []uint{8, 0},
		Hexes: map[arena.Coords]*arena.Hex{
			{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
			{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			{Row: 3, Col: 11}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			{Row: 5, Col: 11}: {Terrain: arena.TerrainEmpty},
			{Row: 4, Col: 14}: {Terrain: arena.TerrainField, Resources: 6},
			{Row: 3, Col: 13}: {Terrain: arena.TerrainField, Resources: 5},
			{Row: 5, Col: 13}: {Terrain: arena.TerrainEmpty},
		},
	}

	first := New().Decide(context.Background(), state, 0)
	for run := range 10 {
		got := New().Decide(context.Background(), state, 0)
		if len(got) != len(first) {
			t.Fatalf("run %d order count = %d, want %d", run, len(got), len(first))
		}
		for i := range first {
			if *got[i] != *first[i] {
				t.Fatalf("run %d order[%d] = %+v, want %+v", run, i, *got[i], *first[i])
			}
		}
	}
}

func makeRemoteClusterState(numPlayers int, turn uint, candidateTerrain arena.Terrain, candidateResources uint, narrowCorridor bool, fieldCount int) *arena.GameState {
	hexes := map[arena.Coords]*arena.Hex{
		// Existing hive at (4, 0) with 4 bees around it.
		{Row: 4, Col: 0}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
		{Row: 3, Col: 1}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
		{Row: 5, Col: 1}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
		{Row: 4, Col: 2}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
		{Row: 4, Col: 4}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
		// Corridor out to remote candidate at (4, 18) -> dist to deposit hex (4,2) is 8 >= 5.
		{Row: 4, Col: 6}:  {Terrain: arena.TerrainEmpty},
		{Row: 4, Col: 8}:  {Terrain: arena.TerrainEmpty},
		{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty},
		{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty},
		{Row: 4, Col: 14}: {Terrain: arena.TerrainEmpty},
		{Row: 4, Col: 16}: {Terrain: arena.TerrainEmpty},
		// Candidate bee at (4, 18)
		{Row: 4, Col: 18}: {
			Terrain:   candidateTerrain,
			Resources: candidateResources,
			Entity:    &arena.Entity{Type: arena.EntityBee, Player: 0},
		},
		// Neighbors of (4, 18): W=(4,16), E=(4,20), NE=(3,19), NW=(3,17), SW=(5,17), SE=(5,19)
		{Row: 4, Col: 20}: {Terrain: arena.TerrainEmpty},
		{Row: 3, Col: 19}: {Terrain: arena.TerrainEmpty},
		{Row: 3, Col: 17}: {Terrain: arena.TerrainEmpty},
		{Row: 5, Col: 17}: {Terrain: arena.TerrainEmpty},
		{Row: 5, Col: 19}: {Terrain: arena.TerrainEmpty},
	}

	if narrowCorridor {
		// Leave only 2 walkable neighbors (W=(4,16) and E=(4,20)) around (4,18).
		hexes[arena.Coords{Row: 3, Col: 19}] = &arena.Hex{Terrain: arena.TerrainRock}
		hexes[arena.Coords{Row: 3, Col: 17}] = &arena.Hex{Terrain: arena.TerrainRock}
		hexes[arena.Coords{Row: 5, Col: 17}] = &arena.Hex{Terrain: arena.TerrainRock}
		hexes[arena.Coords{Row: 5, Col: 19}] = &arena.Hex{Terrain: arena.TerrainRock}
	}

	// Place rich remote fields within distance 2-3 of (4, 18), reachable via (4, 20).
	fieldCoords := []arena.Coords{
		{Row: 4, Col: 22},
		{Row: 3, Col: 21},
		{Row: 5, Col: 21},
		{Row: 2, Col: 20},
	}
	for i := 0; i < fieldCount && i < len(fieldCoords); i++ {
		hexes[fieldCoords[i]] = &arena.Hex{Terrain: arena.TerrainField, Resources: 8}
	}

	resources := make([]uint, numPlayers)
	resources[0] = 24
	return &arena.GameState{
		NumPlayers:      numPlayers,
		Turn:            turn,
		Rules:           defaultTestRules(),
		PlayerResources: resources,
		Hexes:           hexes,
	}
}

func TestBotBuildHiveSafetyAndROI(t *testing.T) {
	hasBuildHive := func(orders []*arena.Order) bool {
		for _, o := range orders {
			if o.Type == arena.OrderBuildHive {
				return true
			}
		}
		return false
	}

	t.Run("NeverBuildsOnTerrainField", func(t *testing.T) {
		// Candidate bee stands on a preserved 1-flower FIELD (acted=false) next to rich remote fields.
		state := makeRemoteClusterState(2, 100, arena.TerrainField, 1, false, 4)
		orders := New().Decide(context.Background(), state, 0)
		if hasBuildHive(orders) {
			t.Fatalf("must never emit BUILD_HIVE on TerrainField, got orders=%+v", orders)
		}
	})

	t.Run("RejectsInsufficientWalkableNeighbors", func(t *testing.T) {
		// Candidate bee on TerrainEmpty, but surrounded by 4 rocks (only 2 walkable neighbors).
		state := makeRemoteClusterState(2, 100, arena.TerrainEmpty, 0, true, 4)
		orders := New().Decide(context.Background(), state, 0)
		if hasBuildHive(orders) {
			t.Fatalf("should reject BUILD_HIVE with < 3 walkable neighbors, got orders=%+v", orders)
		}
	})

	t.Run("RejectsNonPositiveNetROIOverExistingHives", func(t *testing.T) {
		// 1-player match with 900 turns remaining and 2 fields (40 total flowers including regrowth).
		// Existing bees can already harvest all 40 flowers well within 900 turns -> net extra gain <= 0.
		state := makeRemoteClusterState(1, 100, arena.TerrainEmpty, 0, false, 2)
		orders := New().Decide(context.Background(), state, 0)
		if hasBuildHive(orders) {
			t.Fatalf("should reject unprofitable BUILD_HIVE when existing hive already harvests cluster, got orders=%+v", orders)
		}
	})

	t.Run("BuildsHiveWhenOpenEmptyAndNetROIPositive", func(t *testing.T) {
		// 2-player match with 4 rich fields around open TerrainEmpty candidate at distance 8.
		// Within the depletion horizon, distance savings over reachable flowers comfortably exceed HiveCost.
		state := makeRemoteClusterState(2, 100, arena.TerrainEmpty, 0, false, 4)
		orders := New().Decide(context.Background(), state, 0)
		found := false
		for _, o := range orders {
			if o.Type == arena.OrderBuildHive && o.Coords == (arena.Coords{Row: 4, Col: 18}) {
				found = true
			}
		}
		if !found {
			t.Fatalf("expected profitable BUILD_HIVE at (4,18), got orders=%+v", orders)
		}
	})

	t.Run("RejectsLateGameHiveWhenRemainingSupplyCannotRepayHiveCost", func(t *testing.T) {
		// Reproduces late-game depletion trap: turn 350 of 1000 (remTurns=650), 4 remote fields
		// around open candidate (4,18) only have 2 flowers each (8 flowers total, 0 frontiers).
		// Previously +12 phantom regrowth ticks inflated 8 flowers to 56 and built a losing hive.
		for _, numPlayers := range []int{2, 4} {
			state := makeRemoteClusterState(numPlayers, 350, arena.TerrainEmpty, 0, false, 4)
			for _, f := range []arena.Coords{{Row: 4, Col: 22}, {Row: 3, Col: 21}, {Row: 5, Col: 21}, {Row: 2, Col: 20}} {
				state.Hexes[f].Resources = 2
			}
			orders := New().Decide(context.Background(), state, 0)
			if hasBuildHive(orders) {
				t.Fatalf("players=%d: must reject BUILD_HIVE when only 8 cluster flowers remain at turn 350, got orders=%+v", numPlayers, orders)
			}
		}
	})

	t.Run("RejectsForwardHiveWhenShortDepletionHorizonCannotRepayHiveCost", func(t *testing.T) {
		// Even with 4 full fields (32 flowers), if only 22 turns remain before MaxTurns / depletion,
		// harvesters cannot extract enough flowers after setup to repay HiveCost.
		state := makeRemoteClusterState(2, 978, arena.TerrainEmpty, 0, false, 4)
		orders := New().Decide(context.Background(), state, 0)
		if hasBuildHive(orders) {
			t.Fatalf("must reject BUILD_HIVE with only 22 turns left before depletion, got orders=%+v", orders)
		}
	})

	t.Run("AcceptsEarlyMidGameForwardHiveForRichRemoteCluster", func(t *testing.T) {
		// Early/mid-game 4P (turn 75) with a rich 4-field remote cluster (32 flowers + pre-depletion regrowth)
		// and active map supply so depletion horizon comfortably allows distance savings to exceed HiveCost.
		state := makeRemoteClusterState(4, 75, arena.TerrainEmpty, 0, false, 4)
		// Add mid-map fields so global map supply supports a realistic early/mid-game depletion horizon.
		state.Hexes[arena.Coords{Row: 3, Col: 5}] = &arena.Hex{Terrain: arena.TerrainField, Resources: 8}
		state.Hexes[arena.Coords{Row: 5, Col: 5}] = &arena.Hex{Terrain: arena.TerrainField, Resources: 8}
		state.Hexes[arena.Coords{Row: 3, Col: 7}] = &arena.Hex{Terrain: arena.TerrainField, Resources: 8}
		state.Hexes[arena.Coords{Row: 5, Col: 7}] = &arena.Hex{Terrain: arena.TerrainField, Resources: 8}
		state.Hexes[arena.Coords{Row: 3, Col: 9}] = &arena.Hex{Terrain: arena.TerrainField, Resources: 8}
		state.Hexes[arena.Coords{Row: 5, Col: 9}] = &arena.Hex{Terrain: arena.TerrainField, Resources: 8}
		state.Hexes[arena.Coords{Row: 3, Col: 11}] = &arena.Hex{Terrain: arena.TerrainField, Resources: 8}
		state.Hexes[arena.Coords{Row: 5, Col: 11}] = &arena.Hex{Terrain: arena.TerrainField, Resources: 8}
		state.Hexes[arena.Coords{Row: 3, Col: 13}] = &arena.Hex{Terrain: arena.TerrainField, Resources: 8}
		state.Hexes[arena.Coords{Row: 5, Col: 13}] = &arena.Hex{Terrain: arena.TerrainField, Resources: 8}

		orders := New().Decide(context.Background(), state, 0)
		// In v2.0.0, (4,8) has 4 directly adjacent fields ((3,7),(5,7),(3,9),(5,9)) and (4,20) has 3,
		// whereas (4,18) has 0 adjacent fields; the bot must avoid dropping a 0-adj-field hive and
		// instead move a builder toward the optimal multi-adjacent-field cluster center.
		movedTowardCluster := false
		for _, o := range orders {
			if o.Type == arena.OrderMove && o.Direction == arena.DirE {
				movedTowardCluster = true
			}
		}
		if !movedTowardCluster {
			t.Fatalf("expected builder to move toward high-adjacent-field cluster center rather than building a 0-adj-field hive, got orders=%+v", orders)
		}
		// Once a builder stands directly on the 4-adjacent-field site (4,8), it MUST emit BUILD_HIVE immediately!
		state.Hexes[arena.Coords{Row: 4, Col: 8}].Entity = &arena.Entity{Type: arena.EntityBee, Player: 0}
		orders2 := New().Decide(context.Background(), state, 0)
		builtOptimal := false
		for _, o := range orders2 {
			if o.Type == arena.OrderBuildHive && o.Coords == (arena.Coords{Row: 4, Col: 8}) {
				builtOptimal = true
			}
		}
		if !builtOptimal {
			t.Fatalf("expected immediate BUILD_HIVE once builder reaches 4-adj-field site (4,8), got orders=%+v", orders2)
		}
	})
}

func TestBotEnemyWallPathfindingAndAttack(t *testing.T) {
	t.Run("AttacksBlockingEnemyWallToReachField", func(t *testing.T) {
		state := &arena.GameState{
			NumPlayers:      2,
			Turn:            10,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{0, 0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 8}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				// Enemy wall blocking the sole corridor to the field at (4,14).
				{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityWall, Player: 1}},
				{Row: 3, Col: 11}: {Terrain: arena.TerrainRock},
				{Row: 5, Col: 11}: {Terrain: arena.TerrainRock},
				{Row: 4, Col: 14}: {Terrain: arena.TerrainField, Resources: 8},
			},
		}

		orders := New().Decide(context.Background(), state, 0)
		if len(orders) != 1 || orders[0].Type != arena.OrderAttack || orders[0].Direction != arena.DirE {
			t.Fatalf("expected ATTACK E against blocking enemy wall, got %+v", orders)
		}
	})

	t.Run("CarryingBeeAttacksEnemyWallBlockingHiveDeposit", func(t *testing.T) {
		state := &arena.GameState{
			NumPlayers:      2,
			Turn:            15,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{0, 0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				// Only deposit hex next to hive is walled off by opponent.
				{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityWall, Player: 1}},
				{Row: 3, Col: 11}: {Terrain: arena.TerrainRock},
				{Row: 5, Col: 11}: {Terrain: arena.TerrainRock},
				{Row: 4, Col: 8}:  {Terrain: arena.TerrainRock},
				{Row: 3, Col: 9}:  {Terrain: arena.TerrainRock},
				{Row: 5, Col: 9}:  {Terrain: arena.TerrainRock},
				{Row: 4, Col: 14}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0, HasFlower: true}},
			},
		}

		orders := New().Decide(context.Background(), state, 0)
		if len(orders) != 1 || orders[0].Type != arena.OrderAttack || orders[0].Direction != arena.DirW {
			t.Fatalf("expected carrying bee to ATTACK W enemy wall blocking hive deposit, got %+v", orders)
		}
	})

	t.Run("PrefersShortDetourOverBreakingEnemyWall", func(t *testing.T) {
		state := &arena.GameState{
			NumPlayers:      2,
			Turn:            10,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{0, 0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 8}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				// Enemy wall at (4,12), but short 2-step northern bypass via (3,11)->(3,13)->(4,14).
				{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityWall, Player: 1}},
				{Row: 3, Col: 11}: {Terrain: arena.TerrainEmpty},
				{Row: 3, Col: 13}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 14}: {Terrain: arena.TerrainField, Resources: 8},
			},
		}

		orders := New().Decide(context.Background(), state, 0)
		if len(orders) != 1 || orders[0].Type != arena.OrderMove || orders[0].Direction != arena.DirNE {
			t.Fatalf("expected MOVE NE via short detour instead of bashing wall, got %+v", orders)
		}
	})

	t.Run("TrappedBeeBreaksOutOfEnemyWallCage", func(t *testing.T) {
		state := &arena.GameState{
			NumPlayers:      2,
			Turn:            20,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{0, 0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 4, Col: 12}: {Terrain: arena.TerrainRock},
				{Row: 3, Col: 11}: {Terrain: arena.TerrainRock},
				{Row: 3, Col: 9}:  {Terrain: arena.TerrainRock},
				{Row: 5, Col: 11}: {Terrain: arena.TerrainRock},
				{Row: 5, Col: 9}:  {Terrain: arena.TerrainRock},
				// Single enemy wall sealing the bee inside.
				{Row: 4, Col: 8}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityWall, Player: 1}},
			},
		}

		orders := New().Decide(context.Background(), state, 0)
		if len(orders) != 1 || orders[0].Type != arena.OrderAttack || orders[0].Direction != arena.DirW {
			t.Fatalf("expected trapped bee to ATTACK W enemy wall, got %+v", orders)
		}
	})
}

func TestBotDecideFastExploresOutwardWhenNoFieldVisible(t *testing.T) {
	t.Run("MovesTowardFOVBoundaryUnknownSpaceNotEastEdge", func(t *testing.T) {
		rules := defaultTestRules()
		rules.FieldOfView = 2

		// Hive at (4,10), bee at (4,10)'s east neighbor (4,12).
		// Map ends at (4,14) to the east (dist 1 from bee < FOV), while unknown space
		// lies to the west beyond (4,6) (dist 2 from hive == FOV, dist 3 from bee >= FOV).
		state := &arena.GameState{
			NumPlayers:      1,
			Turn:            5,
			Rules:           rules,
			PlayerResources: []uint{0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 4, Col: 14}: {Terrain: arena.TerrainEmpty}, // map edge east (dist 1 from bee)
				{Row: 3, Col: 11}: {Terrain: arena.TerrainEmpty},
				{Row: 5, Col: 11}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 8}:  {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 6}:  {Terrain: arena.TerrainEmpty}, // FOV boundary (minDist == 2), borders unknown (4,4)
			},
		}

		orders := New().DecideFast(state, 0)
		if len(orders) != 1 || orders[0].Type != arena.OrderMove {
			t.Fatalf("expected 1 MOVE order in DecideFast, got %+v", orders)
		}
		if orders[0].Direction == arena.DirE {
			t.Fatalf("expected DecideFast to explore toward unknown western space rather than DirE, got %+v", orders[0])
		}
	})

	t.Run("MovesOutwardAwayFromHiveWhenNoFOVBoundary", func(t *testing.T) {
		// Small open cluster inside FOV=4 with no visible fields: bee at (4,8) west of hive (4,10)
		// should step outward W to (4,6) rather than drifting E/NE back around the hive.
		state := &arena.GameState{
			NumPlayers:      1,
			Turn:            5,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 8}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 4, Col: 6}:  {Terrain: arena.TerrainEmpty},
				{Row: 3, Col: 9}:  {Terrain: arena.TerrainEmpty},
				{Row: 5, Col: 9}:  {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty},
			},
		}

		orders := New().DecideFast(state, 0)
		if len(orders) != 1 || orders[0].Type != arena.OrderMove || orders[0].Direction != arena.DirW {
			t.Fatalf("expected DecideFast to move outward W away from hive to (4,6), got %+v", orders)
		}
	})
}

func TestBotRoundByRoundOrderPrioritization(t *testing.T) {
	// Scenario with all priority tiers active simultaneously:
	// - Threatened carrying bee at (4,12) adjacent to own hive (4,10) AND enemy bee at (4,14) -> MUST be first (index 0)
	// - Safe carrying bee at (4,8) adjacent to own hive (4,10) with NO adjacent enemy -> safe deposit (after urgent moves, before SPAWN)
	// - Threatened carrying bee at (6,12) fleeing adjacent enemy at (6,14) -> urgent MOVE (after threatened deposit, before SPAWN & uncontested moves)
	// - Uncontested empty bee at (2,6) moving toward distant field at (2,2) -> uncontested MOVE (after SPAWN)
	// - Hive at (4,10) has enough flowers (PlayerResources=6) to SPAWN onto empty (3,11) -> non-urgent SPAWN (after urgent moves)
	state := &arena.GameState{
		NumPlayers:      2,
		Turn:            20,
		Rules:           defaultTestRules(),
		PlayerResources: []uint{6, 0},
		Hexes: map[arena.Coords]*arena.Hex{
			{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
			// Threatened carrying bee adjacent to hive and enemy (4,14).
			{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0, HasFlower: true}},
			{Row: 4, Col: 14}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 1}},
			// Safe carrying bee adjacent to hive, no adjacent enemy.
			{Row: 4, Col: 8}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0, HasFlower: true}},
			// Threatened carrying bee in transit at (6,12) with adjacent enemy at (6,14), moving NW to (5,11) toward hive.
			{Row: 5, Col: 11}: {Terrain: arena.TerrainEmpty},
			{Row: 6, Col: 12}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0, HasFlower: true}},
			{Row: 6, Col: 14}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 1}},
			// Open spawn neighbor (3,11) and rich field supply so spawning bee #5 is genuinely ROI-positive.
			{Row: 3, Col: 11}: {Terrain: arena.TerrainEmpty},
			{Row: 2, Col: 12}: {Terrain: arena.TerrainField, Resources: 8},
			{Row: 3, Col: 9}:  {Terrain: arena.TerrainField, Resources: 8},
			{Row: 2, Col: 10}: {Terrain: arena.TerrainField, Resources: 8},
			{Row: 1, Col: 11}: {Terrain: arena.TerrainField, Resources: 8},
			{Row: 1, Col: 9}:  {Terrain: arena.TerrainField, Resources: 8},
			{Row: 1, Col: 13}: {Terrain: arena.TerrainField, Resources: 8},
			{Row: 0, Col: 10}: {Terrain: arena.TerrainField, Resources: 8},
			{Row: 0, Col: 12}: {Terrain: arena.TerrainField, Resources: 8},
			{Row: 3, Col: 7}:  {Terrain: arena.TerrainField, Resources: 8},
			{Row: 5, Col: 9}:  {Terrain: arena.TerrainField, Resources: 8},
			{Row: 5, Col: 7}:  {Terrain: arena.TerrainField, Resources: 8},
			{Row: 4, Col: 6}:  {Terrain: arena.TerrainField, Resources: 8},
			{Row: 1, Col: 7}:  {Terrain: arena.TerrainField, Resources: 8},
			{Row: 0, Col: 8}:  {Terrain: arena.TerrainField, Resources: 8},
			{Row: 6, Col: 8}:  {Terrain: arena.TerrainField, Resources: 8},
			{Row: 6, Col: 10}: {Terrain: arena.TerrainField, Resources: 8},
			// Uncontested empty bee far west heading to (2,2).
			{Row: 2, Col: 8}: {Terrain: arena.TerrainEmpty},
			{Row: 2, Col: 6}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			{Row: 2, Col: 4}: {Terrain: arena.TerrainEmpty},
			{Row: 2, Col: 2}: {Terrain: arena.TerrainField, Resources: 8},
		},
	}

	orders := New().Decide(context.Background(), state, 0)
	if len(orders) == 0 {
		t.Fatalf("expected non-empty orders")
	}

	threatenedDepositIdx := -1
	urgentMoveIdx := -1
	safeDepositIdx := -1
	spawnIdx := -1
	uncontestedMoveIdx := -1

	for i, o := range orders {
		switch {
		case o.Type == arena.OrderForage && o.Coords == (arena.Coords{Row: 4, Col: 12}):
			threatenedDepositIdx = i
		case o.Type == arena.OrderMove && o.Coords == (arena.Coords{Row: 6, Col: 12}):
			urgentMoveIdx = i
		case o.Type == arena.OrderForage && o.Coords == (arena.Coords{Row: 4, Col: 8}):
			safeDepositIdx = i
		case o.Type == arena.OrderSpawn && o.Coords == (arena.Coords{Row: 4, Col: 10}):
			spawnIdx = i
		case o.Type == arena.OrderMove && o.Coords == (arena.Coords{Row: 2, Col: 6}):
			uncontestedMoveIdx = i
		}
	}

	// v2.0.0 strict per-turn ordering:
	//   threatenedDeposit (0) -> Phase A moves (urgentMove, uncontestedMove) -> safeDeposit -> SPAWN -> Phase C gather/steal.
	if threatenedDepositIdx != 0 {
		t.Fatalf("threatened carrying-bee deposit must be order[0], got idx=%d orders=%+v", threatenedDepositIdx, orders)
	}
	if urgentMoveIdx <= threatenedDepositIdx {
		t.Fatalf("expected urgent move after threatened deposit, got urgentMoveIdx=%d orders=%+v", urgentMoveIdx, orders)
	}
	if uncontestedMoveIdx <= urgentMoveIdx {
		t.Fatalf("expected uncontested move in Phase A after urgent move, got uncontestedMoveIdx=%d urgentMoveIdx=%d orders=%+v", uncontestedMoveIdx, urgentMoveIdx, orders)
	}
	if safeDepositIdx <= uncontestedMoveIdx {
		t.Fatalf("expected safe deposit after Phase A moves, got safeDepositIdx=%d uncontestedMoveIdx=%d orders=%+v", safeDepositIdx, uncontestedMoveIdx, orders)
	}
	if spawnIdx <= safeDepositIdx {
		t.Fatalf("expected SPAWN after Phase A moves and safe deposit, got spawnIdx=%d safeDepositIdx=%d orders=%+v", spawnIdx, safeDepositIdx, orders)
	}
}

func TestBotSpawnedBeeSameTurnMoveAndBlockedSafety(t *testing.T) {
	t.Run("ExecutesValidSameTurnMoveAfterSpawnOnEmptyHex", func(t *testing.T) {
		// Hive at (4,10) spawns onto EMPTY (4,12), and the newly spawned bee should immediately
		// MOVE E onto (4,14) toward the FIELD at (4,16) on the same turn.
		state := &arena.GameState{
			NumPlayers:      2,
			Turn:            10,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{6, 0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 8}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 4, Col: 6}:  {Terrain: arena.TerrainField, Resources: 8},
				{Row: 3, Col: 7}:  {Terrain: arena.TerrainField, Resources: 8},
				{Row: 5, Col: 7}:  {Terrain: arena.TerrainField, Resources: 8},
				{Row: 4, Col: 4}:  {Terrain: arena.TerrainField, Resources: 8},
				{Row: 3, Col: 5}:  {Terrain: arena.TerrainField, Resources: 8},
				{Row: 5, Col: 5}:  {Terrain: arena.TerrainField, Resources: 8},
				{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 14}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 16}: {Terrain: arena.TerrainField, Resources: 8},
				{Row: 3, Col: 15}: {Terrain: arena.TerrainField, Resources: 8},
				{Row: 5, Col: 15}: {Terrain: arena.TerrainField, Resources: 8},
			},
		}

		orders := New().Decide(context.Background(), state, 0)
		spawnIdx := -1
		spawnMoveIdx := -1
		for i, o := range orders {
			if o.Type == arena.OrderSpawn && o.Coords == (arena.Coords{Row: 4, Col: 10}) && o.Direction == arena.DirE {
				spawnIdx = i
			}
			if o.Type == arena.OrderMove && o.Coords == (arena.Coords{Row: 4, Col: 12}) && o.Direction == arena.DirE {
				spawnMoveIdx = i
			}
		}
		if spawnIdx < 0 {
			t.Fatalf("expected SPAWN E from (4,10) onto (4,12), got %+v", orders)
		}
		if spawnMoveIdx != spawnIdx+1 {
			t.Fatalf("expected newly spawned bee MOVE E from (4,12) immediately after SPAWN (idx=%d), got moveIdx=%d orders=%+v", spawnIdx, spawnMoveIdx, orders)
		}
	})

	t.Run("DoesNotOverCommitIntoBlockedHexesAfterSpawn", func(t *testing.T) {
		// Hive at (4,10) spawns onto (4,12), but every neighbor of (4,12) is ROCK or HIVE.
		// Bot must emit SPAWN without emitting a doomed/blocked follow-up MOVE from (4,12).
		state := &arena.GameState{
			NumPlayers:      2,
			Turn:            10,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{6, 0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 8}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 4, Col: 6}:  {Terrain: arena.TerrainField, Resources: 8},
				{Row: 3, Col: 7}:  {Terrain: arena.TerrainField, Resources: 8},
				{Row: 5, Col: 7}:  {Terrain: arena.TerrainField, Resources: 8},
				{Row: 4, Col: 4}:  {Terrain: arena.TerrainField, Resources: 8},
				{Row: 3, Col: 5}:  {Terrain: arena.TerrainField, Resources: 8},
				{Row: 5, Col: 5}:  {Terrain: arena.TerrainField, Resources: 8},
				{Row: 2, Col: 6}:  {Terrain: arena.TerrainField, Resources: 8},
				{Row: 6, Col: 6}:  {Terrain: arena.TerrainField, Resources: 8},
				{Row: 3, Col: 9}:  {Terrain: arena.TerrainRock},
				{Row: 5, Col: 9}:  {Terrain: arena.TerrainRock},
				{Row: 3, Col: 11}: {Terrain: arena.TerrainRock},
				{Row: 5, Col: 11}: {Terrain: arena.TerrainRock},
				// Spawn hex (4,12) surrounded by rocks on all non-hive sides.
				{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 14}: {Terrain: arena.TerrainRock},
				{Row: 3, Col: 13}: {Terrain: arena.TerrainRock},
				{Row: 5, Col: 13}: {Terrain: arena.TerrainRock},
			},
		}

		orders := New().Decide(context.Background(), state, 0)
		foundSpawn := false
		for _, o := range orders {
			if o.Type == arena.OrderSpawn && o.Coords == (arena.Coords{Row: 4, Col: 10}) && o.Direction == arena.DirE {
				foundSpawn = true
			}
			if o.Type == arena.OrderMove && o.Coords == (arena.Coords{Row: 4, Col: 12}) {
				t.Fatalf("must not emit blocked follow-up MOVE from trapped spawn hex (4,12), got %+v", orders)
			}
		}
		if !foundSpawn {
			t.Fatalf("expected SPAWN E from (4,10), got %+v", orders)
		}
	})
}

func TestBotMultiHopChainMoves3PlusBees(t *testing.T) {
	t.Run("FourBeeCorridorAdvancesInSingleTurn", func(t *testing.T) {
		// Single-file corridor with 4 bees:
		// Hive(4,6) - Bee1(4,8) - Bee2(4,10) - Bee3(4,12) - Bee4(4,14) - Empty(4,16) - Field(4,18).
		// Generalized multi-hop chain resolution must advance all 4 bees East in exact order:
		// (4,14)->(4,16), (4,12)->(4,14), (4,10)->(4,12), (4,8)->(4,10).
		state := &arena.GameState{
			NumPlayers:      1,
			Turn:            5,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 6}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 8}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 4, Col: 14}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 4, Col: 16}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 18}: {Terrain: arena.TerrainField, Resources: 8},
			},
		}

		orders := New().Decide(context.Background(), state, 0)
		if len(orders) != 4 {
			t.Fatalf("expected 4 chained MOVE orders, got %d: %+v", len(orders), orders)
		}
		wantFrom := []arena.Coords{
			{Row: 4, Col: 14},
			{Row: 4, Col: 12},
			{Row: 4, Col: 10},
			{Row: 4, Col: 8},
		}
		for i, want := range wantFrom {
			if orders[i].Type != arena.OrderMove || orders[i].Coords != want || orders[i].Direction != arena.DirE {
				t.Fatalf("order[%d] = %+v, want MOVE E from %v", i, orders[i], want)
			}
		}
	})

	t.Run("UrgentFollowerPromotesEntire3BeeChainAheadOfSpawn", func(t *testing.T) {
		// Carrying bee at (4,10) is threatened by adjacent enemy at (5,9) and needs to move E into (4,12),
		// which is blocked by Bee2 at (4,12), which is blocked by Bee3 at (4,14) vacating into (4,16).
		// Hive is at (4,18), plus a secondary hive at (0,0) with resources to SPAWN onto (0,2).
		// The entire 3-bee chain (4,14)->(4,16), (4,12)->(4,14), (4,10)->(4,12) must execute in leader-first
		// order BEFORE the non-urgent SPAWN at (0,0).
		state := &arena.GameState{
			NumPlayers:      2,
			Turn:            15,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{6, 0},
			Hexes: map[arena.Coords]*arena.Hex{
				// Secondary hive with spawn opportunity and fields.
				{Row: 0, Col: 0}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 0, Col: 2}: {Terrain: arena.TerrainEmpty},
				{Row: 0, Col: 4}: {Terrain: arena.TerrainField, Resources: 8},
				// Corridor to main hive at (4,18):
				{Row: 5, Col: 9}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 1}},
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0, HasFlower: true}},
				{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0, HasFlower: true}},
				{Row: 4, Col: 14}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0, HasFlower: true}},
				{Row: 4, Col: 16}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 18}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
			},
		}

		orders := New().Decide(context.Background(), state, 0)
		idx14, idx12, idx10, spawnIdx := -1, -1, -1, -1
		for i, o := range orders {
			switch {
			case o.Type == arena.OrderMove && o.Coords == (arena.Coords{Row: 4, Col: 14}) && o.Direction == arena.DirE:
				idx14 = i
			case o.Type == arena.OrderMove && o.Coords == (arena.Coords{Row: 4, Col: 12}) && o.Direction == arena.DirE:
				idx12 = i
			case o.Type == arena.OrderMove && o.Coords == (arena.Coords{Row: 4, Col: 10}) && o.Direction == arena.DirE:
				idx10 = i
			case o.Type == arena.OrderSpawn && o.Coords == (arena.Coords{Row: 0, Col: 0}):
				spawnIdx = i
			}
		}
		if idx14 < 0 || idx12 < 0 || idx10 < 0 {
			t.Fatalf("expected all 3 chain moves to be emitted, got idx14=%d idx12=%d idx10=%d orders=%+v", idx14, idx12, idx10, orders)
		}
		if !(idx14 < idx12 && idx12 < idx10) {
			t.Fatalf("chain moves must be strictly leader-before-follower (idx14 < idx12 < idx10), got %d, %d, %d", idx14, idx12, idx10)
		}
		if spawnIdx >= 0 && idx10 > spawnIdx {
			t.Fatalf("expected urgent 3-bee chain to precede non-urgent SPAWN (idx10=%d < spawnIdx=%d)", idx10, spawnIdx)
		}
	})
}

func TestBotActiveCombatAndCarrierChasing(t *testing.T) {
	t.Run("EmptyBeeAttacksEmptyEnemyProtectingThreatenedCarrier", func(t *testing.T) {
		// Friendly carrying bee at (4,12) is threatened by adjacent empty enemy at (4,14).
		// Friendly empty bee at (3,13) is adjacent to that empty enemy (4,14) -> must ATTACK SE to stun/protect!
		state := &arena.GameState{
			NumPlayers:      2,
			Turn:            20,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{0, 0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 8}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0, HasFlower: true}},
				{Row: 4, Col: 14}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 1}},
				{Row: 3, Col: 13}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 2, Col: 12}: {Terrain: arena.TerrainField, Resources: 8},
			},
		}

		orders := New().Decide(context.Background(), state, 0)
		foundAttack := false
		for _, o := range orders {
			if o.Type == arena.OrderAttack && o.Coords == (arena.Coords{Row: 3, Col: 13}) && o.Direction == arena.DirSE {
				foundAttack = true
			}
		}
		if !foundAttack {
			t.Fatalf("expected empty bee at (3,13) to ATTACK SE empty enemy at (4,14) protecting carrier, got %+v", orders)
		}
	})

	t.Run("EmptyBeeAttacksEmptyEnemyContestingImminentHarvest", func(t *testing.T) {
		// Empty enemy at (4,14) is standing directly on a FIELD (Resources: 4) about to FORAGE.
		// Friendly empty bee at (4,12) is adjacent -> should ATTACK E to disrupt the imminent harvest.
		state := &arena.GameState{
			NumPlayers:      2,
			Turn:            20,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{0, 0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 8}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 4, Col: 14}: {Terrain: arena.TerrainField, Resources: 4, Entity: &arena.Entity{Type: arena.EntityBee, Player: 1}},
			},
		}

		orders := New().Decide(context.Background(), state, 0)
		if len(orders) != 1 || orders[0].Type != arena.OrderAttack || orders[0].Coords != (arena.Coords{Row: 4, Col: 12}) || orders[0].Direction != arena.DirE {
			t.Fatalf("expected empty bee at (4,12) to ATTACK E empty enemy on field, got %+v", orders)
		}
	})

	t.Run("EmptyBeeChasesAndInterceptsNearbyFlowerCarryingOpponent", func(t *testing.T) {
		// Friendly empty bee at (4,10) sees a flower-carrying enemy at (4,14) heading east toward
		// enemy hive at (4,18), with a distant field off to the west at (4,4).
		// Bee should prioritize chasing/intercepting East toward (4,12)->(4,14)/(4,16).
		state := &arena.GameState{
			NumPlayers:      2,
			Turn:            25,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{0, 0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 4}:  {Terrain: arena.TerrainField, Resources: 8},
				{Row: 4, Col: 6}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 8}:  {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 14}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 1, HasFlower: true}},
				{Row: 4, Col: 16}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 18}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 1}},
			},
		}

		orders := New().Decide(context.Background(), state, 0)
		if len(orders) != 1 || orders[0].Type != arena.OrderMove || orders[0].Coords != (arena.Coords{Row: 4, Col: 10}) || orders[0].Direction != arena.DirE {
			t.Fatalf("expected empty bee at (4,10) to chase/intercept carrying enemy East, got %+v", orders)
		}
	})
}

func TestBotStricterEmptyEnemyAttackGating(t *testing.T) {
	t.Run("SkipsEmptyEnemyOnEmptyHexAdjacentToField", func(t *testing.T) {
		// Empty enemy at (4,14) is on TerrainEmpty adjacent to open FIELD (4,16).
		// Attacking an empty moving enemy risks INVALID_TARGET whiff and 1-for-0.25 turn EV.
		for _, numPlayers := range []int{2, 4} {
			res := make([]uint, numPlayers)
			state := &arena.GameState{
				NumPlayers:      numPlayers,
				Turn:            20,
				Rules:           defaultTestRules(),
				PlayerResources: res,
				Hexes: map[arena.Coords]*arena.Hex{
					{Row: 4, Col: 8}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
					{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty},
					{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
					{Row: 4, Col: 14}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 1}},
					{Row: 4, Col: 16}: {Terrain: arena.TerrainField, Resources: 6},
					{Row: 3, Col: 11}: {Terrain: arena.TerrainEmpty},
					{Row: 3, Col: 13}: {Terrain: arena.TerrainEmpty},
					{Row: 3, Col: 15}: {Terrain: arena.TerrainEmpty},
				},
			}

			orders := New().Decide(context.Background(), state, 0)
			for _, o := range orders {
				if o.Type == arena.OrderAttack {
					t.Fatalf("players=%d: must not attack empty enemy on TerrainEmpty adjacent to field, got %+v", numPlayers, orders)
				}
			}
		}
	})

	t.Run("SkipsLowValueFFAStunTradeOnMidMapField", func(t *testing.T) {
		// 4P FFA: empty enemy on a mid-map field (fieldDepDist=4, Resources=5) with no friendly
		// carrier threatened and no free adjacent field (open field is 2 steps away at (4,8)).
		// Must not waste turns in a 1-for-0.5 FFA brawl; should move W toward the open field.
		state := &arena.GameState{
			NumPlayers:      4,
			Turn:            30,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{0, 0, 0, 0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 4}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 6}:  {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 8}:  {Terrain: arena.TerrainField, Resources: 8},
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 4, Col: 14}: {Terrain: arena.TerrainField, Resources: 5, Entity: &arena.Entity{Type: arena.EntityBee, Player: 1}},
			},
		}

		orders := New().Decide(context.Background(), state, 0)
		for _, o := range orders {
			if o.Type == arena.OrderAttack {
				t.Fatalf("4P FFA: must not engage in mid-map empty-enemy stun trade, got %+v", orders)
			}
		}
		if len(orders) != 1 || orders[0].Type != arena.OrderMove || orders[0].Direction != arena.DirW {
			t.Fatalf("expected bee to move W toward open harvestable field instead of brawling, got %+v", orders)
		}
	})

	t.Run("PrefersFreeAdjacentFieldOverAttackingEmptyEnemyOnField", func(t *testing.T) {
		// Even in 2P near our hive, if our empty bee has a free adjacent harvestable field (3,13),
		// stepping onto it beats getting into an empty-enemy stun trade at (4,14).
		state := &arena.GameState{
			NumPlayers:      2,
			Turn:            20,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{0, 0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 8}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 4, Col: 14}: {Terrain: arena.TerrainField, Resources: 5, Entity: &arena.Entity{Type: arena.EntityBee, Player: 1}},
				{Row: 3, Col: 13}: {Terrain: arena.TerrainField, Resources: 6},
			},
		}

		orders := New().Decide(context.Background(), state, 0)
		if len(orders) != 1 || orders[0].Type != arena.OrderMove || orders[0].Direction != arena.DirNE {
			t.Fatalf("expected empty bee to step NE onto free adjacent field (3,13), got %+v", orders)
		}
	})

	t.Run("ProtectsThreatenedCarrierInFFAWithoutDogpiling", func(t *testing.T) {
		// 4P FFA: friendly carrier at (4,12) threatened by empty enemy at (4,14).
		// Two friendly empty bees at (3,13) and (5,13) are adjacent to (4,14), with an open field at (6,12).
		// Exactly ONE empty bee should ATTACK (4,14) to protect the carrier; the second must NOT dogpile.
		state := &arena.GameState{
			NumPlayers:      4,
			Turn:            25,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{0, 0, 0, 0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 8}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0, HasFlower: true}},
				{Row: 4, Col: 14}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 1}},
				{Row: 3, Col: 13}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 5, Col: 13}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 6, Col: 12}: {Terrain: arena.TerrainField, Resources: 8},
			},
		}

		orders := New().Decide(context.Background(), state, 0)
		attacks := 0
		for _, o := range orders {
			if o.Type == arena.OrderAttack {
				attacks++
			}
		}
		if attacks != 1 {
			t.Fatalf("4P FFA: expected exactly 1 protective ATTACK against empty enemy threatening carrier, got %d in %+v", attacks, orders)
		}
	})

	t.Run("DefendsHomeRegrowthSeedInFFA", func(t *testing.T) {
		// 4P FFA: empty enemy standing on our 1-flower regrowth seed right in our home lane (fieldDepDist=2),
		// with no free adjacent field and no other enemies nearby -> attack to defend the home seed.
		state := &arena.GameState{
			NumPlayers:      4,
			Turn:            20,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{0, 0, 0, 0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 8}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 4, Col: 14}: {Terrain: arena.TerrainField, Resources: 1, Entity: &arena.Entity{Type: arena.EntityBee, Player: 1}},
			},
		}

		orders := New().Decide(context.Background(), state, 0)
		if len(orders) != 1 || orders[0].Type != arena.OrderAttack || orders[0].Direction != arena.DirE {
			t.Fatalf("expected ATTACK E defending 1-flower home seed in FFA, got %+v", orders)
		}
	})
}

func TestBotDeepChaseAndDogpileRestraint(t *testing.T) {
	t.Run("RefusesDeepCarrierChaseFarFromHiveWhenHarvestAvailable", func(t *testing.T) {
		// 4P FFA: Hive at (4,0), empty bee at (4,12) (dHome=5), carrying enemy at (4,16) heading
		// east toward enemy hive at (4,22) (interceptGoal=(4,18), dHome=8 > maxHome).
		// A harvestable field sits back toward our lane at (3,11)/(4,10). Must harvest instead of chasing deep.
		state := &arena.GameState{
			NumPlayers:      4,
			Turn:            40,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{0, 0, 0, 0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 0}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 2}:  {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 4}:  {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 6}:  {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 8}:  {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 10}: {Terrain: arena.TerrainField, Resources: 6},
				{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 4, Col: 14}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 16}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 1, HasFlower: true}},
				{Row: 4, Col: 18}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 20}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 22}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 1}},
			},
		}

		orders := New().Decide(context.Background(), state, 0)
		if len(orders) != 1 || orders[0].Type != arena.OrderMove || orders[0].Direction != arena.DirW {
			t.Fatalf("expected bee to move W to harvest field (4,10) instead of chasing carrier deep E, got %+v", orders)
		}
	})

	t.Run("RefusesUncatchableTailChaseTowardEnemyHive", func(t *testing.T) {
		// 2P: Bee at (4,10) is behind carrying enemy at (4,14) which is only 2 hexes from enemy hive (4,18).
		// Intercept goal (4,16) is dBI=3 away while enemy reaches (4,16) in 1 step and deposits next turn.
		// With a reachable field at (3,9) via (3,11), bee must harvest rather than run an uncatchable tail chase.
		state := &arena.GameState{
			NumPlayers:      2,
			Turn:            25,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{0, 0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 6}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 8}:  {Terrain: arena.TerrainEmpty},
				{Row: 3, Col: 9}:  {Terrain: arena.TerrainField, Resources: 6},
				{Row: 3, Col: 11}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 14}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 1, HasFlower: true}},
				{Row: 4, Col: 16}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 18}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 1}},
			},
		}

		orders := New().Decide(context.Background(), state, 0)
		if len(orders) != 1 || orders[0].Type != arena.OrderMove || orders[0].Direction == arena.DirE {
			t.Fatalf("expected bee to move toward reachable field instead of uncatchable East tail chase, got %+v", orders)
		}
	})

	t.Run("RefusesChaseIntoMultiEnemyCluster", func(t *testing.T) {
		// 4P FFA: Carrying enemy at (4,14) has interceptGoal (4,16) flanked by two empty enemy bees
		// at (3,17) and (5,17) (high counter-stun exposure). Empty bee at (4,12) should move W toward
		// safe field at (4,10) rather than stepping into the enemy cluster.
		state := &arena.GameState{
			NumPlayers:      4,
			Turn:            30,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{0, 0, 0, 0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 6}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 8}:  {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 10}: {Terrain: arena.TerrainField, Resources: 6},
				{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 4, Col: 14}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 16}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 1, HasFlower: true}},
				{Row: 4, Col: 18}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 20}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 1}},
				{Row: 3, Col: 17}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 1}},
				{Row: 5, Col: 17}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 2}},
			},
		}

		orders := New().Decide(context.Background(), state, 0)
		if len(orders) != 1 || orders[0].Type != arena.OrderMove || orders[0].Direction != arena.DirW {
			t.Fatalf("expected bee to harvest W instead of chasing carrier into multi-enemy cluster, got %+v", orders)
		}
	})

	t.Run("NoMultiBeeDogpileOnSingleCarrierInFFA", func(t *testing.T) {
		// 4P FFA: Two friendly empty bees at (3,13) and (5,13) are both adjacent to the SAME
		// carrying enemy at (4,14), with open fields nearby at (6,12) and (2,12).
		// Only ONE bee should ATTACK (4,14); the second must NOT dogpile (neither attack nor chase (4,14)).
		state := &arena.GameState{
			NumPlayers:      4,
			Turn:            30,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{0, 0, 0, 0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 8}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty},
				{Row: 3, Col: 13}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 5, Col: 13}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 4, Col: 14}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 1, HasFlower: true}},
				{Row: 4, Col: 16}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 18}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 20}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 1}},
				{Row: 2, Col: 12}: {Terrain: arena.TerrainField, Resources: 8},
				{Row: 6, Col: 12}: {Terrain: arena.TerrainField, Resources: 8},
			},
		}

		orders := New().Decide(context.Background(), state, 0)
		attacks := 0
		movesToField := 0
		for _, o := range orders {
			if o.Type == arena.OrderAttack {
				attacks++
			}
			if o.Type == arena.OrderMove {
				dest := o.Coords.Neighbour(o.Direction)
				if dest == (arena.Coords{Row: 2, Col: 12}) || dest == (arena.Coords{Row: 6, Col: 12}) {
					movesToField++
				}
			}
		}
		if attacks != 1 {
			t.Fatalf("4P FFA: expected exactly 1 steal ATTACK on single carrier (no dogpiling), got %d in %+v", attacks, orders)
		}
		if movesToField != 1 {
			t.Fatalf("4P FFA: expected second empty bee to step onto harvestable field instead of dogpiling carrier, got %+v", orders)
		}
	})
}

func TestBotEndgameZeroFieldCarrierHunting(t *testing.T) {
	t.Run("IdleEmptyBeesHuntDistantEnemyCarrierWhenZeroFieldFlowersRemain", func(t *testing.T) {
		// 0 field flowers remain on the entire map (fields at (4,6) and (4,10) are drained to 0).
		// Carrying enemy is far from our hive (dHome=10 > normal maxFallbackHome) and far from our bee (d=5 > normal maxFallbackChase).
		// Both 2P and 4P idle empty bees must actively chase East to hunt the final carried flower instead of idling.
		for _, numPlayers := range []int{2, 4} {
			res := make([]uint, numPlayers)
			res[0] = 90
			hexes := map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 0}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 2}:  {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 4}:  {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 6}:  {Terrain: arena.TerrainField, Resources: 0},
				{Row: 4, Col: 8}:  {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 10}: {Terrain: arena.TerrainField, Resources: 0},
				{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 4, Col: 14}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 16}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 18}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 20}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 22}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 1, HasFlower: true}},
				{Row: 4, Col: 24}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 26}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 1}},
			}
			state := &arena.GameState{
				NumPlayers:      numPlayers,
				Turn:            420,
				Rules:           defaultTestRules(),
				PlayerResources: res,
				Hexes:           hexes,
			}

			orders := New().Decide(context.Background(), state, 0)
			if len(orders) != 1 || orders[0].Type != arena.OrderMove || orders[0].Coords != (arena.Coords{Row: 4, Col: 12}) || orders[0].Direction != arena.DirE {
				t.Fatalf("players=%d: expected idle bee at (4,12) to hunt distant enemy carrier East when 0 field flowers remain, got %+v", numPlayers, orders)
			}
		}
	})

	t.Run("FFAZeroFieldEndgameAttacksCarrierEvenFarFromHomeNearEmptyEnemies", func(t *testing.T) {
		// 4P FFA with 0 field flowers left: empty bee at (4,14) (dHome=6 >= 5) is adjacent to
		// the final carrying enemy at (4,16), flanked by two empty enemies at (3,15) and (5,15).
		// With 0 field flowers left, the bee must still ATTACK E to steal the final flower.
		state := &arena.GameState{
			NumPlayers:      4,
			Turn:            500,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{100, 80, 75, 70},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 0}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 2}:  {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 4}:  {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 6}:  {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 8}:  {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 14}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 4, Col: 16}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 1, HasFlower: true}},
				{Row: 3, Col: 15}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 2}},
				{Row: 5, Col: 15}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 3}},
			},
		}

		orders := New().Decide(context.Background(), state, 0)
		if len(orders) != 1 || orders[0].Type != arena.OrderAttack || orders[0].Coords != (arena.Coords{Row: 4, Col: 14}) || orders[0].Direction != arena.DirE {
			t.Fatalf("4P FFA 0-field endgame: expected ATTACK E on final carrier despite empty enemies nearby, got %+v", orders)
		}
	})
}

func TestBotConservativeOutOfFOVRegrowthAndStalenessScoring(t *testing.T) {
	t.Run("SuppressesRegrowthNearEnemyBeeActivity", func(t *testing.T) {
		b := New()
		rules := defaultTestRules()
		rules.FieldOfView = 2

		// Turn 38: observe FIELD(4,14)=1 and an enemy bee nearby at (4,18) (distance 2).
		turn38 := &arena.GameState{
			NumPlayers:      2,
			Turn:            38,
			Rules:           rules,
			PlayerResources: []uint{0, 0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 4, Col: 14}: {Terrain: arena.TerrainField, Resources: 1},
				{Row: 4, Col: 16}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 18}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 1}},
			},
		}
		b.Decide(context.Background(), turn38, 0)

		// Turn 41: bee moved far west; (4,14) is out of FOV past turn-40 regrowth tick.
		turn41 := &arena.GameState{
			NumPlayers:      2,
			Turn:            41,
			Rules:           rules,
			PlayerResources: []uint{0, 0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 2}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 4}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			},
		}
		b.Decide(context.Background(), turn41, 0)

		kh := b.mem.known[arena.Coords{Row: 4, Col: 14}]
		if kh.resources != 1 {
			t.Fatalf("expected no optimistic out-of-FOV regrowth near enemy bee activity, got resources=%d want 1", kh.resources)
		}
	})

	t.Run("SuppressesRegrowthNearRememberedEnemyHive", func(t *testing.T) {
		b := New()
		rules := defaultTestRules()
		rules.FieldOfView = 2

		turn38 := &arena.GameState{
			NumPlayers:      2,
			Turn:            38,
			Rules:           rules,
			PlayerResources: []uint{0, 0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 4, Col: 14}: {Terrain: arena.TerrainField, Resources: 2},
				{Row: 4, Col: 20}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 1}},
			},
		}
		b.Decide(context.Background(), turn38, 0)

		turn41 := &arena.GameState{
			NumPlayers:      2,
			Turn:            41,
			Rules:           rules,
			PlayerResources: []uint{0, 0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 2}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 4}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			},
		}
		b.Decide(context.Background(), turn41, 0)

		kh := b.mem.known[arena.Coords{Row: 4, Col: 14}]
		if kh.resources != 2 {
			t.Fatalf("expected no optimistic regrowth near enemy hive, got resources=%d want 2", kh.resources)
		}
	})

	t.Run("ConservativeProjectionWhenObservationBecomesStale", func(t *testing.T) {
		rules := defaultTestRules()
		rules.FieldOfView = 2

		// Multiplayer: fresh (turn 41, age 3 <= 40) projects +1, but stale (turn 161, age 123 > 40) does not inflate.
		bMP := New()
		bMP.mem.Update(&arena.GameState{
			NumPlayers: 2,
			Turn:       38,
			Rules:      rules,
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 4, Col: 14}: {Terrain: arena.TerrainField, Resources: 1},
			},
		}, 0)
		bMP.mem.Update(&arena.GameState{
			NumPlayers: 2,
			Turn:       41,
			Rules:      rules,
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 2}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			},
		}, 0)
		if got := bMP.mem.known[arena.Coords{Row: 4, Col: 14}].resources; got != 2 {
			t.Fatalf("fresh multiplayer out-of-FOV regrowth = %d, want 2", got)
		}
		bMP.mem.Update(&arena.GameState{
			NumPlayers: 2,
			Turn:       161,
			Rules:      rules,
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 2}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			},
		}, 0)
		if got := bMP.mem.known[arena.Coords{Row: 4, Col: 14}].resources; got != 1 {
			t.Fatalf("stale multiplayer out-of-FOV estimate = %d, want 1 (no unverified inflation)", got)
		}

		// Single-player: stale out-of-FOV estimate is conservatively capped at +1 instead of +4.
		bSP := New()
		bSP.mem.Update(&arena.GameState{
			NumPlayers: 1,
			Turn:       38,
			Rules:      rules,
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 4, Col: 14}: {Terrain: arena.TerrainField, Resources: 1},
			},
		}, 0)
		bSP.mem.Update(&arena.GameState{
			NumPlayers: 1,
			Turn:       201,
			Rules:      rules,
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 2}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			},
		}, 0)
		if got := bSP.mem.known[arena.Coords{Row: 4, Col: 14}].resources; got != 2 {
			t.Fatalf("stale single-player out-of-FOV estimate = %d, want conservative cap 2", got)
		}
	})

	t.Run("StalenessPenaltyPrefersFreshFieldOverOldDistantEstimate", func(t *testing.T) {
		b := New()
		rules := defaultTestRules()
		rules.FieldOfView = 4

		// Turn 10: observe rich eastern field at (4,26) (8 flowers) along a known corridor.
		turn10Hexes := map[arena.Coords]*arena.Hex{
			{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
		}
		for col := 2; col <= 26; col += 2 {
			if col == 10 {
				continue
			}
			turn10Hexes[arena.Coords{Row: 4, Col: col}] = &arena.Hex{Terrain: arena.TerrainEmpty}
		}
		turn10Hexes[arena.Coords{Row: 4, Col: 26}] = &arena.Hex{Terrain: arena.TerrainField, Resources: 8}
		turn10Hexes[arena.Coords{Row: 4, Col: 24}].Entity = &arena.Entity{Type: arena.EntityBee, Player: 0}
		b.Decide(context.Background(), &arena.GameState{
			NumPlayers:      2,
			Turn:            10,
			Rules:           rules,
			PlayerResources: []uint{0, 0},
			Hexes:           turn10Hexes,
		}, 0)

		// Turn 110 (100 turns later): bee is at (4,12) next to hive (4,10).
		// West: freshly verified modest field at (4,4) (3 flowers, dist 4).
		// East: 100-turn-old unverified estimate at (4,26) (8 flowers, dist 7).
		// Scaled staleness penalty must send the bee West to the verified field, not East on a long risky trip.
		turn110 := &arena.GameState{
			NumPlayers:      2,
			Turn:            110,
			Rules:           rules,
			PlayerResources: []uint{0, 0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 4}:  {Terrain: arena.TerrainField, Resources: 3},
				{Row: 4, Col: 6}:  {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 8}:  {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 4, Col: 14}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 16}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 18}: {Terrain: arena.TerrainEmpty},
				// North/south bypass around hive (4,10) so West is reachable
				{Row: 3, Col: 11}: {Terrain: arena.TerrainEmpty},
				{Row: 3, Col: 9}:  {Terrain: arena.TerrainEmpty},
			},
		}
		orders := b.Decide(context.Background(), turn110, 0)
		if len(orders) != 1 || orders[0].Type != arena.OrderMove || orders[0].Direction != arena.DirNW {
			t.Fatalf("expected bee to head NW toward fresh western field instead of stale distant eastern field, got %+v", orders)
		}
	})

	t.Run("VeryStaleDistantFieldDefersToNearbyUnexploredFrontier", func(t *testing.T) {
		b := New()
		rules := defaultTestRules()
		rules.FieldOfView = 2

		// Turn 10: observe eastern field at (4,26) with enemy activity right next to it at (4,28).
		turn10Hexes := map[arena.Coords]*arena.Hex{
			{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
		}
		for col := 12; col <= 28; col += 2 {
			turn10Hexes[arena.Coords{Row: 4, Col: col}] = &arena.Hex{Terrain: arena.TerrainEmpty}
		}
		turn10Hexes[arena.Coords{Row: 4, Col: 26}] = &arena.Hex{Terrain: arena.TerrainField, Resources: 5}
		turn10Hexes[arena.Coords{Row: 4, Col: 28}] = &arena.Hex{Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 1}}
		turn10Hexes[arena.Coords{Row: 4, Col: 24}].Entity = &arena.Entity{Type: arena.EntityBee, Player: 0}
		b.mem.Update(&arena.GameState{
			NumPlayers:      2,
			Turn:            10,
			Rules:           rules,
			PlayerResources: []uint{0, 0},
			Hexes:           turn10Hexes,
		}, 0)

		// Turn 150 (140 turns later): bee is at (4,8) west of hive (4,10), with (4,4) at the
		// western edge of FOV=2 bordering truly unknown (4,2) (dist 3 > FOV=2).
		turn150 := &arena.GameState{
			NumPlayers:      2,
			Turn:            150,
			Rules:           rules,
			PlayerResources: []uint{0, 0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 4}:  {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 6}:  {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 8}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 3, Col: 9}:  {Terrain: arena.TerrainEmpty},
				{Row: 3, Col: 11}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty},
			},
		}
		orders := b.Decide(context.Background(), turn150, 0)
		if len(orders) != 1 || orders[0].Type != arena.OrderMove || orders[0].Direction != arena.DirW {
			t.Fatalf("expected bee to scout nearby western frontier W instead of marching to 140-turn stale eastern field, got %+v", orders[0])
		}
	})
}

func TestBotPerFieldEndgameCutoffAndSeedProtection(t *testing.T) {
	t.Run("PerFieldEndgameCutoffDrainsFarFieldWhilePreservingNearField", func(t *testing.T) {
		// MaxTurns=970, RegrowInterval=40, Turn=955 => next regrowth is turn 960 (only 10 turns left after 960).
		// Near 1-flower field at (4,12) adjacent to hive (4,10): depDist=0 -> 960+0+2=962 <= 970 -> PRESERVE!
		// Far 1-flower field at (4,30): depDist=9 -> draining now takes 955+9+2=966 <= 970 (feasible!),
		// but waiting for turn-960 regrowth would need 960+9+2=971 > 970 (impossible!) -> DRAIN NOW!
		rules := defaultTestRules()
		rules.MaxTurns = 970

		hexes := map[arena.Coords]*arena.Hex{
			{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
			{Row: 4, Col: 12}: {Terrain: arena.TerrainField, Resources: 1, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
		}
		for col := 14; col <= 28; col += 2 {
			hexes[arena.Coords{Row: 4, Col: col}] = &arena.Hex{Terrain: arena.TerrainEmpty}
		}
		hexes[arena.Coords{Row: 4, Col: 30}] = &arena.Hex{
			Terrain:   arena.TerrainField,
			Resources: 1,
			Entity:    &arena.Entity{Type: arena.EntityBee, Player: 0},
		}

		state := &arena.GameState{
			NumPlayers:      1,
			Turn:            955,
			Rules:           rules,
			PlayerResources: []uint{0},
			Hexes:           hexes,
		}

		orders := New().Decide(context.Background(), state, 0)
		foragedNear := false
		foragedFar := false
		for _, o := range orders {
			if o.Type == arena.OrderForage && o.Coords == (arena.Coords{Row: 4, Col: 12}) {
				foragedNear = true
			}
			if o.Type == arena.OrderForage && o.Coords == (arena.Coords{Row: 4, Col: 30}) {
				foragedFar = true
			}
		}
		if foragedNear {
			t.Fatalf("expected near 1-flower field (4,12) to be preserved for turn-960 regrowth, got orders=%+v", orders)
		}
		if !foragedFar {
			t.Fatalf("expected far 1-flower field (4,30) to be drained at turn 955 because turn-960 regrowth cannot be deposited before MaxTurns=970, got orders=%+v", orders)
		}
	})

	t.Run("SkipsFieldInfeasibleDueToTravelPlusDepositDistance", func(t *testing.T) {
		// MaxTurns=100, Turn=91 (remTurns=9).
		// Hive at (4,10), Bee at (4,12), corridor to rich field at (4,20) (travelDist=4, depDist=4 -> cycle=10 > 9).
		// Bee cannot harvest and deposit from (4,20) before MaxTurns, so it should not chase it;
		// instead it should move West toward feasible field at (4,6) (travelDist=3 via (3,11)->(3,9)->(4,8)->(4,6)? No, put feasible field closer!).
		rules := defaultTestRules()
		rules.MaxTurns = 100

		state := &arena.GameState{
			NumPlayers:      1,
			Turn:            91, // remTurns = 9
			Rules:           rules,
			PlayerResources: []uint{0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				// East: rich field at (4,20) has travelDist=4, depDist=4 => cycle=10 > 9 (infeasible!)
				{Row: 4, Col: 14}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 16}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 18}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 20}: {Terrain: arena.TerrainField, Resources: 8},
				// North: modest field at (3,11) has travelDist=1, depDist=0 => cycle=3 <= 9 (feasible!)
				{Row: 3, Col: 11}: {Terrain: arena.TerrainField, Resources: 1},
			},
		}

		orders := New().Decide(context.Background(), state, 0)
		if len(orders) != 1 || orders[0].Type != arena.OrderMove || orders[0].Direction != arena.DirNW {
			t.Fatalf("expected bee to choose feasible NW field (3,11) over infeasible rich field (4,20), got %+v", orders)
		}
	})

	t.Run("PreservesOwnSeedInEarlyGameDespiteEnemyAtDist4AndDrainsOnFinalContestedTick", func(t *testing.T) {
		// Early game (turn 30, 24 regrowth ticks left): enemy bee at distance 4 must NOT
		// trigger self-destructive seed killing on our own home seed (depDist=0).
		makeSeedState := func(turn uint) *arena.GameState {
			return &arena.GameState{
				NumPlayers:      2,
				Turn:            turn,
				Rules:           defaultTestRules(),
				PlayerResources: []uint{0, 0},
				Hexes: map[arena.Coords]*arena.Hex{
					{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
					{Row: 4, Col: 12}: {Terrain: arena.TerrainField, Resources: 1, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
					{Row: 4, Col: 14}: {Terrain: arena.TerrainEmpty},
					{Row: 4, Col: 16}: {Terrain: arena.TerrainEmpty},
					{Row: 4, Col: 18}: {Terrain: arena.TerrainEmpty},
					{Row: 4, Col: 20}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 1}},
				},
			}
		}

		earlyOrders := New().Decide(context.Background(), makeSeedState(30), 0)
		for _, o := range earlyOrders {
			if o.Type == arena.OrderForage {
				t.Fatalf("must preserve own 1-flower seed at turn 30 despite enemy at dist 4, got %+v", earlyOrders)
			}
		}

		// Final regrowth tick of the match (turn 950 -> only 1 tick left at turn 960, turnsUntilRegrow=10):
		// empty enemy at distance 4 can claim before turn 960 (5 <= 10) -> drain now!
		finalTickOrders := New().Decide(context.Background(), makeSeedState(950), 0)
		if len(finalTickOrders) != 1 || finalTickOrders[0].Type != arena.OrderForage || finalTickOrders[0].Coords != (arena.Coords{Row: 4, Col: 12}) {
			t.Fatalf("expected FORAGE on final contested regrowth tick (turn 950), got %+v", finalTickOrders)
		}
	})

	t.Run("PreservesSeedWhenNearbyEnemyCannotReachBeforeRegrow", func(t *testing.T) {
		// Turn 958 of RegrowInterval=40 (1 regrowth tick left at 960, turnsUntilRegrow=2).
		// Empty enemy bee is at distance 4: claimTurns = 5 > 2 -> enemy cannot claim before turn-960 regrowth!
		state := &arena.GameState{
			NumPlayers:      2,
			Turn:            958,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{0, 0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 12}: {Terrain: arena.TerrainField, Resources: 1, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 4, Col: 14}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 16}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 18}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 20}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 1}},
			},
		}

		orders := New().Decide(context.Background(), state, 0)
		for _, o := range orders {
			if o.Type == arena.OrderForage {
				t.Fatalf("expected bot to preserve 1-flower seed when enemy at dist 4 cannot reach before turn-960 regrowth, got %+v", orders)
			}
		}
	})

	t.Run("CarryingEnemyMustDepositBeforeClaimingSeedOnFinalTick", func(t *testing.T) {
		// Turn 957 (final regrowth tick at 960, turnsUntilRegrow=3).
		// Carrying enemy at (4,16) (dist 2 from field (4,12)) has its hive far away at (4,26) (claimTurns=12 > 3).
		// Therefore it cannot claim the seed before regrowth -> preserve!
		stateFarHive := &arena.GameState{
			NumPlayers:      2,
			Turn:            957,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{0, 0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 12}: {Terrain: arena.TerrainField, Resources: 1, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 4, Col: 14}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 16}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 1, HasFlower: true}},
				{Row: 4, Col: 26}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 1}},
			},
		}
		orders := New().Decide(context.Background(), stateFarHive, 0)
		for _, o := range orders {
			if o.Type == arena.OrderForage {
				t.Fatalf("expected bot to preserve 1-flower seed when carrying enemy must travel far to deposit first, got %+v", orders)
			}
		}

		// Turn 954 (final regrowth tick at 960, turnsUntilRegrow=6) with enemy hive adjacent at (4,18) (claimTurns=4 <= 6).
		// Carrying enemy can deposit and return before regrowth -> drain the seed!
		stateNearHive := &arena.GameState{
			NumPlayers:      2,
			Turn:            954,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{0, 0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 12}: {Terrain: arena.TerrainField, Resources: 1, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 4, Col: 14}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 16}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 1, HasFlower: true}},
				{Row: 4, Col: 18}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 1}},
			},
		}
		orders = New().Decide(context.Background(), stateNearHive, 0)
		if len(orders) != 1 || orders[0].Type != arena.OrderForage || orders[0].Coords != (arena.Coords{Row: 4, Col: 12}) {
			t.Fatalf("expected bot to drain 1-flower seed on final regrowth tick when carrying enemy near its hive can deposit and claim first, got %+v", orders)
		}
	})
}

func TestBotDeadlockResolutionAndFieldSpreading(t *testing.T) {
	t.Run("HeadOnCarryingVsEmptyYieldsAndAdvancesSameTurn", func(t *testing.T) {
		// Reproduces the exact geometry of 1-player seed 6 turn 3:
		// Hive at (12,19), carrying bee on FIELD (9,18) trying to return south via (10,17) or (10,19),
		// with two empty bees at (10,17) and (10,19) blocking both shortest-path exits.
		// Even with only one field (9,18), yielding must vacate a lane so the carrying bee moves
		// strictly closer to the hive on the same turn with topological leader-first ordering.
		state := &arena.GameState{
			NumPlayers:      1,
			Turn:            3,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 12, Col: 19}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 11, Col: 18}: {Terrain: arena.TerrainEmpty},
				{Row: 11, Col: 20}: {Terrain: arena.TerrainEmpty},
				{Row: 10, Col: 17}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 10, Col: 19}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 9, Col: 16}:  {Terrain: arena.TerrainEmpty},
				{Row: 9, Col: 18}:  {Terrain: arena.TerrainField, Resources: 7, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0, HasFlower: true}},
				{Row: 9, Col: 20}:  {Terrain: arena.TerrainEmpty},
			},
		}

		orders := New().Decide(context.Background(), state, 0)
		if len(orders) < 2 {
			t.Fatalf("expected yielding + carrier advance moves (no deadlock), got %d orders: %+v", len(orders), orders)
		}

		carrierIdx := -1
		yieldIdx := -1
		var carrierDest arena.Coords
		for i, o := range orders {
			if o.Type == arena.OrderMove && o.Coords == (arena.Coords{Row: 9, Col: 18}) {
				carrierIdx = i
				carrierDest = o.Coords.Neighbour(o.Direction)
			}
		}
		if carrierIdx < 0 {
			t.Fatalf("expected carrying bee at (9,18) to advance toward hive, got %+v", orders)
		}
		if carrierDest != (arena.Coords{Row: 10, Col: 17}) && carrierDest != (arena.Coords{Row: 10, Col: 19}) {
			t.Fatalf("expected carrying bee to advance into (10,17) or (10,19), got %v", carrierDest)
		}
		for i, o := range orders {
			if o.Type == arena.OrderMove && o.Coords == carrierDest {
				yieldIdx = i
				break
			}
		}
		if yieldIdx < 0 || yieldIdx >= carrierIdx {
			t.Fatalf("blocking bee at %v must yield BEFORE carrier moves in (yieldIdx=%d, carrierIdx=%d): %+v",
				carrierDest, yieldIdx, carrierIdx, orders)
		}
	})

	t.Run("MultiHopYieldChainInSingleFileCorridor", func(t *testing.T) {
		// 1-hex corridor with rocks on sides:
		// Hive(4,6) - Free(4,8) - EmptyC(4,10) - EmptyB(4,12) - CarryingA(4,14) on Field(4,14).
		// CarryingA wants to go W to (4,12), blocked by EmptyB, blocked by EmptyC.
		// Multi-hop yield must emit: (4,10)->W, (4,12)->W, (4,14)->W in exact order.
		state := &arena.GameState{
			NumPlayers:      1,
			Turn:            5,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 6}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 8}:  {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 4, Col: 14}: {Terrain: arena.TerrainField, Resources: 7, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0, HasFlower: true}},
			},
		}

		orders := New().Decide(context.Background(), state, 0)
		if len(orders) != 3 {
			t.Fatalf("expected 3 multi-hop yield+advance moves, got %d: %+v", len(orders), orders)
		}
		wantFrom := []arena.Coords{{Row: 4, Col: 10}, {Row: 4, Col: 12}, {Row: 4, Col: 14}}
		for i, wf := range wantFrom {
			if orders[i].Type != arena.OrderMove || orders[i].Coords != wf || orders[i].Direction != arena.DirW {
				t.Fatalf("order[%d] = %+v, want MOVE W from %v", i, orders[i], wf)
			}
		}
	})

	t.Run("DetoursAroundStationaryEnemyBlockerWithoutStalling", func(t *testing.T) {
		// Carrying bee at (4,14) wants to reach hive at (4,10).
		// Direct step W=(4,12) is occupied by a stationary enemy bee; northern bypass
		// (3,13)->(3,11) (deposit hex adjacent to hive) is open.
		// Bee should detour NW to (3,13) instead of stalling at (4,14).
		state := &arena.GameState{
			NumPlayers:      2,
			Turn:            12,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{0, 0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 1}},
				{Row: 4, Col: 14}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0, HasFlower: true}},
				{Row: 3, Col: 13}: {Terrain: arena.TerrainEmpty},
				{Row: 3, Col: 11}: {Terrain: arena.TerrainEmpty},
			},
		}

		orders := New().Decide(context.Background(), state, 0)
		if len(orders) != 1 || orders[0].Type != arena.OrderMove || orders[0].Direction != arena.DirNW {
			t.Fatalf("expected carrying bee to detour NW around blocking enemy, got %+v", orders)
		}
	})

	t.Run("EmptyBeesSpreadAcrossNearbyOpenFieldsInsteadOfDogpiling", func(t *testing.T) {
		// Two empty bees at (4,10) and (4,14) with hive at (5,11) and two adjacent rich fields
		// at (3,11) and (3,13). Congestion-aware assignment should spread them across both fields.
		state := &arena.GameState{
			NumPlayers:      1,
			Turn:            2,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 5, Col: 11}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 14}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 3, Col: 11}: {Terrain: arena.TerrainField, Resources: 8},
				{Row: 3, Col: 13}: {Terrain: arena.TerrainField, Resources: 8},
			},
		}

		orders := New().Decide(context.Background(), state, 0)
		dests := make(map[arena.Coords]bool)
		for _, o := range orders {
			if o.Type == arena.OrderMove {
				dests[o.Coords.Neighbour(o.Direction)] = true
			}
		}
		if !dests[arena.Coords{Row: 3, Col: 11}] || !dests[arena.Coords{Row: 3, Col: 13}] {
			t.Fatalf("expected empty bees to step onto both (3,11) and (3,13), got orders=%+v", orders)
		}
	})
}

var benchOrdersSink []*arena.Order

// buildRealisticMidGameState creates a deterministic 4-player radius-12 hex map
// resembling turn 250 of a Hive Arena match (~469 total hexes, 2 own hives, 14 own bees,
// 10 visible enemy bees, 2 enemy hives, enemy walls, rock obstacles, and 18 fields).
func buildRealisticMidGameState() *arena.GameState {
	const radius = 12
	center := arena.Coords{Row: 12, Col: 24}
	hexes := make(map[arena.Coords]*arena.Hex, 512)

	for r := center.Row - radius; r <= center.Row+radius; r++ {
		absDR := r - center.Row
		if absDR < 0 {
			absDR = -absDR
		}
		maxDC := 2*radius - absDR
		for c := center.Col - maxDC; c <= center.Col+maxDC; c++ {
			if ((r + c) & 1) != 0 {
				continue
			}
			pos := arena.Coords{Row: r, Col: c}
			if center.Distance(pos) > radius {
				continue
			}
			terrain := arena.TerrainEmpty
			// Deterministic scattered rock obstacles (~15% of map, keeping center lanes open).
			h := (r*37 + c*17) & 31
			if h < 5 && center.Distance(pos) > 2 {
				terrain = arena.TerrainRock
			}
			hexes[pos] = &arena.Hex{Terrain: terrain}
		}
	}

	setHex := func(pos arena.Coords, terrain arena.Terrain, res uint, ent *arena.Entity) {
		hexes[pos] = &arena.Hex{Terrain: terrain, Resources: res, Entity: ent}
	}

	// Own hives (2)
	ownHives := []arena.Coords{{Row: 12, Col: 16}, {Row: 9, Col: 21}}
	for _, h := range ownHives {
		setHex(h, arena.TerrainEmpty, 0, &arena.Entity{Type: arena.EntityHive, Player: 0})
		for _, n := range h.Neighbours() {
			if nh, ok := hexes[n]; ok && nh.Terrain == arena.TerrainRock {
				nh.Terrain = arena.TerrainEmpty
			}
		}
	}

	// Enemy hives (2)
	enemyHives := []arena.Coords{{Row: 12, Col: 32}, {Row: 15, Col: 27}}
	for i, h := range enemyHives {
		setHex(h, arena.TerrainEmpty, 0, &arena.Entity{Type: arena.EntityHive, Player: i + 1})
	}

	// 18 fields distributed across near, mid, and contested zones.
	fields := []struct {
		pos arena.Coords
		res uint
	}{
		{arena.Coords{Row: 10, Col: 14}, 6}, {arena.Coords{Row: 11, Col: 13}, 5}, {arena.Coords{Row: 14, Col: 14}, 7},
		{arena.Coords{Row: 13, Col: 13}, 2}, {arena.Coords{Row: 8, Col: 18}, 8}, {arena.Coords{Row: 7, Col: 21}, 6},
		{arena.Coords{Row: 8, Col: 24}, 4}, {arena.Coords{Row: 10, Col: 24}, 3}, {arena.Coords{Row: 12, Col: 24}, 5},
		{arena.Coords{Row: 14, Col: 24}, 6}, {arena.Coords{Row: 11, Col: 27}, 8}, {arena.Coords{Row: 13, Col: 27}, 1},
		{arena.Coords{Row: 16, Col: 20}, 7}, {arena.Coords{Row: 15, Col: 19}, 5}, {arena.Coords{Row: 6, Col: 24}, 8},
		{arena.Coords{Row: 10, Col: 20}, 1}, {arena.Coords{Row: 12, Col: 20}, 4}, {arena.Coords{Row: 14, Col: 20}, 3},
	}
	for _, f := range fields {
		setHex(f.pos, arena.TerrainField, f.res, nil)
	}

	// 14 own bees (mix of carrying, depositing, harvesting, and roaming).
	ownBees := []struct {
		pos       arena.Coords
		hasFlower bool
	}{
		{arena.Coords{Row: 12, Col: 18}, true},  // threatened deposit next to hive (12,16)
		{arena.Coords{Row: 11, Col: 15}, true},  // safe deposit next to hive (12,16)
		{arena.Coords{Row: 10, Col: 22}, true},  // deposit next to forward hive (9,21)
		{arena.Coords{Row: 12, Col: 22}, true},  // carrying in transit
		{arena.Coords{Row: 13, Col: 21}, true},  // carrying in transit
		{arena.Coords{Row: 11, Col: 19}, true},  // carrying in transit
		{arena.Coords{Row: 12, Col: 20}, false}, // on field
		{arena.Coords{Row: 10, Col: 14}, false}, // on field
		{arena.Coords{Row: 9, Col: 23}, false},  // near forward hive
		{arena.Coords{Row: 11, Col: 23}, false}, // mid contested
		{arena.Coords{Row: 13, Col: 23}, false}, // mid contested
		{arena.Coords{Row: 14, Col: 18}, false}, // corridor
		{arena.Coords{Row: 14, Col: 16}, false}, // corridor
		{arena.Coords{Row: 8, Col: 20}, false},  // scout/harvester
	}
	for _, ob := range ownBees {
		cur := hexes[ob.pos]
		terrain := arena.TerrainEmpty
		res := uint(0)
		if cur != nil && cur.Terrain == arena.TerrainField {
			terrain = cur.Terrain
			res = cur.Resources
		}
		setHex(ob.pos, terrain, res, &arena.Entity{Type: arena.EntityBee, Player: 0, HasFlower: ob.hasFlower})
	}

	// 10 enemy bees (mix of carrying and empty across players 1..3).
	enemyBees := []struct {
		pos       arena.Coords
		player    int
		hasFlower bool
	}{
		{arena.Coords{Row: 12, Col: 26}, 1, true},
		{arena.Coords{Row: 11, Col: 25}, 1, true},
		{arena.Coords{Row: 13, Col: 25}, 2, true},
		{arena.Coords{Row: 11, Col: 17}, 1, false}, // threatens own carrier at (12,18)
		{arena.Coords{Row: 10, Col: 24}, 2, false}, // on field
		{arena.Coords{Row: 14, Col: 24}, 3, false}, // on field
		{arena.Coords{Row: 12, Col: 28}, 1, true},
		{arena.Coords{Row: 14, Col: 26}, 2, false},
		{arena.Coords{Row: 9, Col: 25}, 3, true},
		{arena.Coords{Row: 15, Col: 23}, 3, false},
	}
	for _, eb := range enemyBees {
		cur := hexes[eb.pos]
		terrain := arena.TerrainEmpty
		res := uint(0)
		if cur != nil && cur.Terrain == arena.TerrainField {
			terrain = cur.Terrain
			res = cur.Resources
		}
		setHex(eb.pos, terrain, res, &arena.Entity{Type: arena.EntityBee, Player: eb.player, HasFlower: eb.hasFlower})
	}

	// 5 enemy walls along contested mid-map lanes.
	enemyWalls := []arena.Coords{
		{Row: 11, Col: 21}, {Row: 13, Col: 19}, {Row: 10, Col: 26}, {Row: 14, Col: 22}, {Row: 12, Col: 30},
	}
	for _, w := range enemyWalls {
		if hexes[w] != nil && hexes[w].Entity == nil {
			setHex(w, arena.TerrainEmpty, 0, &arena.Entity{Type: arena.EntityWall, Player: 1})
		}
	}

	return &arena.GameState{
		NumPlayers:      4,
		Turn:            250,
		Rules:           defaultTestRules(),
		PlayerResources: []uint{18, 0, 0, 0},
		Hexes:           hexes,
	}
}

func BenchmarkDecide(b *testing.B) {
	state := buildRealisticMidGameState()
	bot := New()
	ctx := context.Background()

	// Warm persistent mapMemory once so the benchmark measures steady-state mid-game turns.
	warm := bot.Decide(ctx, state, 0)
	if len(warm) == 0 {
		b.Fatalf("expected non-empty orders in mid-game benchmark state")
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		benchOrdersSink = bot.Decide(ctx, state, 0)
	}
}

func TestFriendlyWallPrisonBreakout(t *testing.T) {
	makeState := func(hasFlower bool, openExit bool) *arena.GameState {
		pocket := arena.Coords{Row: 6, Col: 12}
		hexes := map[arena.Coords]*arena.Hex{
			pocket:            {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0, HasFlower: hasFlower}},
			{Row: 6, Col: 16}: {Terrain: arena.TerrainEmpty},
			{Row: 6, Col: 18}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
			{Row: 8, Col: 18}: {Terrain: arena.TerrainField, Resources: 8},
		}
		for _, dir := range arena.AllDirections {
			n := pocket.Neighbour(dir)
			switch {
			case dir == arena.DirE:
				hexes[n] = &arena.Hex{Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityWall, Player: 0}}
			case openExit && dir == arena.DirW:
				hexes[n] = &arena.Hex{Terrain: arena.TerrainEmpty}
			default:
				hexes[n] = &arena.Hex{Terrain: arena.TerrainRock}
			}
		}
		return &arena.GameState{
			NumPlayers:      2,
			Turn:            10,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{0, 0},
			Hexes:           hexes,
		}
	}

	for _, hasFlower := range []bool{false, true} {
		label := "empty"
		if hasFlower {
			label = "carrying"
		}
		t.Run("BoxedInBreaksFriendlyWall_"+label, func(t *testing.T) {
			orders := New().Decide(context.Background(), makeState(hasFlower, false), 0)
			if len(orders) != 1 || orders[0].Type != arena.OrderAttack || orders[0].Direction != arena.DirE {
				t.Fatalf("expected ATTACK E to break out of friendly-wall prison, got %+v", orders)
			}
		})
	}

	t.Run("DoesNotAttackFriendlyWallWhenOpenMoveExists", func(t *testing.T) {
		orders := New().Decide(context.Background(), makeState(true, true), 0)
		for _, o := range orders {
			if o.Type == arena.OrderAttack && o.Direction == arena.DirE {
				t.Fatalf("must not attack friendly wall when a valid open neighbor exists: %+v", orders)
			}
		}
	})

	t.Run("DecideFastBreaksOutWhenBoxedIn", func(t *testing.T) {
		orders := New().DecideFast(makeState(true, false), 0)
		if len(orders) != 1 || orders[0].Type != arena.OrderAttack || orders[0].Direction != arena.DirE {
			t.Fatalf("DecideFast expected ATTACK E breakout when boxed in, got %+v", orders)
		}
	})
}

func TestBotV102MacroExpansionAndHiveRouting(t *testing.T) {
	t.Run("SpawnsPastOldTenBeeCapOnRichMultiHiveRegrowthMap", func(t *testing.T) {
		// 2P turn 140 (860 turns left), 2 hives, 10 existing bees, 28 active fields (rich ladder map),
		// and observed opponent macro swarm -> must keep spawning past the old v1.0.1 10-bee cap.
		hexes := map[arena.Coords]*arena.Hex{
			{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
			{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty}, // open spawn hex
			{Row: 8, Col: 18}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
			{Row: 8, Col: 20}: {Terrain: arena.TerrainEmpty}, // open spawn hex
		}
		bees := []arena.Coords{
			{Row: 4, Col: 8}, {Row: 3, Col: 9}, {Row: 5, Col: 9}, {Row: 3, Col: 11}, {Row: 5, Col: 11},
			{Row: 8, Col: 16}, {Row: 7, Col: 17}, {Row: 9, Col: 17}, {Row: 7, Col: 19}, {Row: 9, Col: 19},
		}
		for _, bp := range bees {
			hexes[bp] = &arena.Hex{Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}}
		}
		// Connect both hives and lay out 28 active fields with resources=4 (mid-game regrowth state).
		for r := 0; r <= 12; r++ {
			for c := 2; c <= 26; c++ {
				if ((r + c) & 1) != 0 {
					continue
				}
				p := arena.Coords{Row: r, Col: c}
				if _, exists := hexes[p]; !exists {
					hexes[p] = &arena.Hex{Terrain: arena.TerrainEmpty}
				}
			}
		}
		placed := 0
		for r := 1; r <= 11 && placed < 28; r += 2 {
			for c := 3; c <= 25 && placed < 28; c += 2 {
				p := arena.Coords{Row: r, Col: c}
				if hexes[p] != nil && hexes[p].Entity == nil && p != (arena.Coords{Row: 4, Col: 12}) && p != (arena.Coords{Row: 8, Col: 20}) {
					hexes[p] = &arena.Hex{Terrain: arena.TerrainField, Resources: 4}
					placed++
				}
			}
		}
		// Add 6 visible enemy bees to simulate an expanding opponent.
		for i := range 6 {
			p := arena.Coords{Row: 12, Col: 4 + i*2}
			hexes[p] = &arena.Hex{Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 1}}
		}

		state := &arena.GameState{
			NumPlayers:      2,
			Turn:            140,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{24, 24},
			Hexes:           hexes,
		}
		orders := New().Decide(context.Background(), state, 0)
		spawns := 0
		for _, o := range orders {
			if o.Type == arena.OrderSpawn {
				spawns++
			}
		}
		if spawns == 0 {
			t.Fatalf("expected SPAWN past 10 bees on rich 2-hive mid-game regrowth map, got orders=%+v", orders)
		}
	})

	t.Run("ActivelyRoutesBuilderToForwardHiveAnchorAndReservesHiveCost", func(t *testing.T) {
		// 2P turn 80: 1 hive at (4,4), 6 bees, 14 flowers (2 short of HiveCost=16),
		// and a rich 4-field remote cluster around TerrainEmpty (4,16) (depDist=5).
		// Bee at (4,14) should actively move E onto (4,16) AND hiveReserve must hold the 14 flowers
		// instead of spending 6 on a home-hive SPAWN.
		hexes := map[arena.Coords]*arena.Hex{
			{Row: 4, Col: 4}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
			{Row: 4, Col: 6}:  {Terrain: arena.TerrainEmpty}, // open spawn hex
			{Row: 3, Col: 5}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			{Row: 5, Col: 5}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			{Row: 4, Col: 2}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			{Row: 3, Col: 3}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			{Row: 5, Col: 3}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			{Row: 4, Col: 8}:  {Terrain: arena.TerrainEmpty},
			{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty},
			{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty},
			{Row: 4, Col: 14}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			{Row: 4, Col: 16}: {Terrain: arena.TerrainEmpty}, // ideal anchor hex (adjacent to all 4 remote fields)
			{Row: 3, Col: 15}: {Terrain: arena.TerrainEmpty},
			{Row: 5, Col: 15}: {Terrain: arena.TerrainEmpty},
			{Row: 3, Col: 17}: {Terrain: arena.TerrainField, Resources: 8},
			{Row: 5, Col: 17}: {Terrain: arena.TerrainField, Resources: 8},
			{Row: 4, Col: 18}: {Terrain: arena.TerrainField, Resources: 8},
			{Row: 2, Col: 16}: {Terrain: arena.TerrainField, Resources: 8},
			// Additional active mid-map fields so global supply supports a realistic early/mid-game horizon.
			{Row: 2, Col: 6}:  {Terrain: arena.TerrainField, Resources: 8},
			{Row: 6, Col: 6}:  {Terrain: arena.TerrainField, Resources: 8},
			{Row: 2, Col: 8}:  {Terrain: arena.TerrainField, Resources: 8},
			{Row: 6, Col: 8}:  {Terrain: arena.TerrainField, Resources: 8},
			{Row: 2, Col: 10}: {Terrain: arena.TerrainField, Resources: 8},
			{Row: 6, Col: 10}: {Terrain: arena.TerrainField, Resources: 8},
			{Row: 1, Col: 7}:  {Terrain: arena.TerrainField, Resources: 8},
			{Row: 7, Col: 7}:  {Terrain: arena.TerrainField, Resources: 8},
			{Row: 1, Col: 9}:  {Terrain: arena.TerrainField, Resources: 8},
			{Row: 7, Col: 9}:  {Terrain: arena.TerrainField, Resources: 8},
			{Row: 0, Col: 8}:  {Terrain: arena.TerrainField, Resources: 8},
			{Row: 8, Col: 8}:  {Terrain: arena.TerrainField, Resources: 8},
			{Row: 3, Col: 7}:  {Terrain: arena.TerrainEmpty},
			{Row: 5, Col: 7}:  {Terrain: arena.TerrainEmpty},
			{Row: 3, Col: 9}:  {Terrain: arena.TerrainEmpty},
			{Row: 5, Col: 9}:  {Terrain: arena.TerrainEmpty},
		}
		state := &arena.GameState{
			NumPlayers:      2,
			Turn:            80,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{14, 14},
			Hexes:           hexes,
		}
		orders := New().Decide(context.Background(), state, 0)
		for _, o := range orders {
			if o.Type == arena.OrderSpawn {
				t.Fatalf("expected hiveReserve to hold 14 flowers for upcoming forward BUILD_HIVE instead of spawning, got %+v", orders)
			}
		}
		var builderDest arena.Coords
		movedToAnchor := false
		for _, o := range orders {
			if o.Type == arena.OrderMove && o.Coords == (arena.Coords{Row: 4, Col: 14}) {
				dst := o.Coords.Neighbour(o.Direction)
				if dh := hexes[dst]; dh != nil && dh.Terrain == arena.TerrainEmpty && dst.Col > o.Coords.Col {
					movedToAnchor = true
					builderDest = dst
				}
			}
		}
		if !movedToAnchor {
			var descs []string
			for _, o := range orders {
				descs = append(descs, o.Coords.String()+":"+string(o.Type)+":"+string(o.Direction))
			}
			t.Fatalf("expected builder bee at (4,14) to move onto forward TerrainEmpty hive anchor, got %v", descs)
		}

		// Next turn: after arriving on builderDest with HiveCost=16 available, bot builds HIVE there.
		hexes[arena.Coords{Row: 4, Col: 14}].Entity = nil
		hexes[builderDest].Entity = &arena.Entity{Type: arena.EntityBee, Player: 0}
		state.Turn = 81
		state.PlayerResources[0] = 16
		nextOrders := New().Decide(context.Background(), state, 0)
		builtHive := false
		for _, o := range nextOrders {
			if o.Type == arena.OrderBuildHive && o.Coords == builderDest {
				builtHive = true
			}
		}
		if !builtHive {
			t.Fatalf("expected BUILD_HIVE at anchor %v on next turn with 16 flowers, got %+v", builderDest, nextOrders)
		}
	})
}

func TestBotV102EmptyEnemyCombatRestraint(t *testing.T) {
	t.Run("SkipsEmptyEnemyFieldBrawlWhenOtherOpenFieldNearby", func(t *testing.T) {
		// 2P: empty enemy on a field (4,14) at fieldDepDist=2, but open harvestable field exists at (4,10).
		// Bee at (4,12) should move W to harvest instead of wasting a turn in a 1-for-0.5 stun trade.
		state := &arena.GameState{
			NumPlayers:      2,
			Turn:            40,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{0, 0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 8}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 10}: {Terrain: arena.TerrainField, Resources: 6},
				{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 4, Col: 14}: {Terrain: arena.TerrainField, Resources: 5, Entity: &arena.Entity{Type: arena.EntityBee, Player: 1}},
			},
		}
		orders := New().Decide(context.Background(), state, 0)
		for _, o := range orders {
			if o.Type == arena.OrderAttack {
				t.Fatalf("expected empty bee to harvest open field instead of empty-enemy stun trade, got %+v", orders)
			}
		}
	})

	t.Run("DoesNotWasteProtectorOnAlreadyDepositingCarrier", func(t *testing.T) {
		// Friendly carrier at (4,10) is ALREADY adjacent to own hive (4,8) (round-0 deposit).
		// Empty enemy at (4,12) is adjacent to (4,10) and our empty bee at (3,11).
		// Our empty bee at (3,11) should move toward open field (2,10) instead of trading stuns.
		state := &arena.GameState{
			NumPlayers:      2,
			Turn:            40,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{0, 0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 8}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0, HasFlower: true}},
				{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 1}},
				{Row: 3, Col: 11}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 2, Col: 10}: {Terrain: arena.TerrainField, Resources: 8},
			},
		}
		orders := New().Decide(context.Background(), state, 0)
		for _, o := range orders {
			if o.Type == arena.OrderAttack && o.Coords == (arena.Coords{Row: 3, Col: 11}) {
				t.Fatalf("must not waste empty bee protecting a carrier already adjacent to hive, got %+v", orders)
			}
		}
	})
}

func TestBotV102ChainSafetyAndStunRisk(t *testing.T) {
	t.Run("FollowerDoesNotChainIntoThreatenedOrContestedLeaderHex", func(t *testing.T) {
		// Reproduces replays/1001.json T140-141 cascading ownUnit block:
		// Leader bee at (4,12) moves E into (4,14) which is contested by enemy bee at (4,16).
		// Follower bee at (4,10) also wants to head E toward field (4,18), and has open detour (3,11).
		// Follower must NOT chain into (4,12) (unreliableVacate); it should step NE to (3,11) instead.
		state := &arena.GameState{
			NumPlayers:      2,
			Turn:            60,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{0, 0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 6}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 8}:  {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 4, Col: 14}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 16}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 1}},
				{Row: 4, Col: 18}: {Terrain: arena.TerrainField, Resources: 8},
				{Row: 3, Col: 11}: {Terrain: arena.TerrainEmpty},
				{Row: 3, Col: 13}: {Terrain: arena.TerrainEmpty},
				{Row: 3, Col: 15}: {Terrain: arena.TerrainEmpty},
				{Row: 3, Col: 17}: {Terrain: arena.TerrainEmpty},
			},
		}
		orders := New().Decide(context.Background(), state, 0)
		for _, o := range orders {
			if o.Type == arena.OrderMove && o.Coords == (arena.Coords{Row: 4, Col: 10}) && o.Direction == arena.DirE {
				t.Fatalf("follower at (4,10) must not chain onto contested leader hex (4,12), got %+v", orders)
			}
		}
	})

	t.Run("ThreatenedCarrierEscapeMovePrecedesStealAttacks", func(t *testing.T) {
		// Carrying bee at (6,12) is adjacent to enemy (6,14) and must escape NW to (5,11) BEFORE
		// empty bee at (2,12) emits an ATTACK on carrying enemy at (2,14).
		state := &arena.GameState{
			NumPlayers:      2,
			Turn:            30,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{0, 0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 5, Col: 11}: {Terrain: arena.TerrainEmpty},
				{Row: 6, Col: 12}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0, HasFlower: true}},
				{Row: 6, Col: 14}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 1}},
				{Row: 2, Col: 12}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 2, Col: 14}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 1, HasFlower: true}},
			},
		}
		orders := New().Decide(context.Background(), state, 0)
		escapeIdx, attackIdx := -1, -1
		for i, o := range orders {
			if o.Type == arena.OrderMove && o.Coords == (arena.Coords{Row: 6, Col: 12}) {
				escapeIdx = i
			}
			if o.Type == arena.OrderAttack && o.Coords == (arena.Coords{Row: 2, Col: 12}) {
				attackIdx = i
			}
		}
		if escapeIdx < 0 || attackIdx < 0 || escapeIdx >= attackIdx {
			t.Fatalf("expected threatened carrier escape MOVE (idx=%d) before ATTACK (idx=%d) in %+v", escapeIdx, attackIdx, orders)
		}
	})

	t.Run("CarryingBeeTakesOneStepDetourAroundEmptyEnemy", func(t *testing.T) {
		// Carrying bee at (4,14) heading W to hive (4,8): direct hex (4,12) is adjacent to empty
		// enemy at (5,13) (distToDeposit=1), while safe hex (3,13) is 1 step farther (distToDeposit=2)
		// or equal safe route. Verify the -48*stunChance (-24) penalty prefers safe detour over enemy-adjacent hex.
		state := &arena.GameState{
			NumPlayers:      2,
			Turn:            30,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{0, 0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 8}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty}, // adjacent to enemy (5,13)
				{Row: 5, Col: 13}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 1}},
				{Row: 4, Col: 14}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0, HasFlower: true}},
				{Row: 3, Col: 13}: {Terrain: arena.TerrainEmpty}, // safe hex
				{Row: 3, Col: 11}: {Terrain: arena.TerrainEmpty},
				{Row: 3, Col: 9}:  {Terrain: arena.TerrainEmpty},
			},
		}
		orders := New().Decide(context.Background(), state, 0)
		if len(orders) != 1 || orders[0].Type != arena.OrderMove || orders[0].Direction != arena.DirNW {
			t.Fatalf("expected carrying bee to detour NW onto safe (3,13) avoiding empty enemy at (5,13), got %+v", orders)
		}
	})
}

func TestBotV102PreEmissionValidatorAndWhiffGating(t *testing.T) {
	t.Run("ValidatorStripsInvalidTargetsCollisionsDuplicatesAndOrphanedSpawnFollowUps", func(t *testing.T) {
		state := &arena.GameState{
			NumPlayers:      2,
			Turn:            20,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{6, 0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty}, // open spawn dest
				{Row: 4, Col: 14}: {Terrain: arena.TerrainEmpty}, // empty hex
				{Row: 4, Col: 8}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 3, Col: 9}:  {Terrain: arena.TerrainField, Resources: 4, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			},
		}

		cands := []*arena.Order{
			// 1. Invalid ATTACK onto empty hex (4,14) -> must be stripped
			{Type: arena.OrderAttack, Player: 0, Coords: arena.Coords{Row: 4, Col: 8}, Direction: arena.DirE},
			// 2. Invalid BUILD_HIVE on TerrainField -> must be stripped
			{Type: arena.OrderBuildHive, Player: 0, Coords: arena.Coords{Row: 3, Col: 9}},
			// 3. Valid MOVE (4,8) -> (4,6)? No, (4,6) OOB -> must be stripped
			{Type: arena.OrderMove, Player: 0, Coords: arena.Coords{Row: 4, Col: 8}, Direction: arena.DirW},
			// 4. Valid FORAGE at (3,9) -> accepted
			{Type: arena.OrderForage, Player: 0, Coords: arena.Coords{Row: 3, Col: 9}},
			// 5. Duplicate action for (3,9) -> must be stripped
			{Type: arena.OrderMove, Player: 0, Coords: arena.Coords{Row: 3, Col: 9}, Direction: arena.DirSE},
			// 6. Valid SPAWN onto (4,12) -> accepted (spends 6 flowers)
			{Type: arena.OrderSpawn, Player: 0, Coords: arena.Coords{Row: 4, Col: 10}, Direction: arena.DirE},
			// 7. Valid same-turn MOVE of spawned bee (4,12) -> (4,14) -> accepted
			{Type: arena.OrderMove, Player: 0, Coords: arena.Coords{Row: 4, Col: 12}, Direction: arena.DirE},
			// 8. Second SPAWN with 0 flowers left -> must be stripped
			{Type: arena.OrderSpawn, Player: 0, Coords: arena.Coords{Row: 4, Col: 10}, Direction: arena.DirW},
		}

		got := validateAndFinalizeOrders(state, 0, cands, 16)
		if len(got) != 3 {
			t.Fatalf("expected exactly 3 valid orders (FORAGE, SPAWN, spawned MOVE), got %d: %+v", len(got), got)
		}
		if got[0].Type != arena.OrderForage || got[1].Type != arena.OrderSpawn || got[2].Type != arena.OrderMove {
			t.Fatalf("unexpected validated sequence: %+v", got)
		}

		// Verify orphaned SPAWN follow-up is stripped if SPAWN itself cannot be executed (flowers=0).
		state.PlayerResources[0] = 0
		gotNoFunds := validateAndFinalizeOrders(state, 0, []*arena.Order{
			{Type: arena.OrderSpawn, Player: 0, Coords: arena.Coords{Row: 4, Col: 10}, Direction: arena.DirE},
			{Type: arena.OrderMove, Player: 0, Coords: arena.Coords{Row: 4, Col: 12}, Direction: arena.DirE},
		}, 16)
		if len(gotNoFunds) != 0 {
			t.Fatalf("expected 0 orders when unfunded SPAWN is dropped (no orphaned follow-up), got %+v", gotNoFunds)
		}
	})

	t.Run("PrefersGuaranteedLocalForageOverMobileCarrierWhiff", func(t *testing.T) {
		// Bee standing on a harvestable field (4,12) adjacent to a mobile carrying enemy at (4,14)
		// that has 5 open escape exits (NOT adjacent to an enemy hive).
		// With stronger whiff discounting, guaranteed local FORAGE should beat a high-whiff ATTACK.
		state := &arena.GameState{
			NumPlayers:      2,
			Turn:            30,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{0, 0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 12}: {Terrain: arena.TerrainField, Resources: 6, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 4, Col: 14}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 1, HasFlower: true}},
				{Row: 3, Col: 13}: {Terrain: arena.TerrainEmpty},
				{Row: 5, Col: 13}: {Terrain: arena.TerrainEmpty},
				{Row: 3, Col: 15}: {Terrain: arena.TerrainEmpty},
				{Row: 5, Col: 15}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 16}: {Terrain: arena.TerrainEmpty},
			},
		}
		orders := New().Decide(context.Background(), state, 0)
		if len(orders) != 1 || orders[0].Type != arena.OrderForage {
			t.Fatalf("expected guaranteed local FORAGE over high-whiff ATTACK on 5-exit mobile carrier, got %+v", orders)
		}
	})
}

func TestBotV103RegrowthPreservationAndGuarding(t *testing.T) {
	t.Run("DeniesDeepEnemyHomeSeedWhilePreservingOwnSeed", func(t *testing.T) {
		// Own hive at (4,0); bee on deep enemy-home 1-flower seed at (4,14) (depDist=6 >= 5, distToEnemyHive=1 <= 2)
		// should deny/harvest the enemy's backyard seed even at turn 100.
		hexes := map[arena.Coords]*arena.Hex{
			{Row: 4, Col: 0}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
		}
		for col := 2; col <= 12; col += 2 {
			hexes[arena.Coords{Row: 4, Col: col}] = &arena.Hex{Terrain: arena.TerrainEmpty}
		}
		hexes[arena.Coords{Row: 4, Col: 14}] = &arena.Hex{
			Terrain:   arena.TerrainField,
			Resources: 1,
			Entity:    &arena.Entity{Type: arena.EntityBee, Player: 0},
		}
		hexes[arena.Coords{Row: 4, Col: 16}] = &arena.Hex{
			Terrain: arena.TerrainEmpty,
			Entity:  &arena.Entity{Type: arena.EntityHive, Player: 1},
		}
		state := &arena.GameState{
			NumPlayers:      2,
			Turn:            100,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{0, 0},
			Hexes:           hexes,
		}
		orders := New().Decide(context.Background(), state, 0)
		if len(orders) != 1 || orders[0].Type != arena.OrderForage || orders[0].Coords != (arena.Coords{Row: 4, Col: 14}) {
			t.Fatalf("expected FORAGE denying deep enemy-home 1-flower seed, got %+v", orders)
		}
	})

	t.Run("CampsOnHomeSeedWhenRegrowthImminent", func(t *testing.T) {
		// Turn 37 (turnsUntilNextRegrow=3 <= 4): bee standing on own 1-flower seed (4,12) next to hive (4,10)
		// should stay camped for imminent regrowth instead of walking away to a distant field at (4,20).
		state := &arena.GameState{
			NumPlayers:      2,
			Turn:            37,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{0, 0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 12}: {Terrain: arena.TerrainField, Resources: 1, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 4, Col: 14}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 16}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 18}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 20}: {Terrain: arena.TerrainField, Resources: 6},
			},
		}
		orders := New().Decide(context.Background(), state, 0)
		if len(orders) != 0 {
			t.Fatalf("expected bee to remain camped on near-hive seed 3 turns before regrowth, got %+v", orders)
		}
	})

	t.Run("AdaptsToScorchedEarthLobbyOnContestedMidMapSeed", func(t *testing.T) {
		// 2P turn 150 with 5 observed dead fields (0 resources) and 3 alive fields (survivalRatio=3/8 < 0.85):
		// scorched-earth regime detected! Bee on contested mid-map 1-flower field (4,10) (depDist=4 >= 3)
		// with empty enemy at (4,14) (d=2) must harvest instead of donating the seed to the seed-killer.
		state := &arena.GameState{
			NumPlayers:      2,
			Turn:            150,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{0, 0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 0}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 2}:  {Terrain: arena.TerrainField, Resources: 0},
				{Row: 4, Col: 4}:  {Terrain: arena.TerrainField, Resources: 0},
				{Row: 4, Col: 6}:  {Terrain: arena.TerrainField, Resources: 0},
				{Row: 4, Col: 8}:  {Terrain: arena.TerrainField, Resources: 0},
				{Row: 3, Col: 5}:  {Terrain: arena.TerrainField, Resources: 0},
				{Row: 3, Col: 3}:  {Terrain: arena.TerrainField, Resources: 3},
				{Row: 5, Col: 3}:  {Terrain: arena.TerrainField, Resources: 3},
				{Row: 4, Col: 10}: {Terrain: arena.TerrainField, Resources: 1, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 14}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 1}},
			},
		}
		orders := New().Decide(context.Background(), state, 0)
		if len(orders) != 1 || orders[0].Type != arena.OrderForage || orders[0].Coords != (arena.Coords{Row: 4, Col: 10}) {
			t.Fatalf("expected scorched-earth adaptive FORAGE on contested mid-map seed, got %+v", orders)
		}
	})
}

func TestBotV103AdaptiveMacroAndCombatDiscipline(t *testing.T) {
	t.Run("RampsPastEightBeesOnOneHiveOnRichMap", func(t *testing.T) {
		// Rich 2P map (26 active fields, fieldsPerPlayer=13 >= 10), 1 hive, 9 bees, turn 90:
		// must NOT stall at the old 1-hive 8-bee cap; must spawn bee #10.
		hexes := map[arena.Coords]*arena.Hex{
			{Row: 6, Col: 12}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
			{Row: 6, Col: 14}: {Terrain: arena.TerrainEmpty}, // open spawn hex
		}
		for r := 0; r <= 12; r++ {
			for c := 2; c <= 26; c++ {
				if ((r + c) & 1) != 0 {
					continue
				}
				p := arena.Coords{Row: r, Col: c}
				if _, ok := hexes[p]; !ok {
					hexes[p] = &arena.Hex{Terrain: arena.TerrainEmpty}
				}
			}
		}
		bees := []arena.Coords{
			{Row: 6, Col: 8}, {Row: 4, Col: 8}, {Row: 8, Col: 8},
			{Row: 4, Col: 16}, {Row: 8, Col: 16}, {Row: 6, Col: 18},
			{Row: 2, Col: 12}, {Row: 10, Col: 12}, {Row: 6, Col: 4},
		}
		for _, bp := range bees {
			hexes[bp].Entity = &arena.Entity{Type: arena.EntityBee, Player: 0}
		}
		placed := 0
		for r := 1; r <= 11 && placed < 26; r += 2 {
			for c := 3; c <= 25 && placed < 26; c += 2 {
				p := arena.Coords{Row: r, Col: c}
				if hexes[p] != nil && hexes[p].Entity == nil && p != (arena.Coords{Row: 6, Col: 14}) {
					hexes[p] = &arena.Hex{Terrain: arena.TerrainField, Resources: 6}
					placed++
				}
			}
		}
		rules := defaultTestRules()
		rules.HiveCost = 0 // isolate 1-hive bee-cap scaling from forward hive reservation
		state := &arena.GameState{
			NumPlayers:      2,
			Turn:            90,
			Rules:           rules,
			PlayerResources: []uint{8, 8},
			Hexes:           hexes,
		}
		orders := New().Decide(context.Background(), state, 0)
		hasSpawn := false
		for _, o := range orders {
			if o.Type == arena.OrderSpawn {
				hasSpawn = true
			}
		}
		if !hasSpawn {
			t.Fatalf("expected 1-hive SPAWN past 8 bees on rich 26-field 2P map, got %+v", orders)
		}
	})

	t.Run("DoesNotWasteAttacksOnEnemyCampedOnOneFlowerSeedWhenOtherFieldsOpen", func(t *testing.T) {
		// Reproduces 1522.json wasted empty-enemy attacks: enemy empty bee is sitting on a
		// 1-flower seed (4,14) near our hive, while an open harvestable field exists at (4,6).
		// Our empty bee at (4,12) should move toward the open field instead of endlessly attacking (4,14).
		state := &arena.GameState{
			NumPlayers:      2,
			Turn:            200,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{0, 0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 6}:  {Terrain: arena.TerrainField, Resources: 6},
				{Row: 4, Col: 8}:  {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 3, Col: 9}:  {Terrain: arena.TerrainEmpty},
				{Row: 3, Col: 11}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 4, Col: 14}: {Terrain: arena.TerrainField, Resources: 1, Entity: &arena.Entity{Type: arena.EntityBee, Player: 1}},
			},
		}
		orders := New().Decide(context.Background(), state, 0)
		for _, o := range orders {
			if o.Type == arena.OrderAttack {
				t.Fatalf("must not waste turns attacking empty enemy camped on 1-flower seed when open field exists, got %+v", orders)
			}
		}
	})

	t.Run("DynamicDetourRoutesCarrierAroundStationaryWallBashingBlocker", func(t *testing.T) {
		// Reproduces 1536.json T113-T117: carrying bee at (4,12) wants to reach hive (4,16).
		// Direct entrance (4,14) is occupied by a stationary friendly bee (foraging/wall-bashing),
		// and a 4-step northern bypass exists via (3,11)->(2,12)->(2,14)->(3,15) (adjacent to hive).
		// With softCost=10 > 4-step bypass, the carrier must actively detour instead of idling.
		state := &arena.GameState{
			NumPlayers:      2,
			Turn:            115,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{0, 0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 16}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				// Stationary friendly bee at (4,14) depositing a flower -> cannot yield this turn.
				{Row: 4, Col: 14}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0, HasFlower: true}},
				// Carrying bee at (4,12) blocked on direct E route; NE=(3,13) is enemy wall.
				{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0, HasFlower: true}},
				{Row: 3, Col: 13}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityWall, Player: 1}},
				// Northern bypass around wall and stationary bee to deposit hex (3,15):
				{Row: 3, Col: 11}: {Terrain: arena.TerrainEmpty},
				{Row: 2, Col: 12}: {Terrain: arena.TerrainEmpty},
				{Row: 2, Col: 14}: {Terrain: arena.TerrainEmpty},
				{Row: 3, Col: 15}: {Terrain: arena.TerrainEmpty},
			},
		}
		orders := New().Decide(context.Background(), state, 0)
		movedCarrier := false
		for _, o := range orders {
			if o.Type == arena.OrderMove && o.Coords == (arena.Coords{Row: 4, Col: 12}) && o.Direction == arena.DirNW {
				movedCarrier = true
			}
		}
		if !movedCarrier {
			t.Fatalf("expected carrying bee at (4,12) to detour NW around stationary blocker & wall, got %+v", orders)
		}
	})
}

func TestBotV104TwoPlayerAndMultiPlayerPolicy(t *testing.T) {
	t.Run("ReservesHiveCostAtSixFlowersWithoutChickenAndEggDeadlock", func(t *testing.T) {
		// Reproduces the v1.0.3 chicken-and-egg hive-reserve stall: 2P turn 45, 1 hive at (4,4),
		// 5 bees, and 6 flowers (exact BeeCost, previously < HiveCost-6 so hiveReserve never fired
		// and BeeCost spawns repeatedly drained the bank back to 0).
		// With a profitable forward cluster around (4,16), the bot must reserve the 6 flowers
		// toward Hive #2 (0 SPAWN) while keeping bees harvesting (builder dispatched only near HiveCost).
		hexes := map[arena.Coords]*arena.Hex{
			{Row: 4, Col: 4}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
			{Row: 4, Col: 6}:  {Terrain: arena.TerrainEmpty}, // open spawn hex
			{Row: 3, Col: 5}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			{Row: 5, Col: 5}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			{Row: 4, Col: 2}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			{Row: 3, Col: 3}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			{Row: 4, Col: 14}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			{Row: 4, Col: 8}:  {Terrain: arena.TerrainEmpty},
			{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty},
			{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty},
			{Row: 4, Col: 16}: {Terrain: arena.TerrainEmpty}, // ideal anchor hex
			{Row: 3, Col: 15}: {Terrain: arena.TerrainEmpty},
			{Row: 5, Col: 15}: {Terrain: arena.TerrainEmpty},
			{Row: 3, Col: 17}: {Terrain: arena.TerrainField, Resources: 8},
			{Row: 5, Col: 17}: {Terrain: arena.TerrainField, Resources: 8},
			{Row: 4, Col: 18}: {Terrain: arena.TerrainField, Resources: 8},
			{Row: 2, Col: 16}: {Terrain: arena.TerrainField, Resources: 8},
			{Row: 2, Col: 6}:  {Terrain: arena.TerrainField, Resources: 8},
			{Row: 6, Col: 6}:  {Terrain: arena.TerrainField, Resources: 8},
			{Row: 2, Col: 8}:  {Terrain: arena.TerrainField, Resources: 8},
			{Row: 6, Col: 8}:  {Terrain: arena.TerrainField, Resources: 8},
			{Row: 2, Col: 10}: {Terrain: arena.TerrainField, Resources: 8},
			{Row: 6, Col: 10}: {Terrain: arena.TerrainField, Resources: 8},
			{Row: 3, Col: 7}:  {Terrain: arena.TerrainEmpty},
			{Row: 5, Col: 7}:  {Terrain: arena.TerrainEmpty},
			{Row: 3, Col: 9}:  {Terrain: arena.TerrainEmpty},
			{Row: 5, Col: 9}:  {Terrain: arena.TerrainEmpty},
		}
		state := &arena.GameState{
			NumPlayers:      2,
			Turn:            45,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{6, 6},
			Hexes:           hexes,
		}
		orders := New().Decide(context.Background(), state, 0)
		for _, o := range orders {
			if o.Type == arena.OrderSpawn {
				t.Fatalf("expected hiveReserve to hold 6 flowers toward forward Hive #2 instead of spawning, got %+v", orders)
			}
		}
	})

	t.Run("DoesNotFreezeSpawningOnMedium26FieldRegrowthMap", func(t *testing.T) {
		// Reproduces replays/2051.json T150: 2P, 2 hives, 6 bees, 15 known alive 1-flower regrowth
		// fields (fieldsPerPlayer=7.5 < 10, currentSupply=15 < 24, 0 frontiers) with 850 turns left
		// and 49 flowers banked. Must keep spawning past 6 bees instead of freezing forever.
		hexes := make(map[arena.Coords]*arena.Hex)
		for r := 0; r <= 8; r++ {
			for c := 0; c <= 16; c++ {
				if ((r + c) & 1) != 0 {
					continue
				}
				hexes[arena.Coords{Row: r, Col: c}] = &arena.Hex{Terrain: arena.TerrainEmpty}
			}
		}
		hexes[arena.Coords{Row: 2, Col: 4}].Entity = &arena.Entity{Type: arena.EntityHive, Player: 0}
		hexes[arena.Coords{Row: 6, Col: 12}].Entity = &arena.Entity{Type: arena.EntityHive, Player: 0}
		bees := []arena.Coords{
			{Row: 2, Col: 2}, {Row: 1, Col: 3}, {Row: 3, Col: 3},
			{Row: 6, Col: 10}, {Row: 5, Col: 11}, {Row: 7, Col: 11},
		}
		for _, bp := range bees {
			hexes[bp].Entity = &arena.Entity{Type: arena.EntityBee, Player: 0}
		}
		placed := 0
		for r := 0; r <= 8 && placed < 15; r++ {
			for c := 0; c <= 16 && placed < 15; c += 2 {
				col := c
				if ((r + col) & 1) != 0 {
					col++
				}
				p := arena.Coords{Row: r, Col: col}
				h := hexes[p]
				if h != nil && h.Entity == nil && p != (arena.Coords{Row: 2, Col: 6}) && p != (arena.Coords{Row: 6, Col: 14}) {
					h.Terrain = arena.TerrainField
					h.Resources = 1
					placed++
				}
			}
		}
		state := &arena.GameState{
			NumPlayers:      2,
			Turn:            150,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{49, 49},
			Hexes:           hexes,
		}
		orders := New().Decide(context.Background(), state, 0)
		spawns := 0
		for _, o := range orders {
			if o.Type == arena.OrderSpawn {
				spawns++
			}
		}
		if spawns == 0 {
			t.Fatalf("expected SPAWN past 6 bees on 15-alive-field 2P regrowth map with 850 turns left, got %+v", orders)
		}
	})

	t.Run("Asymmetric2PSeedWarfareDeniesEnemySeedWithoutSelfSabotage", func(t *testing.T) {
		// 2P turn 180: own hive at (4,0), enemy hive at (4,18).
		// 5 dead fields on enemy side (which we denied) must NOT trigger isEnemyScorchedEarth
		// or self-sabotage on our own home seed at (4,6) (dOwn=3 < dOpp=6).
		// Meanwhile, our bee on an enemy-territory 1-flower seed at (4,12) (dOpp=3 < dOwn=6)
		// must actively deny/harvest it.
		hexes := map[arena.Coords]*arena.Hex{
			{Row: 4, Col: 0}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
			{Row: 4, Col: 2}:  {Terrain: arena.TerrainEmpty},
			{Row: 4, Col: 4}:  {Terrain: arena.TerrainEmpty},
			{Row: 4, Col: 6}:  {Terrain: arena.TerrainField, Resources: 1, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			{Row: 4, Col: 8}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 1}},
			{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty},
			{Row: 4, Col: 12}: {Terrain: arena.TerrainField, Resources: 1, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			{Row: 4, Col: 14}: {Terrain: arena.TerrainField, Resources: 0},
			{Row: 4, Col: 16}: {Terrain: arena.TerrainField, Resources: 0},
			{Row: 3, Col: 15}: {Terrain: arena.TerrainField, Resources: 0},
			{Row: 5, Col: 15}: {Terrain: arena.TerrainField, Resources: 0},
			{Row: 3, Col: 17}: {Terrain: arena.TerrainField, Resources: 0},
			{Row: 4, Col: 18}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 1}},
			{Row: 3, Col: 3}:  {Terrain: arena.TerrainField, Resources: 1},
			{Row: 5, Col: 3}:  {Terrain: arena.TerrainField, Resources: 1},
		}
		state := &arena.GameState{
			NumPlayers:      2,
			Turn:            180,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{0, 0},
			Hexes:           hexes,
		}
		orders := New().Decide(context.Background(), state, 0)
		foragedEnemySeed := false
		foragedOwnSeed := false
		for _, o := range orders {
			if o.Type == arena.OrderForage && o.Coords == (arena.Coords{Row: 4, Col: 12}) {
				foragedEnemySeed = true
			}
			if o.Type == arena.OrderForage && o.Coords == (arena.Coords{Row: 4, Col: 6}) {
				foragedOwnSeed = true
			}
		}
		if !foragedEnemySeed {
			t.Fatalf("expected 2P bee at (4,12) to deny enemy-territory 1-flower seed (dOpp=3 < dOwn=6), got %+v", orders)
		}
		if foragedOwnSeed {
			t.Fatalf("must NOT self-sabotage own-territory seed at (4,6) because of enemy-side dead fields, got %+v", orders)
		}
	})

	t.Run("CampedIdleBeeHarassesAdjacentEnemyForFree", func(t *testing.T) {
		// Turn 38 (2 turns before regrowth): bee camped on own 1-flower seed (4,12) next to hive (4,10),
		// with an empty enemy bee adjacent at (4,14) and no other open fields.
		// The camped bee stays on (4,12) and uses its otherwise-idle turn to ATTACK (4,14).
		state := &arena.GameState{
			NumPlayers:      2,
			Turn:            38,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{0, 0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 12}: {Terrain: arena.TerrainField, Resources: 1, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 4, Col: 14}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 1}},
			},
		}
		orders := New().Decide(context.Background(), state, 0)
		if len(orders) != 1 || orders[0].Type != arena.OrderAttack || orders[0].Coords != (arena.Coords{Row: 4, Col: 12}) || orders[0].Direction != arena.DirE {
			t.Fatalf("expected camped bee on (4,12) to emit zero-cost ATTACK E against adjacent enemy, got %+v", orders)
		}
	})

	t.Run("PlayerCountPolicyDifferentiates2PZeroSumFromFFADiscipline", func(t *testing.T) {
		p2 := policyForGame(2)
		p3 := policyForGame(3)
		p4 := policyForGame(4)
		if !p2.is2P || p2.isFFA {
			t.Fatalf("expected 2P policy is2P=true isFFA=false, got %+v", p2)
		}
		if !p3.isFFA || !p4.isFFA {
			t.Fatalf("expected 3P/4P+ policies isFFA=true, got p3=%+v p4=%+v", p3, p4)
		}
		if p2.interceptMaxChase <= p3.interceptMaxChase || p2.interceptMaxHome <= p3.interceptMaxHome {
			t.Fatalf("expected 2P zero-sum intercept bounds wider than FFA: p2=%+v p3=%+v", p2, p3)
		}
		if p2.enemySeedDenyMaxOppDist <= p3.enemySeedDenyMaxOppDist {
			t.Fatalf("expected 2P enemy-seed denial radius wider than FFA: p2=%+v p3=%+v", p2, p3)
		}
		if p4.hardBeeCap >= p2.hardBeeCap {
			t.Fatalf("expected crowded 4P+ hardBeeCap leaner than 2P: p2=%d p4=%d", p2.hardBeeCap, p4.hardBeeCap)
		}
	})
}

func TestBotV105SeedGuardStunLockAndFFAMacro(t *testing.T) {
	t.Run("FFABeeLeavesOneFlowerSeedToHarvestOpenFieldInsteadOfStunLocking", func(t *testing.T) {
		// 4P Turn 105 (35 turns until regrowth): our empty bee stands on a 1-flower seed (4,12)
		// adjacent to our hive (4,10) with an empty enemy adjacent at (4,14), while an open
		// rich field (6 flowers) sits right nearby at (3,11). In FFA, the bee must NOT lock
		// onto seed-guarding / mutual stun-locking against the empty enemy; it must move to harvest.
		state := &arena.GameState{
			NumPlayers:      4,
			Turn:            105,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{0, 0, 0, 0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 12}: {Terrain: arena.TerrainField, Resources: 1, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 4, Col: 14}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 1}},
				{Row: 3, Col: 11}: {Terrain: arena.TerrainField, Resources: 6},
				{Row: 5, Col: 11}: {Terrain: arena.TerrainEmpty},
			},
		}
		orders := New().Decide(context.Background(), state, 0)
		if len(orders) != 1 || orders[0].Type != arena.OrderMove || orders[0].Coords != (arena.Coords{Row: 4, Col: 12}) || orders[0].Direction != arena.DirNW {
			t.Fatalf("expected FFA bee to leave non-imminent 1-flower seed and MOVE NW to open rich field (3,11), got %+v", orders)
		}
	})

	t.Run("EmptyBeePrefersOpenFieldOverEnemyOccupiedField", func(t *testing.T) {
		// 4P Turn 60: empty bee at (4,12) has two equidistant fields:
		// (3,11) occupied by an enemy bee and (5,11) completely open.
		// Must choose the open field (5,11) instead of stalling/brawling at the enemy-occupied field.
		state := &arena.GameState{
			NumPlayers:      4,
			Turn:            60,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{0, 0, 0, 0},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 3, Col: 11}: {Terrain: arena.TerrainField, Resources: 6, Entity: &arena.Entity{Type: arena.EntityBee, Player: 1}},
				{Row: 5, Col: 11}: {Terrain: arena.TerrainField, Resources: 6},
			},
		}
		orders := New().Decide(context.Background(), state, 0)
		if len(orders) != 1 || orders[0].Type != arena.OrderMove || orders[0].Coords != (arena.Coords{Row: 4, Col: 12}) || orders[0].Direction != arena.DirSW {
			t.Fatalf("expected empty bee to move SW onto open field (5,11) rather than contest enemy-occupied (3,11), got %+v", orders)
		}
	})

	t.Run("FourPlayerRegrowthMapKeepsScalingPastSixBees", func(t *testing.T) {
		// 4P Turn 180: 2 hives, 8 bees, 28 alive 1-flower regrowth fields (high survival, 0 dead),
		// 820 turns remaining, 50 flowers banked. Must recognize long regrowth horizon in 4P+ and spawn.
		hexes := make(map[arena.Coords]*arena.Hex)
		for r := 0; r <= 10; r++ {
			for c := 0; c <= 20; c++ {
				if ((r + c) & 1) != 0 {
					continue
				}
				hexes[arena.Coords{Row: r, Col: c}] = &arena.Hex{Terrain: arena.TerrainEmpty}
			}
		}
		hexes[arena.Coords{Row: 2, Col: 4}].Entity = &arena.Entity{Type: arena.EntityHive, Player: 0}
		hexes[arena.Coords{Row: 8, Col: 14}].Entity = &arena.Entity{Type: arena.EntityHive, Player: 0}
		bees := []arena.Coords{
			{Row: 2, Col: 2}, {Row: 1, Col: 3}, {Row: 3, Col: 3}, {Row: 1, Col: 5},
			{Row: 8, Col: 12}, {Row: 7, Col: 13}, {Row: 9, Col: 13}, {Row: 7, Col: 15},
		}
		for _, bp := range bees {
			hexes[bp].Entity = &arena.Entity{Type: arena.EntityBee, Player: 0}
		}
		placed := 0
		for r := 0; r <= 10 && placed < 28; r++ {
			for c := 0; c <= 20 && placed < 28; c += 2 {
				col := c
				if ((r + col) & 1) != 0 {
					col++
				}
				p := arena.Coords{Row: r, Col: col}
				h := hexes[p]
				if h != nil && h.Entity == nil && p != (arena.Coords{Row: 2, Col: 6}) && p != (arena.Coords{Row: 8, Col: 16}) {
					h.Terrain = arena.TerrainField
					h.Resources = 1
					placed++
				}
			}
		}
		state := &arena.GameState{
			NumPlayers:      4,
			Turn:            180,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{50, 50, 50, 50},
			Hexes:           hexes,
		}
		orders := New().Decide(context.Background(), state, 0)
		spawns := 0
		for _, o := range orders {
			if o.Type == arena.OrderSpawn {
				spawns++
			}
		}
		if spawns == 0 {
			t.Fatalf("expected 4P regrowth map at Turn 180 with 28 alive fields to keep spawning past 8 bees, got %+v", orders)
		}
	})
}

func TestBotV106HiveSiegeAntiStallAndModeScaling(t *testing.T) {
	t.Run("2PCarryingBeeBreaksEnemyWallInThreeWallThreeBeeHiveSiege", func(t *testing.T) {
		// Reproduces the heibote64053 2P hive blockade: our hive at (4,10) has 3 enemy walls
		// on E/NE/SE and 3 enemy bees parked on W/NW/SW. Previously distToDeposit treated the
		// 3 enemy-bee-occupied hexes as cost-0 deposit hexes, so carrying bees never attacked
		// the enemy walls (wallAtk=0) and oscillated outside for 900 turns.
		hexes := make(map[arena.Coords]*arena.Hex)
		for r := 1; r <= 7; r++ {
			for c := 4; c <= 16; c++ {
				if ((r + c) & 1) != 0 {
					continue
				}
				hexes[arena.Coords{Row: r, Col: c}] = &arena.Hex{Terrain: arena.TerrainEmpty}
			}
		}
		hive := arena.Coords{Row: 4, Col: 10}
		hexes[hive].Entity = &arena.Entity{Type: arena.EntityHive, Player: 0}
		// 3 enemy walls on E, NE, SE of hive
		hexes[hive.Neighbour(arena.DirE)].Entity = &arena.Entity{Type: arena.EntityWall, Player: 1}
		hexes[hive.Neighbour(arena.DirNE)].Entity = &arena.Entity{Type: arena.EntityWall, Player: 1}
		hexes[hive.Neighbour(arena.DirSE)].Entity = &arena.Entity{Type: arena.EntityWall, Player: 1}
		// 3 enemy bees camped on W, NW, SW of hive
		hexes[hive.Neighbour(arena.DirW)].Entity = &arena.Entity{Type: arena.EntityBee, Player: 1}
		hexes[hive.Neighbour(arena.DirNW)].Entity = &arena.Entity{Type: arena.EntityBee, Player: 1}
		hexes[hive.Neighbour(arena.DirSW)].Entity = &arena.Entity{Type: arena.EntityBee, Player: 1}
		// Carrying bee standing adjacent to the E enemy wall (4,12) at (4,14)
		carrierPos := arena.Coords{Row: 4, Col: 14}
		hexes[carrierPos].Entity = &arena.Entity{Type: arena.EntityBee, Player: 0, HasFlower: true}

		state := &arena.GameState{
			NumPlayers:      2,
			Turn:            120,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{8, 20},
			Hexes:           hexes,
		}
		orders := New().Decide(context.Background(), state, 0)
		attackedWall := false
		for _, o := range orders {
			if o.Type == arena.OrderAttack && o.Coords == carrierPos {
				dst := o.Coords.Neighbour(o.Direction)
				if h := state.Hexes[dst]; h != nil && h.Entity != nil && h.Entity.Type == arena.EntityWall && h.Entity.Player == 1 {
					attackedWall = true
				}
			}
		}
		if !attackedWall {
			t.Fatalf("expected carrying bee at %v to ATTACK enemy wall blocking besieged hive, got %+v", carrierPos, orders)
		}
	})

	t.Run("IdleEmptyBeesSweepStaleHexesInsteadOfSilentStallWhenPreservedFieldOccupied", func(t *testing.T) {
		// Reproduces 3P/4P silent-stall losses: 0 frontiers, 1 known preserved 1-flower field
		// occupied by an enemy bee, and our empty bee elsewhere with stale explored hexes.
		// Pass D must still dispatch our idle empty bee to sweep stale hexes instead of emitting 0 orders.
		b := New()
		rules := defaultTestRules()
		rules.FieldOfView = 2

		// Turn 10: bee visits (4,14) and sees surrounding hexes.
		t10 := &arena.GameState{
			NumPlayers:      3,
			Turn:            10,
			Rules:           rules,
			PlayerResources: []uint{50, 50, 50},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 4}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 6}:  {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 8}:  {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 14}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			},
		}
		b.Decide(context.Background(), t10, 0)

		// Turn 30: bee is now at (4,6) near hive; (4,10) is a 1-flower preserved field occupied by an enemy
		// (not adjacent to (4,6), so no local attack fires); (4,14) is out-of-FOV and stale (age 20 > 8).
		// Previously Pass D was skipped because len(knownFields)>0.
		t30 := &arena.GameState{
			NumPlayers:      3,
			Turn:            30,
			Rules:           rules,
			PlayerResources: []uint{50, 50, 50},
			Hexes: map[arena.Coords]*arena.Hex{
				{Row: 4, Col: 4}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 6}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
				{Row: 4, Col: 8}:  {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 10}: {Terrain: arena.TerrainField, Resources: 1, Entity: &arena.Entity{Type: arena.EntityBee, Player: 1}},
				{Row: 3, Col: 5}:  {Terrain: arena.TerrainEmpty},
				{Row: 5, Col: 5}:  {Terrain: arena.TerrainEmpty},
				{Row: 3, Col: 7}:  {Terrain: arena.TerrainEmpty},
				{Row: 5, Col: 7}:  {Terrain: arena.TerrainEmpty},
			},
		}
		// Mark outer neighbors of (4,14) as OOB so there are no frontiers, isolating Pass D.
		for _, n := range (arena.Coords{Row: 4, Col: 14}).Neighbours() {
			if _, ok := b.mem.known[n]; !ok {
				b.mem.outOfBounds[n] = true
			}
		}
		for _, pos := range []arena.Coords{{Row: 4, Col: 10}, {Row: 4, Col: 12}} {
			for _, n := range pos.Neighbours() {
				if _, ok := b.mem.known[n]; !ok {
					b.mem.outOfBounds[n] = true
				}
			}
		}

		orders := b.Decide(context.Background(), t30, 0)
		moved := false
		for _, o := range orders {
			if o.Type == arena.OrderMove && o.Coords == (arena.Coords{Row: 4, Col: 6}) {
				moved = true
			}
		}
		if !moved {
			t.Fatalf("expected idle empty bee at (4,6) to sweep stale hexes via Pass D instead of stalling, got %+v", orders)
		}
	})

	t.Run("FourPlayerHighSurvivalRegrowthScalesPastOldSeventeenBeeCap", func(t *testing.T) {
		// 4P Turn 220: 3 hives, 18 bees, 44 alive 1-flower regrowth fields (11 fields/player,
		// 100% survival), 780 turns left, 60 flowers banked. Previously fieldCap capped 4P at 17 bees;
		// confirmed high-survival 4P regrowth should keep scaling to contest 30-bee boomers.
		hexes := make(map[arena.Coords]*arena.Hex)
		for r := 0; r <= 12; r++ {
			for c := 0; c <= 24; c++ {
				if ((r + c) & 1) != 0 {
					continue
				}
				hexes[arena.Coords{Row: r, Col: c}] = &arena.Hex{Terrain: arena.TerrainEmpty}
			}
		}
		hives := []arena.Coords{{Row: 2, Col: 4}, {Row: 6, Col: 12}, {Row: 10, Col: 20}}
		for _, hv := range hives {
			hexes[hv].Entity = &arena.Entity{Type: arena.EntityHive, Player: 0}
		}
		// Keep E neighbor of each hive open for spawning.
		openSpawn := map[arena.Coords]bool{
			{Row: 2, Col: 6}: true, {Row: 6, Col: 14}: true, {Row: 10, Col: 22}: true,
		}
		placedBees := 0
		for r := 0; r <= 12 && placedBees < 18; r++ {
			for c := 0; c <= 24 && placedBees < 18; c++ {
				p := arena.Coords{Row: r, Col: c}
				h := hexes[p]
				if h != nil && h.Entity == nil && !openSpawn[p] {
					h.Entity = &arena.Entity{Type: arena.EntityBee, Player: 0}
					placedBees++
				}
			}
		}
		placedFields := 0
		for r := 0; r <= 12 && placedFields < 44; r++ {
			for c := 0; c <= 24 && placedFields < 44; c++ {
				p := arena.Coords{Row: r, Col: c}
				h := hexes[p]
				if h != nil && h.Entity == nil && !openSpawn[p] {
					h.Terrain = arena.TerrainField
					h.Resources = 1
					placedFields++
				}
			}
		}
		state := &arena.GameState{
			NumPlayers:      4,
			Turn:            220,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{60, 60, 60, 60},
			Hexes:           hexes,
		}
		orders := New().Decide(context.Background(), state, 0)
		spawns := 0
		for _, o := range orders {
			if o.Type == arena.OrderSpawn {
				spawns++
			}
		}
		if spawns == 0 {
			t.Fatalf("expected high-survival 4P regrowth map at Turn 220 with 3 hives and 18 bees to keep spawning, got %+v", orders)
		}
	})
}
