package bot

import (
	"cmp"
	"context"
	"math"
	"slices"

	"NPC/internal/arena"
)

type detourEntry struct {
	from      arena.Coords
	hasFlower bool
}

// botPolicy centralizes player-count-aware strategy parameters (1P, 2P, 3P, 4P, 5P, 6P)
// plus online opponent-adaptation modifiers derived strictly from live FOV observations.
type botPolicy struct {
	isSolo                     bool
	is2P                       bool
	is3P4P                     bool
	isCrowded5P6P              bool
	isFFA                      bool
	minBeesSecondHive          int
	minBeesSecondHiveRich      int
	minBeesThirdPlusHive       int
	hiveStepBees               int
	maxTargetHives             int
	richnessHiveDivisor        float64
	hardBeeCap                 int
	localRemoteRadius          int
	enemySeedDenyMaxOppDist    int
	enemySeedDenyMinOwnDist    int
	campRegrowWindow           uint
	campEnemyGuardRadius       int
	stealBaseVal               float64
	stealDepositBonus          float64
	interceptMaxChase          int
	interceptMaxHome           int
	interceptSwingNum          float64
	oscillationPenalty         float64
	enemyClusterPenalty        float64
	crossfireHivePenalty       float64
	centralClusterFieldPenalty float64
	allowIdleEnemyHarass       bool

	// Dynamic online adaptation modifiers (populated per turn from live FOV intel).
	intel             lobbyIntel
	spawnMargin       float64
	beeFloorBonus     int
	guardBonus        int
	blockerBonus      int
	hiveDefenseRadius int
	carrierSafetyMult float64
	hiveInfraBonus    float64
	dominantOpp       int
	protectLead2P     bool
}

func policyForGame(numPlayers int) botPolicy {
	switch {
	case numPlayers <= 1:
		return botPolicy{
			isSolo:                  true,
			minBeesSecondHive:       5,
			minBeesSecondHiveRich:   5,
			minBeesThirdPlusHive:    5,
			hiveStepBees:            3,
			maxTargetHives:          3,
			richnessHiveDivisor:     4.5,
			hardBeeCap:              12,
			localRemoteRadius:       10,
			enemySeedDenyMaxOppDist: 0,
			enemySeedDenyMinOwnDist: infDist,
			campRegrowWindow:        4,
			campEnemyGuardRadius:    0,
			stealBaseVal:            180.0,
			stealDepositBonus:       45.0,
			interceptMaxChase:       3,
			interceptMaxHome:        7,
			interceptSwingNum:       260.0,
			oscillationPenalty:      5.0,
			enemyClusterPenalty:     6.0,
			allowIdleEnemyHarass:    false,
			spawnMargin:             1.08,
			hiveDefenseRadius:       3,
			carrierSafetyMult:       1.0,
			dominantOpp:             -1,
		}
	case numPlayers == 2:
		// 2P Zero-Sum Duel: disciplined high-ROI hive scaling (up to 6 hives), high bee parity
		// ceiling (44), aggressive carrier steal/denial trades, and strict final-150-turn lead protection.
		return botPolicy{
			is2P:                       true,
			minBeesSecondHive:          5,
			minBeesSecondHiveRich:      5,
			minBeesThirdPlusHive:       8,
			hiveStepBees:               5,
			maxTargetHives:             6,
			richnessHiveDivisor:        2.7,
			hardBeeCap:                 44,
			localRemoteRadius:          12,
			enemySeedDenyMaxOppDist:    4,
			enemySeedDenyMinOwnDist:    4,
			campRegrowWindow:           5,
			campEnemyGuardRadius:       2,
			stealBaseVal:               240.0,
			stealDepositBonus:          65.0,
			interceptMaxChase:          4,
			interceptMaxHome:           9,
			interceptSwingNum:          330.0,
			oscillationPenalty:         5.5,
			enemyClusterPenalty:        6.0,
			crossfireHivePenalty:       0.0,
			centralClusterFieldPenalty: 0.0,
			allowIdleEnemyHarass:       false,
			spawnMargin:                1.06,
			hiveDefenseRadius:          3,
			carrierSafetyMult:          1.0,
			dominantOpp:                -1,
		}
	case numPlayers == 3:
		// 3P Multi-Front Economy & Third-Party Punish: fast safe expansion avoiding crossfire tie-breaks,
		// avoid 1v1 attrition wars against non-leaders, and focus harassers/stealers on dominantOpponent.
		return botPolicy{
			is3P4P:                     true,
			isFFA:                      true,
			minBeesSecondHive:          5,
			minBeesSecondHiveRich:      5,
			minBeesThirdPlusHive:       8,
			hiveStepBees:               5,
			maxTargetHives:             6,
			richnessHiveDivisor:        3.1,
			hardBeeCap:                 38,
			localRemoteRadius:          10,
			enemySeedDenyMaxOppDist:    3,
			enemySeedDenyMinOwnDist:    5,
			campRegrowWindow:           4,
			campEnemyGuardRadius:       2,
			stealBaseVal:               205.0,
			stealDepositBonus:          50.0,
			interceptMaxChase:          3,
			interceptMaxHome:           6,
			interceptSwingNum:          270.0,
			oscillationPenalty:         6.0,
			enemyClusterPenalty:        7.0,
			crossfireHivePenalty:       4.0,
			centralClusterFieldPenalty: 2.0,
			allowIdleEnemyHarass:       false,
			spawnMargin:                1.08,
			hiveDefenseRadius:          3,
			carrierSafetyMult:          1.0,
			dominantOpp:                -1,
		}
	case numPlayers == 4:
		// 4P Multi-Front Economy: build 4-6 zero-travel hive ranches preferring clean wings away from
		// 2+ distinct rivals; punish the scoreboard leader while keeping bee economy efficient.
		return botPolicy{
			is3P4P:                     true,
			isFFA:                      true,
			minBeesSecondHive:          5,
			minBeesSecondHiveRich:      5,
			minBeesThirdPlusHive:       8,
			hiveStepBees:               4,
			maxTargetHives:             6,
			richnessHiveDivisor:        3.1,
			hardBeeCap:                 36,
			localRemoteRadius:          10,
			enemySeedDenyMaxOppDist:    3,
			enemySeedDenyMinOwnDist:    4,
			campRegrowWindow:           4,
			campEnemyGuardRadius:       2,
			stealBaseVal:               195.0,
			stealDepositBonus:          45.0,
			interceptMaxChase:          3,
			interceptMaxHome:           5,
			interceptSwingNum:          255.0,
			oscillationPenalty:         6.5,
			enemyClusterPenalty:        7.5,
			crossfireHivePenalty:       5.0,
			centralClusterFieldPenalty: 3.0,
			allowIdleEnemyHarass:       false,
			spawnMargin:                1.08,
			hiveDefenseRadius:          3,
			carrierSafetyMult:          1.0,
			dominantOpp:                -1,
		}
	case numPlayers == 5:
		// 5P Crowded Asymmetric Arena (no rotational symmetry -> pure FOV scouting early):
		// spawn Bee #5-#6 to uncover 4-5 field clusters before locking Hive #2, then staff
		// zero-travel ranches cleanly with anti-cluster stun-lock avoidance.
		return botPolicy{
			isCrowded5P6P:              true,
			isFFA:                      true,
			minBeesSecondHive:          5,
			minBeesSecondHiveRich:      5,
			minBeesThirdPlusHive:       7,
			hiveStepBees:               4,
			maxTargetHives:             5,
			richnessHiveDivisor:        3.2,
			hardBeeCap:                 34,
			localRemoteRadius:          10,
			enemySeedDenyMaxOppDist:    3,
			enemySeedDenyMinOwnDist:    4,
			campRegrowWindow:           4,
			campEnemyGuardRadius:       2,
			stealBaseVal:               190.0,
			stealDepositBonus:          44.0,
			interceptMaxChase:          3,
			interceptMaxHome:           5,
			interceptSwingNum:          250.0,
			oscillationPenalty:         7.0,
			enemyClusterPenalty:        8.5,
			crossfireHivePenalty:       5.0,
			centralClusterFieldPenalty: 3.0,
			allowIdleEnemyHarass:       false,
			spawnMargin:                1.07,
			hiveDefenseRadius:          3,
			carrierSafetyMult:          1.03,
			dominantOpp:                -1,
		}
	default: // 6P High-Density Crowded Arena
		return botPolicy{
			isCrowded5P6P:              true,
			isFFA:                      true,
			minBeesSecondHive:          5,
			minBeesSecondHiveRich:      4,
			minBeesThirdPlusHive:       7,
			hiveStepBees:               4,
			maxTargetHives:             5,
			richnessHiveDivisor:        3.3,
			hardBeeCap:                 32,
			localRemoteRadius:          8,
			enemySeedDenyMaxOppDist:    3,
			enemySeedDenyMinOwnDist:    4,
			campRegrowWindow:           4,
			campEnemyGuardRadius:       2,
			stealBaseVal:               180.0,
			stealDepositBonus:          40.0,
			interceptMaxChase:          2,
			interceptMaxHome:           4,
			interceptSwingNum:          235.0,
			oscillationPenalty:         8.0,
			enemyClusterPenalty:        10.0,
			crossfireHivePenalty:       6.5,
			centralClusterFieldPenalty: 5.0,
			allowIdleEnemyHarass:       false,
			spawnMargin:                1.09,
			hiveDefenseRadius:          3,
			carrierSafetyMult:          1.05,
			dominantOpp:                -1,
		}
	}
}

// adaptPolicyOnline dynamically shifts bee-spawn thresholds, harasser/guard/blocker ratios,
// hive expansion urgency, and hive-defense radius from live opponent telemetry (zero hardcoded names).
// Calibrated to react strictly to genuinely extreme/out-scaling opponents without over-spending
// against standard balanced competitors.
func adaptPolicyOnline(
	pol botPolicy,
	mem *mapMemory,
	state *arena.GameState,
	playerID int,
	ownBeeCount int,
	ownHiveCount int,
	ownHives []arena.Coords,
	enemyBees []enemyBeeInfo,
) botPolicy {
	if pol.isSolo || mem == nil || state == nil {
		return pol
	}
	intel := mem.summarizeOpponents(state, playerID)
	pol.intel = intel

	enemyNearOwnHive := false
	for _, hv := range ownHives {
		if enemyBeeNear(hv, enemyBees, 5) {
			enemyNearOwnHive = true
			break
		}
	}

	// 1. Counter Swarm-Boomer / Mass-Stealer opponents ONLY when they are genuinely out-booming
	//    us during the active expansion window: match bee economy without late-game overspending.
	if intel.hasSwarmBoomer {
		if state.Turn < 220 && intel.maxOppBees >= ownBeeCount+2 {
			switch {
			case pol.is2P:
				pol.spawnMargin = min(pol.spawnMargin, 1.02)
				pol.beeFloorBonus += 2
			case pol.is3P4P:
				pol.spawnMargin = min(pol.spawnMargin, 1.04)
				pol.beeFloorBonus += 1
			case pol.isCrowded5P6P:
				pol.spawnMargin = min(pol.spawnMargin, 1.06)
				pol.hardBeeCap = min(36, pol.hardBeeCap+2)
			}
		}
		if enemyNearOwnHive {
			pol.guardBonus += 1
			pol.hiveDefenseRadius = max(pol.hiveDefenseRadius, 4)
		}
		pol.carrierSafetyMult = max(pol.carrierSafetyMult, 1.06)
	}

	// 2. Counter Hyper-Stun-Aggro opponents: route carriers & mobile bees more cautiously around
	//    stun clusters and add hive defense when enemies pressure our bases.
	if intel.hasStunAggro {
		if enemyNearOwnHive {
			pol.guardBonus = max(pol.guardBonus, 1)
			pol.hiveDefenseRadius = max(pol.hiveDefenseRadius, 4)
		}
		pol.carrierSafetyMult = max(pol.carrierSafetyMult, 1.08)
		pol.enemyClusterPenalty += 2.0
		if pol.isCrowded5P6P {
			pol.interceptMaxChase = min(pol.interceptMaxChase, 2)
		}
	}

	// 3. Counter Fast Multi-Hive Expanders: contest rich 3+ field clusters and deploy targeted
	//    Enemy Hive Denial Blockers once our economy is online (never starving early bee boom).
	if intel.hasFastExpander && intel.maxOppHives >= ownHiveCount {
		pol.hiveInfraBonus += 2.5
		if ownBeeCount >= 12 && state.Turn >= 115 {
			pol.blockerBonus += 1
		}
	}

	// 4. Counter Passive / Low-Bee Hoarders in crowded FFA: keep bee spending lean to bank 1st place.
	if intel.allPassiveLean && !intel.hasSwarmBoomer && !intel.hasFastExpander {
		if pol.isCrowded5P6P {
			pol.spawnMargin = max(pol.spawnMargin, 1.14)
			pol.beeFloorBonus -= 2
		} else if pol.is3P4P {
			pol.spawnMargin = max(pol.spawnMargin, 1.11)
			pol.beeFloorBonus -= 1
		}
	}

	return pol
}

func (p botPolicy) minBeesForNextHive(ownHiveCount int) int {
	step := p.hiveStepBees
	if step <= 0 {
		step = 4
	}
	switch {
	case ownHiveCount <= 1:
		return p.minBeesSecondHive
	case ownHiveCount == 2:
		return p.minBeesThirdPlusHive
	case ownHiveCount == 3:
		return p.minBeesThirdPlusHive + step
	case ownHiveCount == 4:
		return p.minBeesThirdPlusHive + 2*step
	case ownHiveCount == 5:
		return p.minBeesThirdPlusHive + 3*step
	default:
		return p.minBeesThirdPlusHive + 4*step
	}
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
	recentDetourTurn  uint
	recentDetourFrom  map[arena.Coords]detourEntry
	lastMoveTurn      uint
	lastMoveFrom      map[arena.Coords]detourEntry
}

// New constructs a new Bot with persistent map memory and v2.0.0 role state.
func New() *Bot {
	return &Bot{
		mem:              newMapMemory(),
		topo:             newMapTopology(),
		lockedHarvesters: make(map[arena.Coords]bool, 32),
		lockedCollectors: make(map[arena.Coords]bool, 32),
		activeCollectors: make(map[arena.Coords]bool, 8),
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

	// Build deposit-zone shortest-path distance field (0 at any open walkable hex adjacent to an
	// own hive; enemy walls on deposit hexes or corridors are traversable at wallStepCost; deposit
	// hexes occupied by enemy bees are penalized above wallStepCost so carrying bees route around
	// them or break enemy-wall hive blockades instead of oscillating outside a besieged hive).
	depositHexes := collectDepositHexes(b.mem, ownHives, staticBlocked)
	depositCosts := depositSourceCosts(depositHexes, enemyBees, wallStepCost)
	distToDeposit := distanceFieldWeightedWithCosts(b.mem, depositHexes, depositCosts, staticBlocked, enemyWalls, wallStepCost)

	remTurns := remainingTurns(state)
	pol := adaptPolicyOnline(policyForGame(state.NumPlayers), b.mem, state, playerID, len(ownBees), len(ownHives), ownHives, enemyBees)
	stunChance := state.Rules.StunChance
	if stunChance <= 0 {
		stunChance = 0.5
	}
	knownFields := b.mem.knownFields()
	frontiers := b.mem.frontierHexes()
	noKnownFieldFlowers := len(knownFields) == 0

	// Amortized global topology & 1-tile choke analysis (bounded to <= 4ms, throttled).
	if b.topo == nil {
		b.topo = newMapTopology()
	}
	if ctx.Err() == nil {
		b.topo.update(ctx, state, b.mem, ownHives, ownBees, enemyHives, staticBlocked)
	}

	acted := make(map[arena.Coords]bool, len(ownBees))
	stationary := make(map[arena.Coords]bool, len(ownBees))

	var (
		ownCarriers              []beeInfo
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
		if bee.hasFlower {
			ownCarriers = append(ownCarriers, bee)
		}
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
	if state.NumPlayers == 2 && (len(knownFields) >= 36 || estFPPGlobal >= 18.0) {
		targetHives = min(pol.maxTargetHives, max(targetHives, 6))
	} else if state.NumPlayers == 2 && (len(knownFields) >= 24 || estFPPGlobal >= 12.0) {
		targetHives = min(pol.maxTargetHives, max(targetHives, 5))
	} else if state.NumPlayers == 3 && !leanFFAGlobal && estFPPGlobal >= 12.5 {
		targetHives = min(pol.maxTargetHives, max(targetHives, 5))
	} else if state.NumPlayers == 4 && !leanFFAGlobal && (len(knownFields) >= 28 || estFPPGlobal >= 8.0) {
		targetHives = min(pol.maxTargetHives, max(targetHives, 5))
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
	if ctx.Err() == nil && state.Rules.HiveCost > 0 && availableFlowers >= state.Rules.HiveCost &&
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
			staticBlocked[hiveBee] = true
			availableFlowers -= state.Rules.HiveCost
			ownHives = append(ownHives, hiveBee)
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
		if hasHiveAnchor && availableFlowers+10 >= state.Rules.HiveCost {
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
				harv := harvestableAmount(state, b.mem, bee.pos, h.Resources, depDist, fieldTicks, ownHives, enemyBees, enemyHives)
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
		hasFreeAdjField := hasFreeAdjacentHarvestableField(state, b.mem, bee.pos, occupied, distToDeposit, ownHives, enemyBees, enemyHives)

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

	// Precompute per-bee shortest paths (guarded by ctx.Err() for strict time-budget safety).
	beeBFS := make(map[arena.Coords]bfsPaths, len(remainingEmpty))
	for _, bee := range remainingEmpty {
		if ctx.Err() != nil {
			break
		}
		beeBFS[bee.pos] = computeBFSWeighted(b.mem, bee.pos, staticBlocked, enemyWalls, wallStepCost)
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

	// Free idle-bee harassment: any remaining unacted, unmoved empty bee (e.g., camped on a
	// preserved 1-flower regrowth seed or momentarily idle with no improving move) attacks an
	// adjacent enemy bee at zero opportunity cost (without dogpiling an already-attacked empty enemy).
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
				val := 10.0
				if nh.Entity.HasFlower {
					val = 100.0
				} else if nh.Terrain == arena.TerrainField && nh.Resources > 0 {
					val = 30.0
				}
				if val > bestVal {
					bestVal = val
					bestDir = dir
					bestTarget = n
					bestIsCarrier = nh.Entity.HasFlower
				}
			}
			if bestVal > 0 {
				tacticalAttackOrders = append(tacticalAttackOrders, scoredOrder{
					order: &arena.Order{
						Type:      arena.OrderAttack,
						Player:    playerID,
						Coords:    bee.pos,
						Direction: bestDir,
					},
					score: bestVal,
				})
				if !bestIsCarrier {
					emptyEnemyAttackers[bestTarget]++
				}
				moved[bee.pos] = true
				stationary[bee.pos] = true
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
	canReserveForHive := len(ownBees) >= minBeesAfterBuild ||
		(len(ownHives) == 1 && len(ownBees) >= minBeesAnchorGate && availableFlowers+6 >= state.Rules.HiveCost)
	if hasHiveAnchor && canReserveForHive && state.Rules.HiveCost > 0 {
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
		builderClose := anchorDist <= maxReserveDist && !anchorContested && !thinArmy
		if builderClose {
			switch {
			case pol.is2P:
				hiveReserve = state.Rules.HiveCost
			case pol.is3P4P || state.NumPlayers == 5:
				// In 3P/4P and asymmetric blind-FOV 5P, allow Bee #6 when flowers < HiveCost-6
				// so scouting & early cluster discovery never stall at 5 bees.
				if len(ownBees) >= minBeesAfterBuild+1 || availableFlowers+6 >= state.Rules.HiveCost {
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
					harvestableAmount(state, b.mem, spawnPos, dh.Resources, spawnDepDist, spawnFieldTicks, ownHives, enemyBees, enemyHives) > 0 {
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
		}
	}

	// Classify move urgency for round-by-round priority ordering and propagate urgency bottom-up
	// along chain prerequisites so leading bees always vacate before urgent followers.
	// Any carrier move feeding a dynamicRelayOrder gets urgency >= 1 so it executes in Phase A1
	// strictly before Phase C1b relay-takes!
	for i := range plannedMoves {
		mv := &plannedMoves[i]
		mv.urgency = classifyMoveUrgency(*mv, interceptBees[mv.from], distToDeposit, enemyBees, state, remTurns)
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
	finalize := func() []*arena.Order {
		final := validateAndFinalizeOrders(state, playerID, orders, maxOrders)
		b.mem.recordOwnTurnPlans(state, playerID, final, ownHives)
		return final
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
	for _, so := range allPhaseCSteals {
		if !appendOrder(so.order) {
			return finalize()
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

	// Tail: Low-priority idle stationary pokes & non-urgent blocking-wall ATTACKs.
	sortScoredOrders(rs.idleHarassStuns)
	for _, so := range rs.idleHarassStuns {
		if so.order != nil && relayUsedReceiver[so.order.Coords] {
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
				harvestableAmount(state, b.mem, bee.pos, h.Resources, depDist, fieldTicks, ownHives, enemyBees, enemyHives) > 0 {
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

func remainingTurns(state *arena.GameState) uint {
	if state == nil || state.Rules.MaxTurns == 0 {
		return 1000
	}
	if state.Turn >= state.Rules.MaxTurns {
		return 0
	}
	return state.Rules.MaxTurns - state.Turn
}

// canCompleteHarvestCycle reports whether a bee at travelDist from a field with
// deposit distance depDist can reach the field, FORAGE, travel to a deposit hex,
// and FORAGE-deposit before MaxTurns (per GAME_SPEC.md, flowers still held at
// MaxTurns do not count toward score).
func canCompleteHarvestCycle(state *arena.GameState, travelDist, depDist int) bool {
	if state == nil || travelDist >= infDist || depDist >= infDist {
		return false
	}
	if state.Rules.MaxTurns == 0 {
		return true
	}
	return uint(travelDist+1+depDist+1) <= remainingTurns(state)
}

// fieldRemainingRegrowthTicks counts future multiples of RegrowInterval for a field
// at (travelDist, depDist) that occur early enough before MaxTurns for a regrown
// flower to still be reached, harvested, and deposited.
func fieldRemainingRegrowthTicks(state *arena.GameState, travelDist, depDist int) uint {
	if state == nil || state.Rules.RegrowInterval == 0 || travelDist >= infDist || depDist >= infDist {
		return 0
	}
	if state.Rules.MaxTurns == 0 {
		return max(uint(1), 1000/state.Rules.RegrowInterval)
	}
	if !canCompleteHarvestCycle(state, travelDist, depDist) {
		return 0
	}
	// After regrowth completes at tick T, harvesting (1) + moving to deposit hex (depDist)
	// + depositing (1) takes depDist + 2 turns before MaxTurns (which triggers GameOver).
	postRegrowTurns := uint(depDist + 2)
	if state.Rules.MaxTurns <= postRegrowTurns {
		return 0
	}
	lastUsefulTurn := state.Rules.MaxTurns - postRegrowTurns
	if lastUsefulTurn <= state.Turn {
		return 0
	}
	return lastUsefulTurn/state.Rules.RegrowInterval - state.Turn/state.Rules.RegrowInterval
}

func turnsUntilNextRegrow(state *arena.GameState) uint {
	if state == nil || state.Rules.RegrowInterval == 0 {
		return 0
	}
	interval := state.Rules.RegrowInterval
	nextTick := (state.Turn/interval + 1) * interval
	return nextTick - state.Turn
}

// canEnemyClaimSeedBeforeRegrow reports whether a nearby visible enemy bee can
// realistically reach and claim a 1-flower seed at pos before the next regrowth tick.
func canEnemyClaimSeedBeforeRegrow(
	state *arena.GameState,
	pos arena.Coords,
	enemyBees []enemyBeeInfo,
	enemyHives []arena.Coords,
) bool {
	if len(enemyBees) == 0 || state == nil || state.Rules.RegrowInterval == 0 {
		return false
	}
	turnsToRegrow := turnsUntilNextRegrow(state)
	contestRadius := state.Rules.FieldOfView
	if contestRadius <= 0 {
		contestRadius = 4
	}

	for _, eb := range enemyBees {
		d := pos.Distance(eb.pos)
		if d > contestRadius {
			continue
		}
		var claimTurns uint
		if !eb.hasFlower {
			// Empty enemy bee requires d moves + 1 FORAGE turn to claim the seed.
			claimTurns = uint(d + 1)
		} else if len(enemyHives) > 0 {
			// Carrying enemy must deposit adjacent to a hive first, then travel to pos and FORAGE.
			dToHive := max(0, nearestDistance(eb.pos, enemyHives)-1)
			dHiveToField := max(0, nearestDistance(pos, enemyHives)-1)
			claimTurns = uint(dToHive + 1 + dHiveToField + 1)
		} else {
			// Conservative lower bound when enemy hive location is not yet known.
			claimTurns = uint(d + 3)
		}
		if claimTurns <= turnsToRegrow {
			return true
		}
	}
	return false
}

// isEnemyScorchedEarth reports whether opponents in this match are empirically observed to be
// destroying own-side or neutral regrowth fields to 0 flowers (ignoring enemy-side fields we
// intentionally denied ourselves).
func isEnemyScorchedEarth(state *arena.GameState, mem *mapMemory, ownHives, enemyHives []arena.Coords) bool {
	if state == nil || state.NumPlayers <= 1 || mem == nil {
		return false
	}
	_, dead, ratio := mem.territoryFieldSurvivalStats(ownHives, enemyHives)
	if state.NumPlayers >= 4 {
		return dead >= 4 && ratio < 0.78
	}
	return dead >= 4 && ratio < 0.85
}

func harvestableAmount(
	state *arena.GameState,
	mem *mapMemory,
	pos arena.Coords,
	resources uint,
	depDist int,
	fieldRegrowTicks uint,
	ownHives []arena.Coords,
	enemyBees []enemyBeeInfo,
	enemyHives []arena.Coords,
) uint {
	if resources == 0 {
		return 0
	}
	if fieldRegrowTicks == 0 {
		// Endgame drain: no future regrowth tick at this field can still be harvested and deposited.
		return resources
	}
	if resources > 1 {
		return resources - 1
	}
	// resources == 1 and fieldRegrowTicks > 0:
	// Asymmetric seed warfare:
	//  1. Deny enemy-territory seeds (strictly closer to an enemy hive than our own hives,
	//     and outside our home deposit zone): in 2P zero-sum play, killing an opponent's
	//     regrowth seed yields +1 now and denies 15-20 future flowers from our sole opponent.
	//  2. On the final regrowth tick, claim a 1-flower seed if a nearby enemy can take it first.
	//  3. In a genuinely scorched-earth lobby (measured on own/neutral fields, never triggered
	//     by our own enemy-seed kills), harvest contested mid-map seeds when an empty enemy is
	//     poised to kill them before regrowth — while STILL protecting our own home-territory seeds.
	pol := policyForGame(0)
	if state != nil {
		pol = policyForGame(state.NumPlayers)
	}
	dOwn := depDist + 1
	if len(ownHives) > 0 {
		dOwn = nearestDistance(pos, ownHives)
	}
	dOpp := infDist
	if len(enemyHives) > 0 {
		dOpp = nearestDistance(pos, enemyHives)
	}

	if len(enemyHives) > 0 && dOpp < dOwn && dOwn >= pol.enemySeedDenyMinOwnDist && dOpp <= pol.enemySeedDenyMaxOppDist {
		return 1
	}
	if fieldRegrowTicks == 1 && canEnemyClaimSeedBeforeRegrow(state, pos, enemyBees, enemyHives) {
		return 1
	}
	if isEnemyScorchedEarth(state, mem, ownHives, enemyHives) {
		isStrictlyOwnHome := depDist <= 2 || (len(enemyHives) > 0 && dOwn <= 3 && dOwn < dOpp)
		minContestedDep := 3
		maxEnemyDist := 2
		if !isStrictlyOwnHome && depDist >= minContestedDep && canEnemyClaimSeedBeforeRegrowWithin(state, pos, enemyBees, maxEnemyDist) {
			return 1
		}
	}
	return 0
}

// canEnemyClaimSeedBeforeRegrowWithin checks if an empty enemy bee within maxDist hexes of pos
// can reach and harvest the seed before the next regrowth tick.
func canEnemyClaimSeedBeforeRegrowWithin(
	state *arena.GameState,
	pos arena.Coords,
	enemyBees []enemyBeeInfo,
	maxDist int,
) bool {
	if len(enemyBees) == 0 || state == nil || state.Rules.RegrowInterval == 0 {
		return false
	}
	turnsToRegrow := turnsUntilNextRegrow(state)
	for _, eb := range enemyBees {
		if eb.hasFlower {
			continue
		}
		d := pos.Distance(eb.pos)
		if d <= maxDist && uint(d+1) <= turnsToRegrow {
			return true
		}
	}
	return false
}

// fieldStalenessAdjustment computes a confidence multiplier and a trip-distance-scaled
// penalty for an out-of-FOV field estimate so stale, unverified fields do not lure bees
// on long wasted trips.
func fieldStalenessAdjustment(
	pos arena.Coords,
	kh knownHex,
	dBF int,
	state *arena.GameState,
	mem *mapMemory,
) (confidence float64, penalty float64) {
	if state == nil || state.Turn <= kh.lastSeenTurn {
		return 1.0, 0.0
	}
	age := float64(state.Turn - kh.lastSeenTurn)
	interval := float64(state.Rules.RegrowInterval)
	if interval <= 0 {
		interval = 40.0
	}
	staleUnits := age / interval
	cappedUnits := min(staleUnits, 4.0)
	trip := float64(max(0, dBF))

	if state.NumPlayers > 1 {
		nearEnemy := mem != nil && mem.isNearEnemyActivity(pos, kh.lastSeenTurn, state.Turn, state.Rules.RegrowInterval)
		decayRate := 0.55
		riskFactor := 1.0
		if nearEnemy {
			decayRate = 1.15
			riskFactor = 1.75
		}
		confidence = 1.0 / (1.0 + decayRate*staleUnits)
		penalty = cappedUnits * (2.5 + 0.65*trip) * riskFactor
		return confidence, penalty
	}

	confidence = 1.0 / (1.0 + 0.25*staleUnits)
	penalty = cappedUnits * (1.2 + 0.35*trip)
	return confidence, penalty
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
	conf, penalty := fieldStalenessAdjustment(pos, kh, dBF, state, mem)
	return base*conf - penalty
}

func directionBetween(from, to arena.Coords) arena.Direction {
	for _, dir := range arena.AllDirections {
		if from.Neighbour(dir) == to {
			return dir
		}
	}
	return ""
}

func minBeeDistToField(field arena.Coords, bees []beeInfo, beeBFS map[arena.Coords]bfsPaths) int {
	best := infDist
	for _, bee := range bees {
		d := bee.pos.Distance(field)
		if paths, ok := beeBFS[bee.pos]; ok {
			d = paths.distance(field)
		}
		if d < best {
			best = d
		}
	}
	return best
}

func collectDepositHexes(mem *mapMemory, ownHives []arena.Coords, staticBlocked map[arena.Coords]bool) []arena.Coords {
	seen := make(map[arena.Coords]bool, len(ownHives)*6)
	var out []arena.Coords
	for _, hive := range ownHives {
		for _, n := range hive.Neighbours() {
			if seen[n] || !mem.isWalkable(n) || staticBlocked[n] {
				continue
			}
			seen[n] = true
			out = append(out, n)
		}
	}
	slices.SortFunc(out, compareCoords)
	return out
}

func lookupDist(distMap map[arena.Coords]int, pos arena.Coords) int {
	if d, ok := distMap[pos]; ok {
		return d
	}
	return infDist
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
		harv := harvestableAmount(state, mem, f, kh.resources, dFH, fieldTicks, ownHives, enemyBees, enemyHives)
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
					if interceptLoad[ct.enemyPos] >= 1 {
						continue
					}
					dBI := bee.pos.Distance(ct.interceptGoal)
					if hasPaths {
						dBI = paths.distance(ct.interceptGoal)
						if dBI >= infDist {
							continue
						}
					}
					sc, ok := evalCarrierIntercept(
						state, bee.pos, ct.enemyPos, ct.enemyPlayer, ct.interceptGoal, dBI,
						distToDeposit, enemyBees, enemyHives, remTurns, stunChance, pol,
					)
					if !ok {
						continue
					}
					cand := targetPair{
						beeIdx:      i,
						goal:        ct.interceptGoal,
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
					g := pickInterceptGoal(state, eb.pos, enemyHives, mem, staticBlocked, distToDeposit, enemyBees)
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

// countOtherEmptyEnemiesNear counts empty enemy bees within maxDist of pos, excluding excludePos.
func countOtherEmptyEnemiesNear(pos, excludePos arena.Coords, enemyBees []enemyBeeInfo, maxDist int) int {
	cnt := 0
	for _, eb := range enemyBees {
		if eb.pos == excludePos || eb.hasFlower {
			continue
		}
		if pos.Distance(eb.pos) <= maxDist {
			cnt++
		}
	}
	return cnt
}

// countOtherEnemiesNear counts all enemy bees within maxDist of pos, excluding excludePos.
func countOtherEnemiesNear(pos, excludePos arena.Coords, enemyBees []enemyBeeInfo, maxDist int) int {
	cnt := 0
	for _, eb := range enemyBees {
		if eb.pos == excludePos {
			continue
		}
		if pos.Distance(eb.pos) <= maxDist {
			cnt++
		}
	}
	return cnt
}

// countOpenEscapeNeighbors counts walkable, currently unoccupied neighbors of pos.
func countOpenEscapeNeighbors(state *arena.GameState, pos arena.Coords) int {
	exits := 0
	for _, n := range pos.Neighbours() {
		if nh := state.Hexes[n]; nh != nil && nh.Terrain.IsWalkable() && nh.Entity == nil {
			exits++
		}
	}
	return exits
}

// evalCarrierStealAttack scores attacking an adjacent flower-carrying enemy bee at enemyPos.
// Accounts for FFA vs 2P swing value, multi-bee dogpiling, whiff risk on mobile carriers,
// and counter-steal exposure near multiple empty enemies.
// Returns -math.MaxFloat64 when attacking is low-EV.
func evalCarrierStealAttack(
	state *arena.GameState,
	beePos arena.Coords,
	enemyPos arena.Coords,
	enemyPlayer int,
	beeDepDist int,
	enemyBees []enemyBeeInfo,
	enemyHives []arena.Coords,
	carrierAttackers map[arena.Coords]int,
	hasFreeAdjField bool,
	stunChance float64,
	noKnownFieldFlowers bool,
	remTurns uint,
	pol botPolicy,
) float64 {
	isFFA := state != nil && state.NumPlayers > 2
	priorAttackers := carrierAttackers[enemyPos]
	isAboutToDeposit := isAdjacentToCoords(enemyPos, enemyHives)
	if noKnownFieldFlowers {
		maxAttackers := 3
		if isFFA {
			maxAttackers = 2
		}
		if priorAttackers >= maxAttackers {
			return -math.MaxFloat64
		}
	} else if isFFA {
		maxFFA := 1
		if isAboutToDeposit && (!hasFreeAdjField || remTurns <= 45) {
			maxFFA = 2 // Coordinated 2-bee steal (75% hit rate) on last-chance enemy hive deposit!
		}
		if priorAttackers >= maxFFA {
			return -math.MaxFloat64
		}
	} else {
		if priorAttackers >= 2 {
			return -math.MaxFloat64
		}
		if priorAttackers >= 1 && (hasFreeAdjField || (!isAboutToDeposit && beeDepDist > 6 && remTurns > 45)) {
			return -math.MaxFloat64
		}
	}

	adjEmptyEnemies := countOtherEmptyEnemiesNear(beePos, enemyPos, enemyBees, 1)

	// In FFA, avoid diving into multi-enemy counter-steal swarms far from our own hive
	// unless all field flowers are depleted or we are in the final endgame denial window.
	if !noKnownFieldFlowers && isFFA && remTurns > 45 && adjEmptyEnemies >= 2 && beeDepDist >= 5 {
		return -math.MaxFloat64
	}

	// 2P flower steal is a +2 relative swing; in FFA denying one opponent is worth slightly less
	// relative to uninvolved players unless targeting the scoreboard leader (dominantOpp).
	baseVal := pol.stealBaseVal
	depositBonus := pol.stealDepositBonus
	if baseVal <= 0 && state != nil {
		p := policyForGame(state.NumPlayers)
		baseVal = p.stealBaseVal
		depositBonus = p.stealDepositBonus
	}

	sc := stunChance * (baseVal / float64(beeDepDist+2))
	if isAboutToDeposit {
		sc += depositBonus * stunChance
	} else {
		// Mobile carriers with open escape hexes frequently move away in earlier rounds,
		// causing INVALID_TARGET whiffs; discount proportionally so guaranteed FORAGE wins.
		openExits := countOpenEscapeNeighbors(state, enemyPos)
		switch {
		case openExits >= 4:
			sc *= 0.55
		case openExits == 3:
			sc *= 0.72
		}
	}

	// Multi-player third-party punish: prioritize stealing from dominantOpponent!
	if isFFA && pol.dominantOpp >= 0 {
		if enemyPlayer == pol.dominantOpp {
			sc *= 1.35
		} else if !isAboutToDeposit && remTurns > 45 {
			sc *= 0.85
		}
	}

	// Endgame carrier denial (T850-T1000): denying late enemy deposits is permanent!
	if state != nil && state.Rules.MaxTurns > 0 {
		if remTurns <= 45 {
			sc *= 1.45
		} else if remTurns <= 150 {
			sc *= 1.20
		}
	}

	// Discount for counter-steal exposure if other empty enemies are adjacent.
	if adjEmptyEnemies > 0 {
		sc /= (1.0 + 0.18*float64(adjEmptyEnemies))
	}

	if priorAttackers > 0 {
		// Marginal hit probability for a 2nd attacker is only (1-p)*p instead of p.
		sc *= 0.45
	}

	return sc
}

// evalEmptyEnemyAttack scores attacking an adjacent empty enemy bee at enemyPos to either
// directly protect a threatened friendly carrier or disrupt an immediate high-value harvest
// on a field near our hive / active harvest lane.
// Returns -math.MaxFloat64 when attacking is not warranted (avoiding low-EV 1-for-0.5 stun trades).
func evalEmptyEnemyAttack(
	state *arena.GameState,
	beePos arena.Coords,
	enemyPos arena.Coords,
	enemyHex *arena.Hex,
	beeDepDist int,
	ownCarriers []beeInfo,
	knownFields []arena.Coords,
	occupied map[arena.Coords]bool,
	distToDeposit map[arena.Coords]int,
	enemyBees []enemyBeeInfo,
	emptyEnemyAttackers map[arena.Coords]int,
	hasFreeAdjField bool,
	stunChance float64,
	pol botPolicy,
) float64 {
	isFFA := state != nil && state.NumPlayers > 2
	total := 0.0
	triggered := false

	// 1. Protect threatened friendly flower-carrying bees adjacent to this enemy,
	//    widening protection range slightly when defending against detected Swarm-Boomer / Stun-Aggro.
	threatenedCount := 0
	minCarrierDepDist := infDist
	adjOtherEmpty := countOtherEmptyEnemiesNear(beePos, enemyPos, enemyBees, 1)
	maxProtDep := 8
	if pol.hiveDefenseRadius >= 4 {
		maxProtDep = 10
	}
	if adjOtherEmpty <= 1 && beeDepDist <= maxProtDep {
		for _, c := range ownCarriers {
			if c.pos.Distance(enemyPos) == 1 {
				d := lookupDist(distToDeposit, c.pos)
				if d == 0 {
					continue
				}
				safeExits := 0
				for _, n := range c.pos.Neighbours() {
					if nh := state.Hexes[n]; nh != nil && nh.Terrain.IsWalkable() && !occupied[n] && !hasAdjacentEnemyBee(n, enemyBees) {
						safeExits++
					}
				}
				if d > 3 && safeExits >= 2 {
					continue
				}
				threatenedCount++
				if d < minCarrierDepDist {
					minCarrierDepDist = d
				}
			}
		}
	}
	maxProtectors := min(1, threatenedCount)
	if threatenedCount > 0 && emptyEnemyAttackers[enemyPos] < maxProtectors {
		if minCarrierDepDist >= infDist {
			minCarrierDepDist = 4
		}
		total += stunChance * (50.0/float64(minCarrierDepDist+2) + 15.0)
		if threatenedCount > 1 {
			total += float64(threatenedCount-1) * 8.0 * stunChance
		}
		triggered = true
	}

	// 2. Contest an immediate high-value harvest ONLY when the enemy is standing directly
	//    on a hive-adjacent FIELD (with >=2 flowers) or no other open nearby field exists
	//    and the enemy is on a close home-lane field. In crowded 5P/6P, strictly skip
	//    unprofitable 1-for-0.5 stun trades away from our own deposit ring!
	if emptyEnemyAttackers[enemyPos] == 0 && !hasFreeAdjField &&
		enemyHex.Terrain == arena.TerrainField && enemyHex.Resources > 0 {
		fieldDepDist := lookupDist(distToDeposit, enemyPos)
		nearOtherEnemies := countOtherEnemiesNear(beePos, enemyPos, enemyBees, 2)

		hasOtherNearbyField := false
		for _, f := range knownFields {
			if f == enemyPos || occupied[f] {
				continue
			}
			if beePos.Distance(f) <= 5 {
				hasOtherNearbyField = true
				break
			}
		}

		inHomeLane := false
		if fieldDepDist < infDist {
			if pol.isCrowded5P6P {
				inHomeLane = fieldDepDist == 0 && enemyHex.Resources >= 2
			} else if enemyHex.Resources == 1 {
				// Never waste turns attacking an enemy camped on a 1-flower seed when other fields are open.
				inHomeLane = fieldDepDist <= 2 && !hasOtherNearbyField
			} else {
				inHomeLane = fieldDepDist == 0 ||
					(!isFFA && fieldDepDist <= 2 && !hasOtherNearbyField)
			}
		}
		safeExposure := adjOtherEmpty == 0 && (!isFFA || nearOtherEnemies < 2)
		if inHomeLane && safeExposure {
			imminent := stunChance * (42.0/float64(beeDepDist+2) + 12.0)
			if enemyHex.Resources == 1 {
				imminent += 14.0 * stunChance
			}
			total += imminent
			triggered = true
		}
	}

	if !triggered {
		return -math.MaxFloat64
	}
	return total
}

// evalCarrierIntercept scores assigning an empty bee at beePos to chase/intercept a
// flower-carrying enemy at enemyPos via interceptGoal. Restrains deep chases far from
// our hive, geometrically uncatchable tail-chases, non-leader FFA attrition wars, and
// high counter-stun enemy clusters.
func evalCarrierIntercept(
	state *arena.GameState,
	beePos arena.Coords,
	enemyPos arena.Coords,
	enemyPlayer int,
	interceptGoal arena.Coords,
	dBI int,
	distToDeposit map[arena.Coords]int,
	enemyBees []enemyBeeInfo,
	enemyHives []arena.Coords,
	remTurns uint,
	stunChance float64,
	pol botPolicy,
) (float64, bool) {
	isFFA := pol.isFFA
	maxChase := pol.interceptMaxChase
	maxHome := pol.interceptMaxHome
	if maxChase <= 0 && state != nil {
		p := policyForGame(state.NumPlayers)
		isFFA = p.isFFA
		maxChase = p.interceptMaxChase
		maxHome = p.interceptMaxHome
	}
	// In 3P/4P+ FFA, avoid deep 1v1 attrition chases far from home against a lagging opponent
	// when a clear scoreboard leader exists; still defend our own home lanes (dHome <= 2),
	// take immediate 1-step steals, and contest all carriers in the final 45 turns!
	if isFFA && pol.dominantOpp >= 0 && enemyPlayer != pol.dominantOpp && dBI >= 2 && remTurns > 45 {
		dHomeCheck := lookupDist(distToDeposit, interceptGoal)
		if dHomeCheck >= 3 {
			return 0, false
		}
	}
	if dBI <= 0 || dBI > maxChase {
		return 0, false
	}

	dHome := lookupDist(distToDeposit, interceptGoal)
	if dHome >= infDist || dHome > maxHome {
		return 0, false
	}
	if isFFA && dBI >= 2 && dHome > 2 && !(pol.dominantOpp >= 0 && enemyPlayer == pol.dominantOpp && dHome <= 4) {
		return 0, false
	}
	cycle := dBI + 1 + dHome + 1
	if state != nil && state.Rules.MaxTurns > 0 && uint(cycle) > remTurns && remTurns > 45 {
		return 0, false
	}

	// Geometric catchability & deposit-race check when enemy hives are known.
	depositRaceFactor := 1.0
	if len(enemyHives) > 0 {
		ebDistToHive := nearestDistance(enemyPos, enemyHives)
		beeDistToEnemyHive := nearestDistance(beePos, enemyHives)
		if ebDistToHive <= 2 && dBI >= 3 {
			return 0, false
		}
		if dBI > 1 && beeDistToEnemyHive > ebDistToHive+1 {
			return 0, false
		}
		if ebDistToHive <= 2 && dBI == 2 {
			depositRaceFactor = 0.65
		}
		if isAdjacentToCoords(interceptGoal, enemyHives) {
			depositRaceFactor *= 0.88
		}
	} else if dBI >= 2 {
		depositRaceFactor = 0.85
	}

	// Counter-stun / multi-enemy cluster exposure around the intercept point.
	adjEmpty := countOtherEmptyEnemiesNear(interceptGoal, enemyPos, enemyBees, 1)
	nearEmpty := countOtherEmptyEnemiesNear(interceptGoal, enemyPos, enemyBees, 2)
	if adjEmpty >= 2 {
		return 0, false
	}
	if pol.isCrowded5P6P && dBI >= 2 && nearEmpty >= 2 {
		return 0, false
	}
	if isFFA && nearEmpty >= 2 && dHome >= 3 {
		return 0, false
	}

	// Whiff / catch probability decays steeply with chase distance.
	catchProb := 0.90
	switch dBI {
	case 2:
		catchProb = 0.68
	case 3:
		catchProb = 0.45
	case 4:
		catchProb = 0.34
	}
	if dBI >= 2 && countOpenEscapeNeighbors(state, enemyPos) >= 4 {
		catchProb *= 0.85
	}
	if state != nil {
		if gh := state.Hexes[interceptGoal]; gh != nil && gh.Entity != nil {
			catchProb *= 0.72
		}
	}

	swingNum := pol.interceptSwingNum
	if swingNum <= 0 {
		swingNum = 255.0
	}
	sc := stunChance * catchProb * depositRaceFactor * (swingNum / float64(max(1, cycle)))

	if dBI == 1 {
		if dHome <= 3 {
			sc += 18.0 * stunChance
		} else if dHome <= 5 {
			sc += 10.0 * stunChance
		}
	} else if dBI == 2 && dHome <= 3 {
		sc += 6.0 * stunChance
	}

	// Multi-player leader focus + endgame denial scaling.
	if isFFA && pol.dominantOpp >= 0 && enemyPlayer == pol.dominantOpp {
		sc *= 1.35
	}
	if state != nil && state.Rules.MaxTurns > 0 {
		if remTurns <= 45 {
			sc *= 1.40
		} else if remTurns <= 150 {
			sc *= 1.18
		}
	}

	crowdDiv := 1.0 + 0.35*float64(adjEmpty) + 0.15*float64(max(0, nearEmpty-adjEmpty))
	sc /= crowdDiv
	if isFFA && dHome > 3 {
		sc -= float64(dHome-3) * 3.5
	} else if !isFFA && dHome > 4 {
		sc -= float64(dHome-4) * 2.5
	}

	if sc <= 0 {
		return 0, false
	}
	return sc, true
}

func hasFreeAdjacentHarvestableField(
	state *arena.GameState,
	mem *mapMemory,
	pos arena.Coords,
	occupied map[arena.Coords]bool,
	distToDeposit map[arena.Coords]int,
	ownHives []arena.Coords,
	enemyBees []enemyBeeInfo,
	enemyHives []arena.Coords,
) bool {
	for _, n := range pos.Neighbours() {
		if occupied[n] {
			continue
		}
		if nh := state.Hexes[n]; nh != nil && nh.Terrain == arena.TerrainField && nh.Resources > 0 {
			depDist := lookupDist(distToDeposit, n)
			fieldTicks := fieldRemainingRegrowthTicks(state, 1, depDist)
			if canCompleteHarvestCycle(state, 1, depDist) &&
				harvestableAmount(state, mem, n, nh.Resources, depDist, fieldTicks, ownHives, enemyBees, enemyHives) > 0 {
				return true
			}
		}
	}
	return false
}

// pickInterceptGoal returns the best hex to target when intercepting a flower-carrying enemy:
// if enemy hives are known, target the walkable neighbor of enemyPos that cuts off its route
// toward the nearest enemy hive, breaking ties by lower enemy exposure, open occupancy, and
// shorter return home; otherwise target enemyPos directly.
func pickInterceptGoal(
	state *arena.GameState,
	enemyPos arena.Coords,
	enemyHives []arena.Coords,
	mem *mapMemory,
	staticBlocked map[arena.Coords]bool,
	distToDeposit map[arena.Coords]int,
	enemyBees []enemyBeeInfo,
) arena.Coords {
	if len(enemyHives) == 0 {
		return enemyPos
	}
	curDist := nearestDistance(enemyPos, enemyHives)
	bestDist := curDist
	bestExposure := infDist
	bestOccupied := true
	bestHome := infDist
	bestPos := enemyPos
	found := false
	for _, dir := range arena.AllDirections {
		n := enemyPos.Neighbour(dir)
		if !mem.isWalkable(n) || staticBlocked[n] {
			continue
		}
		d := nearestDistance(n, enemyHives)
		if d >= curDist {
			continue
		}
		exp := countOtherEmptyEnemiesNear(n, enemyPos, enemyBees, 1)
		occ := false
		if state != nil {
			if nh := state.Hexes[n]; nh != nil && nh.Entity != nil {
				occ = true
			}
		}
		home := lookupDist(distToDeposit, n)
		better := !found || d < bestDist
		if !better && d == bestDist {
			if exp != bestExposure {
				better = exp < bestExposure
			} else if occ != bestOccupied {
				better = !occ
			} else if home != bestHome {
				better = home < bestHome
			} else {
				better = compareCoords(n, bestPos) < 0
			}
		}
		if better {
			bestDist = d
			bestExposure = exp
			bestOccupied = occ
			bestHome = home
			bestPos = n
			found = true
		}
	}
	return bestPos
}

// classifyMoveUrgency assigns a round-by-round priority tier (0=uncontested, 1..3=urgent)
// so threatened escapes, enemy-carrier interceptions, and contested-hex races execute early.
func classifyMoveUrgency(
	mv plannedMove,
	isInterceptor bool,
	distToDeposit map[arena.Coords]int,
	enemyBees []enemyBeeInfo,
	state *arena.GameState,
	remTurns uint,
) int {
	// Highest move urgency: threatened carrying bee escaping an adjacent enemy OR
	// zero-slack final-turn carrier sprinting to bank before MaxTurns!
	if mv.bee.hasFlower {
		if hasAdjacentEnemyBee(mv.from, enemyBees) {
			return 3
		}
		if state != nil && state.Rules.MaxTurns > 0 && remTurns <= 25 {
			d := lookupDist(distToDeposit, mv.from)
			if d >= 1 && d < infDist && d+1 <= int(remTurns) && d+1 >= int(remTurns)-1 {
				return 3
			}
		}
	}
	// Contested race for a hex an enemy bee can step into this turn, or active carrier intercept.
	if isInterceptor || hasAdjacentEnemyBee(mv.to, enemyBees) {
		return 2
	}
	// Carrying bee near enemies or stepping into a deposit hex while opponents are visible.
	if mv.bee.hasFlower && (enemyBeeNear(mv.from, enemyBees, 2) || (len(enemyBees) > 0 && lookupDist(distToDeposit, mv.to) == 0)) {
		return 1
	}
	return 0
}

// pickSpawnedBeeMove selects a valid same-turn MOVE for a newly spawned bee at spawnPos
// (per GAME_SPEC.md, newly spawned bees are fresh entities not yet in `acted`).
// It strictly restricts destinations to walkable hexes that are both initially unoccupied
// and unreserved by any other move or spawn so it never over-commits into blocked hexes.
func pickSpawnedBeeMove(
	spawnPos arena.Coords,
	state *arena.GameState,
	mem *mapMemory,
	occupied map[arena.Coords]bool,
	reservedDest map[arena.Coords]bool,
	staticBlocked map[arena.Coords]bool,
	enemyWalls map[arena.Coords]bool,
	wallStepCost int,
	knownFields []arena.Coords,
	frontiers []arena.Coords,
	distToDeposit map[arena.Coords]int,
	targetDistFields map[arena.Coords]map[arena.Coords]int,
	ownHives []arena.Coords,
	enemyBees []enemyBeeInfo,
	enemyHives []arena.Coords,
	stationary map[arena.Coords]bool,
	stunChance float64,
	pol botPolicy,
) (arena.Direction, arena.Coords, bool) {
	// Quick check: at least one walkable, unoccupied, unreserved neighbor must exist.
	hasCandidate := false
	for _, dir := range arena.AllDirections {
		dest := spawnPos.Neighbour(dir)
		if nh := state.Hexes[dest]; nh != nil && nh.Terrain.IsWalkable() && !occupied[dest] && !reservedDest[dest] {
			hasCandidate = true
			break
		}
	}
	if !hasCandidate {
		return "", arena.Coords{}, false
	}

	spawnBFS := computeBFSWeighted(mem, spawnPos, staticBlocked, enemyWalls, wallStepCost)

	// Select the highest-value reachable goal (harvestable field, nearby carrying enemy,
	// unexplored frontier, or preserved field).
	var goal arena.Coords
	hasGoal := false
	bestGoalScore := -math.MaxFloat64

	for _, f := range knownFields {
		kh := mem.known[f]
		dBF := spawnBFS.distance(f)
		if dBF >= infDist {
			continue
		}
		dFH := lookupDist(distToDeposit, f)
		if !canCompleteHarvestCycle(state, dBF, dFH) {
			continue
		}
		fieldTicks := fieldRemainingRegrowthTicks(state, dBF, dFH)
		harv := harvestableAmount(state, mem, f, kh.resources, dFH, fieldTicks, ownHives, enemyBees, enemyHives)
		if harv == 0 {
			continue
		}
		sc := scoreFieldTarget(f, kh, int(harv), dBF, dFH, state, mem, ownHives, enemyBees, enemyHives, pol)
		if sc <= 0 && len(frontiers) > 0 {
			continue
		}
		if sc > bestGoalScore || (sc == bestGoalScore && hasGoal && compareCoords(f, goal) < 0) {
			bestGoalScore = sc
			goal = f
			hasGoal = true
		}
	}

	remTurns := remainingTurns(state)
	for _, eb := range enemyBees {
		if !eb.hasFlower || isAdjacentToCoords(eb.pos, enemyHives) {
			continue
		}
		ig := pickInterceptGoal(state, eb.pos, enemyHives, mem, staticBlocked, distToDeposit, enemyBees)
		dBI := spawnBFS.distance(ig)
		sc, ok := evalCarrierIntercept(
			state, spawnPos, eb.pos, eb.player, ig, dBI,
			distToDeposit, enemyBees, enemyHives, remTurns, stunChance, pol,
		)
		if ok && sc > bestGoalScore {
			bestGoalScore = sc
			goal = ig
			hasGoal = true
		}
	}

	if !hasGoal && len(frontiers) > 0 {
		bestDist := infDist
		for _, fr := range frontiers {
			if d := spawnBFS.distance(fr); d < bestDist {
				bestDist = d
				goal = fr
				hasGoal = true
			}
		}
	}

	if !hasGoal {
		bestDist := infDist
		for _, f := range knownFields {
			if d := spawnBFS.distance(f); d < bestDist {
				bestDist = d
				goal = f
				hasGoal = true
			}
		}
	}

	if hasGoal {
		if _, ok := targetDistFields[goal]; !ok {
			targetDistFields[goal] = distanceFieldWeighted(mem, []arena.Coords{goal}, staticBlocked, enemyWalls, wallStepCost)
		}
	}

	stayScore := evalBeePosition(
		spawnPos, false, goal, hasGoal,
		mem, state, distToDeposit, targetDistFields, enemyBees, stationary, stunChance, remTurns, pol,
	)
	bestScore := stayScore
	var bestDir arena.Direction
	var bestDest arena.Coords
	found := false

	for _, dir := range arena.AllDirections {
		dest := spawnPos.Neighbour(dir)
		nh := state.Hexes[dest]
		if nh == nil || !nh.Terrain.IsWalkable() || occupied[dest] || reservedDest[dest] {
			continue
		}
		sc := evalBeePosition(
			dest, false, goal, hasGoal,
			mem, state, distToDeposit, targetDistFields, enemyBees, stationary, stunChance, remTurns, pol,
		)
		// Avoid over-committing into a non-field hex an adjacent enemy could block this turn
		// unless it also sets up an immediate steal on a flower-carrying enemy.
		if hasAdjacentEnemyBee(dest, enemyBees) {
			destDepDist := lookupDist(distToDeposit, dest)
			destTicks := fieldRemainingRegrowthTicks(state, 1, destDepDist)
			isHarvestField := nh.Terrain == arena.TerrainField &&
				canCompleteHarvestCycle(state, 1, destDepDist) &&
				harvestableAmount(state, mem, dest, nh.Resources, destDepDist, destTicks, ownHives, enemyBees, enemyHives) > 0
			adjCarryingEnemy := false
			for _, eb := range enemyBees {
				if eb.hasFlower && dest.Distance(eb.pos) == 1 {
					adjCarryingEnemy = true
					break
				}
			}
			if !isHarvestField && !adjCarryingEnemy {
				sc -= 8.0
			}
		}
		if sc > bestScore+1e-6 {
			bestScore = sc
			bestDir = dir
			bestDest = dest
			found = true
		}
	}
	return bestDir, bestDest, found
}

// evalBeePosition computes a 2-ply lookahead score for a bee occupying pos at the end of this turn.
func evalBeePosition(
	pos arena.Coords,
	hasFlower bool,
	goal arena.Coords,
	hasGoal bool,
	mem *mapMemory,
	state *arena.GameState,
	distToDeposit map[arena.Coords]int,
	targetDistFields map[arena.Coords]map[arena.Coords]int,
	enemyBees []enemyBeeInfo,
	stationary map[arena.Coords]bool,
	stunChance float64,
	remTurns uint,
	pol botPolicy,
) float64 {
	score := 0.0

	if hasFlower {
		d := lookupDist(distToDeposit, pos)
		if d < infDist {
			score -= 20.0 * float64(d)
			// 2nd-ply bonus: standing adjacent to own hive guarantees immediate FORAGE deposit next turn.
			if d == 0 {
				score += 45.0
			}
		} else {
			score -= 1000.0
		}

		// 2nd-ply safety lookahead: scaled dynamically by online opponent threat (carrierSafetyMult)
		// and 2P endgame lead protection — while overriding detours on zero-slack final turns so
		// carried flowers NEVER go unbanked at T1000!
		safetyMult := pol.carrierSafetyMult
		if safetyMult <= 0 {
			safetyMult = 1.0
		}
		zeroSlackEndgame := state != nil && state.Rules.MaxTurns > 0 && remTurns <= 30 && d < infDist && d+1 >= int(remTurns)-1
		if pol.protectLead2P && !zeroSlackEndgame && (d+3 < int(remTurns) || remTurns > 30) {
			safetyMult *= 1.22
		}
		emptyAdjPenalty := 48.0 * stunChance * safetyMult
		if d == 0 {
			emptyAdjPenalty = 30.0 * stunChance * safetyMult
		}
		if zeroSlackEndgame {
			// A 50% steal risk on the direct deposit lane strictly beats a 100% unbanked loss at T1000!
			emptyAdjPenalty = 8.0 * stunChance
		}
		for _, eb := range enemyBees {
			ed := pos.Distance(eb.pos)
			if ed == 1 {
				if !eb.hasFlower {
					score -= emptyAdjPenalty
				} else {
					score -= 10.0 * stunChance
				}
			} else if ed == 2 && !eb.hasFlower && !zeroSlackEndgame {
				score -= 4.0 * stunChance * safetyMult
			}
		}
	} else {
		if hasGoal {
			if df, ok := targetDistFields[goal]; ok {
				d := lookupDist(df, pos)
				if d < infDist {
					score -= 20.0 * float64(d)
					// 2nd-ply bonus: arriving on a harvestable field allows immediate FORAGE next turn.
					if d == 0 {
						if kh, exists := mem.known[pos]; exists && kh.terrain == arena.TerrainField && kh.resources > 0 {
							score += 40.0
						} else {
							score += 10.0
						}
					}
				} else {
					score -= 1000.0
				}
			} else {
				score -= 20.0 * float64(pos.Distance(goal))
			}
		} else {
			// No assigned target: slight preference for hexes with walkable neighbors.
			score -= 10.0
		}

		// 2nd-ply tactical tie-breaker: positioning next to a flower-carrying enemy bee sets up
		// a steal, capped to a single target and restrained deep in enemy territory or near crowds.
		dHome := lookupDist(distToDeposit, pos)
		isFFA := state != nil && state.NumPlayers > 2
		if !isFFA || dHome <= 5 || remTurns <= 45 {
			bestStealSetup := 0.0
			for _, eb := range enemyBees {
				if !eb.hasFlower || pos.Distance(eb.pos) != 1 {
					continue
				}
				adjEmpty := countOtherEmptyEnemiesNear(pos, eb.pos, enemyBees, 1)
				if adjEmpty >= 2 {
					continue
				}
				bonus := 8.0 * stunChance
				if isFFA {
					bonus = 5.0 * stunChance
				}
				if isFFA && pol.dominantOpp >= 0 && eb.player == pol.dominantOpp {
					bonus *= 1.4
				}
				bonus /= (1.0 + 0.5*float64(adjEmpty))
				if bonus > bestStealSetup {
					bestStealSetup = bonus
				}
			}
			score += bestStealSetup
		}

		// Stun-avoidance & anti-cluster tie-breaker for empty bees: scaled by player-count profile
		// (stronger in 5P/6P crowded arenas & vs Stun-Aggro opponents to avoid multi-enemy stun-locks!).
		if !hasGoal || pos != goal {
			adjEmptyCnt := 0
			for _, eb := range enemyBees {
				if !eb.hasFlower && pos.Distance(eb.pos) == 1 {
					adjEmptyCnt++
				}
			}
			if adjEmptyCnt > 0 {
				perEnemy := 6.0
				if pol.intel.hasStunAggro {
					perEnemy = 7.8
				}
				score -= float64(adjEmptyCnt) * perEnemy * stunChance
				if adjEmptyCnt >= 2 && pol.enemyClusterPenalty > perEnemy {
					score -= float64(adjEmptyCnt-1) * (pol.enemyClusterPenalty - perEnemy) * stunChance
				}
			}
		}
	}

	// Mobility / anti-crowding tie-breaker: prefer hexes with open walkable neighbors and
	// avoid bunching next to stationary friendly units unless at our goal.
	openNeighbors := 0
	for _, n := range pos.Neighbours() {
		if nh := state.Hexes[n]; nh != nil && nh.Terrain.IsWalkable() {
			if nh.Entity == nil {
				openNeighbors++
			} else if stationary[n] {
				score -= 0.75
			}
		}
	}
	score += 0.35 * float64(openNeighbors)

	return score
}

// effectiveHarvesterWeight models mild diminishing returns per player once bee count grows
// past per-hive congestion capacity (scaling the knee with hive count so multi-hive empires
// scale smoothly up to 28-38 bees on rich regrowth maps).
func effectiveHarvesterWeight(bees float64, hives int) float64 {
	knee := float64(max(1, hives)) * 7.0
	if bees <= knee {
		return bees
	}
	return knee + (bees-knee)/(1.0+0.04*(bees-knee))
}

type mapSupplyEstimate struct {
	currentSupply     float64
	singlePlayerSup   float64
	baseSupply        float64
	avgCycle          float64
	activeFields      int
	aliveRegrowFields int
	safeRegrowFields  int
	survivalFactor    float64
	estOppBees        float64
	estDepletionTurns float64
}

func estimateMapSupply(
	state *arena.GameState,
	mem *mapMemory,
	curBees int,
	ownHives []arena.Coords,
	enemyHives []arena.Coords,
	knownFields []arena.Coords,
	frontiers []arena.Coords,
	distToDeposit map[arena.Coords]int,
	enemyBees []enemyBeeInfo,
	remTurns uint,
) mapSupplyEstimate {
	interval := float64(state.Rules.RegrowInterval)
	var (
		est              mapSupplyEstimate
		weightedCycleSum float64
		cycleWeightSum   float64
	)

	for _, f := range knownFields {
		kh := mem.known[f]
		if kh.resources == 0 {
			continue
		}
		d := lookupDist(distToDeposit, f)
		if d >= infDist || !canCompleteHarvestCycle(state, d, d) {
			continue
		}
		cycle := float64(2*d + 2)
		res := float64(kh.resources)
		est.activeFields++

		nearEnemy := mem.isNearEnemyActivity(f, kh.lastSeenTurn, state.Turn, state.Rules.RegrowInterval)
		freshness := 1.0
		if state.NumPlayers > 1 && state.Turn > kh.lastSeenTurn {
			staleInterval := interval
			if staleInterval <= 0 {
				staleInterval = 40.0
			}
			staleUnits := float64(state.Turn-kh.lastSeenTurn) / staleInterval
			if !kh.directlySeen && state.Turn <= 160 {
				// Seed/symmetry-reconstructed unvisited fields represent real unharvested supply
				// during early expansion (equivalent to frontier supply when exploring blind).
				freshness = 1.0 / (1.0 + 0.12*staleUnits)
			} else if nearEnemy {
				freshness = 1.0 / (1.0 + 1.0*staleUnits)
			} else {
				freshness = 1.0 / (1.0 + 0.4*staleUnits)
			}
		}
		effRes := res * freshness
		est.currentSupply += effRes
		weightedCycleSum += effRes * cycle
		cycleWeightSum += effRes

		fieldTicks := fieldRemainingRegrowthTicks(state, d, d)
		if state.NumPlayers <= 1 {
			est.singlePlayerSup += res
			if fieldTicks > 0 {
				est.singlePlayerSup += float64(fieldTicks)
				est.aliveRegrowFields++
			}
		} else if fieldTicks > 0 {
			est.aliveRegrowFields++
			isFresh := d == 0 ||
				(!kh.directlySeen && state.Turn <= 140) ||
				state.Turn <= kh.lastSeenTurn ||
				state.Rules.RegrowInterval == 0 ||
				(state.Turn-kh.lastSeenTurn) <= state.Rules.RegrowInterval
			if (!nearEnemy || d == 0) && isFresh {
				est.safeRegrowFields++
			}
		}
	}

	est.avgCycle = 8.0
	if cycleWeightSum > 0 {
		est.avgCycle = max(4.0, weightedCycleSum/cycleWeightSum)
	}

	if state.NumPlayers <= 1 {
		est.survivalFactor = 1.0
		est.baseSupply = est.currentSupply + float64(len(frontiers))*3.0
		est.estDepletionTurns = float64(remTurns)
		return est
	}

	// Empirically discount future regrowth whenever opponents are actively killing fields to 0.
	// In 2P zero-sum play, exclude enemy-side fields we intentionally denied ourselves; in 3P/4P+
	// FFA, measure whole-map field survival so we detect fast-depleting lobbies early and avoid
	// over-spending on extra bees/hives when opponents are draining the map in 450-650 turns.
	var aliveFields, deadFields int
	var survRatio float64
	if state.NumPlayers == 2 {
		aliveFields, deadFields, survRatio = mem.territoryFieldSurvivalStats(ownHives, enemyHives)
		est.survivalFactor = 1.0
		if deadFields >= max(5, (aliveFields+deadFields)/5) {
			if survRatio >= 0.55 {
				est.survivalFactor = survRatio * math.Sqrt(survRatio)
			} else {
				est.survivalFactor = survRatio * survRatio
			}
		} else if deadFields >= 4 {
			est.survivalFactor = 0.5 + 0.5*survRatio
		}
	} else {
		aliveFields, deadFields, survRatio = mem.fieldSurvivalStats()
		est.survivalFactor = 1.0
		if deadFields >= 3 || (state.NumPlayers >= 4 && deadFields >= 2) {
			if survRatio >= 0.65 {
				est.survivalFactor = survRatio * math.Sqrt(survRatio)
			} else {
				est.survivalFactor = survRatio * survRatio
			}
		}
	}

	numPlayers := float64(state.NumPlayers)
	opponents := float64(state.NumPlayers - 1)
	fieldsPerPlayer := float64(est.activeFields) / max(1.0, numPlayers)
	estFPPMap := mem.estimatedFieldsPerPlayer(state, est.activeFields, len(frontiers))
	leanFFA := isLeanFFALobby(state, mem, estFPPMap, est.survivalFactor, deadFields)
	frontierPerHex := 2.5 + 1.25*min(numPlayers, 6.0)
	frontierDecay := 1.0 / (1.0 + float64(state.Turn)/120.0)
	frontierCap := 65.0 * numPlayers
	frontierSupply := min(frontierCap, float64(len(frontiers))*frontierPerHex) * frontierDecay
	est.baseSupply = est.currentSupply + frontierSupply

	// Track realistic opponent macro scaling: smoothly ramp expected opponent bees on
	// regrowth-preserving multiplayer maps, while staying realistic in lean/scorched 3P+ FFA
	// lobbies (so we don't hallucinate a 20-bee enemy army against lean 5-9 bee opponents).
	// Keep !leanFFA estPerOpp keyed to observed fieldsPerPlayer so opponent army matches baseSupply!
	obsOpp := float64(max(len(enemyBees), mem.totalObservedEnemyBees()))
	estPerOpp := min(14.0, 3.0+float64(state.Turn)/15.0)
	if leanFFA {
		obsPerOpp := obsOpp / max(1.0, opponents)
		estPerOpp = min(9.5, max(obsPerOpp+1.5, 3.0+float64(state.Turn)/22.0))
	} else if state.NumPlayers == 3 && estFPPMap < 11.5 {
		estPerOpp = min(9.5, 3.0+float64(state.Turn)/18.0)
	} else if est.survivalFactor >= 0.65 && ((state.NumPlayers == 2 && fieldsPerPlayer >= 6.5) || fieldsPerPlayer >= 9.0) {
		richScale := min(1.0, max(0.5, (fieldsPerPlayer-5.0)/6.0))
		perOppBoost := 16.0
		if state.NumPlayers >= 4 {
			perOppBoost = 8.0
		}
		estPerOpp = min(14.0+perOppBoost*richScale, 3.0+float64(state.Turn)/10.0)
	}
	est.estOppBees = max(obsOpp, opponents*estPerOpp)

	totalBees := float64(curBees) + est.estOppBees
	grossDrainRate := totalBees * 0.72 / est.avgCycle
	regrowRate := 0.0
	if interval > 0 && est.aliveRegrowFields > 0 {
		contestedFields := max(0, est.aliveRegrowFields-est.safeRegrowFields)
		regrowRate = (float64(est.safeRegrowFields)*0.85 + float64(contestedFields)*0.55*est.survivalFactor) / interval
	}
	netDrainRate := max(0.15, grossDrainRate-regrowRate)
	depletion := est.baseSupply / netDrainRate

	// Alive fields preserved for regrowth sustain matches well beyond initial flower drain,
	// even after initial 8->1 flowers are harvested down to 1-flower seeds. On regrowth-preserving
	// multiplayer maps (high territory survivalFactor), alive seeds keep producing +1 every
	// RegrowInterval until MaxTurns; in scorched-earth lobbies, survivalFactor keeps the horizon lean.
	if interval > 0 && est.aliveRegrowFields >= 2*state.NumPlayers && est.survivalFactor >= 0.25 {
		richnessScale := min(1.0, max(0.35, fieldsPerPlayer/10.0))
		depletion += float64(est.aliveRegrowFields) * interval * (0.95 * richnessScale / numPlayers) * est.survivalFactor
		// After the initial wave (Turn >= 140), if empirical territory survival remains high
		// (>= 0.80) with a healthy seed bank, preserved seeds will sustain the match toward
		// MaxTurns rather than depleting early. Gating on Turn>=140 and high survival prevents
		// over-spawning against fast-depleting opponents (v1.0.3 / stinger).
		minAliveFields := 3 * state.NumPlayers
		minRegrowFPP := 5.0
		minSF := 0.55
		if state.NumPlayers >= 3 {
			minRegrowFPP = 6.5
			minSF = 0.65
		}
		if state.Turn >= 120 && est.survivalFactor >= minSF && est.aliveRegrowFields >= minAliveFields && fieldsPerPlayer >= minRegrowFPP {
			sustainedFrac := min(0.92, 0.55+0.42*est.survivalFactor)
			regrowSustained := float64(remTurns) * sustainedFrac * est.survivalFactor
			if regrowSustained > depletion {
				depletion = regrowSustained
			}
		}
	}
	est.estDepletionTurns = min(float64(remTurns), depletion)
	return est
}

func shouldSpawnBee(
	state *arena.GameState,
	mem *mapMemory,
	curBees int,
	ownHives []arena.Coords,
	enemyHives []arena.Coords,
	knownFields []arena.Coords,
	frontiers []arena.Coords,
	distToDeposit map[arena.Coords]int,
	enemyBees []enemyBeeInfo,
	availableFlowers uint,
	remTurns uint,
	pol botPolicy,
) bool {
	beeCost := state.Rules.BeeCost
	if beeCost == 0 || availableFlowers < beeCost || remTurns == 0 {
		return false
	}
	cost := float64(beeCost)
	interval := float64(state.Rules.RegrowInterval)
	ownHiveCount := max(1, len(ownHives))

	est := estimateMapSupply(state, mem, curBees, ownHives, enemyHives, knownFields, frontiers, distToDeposit, enemyBees, remTurns)

	// Hard endgame cutoff: a new bee must have enough remaining turns to repay BeeCost with profit.
	minPaybackTurns := est.avgCycle * float64(beeCost+2)
	if state.Rules.MaxTurns > 0 && float64(remTurns) < minPaybackTurns {
		return false
	}

	// Single-player: no opponents contest flowers, so only spawn when existing bees cannot
	// harvest the remaining supply (including sustainable regrowth) before MaxTurns and the
	// marginal extra flowers exceed BeeCost with a safety margin.
	if state.NumPlayers <= 1 {
		frontierSupply := float64(len(frontiers)) * 3.0
		estFuture := est.singlePlayerSup + frontierSupply
		maxBees1P := min(12, max(4, ownHiveCount*4+est.activeFields/2+2))
		if curBees >= maxBees1P {
			return false
		}
		tripsPerBee := float64(remTurns) / max(4.0, est.avgCycle)
		existingCapacity := float64(curBees) * tripsPerBee
		unmet := estFuture - existingCapacity
		if min(unmet, tripsPerBee) > cost+1.0 {
			return true
		}
		return len(frontiers) >= 4 && curBees < 5 && (est.currentSupply+frontierSupply) >= float64(curBees+2)*cost
	}

	// Multiplayer: flowers are a shared finite pool plus ongoing regrowth across alive fields.
	// Only spawn when marginal expected flowers gained before estimated map depletion
	// exceed BeeCost (with profit buffer).
	numPlayers := float64(state.NumPlayers)
	opponents := float64(state.NumPlayers - 1)

	if est.estDepletionTurns < est.avgCycle*float64(beeCost+1) {
		return false
	}

	// Credit sustainable regrowth occurring BEFORE estDepletionTurns across alive fields,
	// smoothly interpolated by fieldsPerPlayer and scaled by territory survivalFactor so
	// medium 26-38 field regrowth maps never freeze at 6-11 bees while scorched-earth lobbies
	// automatically stay lean.
	fieldsPerPlayer := float64(est.activeFields) / max(1.0, numPlayers)
	safePerPlayer := float64(est.safeRegrowFields) / max(1.0, numPlayers)
	realisticRegrowth := 0.0
	if interval > 0 && est.aliveRegrowFields > 0 {
		horizonTicks := est.estDepletionTurns / interval
		contestedFields := max(0, est.aliveRegrowFields-est.safeRegrowFields)
		if (state.NumPlayers == 2 && est.survivalFactor >= 0.45) || (est.survivalFactor >= 0.65 && fieldsPerPlayer >= 6.0) && est.aliveRegrowFields >= 3*state.NumPlayers {
			richFrac := min(1.0, max(0.0, (fieldsPerPlayer-4.0)/6.0))
			safeMult := 0.68 + 0.22*richFrac
			if state.NumPlayers >= 4 && state.Turn >= 140 && est.survivalFactor >= 0.75 {
				safeMult = 0.75 + 0.15*richFrac
			}
			safeTicks := min(22.0, safeMult*horizonTicks)
			contestedTicks := min(16.0, (0.45+0.20*richFrac)*horizonTicks)
			realisticRegrowth = (float64(est.safeRegrowFields)*safeTicks + float64(contestedFields)*contestedTicks) * est.survivalFactor
		} else if fieldsPerPlayer >= 8.0 || safePerPlayer >= 4.0 {
			safeRegrow := float64(est.safeRegrowFields) * min(10.0, 0.60*horizonTicks)
			contestedRegrow := float64(contestedFields) * min(4.0, 0.25*horizonTicks)
			realisticRegrowth = (safeRegrow + contestedRegrow) * est.survivalFactor
		} else {
			realisticRegrowth = float64(est.safeRegrowFields) * min(3.0, 0.45*horizonTicks) * est.survivalFactor
		}
	}

	// Strict low-remaining-flower cutoff once the map is mostly explored and genuinely depleted
	// (crediting sustainable regrowth only when empirical field survival is high and per-player
	// field density can actually sustain extra harvesters).
	regrowthBuffer := 0.0
	if (state.NumPlayers == 2 && est.survivalFactor >= 0.45) || (est.survivalFactor >= 0.65 && fieldsPerPlayer >= 6.0) {
		regrowthBuffer = realisticRegrowth * 0.55
	}
	if len(frontiers) < 6 && (est.currentSupply+regrowthBuffer) < cost*float64(state.NumPlayers+2) {
		return false
	}

	totalSupply := est.baseSupply + realisticRegrowth

	// Dynamic bee cap scaled smoothly with hive infrastructure, hive-adjacent field slots,
	// per-player field richness, observed regrowth survival, and remaining supply.
	ownHiveAdjAlive := 0
	seenAdj := make(map[arena.Coords]bool, ownHiveCount*6)
	for _, hv := range ownHives {
		for _, n := range hv.Neighbours() {
			if seenAdj[n] {
				continue
			}
			if kh, ok := mem.known[n]; ok && kh.terrain == arena.TerrainField && kh.resources > 0 {
				seenAdj[n] = true
				ownHiveAdjAlive++
			}
		}
	}

	_, deadFieldsAll, _ := mem.fieldSurvivalStats()
	estFPPDensity := mem.estimatedFieldsPerPlayer(state, est.activeFields, len(frontiers))
	estFPP := max(
		fieldsPerPlayer+float64(min(10, len(frontiers)/(state.NumPlayers+1))),
		estFPPDensity,
	)
	leanFFA := isLeanFFALobby(state, mem, estFPPDensity, est.survivalFactor, deadFieldsAll)

	hiveCap := ownHiveCount*8 + 4
	if ownHiveCount <= 1 {
		if estFPPDensity >= 7.0 || len(frontiers) >= 10 {
			hiveCap = 13
		} else {
			hiveCap = 9
		}
	} else if estFPPDensity >= 5.0 && est.survivalFactor >= 0.48 {
		richFrac := min(1.0, max(0.0, (estFPPDensity-4.0)/5.0))
		perHive := 7.0 + 3.5*richFrac*est.survivalFactor
		hiveCap = max(ownHiveAdjAlive*2+6, int(float64(ownHiveCount)*perHive)+4)
	}
	highSurvival4P := state.NumPlayers >= 4 && state.Turn >= 120 && est.survivalFactor >= 0.72 &&
		estFPPDensity >= 6.0 && ownHiveCount >= 2 && !leanFFA
	var fieldCap int
	if pol.is2P && est.survivalFactor >= 0.48 {
		// In 2P regrowth ranching, support enough bees to lock all own hive harvesters,
		// bodyguard ring, enemy blockers, and competitive mobile map control.
		fieldCap = max(ownHiveAdjAlive+12, int(estFPP*1.90*(0.65+0.35*est.survivalFactor))+6)
	} else if leanFFA {
		// Lean/scorched 3P+ FFA lobby: keep army disciplined so we convert superior foraging into
		// 1st-place finishes instead of overspending 50+ flowers on idle surplus bees.
		fieldCap = max(ownHiveAdjAlive+3, int(estFPPDensity*0.90*(0.60+0.40*est.survivalFactor))+1)
	} else if state.NumPlayers == 3 && estFPPDensity < 11.5 {
		// Sparse 3P map (< ~35 fields total): stay disciplined so we don't overspend 50+ flowers
		// on bees that cannot pay back their 6-flower cost on tight 3-player resource budgets.
		fieldCap = max(ownHiveAdjAlive+4, int(estFPPDensity*1.05*(0.55+0.45*est.survivalFactor))+2)
	} else if highSurvival4P {
		fieldCap = max(ownHiveAdjAlive+6, int(estFPP*1.90*(0.55+0.45*est.survivalFactor))+4)
	} else if pol.isFFA && est.survivalFactor >= 0.68 && estFPPDensity >= 7.5 && ownHiveCount >= 2 {
		fieldCap = max(ownHiveAdjAlive+7, int(estFPP*1.50*(0.55+0.45*est.survivalFactor))+4)
	} else if estFPPDensity >= 8.0 {
		fieldCap = max(6, int(estFPP*1.05*(0.55+0.45*est.survivalFactor))+3)
	} else {
		fieldCap = max(6, int(fieldsPerPlayer*1.15*(0.55+0.45*est.survivalFactor))+min(6, len(frontiers)/(state.NumPlayers+1))+1)
	}
	supplyDivisor := max(2.0, numPlayers*0.80+0.9)
	if pol.is2P && est.survivalFactor >= 0.48 && est.aliveRegrowFields >= 10 {
		supplyDivisor = 1.80
		if pol.intel.hasSwarmBoomer {
			supplyDivisor = 1.62
		}
	} else if highSurvival4P {
		if pol.isCrowded5P6P {
			supplyDivisor = max(2.0, numPlayers*0.56+0.80)
		} else {
			supplyDivisor = max(2.0, numPlayers*0.52+0.75)
		}
	} else if state.NumPlayers >= 4 && est.survivalFactor >= 0.68 && !leanFFA {
		supplyDivisor = max(2.0, numPlayers*0.68+0.9)
	} else if state.NumPlayers == 3 && est.survivalFactor >= 0.68 && estFPPDensity >= 11.5 && !leanFFA {
		supplyDivisor = 2.60
	}
	supplyScaledCap := int(totalSupply/(cost*supplyDivisor)) + 3
	maxBees := min(pol.hardBeeCap, min(hiveCap, min(fieldCap, supplyScaledCap)))
	if curBees >= maxBees {
		return false
	}

	// Fast-track spawning to staff open zero-travel Hive Harvester slots PLUS a healthy mobile
	// expansion/control squad, adapted dynamically by player count and live opponent growth rate!
	if (ownHiveAdjAlive > 0 || (pol.is2P && est.aliveRegrowFields >= 12)) && est.survivalFactor >= 0.45 && remTurns >= 220 {
		desiredFloor := ownHiveAdjAlive + 7
		maxOppBees := max(mem.maxObservedEnemyBees(), pol.intel.maxOppBees)
		switch {
		case pol.is2P:
			if estFPPDensity >= 8.0 {
				desiredFloor = ownHiveAdjAlive + 14
			} else {
				desiredFloor = ownHiveAdjAlive + 10
			}
			// Match booming opponents on healthy 2P regrowth maps so we never get overrun 20 vs 40!
			if est.survivalFactor >= 0.50 && remTurns >= 280 && maxOppBees > desiredFloor {
				desiredFloor = min(ownHiveAdjAlive+20, maxOppBees+3)
			}
		case leanFFA:
			desiredFloor = ownHiveAdjAlive + 2
		case pol.isCrowded5P6P:
			// In 5P/6P crowded FFA, scale smoothly with map richness: lean on tight maps so flowers
			// fund Hive #2/#3/#4 ranches and 1st-place finishes, expanding cleanly on 100+ field maps.
			if estFPPDensity >= 10.0 {
				desiredFloor = ownHiveAdjAlive + 5
			} else if estFPPDensity >= 8.0 {
				desiredFloor = ownHiveAdjAlive + 4
			} else {
				desiredFloor = ownHiveAdjAlive + 3
			}
		case state.NumPlayers == 3 && estFPPDensity < 11.0:
			desiredFloor = ownHiveAdjAlive + 3
		case state.NumPlayers == 3 && estFPPDensity < 14.0:
			desiredFloor = ownHiveAdjAlive + 5
		case estFPPDensity >= 8.0:
			desiredFloor = ownHiveAdjAlive + 9
			if est.survivalFactor >= 0.65 && remTurns >= 300 && maxOppBees > desiredFloor {
				desiredFloor = min(ownHiveAdjAlive+14, maxOppBees+1)
			}
		default:
			desiredFloor = ownHiveAdjAlive + 6
		}
		desiredFloor = max(ownHiveAdjAlive+2, desiredFloor+pol.beeFloorBonus)
		if curBees < min(maxBees, desiredFloor) {
			return true
		}
	}

	// Stationary Hive Harvesters are parked on 0-travel adjacent fields, so compute mobile
	// marginal share discounting stationary hive-adjacent coverage from congested mobile competition.
	effectiveCurBees := float64(max(1, curBees-min((curBees*2)/3, (ownHiveAdjAlive*3)/4)))
	wBefore := effectiveHarvesterWeight(effectiveCurBees, ownHiveCount)
	wAfter := effectiveHarvesterWeight(effectiveCurBees+1.0, ownHiveCount)
	estOppHives := max(1, int(math.Round(est.estOppBees/(opponents*6.0))))
	wOpp := opponents * effectiveHarvesterWeight(est.estOppBees/opponents, estOppHives)

	shareBefore := wBefore / (wBefore + wOpp)
	shareAfter := wAfter / (wAfter + wOpp)
	marginalShareGain := totalSupply * (shareAfter - shareBefore)

	// Physical upper bound: flowers the new bee itself can haul before estimated depletion.
	marginalEff := wAfter - wBefore
	maxPhysicalGain := (est.estDepletionTurns / est.avgCycle) * marginalEff * 0.85

	expectedMarginalReturn := min(marginalShareGain, maxPhysicalGain)
	margin := pol.spawnMargin
	if margin <= 0 {
		margin = 1.08
	}
	return expectedMarginalReturn > cost*margin
}

// isLeanFFALobby detects 3P+ FFA lobbies where opponents are either draining/killing fields
// (scorched-earth) or operating lean low-bee economies (e.g., 4-9 bees/player with field
// attrition), so our bot stays economically disciplined instead of overspending 50+ flowers
// on excess bees and hives. Never triggers on 100%-regrowth booming 4P/6P lobbies.
func isLeanFFALobby(
	state *arena.GameState,
	mem *mapMemory,
	estFPP float64,
	survFactor float64,
	deadFields int,
) bool {
	if state == nil || state.NumPlayers < 3 {
		return false
	}
	if deadFields >= 3 && survFactor < 0.72 {
		return true
	}
	if state.Turn >= 110 && mem != nil && deadFields >= 2 {
		maxObs := mem.maxObservedEnemyBees()
		if maxObs >= 4 && maxObs <= 9 && (survFactor < 0.85 || estFPP < 12.5) {
			return true
		}
	}
	return false
}

// scoreForwardHiveSite evaluates the net strategic & economic value of placing a forward hive
// at pos (either TerrainEmpty OR directly on top of a TerrainField if doing so maximizes
// adjacent harvestable flowers, plus verified safe 1-tile choke blocking).
func scoreForwardHiveSite(
	pos arena.Coords,
	state *arena.GameState,
	ownBees []beeInfo,
	ownHives []arena.Coords,
	targetHives int,
	mem *mapMemory,
	topo *mapTopology,
	knownFields []arena.Coords,
	frontiers []arena.Coords,
	distToDeposit map[arena.Coords]int,
	staticBlocked map[arena.Coords]bool,
	enemyWalls map[arena.Coords]bool,
	est mapSupplyEstimate,
	enemyBees []enemyBeeInfo,
	enemyHives []arena.Coords,
	rules arena.Rules,
	pol botPolicy,
) (float64, bool) {
	ownBeeCount := len(ownBees)
	ownHiveCount := len(ownHives)

	var posTerrain arena.Terrain
	if h := state.Hexes[pos]; h != nil {
		posTerrain = h.Terrain
	} else if kh, ok := mem.known[pos]; ok {
		posTerrain = kh.terrain
	} else {
		return 0, false
	}
	if !posTerrain.IsWalkable() || staticBlocked[pos] || enemyWalls[pos] {
		return 0, false
	}
	onField := posTerrain == arena.TerrainField

	// Analyze newly gained adjacent alive FIELD hexes, explicitly distinguishing usable
	// open slots from fields already occupied by enemy bees or controlled by an enemy hive!
	adjStats := analyzeHiveAdjacentFields(pos, state, mem, ownHives, enemyHives, ownBees, enemyBees)
	newAdjFields := adjStats.newAdjAlive
	usableNewAdj := adjStats.usableNewAdj
	totalAdjFields := adjStats.totalAdjAlive
	// Fast Hive #2 rush at 4 bees ONLY qualifies in crowded 5P/6P for genuinely prime 3+ usable-adj clusters
	// so 2P-4P always spawn Bee #5 first (preserving post-build income tempo!).
	if ownHiveCount == 1 && !pol.isSolo && ownBeeCount < pol.minBeesSecondHive {
		if !pol.isCrowded5P6P || usableNewAdj < 3 {
			return 0, false
		}
	}
	if onField {
		// Never sacrifice a FIELD hex unless building on top of it unlocks at least 3 USABLE
		// (unoccupied, non-enemy-hive-dominated) new adjacent harvestable flower patches!
		if state.NumPlayers <= 1 || usableNewAdj < 3 {
			return 0, false
		}
	}

	// Disqualify pointless forward hives next to enemy-occupied hives whose surrounding flowers
	// are already occupied or heavily contested by enemy bees (eliminating the 31% wasted hives
	// observed in live v2.0.1 ladder replays!).
	dEnHive := infDist
	if state.NumPlayers > 1 && len(enemyHives) > 0 {
		dEnHive = nearestDistance(pos, enemyHives)
	}
	if state.NumPlayers > 1 {
		crowdedFFA := state.NumPlayers >= 5
		// Hard reject directly touching an enemy hive when enemies occupy/contest it or share its flowers
		// (except a rare crowded-6P 4+ completely open usable-field central mega-blob with <=1 enemy on adj).
		if dEnHive <= 1 {
			megaOpen6P := crowdedFFA && usableNewAdj >= 4 && adjStats.enemyOccAdj <= 1
			if !megaOpen6P && (adjStats.enemyBeesD2 > 0 || adjStats.enemyOccAdj > 0 || adjStats.enemyHiveAdj > 0 || usableNewAdj < 3) {
				return 0, false
			}
		}
		// Hard reject dist 2 from an enemy hive when enemy bees already occupy/contest its flowers.
		// In crowded 5P/6P maps, still permit claiming a central mega-blob with >= 3 completely open usable fields!
		if dEnHive == 2 {
			if crowdedFFA && usableNewAdj >= 3 && adjStats.enemyOccAdj <= 1 {
				// Allow contesting an open 3+ usable-field central blob in crowded 6P (still penalized below).
			} else if adjStats.enemyOccAdj >= 1 || adjStats.enemyBeesD2 >= 2 || (adjStats.enemyHiveAdj >= 1 && adjStats.enemyBeesD2 >= 1) || usableNewAdj < 2 {
				return 0, false
			}
		}
		// Hard reject dist 3 from an enemy hive when surrounding flowers are already enemy-occupied/contested.
		if dEnHive == 3 {
			if adjStats.enemyOccAdj >= 2 || (adjStats.enemyOccAdj >= 1 && usableNewAdj < 2) || (!crowdedFFA && adjStats.enemyOccAdj >= 1 && adjStats.enemyBeesD2 >= 2) || (adjStats.enemyHiveAdj >= 2 && adjStats.enemyBeesD2 >= 1 && usableNewAdj < 3) {
				return 0, false
			}
		}
		// Regardless of enemy hive distance, reject sites whose adjacent fields are already controlled by enemies.
		if newAdjFields > 0 && usableNewAdj == 0 {
			return 0, false
		}
		if newAdjFields > 0 && adjStats.enemyOccAdj*2 >= newAdjFields && (adjStats.enemyBeesD2 >= 2 || dEnHive <= 4) {
			return 0, false
		}
		if adjStats.enemyBeesD1 >= 3 && adjStats.enemyBeesD1 > adjStats.ownBeesD2+1 {
			return 0, false
		}
	}

	// Count open walkable neighbors and evaluate 1-tile choke safety & advantage.
	walkableNeighbors := 0
	for _, n := range pos.Neighbours() {
		if nh := state.Hexes[n]; nh != nil {
			if nh.Terrain.IsWalkable() && !staticBlocked[n] && !enemyWalls[n] {
				walkableNeighbors++
			}
		} else if mem.isWalkable(n) && !staticBlocked[n] && !enemyWalls[n] {
			walkableNeighbors++
		}
	}
	chokeBonus := 0.0
	if walkableNeighbors < 2 {
		return 0, false
	}
	if walkableNeighbors <= 4 && state.NumPlayers > 1 {
		if topo != nil && topo.chokeAdvantage[pos] > 0 {
			// Re-verify safety dynamically with current bee positions so we never trap a bee!
			adv, safe := evaluateChokeBlock(pos, mem, ownHives, ownBees, enemyHives, staticBlocked)
			if !safe {
				return 0, false
			}
			chokeBonus = adv
		} else if walkableNeighbors == 2 || (topo != nil && topo.articulation[pos]) {
			adv, safe := evaluateChokeBlock(pos, mem, ownHives, ownBees, enemyHives, staticBlocked)
			if !safe {
				return 0, false
			}
			chokeBonus = adv
		}
	}
	// Require >= 3 walkable neighbors unless this is a verified winning 1-tile choke hive!
	if walkableNeighbors < 3 && !(chokeBonus >= 12.0 && usableNewAdj >= 2) {
		return 0, false
	}
	// Never spend 16+6 flowers on low-ROI Hive #5+ with < 2 usable new adjacent fields
	// (or Hive #6+ with < 3 usable new adjacent fields) unless it seals a winning 1-tile choke!
	if state.NumPlayers > 1 && chokeBonus < 15.0 {
		if ownHiveCount >= 5 && usableNewAdj < 3 {
			return 0, false
		}
		if ownHiveCount >= 4 && usableNewAdj < 2 {
			return 0, false
		}
	}

	fieldsPerPlayer := float64(est.activeFields) / float64(max(1, state.NumPlayers))
	frontiersPerPlayer := float64(len(frontiers)) / float64(max(1, state.NumPlayers))
	minDepDist := 4
	if state.NumPlayers > 1 && ownHiveCount < targetHives && ((state.NumPlayers == 2 && (fieldsPerPlayer >= 6.0 || est.activeFields >= 12)) || fieldsPerPlayer >= 8.0 || (state.NumPlayers >= 3 && est.survivalFactor >= 0.72 && fieldsPerPlayer >= 6.0)) {
		minDepDist = 3
	}
	// If pos touches >= 4 USABLE new adjacent fields (massive flower blob!), allow building even at dist >= 2!
	if state.NumPlayers > 1 && usableNewAdj >= 4 && minDepDist > 2 {
		minDepDist = 2
	}
	depDist := lookupDist(distToDeposit, pos)
	if depDist < minDepDist || depDist >= infDist {
		return 0, false
	}

	// Guard against blind suicide anchors deep inside unseen enemy territory (when verified-seed
	// or symmetry projection exposes symmetric enemy-home clusters at Turn 0 with huge oldDist):
	// never march blindly onto an UNSEEN (!directlySeen) hex strictly closer to an enemy hive
	// than to our own hives for Hive #2, and penalize blind unseen enemy-half anchors thereafter.
	// Directly observed mid-map clusters stay fully contestable!
	enemyTerrPenalty := 0.0
	if mem.seedVerified && state.NumPlayers > 1 && len(enemyHives) > 0 && len(ownHives) > 0 {
		posKH, hasPosKH := mem.known[pos]
		if !hasPosKH || !posKH.directlySeen {
			dOwnHive := nearestDistance(pos, ownHives)
			dEnemyHive := nearestDistance(pos, enemyHives)
			if ownHiveCount == 1 && dEnemyHive < dOwnHive {
				return 0, false
			}
			if dEnemyHive < dOwnHive {
				enemyTerrPenalty = float64(dOwnHive-dEnemyHive) * 16.0
			}
		}
	}

	horizon := est.estDepletionTurns
	setupTurns := min(6.0, float64(depDist)*0.5)
	effectiveHorizon := horizon - setupTurns
	if effectiveHorizon < 60.0 {
		return 0, false
	}

	interval := float64(rules.RegrowInterval)
	hiveCost := float64(rules.HiveCost)
	totalCost := float64(rules.HiveCost + rules.BeeCost)
	requiredSavings := max(hiveCost*1.35, totalCost)
	_, deadFieldsHive, _ := mem.fieldSurvivalStats()
	estFPPHive := mem.estimatedFieldsPerPlayer(state, est.activeFields, len(frontiers))
	if isLeanFFALobby(state, mem, estFPPHive, est.survivalFactor, deadFieldsHive) && newAdjFields < 3 {
		requiredSavings = max(hiveCost*1.55, totalCost+3.0)
	} else if state.NumPlayers > 1 && (estFPPHive >= 6.5 || frontiersPerPlayer >= 5.0 || newAdjFields >= 3) {
		requiredSavings = max(hiveCost*1.10, totalCost)
	}

	captureEff := 0.80
	if state.NumPlayers > 1 {
		opponents := float64(state.NumPlayers - 1)
		wOwn := effectiveHarvesterWeight(float64(ownBeeCount), ownHiveCount)
		estOppHives := max(1, int(math.Round(est.estOppBees/(opponents*6.0))))
		wOpp := opponents * effectiveHarvesterWeight(est.estOppBees/opponents, estOppHives)
		oppShare := wOpp / max(1.0, wOwn+wOpp)
		captureEff = min(0.88, 0.25+0.95*oppShare)
	}

	// Estimate realistic pre-depletion cluster supply/regrowth and net distance savings.
	clusterSupply := 0.0
	clusterRawFlowers := 0.0
	clusterFields := 0
	weightedOldCycle := 0.0
	weightedNewCycle := 0.0
	for _, fpos := range knownFields {
		if fpos == pos {
			continue // Hive placed on pos replaces that field tile.
		}
		kh := mem.known[fpos]
		if kh.terrain != arena.TerrainField || kh.resources == 0 {
			continue
		}
		dToCand := pos.Distance(fpos)
		if dToCand > 3 {
			continue
		}
		newDist := max(0, dToCand-1)
		if !canCompleteHarvestCycle(state, newDist, newDist) {
			continue
		}
		if float64(2*newDist+2) > effectiveHorizon {
			continue
		}
		oldDist := lookupDist(distToDeposit, fpos)
		if oldDist >= infDist {
			oldDist = depDist + dToCand
		}
		if newDist >= oldDist {
			continue
		}

		nearEnemy := enemyBeeNear(fpos, enemyBees, 2) || mem.isNearEnemyActivity(fpos, kh.lastSeenTurn, state.Turn, rules.RegrowInterval)
		freshness := 1.0
		if state.NumPlayers > 1 && state.Turn > kh.lastSeenTurn {
			staleInterval := interval
			if staleInterval <= 0 {
				staleInterval = 40.0
			}
			staleUnits := float64(state.Turn-kh.lastSeenTurn) / staleInterval
			if !kh.directlySeen && state.Turn <= 160 {
				// Seed/symmetry-reconstructed cluster during early expansion retains strong confidence.
				freshness = 1.0 / (1.0 + 0.15*staleUnits)
			} else if nearEnemy {
				freshness = 1.0 / (1.0 + 1.0*staleUnits)
			} else {
				freshness = 1.0 / (1.0 + 0.4*staleUnits)
			}
		}
		effRes := float64(kh.resources) * freshness
		enemyOnField := enemyBeeNear(fpos, enemyBees, 0)
		adjEnemyHiveField := len(enemyHives) > 0 && isAdjacentToCoords(fpos, enemyHives)
		if state.NumPlayers > 1 {
			if enemyOnField {
				effRes *= 0.15
			} else if adjEnemyHiveField {
				effRes *= 0.25
			} else if nearEnemy {
				if state.NumPlayers > 2 {
					effRes *= 0.60
				} else {
					effRes *= 0.72
				}
			}
		}
		clusterRawFlowers += effRes

		// Credit realistic regrowth occurring before the estimated map depletion horizon.
		regrow := 0.0
		fieldTicks := fieldRemainingRegrowthTicks(state, newDist, newDist)
		isStale := kh.directlySeen && state.Turn > kh.lastSeenTurn && (rules.RegrowInterval == 0 || state.Turn-kh.lastSeenTurn > rules.RegrowInterval)
		if !kh.directlySeen && state.Turn > 180 {
			isStale = true
		}
		if fieldTicks > 0 && !isStale {
			if state.NumPlayers <= 1 && !nearEnemy {
				regrow = float64(fieldTicks)
			} else if rules.RegrowInterval > 0 {
				horizonEnd := state.Turn + uint(horizon)
				if rules.MaxTurns > 0 && horizonEnd > rules.MaxTurns {
					horizonEnd = rules.MaxTurns
				}
				var preDepletionTicks uint
				if horizonEnd > state.Turn {
					preDepletionTicks = min(fieldTicks, horizonEnd/rules.RegrowInterval-state.Turn/rules.RegrowInterval)
				}
				if preDepletionTicks > 0 {
					if dToCand == 1 {
						// Zero-travel adjacent fields staffed by stationary Hive Harvesters yield ~90% of all future regrowth!
						regrow = min(16.0, 0.85*float64(preDepletionTicks)) * est.survivalFactor
					} else if !nearEnemy {
						regrow = min(12.0, 0.70*float64(preDepletionTicks)) * est.survivalFactor
					} else if fieldsPerPlayer >= 6.5 {
						regrow = min(8.0, 0.45*float64(preDepletionTicks)) * est.survivalFactor
					}
					if enemyOnField {
						regrow *= 0.10
					} else if adjEnemyHiveField {
						regrow *= 0.20
					}
				}
			}
		}

		supply := effRes + regrow
		if supply <= 0 {
			continue
		}
		clusterSupply += supply
		clusterFields++
		weightedOldCycle += supply * float64(2*oldDist+2)
		weightedNewCycle += supply * float64(2*newDist+2)
	}

	if clusterSupply <= 0 || clusterFields == 0 {
		return 0, false
	}
	// Require a genuine multi-field cluster (at least 3 fields, or 2 rich fields far from home).
	if clusterFields < 2 || (clusterFields == 2 && (depDist < 5 || clusterRawFlowers < 12.0)) {
		return 0, false
	}
	// Reject genuinely depleted late-game clusters.
	if state.NumPlayers > 1 && len(frontiers) == 0 && clusterRawFlowers < 10.0 {
		if state.Turn >= 220 || (newAdjFields < 3 && (clusterFields < 3 || clusterRawFlowers < 6.0)) {
			return 0, false
		}
	}

	oldAvgCycle := weightedOldCycle / clusterSupply
	newAvgCycle := weightedNewCycle / clusterSupply
	if oldAvgCycle <= newAvgCycle {
		return 0, false
	}

	harvesters := min(max(1, ownBeeCount-1), max(1, clusterFields))
	reachableNew := min(clusterSupply, float64(harvesters)*effectiveHorizon/newAvgCycle)
	if reachableNew <= 0 {
		return 0, false
	}

	savedFraction := (oldAvgCycle - newAvgCycle) / oldAvgCycle
	distanceSavingsValue := reachableNew * savedFraction * captureEff

	// Major strategic bonus: USABLE directly adjacent fields (zero-travel stationary Hive Harvesters!)
	// minus sacrifice penalty when building directly on top of a TerrainField.
	adjFieldValue := 0.0
	if state.NumPlayers > 1 && effectiveHorizon >= 140.0 {
		adjFieldValue = float64(usableNewAdj) * 14.0
		if onField {
			// Sacrificing 1 field tile costs ~1.35 fields of score, so a FIELD with 4, 5, or 6
			// usable adjacent fields decisively beats edge EMPTY tiles with 2-3 adjacent fields, while
			// an EMPTY tile with 3 usable adjacent fields still beats sacrificing a FIELD for 3!
			adjFieldValue -= 19.0
		}
		// Extra bonus for seizing a massive 4-6 usable adjacent-field central ranch early!
		if usableNewAdj >= 4 && est.survivalFactor >= 0.55 {
			adjFieldValue += float64(usableNewAdj-3) * 8.0
		}
		// Reject low-value non-adjacent hives in multiplayer once we already have 2 hives.
		if ownHiveCount >= 2 && usableNewAdj == 0 && chokeBonus < 15.0 {
			adjFieldValue -= 12.0
		}
	}

	// Explicit penalty for visible enemy hive proximity, enemy-occupied surrounding patches,
	// AND 3P-6P multi-opponent crossfire (expanding safely away from 2+ enemy hives' crossfire!).
	enemyContestPenalty := 0.0
	if state.NumPlayers > 1 {
		crowdedOpenMega := pol.isCrowded5P6P && usableNewAdj >= 3 && adjStats.enemyOccAdj <= 1
		if crowdedOpenMega {
			enemyContestPenalty += float64(adjStats.enemyOccAdj) * 8.0
			enemyContestPenalty += float64(adjStats.enemyHiveAdj) * 4.0
			if excessEnemies := adjStats.enemyBeesD2 - adjStats.ownBeesD2; excessEnemies > 0 {
				enemyContestPenalty += min(12.0, float64(excessEnemies)*3.0)
			}
			if dEnHive <= 2 {
				enemyContestPenalty += 8.0
			}
		} else {
			enemyContestPenalty += float64(adjStats.enemyOccAdj) * 18.0
			enemyContestPenalty += float64(adjStats.enemyHiveAdj) * 10.0
			if excessEnemies := adjStats.enemyBeesD2 - adjStats.ownBeesD2; excessEnemies > 0 {
				enemyContestPenalty += float64(excessEnemies) * 8.0
			}
			switch {
			case dEnHive <= 2:
				enemyContestPenalty += 24.0
			case dEnHive == 3:
				enemyContestPenalty += 14.0
			case dEnHive == 4 && (adjStats.enemyBeesD2 >= 2 || adjStats.enemyOccAdj > 0):
				enemyContestPenalty += 10.0
			}
		}
		// Multi-front crossfire tie-breaker in 3P-6P: softly prefer clean wings over sites
		// sandwiched within dist <= 4 of 2+ DISTINCT enemy players' hives (never blocking prime 3+ adjF ranches!).
		if pol.crossfireHivePenalty > 0 && len(enemyHives) >= 2 && usableNewAdj < 3 {
			distinctOwners := make(map[int]bool, 4)
			for _, eh := range enemyHives {
				if pos.Distance(eh) <= 4 {
					if owner, ok := mem.enemyHiveOwner[eh]; ok && owner >= 0 {
						distinctOwners[owner] = true
					}
				}
			}
			if len(distinctOwners) >= 2 {
				enemyContestPenalty += pol.crossfireHivePenalty
			}
		}
		if pol.isCrowded5P6P && dEnHive >= 5 && adjStats.enemyBeesD2 == 0 && usableNewAdj >= 2 {
			// Safe edge/backline ranch bonus in crowded 5P/6P arenas!
			enemyContestPenalty -= 6.0
		}
	}

	infraBonus := 0.0
	qualifiesInfra := (state.NumPlayers == 2 && (fieldsPerPlayer >= 6.0 || frontiersPerPlayer >= 5.0 || usableNewAdj >= 3)) ||
		(state.NumPlayers >= 3 && est.survivalFactor >= 0.68 && (fieldsPerPlayer >= 7.0 || frontiersPerPlayer >= 5.5 || usableNewAdj >= 3 ||
			(state.Turn >= 110 && fieldsPerPlayer >= 5.5)))
	if state.NumPlayers > 1 && ownHiveCount < targetHives &&
		qualifiesInfra && effectiveHorizon >= 140.0 && (clusterRawFlowers >= 8.0 || usableNewAdj >= 3) {
		switch ownHiveCount {
		case 1:
			infraBonus = 12.0
		case 2:
			infraBonus = 9.0
		default:
			infraBonus = 7.0
		}
		if state.NumPlayers == 2 && depDist >= 3 && clusterFields >= 3 {
			infraBonus += 4.5
		}
		if state.NumPlayers >= 4 && state.Turn >= 110 && est.survivalFactor >= 0.72 && ownHiveCount >= 2 {
			infraBonus += 3.5
		}
		if usableNewAdj >= 3 {
			infraBonus += pol.hiveInfraBonus
		}
	}

	var netGain float64
	if state.NumPlayers <= 1 {
		oldCapacity := min(clusterSupply, float64(harvesters+1)*horizon/oldAvgCycle)
		netGain = min(reachableNew-oldCapacity, distanceSavingsValue) - requiredSavings
	} else {
		netGain = distanceSavingsValue + infraBonus + adjFieldValue + chokeBonus - requiredSavings - enemyTerrPenalty - enemyContestPenalty
	}
	if netGain <= 0 {
		return 0, false
	}

	return netGain + 0.5*float64(walkableNeighbors) + 0.25*float64(totalAdjFields), true
}

func pickForwardHiveCandidate(
	state *arena.GameState,
	ownBees []beeInfo,
	ownHives []arena.Coords,
	targetHives int,
	acted map[arena.Coords]bool,
	lockedHarvesters map[arena.Coords]bool,
	mem *mapMemory,
	topo *mapTopology,
	knownFields []arena.Coords,
	frontiers []arena.Coords,
	distToDeposit map[arena.Coords]int,
	staticBlocked map[arena.Coords]bool,
	enemyWalls map[arena.Coords]bool,
	remTurns uint,
	enemyBees []enemyBeeInfo,
	enemyHives []arena.Coords,
	rules arena.Rules,
	prevAnchor arena.Coords,
	hasPrevAnchor bool,
	pol botPolicy,
) (arena.Coords, bool) {
	if remTurns == 0 || len(knownFields) == 0 {
		return arena.Coords{}, false
	}
	est := estimateMapSupply(state, mem, len(ownBees), ownHives, enemyHives, knownFields, frontiers, distToDeposit, enemyBees, remTurns)
	if est.estDepletionTurns <= 0 {
		return arena.Coords{}, false
	}

	bestScore := 0.0
	var bestPos arena.Coords
	found := false

	for _, bee := range ownBees {
		if acted[bee.pos] || bee.hasFlower || lockedHarvesters[bee.pos] {
			continue
		}
		sc, ok := scoreForwardHiveSite(
			bee.pos, state, ownBees, ownHives, targetHives, mem, topo,
			knownFields, frontiers, distToDeposit, staticBlocked, enemyWalls,
			est, enemyBees, enemyHives, rules, pol,
		)
		if !ok {
			continue
		}
		if !found || sc > bestScore || (sc == bestScore && compareCoords(bee.pos, bestPos) < 0) {
			bestScore = sc
			bestPos = bee.pos
			found = true
		}
	}
	if !found {
		return arena.Coords{}, false
	}

	// Placement discipline: NEVER settle for a mediocre 0-or-1 usable adjacent-field tile when
	// a significantly better uncontested cluster center is just a few steps away!
	if state.NumPlayers > 1 {
		bestUsableAdj := analyzeHiveAdjacentFields(bestPos, state, mem, ownHives, enemyHives, ownBees, enemyBees).usableNewAdj
		anchor, hasAnchor := pickForwardHiveAnchor(
			state, ownBees, ownHives, targetHives, acted, lockedHarvesters, mem, topo,
			knownFields, frontiers, distToDeposit, staticBlocked, enemyWalls, remTurns, enemyBees, enemyHives, rules,
			prevAnchor, hasPrevAnchor, pol,
		)
		if hasAnchor && anchor != bestPos {
			anchorScore, aok := scoreForwardHiveSite(
				anchor, state, ownBees, ownHives, targetHives, mem, topo,
				knownFields, frontiers, distToDeposit, staticBlocked, enemyWalls,
				est, enemyBees, enemyHives, rules, pol,
			)
			if aok {
				anchorUsableAdj := analyzeHiveAdjacentFields(anchor, state, mem, ownHives, enemyHives, ownBees, enemyBees).usableNewAdj
				anchorDist := bestPos.Distance(anchor)
				for _, bee := range ownBees {
					if !acted[bee.pos] && !bee.hasFlower && !lockedHarvesters[bee.pos] {
						if d := bee.pos.Distance(anchor); d < anchorDist {
							anchorDist = d
						}
					}
				}
				adjGain := anchorUsableAdj - bestUsableAdj
				if (bestUsableAdj <= 1 && anchorUsableAdj >= 3 && anchorScore > bestScore && anchorDist <= 8) ||
					(bestUsableAdj == 0 && anchorUsableAdj >= 2 && anchorScore > bestScore && anchorDist <= 6) ||
					(adjGain >= 2 && anchorScore > bestScore && anchorDist <= 4) ||
					(adjGain >= 1 && anchorScore > bestScore+2.0 && anchorDist <= 2) ||
					(anchorDist <= 4 && anchorScore > bestScore+12.0+3.0*float64(anchorDist)) {
					return arena.Coords{}, false
				}
			}
		}
	}
	return bestPos, true
}

// pickForwardHiveAnchor selects the globally optimal walkable hex (EMPTY or center FIELD of a
// dense flower blob, plus verified safe 1-tile choke sites) to route a builder bee onto for
// upcoming forward BUILD_HIVE expansion.
func pickForwardHiveAnchor(
	state *arena.GameState,
	ownBees []beeInfo,
	ownHives []arena.Coords,
	targetHives int,
	acted map[arena.Coords]bool,
	lockedHarvesters map[arena.Coords]bool,
	mem *mapMemory,
	topo *mapTopology,
	knownFields []arena.Coords,
	frontiers []arena.Coords,
	distToDeposit map[arena.Coords]int,
	staticBlocked map[arena.Coords]bool,
	enemyWalls map[arena.Coords]bool,
	remTurns uint,
	enemyBees []enemyBeeInfo,
	enemyHives []arena.Coords,
	rules arena.Rules,
	prevAnchor arena.Coords,
	hasPrevAnchor bool,
	pol botPolicy,
) (arena.Coords, bool) {
	if remTurns == 0 || len(knownFields) == 0 || len(ownBees) == 0 {
		return arena.Coords{}, false
	}
	beeAnchors := make([]arena.Coords, 0, len(ownBees))
	for _, bee := range ownBees {
		if !acted[bee.pos] && !bee.hasFlower && !lockedHarvesters[bee.pos] {
			beeAnchors = append(beeAnchors, bee.pos)
		}
	}
	if len(beeAnchors) == 0 {
		for _, bee := range ownBees {
			if !lockedHarvesters[bee.pos] {
				beeAnchors = append(beeAnchors, bee.pos)
			}
		}
	}
	if len(beeAnchors) == 0 {
		return arena.Coords{}, false
	}

	est := estimateMapSupply(state, mem, len(ownBees), ownHives, enemyHives, knownFields, frontiers, distToDeposit, enemyBees, remTurns)
	if est.estDepletionTurns < 120.0 {
		return arena.Coords{}, false
	}

	// Candidate anchor hexes include BOTH known active FIELD hexes (for 4-6 adj-field blob centers!)
	// AND all walkable neighbors of known active fields (plus safe choke points from topo).
	seen := make(map[arena.Coords]bool, len(knownFields)*7)
	var candidates []arena.Coords
	for _, f := range knownFields {
		if !seen[f] {
			seen[f] = true
			candidates = append(candidates, f)
		}
		for _, n := range f.Neighbours() {
			if !seen[n] {
				seen[n] = true
				candidates = append(candidates, n)
			}
		}
	}
	if topo != nil {
		for cp := range topo.chokeAdvantage {
			if !seen[cp] {
				seen[cp] = true
				candidates = append(candidates, cp)
			}
		}
	}
	slices.SortFunc(candidates, compareCoords)

	maxAnchorDist := 12
	if state.NumPlayers == 2 || mem.seedVerified || mem.sym.locked {
		maxAnchorDist = 18
	}
	bestScore := -math.MaxFloat64
	var bestPos arena.Coords
	found := false

	for _, pos := range candidates {
		if h := state.Hexes[pos]; h != nil && h.Entity != nil &&
			(h.Entity.Type == arena.EntityHive || h.Entity.Type == arena.EntityWall || enemyBeeNear(pos, enemyBees, 0)) {
			continue
		}
		if lockedHarvesters[pos] {
			continue
		}
		minDist := nearestDistance(pos, beeAnchors)
		if minDist > maxAnchorDist {
			continue
		}
		sc, ok := scoreForwardHiveSite(
			pos, state, ownBees, ownHives, targetHives, mem, topo,
			knownFields, frontiers, distToDeposit, staticBlocked, enemyWalls,
			est, enemyBees, enemyHives, rules, pol,
		)
		if !ok {
			continue
		}
		// Weight builder travel distance realistically so we claim our closest high-value
		// 3-6 usable adj-field cluster rapidly instead of marching into enemy territory.
		adjScore := sc - 2.35*float64(minDist)
		if hasPrevAnchor && pos == prevAnchor {
			// Mild hysteresis prevents builder oscillation between two near-tied cluster centers.
			adjScore += 4.5
		}
		if enemyBeeNear(pos, enemyBees, 2) {
			adjScore -= 18.0
		}
		if len(enemyHives) > 0 && nearestDistance(pos, enemyHives) <= 3 {
			adjScore -= 14.0
		}
		if !found || adjScore > bestScore || (adjScore == bestScore && compareCoords(pos, bestPos) < 0) {
			bestScore = adjScore
			bestPos = pos
			found = true
		}
	}
	return bestPos, found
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

func expectedWallBreakTurns(wallAttackChance float64) int {
	if wallAttackChance <= 0 {
		wallAttackChance = 1.0 / 6.0
	}
	turns := int(math.Ceil(1.0/wallAttackChance - 1e-9))
	return min(12, max(2, turns))
}

// depositSourceCosts assigns a high initial distance penalty to deposit hexes currently
// occupied by enemy bees (which cannot be stepped onto or destroyed) so carrying bees prefer
// open deposit hexes or break enemy-wall hive blockades rather than oscillating outside a
// besieged hive.
func depositSourceCosts(
	depositHexes []arena.Coords,
	enemyBees []enemyBeeInfo,
	wallStepCost int,
) map[arena.Coords]int {
	if len(depositHexes) == 0 || len(enemyBees) == 0 {
		return nil
	}
	enemyPos := make(map[arena.Coords]bool, len(enemyBees))
	for _, eb := range enemyBees {
		enemyPos[eb.pos] = true
	}
	var costs map[arena.Coords]int
	penalty := max(10, wallStepCost+5)
	for _, dh := range depositHexes {
		if enemyPos[dh] {
			if costs == nil {
				costs = make(map[arena.Coords]int, 4)
			}
			costs[dh] = penalty
		}
	}
	return costs
}

func bestEnemyWallAttack(
	bee beeInfo,
	goal arena.Coords,
	hasGoal bool,
	state *arena.GameState,
	occupied map[arena.Coords]bool,
	distToDeposit map[arena.Coords]int,
	targetDistFields map[arena.Coords]map[arena.Coords]int,
	ownHives []arena.Coords,
	enemyWalls map[arena.Coords]bool,
	wallBreakTurns int,
	stayScore float64,
) (arena.Direction, float64, bool) {
	var distMap map[arena.Coords]int
	if bee.hasFlower {
		distMap = distToDeposit
	} else if hasGoal {
		distMap = targetDistFields[goal]
	}

	stayDist := infDist
	if distMap != nil {
		stayDist = lookupDist(distMap, bee.pos)
	}

	hasFreeNeighbor := false
	for _, n := range bee.pos.Neighbours() {
		if nh := state.Hexes[n]; nh != nil && nh.Terrain.IsWalkable() && !occupied[n] {
			hasFreeNeighbor = true
			break
		}
	}

	bestScore := -math.MaxFloat64
	var bestDir arena.Direction
	found := false

	for _, dir := range arena.AllDirections {
		dest := bee.pos.Neighbour(dir)
		if !enemyWalls[dest] {
			continue
		}
		isHiveBlockadeWall := isAdjacentToCoords(dest, ownHives)
		if distMap != nil {
			wallDist := lookupDist(distMap, dest)
			if wallDist < infDist {
				effDist := wallDist + wallBreakTurns
				if effDist < stayDist {
					// Slightly below an equal-distance non-RNG move (+20.0) so open shortest paths win ties.
					sc := stayScore + 20.0*float64(stayDist-effDist) - 0.5
					if bee.hasFlower && isHiveBlockadeWall {
						// Prioritize breaking an enemy wall on our own hive's deposit ring over retreating.
						sc += 14.0
					}
					if !found || sc > bestScore {
						found = true
						bestScore = sc
						bestDir = dir
					}
					continue
				}
			}
		}
		// Break an enemy wall choking our own hive's deposit ring when <= 3 open deposit hexes remain
		// around that hive (defeats 3-wall + 3-bee hive-blockade sieges).
		if isHiveBlockadeWall && isOwnHiveBesieged(state, dest, ownHives, occupied) {
			sc := stayScore + 18.0
			if !found || sc > bestScore {
				found = true
				bestScore = sc
				bestDir = dir
			}
			continue
		}
		// If the bee is completely boxed in with no walkable free neighbors, break out through an enemy wall.
		if !hasFreeNeighbor {
			sc := stayScore + 15.0
			if !found || sc > bestScore {
				found = true
				bestScore = sc
				bestDir = dir
			}
		}
	}
	return bestDir, bestScore, found
}

// isOwnHiveBesieged reports whether any own hive adjacent to wallPos has <= 2 completely
// open walkable neighbors (e.g., an opponent placed 3 walls + bees around our hive).
func isOwnHiveBesieged(state *arena.GameState, wallPos arena.Coords, ownHives []arena.Coords, occupied map[arena.Coords]bool) bool {
	if state == nil {
		return false
	}
	for _, hive := range ownHives {
		if wallPos.Distance(hive) != 1 {
			continue
		}
		openSlots := 0
		for _, n := range hive.Neighbours() {
			if nh := state.Hexes[n]; nh != nil && nh.Terrain.IsWalkable() && !occupied[n] {
				openSlots++
			}
		}
		if openSlots <= 2 {
			return true
		}
	}
	return false
}

// bestFriendlyWallBreakout handles the 1-tile friendly-wall prison fallback: if a bee has
// zero valid walkable moves (including vacated neighbors), select an adjacent friendly wall
// to ATTACK so it can break out instead of sitting permanently idle.
func bestFriendlyWallBreakout(
	bee beeInfo,
	goal arena.Coords,
	hasGoal bool,
	state *arena.GameState,
	occupied map[arena.Coords]bool,
	vacatedBy map[arena.Coords]int,
	ownHives []arena.Coords,
	knownFields []arena.Coords,
	friendlyWalls map[arena.Coords]bool,
) (arena.Direction, bool) {
	for _, n := range bee.pos.Neighbours() {
		nh := state.Hexes[n]
		if nh == nil || !nh.Terrain.IsWalkable() {
			continue
		}
		if !occupied[n] {
			return "", false
		}
		if _, wasVacated := vacatedBy[n]; wasVacated {
			return "", false
		}
	}

	var targets []arena.Coords
	switch {
	case bee.hasFlower && len(ownHives) > 0:
		targets = ownHives
	case hasGoal:
		targets = []arena.Coords{goal}
	case len(knownFields) > 0:
		targets = knownFields
	case len(ownHives) > 0:
		targets = ownHives
	}

	bestScore := -math.MaxFloat64
	var bestDir arena.Direction
	found := false

	for _, dir := range arena.AllDirections {
		dest := bee.pos.Neighbour(dir)
		if !friendlyWalls[dest] {
			continue
		}
		// Prefer a wall that opens onto walkable space beyond it and leads toward our objective.
		beyondOpen := 0
		for _, n := range dest.Neighbours() {
			if n == bee.pos {
				continue
			}
			if nh := state.Hexes[n]; nh != nil && nh.Terrain.IsWalkable() && !occupied[n] {
				beyondOpen++
			}
		}
		sc := float64(beyondOpen) * 5.0
		if len(targets) > 0 {
			sc -= float64(nearestDistance(dest, targets)) * 2.0
		}
		if !found || sc > bestScore {
			found = true
			bestScore = sc
			bestDir = dir
		}
	}
	return bestDir, found
}

// pickFastWallBreakout provides a zero-BFS breakout fallback for DecideFast when a bee has
// no valid moves and is adjacent to a wall (preferring enemy walls over friendly walls).
func pickFastWallBreakout(
	state *arena.GameState,
	bee beeInfo,
	playerID int,
	ownHives []arena.Coords,
	emptyTargets []arena.Coords,
) (arena.Direction, bool) {
	var targets []arena.Coords
	if bee.hasFlower && len(ownHives) > 0 {
		targets = ownHives
	} else if len(emptyTargets) > 0 {
		targets = emptyTargets
	} else if len(ownHives) > 0 {
		targets = ownHives
	}

	bestScore := -math.MaxFloat64
	var bestDir arena.Direction
	found := false

	for _, dir := range arena.AllDirections {
		dest := bee.pos.Neighbour(dir)
		nh := state.Hexes[dest]
		if nh == nil || nh.Entity == nil || nh.Entity.Type != arena.EntityWall {
			continue
		}
		sc := 0.0
		if nh.Entity.Player != playerID {
			sc += 100.0 // Prefer breaking enemy walls over friendly walls.
		}
		if len(targets) > 0 {
			sc -= float64(nearestDistance(dest, targets)) * 2.0
		}
		if !found || sc > bestScore {
			found = true
			bestScore = sc
			bestDir = dir
		}
	}
	return bestDir, found
}

// collectFOVBoundaryHexes returns walkable visible hexes sitting at the outer edge of
// our field of view (bordering unknown non-OOB space, as opposed to map edges).
func collectFOVBoundaryHexes(state *arena.GameState, mem *mapMemory, ownEntities []arena.Coords) []arena.Coords {
	if len(ownEntities) == 0 {
		return nil
	}
	fov := state.Rules.FieldOfView
	if fov <= 0 {
		fov = 4
	}
	var out []arena.Coords
	for pos, h := range state.Hexes {
		if h == nil || !h.Terrain.IsWalkable() {
			continue
		}
		if nearestDistance(pos, ownEntities) < fov {
			continue
		}
		bordersUnknown := false
		for _, n := range pos.Neighbours() {
			if _, vis := state.Hexes[n]; vis {
				continue
			}
			if mem != nil && mem.outOfBounds[n] {
				continue
			}
			bordersUnknown = true
			break
		}
		if bordersUnknown {
			out = append(out, pos)
		}
	}
	slices.SortFunc(out, compareCoords)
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

func pickBestSpawnNeighbor(
	state *arena.GameState,
	mem *mapMemory,
	hivePos arena.Coords,
	occupied map[arena.Coords]bool,
	reservedDest map[arena.Coords]bool,
	knownFields []arena.Coords,
	frontiers []arena.Coords,
) (arena.Direction, arena.Coords, bool) {
	targets := knownFields
	if len(targets) == 0 {
		targets = frontiers
	}

	bestScore := -math.MaxFloat64
	var bestDir arena.Direction
	var bestDest arena.Coords
	found := false

	for _, dir := range arena.AllDirections {
		dest := hivePos.Neighbour(dir)
		nh := state.Hexes[dest]
		if nh == nil || !nh.Terrain.IsWalkable() || occupied[dest] || reservedDest[dest] {
			continue
		}
		sc := -10.0 * float64(nearestDistance(dest, targets))
		if kh, ok := mem.known[dest]; ok && kh.terrain == arena.TerrainField && kh.resources > 0 {
			sc += 25.0 // Can immediately harvest on the same turn!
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

func isAdjacentToOwnHive(state *arena.GameState, pos arena.Coords, playerID int) bool {
	for _, n := range pos.Neighbours() {
		if nh := state.Hexes[n]; nh != nil && nh.Entity != nil &&
			nh.Entity.Type == arena.EntityHive && nh.Entity.Player == playerID {
			return true
		}
	}
	return false
}

func isAdjacentToCoords(pos arena.Coords, targets []arena.Coords) bool {
	for _, t := range targets {
		if pos.Distance(t) == 1 {
			return true
		}
	}
	return false
}

func hasAdjacentEnemyBee(pos arena.Coords, enemyBees []enemyBeeInfo) bool {
	return enemyBeeNear(pos, enemyBees, 1)
}

func enemyBeeNear(pos arena.Coords, enemyBees []enemyBeeInfo, maxDist int) bool {
	for _, eb := range enemyBees {
		if pos.Distance(eb.pos) <= maxDist {
			return true
		}
	}
	return false
}

func emptyEnemyBeeNear(pos arena.Coords, enemyBees []enemyBeeInfo, maxDist int) bool {
	for _, eb := range enemyBees {
		if !eb.hasFlower && pos.Distance(eb.pos) <= maxDist {
			return true
		}
	}
	return false
}

func nearestDistance(from arena.Coords, targets []arena.Coords) int {
	if len(targets) == 0 {
		return 0
	}
	best := from.Distance(targets[0])
	for _, t := range targets[1:] {
		if d := from.Distance(t); d < best {
			best = d
		}
	}
	return best
}
