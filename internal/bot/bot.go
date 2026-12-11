package bot

import (
	"cmp"
	"context"
	"math"
	"math/rand/v2"
	"slices"
	"time"

	"NPC/internal/arena"
)

type detourEntry struct {
	from      arena.Coords
	hasFlower bool
}

// Bot implements the v2.2.0 Hive Arena strategy with early-round seed/symmetry map
// reconstruction, player-count-specific macro/tactical profiles (2P/3P/4P/5P/6P), live FOV-driven
// online opponent archetype detection & counter-adaptation (zero hardcoded names), placement-disciplined
// cluster & choke hive building, strict 3-phase per-turn action ordering (Movement -> Crowd Control Stuns ->
// Collector Relays/Steals/Dynamic Relays/Economy/Harvests), full hive-adjacent staffing, and T850-T1000
// endgame deposit conversion & carrier denial.
type Bot struct {
	mem               *mapMemory
	topo              *mapTopology
	lockedHarvesters  map[arena.Coords]bool
	lockedCollectors  map[arena.Coords]bool
	activeCollectors  map[arena.Coords]bool
	lastHiveAnchor    arena.Coords
	hasLastHiveAnchor bool
	recentDetourTurn   uint
	recentDetourFrom   map[arena.Coords]detourEntry
	lastMoveTurn       uint
	lastMoveFrom       map[arena.Coords]detourEntry
	totalLookaheadTime time.Duration
	rng                *rand.Rand
}

// New constructs a new Bot with persistent map memory and v2.0.0 role state.
func New() *Bot {
	return &Bot{
		mem:              newMapMemory(),
		topo:             newMapTopology(),
		lockedHarvesters: make(map[arena.Coords]bool, 32),
		lockedCollectors: make(map[arena.Coords]bool, 32),
		activeCollectors: make(map[arena.Coords]bool, 8),
		rng:              newMatchRNG(),
	}
}

// SetMapName provides the server-reported map name (e.g. "random:<seed>") so the bot can
// reconstruct and verify the full map on the earliest turns.
func (b *Bot) SetMapName(mapName string) {
	if b == nil || b.mem == nil {
		return
	}
	b.mem.SetMapName(mapName)
}

// SetCandidateMapNames provides ordered candidate map names discovered from GET /status;
// the first candidate passing 100% Turn-0 FOV verification is applied.
func (b *Bot) SetCandidateMapNames(mapNames []string) {
	if b == nil || b.mem == nil {
		return
	}
	b.mem.SetCandidateMapNames(mapNames)
}

type beeInfo struct {
	pos       arena.Coords
	hasFlower bool
}

type enemyBeeInfo struct {
	pos       arena.Coords
	hasFlower bool
	player    int
}

type plannedMove struct {
	from    arena.Coords
	to      arena.Coords
	dir     arena.Direction
	score   float64
	bee     beeInfo
	prereq  int // index in plannedMoves of the bee vacating `to`, or -1
	origIdx int // topological insertion index in plannedMoves
	urgency int // 0=uncontested, 1..3=contested/urgent
}

type scoredOrder struct {
	order *arena.Order
	score float64
}

type spawnBatch struct {
	spawn    *arena.Order
	followUp *arena.Order
}

// Decide computes legal, prioritized orders for the current turn while respecting
// the context deadline from the cumulative time-budget tracker.
func (b *Bot) Decide(ctx context.Context, state *arena.GameState, playerID int) []*arena.Order {
	turnStart := time.Now()
	if state == nil || len(state.Hexes) == 0 {
		return []*arena.Order{}
	}
	if ctx.Err() != nil {
		return []*arena.Order{}
	}

	if b.mem.initialized && state.Turn < b.mem.lastTurn {
		clear(b.lockedHarvesters)
		clear(b.lockedCollectors)
		clear(b.activeCollectors)
		b.hasLastHiveAnchor = false
		b.topo = newMapTopology()
		b.totalLookaheadTime = 0
	}
	b.mem.UpdateWithContext(ctx, state, playerID)
	if len(b.recentDetourFrom) > 0 && state.Turn != b.recentDetourTurn+1 {
		b.recentDetourFrom = nil
	}
	if len(b.lastMoveFrom) > 0 && state.Turn != b.lastMoveTurn+1 {
		b.lastMoveFrom = nil
	}

	var (
		ownHives   []arena.Coords
		ownBees    []beeInfo
		enemyBees  []enemyBeeInfo
		enemyHives []arena.Coords
	)
	staticBlocked := make(map[arena.Coords]bool, len(state.Hexes))
	enemyWalls := make(map[arena.Coords]bool)
	friendlyWalls := make(map[arena.Coords]bool)
	occupied := make(map[arena.Coords]bool, len(state.Hexes))

	// Remembered enemy hives remain permanent impassable obstacles even outside current FOV.
	for _, eh := range b.mem.knownEnemyHives() {
		staticBlocked[eh] = true
		enemyHives = append(enemyHives, eh)
	}

	for pos, h := range state.Hexes {
		if h == nil || h.Entity == nil {
			continue
		}
		occupied[pos] = true
		switch h.Entity.Type {
		case arena.EntityHive:
			staticBlocked[pos] = true
			if h.Entity.Player == playerID {
				ownHives = append(ownHives, pos)
			} else if !b.mem.enemyHives[pos] {
				enemyHives = append(enemyHives, pos)
			}
		case arena.EntityWall:
			if h.Entity.Player == playerID {
				staticBlocked[pos] = true
				friendlyWalls[pos] = true
			} else {
				enemyWalls[pos] = true
			}
		case arena.EntityBee:
			if h.Entity.Player == playerID {
				ownBees = append(ownBees, beeInfo{pos: pos, hasFlower: h.Entity.HasFlower})
			} else {
				enemyBees = append(enemyBees, enemyBeeInfo{pos: pos, hasFlower: h.Entity.HasFlower, player: h.Entity.Player})
			}
		}
	}

	slices.SortFunc(ownHives, compareCoords)
	slices.SortFunc(enemyHives, compareCoords)
	slices.SortFunc(ownBees, func(a, b beeInfo) int { return compareCoords(a.pos, b.pos) })
	slices.SortFunc(enemyBees, func(a, b enemyBeeInfo) int { return compareCoords(a.pos, b.pos) })

	wallBreakTurns := expectedWallBreakTurns(state.Rules.WallAttackChance)
	wallStepCost := wallBreakTurns + 1
	maxOrders := arena.MaxOrders(state, playerID)

	depositHexes := collectDepositHexes(b.mem, ownHives, staticBlocked)
	depositCosts := depositSourceCosts(depositHexes, enemyBees, wallStepCost)
	distToDeposit := distanceFieldWeightedWithCosts(b.mem, depositHexes, depositCosts, staticBlocked, enemyWalls, wallStepCost)

	remTurns := remainingTurns(state)
	basePol := adaptPolicyOnline(policyForGame(state.NumPlayers), b.mem, state, playerID, len(ownBees), len(ownHives), ownHives, enemyBees)
	stunChance := state.Rules.StunChance
	if stunChance <= 0 {
		stunChance = 0.5
	}
	knownFields := b.mem.knownFields()
	frontiers := b.mem.frontierHexes()
	noKnownFieldFlowers := len(knownFields) == 0

	var ownCarriers []beeInfo
	for _, bee := range ownBees {
		if bee.hasFlower {
			ownCarriers = append(ownCarriers, bee)
		}
	}

	if b.topo == nil {
		b.topo = newMapTopology()
	}
	if ctx.Err() == nil {
		b.topo.update(ctx, state, b.mem, ownHives, ownBees, enemyHives, staticBlocked)
	}

	snap := &turnSnapshot{
		ownHives:            ownHives,
		ownBees:             ownBees,
		ownCarriers:         ownCarriers,
		enemyBees:           enemyBees,
		enemyHives:          enemyHives,
		staticBlocked:       staticBlocked,
		enemyWalls:          enemyWalls,
		friendlyWalls:       friendlyWalls,
		occupied:            occupied,
		wallBreakTurns:      wallBreakTurns,
		wallStepCost:        wallStepCost,
		maxOrders:           maxOrders,
		depositHexes:        depositHexes,
		depositCosts:        depositCosts,
		distToDeposit:       distToDeposit,
		remTurns:            remTurns,
		basePol:             basePol,
		stunChance:          stunChance,
		knownFields:         knownFields,
		frontiers:           frontiers,
		noKnownFieldFlowers: noKnownFieldFlowers,
		baseBeeBFS:          make(map[arena.Coords]bfsPaths, len(ownBees)),
	}

	initState := b.snapshotPlanState()
	basePlan := b.planCandidateOrders(ctx, state, playerID, snap, basePol, planSpec{name: "base", pol: basePol})
	chosen := basePlan

	if ctx.Err() == nil {
		if budgetDur, enabled := parseLookaheadBudget(remTurns, b.totalLookaheadTime); enabled && b.shouldRunLookahead(state, playerID, snap, basePlan) {
			if searchDeadline, hasTime := computeSearchDeadline(ctx, turnStart, budgetDur); hasTime {
				searchStart := time.Now()
				if state.Rules.MaxTurns > 0 && remTurns <= 25 && remTurns > 0 {
					chosen = b.runEndgameSearch(ctx, state, playerID, snap, basePlan, initState, searchDeadline)
				} else {
					chosen = b.runLookaheadSearch(ctx, state, playerID, snap, basePlan, initState, searchDeadline)
				}
				b.totalLookaheadTime += time.Since(searchStart)
			}
		}
	}

	b.restorePlanState(chosen.state)
	b.mem.recordOwnTurnPlans(state, playerID, chosen.orders, chosen.ownHives)
	return chosen.orders
}

func (b *Bot) planCandidateOrders(
	ctx context.Context,
	state *arena.GameState,
	playerID int,
	snap *turnSnapshot,
	pol botPolicy,
	spec planSpec,
) plannedCandidate {
	ownHives := snap.ownHives
	ownBees := snap.ownBees
	ownCarriers := snap.ownCarriers
	enemyBees := snap.enemyBees
	enemyHives := snap.enemyHives
	staticBlocked := snap.staticBlocked
	enemyWalls := snap.enemyWalls
	friendlyWalls := snap.friendlyWalls
	occupied := snap.occupied
	wallBreakTurns := snap.wallBreakTurns
	wallStepCost := snap.wallStepCost
	maxOrders := snap.maxOrders
	depositHexes := snap.depositHexes
	depositCosts := snap.depositCosts
	distToDeposit := snap.distToDeposit
	remTurns := snap.remTurns
	stunChance := snap.stunChance
	knownFields := snap.knownFields
	frontiers := snap.frontiers
	noKnownFieldFlowers := snap.noKnownFieldFlowers

	acted := make(map[arena.Coords]bool, len(ownBees))
	stationary := make(map[arena.Coords]bool, len(ownBees))

	var (
		threatenedDepositOrders  []*arena.Order
		safeDepositOrders        []*arena.Order
		highConfStealOrders      []scoredOrder
		mobileStealOrders        []scoredOrder
		tacticalAttackOrders     []scoredOrder
		contestedHarvestOrders   []*arena.Order
		uncontestedHarvestOrders []*arena.Order
		buildHiveOrder           *arena.Order
		spawnBatches             []spawnBatch
		wallAttackOrders         []*arena.Order
	)

	// 1A. Immediate FORAGE deposits for carrying bees adjacent to own hives.
	// Threatened deposits (adjacent to enemy bees) execute first so adjacent enemies
	// cannot stun/steal before we bank the flower.
	for _, bee := range ownBees {
		if ctx.Err() != nil {
			break
		}
		if !bee.hasFlower {
			continue
		}
		if isAdjacentToOwnHive(state, bee.pos, playerID) {
			ord := &arena.Order{
				Type:   arena.OrderForage,
				Player: playerID,
				Coords: bee.pos,
			}
			acted[bee.pos] = true
			stationary[bee.pos] = true
			if hasAdjacentEnemyBee(bee.pos, enemyBees) {
				threatenedDepositOrders = append(threatenedDepositOrders, ord)
			} else {
				safeDepositOrders = append(safeDepositOrders, ord)
			}
		}
	}
	safePendingDeposits := uint(len(safeDepositOrders))
	availableFlowers := state.PlayerFlowers(playerID) + safePendingDeposits

	// 1B-HIVE. Evaluate immediate forward BUILD_HIVE BEFORE normal harvesting and role locking
	// so a builder bee standing on a TerrainField at the center of a 4-6 field cluster converts
	// into a hive immediately instead of harvesting and delaying construction.
	estFPPGlobal := b.mem.estimatedFieldsPerPlayer(state, len(knownFields), len(frontiers))
	richnessPerPlayer := max(
		float64(len(knownFields)+len(frontiers)/3)/float64(max(1, state.NumPlayers)),
		estFPPGlobal,
	)
	targetHives := min(pol.maxTargetHives, max(2, int(richnessPerPlayer/pol.richnessHiveDivisor)))
	_, deadFieldsAll, survAll := b.mem.fieldSurvivalStats()
	survFactorAll := 1.0
	if deadFieldsAll >= 3 || (state.NumPlayers >= 4 && deadFieldsAll >= 2) {
		survFactorAll = survAll * survAll
	}
	leanFFAGlobal := isLeanFFALobby(state, b.mem, estFPPGlobal, survFactorAll, deadFieldsAll)
	if state.NumPlayers == 2 && (len(knownFields) >= 52 || estFPPGlobal >= 22.0) {
		targetHives = min(pol.maxTargetHives, max(targetHives, 9))
	} else if state.NumPlayers == 2 && (len(knownFields) >= 44 || estFPPGlobal >= 18.0) {
		targetHives = min(pol.maxTargetHives, max(targetHives, 8))
	} else if state.NumPlayers == 2 && (len(knownFields) >= 34 || estFPPGlobal >= 15.0) {
		targetHives = min(pol.maxTargetHives, max(targetHives, 7))
	} else if state.NumPlayers == 2 && (len(knownFields) >= 24 || estFPPGlobal >= 12.0) {
		targetHives = min(pol.maxTargetHives, max(targetHives, 5))
	} else if state.NumPlayers == 3 && !leanFFAGlobal && estFPPGlobal >= 16.0 {
		targetHives = min(pol.maxTargetHives, max(targetHives, 7))
	} else if state.NumPlayers == 3 && !leanFFAGlobal && estFPPGlobal >= 12.5 {
		targetHives = min(pol.maxTargetHives, max(targetHives, 5))
	} else if state.NumPlayers == 4 && !leanFFAGlobal && estFPPGlobal >= 11.5 {
		targetHives = min(pol.maxTargetHives, max(targetHives, 7))
	} else if state.NumPlayers == 4 && !leanFFAGlobal && (len(knownFields) >= 28 || estFPPGlobal >= 8.0) {
		targetHives = min(pol.maxTargetHives, max(targetHives, 5))
	} else if state.NumPlayers >= 5 && !leanFFAGlobal && estFPPGlobal >= 9.0 {
		targetHives = min(pol.maxTargetHives, max(targetHives, 6))
	} else if state.NumPlayers >= 5 && !leanFFAGlobal && (len(knownFields) >= 24 || estFPPGlobal >= 6.5) {
		targetHives = min(pol.maxTargetHives, max(targetHives, 4))
	}
	minBeesNextHive := pol.minBeesForNextHive(len(ownHives))
	minBeesBuildGate := minBeesNextHive
	if len(ownHives) == 1 && !pol.isSolo && pol.minBeesSecondHiveRich > 0 && pol.minBeesSecondHiveRich < minBeesBuildGate {
		// Allow rushing Hive #2 at 4 bees when standing on a prime 4+ (or 3+ in 5P/6P) usable-adj cluster!
		minBeesBuildGate = pol.minBeesSecondHiveRich
	}
	var newlyBuiltHive arena.Coords
	hasNewlyBuiltHive := false
	if ctx.Err() == nil && !spec.forceSuppressHiv && state.Rules.HiveCost > 0 && availableFlowers >= state.Rules.HiveCost &&
		len(ownBees) >= minBeesBuildGate && len(ownHives) < targetHives && remTurns > 0 {
		if hiveBee, ok := pickForwardHiveCandidate(
			state, ownBees, ownHives, targetHives, acted, b.lockedHarvesters, b.mem, b.topo,
			knownFields, frontiers, distToDeposit, staticBlocked, enemyWalls, remTurns, enemyBees, enemyHives, state.Rules,
			b.lastHiveAnchor, b.hasLastHiveAnchor, pol,
		); ok {
			buildHiveOrder = &arena.Order{
				Type:   arena.OrderBuildHive,
				Player: playerID,
				Coords: hiveBee,
			}
			newlyBuiltHive = hiveBee
			hasNewlyBuiltHive = true
			b.hasLastHiveAnchor = false
			acted[hiveBee] = true
			stationary[hiveBee] = true
			sbCopy := make(map[arena.Coords]bool, len(staticBlocked)+1)
			for k, v := range staticBlocked {
				sbCopy[k] = v
			}
			sbCopy[hiveBee] = true
			staticBlocked = sbCopy
			availableFlowers -= state.Rules.HiveCost
			hivesCopy := make([]arena.Coords, len(ownHives)+1)
			copy(hivesCopy, ownHives)
			hivesCopy[len(ownHives)] = hiveBee
			ownHives = hivesCopy
			slices.SortFunc(ownHives, compareCoords)
			depositHexes = collectDepositHexes(b.mem, ownHives, staticBlocked)
			depositCosts = depositSourceCosts(depositHexes, enemyBees, wallStepCost)
			distToDeposit = distanceFieldWeightedWithCosts(b.mem, depositHexes, depositCosts, staticBlocked, enemyWalls, wallStepCost)
		}
	}

	// 1B-ROLES. Run Role Assignment & Endgame State Machine:
	// locks stationary Hive Harvesters, Bodyguards, Remote Patch Collectors (Hold vs. Tactical Relay),
	// Enemy Hive Denial Blockers, and Endgame Harassers.
	rs := b.computeRoleState(
		state, playerID, ownBees, ownHives, enemyBees, enemyHives,
		knownFields, frontiers, distToDeposit, staticBlocked, occupied, targetHives, remTurns, stunChance, pol,
	)
	pol.dominantOpp = rs.dominantOpp
	pol.protectLead2P = pol.is2P && remTurns <= 150 && rs.ourProjected > rs.bestEnemyProjected+8.0
	if rs.comfortableTop2 {
		pol.guardBonus++
		pol.carrierSafetyMult = max(pol.carrierSafetyMult, 1.08)
	}
	for pos := range rs.lockedStationary {
		acted[pos] = true
		stationary[pos] = true
	}

	// 1B-ANCHOR. If we didn't build immediately this turn, select the optimal forward hive anchor
	// BEFORE step 1B so the dispatched builder bee marches straight onto hiveAnchor without getting
	// sidetracked harvesting fields along the way (eliminating 50-turn builder-detour stalls!).
	var hiveAnchor arena.Coords
	hasHiveAnchor := false
	dispatchHiveBuilder := false
	var hiveBuilderPos arena.Coords
	hasHiveBuilder := false
	minBeesAfterBuild := pol.minBeesForNextHive(len(ownHives))
	minBeesAnchorGate := minBeesAfterBuild
	if len(ownHives) == 1 && !pol.isSolo && pol.minBeesSecondHiveRich > 0 && pol.minBeesSecondHiveRich < minBeesAnchorGate {
		minBeesAnchorGate = pol.minBeesSecondHiveRich
	}
	if ctx.Err() == nil && !hasNewlyBuiltHive && !pol.isSolo &&
		state.Rules.HiveCost > 0 && len(ownBees) >= minBeesAnchorGate && len(ownHives) < targetHives &&
		remTurns >= 160 {
		hiveAnchor, hasHiveAnchor = pickForwardHiveAnchor(
			state, ownBees, ownHives, targetHives, acted, b.lockedHarvesters, b.mem, b.topo,
			knownFields, frontiers, distToDeposit, staticBlocked, enemyWalls,
			remTurns, enemyBees, enemyHives, state.Rules,
			b.lastHiveAnchor, b.hasLastHiveAnchor, pol,
		)
		b.lastHiveAnchor = hiveAnchor
		b.hasLastHiveAnchor = hasHiveAnchor
		if hasHiveAnchor && (availableFlowers+10 >= state.Rules.HiveCost ||
			(pol.is2P && (len(knownFields) >= 26 || estFPPGlobal >= 12.0) && len(ownHives) >= 2 && len(ownBees) >= minBeesAfterBuild+2 && remTurns >= 220)) {
			dispatchHiveBuilder = true
			bestBD := infDist
			for _, bee := range ownBees {
				if acted[bee.pos] || bee.hasFlower || b.lockedHarvesters[bee.pos] {
					continue
				}
				if r := rs.roleByBee[bee.pos]; r == roleHiveHarvester || r == roleHiveHarvesterRecruit || r == roleCourier || r == roleCollector {
					continue
				}
				if d := bee.pos.Distance(hiveAnchor); !hasHiveBuilder || d < bestBD || (d == bestBD && compareCoords(bee.pos, hiveBuilderPos) < 0) {
					hasHiveBuilder = true
					bestBD = d
					hiveBuilderPos = bee.pos
				}
			}
		}
	}

	// 1B. Local FORAGE harvests vs immediate flower-stealing ATTACKs vs tactical Phase B stuns
	// for remaining unassigned mobile empty bees.
	emptyEnemyAttackers := make(map[arena.Coords]int)
	carrierAttackers := make(map[arena.Coords]int)
	for _, so := range rs.phaseBStuns {
		if so.order != nil {
			emptyEnemyAttackers[so.order.Coords.Neighbour(so.order.Direction)]++
		}
	}
	for _, so := range rs.phaseCSteals {
		if so.order != nil {
			carrierAttackers[so.order.Coords.Neighbour(so.order.Direction)]++
		}
	}
	for _, bee := range ownBees {
		if ctx.Err() != nil {
			break
		}
		if acted[bee.pos] || bee.hasFlower {
			continue
		}
		// Never sidetrack the dispatched hive builder into harvesting a flower on its way to hiveAnchor!
		if hasHiveBuilder && bee.pos == hiveBuilderPos {
			continue
		}
		// Bees moving into a dedicated role (recruits, couriers, blockers, bodyguards, collectors, harassers)
		// should not stop to harvest along the way (except opportunistic adjacent carrier steals!).
		assignedRole := rs.roleByBee[bee.pos]

		// Evaluate local FORAGE harvest (only for unassigned general foragers).
		harvestScore := -math.MaxFloat64
		isContestedHarvest := false
		if assignedRole == roleNone {
			if h := state.Hexes[bee.pos]; h != nil && h.Terrain == arena.TerrainField && h.Resources > 0 {
				depDist := lookupDist(distToDeposit, bee.pos)
				fieldTicks := fieldRemainingRegrowthTicks(state, 0, depDist)
				harv := harvestableAmount(state, b.mem, bee.pos, h.Resources, depDist, fieldTicks, ownHives, enemyBees, enemyHives, pol)
				if harv > 0 && canCompleteHarvestCycle(state, 0, depDist) {
					harvestScore = 100.0 / float64(depDist+2)
					if enemyBeeNear(bee.pos, enemyBees, 2) {
						harvestScore += 18.0
						isContestedHarvest = true
					}
					// In 2P zero-sum, killing an enemy-territory 1-flower regrowth seed is high-value.
					if pol.is2P && h.Resources == 1 && len(enemyHives) > 0 &&
						nearestDistance(bee.pos, enemyHives) < nearestDistance(bee.pos, ownHives) {
						harvestScore += 15.0
					}
				}
			}
		}

		// Evaluate adjacent ATTACK against flower-carrying enemy bees (Phase C steal) and
		// tactical empty enemy bees (Phase B crowd-control stun).
		stealScore := -math.MaxFloat64
		var stealDir arena.Direction
		var stealTarget arena.Coords
		tacticalScore := -math.MaxFloat64
		var tacticalDir arena.Direction
		var tacticalTarget arena.Coords

		beeDepDist := lookupDist(distToDeposit, bee.pos)
		if beeDepDist >= infDist {
			beeDepDist = 6
		}
		hasFreeAdjField := hasFreeAdjacentHarvestableField(state, b.mem, bee.pos, occupied, distToDeposit, ownHives, enemyBees, enemyHives, pol)

		for _, dir := range arena.AllDirections {
			n := bee.pos.Neighbour(dir)
			nh := state.Hexes[n]
			if nh == nil || nh.Entity == nil || nh.Entity.Player == playerID || nh.Entity.Type != arena.EntityBee {
				continue
			}
			if nh.Entity.HasFlower {
				sc := evalCarrierStealAttack(
					state, bee.pos, n, nh.Entity.Player, beeDepDist, enemyBees, enemyHives,
					carrierAttackers, hasFreeAdjField, stunChance, noKnownFieldFlowers || rs.isEndgame, remTurns, pol,
				)
				if sc > stealScore {
					stealScore = sc
					stealDir = dir
					stealTarget = n
				}
				continue
			}

			// Adjacent empty enemy bee: evaluate Phase B crowd-control stun.
			sc := evalEmptyEnemyAttack(
				state, bee.pos, n, nh, beeDepDist, ownCarriers,
				knownFields, occupied, distToDeposit, enemyBees, emptyEnemyAttackers, hasFreeAdjField, stunChance, pol,
			)
			if sc > tacticalScore {
				tacticalScore = sc
				tacticalDir = dir
				tacticalTarget = n
			}
		}

		if stealScore > -1e18 && stealScore > harvestScore &&
			(assignedRole == roleNone || assignedRole == roleHarasser || assignedRole == roleEnemyBlocker || assignedRole == roleBodyguard || stealScore >= 5.0) {
			so := scoredOrder{
				order: &arena.Order{
					Type:      arena.OrderAttack,
					Player:    playerID,
					Coords:    bee.pos,
					Direction: stealDir,
				},
				score: stealScore,
			}
			if isAdjacentToCoords(stealTarget, enemyHives) || countOpenEscapeNeighbors(state, stealTarget) <= 2 {
				highConfStealOrders = append(highConfStealOrders, so)
			} else {
				mobileStealOrders = append(mobileStealOrders, so)
			}
			carrierAttackers[stealTarget]++
			acted[bee.pos] = true
			stationary[bee.pos] = true
		} else if harvestScore > -1e18 && harvestScore >= tacticalScore {
			ord := &arena.Order{
				Type:   arena.OrderForage,
				Player: playerID,
				Coords: bee.pos,
			}
			if isContestedHarvest {
				contestedHarvestOrders = append(contestedHarvestOrders, ord)
			} else {
				uncontestedHarvestOrders = append(uncontestedHarvestOrders, ord)
			}
			acted[bee.pos] = true
			stationary[bee.pos] = true
		} else if tacticalScore > -1e18 && assignedRole == roleNone {
			tacticalAttackOrders = append(tacticalAttackOrders, scoredOrder{
				order: &arena.Order{
					Type:      arena.OrderAttack,
					Player:    playerID,
					Coords:    bee.pos,
					Direction: tacticalDir,
				},
				score: tacticalScore,
			})
			emptyEnemyAttackers[tacticalTarget]++
			acted[bee.pos] = true
			stationary[bee.pos] = true
		}
	}

	// 1C. hiveAnchor & dispatchHiveBuilder were pre-computed in 1B-ANCHOR above.

	// 2. Assign targets to remaining unacted empty bees (harvestable fields & carrying-enemy
	// interceptions -> frontiers -> preserved staging).
	var remainingEmpty []beeInfo
	var remainingCarrying []beeInfo
	for _, bee := range ownBees {
		if acted[bee.pos] {
			continue
		}
		if bee.hasFlower {
			remainingCarrying = append(remainingCarrying, bee)
		} else {
			remainingEmpty = append(remainingEmpty, bee)
		}
	}

	// Precompute per-bee shortest paths (cached on turnSnapshot when staticBlocked is unchanged).
	beeBFS := make(map[arena.Coords]bfsPaths, len(remainingEmpty))
	for _, bee := range remainingEmpty {
		if ctx.Err() != nil {
			break
		}
		if !hasNewlyBuiltHive {
			if cached, ok := snap.baseBeeBFS[bee.pos]; ok {
				beeBFS[bee.pos] = cached
				continue
			}
			paths := computeBFSWeighted(b.mem, bee.pos, staticBlocked, enemyWalls, wallStepCost)
			snap.baseBeeBFS[bee.pos] = paths
			beeBFS[bee.pos] = paths
		} else {
			beeBFS[bee.pos] = computeBFSWeighted(b.mem, bee.pos, staticBlocked, enemyWalls, wallStepCost)
		}
	}

	targetByBee, interceptBees := assignEmptyBeeTargets(
		remainingEmpty,
		beeBFS,
		b.mem,
		knownFields,
		frontiers,
		distToDeposit,
		staticBlocked,
		ownHives,
		enemyBees,
		enemyHives,
		carrierAttackers,
		hiveAnchor,
		dispatchHiveBuilder,
		rs,
		state,
		playerID,
		remTurns,
		stunChance,
		pol,
	)

	// Build exact shortest-path distance fields for each distinct assigned target so
	// move evaluation evaluates every candidate step and wall-break option accurately.
	targetDistFields := make(map[arena.Coords]map[arena.Coords]int)
	for _, goal := range targetByBee {
		if ctx.Err() != nil {
			break
		}
		if _, ok := targetDistFields[goal]; ok {
			continue
		}
		targetDistFields[goal] = distanceFieldWeighted(b.mem, []arena.Coords{goal}, staticBlocked, enemyWalls, wallStepCost)
	}

	// 3. Lookahead move selection with generalized multi-hop chain-move resolution (3+ bee chains),
	// deadlock-breaking priority yield chains, occupied-aware detours, and blocking-wall attacks.
	// Order threatened carrying bees first, then remaining carrying bees, then interceptors, then empty bees.
	slices.SortFunc(remainingCarrying, func(a, b beeInfo) int {
		aThreat := hasAdjacentEnemyBee(a.pos, enemyBees)
		bThreat := hasAdjacentEnemyBee(b.pos, enemyBees)
		if aThreat != bThreat {
			if aThreat {
				return -1
			}
			return 1
		}
		if c := cmp.Compare(lookupDist(distToDeposit, a.pos), lookupDist(distToDeposit, b.pos)); c != 0 {
			return c
		}
		return compareCoords(a.pos, b.pos)
	})
	slices.SortFunc(remainingEmpty, func(a, b beeInfo) int {
		aInt := interceptBees[a.pos]
		bInt := interceptBees[b.pos]
		if aInt != bInt {
			if aInt {
				return -1
			}
			return 1
		}
		return compareCoords(a.pos, b.pos)
	})

	movers := make([]beeInfo, 0, len(remainingCarrying)+len(remainingEmpty))
	movers = append(movers, remainingCarrying...)
	movers = append(movers, remainingEmpty...)

	moverSet := make(map[arena.Coords]bool, len(movers))
	moverByPos := make(map[arena.Coords]beeInfo, len(movers))
	for _, bee := range movers {
		moverSet[bee.pos] = true
		moverByPos[bee.pos] = bee
	}

	reservedDest := make(map[arena.Coords]bool, len(movers)+len(ownHives)*2)
	vacatedBy := make(map[arena.Coords]int, len(movers))
	unreliableVacate := make(map[arena.Coords]bool, len(movers))
	moved := make(map[arena.Coords]bool, len(movers))
	plannedMoves := make([]plannedMove, 0, len(movers))
	var nextDetours map[arena.Coords]detourEntry

	// recordPlannedMove appends mv to plannedMoves and tracks whether its vacated origin hex is
	// unreliable (the mover could be stunned at `from`, blocked by an enemy stepping onto `to`,
	// or chained behind an unreliable prerequisite). Followers avoid chaining into unreliable hexes
	// so a single stun/contest never cascades into multiple own-unit BLOCKED orders.
	recordPlannedMove := func(mv plannedMove) int {
		idx := len(plannedMoves)
		mv.origIdx = idx
		plannedMoves = append(plannedMoves, mv)
		reservedDest[mv.to] = true
		vacatedBy[mv.from] = idx
		moved[mv.from] = true
		if hasAdjacentEnemyBee(mv.from, enemyBees) || hasAdjacentEnemyBee(mv.to, enemyBees) ||
			(mv.prereq >= 0 && unreliableVacate[plannedMoves[mv.prereq].from]) {
			unreliableVacate[mv.from] = true
		}
		return idx
	}

	beeObjectiveDist := func(bee beeInfo, pos arena.Coords) int {
		if bee.hasFlower {
			return lookupDist(distToDeposit, pos)
		}
		goal, hasGoal := targetByBee[bee.pos]
		if !hasGoal {
			return infDist
		}
		if df, ok := targetDistFields[goal]; ok {
			return lookupDist(df, pos)
		}
		return pos.Distance(goal)
	}

	beeNeedsProgress := func(bee beeInfo) bool {
		if bee.hasFlower {
			return lookupDist(distToDeposit, bee.pos) > 0
		}
		goal, hasGoal := targetByBee[bee.pos]
		return hasGoal && bee.pos != goal && beeObjectiveDist(bee, bee.pos) > 0
	}

	// Strict total priority order for yielding so priority chains are always acyclic and
	// monotone (zero-slack & threatened carriers > carriers > interceptors > moving empty bees >
	// physically undepositable endgame carriers > staged/idle bees; closer wins ties).
	moverPriorityKey := func(bee beeInfo) (tier int, objDist int) {
		if !beeNeedsProgress(bee) {
			return -1, infDist
		}
		if bee.hasFlower {
			d := lookupDist(distToDeposit, bee.pos)
			// In final turns, demote physically undepositable carriers so they NEVER block live deposits!
			if state.Rules.MaxTurns > 0 && remTurns <= 25 && d < infDist && d+1 > int(remTurns) {
				return 0, d + 50
			}
			if state.Rules.MaxTurns > 0 && remTurns <= 25 && d >= 1 && d+1 <= int(remTurns) && d+1 >= int(remTurns)-1 {
				return 4, d
			}
			if hasAdjacentEnemyBee(bee.pos, enemyBees) {
				return 3, d
			}
			return 2, d
		}
		if interceptBees[bee.pos] {
			return 1, beeObjectiveDist(bee, bee.pos)
		}
		return 0, beeObjectiveDist(bee, bee.pos)
	}

	hasHigherYieldPriority := func(a, b beeInfo) bool {
		aTier, aDist := moverPriorityKey(a)
		bTier, bDist := moverPriorityKey(b)
		if aTier != bTier {
			return aTier > bTier
		}
		if aDist != bDist {
			return aDist < bDist
		}
		return compareCoords(a.pos, b.pos) < 0
	}

	// shouldSkipRecentDetourReverse prevents a bee that just detoured around a non-yielding
	// obstacle from bouncing straight back onto the still-blocked hex on the next turn.
	shouldSkipRecentDetourReverse := func(bee beeInfo, dest arena.Coords) bool {
		if len(b.recentDetourFrom) == 0 {
			return false
		}
		ent, ok := b.recentDetourFrom[bee.pos]
		if !ok || ent.from != dest || ent.hasFlower != bee.hasFlower {
			return false
		}
		goal, hasGoal := targetByBee[bee.pos]
		destScore := evalBeePosition(
			dest, bee.hasFlower, goal, hasGoal,
			b.mem, state, distToDeposit, targetDistFields, enemyBees, stationary, stunChance, remTurns, pol,
		)
		for _, ndir := range arena.AllDirections {
			nn := dest.Neighbour(ndir)
			if nn == bee.pos {
				continue
			}
			nnh := state.Hexes[nn]
			if nnh == nil || !nnh.Terrain.IsWalkable() || reservedDest[nn] {
				continue
			}
			if occupied[nn] {
				if _, wasVacated := vacatedBy[nn]; !wasVacated {
					continue
				}
			}
			nsc := evalBeePosition(
				nn, bee.hasFlower, goal, hasGoal,
				b.mem, state, distToDeposit, targetDistFields, enemyBees, stationary, stunChance, remTurns, pol,
			)
			if nsc > destScore+1e-6 {
				// Obstacle cleared: dest now has an open improving step forward.
				return false
			}
		}
		return true
	}

	runPullWave := func(waitForBetterChain bool) {
		for pass := 0; pass < len(movers); pass++ {
			if ctx.Err() != nil {
				break
			}
			progressed := false
			for _, bee := range movers {
				if ctx.Err() != nil {
					break
				}
				if moved[bee.pos] {
					continue
				}
				goal, hasGoal := targetByBee[bee.pos]
				stayScore := evalBeePosition(
					bee.pos, bee.hasFlower, goal, hasGoal,
					b.mem, state, distToDeposit, targetDistFields, enemyBees, stationary, stunChance, remTurns, pol,
				)
				bestScore := stayScore
				if len(enemyWalls) > 0 {
					if _, wallScore, ok := bestEnemyWallAttack(
						bee, goal, hasGoal, state, occupied, distToDeposit, targetDistFields, ownHives, enemyWalls, wallBreakTurns, stayScore,
					); ok && wallScore > bestScore {
						bestScore = wallScore
					}
				}
				var bestMove plannedMove
				found := false
				bestPendingFriendlyScore := -math.MaxFloat64

				for _, dir := range arena.AllDirections {
					dest := bee.pos.Neighbour(dir)
					nh := state.Hexes[dest]
					if nh == nil || !nh.Terrain.IsWalkable() || reservedDest[dest] {
						continue
					}
					if shouldSkipRecentDetourReverse(bee, dest) {
						continue
					}
					prereq := -1
					if occupied[dest] {
						idx, wasVacated := vacatedBy[dest]
						if !wasVacated || unreliableVacate[dest] {
							if !wasVacated && waitForBetterChain && moverSet[dest] && !moved[dest] && !hasAdjacentEnemyBee(dest, enemyBees) {
								pendingScore := evalBeePosition(
									dest, bee.hasFlower, goal, hasGoal,
									b.mem, state, distToDeposit, targetDistFields, enemyBees, stationary, stunChance, remTurns, pol,
								)
								if pendingScore > bestPendingFriendlyScore {
									bestPendingFriendlyScore = pendingScore
								}
							}
							continue
						}
						prereq = idx
					}
					sc := evalBeePosition(
						dest, bee.hasFlower, goal, hasGoal,
						b.mem, state, distToDeposit, targetDistFields, enemyBees, stationary, stunChance, remTurns, pol,
					)
					// Anti-oscillation hysteresis: scaled by player-count profile (stronger in 5P/6P
					// crowded arenas to prevent central-cluster oscillation/stun-locks!).
					if len(b.lastMoveFrom) > 0 {
						if prev, ok := b.lastMoveFrom[bee.pos]; ok && prev.from == dest && prev.hasFlower == bee.hasFlower {
							oscPen := pol.oscillationPenalty
							if oscPen <= 0 {
								oscPen = 5.0
							}
							sc -= oscPen
						}
					}
					if sc > bestScore+1e-6 {
						bestScore = sc
						bestMove = plannedMove{
							from:   bee.pos,
							to:     dest,
							dir:    dir,
							score:  sc,
							bee:    bee,
							prereq: prereq,
						}
						found = true
					}
				}

				if found {
					if waitForBetterChain && bestPendingFriendlyScore > bestMove.score+1.0 {
						continue
					}
					recordPlannedMove(bestMove)
					progressed = true
				}
			}
			if !progressed {
				break
			}
		}
	}

	// Generalized iterative wave resolution:
	// Phase 0 (waitForBetterChain=true) resolves arbitrary-length chains (3+ bees in corridors
	// or around hives) while preventing a trailing bee from taking a minor sideways step when
	// a friendly mover ahead of it can vacate a strictly better hex.
	// Phase 1 (waitForBetterChain=false) resolves any remaining bees whose neighbor stayed put.
	runPullWave(true)
	runPullWave(false)

	// Phase 2: Deadlock resolution for remaining unmoved bees that still need to make progress.
	//   2A) Multi-hop priority yield chains: a blocked higher-priority bee (e.g., carrying bee
	//       leaving a field) pushes a shortest chain of 1+ lower-priority unmoved friendly bees
	//       into an adjacent free/vacated hex, vacating the desired hex so the blocked bee
	//       advances on the same turn (followed immediately by pull-chain resolution for trailing bees).
	//   2B) Occupied-aware dynamic detour: if blocked by non-yielding obstacles (stationary bees,
	//       enemy bees, or higher-priority units), route around currently occupied hexes via
	//       distanceFieldDynamic so bees cleanly bypass traffic jams without stalling.
	priorityOrder := append([]beeInfo(nil), movers...)
	slices.SortFunc(priorityOrder, func(a, b beeInfo) int {
		if a.pos == b.pos {
			return 0
		}
		if hasHigherYieldPriority(a, b) {
			return -1
		}
		return 1
	})

	// Phase 2A: Multi-hop priority yield chains.
	for pass := 0; pass < len(priorityOrder); pass++ {
		if ctx.Err() != nil {
			break
		}
		progressed := false
		for _, bee := range priorityOrder {
			if ctx.Err() != nil {
				break
			}
			if moved[bee.pos] || !beeNeedsProgress(bee) {
				continue
			}
			goal, hasGoal := targetByBee[bee.pos]
			stayScore := evalBeePosition(
				bee.pos, bee.hasFlower, goal, hasGoal,
				b.mem, state, distToDeposit, targetDistFields, enemyBees, stationary, stunChance, remTurns, pol,
			)
			minScore := stayScore
			if len(enemyWalls) > 0 {
				if _, wallScore, ok := bestEnemyWallAttack(
					bee, goal, hasGoal, state, occupied, distToDeposit, targetDistFields, ownHives, enemyWalls, wallBreakTurns, stayScore,
				); ok && wallScore > minScore {
					minScore = wallScore
				}
			}

			// Collect unmoved lower-priority friendly neighbors that strictly improve bee's position.
			type blockedCand struct {
				pos   arena.Coords
				dir   arena.Direction
				score float64
			}
			var cands []blockedCand
			for _, dir := range arena.AllDirections {
				dest := bee.pos.Neighbour(dir)
				if reservedDest[dest] || !moverSet[dest] || moved[dest] {
					continue
				}
				blocker := moverByPos[dest]
				if !hasHigherYieldPriority(bee, blocker) {
					continue
				}
				sc := evalBeePosition(
					dest, bee.hasFlower, goal, hasGoal,
					b.mem, state, distToDeposit, targetDistFields, enemyBees, stationary, stunChance, remTurns, pol,
				)
				if sc > minScore+1e-6 {
					cands = append(cands, blockedCand{pos: dest, dir: dir, score: sc})
				}
			}
			if len(cands) == 0 {
				continue
			}
			slices.SortFunc(cands, func(a, b blockedCand) int {
				if c := cmp.Compare(b.score, a.score); c != 0 {
					return c
				}
				return compareCoords(a.pos, b.pos)
			})

			for _, cand := range cands {
				// BFS from cand.pos through lower-priority unmoved friendly movers to the
				// shortest-hop free/vacated walkable hex.
				type bfsNode struct {
					pos   arena.Coords
					depth int
				}
				parent := map[arena.Coords]arena.Coords{cand.pos: bee.pos}
				visited := map[arena.Coords]bool{bee.pos: true, cand.pos: true}
				queue := []bfsNode{{pos: cand.pos, depth: 0}}

				bestExitDepth := infDist
				bestExitScore := -math.MaxFloat64
				var bestExitPos arena.Coords
				var bestExitFrom arena.Coords
				foundExit := false

				for head := 0; head < len(queue); head++ {
					cur := queue[head]
					if cur.depth+1 > bestExitDepth {
						break
					}
					curBee := moverByPos[cur.pos]
					curGoal, curHasGoal := targetByBee[cur.pos]

					for _, dir := range arena.AllDirections {
						next := cur.pos.Neighbour(dir)
						if next == bee.pos {
							continue
						}
						nh := state.Hexes[next]
						if nh == nil || !nh.Terrain.IsWalkable() || reservedDest[next] {
							continue
						}
						_, wasVacated := vacatedBy[next]
						if !occupied[next] || (wasVacated && !unreliableVacate[next]) {
							// Valid free/safely-vacated exit for curBee!
							sc := evalBeePosition(
								next, curBee.hasFlower, curGoal, curHasGoal,
								b.mem, state, distToDeposit, targetDistFields, enemyBees, stationary, stunChance, remTurns, pol,
							)
							// Prefer stepping sideways out of bee's forward lane when multiple exits exist.
							beeNextScore := evalBeePosition(
								next, bee.hasFlower, goal, hasGoal,
								b.mem, state, distToDeposit, targetDistFields, enemyBees, stationary, stunChance, remTurns, pol,
							)
							if beeNextScore > stayScore+1e-6 {
								sc -= 5.0
							}
							if !foundExit || cur.depth+1 < bestExitDepth ||
								(cur.depth+1 == bestExitDepth && (sc > bestExitScore+1e-6 ||
									(math.Abs(sc-bestExitScore) <= 1e-6 && compareCoords(next, bestExitPos) < 0))) {
								foundExit = true
								bestExitDepth = cur.depth + 1
								bestExitScore = sc
								bestExitPos = next
								bestExitFrom = cur.pos
							}
							continue
						}
						// Otherwise, extend yield chain through another unmoved lower-priority friendly mover.
						if !visited[next] && moverSet[next] && !moved[next] {
							nextBee := moverByPos[next]
							if hasHigherYieldPriority(bee, nextBee) {
								visited[next] = true
								parent[next] = cur.pos
								queue = append(queue, bfsNode{pos: next, depth: cur.depth + 1})
							}
						}
					}
				}

				if !foundExit {
					continue
				}

				// Reconstruct chain: [cand.pos, ..., bestExitFrom] -> bestExitPos.
				// Emit tail-first so every move's prereq < origIdx strictly holds.
				chain := make([]arena.Coords, 0, bestExitDepth)
				for p := bestExitFrom; p != bee.pos; p = parent[p] {
					chain = append(chain, p)
				}
				// chain is currently [bestExitFrom, ..., cand.pos] — already tail-first!
				dest := bestExitPos
				prereq := -1
				if idx, wasVacated := vacatedBy[dest]; wasVacated {
					prereq = idx
				}
				for _, fromPos := range chain {
					mvBee := moverByPos[fromPos]
					mvGoal, mvHasGoal := targetByBee[fromPos]
					mvDir := directionBetween(fromPos, dest)
					mvScore := evalBeePosition(
						dest, mvBee.hasFlower, mvGoal, mvHasGoal,
						b.mem, state, distToDeposit, targetDistFields, enemyBees, stationary, stunChance, remTurns, pol,
					)
					idx := recordPlannedMove(plannedMove{
						from:   fromPos,
						to:     dest,
						dir:    mvDir,
						score:  mvScore,
						bee:    mvBee,
						prereq: prereq,
					})
					prereq = idx
					dest = fromPos
				}

				// Now emit bee's own move into cand.pos (which was just vacated by cand.pos's yield move).
				recordPlannedMove(plannedMove{
					from:   bee.pos,
					to:     cand.pos,
					dir:    cand.dir,
					score:  cand.score,
					bee:    bee,
					prereq: prereq,
				})

				// Immediately allow any waiting followers behind bee.pos to pull in on the same turn.
				runPullWave(false)
				progressed = true
				break
			}
		}
		if !progressed {
			break
		}
	}

	// Phase 2B: Occupied-aware dynamic detour for any remaining blocked movers (e.g., blocked by
	// enemy bees, stationary foraging friendly bees, or reserved hexes).
	for _, bee := range priorityOrder {
		if ctx.Err() != nil {
			break
		}
		if moved[bee.pos] || !beeNeedsProgress(bee) {
			continue
		}
		goal, hasGoal := targetByBee[bee.pos]
		stayScore := evalBeePosition(
			bee.pos, bee.hasFlower, goal, hasGoal,
			b.mem, state, distToDeposit, targetDistFields, enemyBees, stationary, stunChance, remTurns, pol,
		)
		if len(enemyWalls) > 0 {
			if _, wallScore, ok := bestEnemyWallAttack(
				bee, goal, hasGoal, state, occupied, distToDeposit, targetDistFields, ownHives, enemyWalls, wallBreakTurns, stayScore,
			); ok && wallScore > stayScore+1e-6 {
				continue
			}
		}

		// Quick check: must have at least one walkable free/safely-vacated unreserved neighbor.
		hasOpenStep := false
		for _, dir := range arena.AllDirections {
			dest := bee.pos.Neighbour(dir)
			nh := state.Hexes[dest]
			if nh == nil || !nh.Terrain.IsWalkable() || reservedDest[dest] {
				continue
			}
			if occupied[dest] {
				if _, wasVacated := vacatedBy[dest]; !wasVacated || unreliableVacate[dest] {
					continue
				}
			}
			hasOpenStep = true
			break
		}
		if !hasOpenStep {
			continue
		}

		softBlocked := make(map[arena.Coords]bool, len(occupied)+len(reservedDest))
		for pos := range occupied {
			if pos == bee.pos {
				continue
			}
			if _, wasVacated := vacatedBy[pos]; !wasVacated || unreliableVacate[pos] {
				softBlocked[pos] = true
			}
		}
		for pos := range reservedDest {
			if pos != bee.pos {
				softBlocked[pos] = true
			}
		}

		var sources []arena.Coords
		if bee.hasFlower {
			sources = depositHexes
		} else {
			sources = []arena.Coords{goal}
		}
		dynDist := distanceFieldDynamic(b.mem, sources, staticBlocked, enemyWalls, wallStepCost, softBlocked, 10)
		curDyn := lookupDist(dynDist, bee.pos)
		if curDyn >= infDist {
			continue
		}

		bestDyn := curDyn
		bestEval := -math.MaxFloat64
		var bestMove plannedMove
		found := false

		for _, dir := range arena.AllDirections {
			dest := bee.pos.Neighbour(dir)
			nh := state.Hexes[dest]
			if nh == nil || !nh.Terrain.IsWalkable() || reservedDest[dest] {
				continue
			}
			prereq := -1
			if occupied[dest] {
				idx, wasVacated := vacatedBy[dest]
				if !wasVacated || unreliableVacate[dest] {
					continue
				}
				prereq = idx
			}
			if len(b.recentDetourFrom) > 0 {
				if ent, ok := b.recentDetourFrom[bee.pos]; ok && ent.from == dest && ent.hasFlower == bee.hasFlower {
					continue
				}
			}
			dDest := lookupDist(dynDist, dest)
			if dDest >= curDyn {
				continue
			}
			sc := evalBeePosition(
				dest, bee.hasFlower, goal, hasGoal,
				b.mem, state, distToDeposit, targetDistFields, enemyBees, stationary, stunChance, remTurns, pol,
			)
			if !found || dDest < bestDyn || (dDest == bestDyn && sc > bestEval+1e-6) {
				found = true
				bestDyn = dDest
				bestEval = sc
				bestMove = plannedMove{
					from:   bee.pos,
					to:     dest,
					dir:    dir,
					score:  sc,
					bee:    bee,
					prereq: prereq,
				}
			}
		}

		if found {
			recordPlannedMove(bestMove)
			if beeObjectiveDist(bee, bestMove.to) >= beeObjectiveDist(bee, bee.pos) {
				if nextDetours == nil {
					nextDetours = make(map[arena.Coords]detourEntry, 4)
				}
				nextDetours[bestMove.to] = detourEntry{from: bee.pos, hasFlower: bee.hasFlower}
			}
			runPullWave(false)
		}
	}

	b.recentDetourFrom = nextDetours
	b.recentDetourTurn = state.Turn
	if len(plannedMoves) > 0 {
		nextLastMove := make(map[arena.Coords]detourEntry, len(plannedMoves))
		for _, mv := range plannedMoves {
			nextLastMove[mv.to] = detourEntry{from: mv.from, hasFlower: mv.bee.hasFlower}
		}
		b.lastMoveFrom = nextLastMove
		b.lastMoveTurn = state.Turn
	} else {
		b.lastMoveFrom = nil
	}

	// Remaining unmoved bees: emit ATTACK against adjacent blocking enemy walls when beneficial,
	// or break out through an adjacent friendly wall if completely boxed in with no valid moves.
	for _, bee := range movers {
		if ctx.Err() != nil {
			break
		}
		if moved[bee.pos] || (len(enemyWalls) == 0 && len(friendlyWalls) == 0) {
			continue
		}
		goal, hasGoal := targetByBee[bee.pos]
		if len(enemyWalls) > 0 {
			stayScore := evalBeePosition(
				bee.pos, bee.hasFlower, goal, hasGoal,
				b.mem, state, distToDeposit, targetDistFields, enemyBees, stationary, stunChance, remTurns, pol,
			)
			if wallDir, wallScore, ok := bestEnemyWallAttack(
				bee, goal, hasGoal, state, occupied, distToDeposit, targetDistFields, ownHives, enemyWalls, wallBreakTurns, stayScore,
			); ok && wallScore > stayScore+1e-6 {
				wallAttackOrders = append(wallAttackOrders, &arena.Order{
					Type:      arena.OrderAttack,
					Player:    playerID,
					Coords:    bee.pos,
					Direction: wallDir,
				})
				moved[bee.pos] = true
				stationary[bee.pos] = true
				continue
			}
		}
		if len(friendlyWalls) > 0 {
			if wallDir, ok := bestFriendlyWallBreakout(
				bee, goal, hasGoal, state, occupied, vacatedBy, ownHives, knownFields, friendlyWalls,
			); ok {
				wallAttackOrders = append(wallAttackOrders, &arena.Order{
					Type:      arena.OrderAttack,
					Player:    playerID,
					Coords:    bee.pos,
					Direction: wallDir,
				})
				moved[bee.pos] = true
				stationary[bee.pos] = true
			}
		}
	}

	// Free idle-bee harassment: any remaining unacted, unmoved empty bee attacks an adjacent
	// enemy bee at zero opportunity cost: carrier steals route to Phase C2, while non-carrier pokes
	// route strictly to Tail (rs.idleHarassStuns) so they NEVER delay relays, steals, or economy!
	if pol.allowIdleEnemyHarass && len(enemyBees) > 0 {
		for _, bee := range movers {
			if ctx.Err() != nil {
				break
			}
			if moved[bee.pos] || acted[bee.pos] || bee.hasFlower {
				continue
			}
			var bestDir arena.Direction
			var bestTarget arena.Coords
			bestVal := -1.0
			bestIsCarrier := false
			for _, dir := range arena.AllDirections {
				n := bee.pos.Neighbour(dir)
				nh := state.Hexes[n]
				if nh == nil || nh.Entity == nil || nh.Entity.Player == playerID || nh.Entity.Type != arena.EntityBee {
					continue
				}
				if !nh.Entity.HasFlower && emptyEnemyAttackers[n] > 0 {
					continue
				}
				if nh.Entity.HasFlower && carrierAttackers[n] >= 2 {
					continue
				}
				// In 3P+ FFA, only expend non-carrier tail pokes against the dominant leader or
				// an enemy sitting directly on an alive flower field (no pointless non-leader wars).
				if pol.isFFA && !nh.Entity.HasFlower {
					onField := nh.Terrain == arena.TerrainField && nh.Resources > 0
					isLeader := pol.dominantOpp >= 0 && nh.Entity.Player == pol.dominantOpp
					if !onField && !isLeader {
						continue
					}
				}
				val := 10.0
				if nh.Entity.HasFlower {
					val = 100.0
				} else if nh.Terrain == arena.TerrainField && nh.Resources > 0 {
					val = 30.0
				} else if countOpenEscapeNeighbors(state, n) <= 2 {
					val = 15.0
				}
				if val > bestVal {
					bestVal = val
					bestDir = dir
					bestTarget = n
					bestIsCarrier = nh.Entity.HasFlower
				}
			}
			if bestVal > 0 {
				so := scoredOrder{
					order: &arena.Order{
						Type:      arena.OrderAttack,
						Player:    playerID,
						Coords:    bee.pos,
						Direction: bestDir,
					},
					score: bestVal,
				}
				if bestIsCarrier {
					mobileStealOrders = append(mobileStealOrders, so)
					carrierAttackers[bestTarget]++
					moved[bee.pos] = true
					stationary[bee.pos] = true
				} else {
					rs.idleHarassStuns = append(rs.idleHarassStuns, so)
					emptyEnemyAttackers[bestTarget]++
				}
			}
		}
	}

	// 4. Economic SPAWN evaluation onto hexes that are currently empty AND not reserved by any move.
	// Reserve HiveCost cleanly when a builder is approaching an uncontested anchor so Hive #2/#3/#4
	// land on tempo (T40-T48 for Hive #2 across 2P-6P!) without starving bee spawning on distant anchors.
	ownHiveAdjAliveCount := 0
	seenOwnAdj := make(map[arena.Coords]bool, len(ownHives)*6)
	for _, hv := range ownHives {
		for _, n := range hv.Neighbours() {
			if seenOwnAdj[n] {
				continue
			}
			if kh, ok := b.mem.known[n]; ok && kh.terrain == arena.TerrainField && kh.resources > 0 {
				seenOwnAdj[n] = true
				ownHiveAdjAliveCount++
			}
		}
	}
	hiveReserve := uint(0)
	anchorUsableAdj := 0
	if hasHiveAnchor {
		anchorUsableAdj = analyzeHiveAdjacentFields(hiveAnchor, state, b.mem, ownHives, enemyHives, ownBees, enemyBees).usableNewAdj
	}
	canReserveForHive := len(ownBees) >= minBeesAfterBuild ||
		(len(ownHives) == 1 && len(ownBees) >= minBeesAnchorGate &&
			(availableFlowers+6 >= state.Rules.HiveCost || (!pol.isSolo && anchorUsableAdj >= 4 && availableFlowers+7 >= state.Rules.HiveCost)))
	if !spec.forceSuppressHiv && hasHiveAnchor && canReserveForHive && state.Rules.HiveCost > 0 {
		anchorDist := infDist
		for _, bee := range ownBees {
			if !acted[bee.pos] && !bee.hasFlower && !b.lockedHarvesters[bee.pos] {
				if d := bee.pos.Distance(hiveAnchor); d < anchorDist {
					anchorDist = d
				}
			}
		}
		maxReserveDist := 7
		if len(ownHives) == 1 {
			maxReserveDist = 9
			if pol.isCrowded5P6P && len(ownBees) >= 5 {
				maxReserveDist = 11
			}
		} else if len(ownHives) >= 3 {
			maxReserveDist = 6
		}
		if pol.is2P && (len(knownFields) >= 26 || estFPPGlobal >= 12.0) && len(ownHives) >= 2 && len(ownBees) >= minBeesAfterBuild+2 && remTurns >= 220 {
			maxReserveDist = max(maxReserveDist, 9)
			if len(ownHives) == 2 {
				maxReserveDist = 10
			}
		}
		anchorContested := enemyBeeNear(hiveAnchor, enemyBees, 1) && anchorDist > 2
		thinPad := 4
		if pol.isCrowded5P6P {
			thinPad = 0
		} else if pol.is3P4P {
			thinPad = 2
		}
		thinArmy := len(ownHives) >= 2 && anchorDist > 2 &&
			(len(ownBees) < ownHiveAdjAliveCount+thinPad || (pol.is2P && len(ownBees)+7 < b.mem.maxObservedEnemyBees()))
		if pol.isCrowded5P6P && len(ownBees) >= minBeesAfterBuild {
			thinArmy = false
		}
		if spec.forceAllowHive {
			maxReserveDist = max(maxReserveDist, 12)
			thinArmy = false
		}
		builderClose := anchorDist <= maxReserveDist && !anchorContested && !thinArmy
		if builderClose {
			switch {
			case pol.is2P:
				hiveReserve = state.Rules.HiveCost
			case pol.is3P4P || state.NumPlayers == 5:
				// In 4P-5P once Hive #2 is built (or once enough bees/flowers exist for Hive #2),
				// reserve HiveCost cleanly so excess mobile spawns do not stall Hive #3-#5!
				if (state.NumPlayers >= 4 && len(ownHives) >= 2) || len(ownBees) >= minBeesAfterBuild+1 || availableFlowers+6 >= state.Rules.HiveCost {
					hiveReserve = state.Rules.HiveCost
				}
			default: // 6P (symmetric): reserve promptly for Hive #2 so we claim our flank ranch before rivals!
				if (len(ownHives) == 1 && (b.mem.seedVerified || b.mem.sym.locked || len(frontiers) <= 12)) ||
					len(ownBees) >= minBeesAfterBuild+1 || availableFlowers+6 >= state.Rules.HiveCost {
					hiveReserve = state.Rules.HiveCost
				}
			}
		}
	}
	spawnFlowers := uint(0)
	if availableFlowers > hiveReserve {
		spawnFlowers = availableFlowers - hiveReserve
	}
	// Newly spawned bees execute a same-turn FORAGE (if on a harvestable field) or a valid
	// same-turn MOVE into an unoccupied, unreserved walkable hex (per GAME_SPEC.md).
	if ctx.Err() == nil && shouldSpawnBee(state, b.mem, len(ownBees), ownHives, enemyHives, knownFields, frontiers, distToDeposit, enemyBees, spawnFlowers, remTurns, pol) {
		beeCost := state.Rules.BeeCost
		curBees := len(ownBees)
		for _, hivePos := range ownHives {
			if ctx.Err() != nil {
				break
			}
			if hasNewlyBuiltHive && hivePos == newlyBuiltHive && hasAdjacentEnemyBee(hivePos, enemyBees) {
				// Avoid speculative same-turn SPAWN from a just-built hive if an adjacent enemy could stun BUILD_HIVE.
				continue
			}
			if beeCost == 0 || spawnFlowers < beeCost {
				break
			}
			if !shouldSpawnBee(state, b.mem, curBees, ownHives, enemyHives, knownFields, frontiers, distToDeposit, enemyBees, spawnFlowers, remTurns, pol) {
				break
			}
			dir, spawnPos, ok := pickBestSpawnNeighbor(state, b.mem, hivePos, occupied, reservedDest, knownFields, frontiers)
			if !ok {
				continue
			}
			batch := spawnBatch{
				spawn: &arena.Order{
					Type:      arena.OrderSpawn,
					Player:    playerID,
					Coords:    hivePos,
					Direction: dir,
				},
			}
			reservedDest[spawnPos] = true
			availableFlowers -= beeCost
			spawnFlowers -= beeCost
			curBees++

			// Same-turn activation: a newly spawned bee is a new entity not yet in `acted`,
			// so it can execute a FORAGE or MOVE in the next round of the same turn.
			safeSpawnFollowUp := !hasAdjacentEnemyBee(spawnPos, enemyBees) &&
				(len(enemyHives) == 0 || nearestDistance(spawnPos, enemyHives) > 2) &&
				!(hasNewlyBuiltHive && hivePos == newlyBuiltHive)
			if safeSpawnFollowUp {
				spawnDepDist := lookupDist(distToDeposit, spawnPos)
				spawnFieldTicks := fieldRemainingRegrowthTicks(state, 0, spawnDepDist)
				if dh := state.Hexes[spawnPos]; dh != nil && dh.Terrain == arena.TerrainField &&
					canCompleteHarvestCycle(state, 0, spawnDepDist) &&
					harvestableAmount(state, b.mem, spawnPos, dh.Resources, spawnDepDist, spawnFieldTicks, ownHives, enemyBees, enemyHives, pol) > 0 {
					batch.followUp = &arena.Order{
						Type:   arena.OrderForage,
						Player: playerID,
						Coords: spawnPos,
					}
				} else if moveDir, moveDest, canMove := pickSpawnedBeeMove(
					spawnPos, state, b.mem, occupied, reservedDest, staticBlocked, enemyWalls,
					wallStepCost, knownFields, frontiers, distToDeposit, targetDistFields,
					ownHives, enemyBees, enemyHives, stationary, stunChance, pol,
				); canMove {
					batch.followUp = &arena.Order{
						Type:      arena.OrderMove,
						Player:    playerID,
						Coords:    spawnPos,
						Direction: moveDir,
					}
					reservedDest[moveDest] = true
				}
			}
			spawnBatches = append(spawnBatches, batch)
		}
	}

	// Sort combat orders within each tier by descending tactical value (deterministic tie-break).
	sortScoredOrders := func(list []scoredOrder) {
		slices.SortFunc(list, func(a, b scoredOrder) int {
			if c := cmp.Compare(b.score, a.score); c != 0 {
				return c
			}
			return compareCoords(a.order.Coords, b.order.Coords)
		})
	}
	allPhaseBStuns := make([]scoredOrder, 0, len(rs.phaseBStuns)+len(tacticalAttackOrders))
	allPhaseBStuns = append(allPhaseBStuns, rs.phaseBStuns...)
	allPhaseBStuns = append(allPhaseBStuns, tacticalAttackOrders...)
	sortScoredOrders(allPhaseBStuns)

	allPhaseCSteals := make([]scoredOrder, 0, len(rs.phaseCSteals)+len(highConfStealOrders)+len(mobileStealOrders))
	allPhaseCSteals = append(allPhaseCSteals, rs.phaseCSteals...)
	allPhaseCSteals = append(allPhaseCSteals, highConfStealOrders...)
	allPhaseCSteals = append(allPhaseCSteals, mobileStealOrders...)
	sortScoredOrders(allPhaseCSteals)

	// 4B. Same-Turn Multi-Hop Courier Relay & Zero-Cost Idle-Deposit-Hex Handoff:
	// Computed BEFORE splitting plannedMoves so every carrier move feeding a dynamic relay is
	// elevated into Phase A1 (strictly executing before Phase C1b relay-takes!).
	// Requires dist > 2 from enemies on the receiver hex (preventing next-turn enemy steals on
	// relayed Hive Harvesters!), EXCEPT emergency endgame save relays when a carrier is 1 turn
	// short of depositing before MaxTurns (depDist == remTurns)!
	var dynamicRelayOrders []*arena.Order
	var postForageRelayOrders []*arena.Order
	var buildWallOrders []*arena.Order
	var wallBuiltBy map[arena.Coords]bool
	relayUsedReceiver := make(map[arena.Coords]bool)
	relayFedMoveIdx := make(map[int]bool)
	if ctx.Err() == nil && state.NumPlayers > 1 && len(ownBees) >= 4 {
		emittedAction := make(map[arena.Coords]bool, len(ownBees))
		for _, o := range rs.harvesterThreatDep {
			if o != nil {
				emittedAction[o.Coords] = true
			}
		}
		for _, o := range threatenedDepositOrders {
			if o != nil {
				emittedAction[o.Coords] = true
			}
		}
		for _, mv := range plannedMoves {
			emittedAction[mv.from] = true
		}
		for _, so := range allPhaseBStuns {
			if so.order != nil {
				emittedAction[so.order.Coords] = true
			}
		}
		for _, rp := range rs.relayPlans {
			if rp.harvestNow {
				emittedAction[rp.collectorPos] = true
			}
			for _, cp := range rp.couriers {
				emittedAction[cp] = true
			}
		}
		for _, so := range allPhaseCSteals {
			if so.order != nil {
				emittedAction[so.order.Coords] = true
			}
		}
		for _, o := range rs.harvesterDeposits {
			if o != nil {
				emittedAction[o.Coords] = true
			}
		}
		for _, o := range safeDepositOrders {
			if o != nil {
				emittedAction[o.Coords] = true
			}
		}
		if buildHiveOrder != nil {
			emittedAction[buildHiveOrder.Coords] = true
		}
		for _, o := range contestedHarvestOrders {
			if o != nil {
				emittedAction[o.Coords] = true
			}
		}
		for _, o := range uncontestedHarvestOrders {
			if o != nil {
				emittedAction[o.Coords] = true
			}
		}
		for _, o := range rs.harvesterHarvests {
			if o != nil {
				emittedAction[o.Coords] = true
			}
		}
		for _, o := range wallAttackOrders {
			if o != nil {
				emittedAction[o.Coords] = true
			}
		}

		// Index eligible idle empty receivers by coordinate.
		idleEmptyReceivers := make(map[arena.Coords]int)
		idleReceiverEnemyD2 := make(map[arena.Coords]bool)
		for _, bee := range ownBees {
			if bee.hasFlower || emittedAction[bee.pos] || hasAdjacentEnemyBee(bee.pos, enemyBees) {
				continue
			}
			bDep := lookupDist(distToDeposit, bee.pos)
			if bDep >= infDist {
				continue
			}
			idleEmptyReceivers[bee.pos] = bDep
			if enemyBeeNear(bee.pos, enemyBees, 2) {
				idleReceiverEnemyD2[bee.pos] = true
			}
		}

		if len(idleEmptyReceivers) > 0 {
			type relayCarrier struct {
				postPos       arena.Coords
				depDist       int
				moveIdx       int // >= 0 if moving this turn, -1 if stationary
				emergencySave bool
			}
			var carriers []relayCarrier
			for i, mv := range plannedMoves {
				if !mv.bee.hasFlower || unreliableVacate[mv.from] {
					continue
				}
				if hasAdjacentEnemyBee(mv.from, enemyBees) || hasAdjacentEnemyBee(mv.to, enemyBees) {
					continue
				}
				d := lookupDist(distToDeposit, mv.to)
				if d >= 1 && d < infDist {
					emerg := state.Rules.MaxTurns > 0 && remTurns <= 25 && d == int(remTurns)-1
					carriers = append(carriers, relayCarrier{postPos: mv.to, depDist: d, moveIdx: i, emergencySave: emerg})
				}
			}
			for _, bee := range remainingCarrying {
				if moved[bee.pos] || hasAdjacentEnemyBee(bee.pos, enemyBees) {
					continue
				}
				d := lookupDist(distToDeposit, bee.pos)
				if d >= 1 && d < infDist {
					emerg := state.Rules.MaxTurns > 0 && remTurns <= 25 && d == int(remTurns)-1
					carriers = append(carriers, relayCarrier{postPos: bee.pos, depDist: d, moveIdx: -1, emergencySave: emerg})
				}
			}
			slices.SortFunc(carriers, func(a, c relayCarrier) int {
				if a.emergencySave != c.emergencySave {
					if a.emergencySave {
						return -1
					}
					return 1
				}
				if cmpD := cmp.Compare(a.depDist, c.depDist); cmpD != 0 {
					return cmpD
				}
				return compareCoords(a.postPos, c.postPos)
			})

			for _, rc := range carriers {
				type candRecv struct {
					pos arena.Coords
					dep int
				}
				var recvs []candRecv
				for _, n := range rc.postPos.Neighbours() {
					if relayUsedReceiver[n] {
						continue
					}
					bDep, ok := idleEmptyReceivers[n]
					if !ok || bDep >= rc.depDist {
						continue
					}
					// Avoid exposing relayed flowers to dist-2 enemies unless this is an emergency endgame save!
					if !rc.emergencySave && idleReceiverEnemyD2[n] {
						continue
					}
					if bDep == 0 || rc.depDist >= 2 {
						recvs = append(recvs, candRecv{pos: n, dep: bDep})
					}
				}
				if len(recvs) == 0 {
					continue
				}
				slices.SortFunc(recvs, func(a, c candRecv) int {
					if cmpD := cmp.Compare(a.dep, c.dep); cmpD != 0 {
						return cmpD
					}
					return compareCoords(a.pos, c.pos)
				})
				maxReceivers := 1
				if recvs[0].dep == 0 || rc.emergencySave {
					maxReceivers = 2 // 2 receivers -> 75% instant transfer onto deposit hex / endgame save!
				}
				used := 0
				for _, rv := range recvs {
					if used >= maxReceivers {
						break
					}
					if used > 0 && rv.dep != 0 && !rc.emergencySave {
						break
					}
					dir := directionBetween(rv.pos, rc.postPos)
					if dir == "" {
						continue
					}
					dynamicRelayOrders = append(dynamicRelayOrders, &arena.Order{
						Type:      arena.OrderAttack,
						Player:    playerID,
						Coords:    rv.pos,
						Direction: dir,
					})
					relayUsedReceiver[rv.pos] = true
					if rc.moveIdx >= 0 {
						relayFedMoveIdx[rc.moveIdx] = true
					}
					used++
				}
			}
			// Post-Phase-C3 same-turn bucket-brigade relays: an idle empty receiver strictly closer to
			// a deposit hex (especially bDep == 0 stationary Hive Harvesters) takes the flower harvested
			// this turn in contestedHarvestOrders / uncontestedHarvestOrders, eliminating carrier return trips.
			type postForager struct {
				pos arena.Coords
				dep int
			}
			var foragers []postForager
			for _, harvList := range [][]*arena.Order{contestedHarvestOrders, uncontestedHarvestOrders} {
				for _, o := range harvList {
					if o == nil || hasAdjacentEnemyBee(o.Coords, enemyBees) {
						continue
					}
					d := lookupDist(distToDeposit, o.Coords)
					if d >= 1 && d < infDist {
						foragers = append(foragers, postForager{pos: o.Coords, dep: d})
					}
				}
			}
			slices.SortFunc(foragers, func(a, c postForager) int {
				if cmpD := cmp.Compare(a.dep, c.dep); cmpD != 0 {
					return cmpD
				}
				return compareCoords(a.pos, c.pos)
			})
			for _, fg := range foragers {
				type candRecv struct {
					pos arena.Coords
					dep int
				}
				var recvs []candRecv
				for _, n := range fg.pos.Neighbours() {
					if relayUsedReceiver[n] {
						continue
					}
					bDep, ok := idleEmptyReceivers[n]
					if !ok || bDep >= fg.dep || idleReceiverEnemyD2[n] {
						continue
					}
					if bDep == 0 || fg.dep >= 2 {
						recvs = append(recvs, candRecv{pos: n, dep: bDep})
					}
				}
				if len(recvs) == 0 {
					continue
				}
				slices.SortFunc(recvs, func(a, c candRecv) int {
					if cmpD := cmp.Compare(a.dep, c.dep); cmpD != 0 {
						return cmpD
					}
					return compareCoords(a.pos, c.pos)
				})
				maxRecvs := 1
				if recvs[0].dep == 0 {
					maxRecvs = 2
				}
				used := 0
				for _, rv := range recvs {
					if used >= maxRecvs {
						break
					}
					if used > 0 && rv.dep != 0 {
						break
					}
					dir := directionBetween(rv.pos, fg.pos)
					if dir == "" {
						continue
					}
					postForageRelayOrders = append(postForageRelayOrders, &arena.Order{
						Type:      arena.OrderAttack,
						Player:    playerID,
						Coords:    rv.pos,
						Direction: dir,
					})
					relayUsedReceiver[rv.pos] = true
					used++
				}
			}
		}
		buildWallOrders, wallBuiltBy = pickTacticalWallOrders(
			state, playerID, b.mem, b.topo, ownBees, ownHives, enemyBees, enemyHives,
			occupied, reservedDest, staticBlocked, friendlyWalls, enemyWalls,
			distToDeposit, wallStepCost, emittedAction, relayUsedReceiver, acted, moved,
			hiveAnchor, hasHiveAnchor, targetHives, availableFlowers, remTurns, pol,
		)
	}

	// Classify move urgency for round-by-round priority ordering and propagate urgency bottom-up
	// along chain prerequisites so leading bees always vacate before urgent followers.
	// Any carrier move feeding a dynamicRelayOrder gets urgency >= 1 so it executes in Phase A1
	// strictly before Phase C1b relay-takes!
	for i := range plannedMoves {
		mv := &plannedMoves[i]
		mv.urgency = classifyMoveUrgency(*mv, interceptBees[mv.from], distToDeposit, enemyBees, state, remTurns)
		if spec.relaySprint && mv.bee.hasFlower && mv.urgency < 2 {
			mv.urgency = 2
		}
		if (relayFedMoveIdx[i] || (rs != nil && rs.roleByBee[mv.from] != roleNone)) && mv.urgency < 1 {
			mv.urgency = 1
		}
	}
	for i := len(plannedMoves) - 1; i >= 0; i-- {
		if p := plannedMoves[i].prereq; p >= 0 && plannedMoves[i].urgency > plannedMoves[p].urgency {
			plannedMoves[p].urgency = plannedMoves[i].urgency
		}
	}

	var escapeMoves []plannedMove
	var contestedMoves []plannedMove
	var uncontestedMoves []plannedMove
	for _, mv := range plannedMoves {
		switch {
		case mv.urgency >= 3:
			escapeMoves = append(escapeMoves, mv)
		case mv.urgency > 0:
			contestedMoves = append(contestedMoves, mv)
		default:
			uncontestedMoves = append(uncontestedMoves, mv)
		}
	}
	// Because prereq < origIdx and urgency[prereq] >= urgency[origIdx], sorting by
	// (urgency DESC, origIdx ASC) is strictly topological (leaders always precede followers).
	sortMoves := func(list []plannedMove) {
		slices.SortFunc(list, func(a, b plannedMove) int {
			if c := cmp.Compare(b.urgency, a.urgency); c != 0 {
				return c
			}
			return cmp.Compare(a.origIdx, b.origIdx)
		})
	}
	sortMoves(escapeMoves)
	sortMoves(contestedMoves)

	// 5. Assemble final orders in strict 3-phase per-turn priority order:
	//   0) Urgent Threatened Deposits (Round 0, banking threatened flowers before enemy steals)
	//   Phase A   — Movement & Positioning (escapeMoves -> contestedMoves -> uncontestedMoves, topological)
	//   Phase B   — Crowd Control Stuns (strictly BEFORE pickup/gather/steal actions)
	//   Phase C1a — Active Collector FORAGE -> Adjacent Courier Relay-Take ATTACK
	//   Phase C2  — Opportunistic Steals against flower-carrying enemy bees (ahead of dynamic relays!)
	//   Phase C1b — Same-Turn Dynamic Relay Handoffs (strictly after Phase A carrier moves)
	//   Economy   — Safe Deposits -> BUILD_HIVE -> SPAWN (+ spawned-bee MOVE; FORAGE deferred to C3)
	//   Phase C3  — Mobile & newly-spawned field FORAGE harvests
	//   Phase C4  — Stationary Hive Harvester FORAGE harvests (very end of Phase C for steal immunity)
	//   Tail      — Non-urgent idle pokes & blocking-wall ATTACKs
	orders := make([]*arena.Order, 0, min(len(ownBees)+len(ownHives)*2+8, maxOrders))
	finalize := func() plannedCandidate {
		final := validateAndFinalizeOrders(state, playerID, orders, maxOrders)
		return plannedCandidate{
			spec:         spec,
			orders:       final,
			state:        b.snapshotPlanState(),
			ownHives:     ownHives,
			hasBuiltHive: hasNewlyBuiltHive,
			builtHivePos: newlyBuiltHive,
		}
	}
	appendOrder := func(o *arena.Order) bool {
		if o == nil || len(orders) >= maxOrders {
			return false
		}
		orders = append(orders, o)
		return true
	}

	// 0. Urgent threatened deposits (carrying bees adjacent to own hive & enemy).
	for _, o := range rs.harvesterThreatDep {
		if !appendOrder(o) {
			return finalize()
		}
	}
	for _, o := range threatenedDepositOrders {
		if !appendOrder(o) {
			return finalize()
		}
	}

	// Phase A — Movement & Positioning (all MOVE orders execute first, topologically ordered:
	// escapeMoves -> contestedMoves -> uncontestedMoves).
	for _, mv := range escapeMoves {
		if !appendOrder(&arena.Order{
			Type:      arena.OrderMove,
			Player:    playerID,
			Coords:    mv.from,
			Direction: mv.dir,
		}) {
			return finalize()
		}
	}
	for _, mv := range contestedMoves {
		if !appendOrder(&arena.Order{
			Type:      arena.OrderMove,
			Player:    playerID,
			Coords:    mv.from,
			Direction: mv.dir,
		}) {
			return finalize()
		}
	}
	if spec.stealFirstOrder {
		for _, so := range allPhaseCSteals {
			if !appendOrder(so.order) {
				return finalize()
			}
		}
	}
	for _, mv := range uncontestedMoves {
		if !appendOrder(&arena.Order{
			Type:      arena.OrderMove,
			Player:    playerID,
			Coords:    mv.from,
			Direction: mv.dir,
		}) {
			return finalize()
		}
	}

	// Phase B — Crowd Control (Stuns) strictly BEFORE pickup/gather/steal actions execute.
	for _, so := range allPhaseBStuns {
		if !appendOrder(so.order) {
			return finalize()
		}
	}

	// Phase C1a — Active Collector FORAGE harvest -> same-turn adjacent Courier Relay-Take ATTACK.
	for _, rp := range rs.relayPlans {
		if rp.harvestNow {
			if !appendOrder(&arena.Order{
				Type:   arena.OrderForage,
				Player: playerID,
				Coords: rp.collectorPos,
			}) {
				return finalize()
			}
		}
		for _, courierPos := range rp.couriers {
			dir := directionBetween(courierPos, rp.collectorPos)
			if dir == "" {
				continue
			}
			if !appendOrder(&arena.Order{
				Type:      arena.OrderAttack,
				Player:    playerID,
				Coords:    courierPos,
				Direction: dir,
			}) {
				return finalize()
			}
		}
	}

	// Phase C2 — Opportunistic Steals against flower-carrying enemy bees (fires early in round
	// interleaving before uncontested moves so enemy carriers cannot deposit or walk away!).
	if !spec.stealFirstOrder {
		for _, so := range allPhaseCSteals {
			if !appendOrder(so.order) {
				return finalize()
			}
		}
	}

	// Phase C1b — Same-turn Phase-A1-Move -> Phase-C1b multi-hop & idle-deposit-hex flower relays.
	for _, o := range dynamicRelayOrders {
		if !appendOrder(o) {
			return finalize()
		}
	}

	// Economy Infrastructure: Safe deposits -> BUILD_HIVE -> SPAWN (+ spawned-bee MOVE;
	// spawned-bee FORAGE is deferred to Phase C3 below).
	for _, o := range rs.harvesterDeposits {
		if !appendOrder(o) {
			return finalize()
		}
	}
	for _, o := range safeDepositOrders {
		if !appendOrder(o) {
			return finalize()
		}
	}
	if buildHiveOrder != nil {
		if !appendOrder(buildHiveOrder) {
			return finalize()
		}
	}
	var deferredSpawnForages []*arena.Order
	for _, batch := range spawnBatches {
		if !appendOrder(batch.spawn) {
			return finalize()
		}
		if batch.followUp != nil {
			if batch.followUp.Type == arena.OrderForage {
				deferredSpawnForages = append(deferredSpawnForages, batch.followUp)
			} else if !appendOrder(batch.followUp) {
				return finalize()
			}
		}
	}

	// Phase C3 — Mobile & newly-spawned field FORAGE harvests.
	for _, o := range contestedHarvestOrders {
		if !appendOrder(o) {
			return finalize()
		}
	}
	for _, o := range uncontestedHarvestOrders {
		if !appendOrder(o) {
			return finalize()
		}
	}
	for _, o := range deferredSpawnForages {
		if !appendOrder(o) {
			return finalize()
		}
	}
	// Phase C4 — Stationary Hive Harvester FORAGE harvests (very end of Phase C for maximum steal immunity).
	for _, o := range rs.harvesterHarvests {
		if !appendOrder(o) {
			return finalize()
		}
	}
	// Post-Phase-C3 same-turn bucket-brigade relays (receivers take newly foraged flowers toward deposits).
	for _, o := range postForageRelayOrders {
		if !appendOrder(o) {
			return finalize()
		}
	}

	// Tail: Low-priority idle stationary pokes, blocking-wall ATTACKs, & verified 1-flower tactical walls.
	sortScoredOrders(rs.idleHarassStuns)
	for _, so := range rs.idleHarassStuns {
		if so.order != nil && (relayUsedReceiver[so.order.Coords] || wallBuiltBy[so.order.Coords]) {
			continue
		}
		if !appendOrder(so.order) {
			return finalize()
		}
	}
	for _, o := range wallAttackOrders {
		if !appendOrder(o) {
			return finalize()
		}
	}
	for _, o := range buildWallOrders {
		if !appendOrder(o) {
			return finalize()
		}
	}

	return finalize()
}

// DecideFast provides an instant O(hexes) zero-BFS fallback when the 5-minute cumulative
// budget tracker enters emergency fast-path mode. It still deposits, steals adjacent enemy
// flowers, harvests local fields, and takes collision-free greedy steps toward visible goals
// or outward toward unknown space.
func (b *Bot) DecideFast(state *arena.GameState, playerID int) []*arena.Order {
	if state == nil || len(state.Hexes) == 0 {
		return []*arena.Order{}
	}

	var ownHives []arena.Coords
	var enemyHives []arena.Coords
	var ownBees []beeInfo
	var ownEntities []arena.Coords
	var flowerFields []arena.Coords
	var enemyBees []enemyBeeInfo
	occupied := make(map[arena.Coords]bool, len(state.Hexes))

	if b.mem != nil {
		enemyHives = b.mem.knownEnemyHives()
	}

	for pos, h := range state.Hexes {
		if h == nil {
			continue
		}
		if h.Terrain == arena.TerrainField && h.Resources > 0 {
			flowerFields = append(flowerFields, pos)
		}
		if h.Entity != nil {
			occupied[pos] = true
			if h.Entity.Player == playerID {
				ownEntities = append(ownEntities, pos)
				switch h.Entity.Type {
				case arena.EntityHive:
					ownHives = append(ownHives, pos)
				case arena.EntityBee:
					ownBees = append(ownBees, beeInfo{pos: pos, hasFlower: h.Entity.HasFlower})
				}
			} else if h.Entity.Type == arena.EntityBee {
				enemyBees = append(enemyBees, enemyBeeInfo{pos: pos, hasFlower: h.Entity.HasFlower, player: h.Entity.Player})
			} else if h.Entity.Type == arena.EntityHive && (b.mem == nil || !b.mem.enemyHives[pos]) {
				enemyHives = append(enemyHives, pos)
			}
		}
	}

	slices.SortFunc(ownHives, compareCoords)
	slices.SortFunc(enemyHives, compareCoords)
	slices.SortFunc(flowerFields, compareCoords)
	slices.SortFunc(ownBees, func(a, b beeInfo) int { return compareCoords(a.pos, b.pos) })

	maxOrders := arena.MaxOrders(state, playerID)
	fastPol := policyForGame(state.NumPlayers)
	orders := make([]*arena.Order, 0, min(len(ownBees), maxOrders))
	acted := make(map[arena.Coords]bool, len(ownBees))

	// 1. Immediate deposits (threatened carrying bees adjacent to enemies first),
	// local harvests, and adjacent flower steals.
	var fastSafeDeposits []*arena.Order
	for _, bee := range ownBees {
		if len(orders) >= maxOrders {
			return orders
		}
		if bee.hasFlower && isAdjacentToOwnHive(state, bee.pos, playerID) {
			ord := &arena.Order{Type: arena.OrderForage, Player: playerID, Coords: bee.pos}
			acted[bee.pos] = true
			if hasAdjacentEnemyBee(bee.pos, enemyBees) {
				orders = append(orders, ord)
			} else {
				fastSafeDeposits = append(fastSafeDeposits, ord)
			}
		}
	}
	for _, ord := range fastSafeDeposits {
		if len(orders) >= maxOrders {
			return orders
		}
		orders = append(orders, ord)
	}
	for _, bee := range ownBees {
		if len(orders) >= maxOrders {
			return orders
		}
		if acted[bee.pos] || bee.hasFlower {
			continue
		}
		if h := state.Hexes[bee.pos]; h != nil && h.Terrain == arena.TerrainField && h.Resources > 0 {
			depDist := 0
			if len(ownHives) > 0 {
				depDist = max(0, nearestDistance(bee.pos, ownHives)-1)
			}
			fieldTicks := fieldRemainingRegrowthTicks(state, 0, depDist)
			if (len(ownHives) == 0 || canCompleteHarvestCycle(state, 0, depDist)) &&
				harvestableAmount(state, b.mem, bee.pos, h.Resources, depDist, fieldTicks, ownHives, enemyBees, enemyHives, fastPol) > 0 {
				orders = append(orders, &arena.Order{Type: arena.OrderForage, Player: playerID, Coords: bee.pos})
				acted[bee.pos] = true
				continue
			}
		}
		for _, dir := range arena.AllDirections {
			n := bee.pos.Neighbour(dir)
			if nh := state.Hexes[n]; nh != nil && nh.Entity != nil &&
				nh.Entity.Player != playerID && nh.Entity.Type == arena.EntityBee && nh.Entity.HasFlower {
				orders = append(orders, &arena.Order{
					Type:      arena.OrderAttack,
					Player:    playerID,
					Coords:    bee.pos,
					Direction: dir,
				})
				acted[bee.pos] = true
				break
			}
		}
	}

	// Build fallback exploration targets for empty bees when no FIELD is visible.
	emptyTargets := flowerFields
	if len(emptyTargets) == 0 && b.mem != nil {
		if known := b.mem.knownFields(); len(known) > 0 {
			emptyTargets = known
		} else if fr := b.mem.frontierHexes(); len(fr) > 0 {
			emptyTargets = fr
		}
	}
	if len(emptyTargets) == 0 {
		emptyTargets = collectFOVBoundaryHexes(state, b.mem, ownEntities)
	}

	// 2. Greedy collision-free steps toward hive, fields, unknown space, or outward from hive.
	for beeIdx, bee := range ownBees {
		if len(orders) >= maxOrders {
			return orders
		}
		if acted[bee.pos] {
			continue
		}
		var (
			dir  arena.Direction
			dest arena.Coords
			ok   bool
		)
		if bee.hasFlower && len(ownHives) > 0 {
			dir, dest, ok = pickGreedyNeighbor(state, bee.pos, occupied, ownHives)
		} else if len(emptyTargets) > 0 {
			dir, dest, ok = pickGreedyNeighbor(state, bee.pos, occupied, emptyTargets)
		} else {
			dir, dest, ok = pickOutwardExploreNeighbor(state, bee.pos, occupied, ownHives, beeIdx)
		}
		if ok {
			orders = append(orders, &arena.Order{
				Type:      arena.OrderMove,
				Player:    playerID,
				Coords:    bee.pos,
				Direction: dir,
			})
			occupied[dest] = true
		} else if wallDir, canBreak := pickFastWallBreakout(state, bee, playerID, ownHives, emptyTargets); canBreak {
			orders = append(orders, &arena.Order{
				Type:      arena.OrderAttack,
				Player:    playerID,
				Coords:    bee.pos,
				Direction: wallDir,
			})
		}
	}

	return validateAndFinalizeOrders(state, playerID, orders, maxOrders)
}
func scoreFieldTarget(
	pos arena.Coords,
	kh knownHex,
	cap int,
	dBF int,
	dFH int,
	state *arena.GameState,
	mem *mapMemory,
	ownHives []arena.Coords,
	enemyBees []enemyBeeInfo,
	enemyHives []arena.Coords,
	pol botPolicy,
) float64 {
	return scoreFieldTargetWithQueue(pos, kh, cap, dBF, dFH, 0, state, mem, ownHives, enemyBees, enemyHives, pol)
}

func scoreFieldTargetWithQueue(
	pos arena.Coords,
	kh knownHex,
	cap int,
	dBF int,
	dFH int,
	queueTurns int,
	state *arena.GameState,
	mem *mapMemory,
	ownHives []arena.Coords,
	enemyBees []enemyBeeInfo,
	enemyHives []arena.Coords,
	pol botPolicy,
) float64 {
	cycle := dBF + 1 + dFH + 1 + queueTurns
	base := 120.0/float64(max(1, cycle)) + float64(min(cap, 8))*2.0
	enemyOnField := false
	enemiesWithin2 := 0
	for _, eb := range enemyBees {
		d := pos.Distance(eb.pos)
		if d == 0 {
			enemyOnField = true
		}
		if d <= 2 {
			enemiesWithin2++
		}
	}
	if !enemyOnField && enemyBeeNear(pos, enemyBees, 3) && !(pol.isCrowded5P6P && enemiesWithin2 >= 2) {
		base += 12.0
	}
	// In 3P/4P and especially 5P/6P crowded arenas, steer mobile harvesters away from genuine
	// 3+ enemy stun-lock mosh pits (or 2+ enemies over a 1-flower seed) toward open edge/own-side
	// fields — without ever disqualifying an open rich (res >= 2) mid-map field!
	if pol.centralClusterFieldPenalty > 0 {
		ownSide := len(enemyHives) == 0 || len(ownHives) == 0 || nearestDistance(pos, ownHives) <= nearestDistance(pos, enemyHives)
		if (enemiesWithin2 >= 3 || (enemiesWithin2 >= 2 && kh.resources == 1)) && (!ownSide || pol.isCrowded5P6P) {
			base -= pol.centralClusterFieldPenalty * float64(min(3, enemiesWithin2-1))
			if !enemyOnField && kh.resources >= 2 && base < 1.0 {
				base = 1.0
			}
		} else if pol.isCrowded5P6P && ownSide && enemiesWithin2 == 0 {
			base += 6.0
		}
	}
	// In 2P zero-sum play, raiding an exposed enemy-territory 1-flower regrowth seed when
	// already nearby (dBF <= 4) denies 15+ future flowers from our sole opponent.
	if state != nil && state.NumPlayers == 2 && kh.resources == 1 && dBF <= 4 &&
		len(enemyHives) > 0 && len(ownHives) > 0 {
		dOwn := nearestDistance(pos, ownHives)
		dOpp := nearestDistance(pos, enemyHives)
		if dOpp < dOwn && dOwn >= 4 && dOpp <= 5 {
			base += 10.0
		}
	}
	if pol.flankSign != 0 && len(ownHives) > 0 {
		base += flankTieBias(pos, ownHives, enemyHives, pol.flankSign) * 0.85
	}
	conf, penalty := fieldStalenessAdjustment(pos, kh, dBF, state, mem)
	return base*conf - penalty
}

type targetPair struct {
	beeIdx      int
	goal        arena.Coords
	score       float64
	isIntercept bool
	enemyPos    arena.Coords
}

func assignEmptyBeeTargets(
	bees []beeInfo,
	beeBFS map[arena.Coords]bfsPaths,
	mem *mapMemory,
	knownFields []arena.Coords,
	frontiers []arena.Coords,
	distToDeposit map[arena.Coords]int,
	staticBlocked map[arena.Coords]bool,
	ownHives []arena.Coords,
	enemyBees []enemyBeeInfo,
	enemyHives []arena.Coords,
	carrierAttackers map[arena.Coords]int,
	hiveAnchor arena.Coords,
	hasHiveAnchor bool,
	rs *roleState,
	state *arena.GameState,
	playerID int,
	remTurns uint,
	stunChance float64,
	pol botPolicy,
) (map[arena.Coords]arena.Coords, map[arena.Coords]bool) {
	assigned := make(map[arena.Coords]arena.Coords, len(bees))
	interceptBees := make(map[arena.Coords]bool)
	if len(bees) == 0 {
		return assigned, interceptBees
	}

	// 0. Honor explicit v2.0.0 role movement goals first (hive-harvester recruits, active
	// Collector couriers, Enemy Hive Blockers, Bodyguard Ring, remote Collectors, endgame Harassers).
	if rs != nil {
		for _, bee := range bees {
			if goal, hasGoal := rs.goalByBee[bee.pos]; hasGoal {
				assigned[bee.pos] = goal
				if rs.roleByBee[bee.pos] == roleHarasser {
					interceptBees[bee.pos] = true
				}
			}
		}
	}

	// If a profitable forward hive site is queued for construction, route the closest
	// reachable unacted mobile empty bee directly onto the anchor hex (EMPTY or FIELD center).
	if hasHiveAnchor {
		bestDist := infDist
		var bestBee arena.Coords
		foundBuilder := false
		for _, bee := range bees {
			// Prefer unassigned bees, or preempt lower-priority roles (never steal a courier or harvester recruit).
			if rs != nil {
				r := rs.roleByBee[bee.pos]
				if r == roleHiveHarvester || r == roleHiveHarvesterRecruit || r == roleCourier {
					continue
				}
			}
			d := bee.pos.Distance(hiveAnchor)
			if paths, ok := beeBFS[bee.pos]; ok {
				d = paths.distance(hiveAnchor)
			}
			if d >= infDist {
				continue
			}
			if !foundBuilder || d < bestDist || (d == bestDist && compareCoords(bee.pos, bestBee) < 0) {
				foundBuilder = true
				bestDist = d
				bestBee = bee.pos
			}
		}
		if foundBuilder {
			assigned[bestBee] = hiveAnchor
			delete(interceptBees, bestBee)
		}
	}

	fieldCap := make(map[arena.Coords]int, len(knownFields))
	var activeFields []arena.Coords
	var preservedFields []arena.Coords
	for _, f := range knownFields {
		kh := mem.known[f]
		dFH := lookupDist(distToDeposit, f)
		minTravel := minBeeDistToField(f, bees, beeBFS)
		if !canCompleteHarvestCycle(state, minTravel, dFH) {
			continue
		}
		fieldTicks := fieldRemainingRegrowthTicks(state, minTravel, dFH)
		harv := harvestableAmount(state, mem, f, kh.resources, dFH, fieldTicks, ownHives, enemyBees, enemyHives, pol)
		if harv > 0 {
			fieldCap[f] = int(harv)
			activeFields = append(activeFields, f)
		} else if kh.resources > 0 {
			preservedFields = append(preservedFields, f)
		}
	}

	isOwnTerritoryField := func(pos arena.Coords) bool {
		if len(enemyHives) == 0 || len(ownHives) == 0 {
			return lookupDist(distToDeposit, pos) <= 4
		}
		return nearestDistance(pos, ownHives) <= nearestDistance(pos, enemyHives)
	}

	// Early-game scouting: ONLY when map discovery is genuinely blind (< 8 known fields total)
	// and we have >= 4 unacted empty bees before turn 60, dedicate 1 bee closest to a frontier so
	// we locate mid-map clusters quickly without sacrificing opening harvest tempo in 3P/4P/6P.
	if state.NumPlayers > 1 && state.Turn < 60 && len(frontiers) > 0 && len(bees) >= 4 &&
		len(knownFields) < 8 {
		bestScoutDist := infDist
		var bestScoutBee, bestScoutGoal arena.Coords
		foundScout := false
		for _, bee := range bees {
			if _, ok := assigned[bee.pos]; ok {
				continue
			}
			if fieldCap[bee.pos] > 0 {
				continue
			}
			paths, hasPaths := beeBFS[bee.pos]
			for _, fr := range frontiers {
				d := bee.pos.Distance(fr)
				if hasPaths {
					d = paths.distance(fr)
				}
				if d >= infDist {
					continue
				}
				if !foundScout || d < bestScoutDist ||
					(d == bestScoutDist && (compareCoords(bee.pos, bestScoutBee) < 0 ||
						(bee.pos == bestScoutBee && compareCoords(fr, bestScoutGoal) < 0))) {
					foundScout = true
					bestScoutDist = d
					bestScoutBee = bee.pos
					bestScoutGoal = fr
				}
			}
		}
		if foundScout {
			assigned[bestScoutBee] = bestScoutGoal
		}
	}

	// Active regrowth seed ranching / guarding:
	// If an empty bee is already standing on a preserved 1-flower seed near one of our hives,
	// keep it camped on that hex when regrowth is imminent, or when an EMPTY enemy bee threatens
	// to kill our home seed (without locking a bee in a permanent stun-lock when open harvestable
	// fields are available nearby or when opponents are not killing seeds).
	preservedSet := make(map[arena.Coords]bool, len(preservedFields))
	for _, pf := range preservedFields {
		preservedSet[pf] = true
	}
	turnsToRegrow := turnsUntilNextRegrow(state)
	for _, bee := range bees {
		if _, ok := assigned[bee.pos]; ok || !preservedSet[bee.pos] {
			continue
		}
		dFH := lookupDist(distToDeposit, bee.pos)
		if dFH > 5 {
			continue
		}
		ownSeed := isOwnTerritoryField(bee.pos)
		imminentRegrow := state.Rules.RegrowInterval > 0 && turnsToRegrow > 0 && turnsToRegrow <= pol.campRegrowWindow
		guardThreat := ownSeed && dFH <= 3 && pol.campEnemyGuardRadius > 0 &&
			emptyEnemyBeeNear(bee.pos, enemyBees, pol.campEnemyGuardRadius)
		guardHomeSeed := false
		if guardThreat && !imminentRegrow {
			if pol.isFFA {
				// In 3P/4P+ FFA, leave a non-imminent 1-flower seed whenever an open active field
				// is available nearby so we never enter a multi-hundred-turn stun-lock against one
				// opponent while others harvest freely; still guard when no open fields are nearby.
				hasNearbyOpenActive := false
				for _, af := range activeFields {
					if bee.pos.Distance(af) <= 5 {
						if ah := state.Hexes[af]; ah == nil || ah.Entity == nil {
							hasNearbyOpenActive = true
							break
						}
					}
				}
				guardHomeSeed = !hasNearbyOpenActive
			} else {
				guardHomeSeed = true
			}
		}

		if !imminentRegrow && !guardHomeSeed {
			continue
		}
		hasAdjacentRichField := false
		if !guardHomeSeed {
			for _, n := range bee.pos.Neighbours() {
				if fieldCap[n] >= 2 {
					if nh := state.Hexes[n]; nh != nil && nh.Entity == nil {
						hasAdjacentRichField = true
						break
					}
				}
			}
		}
		if !hasAdjacentRichField {
			assigned[bee.pos] = bee.pos
		}
	}

	// Proactive 2P home-seed rescue: when no close rich field is competing, if an unguarded
	// own-territory 1-flower seed near our hive has an empty enemy bee within 2 hexes, dispatch
	// an adjacent empty bee (d == 1) to occupy and protect it before the opponent kills the seed.
	if pol.is2P && len(preservedFields) > 0 && len(enemyBees) > 0 {
		for _, pf := range preservedFields {
			dFH := lookupDist(distToDeposit, pf)
			if dFH > 3 || !isOwnTerritoryField(pf) {
				continue
			}
			if h := state.Hexes[pf]; h != nil && h.Entity != nil {
				continue
			}
			if !emptyEnemyBeeNear(pf, enemyBees, 2) {
				continue
			}
			var guardBee arena.Coords
			foundGuard := false
			for _, bee := range bees {
				if _, ok := assigned[bee.pos]; ok {
					continue
				}
				if bee.pos.Distance(pf) == 1 && fieldCap[bee.pos] == 0 {
					if !foundGuard || compareCoords(bee.pos, guardBee) < 0 {
						guardBee = bee.pos
						foundGuard = true
					}
				}
			}
			if foundGuard {
				assigned[guardBee] = pf
			}
		}
	}

	// Track fields currently occupied by friendly or enemy bees so empty bees spread onto
	// open fields instead of queuing nose-to-nose against occupied fields or enemy blockers.
	friendlyOccupiedField := make(map[arena.Coords]bool, len(activeFields))
	enemyOccupiedField := make(map[arena.Coords]bool, len(activeFields))
	for _, f := range activeFields {
		if h := state.Hexes[f]; h != nil && h.Entity != nil {
			if h.Entity.Player == playerID {
				friendlyOccupiedField[f] = true
			} else {
				enemyOccupiedField[f] = true
			}
		}
	}

	// Collect flower-carrying opponents that are still in transit (not already adjacent to an enemy hive).
	noKnownFieldFlowers := len(knownFields) == 0
	type carrierTarget struct {
		enemyPos      arena.Coords
		enemyPlayer   int
		interceptGoal arena.Coords
	}
	var carrierTargets []carrierTarget
	for _, eb := range enemyBees {
		if !eb.hasFlower {
			continue
		}
		if !noKnownFieldFlowers && carrierAttackers[eb.pos] > 0 {
			// Already being attacked this turn by an adjacent friendly bee: avoid dogpiling.
			continue
		}
		if noKnownFieldFlowers && carrierAttackers[eb.pos] >= 2 {
			continue
		}
		if isAdjacentToCoords(eb.pos, enemyHives) {
			continue
		}
		carrierTargets = append(carrierTargets, carrierTarget{
			enemyPos:      eb.pos,
			enemyPlayer:   eb.player,
			interceptGoal: pickInterceptGoal(state, eb.pos, enemyHives, mem, staticBlocked, distToDeposit, enemyBees),
		})
	}

	// Pass A: two-stage congestion-aware greedy assignment for positive-EV targets.
	//   Pass A1 (Unique-Target First): assigns each mobile bee to a distinct unoccupied field
	//     (fieldLoad == 0) or distinct carrier intercept, eliminating duplicate target chasing!
	//   Pass A2 (Overflow Pipelining): only for surplus mobile bees when unique open fields
	//     are exhausted, allowing pipelining onto rich multi-flower fields with realistic queue cost.
	fieldLoad := make(map[arena.Coords]int, len(fieldCap))
	interceptLoad := make(map[arena.Coords]int, len(carrierTargets))
	usedInterceptGoals := make(map[arena.Coords]bool, len(carrierTargets)*2)
	runAssignPass := func(uniqueOnly bool) {
		for range len(bees) {
			var best targetPair
			found := false

			for i, bee := range bees {
				if _, ok := assigned[bee.pos]; ok {
					continue
				}
				paths, hasPaths := beeBFS[bee.pos]
				for _, f := range activeFields {
					load := fieldLoad[f]
					if uniqueOnly {
						if load > 0 || (friendlyOccupiedField[f] && fieldCap[f] <= 2) {
							continue
						}
					} else {
						maxPipe := min(fieldCap[f], 2)
						if len(activeFields)*2 < len(bees) {
							maxPipe = fieldCap[f]
						}
						if load >= maxPipe {
							continue
						}
					}
					dBF := bee.pos.Distance(f)
					if hasPaths {
						dBF = paths.distance(f)
						if dBF >= infDist {
							continue
						}
					}
					dFH := lookupDist(distToDeposit, f)
					if !canCompleteHarvestCycle(state, dBF, dFH) {
						continue
					}
					queueTurns := load * 5
					if friendlyOccupiedField[f] && dBF <= 2 {
						queueTurns += 4
					}
					if enemyOccupiedField[f] {
						queueTurns += 8
					}
					kh := mem.known[f]
					sc := scoreFieldTargetWithQueue(f, kh, fieldCap[f], dBF, dFH, queueTurns, state, mem, ownHives, enemyBees, enemyHives, pol)
					if sc <= 0 {
						continue
					}
					cand := targetPair{beeIdx: i, goal: f, score: sc}
					if !found || cand.score > best.score ||
						(cand.score == best.score && (compareCoords(bees[cand.beeIdx].pos, bees[best.beeIdx].pos) < 0 ||
							(cand.beeIdx == best.beeIdx && compareCoords(cand.goal, best.goal) < 0))) {
						best = cand
						found = true
					}
				}

				for _, ct := range carrierTargets {
					maxInt := 1
					if !uniqueOnly && pol.is2P {
						maxInt = 2
					}
					if interceptLoad[ct.enemyPos] >= maxInt {
						continue
					}
					ig := ct.interceptGoal
					if interceptLoad[ct.enemyPos] > 0 {
						ig = pickInterceptGoalExcluding(state, ct.enemyPos, enemyHives, mem, staticBlocked, distToDeposit, enemyBees, usedInterceptGoals)
					}
					dBI := bee.pos.Distance(ig)
					if hasPaths {
						dBI = paths.distance(ig)
						if dBI >= infDist {
							continue
						}
					}
					if interceptLoad[ct.enemyPos] > 0 && dBI > 2 {
						continue
					}
					sc, ok := evalCarrierIntercept(
						state, bee.pos, ct.enemyPos, ct.enemyPlayer, ig, dBI,
						distToDeposit, enemyBees, enemyHives, remTurns, stunChance, pol,
					)
					if !ok {
						continue
					}
					cand := targetPair{
						beeIdx:      i,
						goal:        ig,
						score:       sc,
						isIntercept: true,
						enemyPos:    ct.enemyPos,
					}
					if !found || cand.score > best.score ||
						(cand.score == best.score && (compareCoords(bees[cand.beeIdx].pos, bees[best.beeIdx].pos) < 0 ||
							(cand.beeIdx == best.beeIdx && compareCoords(cand.goal, best.goal) < 0))) {
						best = cand
						found = true
					}
				}
			}

			if !found {
				break
			}
			beePos := bees[best.beeIdx].pos
			assigned[beePos] = best.goal
			if best.isIntercept {
				interceptBees[beePos] = true
				interceptLoad[best.enemyPos]++
				usedInterceptGoals[best.goal] = true
			} else {
				fieldLoad[best.goal]++
			}
		}
	}
	runAssignPass(true)
	if len(assigned) < len(bees) {
		runAssignPass(false)
	}

	// Pass B: assign remaining unassigned bees to distinct unexplored frontiers (spread scouts).
	if len(frontiers) > 0 {
		usedFrontier := make(map[arena.Coords]bool, len(bees))
		for _, bee := range bees {
			if _, ok := assigned[bee.pos]; ok {
				continue
			}
			paths, hasPaths := beeBFS[bee.pos]
			bestDist := infDist
			var bestFrontier arena.Coords
			found := false
			for _, fr := range frontiers {
				if usedFrontier[fr] {
					continue
				}
				d := bee.pos.Distance(fr)
				if hasPaths {
					d = paths.distance(fr)
				}
				if d < bestDist {
					bestDist = d
					bestFrontier = fr
					found = true
				}
			}
			if !found && !(noKnownFieldFlowers && len(carrierTargets) > 0) {
				// Allow sharing a frontier if more idle bees than frontier hexes (unless 0 field
				// flowers remain and visible enemy carriers are available to hunt in Pass B3).
				for _, fr := range frontiers {
					d := bee.pos.Distance(fr)
					if hasPaths {
						d = paths.distance(fr)
					}
					if d < bestDist {
						bestDist = d
						bestFrontier = fr
						found = true
					}
				}
			}
			if found {
				assigned[bee.pos] = bestFrontier
				usedFrontier[bestFrontier] = true
			}
		}
	}

	// Pass B2: if idle bees still remain (e.g., no unexplored frontiers left), send them
	// to re-verify/harvest deferred stale remembered fields rather than sitting idle.
	if len(assigned) < len(bees) && len(activeFields) > 0 {
		var stalePairs []targetPair
		for i, bee := range bees {
			if _, ok := assigned[bee.pos]; ok {
				continue
			}
			paths, hasPaths := beeBFS[bee.pos]
			for _, f := range activeFields {
				if fieldLoad[f] >= fieldCap[f] {
					continue
				}
				dBF := bee.pos.Distance(f)
				if hasPaths {
					dBF = paths.distance(f)
					if dBF >= infDist {
						continue
					}
				}
				dFH := lookupDist(distToDeposit, f)
				if !canCompleteHarvestCycle(state, dBF, dFH) {
					continue
				}
				kh := mem.known[f]
				sc := scoreFieldTargetWithQueue(f, kh, fieldCap[f], dBF, dFH, fieldLoad[f]*3, state, mem, ownHives, enemyBees, enemyHives, pol)
				stalePairs = append(stalePairs, targetPair{beeIdx: i, goal: f, score: sc})
			}
		}
		slices.SortFunc(stalePairs, func(a, b targetPair) int {
			if c := cmp.Compare(b.score, a.score); c != 0 {
				return c
			}
			if c := compareCoords(bees[a.beeIdx].pos, bees[b.beeIdx].pos); c != 0 {
				return c
			}
			return compareCoords(a.goal, b.goal)
		})
		for _, p := range stalePairs {
			beePos := bees[p.beeIdx].pos
			if _, ok := assigned[beePos]; ok {
				continue
			}
			if fieldLoad[p.goal] >= fieldCap[p.goal] {
				continue
			}
			assigned[beePos] = p.goal
			fieldLoad[p.goal]++
		}
	}

	// Pass B3: fallback carrier interception ONLY for bees still idle after all reachable
	// fields and unexplored frontiers are exhausted. Normally capped at 1 interceptor per
	// carrier and bounded in distance from home; when all known field flowers are depleted
	// (0 remaining field flowers), relax chase/home caps so idle empty bees actively hunt
	// and steal the final carried flowers instead of stalling until MaxTurns.
	if len(assigned) < len(bees) && len(carrierTargets) > 0 {
		maxFallbackChase := 3
		maxFallbackHome := 7
		maxHuntersPerCarrier := 1
		if state.NumPlayers > 2 {
			maxFallbackChase = 1
			maxFallbackHome = 3
		}
		if noKnownFieldFlowers {
			maxFallbackChase = infDist - 1
			maxFallbackHome = infDist - 1
			maxHuntersPerCarrier = max(3, len(bees))
		}
		for _, bee := range bees {
			if _, ok := assigned[bee.pos]; ok {
				continue
			}
			paths, hasPaths := beeBFS[bee.pos]
			bestLoad := maxHuntersPerCarrier
			bestDist := maxFallbackChase + 1
			var bestTarget carrierTarget
			var bestGoal arena.Coords
			found := false
			for _, ct := range carrierTargets {
				load := interceptLoad[ct.enemyPos]
				if load >= maxHuntersPerCarrier {
					continue
				}
				goal := ct.interceptGoal
				if noKnownFieldFlowers && load > 0 {
					// Send additional hunters directly toward the carrier so they surround it from open sides.
					goal = ct.enemyPos
				}
				d := bee.pos.Distance(goal)
				if hasPaths {
					d = paths.distance(goal)
				}
				if d >= infDist || d > maxFallbackChase {
					continue
				}
				dHome := lookupDist(distToDeposit, goal)
				if !noKnownFieldFlowers {
					if dHome >= infDist || dHome > maxFallbackHome {
						continue
					}
					if state.Rules.MaxTurns > 0 && uint(d+1+dHome+1) > remTurns {
						continue
					}
					if state.NumPlayers > 2 && countOtherEnemiesNear(goal, ct.enemyPos, enemyBees, 2) >= 2 {
						continue
					}
				} else if state.Rules.MaxTurns > 0 && uint(d+1) > remTurns {
					continue
				}
				better := !found
				if !better {
					if noKnownFieldFlowers && load != bestLoad {
						better = load < bestLoad
					} else if d != bestDist {
						better = d < bestDist
					} else {
						better = compareCoords(ct.enemyPos, bestTarget.enemyPos) < 0
					}
				}
				if better {
					bestLoad = load
					bestDist = d
					bestTarget = ct
					bestGoal = goal
					found = true
				}
			}
			if found {
				assigned[bee.pos] = bestGoal
				interceptBees[bee.pos] = true
				interceptLoad[bestTarget.enemyPos]++
			}
		}
	}

	// Pass C: stage remaining idle bees on preserved 1-flower fields (1 per field) so they
	// physically guard our regrowth seeds from enemies and harvest immediately on the next tick.
	// Prefer seeds close to our own hives (and seeds with nearby enemies needing a guard).
	if len(preservedFields) > 0 {
		usedPreserved := make(map[arena.Coords]bool, len(preservedFields))
		for _, goal := range assigned {
			if preservedSet[goal] {
				usedPreserved[goal] = true
			}
		}
		for _, bee := range bees {
			if _, ok := assigned[bee.pos]; ok {
				continue
			}
			paths, hasPaths := beeBFS[bee.pos]
			bestScore := -math.MaxFloat64
			var bestField arena.Coords
			found := false
			for _, pf := range preservedFields {
				if usedPreserved[pf] {
					continue
				}
				if pf != bee.pos {
					if h := state.Hexes[pf]; h != nil && h.Entity != nil {
						continue
					}
				}
				d := bee.pos.Distance(pf)
				if hasPaths {
					d = paths.distance(pf)
				}
				if d >= infDist {
					continue
				}
				dFH := lookupDist(distToDeposit, pf)
				if !canCompleteHarvestCycle(state, d, dFH) {
					continue
				}
				// Strongly favor own-territory seeds, short travel + short deposit lane, plus guarding contested home seeds.
				sc := -2.0*float64(d) - 1.5*float64(dFH)
				if isOwnTerritoryField(pf) {
					sc += 12.0
				}
				if dFH <= 4 && enemyBeeNear(pf, enemyBees, 3) {
					sc += 8.0
				}
				if !found || sc > bestScore || (sc == bestScore && compareCoords(pf, bestField) < 0) {
					bestScore = sc
					bestField = pf
					found = true
				}
			}
			if found {
				assigned[bee.pos] = bestField
				usedPreserved[bestField] = true
			}
		}
	}

	// Pass C2: Endgame Harassment fallback for any bee STILL unassigned in the endgame
	// (no higher-priority harvesting, guarding, collecting, blocking, or seed-staging task):
	// actively chase enemy carriers, body-block enemy bees, or patrol enemy hive lanes.
	if state.NumPlayers > 1 && rs != nil && (rs.isEndgame || rs.isDryMap) && len(assigned) < len(bees) {
		usedC2Goal := make(map[arena.Coords]bool)
		for _, g := range assigned {
			usedC2Goal[g] = true
		}
		for _, bee := range bees {
			if _, ok := assigned[bee.pos]; ok {
				continue
			}
			paths, hasPaths := beeBFS[bee.pos]
			bestD := infDist
			var bestGoal arena.Coords
			found := false
			isCarrierChase := false

			// Priority 1: enemy carriers in transit (distinct cutoff tiles first).
			for _, ct := range carrierTargets {
				if usedC2Goal[ct.interceptGoal] {
					continue
				}
				d := bee.pos.Distance(ct.interceptGoal)
				if hasPaths {
					d = paths.distance(ct.interceptGoal)
				}
				if d >= infDist {
					continue
				}
				if !found || d < bestD || (d == bestD && compareCoords(ct.interceptGoal, bestGoal) < 0) {
					found = true
					bestD = d
					bestGoal = ct.interceptGoal
					isCarrierChase = true
				}
			}
			// Priority 2: delay/body-block enemy bees near enemy hives or active lanes.
			if !found {
				for _, eb := range enemyBees {
					g := pickInterceptGoalExcluding(state, eb.pos, enemyHives, mem, staticBlocked, distToDeposit, enemyBees, usedC2Goal)
					if usedC2Goal[g] {
						continue
					}
					d := bee.pos.Distance(g)
					if hasPaths {
						d = paths.distance(g)
					}
					if d >= infDist || d == 0 {
						continue
					}
					if !found || d < bestD || (d == bestD && compareCoords(g, bestGoal) < 0) {
						found = true
						bestD = d
						bestGoal = g
					}
				}
			}
			// Priority 3: patrol distinct open hexes next to enemy hives to disrupt final deliveries.
			if !found {
				for _, eh := range enemyHives {
					for _, n := range eh.Neighbours() {
						if !mem.isWalkable(n) || staticBlocked[n] || usedC2Goal[n] {
							continue
						}
						d := bee.pos.Distance(n)
						if hasPaths {
							d = paths.distance(n)
						}
						if d >= infDist || d == 0 {
							continue
						}
						if !found || d < bestD || (d == bestD && compareCoords(n, bestGoal) < 0) {
							found = true
							bestD = d
							bestGoal = n
						}
					}
				}
			}
			if found {
				assigned[bee.pos] = bestGoal
				usedC2Goal[bestGoal] = true
				if isCarrierChase {
					interceptBees[bee.pos] = true
				}
			}
		}
	}

	// Pass D: fog-of-war sweep for any remaining unassigned empty bees after all reachable
	// fields, frontiers, carrier intercepts, and unoccupied preserved seeds have been assigned.
	// Prevents silent stalls and late-game idle bees when remaining fields or carriers lie
	// outside current FOV (even if some known fields are occupied or unreachable).
	if len(assigned) < len(bees) {
		type staleHex struct {
			pos          arena.Coords
			lastSeenTurn uint
		}
		collectStale := func(minAge uint) []staleHex {
			var out []staleHex
			for pos, kh := range mem.known {
				if !kh.terrain.IsWalkable() || staticBlocked[pos] {
					continue
				}
				if state.Turn <= kh.lastSeenTurn+minAge {
					continue
				}
				out = append(out, staleHex{pos: pos, lastSeenTurn: kh.lastSeenTurn})
			}
			return out
		}
		staleCandidates := collectStale(8)
		if len(staleCandidates) == 0 {
			staleCandidates = collectStale(2)
		}
		if len(staleCandidates) > 0 {
			slices.SortFunc(staleCandidates, func(a, b staleHex) int {
				if c := cmp.Compare(a.lastSeenTurn, b.lastSeenTurn); c != 0 {
					return c
				}
				return compareCoords(a.pos, b.pos)
			})
			var chosenSweep []arena.Coords
			for _, bee := range bees {
				if _, ok := assigned[bee.pos]; ok {
					continue
				}
				paths, hasPaths := beeBFS[bee.pos]
				bestScore := -math.MaxFloat64
				var bestPos arena.Coords
				found := false
				for _, sc := range staleCandidates {
					tooClose := false
					for _, prev := range chosenSweep {
						if sc.pos.Distance(prev) <= 4 {
							tooClose = true
							break
						}
					}
					if tooClose {
						continue
					}
					d := bee.pos.Distance(sc.pos)
					if hasPaths {
						d = paths.distance(sc.pos)
					}
					if d == 0 || d >= infDist {
						continue
					}
					age := float64(state.Turn - sc.lastSeenTurn)
					val := age - 2.5*float64(d)
					if !found || val > bestScore || (val == bestScore && compareCoords(sc.pos, bestPos) < 0) {
						found = true
						bestScore = val
						bestPos = sc.pos
					}
				}
				if found {
					assigned[bee.pos] = bestPos
					chosenSweep = append(chosenSweep, bestPos)
				}
			}
		}
	}

	return assigned, interceptBees
}

// validateAndFinalizeOrders performs a deterministic sequential pre-emission check against
// tile occupancy, entity types, target validity, acted-unit tracking, and flower balance.
// It guarantees we never emit duplicate unit actions, self-colliding MOVEs, empty-hex or
// friendly-bee ATTACKs, invalid BUILD_HIVEs, or orphaned SPAWN follow-ups (even under maxOrders).
func validateAndFinalizeOrders(state *arena.GameState, playerID int, candidates []*arena.Order, maxOrders int) []*arena.Order {
	if state == nil || len(candidates) == 0 || maxOrders <= 0 {
		return []*arena.Order{}
	}

	simEntity := make(map[arena.Coords]arena.Entity, 64)
	simFieldRes := make(map[arena.Coords]uint, 64)
	for pos, h := range state.Hexes {
		if h == nil {
			continue
		}
		if h.Entity != nil {
			simEntity[pos] = *h.Entity
		}
		if h.Terrain == arena.TerrainField && h.Resources > 0 {
			simFieldRes[pos] = h.Resources
		}
	}

	simActed := make(map[arena.Coords]bool, len(candidates))
	simFlowers := state.PlayerFlowers(playerID)
	out := make([]*arena.Order, 0, min(len(candidates), maxOrders))

	for _, o := range candidates {
		if len(out) >= maxOrders {
			break
		}
		if o == nil || !o.IsValid() {
			continue
		}
		ent, ok := simEntity[o.Coords]
		if !ok || ent.Player != playerID || simActed[o.Coords] {
			continue
		}

		switch o.Type {
		case arena.OrderMove:
			if ent.Type != arena.EntityBee {
				continue
			}
			dst := o.Coords.Neighbour(o.Direction)
			dh := state.Hexes[dst]
			if dh == nil || !dh.Terrain.IsWalkable() {
				continue
			}
			if _, occ := simEntity[dst]; occ {
				continue
			}
			delete(simEntity, o.Coords)
			simEntity[dst] = ent
			simActed[dst] = true
			out = append(out, o)

		case arena.OrderAttack:
			if ent.Type != arena.EntityBee {
				continue
			}
			dst := o.Coords.Neighbour(o.Direction)
			if state.Hexes[dst] == nil {
				continue
			}
			target, hasTarget := simEntity[dst]
			if !hasTarget {
				continue
			}
			// Valid attack targets: enemy BEE, enemy WALL, friendly WALL (prison breakout),
			// or intentional friendly Collector-to-Courier flower relay (!ent.HasFlower -> carrying friendly BEE).
			validTarget := (target.Player != playerID && (target.Type == arena.EntityBee || target.Type == arena.EntityWall)) ||
				(target.Player == playerID && target.Type == arena.EntityWall) ||
				(target.Player == playerID && target.Type == arena.EntityBee && target.HasFlower && !ent.HasFlower)
			if !validTarget {
				continue
			}
			simActed[o.Coords] = true
			out = append(out, o)

		case arena.OrderForage:
			if ent.Type != arena.EntityBee {
				continue
			}
			if ent.HasFlower {
				adjOwnHive := false
				for _, n := range o.Coords.Neighbours() {
					if ne, exists := simEntity[n]; exists && ne.Player == playerID && ne.Type == arena.EntityHive {
						adjOwnHive = true
						break
					}
				}
				if !adjOwnHive {
					continue
				}
				ent.HasFlower = false
				simEntity[o.Coords] = ent
				simFlowers++
			} else {
				res := simFieldRes[o.Coords]
				if res == 0 {
					continue
				}
				simFieldRes[o.Coords] = res - 1
				ent.HasFlower = true
				simEntity[o.Coords] = ent
			}
			simActed[o.Coords] = true
			out = append(out, o)

		case arena.OrderBuildHive:
			if ent.Type != arena.EntityBee {
				continue
			}
			h := state.Hexes[o.Coords]
			if h == nil || !h.Terrain.IsWalkable() {
				continue
			}
			if state.Rules.HiveCost == 0 || simFlowers < state.Rules.HiveCost {
				continue
			}
			simFlowers -= state.Rules.HiveCost
			simEntity[o.Coords] = arena.Entity{Type: arena.EntityHive, Player: playerID}
			simActed[o.Coords] = true
			out = append(out, o)

		case arena.OrderSpawn:
			if ent.Type != arena.EntityHive {
				continue
			}
			dst := o.Coords.Neighbour(o.Direction)
			dh := state.Hexes[dst]
			if dh == nil || !dh.Terrain.IsWalkable() {
				continue
			}
			if _, occ := simEntity[dst]; occ {
				continue
			}
			if state.Rules.BeeCost == 0 || simFlowers < state.Rules.BeeCost {
				continue
			}
			simFlowers -= state.Rules.BeeCost
			simEntity[dst] = arena.Entity{Type: arena.EntityBee, Player: playerID}
			// Newly spawned bee is NOT marked in simActed so its same-turn FORAGE/MOVE validates.
			simActed[o.Coords] = true
			out = append(out, o)

		case arena.OrderBuildWall:
			if ent.Type != arena.EntityBee {
				continue
			}
			dst := o.Coords.Neighbour(o.Direction)
			dh := state.Hexes[dst]
			if dh == nil || !dh.Terrain.IsWalkable() {
				continue
			}
			if _, occ := simEntity[dst]; occ {
				continue
			}
			if state.Rules.WallCost > 0 && simFlowers < state.Rules.WallCost {
				continue
			}
			simFlowers -= state.Rules.WallCost
			simEntity[dst] = arena.Entity{Type: arena.EntityWall, Player: playerID}
			simActed[o.Coords] = true
			out = append(out, o)
		}
	}

	return out
}

// pickOutwardExploreNeighbor chooses a walkable unoccupied neighbor moving outward away
// from own hives (and favoring open space), rotating tie-break directions by beeIdx so
// bees spread across the map instead of all defaulting to DirE.
func pickOutwardExploreNeighbor(
	state *arena.GameState,
	pos arena.Coords,
	occupied map[arena.Coords]bool,
	ownHives []arena.Coords,
	beeIdx int,
) (arena.Direction, arena.Coords, bool) {
	bestScore := -math.MaxFloat64
	var bestDir arena.Direction
	var bestDest arena.Coords
	found := false

	offset := beeIdx % len(arena.AllDirections)
	for i := range len(arena.AllDirections) {
		dir := arena.AllDirections[(i+offset)%len(arena.AllDirections)]
		dest := pos.Neighbour(dir)
		nh := state.Hexes[dest]
		if nh == nil || !nh.Terrain.IsWalkable() || occupied[dest] {
			continue
		}

		openNeighbors := 0
		for _, n := range dest.Neighbours() {
			if nn := state.Hexes[n]; nn != nil && nn.Terrain.IsWalkable() && !occupied[n] {
				openNeighbors++
			}
		}

		sc := float64(openNeighbors)
		if len(ownHives) > 0 {
			sc += 10.0 * float64(nearestDistance(dest, ownHives))
		}
		if !found || sc > bestScore {
			found = true
			bestScore = sc
			bestDir = dir
			bestDest = dest
		}
	}
	return bestDir, bestDest, found
}
func pickGreedyNeighbor(
	state *arena.GameState,
	pos arena.Coords,
	occupied map[arena.Coords]bool,
	targets []arena.Coords,
) (arena.Direction, arena.Coords, bool) {
	var bestDir arena.Direction
	var bestDest arena.Coords
	bestDist := infDist
	found := false

	for _, dir := range arena.AllDirections {
		dest := pos.Neighbour(dir)
		nh := state.Hexes[dest]
		if nh == nil || !nh.Terrain.IsWalkable() || occupied[dest] {
			continue
		}
		d := nearestDistance(dest, targets)
		if !found || d < bestDist {
			found = true
			bestDist = d
			bestDir = dir
			bestDest = dest
		}
	}
	return bestDir, bestDest, found
}
