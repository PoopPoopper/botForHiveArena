package bot

import (
	"context"
	"testing"

	"NPC/internal/arena"
)

func TestV2EarlyRoundSeedMapGenerationAndVerification(t *testing.T) {
	buildTurn0FOV := func(gm *generatedMap) map[arena.Coords]*arena.Hex {
		p0Ents := append([]arena.Coords{gm.hiveCoords[0]}, gm.beeCoords[0]...)
		fov := make(map[arena.Coords]*arena.Hex)
		for pos, terr := range gm.terrain {
			inFOV := false
			for _, ep := range p0Ents {
				if pos.Distance(ep) <= 4 {
					inFOV = true
					break
				}
			}
			if !inFOV {
				continue
			}
			h := &arena.Hex{Terrain: terr}
			if terr == arena.TerrainField {
				h.Resources = 8
			}
			for p, hc := range gm.hiveCoords {
				if hc == pos {
					h.Entity = &arena.Entity{Type: arena.EntityHive, Player: p}
				}
			}
			for p, bees := range gm.beeCoords {
				for _, bc := range bees {
					if bc == pos {
						h.Entity = &arena.Entity{Type: arena.EntityBee, Player: p}
					}
				}
			}
			fov[pos] = h
		}
		return fov
	}

	t.Run("ReconstructsOfficialRandomSeedAndVerifiesAgainstFOV", func(t *testing.T) {
		const seed int64 = 123456789
		gm, ok := generateOfficialMap(context.Background(), 2, seed)
		if !ok || gm == nil || len(gm.terrain) == 0 {
			t.Fatalf("expected official map generation to succeed for 2P seed %d", seed)
		}

		fov := buildTurn0FOV(gm)
		state := &arena.GameState{
			NumPlayers:      2,
			Turn:            0,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{0, 0},
			Hexes:           fov,
		}

		b := New()
		b.SetMapName("random:123456789")
		_ = b.Decide(context.Background(), state, 0)

		if !b.mem.seedVerified {
			t.Fatalf("expected verified official seed map to apply on Turn 0")
		}
		if len(b.mem.known) < len(gm.terrain) {
			t.Fatalf("expected full map (%d hexes) in memory, got %d", len(gm.terrain), len(b.mem.known))
		}
		if len(b.mem.knownEnemyHives()) == 0 {
			t.Fatalf("expected enemy starting hive to be known immediately from verified seed map")
		}
	})

	t.Run("RejectsMismatchedSeedCleanlyWithoutCorruptingMemory", func(t *testing.T) {
		gm, ok := generateOfficialMap(context.Background(), 2, 999999)
		if !ok {
			t.Fatalf("generateOfficialMap failed")
		}
		fov := buildTurn0FOV(gm)
		state := &arena.GameState{
			NumPlayers:      2,
			Turn:            0,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{0, 0},
			Hexes:           fov,
		}

		b := New()
		// Feed a completely wrong seed: verification MUST reject it!
		b.SetMapName("random:111111")
		_ = b.Decide(context.Background(), state, 0)

		if b.mem.seedVerified {
			t.Fatalf("expected mismatched seed map to be rejected by FOV verification")
		}
	})
}

func TestV2OptimalHivePlacementOnFieldBlobAndChokeSafety(t *testing.T) {
	t.Run("BuildsDirectlyOnFieldCenterOfDenseFlowerBlob", func(t *testing.T) {
		// Own starting hive at (4,0); builder bee stands on a FIELD at (4,12) surrounded by
		// 5 adjacent alive FIELDs! Building ON (4,12) sacrifices 1 field to gain 5 hive-adjacent
		// fields (net +4 permanent 0.5-fl/turn slots) and MUST be executed immediately.
		hexes := map[arena.Coords]*arena.Hex{
			{Row: 4, Col: 0}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
			{Row: 4, Col: 2}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			{Row: 3, Col: 1}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			{Row: 5, Col: 1}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			{Row: 4, Col: 4}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			{Row: 4, Col: 6}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			{Row: 4, Col: 8}: {Terrain: arena.TerrainEmpty},
			{Row: 4, Col: 10}: {Terrain: arena.TerrainField, Resources: 8},
			// Dense 6-hex flower cluster centered on (4,12):
			{Row: 4, Col: 12}: {Terrain: arena.TerrainField, Resources: 6, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			{Row: 4, Col: 14}: {Terrain: arena.TerrainField, Resources: 8},
			{Row: 3, Col: 11}: {Terrain: arena.TerrainField, Resources: 8},
			{Row: 3, Col: 13}: {Terrain: arena.TerrainField, Resources: 8},
			{Row: 5, Col: 11}: {Terrain: arena.TerrainField, Resources: 8},
			{Row: 5, Col: 13}: {Terrain: arena.TerrainEmpty},
		}
		state := &arena.GameState{
			NumPlayers:      2,
			Turn:            40,
			Rules:           defaultTestRules(),
			PlayerResources: []uint{30, 0},
			Hexes:           hexes,
		}
		orders := New().Decide(context.Background(), state, 0)
		builtOnBlobCenter := false
		for _, o := range orders {
			if o.Type == arena.OrderBuildHive && o.Coords == (arena.Coords{Row: 4, Col: 12}) {
				builtOnBlobCenter = true
			}
		}
		if !builtOnBlobCenter {
			t.Fatalf("expected BUILD_HIVE directly on FIELD center (4,12) of 5-adjacent-field cluster, got %+v", orders)
		}
	})

	t.Run("ChokeEvaluatorRewardsSafeEnemyChokeAndRejectsSelfTrap", func(t *testing.T) {
		// Two small chambers connected ONLY by 1-tile choke (4,6):
		// West chamber (ours): (4,0) own hive + (3,1),(5,1),(4,2),(3,3) field,(5,3),(4,4),(3,5),(5,5)
		// 1-tile choke: (4,6)
		// East chamber (enemy): (4,8),(3,9) field,(5,9),(4,10) enemy hive,(3,11),(5,11),(4,12)
		mem := newMapMemory()
		coords := []arena.Coords{
			{Row: 4, Col: 0}, {Row: 3, Col: 1}, {Row: 5, Col: 1},
			{Row: 4, Col: 2}, {Row: 3, Col: 3}, {Row: 5, Col: 3},
			{Row: 4, Col: 4}, {Row: 3, Col: 5}, {Row: 5, Col: 5},
			{Row: 4, Col: 6},
			{Row: 4, Col: 8}, {Row: 3, Col: 9}, {Row: 5, Col: 9},
			{Row: 4, Col: 10}, {Row: 3, Col: 11}, {Row: 5, Col: 11}, {Row: 4, Col: 12},
		}
		for _, c := range coords {
			terr := arena.TerrainEmpty
			res := uint(0)
			if c == (arena.Coords{Row: 3, Col: 3}) || c == (arena.Coords{Row: 3, Col: 9}) {
				terr = arena.TerrainField
				res = 6
			}
			mem.known[c] = knownHex{terrain: terr, resources: res, directlySeen: true}
		}
		staticBlocked := map[arena.Coords]bool{
			{Row: 4, Col: 0}:  true,
			{Row: 4, Col: 10}: true,
		}
		ownHives := []arena.Coords{{Row: 4, Col: 0}}
		enemyHives := []arena.Coords{{Row: 4, Col: 10}}
		choke := arena.Coords{Row: 4, Col: 6}

		// Safe case: our only bee is on our side (4,4) -> blocking (4,6) cuts off enemy hive without trapping us!
		ownBeesSafe := []beeInfo{{pos: arena.Coords{Row: 4, Col: 4}}, {pos: choke}}
		topo := newMapTopology()
		st := &arena.GameState{NumPlayers: 2, Turn: 20, Rules: defaultTestRules()}
		topo.update(context.Background(), st, mem, ownHives, ownBeesSafe, enemyHives, staticBlocked)
		if !topo.articulation[choke] {
			t.Fatalf("expected corridor midpoint %v to be detected as a 1-tile articulation choke point", choke)
		}

		bonusSafe, safe := evaluateChokeBlock(choke, mem, ownHives, ownBeesSafe, enemyHives, staticBlocked)
		if !safe || bonusSafe <= 0 {
			t.Fatalf("expected safe choke block at %v to return positive bonus, got bonus=%.2f safe=%v", choke, bonusSafe, safe)
		}

		// Unsafe self-trap case: one of our bees is on the far side (4,8)! Blocking (4,6) would trap it!
		ownBeesTrapped := []beeInfo{{pos: arena.Coords{Row: 4, Col: 8}}, {pos: choke}}
		_, safeTrapped := evaluateChokeBlock(choke, mem, ownHives, ownBeesTrapped, enemyHives, staticBlocked)
		if safeTrapped {
			t.Fatalf("expected choke block at %v to be REJECTED when it traps our own bee at (4,8)", choke)
		}
	})
}

func TestV2StrictThreePhaseActionOrdering(t *testing.T) {
	// Single turn containing:
	//  - Phase A: unassigned scout bee at (8,0) MOVING toward distant field at (8,4)
	//  - Phase B: escort bee at (4,16) STUNNING empty enemy bee at (4,14) adjacent to our active Collector at (4,12)
	//  - Phase C1: active Collector at (4,12) FORAGING -> adjacent couriers at (3,11) and (5,11) relay-take ATTACKing (4,12)
	//  - Phase C2: bee at (8,10) STEALING from carrying enemy at (8,12)
	//  - Phase C4: stationary Hive Harvester at (4,2) next to own hive (4,0) FORAGING at very end of Phase C
	b := New()
	state := &arena.GameState{
		NumPlayers:      2,
		Turn:            420,
		Rules:           defaultTestRules(),
		PlayerResources: []uint{10, 80}, // Behind in score -> Collector activates tactical relay!
		Hexes: map[arena.Coords]*arena.Hex{
			// Own hive + stationary Hive Harvester (Phase C4).
			{Row: 4, Col: 0}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
			{Row: 4, Col: 2}: {Terrain: arena.TerrainField, Resources: 6, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			{Row: 4, Col: 4}: {Terrain: arena.TerrainEmpty},
			{Row: 4, Col: 6}: {Terrain: arena.TerrainEmpty},
			{Row: 4, Col: 8}: {Terrain: arena.TerrainEmpty},
			{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty},
			// Active remote Collector at (4,12) + 2 adjacent couriers + adjacent enemy + Phase B escort at (4,16)!
			{Row: 4, Col: 12}: {Terrain: arena.TerrainField, Resources: 6, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			{Row: 3, Col: 11}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			{Row: 5, Col: 11}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			{Row: 4, Col: 14}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 1}},
			{Row: 4, Col: 16}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			// Dried-out remote fields so map is genuinely dry.
			{Row: 2, Col: 6}:  {Terrain: arena.TerrainField, Resources: 0},
			{Row: 2, Col: 8}:  {Terrain: arena.TerrainField, Resources: 0},
			{Row: 2, Col: 10}: {Terrain: arena.TerrainField, Resources: 0},
			{Row: 6, Col: 6}:  {Terrain: arena.TerrainField, Resources: 0},
			{Row: 6, Col: 8}:  {Terrain: arena.TerrainField, Resources: 0},
			{Row: 6, Col: 10}: {Terrain: arena.TerrainField, Resources: 0},
			// Enemy hive with rich adjacent fields (connected via (2,14),(1,13) to main map) so
			// enemy projected passive score clearly exceeds ours and all paths are connected.
			{Row: 3, Col: 13}: {Terrain: arena.TerrainEmpty},
			{Row: 2, Col: 14}: {Terrain: arena.TerrainEmpty},
			{Row: 0, Col: 16}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 1}},
			{Row: 0, Col: 14}: {Terrain: arena.TerrainField, Resources: 8},
			{Row: 0, Col: 18}: {Terrain: arena.TerrainField, Resources: 8},
			{Row: 1, Col: 15}: {Terrain: arena.TerrainField, Resources: 8},
			{Row: 1, Col: 17}: {Terrain: arena.TerrainField, Resources: 8},
			// Bridge connecting Row 8 to Row 4 so (8,0) has connected shortest paths.
			{Row: 5, Col: 1}:  {Terrain: arena.TerrainEmpty},
			{Row: 6, Col: 0}:  {Terrain: arena.TerrainEmpty},
			{Row: 7, Col: 1}:  {Terrain: arena.TerrainEmpty},
			// Phase A mobile bee at (8,0) moving in Phase A (blocker/harasser).
			{Row: 8, Col: 0}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			{Row: 8, Col: 2}:  {Terrain: arena.TerrainEmpty},
			{Row: 8, Col: 4}:  {Terrain: arena.TerrainEmpty},
			{Row: 8, Col: 6}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 1, HasFlower: true}},
			{Row: 8, Col: 8}:  {Terrain: arena.TerrainEmpty},
			// Phase C2 steal bee at (8,10) next to carrying enemy at (8,12).
			{Row: 8, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			{Row: 8, Col: 12}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 1, HasFlower: true}},
		},
	}
	// Mark map fully known (seedVerified) and pre-lock Collector at (4,12) so relay fires cleanly.
	b.mem.seedVerified = true
	b.lockedCollectors[arena.Coords{Row: 4, Col: 12}] = true

	orders := b.Decide(context.Background(), state, 0)
	if len(orders) == 0 {
		t.Fatalf("expected non-empty orders")
	}

	moveIdx := -1
	escortStunIdx := -1
	collectorForageIdx := -1
	courierTakeCount := 0
	firstCourierTakeIdx := -1
	stealIdx := -1
	harvesterForageIdx := -1

	for i, o := range orders {
		switch {
		case o.Type == arena.OrderMove && o.Coords == (arena.Coords{Row: 8, Col: 0}):
			moveIdx = i
		case o.Type == arena.OrderAttack && o.Coords == (arena.Coords{Row: 4, Col: 16}):
			escortStunIdx = i
		case o.Type == arena.OrderForage && o.Coords == (arena.Coords{Row: 4, Col: 12}):
			collectorForageIdx = i
		case o.Type == arena.OrderAttack && (o.Coords == (arena.Coords{Row: 3, Col: 11}) || o.Coords == (arena.Coords{Row: 5, Col: 11})):
			if o.Coords.Neighbour(o.Direction) == (arena.Coords{Row: 4, Col: 12}) {
				courierTakeCount++
				if firstCourierTakeIdx < 0 {
					firstCourierTakeIdx = i
				}
			}
		case o.Type == arena.OrderAttack && o.Coords == (arena.Coords{Row: 8, Col: 10}):
			stealIdx = i
		case o.Type == arena.OrderForage && o.Coords == (arena.Coords{Row: 4, Col: 2}):
			harvesterForageIdx = i
		}
	}

	if moveIdx < 0 {
		t.Fatalf("expected Phase A MOVE from (8,0), orders=%+v", orders)
	}
	if escortStunIdx < 0 {
		t.Fatalf("expected Phase B escort stun ATTACK from (4,16) against (4,14), orders=%+v", orders)
	}
	if collectorForageIdx < 0 {
		t.Fatalf("expected Phase C1 Collector FORAGE at (4,12), orders=%+v", orders)
	}
	if courierTakeCount != 2 {
		t.Fatalf("expected 2 Phase C2 courier relay-take ATTACKs onto Collector (4,12), got %d orders=%+v", courierTakeCount, orders)
	}
	if stealIdx < 0 {
		t.Fatalf("expected Phase C2 steal ATTACK from (8,10), orders=%+v", orders)
	}
	if harvesterForageIdx < 0 {
		t.Fatalf("expected Phase C4 Hive Harvester FORAGE at (4,2), orders=%+v", orders)
	}

	// Verify strict Phase A < Phase B < Phase C1 (Collector -> Couriers) < Phase C2 (Steal) < Phase C4 (Hive Harvester)!
	if !(moveIdx < escortStunIdx) {
		t.Fatalf("Phase A MOVE (%d) must precede Phase B stun (%d)", moveIdx, escortStunIdx)
	}
	if !(escortStunIdx < collectorForageIdx) {
		t.Fatalf("Phase B stun (%d) must precede Phase C1 Collector FORAGE (%d)", escortStunIdx, collectorForageIdx)
	}
	if !(collectorForageIdx < firstCourierTakeIdx) {
		t.Fatalf("Collector FORAGE (%d) must precede Courier relay-take ATTACK (%d)", collectorForageIdx, firstCourierTakeIdx)
	}
	if !(escortStunIdx < stealIdx) {
		t.Fatalf("Phase B stun (%d) must precede Phase C steal (%d)", escortStunIdx, stealIdx)
	}
	if !(stealIdx < harvesterForageIdx) {
		t.Fatalf("Hive Harvester FORAGE (%d) must execute at end of Phase C after steal (%d)", harvesterForageIdx, stealIdx)
	}
}

func TestV2RemoteCollectorHoldWhenWinningPassiveRace(t *testing.T) {
	// Dry map where we have huge passive advantage (score=200 + 3 hive-adjacent fields vs enemy score=20 + 0 fields).
	// Locked Collector standing on a rich 6-flower remote patch (4,12) with 2 adjacent couriers MUST HOLD:
	// zero FORAGE and zero MOVE from (4,12)!
	b := New()
	state := &arena.GameState{
		NumPlayers:      2,
		Turn:            450,
		Rules:           defaultTestRules(),
		PlayerResources: []uint{200, 20},
		Hexes: map[arena.Coords]*arena.Hex{
			{Row: 4, Col: 0}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
			{Row: 4, Col: 2}:  {Terrain: arena.TerrainField, Resources: 6, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			{Row: 3, Col: 1}:  {Terrain: arena.TerrainField, Resources: 6, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			{Row: 5, Col: 1}:  {Terrain: arena.TerrainField, Resources: 6, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			{Row: 4, Col: 4}:  {Terrain: arena.TerrainEmpty},
			{Row: 4, Col: 6}:  {Terrain: arena.TerrainEmpty},
			{Row: 4, Col: 8}:  {Terrain: arena.TerrainEmpty},
			{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty},
			// Remote active patch at (4,12) with locked Collector and 2 spare bees adjacent.
			{Row: 4, Col: 12}: {Terrain: arena.TerrainField, Resources: 6, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			{Row: 3, Col: 11}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			{Row: 5, Col: 11}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			// Dry map evidence.
			{Row: 2, Col: 6}:  {Terrain: arena.TerrainField, Resources: 0},
			{Row: 2, Col: 8}:  {Terrain: arena.TerrainField, Resources: 0},
			{Row: 2, Col: 10}: {Terrain: arena.TerrainField, Resources: 0},
			{Row: 6, Col: 6}:  {Terrain: arena.TerrainField, Resources: 0},
			{Row: 6, Col: 8}:  {Terrain: arena.TerrainField, Resources: 0},
			{Row: 6, Col: 10}: {Terrain: arena.TerrainField, Resources: 0},
			{Row: 4, Col: 20}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 1}},
		},
	}
	b.mem.seedVerified = true
	b.lockedCollectors[arena.Coords{Row: 4, Col: 12}] = true

	orders := b.Decide(context.Background(), state, 0)
	for _, o := range orders {
		if o.Coords == (arena.Coords{Row: 4, Col: 12}) {
			t.Fatalf("expected locked Collector at (4,12) to HOLD (no FORAGE/MOVE) while winning passive race, got %+v", o)
		}
	}
}

func TestV2StationaryHiveHarvesterNeverMovesAndEnemyBlockerDenies(t *testing.T) {
	// Own hive at (4,0) with locked Hive Harvester at (4,2) on 1-flower seed; rich remote field at (4,6).
	// Enemy hive at (4,16) with our Enemy Blocker standing on enemy hive-adjacent field (4,14).
	// Both MUST stay strictly stationary (never move off their tiles!).
	b := New()
	state := &arena.GameState{
		NumPlayers:      2,
		Turn:            250,
		Rules:           defaultTestRules(),
		PlayerResources: []uint{40, 40},
		Hexes: map[arena.Coords]*arena.Hex{
			{Row: 4, Col: 0}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
			{Row: 4, Col: 2}:  {Terrain: arena.TerrainField, Resources: 1, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			{Row: 4, Col: 4}:  {Terrain: arena.TerrainEmpty},
			{Row: 4, Col: 6}:  {Terrain: arena.TerrainField, Resources: 8},
			{Row: 3, Col: 1}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			{Row: 5, Col: 1}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			{Row: 3, Col: 3}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			{Row: 5, Col: 3}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			{Row: 2, Col: 2}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			{Row: 6, Col: 2}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			{Row: 4, Col: 14}: {Terrain: arena.TerrainField, Resources: 6, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			{Row: 4, Col: 16}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 1}},
		},
	}
	b.lockedHarvesters[arena.Coords{Row: 4, Col: 2}] = true

	orders := b.Decide(context.Background(), state, 0)
	for _, o := range orders {
		if o.Coords == (arena.Coords{Row: 4, Col: 2}) && o.Type == arena.OrderMove {
			t.Fatalf("locked stationary Hive Harvester at (4,2) must NEVER move, got %+v", o)
		}
		if o.Coords == (arena.Coords{Row: 4, Col: 14}) && o.Type == arena.OrderMove {
			t.Fatalf("Enemy Hive Blocker at (4,14) must stay locked occupying enemy hive field, got %+v", o)
		}
		if o.Coords == (arena.Coords{Row: 4, Col: 14}) && o.Type == arena.OrderForage {
			t.Fatalf("Enemy Hive Blocker at (4,14) should occupy/deny without needing to harvest, got %+v", o)
		}
	}
}

func TestV201CandidateMapNamesSelectsFOVVerifiedSeed(t *testing.T) {
	const trueSeed int64 = 4826612787145169124
	gm, ok := generateOfficialMap(context.Background(), 2, trueSeed)
	if !ok {
		t.Fatalf("generateOfficialMap failed for seed %d", trueSeed)
	}
	// Construct Turn-0 FOV-4 visible GameState around player 0's hive + 3 starting bees.
	hivePos := gm.hiveCoords[0]
	var origins []arena.Coords
	origins = append(origins, hivePos)
	origins = append(origins, gm.beeCoords[0]...)

	hexes := make(map[arena.Coords]*arena.Hex)
	for pos, terr := range gm.terrain {
		visible := false
		for _, o := range origins {
			if pos.Distance(o) <= 4 {
				visible = true
				break
			}
		}
		if !visible {
			continue
		}
		h := &arena.Hex{Terrain: terr}
		if terr == arena.TerrainField {
			h.Resources = 8
		}
		hexes[pos] = h
	}
	hexes[hivePos].Entity = &arena.Entity{Type: arena.EntityHive, Player: 0}
	for _, bp := range gm.beeCoords[0] {
		hexes[bp].Entity = &arena.Entity{Type: arena.EntityBee, Player: 0}
	}

	state := &arena.GameState{
		NumPlayers:      2,
		Turn:            0,
		Rules:           defaultTestRules(),
		PlayerResources: []uint{0, 0},
		Hexes:           hexes,
	}

	b := New()
	b.SetCandidateMapNames([]string{
		"random:1234567890",
		"random:4826612787145169124",
		"random:9876543210",
	})
	_ = b.Decide(context.Background(), state, 0)
	if !b.mem.seedVerified {
		t.Fatalf("expected SetCandidateMapNames to skip mismatched seed and verify true seed %d", trueSeed)
	}
	if len(b.mem.known) != len(gm.terrain) {
		t.Fatalf("expected full reconstructed map (%d hexes), got %d", len(gm.terrain), len(b.mem.known))
	}
}

func TestV201FourPlayerPartialSymmetryLocksRot180AndUpgrades(t *testing.T) {
	// Find an official 4P map with even radius (12), where both 4P mirror conventions match
	// single-quadrant Turn-0 FOV and share rot180 + exact OOB disc boundary.
	var gm *generatedMap
	for seed := int64(1); seed < 200; seed++ {
		cand, ok := generateOfficialMap(context.Background(), 4, seed)
		if ok && cand.radius%2 == 0 {
			gm = cand
			break
		}
	}
	if gm == nil {
		t.Fatalf("failed to find even-radius 4P generated map")
	}

	hivePos := gm.hiveCoords[0]
	origins := append([]arena.Coords{hivePos}, gm.beeCoords[0]...)
	hexes := make(map[arena.Coords]*arena.Hex)
	for pos, terr := range gm.terrain {
		for _, o := range origins {
			if pos.Distance(o) <= 4 {
				h := &arena.Hex{Terrain: terr}
				if terr == arena.TerrainField {
					h.Resources = 8
				}
				hexes[pos] = h
				break
			}
		}
	}
	hexes[hivePos].Entity = &arena.Entity{Type: arena.EntityHive, Player: 0}
	for _, bp := range gm.beeCoords[0] {
		hexes[bp].Entity = &arena.Entity{Type: arena.EntityBee, Player: 0}
	}

	b := New()
	state0 := &arena.GameState{
		NumPlayers:      4,
		Turn:            0,
		Rules:           defaultTestRules(),
		PlayerResources: []uint{0, 0, 0, 0},
		Hexes:           hexes,
	}
	_ = b.Decide(context.Background(), state0, 0)
	if !b.mem.sym.locked {
		t.Fatalf("expected even-radius 4P symmetry to lock at least partial rot180 on Turn 0 (radius=%d, oob=%d)", gm.radius, len(b.mem.outOfBounds))
	}
	if b.mem.sym.radius != gm.radius {
		t.Fatalf("locked wrong radius: got %d, want %d", b.mem.sym.radius, gm.radius)
	}

	// Reveal the entire map on Turn 10 and ensure partial 4P upgrades cleanly to full 4-way official symmetry.
	fullHexes := make(map[arena.Coords]*arena.Hex, len(gm.terrain))
	for pos, terr := range gm.terrain {
		h := &arena.Hex{Terrain: terr}
		if terr == arena.TerrainField {
			h.Resources = 8
		}
		fullHexes[pos] = h
	}
	fullHexes[hivePos].Entity = &arena.Entity{Type: arena.EntityHive, Player: 0}
	for _, bp := range gm.beeCoords[0] {
		fullHexes[bp].Entity = &arena.Entity{Type: arena.EntityBee, Player: 0}
	}
	state10 := &arena.GameState{
		NumPlayers:      4,
		Turn:            10,
		Rules:           defaultTestRules(),
		PlayerResources: []uint{0, 0, 0, 0},
		Hexes:           fullHexes,
	}
	_ = b.Decide(context.Background(), state10, 0)
	if !b.mem.sym.locked || b.mem.sym.partial4P || len(b.mem.sym.syms) != 4 {
		t.Fatalf("expected 4P symmetry to upgrade to full 4-way (locked=%v partial4P=%v syms=%d)", b.mem.sym.locked, b.mem.sym.partial4P, len(b.mem.sym.syms))
	}
}

func TestV201DominantOpponentDeterministicAndThreePlayerBlockerSpread(t *testing.T) {
	// Verify dominantOpponent is strictly deterministic and requires a real >= minLead gap.
	tied := map[int]float64{1: 120.0, 2: 120.0}
	for range 32 {
		if got := dominantOpponent(tied, 12.0); got != -1 {
			t.Fatalf("expected -1 for tied opponents, got %d", got)
		}
	}
	closeGap := map[int]float64{1: 128.0, 2: 120.0}
	if got := dominantOpponent(closeGap, 12.0); got != -1 {
		t.Fatalf("expected -1 when lead < minLead, got %d", got)
	}
	clearLead := map[int]float64{1: 110.0, 2: 145.0}
	for range 32 {
		if got := dominantOpponent(clearLead, 12.0); got != 2 {
			t.Fatalf("expected dominant opponent 2, got %d", got)
		}
	}

	// Verify 3P Enemy Blockers spread across distinct opponents (1 per rival on pass 1)
	// rather than stacking 2 blockers on one opponent while leaving the 3rd player uncontested.
	b := New()
	hexes := make(map[arena.Coords]*arena.Hex)
	for r := 0; r <= 8; r++ {
		for c := 0; c <= 20; c++ {
			if ((r + c) & 1) != 0 {
				continue
			}
			hexes[arena.Coords{Row: r, Col: c}] = &arena.Hex{Terrain: arena.TerrainEmpty}
		}
	}
	// Own hive + 14 bees on left so maxBlockers >= 2.
	hexes[arena.Coords{Row: 4, Col: 2}].Entity = &arena.Entity{Type: arena.EntityHive, Player: 0}
	ownBeeCoords := []arena.Coords{
		{Row: 4, Col: 0}, {Row: 3, Col: 1}, {Row: 5, Col: 1}, {Row: 3, Col: 3}, {Row: 5, Col: 3},
		{Row: 2, Col: 2}, {Row: 6, Col: 2}, {Row: 2, Col: 4}, {Row: 6, Col: 4},
		{Row: 4, Col: 6}, {Row: 3, Col: 7}, {Row: 5, Col: 7}, {Row: 4, Col: 8}, {Row: 4, Col: 10}, {Row: 2, Col: 6}, {Row: 6, Col: 6},
	}
	for _, bp := range ownBeeCoords {
		hexes[bp].Entity = &arena.Entity{Type: arena.EntityBee, Player: 0}
	}
	// Opponent 1 hive at (1,17) with 2 alive adjacent fields; Opponent 2 hive at (7,17) with 2 alive adjacent fields.
	hexes[arena.Coords{Row: 1, Col: 17}].Entity = &arena.Entity{Type: arena.EntityHive, Player: 1}
	hexes[arena.Coords{Row: 1, Col: 15}].Terrain = arena.TerrainField
	hexes[arena.Coords{Row: 1, Col: 15}].Resources = 6
	hexes[arena.Coords{Row: 2, Col: 16}].Terrain = arena.TerrainField
	hexes[arena.Coords{Row: 2, Col: 16}].Resources = 6

	hexes[arena.Coords{Row: 7, Col: 17}].Entity = &arena.Entity{Type: arena.EntityHive, Player: 2}
	hexes[arena.Coords{Row: 7, Col: 15}].Terrain = arena.TerrainField
	hexes[arena.Coords{Row: 7, Col: 15}].Resources = 6
	hexes[arena.Coords{Row: 6, Col: 16}].Terrain = arena.TerrainField
	hexes[arena.Coords{Row: 6, Col: 16}].Resources = 6

	// Dry map evidence so blockers activate cleanly.
	for _, dp := range []arena.Coords{{Row: 0, Col: 8}, {Row: 0, Col: 10}, {Row: 0, Col: 12}, {Row: 8, Col: 8}, {Row: 8, Col: 10}, {Row: 8, Col: 12}} {
		hexes[dp].Terrain = arena.TerrainField
		hexes[dp].Resources = 0
	}

	state := &arena.GameState{
		NumPlayers:      3,
		Turn:            350,
		Rules:           defaultTestRules(),
		PlayerResources: []uint{120, 90, 95},
		Hexes:           hexes,
	}
	b.mem.Update(state, 0)
	b.mem.seedVerified = true

	var ownBees []beeInfo
	for _, bp := range ownBeeCoords {
		ownBees = append(ownBees, beeInfo{pos: bp})
	}
	ownHives := []arena.Coords{{Row: 4, Col: 2}}
	enemyHives := b.mem.knownEnemyHives()
	knownFields := b.mem.knownFields()
	staticBlocked := map[arena.Coords]bool{{Row: 4, Col: 2}: true, {Row: 1, Col: 17}: true, {Row: 7, Col: 17}: true}
	occupied := make(map[arena.Coords]bool)
	for pos, h := range hexes {
		if h.Entity != nil {
			occupied[pos] = true
		}
	}
	pol := policyForGame(3)
	rs := b.computeRoleState(
		state, 0, ownBees, ownHives, nil, enemyHives, knownFields, nil, nil, staticBlocked, occupied, 3, 650, 0.5, pol,
	)

	blockedOwners := make(map[int]int)
	for pos, r := range rs.roleByBee {
		if r != roleEnemyBlocker {
			continue
		}
		goal := rs.goalByBee[pos]
		for _, eh := range enemyHives {
			if goal.Distance(eh) == 1 {
				blockedOwners[b.mem.enemyHiveOwner[eh]]++
			}
		}
	}
	if blockedOwners[1] < 1 || blockedOwners[2] < 1 {
		t.Fatalf("expected 3P enemy blockers to spread across BOTH opponents (1 and 2), got blockedOwners=%v", blockedOwners)
	}
}
