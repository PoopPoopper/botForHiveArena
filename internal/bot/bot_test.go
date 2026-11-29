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

	// Same turn 30, but an enemy bee is adjacent (distance 1): take the last flower before enemy steals it!
	b2 := New()
	orders = b2.Decide(context.Background(), makeState(30, true), 0)
	if len(orders) != 1 || orders[0].Type != arena.OrderForage {
		t.Fatalf("expected bot to harvest contested 1-flower field near enemy, got %+v", orders)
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
		found := false
		for _, o := range orders {
			if o.Type == arena.OrderBuildHive && o.Coords == (arena.Coords{Row: 4, Col: 18}) {
				found = true
			}
		}
		if !found {
			t.Fatalf("expected early/mid-game BUILD_HIVE at (4,18) for rich remote cluster, got orders=%+v", orders)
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

	if threatenedDepositIdx != 0 {
		t.Fatalf("threatened carrying-bee deposit must be order[0], got idx=%d orders=%+v", threatenedDepositIdx, orders)
	}
	if urgentMoveIdx <= threatenedDepositIdx {
		t.Fatalf("expected urgent move after threatened deposit, got urgentMoveIdx=%d orders=%+v", urgentMoveIdx, orders)
	}
	if safeDepositIdx <= urgentMoveIdx {
		t.Fatalf("expected safe deposit after urgent move, got safeDepositIdx=%d urgentMoveIdx=%d orders=%+v", safeDepositIdx, urgentMoveIdx, orders)
	}
	if spawnIdx <= safeDepositIdx {
		t.Fatalf("expected SPAWN after urgent moves and safe deposit, got spawnIdx=%d safeDepositIdx=%d orders=%+v", spawnIdx, safeDepositIdx, orders)
	}
	if uncontestedMoveIdx <= spawnIdx {
		t.Fatalf("expected uncontested move after SPAWN, got uncontestedMoveIdx=%d spawnIdx=%d orders=%+v", uncontestedMoveIdx, spawnIdx, orders)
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

	t.Run("DoesNotPreserveSeedWhenNearbyEnemyCanClaimBeforeRegrow", func(t *testing.T) {
		// Turn 30 of RegrowInterval=40 (turnsUntilRegrow=10).
		// Empty enemy bee is at distance 4 from our 1-flower field (4,12): claimTurns = 4+1 = 5 <= 10.
		// Previously dist<=2 ignored enemies at distance 4; now we must drain the seed before the enemy takes it!
		state := &arena.GameState{
			NumPlayers:      2,
			Turn:            30,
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
		if len(orders) != 1 || orders[0].Type != arena.OrderForage || orders[0].Coords != (arena.Coords{Row: 4, Col: 12}) {
			t.Fatalf("expected FORAGE on 1-flower seed when empty enemy at dist 4 can claim before turn-40 regrowth, got %+v", orders)
		}
	})

	t.Run("PreservesSeedWhenNearbyEnemyCannotReachBeforeRegrow", func(t *testing.T) {
		// Turn 38 of RegrowInterval=40 (turnsUntilRegrow=2).
		// Empty enemy bee is at distance 4: claimTurns = 5 > 2 -> enemy cannot claim before turn-40 regrowth!
		state := &arena.GameState{
			NumPlayers:      2,
			Turn:            38,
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
				t.Fatalf("expected bot to preserve 1-flower seed when enemy at dist 4 cannot reach before turn-40 regrowth, got %+v", orders)
			}
		}
	})

	t.Run("CarryingEnemyMustDepositBeforeClaimingSeed", func(t *testing.T) {
		// Turn 37 of RegrowInterval=40 (turnsUntilRegrow=3).
		// Carrying enemy at (4,16) (dist 2 from field (4,12)) has its hive far away at (4,26) (dToHive=4, dHiveToField=6 => claimTurns=12 > 3).
		// Therefore it cannot claim the seed before regrowth -> preserve!
		stateFarHive := &arena.GameState{
			NumPlayers:      2,
			Turn:            37,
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

		// Turn 34 (turnsUntilRegrow=6) with enemy hive adjacent at (4,18) (dToHive=0, dHiveToField=2 => claimTurns=4 <= 6).
		// Carrying enemy can deposit and return before regrowth -> drain the seed!
		stateNearHive := &arena.GameState{
			NumPlayers:      2,
			Turn:            34,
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
			t.Fatalf("expected bot to drain 1-flower seed when carrying enemy near its hive can deposit and claim before regrowth, got %+v", orders)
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
