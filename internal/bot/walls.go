package bot

import (
	"math"

	"NPC/internal/arena"
)

func expectedWallBreakTurns(wallAttackChance float64) int {
	if wallAttackChance <= 0 {
		wallAttackChance = 1.0 / 6.0
	}
	turns := int(math.Ceil(1.0/wallAttackChance - 1e-9))
	return min(12, max(2, turns))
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

// verifyWallSafe verifies via exact BFS that placing an impassable wall at dst:
//  1. Never traps any own bee or disconnects our own hives from each other or from own-side active fields.
//  2. Never increases any carrying own bee's deposit distance by more than 1 step (or disconnects it).
//  3. Satisfies minChokeAdv if a topological choke seal is required.
func verifyWallSafe(
	dst arena.Coords,
	mem *mapMemory,
	ownHives []arena.Coords,
	ownBees []beeInfo,
	enemyHives []arena.Coords,
	staticBlocked map[arena.Coords]bool,
	enemyWalls map[arena.Coords]bool,
	origDistToDeposit map[arena.Coords]int,
	wallStepCost int,
	minChokeAdv float64,
) (float64, bool) {
	if mem == nil || !mem.isWalkable(dst) || isAdjacentToCoords(dst, ownHives) {
		return 0, false
	}
	adv, safe := evaluateChokeBlock(dst, mem, ownHives, ownBees, enemyHives, staticBlocked)
	if !safe {
		return 0, false
	}
	if minChokeAdv > 0 && adv < minChokeAdv {
		return 0, false
	}

	simBlocked := make(map[arena.Coords]bool, len(staticBlocked)+1)
	for c := range staticBlocked {
		simBlocked[c] = true
	}
	simBlocked[dst] = true

	ownSources := collectDepositHexes(mem, ownHives, simBlocked)
	if len(ownSources) == 0 {
		return 0, false
	}
	simDist := distanceFieldWeighted(mem, ownSources, simBlocked, enemyWalls, wallStepCost)

	// Every own bee must stay connected to deposit (all bees), and carrying bees must not lose deposit tempo.
	for _, bee := range ownBees {
		if bee.pos == dst {
			return 0, false
		}
		sd := lookupDist(simDist, bee.pos)
		if sd >= infDist {
			return 0, false
		}
		if bee.hasFlower {
			od := lookupDist(origDistToDeposit, bee.pos)
			if od < infDist && sd > od+1 {
				return 0, false
			}
		}
	}

	// Own-side active fields must remain cleanly reachable without major deposit detours.
	for c, kh := range mem.known {
		if kh.terrain != arena.TerrainField || kh.resources == 0 || c == dst {
			continue
		}
		od := lookupDist(origDistToDeposit, c)
		if od >= infDist {
			continue
		}
		isOwnSide := od <= 3
		if !isOwnSide && len(enemyHives) > 0 && len(ownHives) > 0 {
			isOwnSide = nearestDistance(c, ownHives) < nearestDistance(c, enemyHives)
		}
		if isOwnSide {
			sd := lookupDist(simDist, c)
			if sd >= infDist || sd > od+1 {
				return 0, false
			}
		}
	}
	return adv, true
}

// pickTacticalWallOrders selects at most 1 verified high-ROI 1-flower BUILD_WALL order from idle
// unassigned bees after economy/relays have run, reserving flowers cleanly for hives & spawns.
func pickTacticalWallOrders(
	state *arena.GameState,
	playerID int,
	mem *mapMemory,
	topo *mapTopology,
	ownBees []beeInfo,
	ownHives []arena.Coords,
	enemyBees []enemyBeeInfo,
	enemyHives []arena.Coords,
	occupied map[arena.Coords]bool,
	reservedDest map[arena.Coords]bool,
	staticBlocked map[arena.Coords]bool,
	friendlyWalls map[arena.Coords]bool,
	enemyWalls map[arena.Coords]bool,
	origDistToDeposit map[arena.Coords]int,
	wallStepCost int,
	emittedAction map[arena.Coords]bool,
	relayUsedReceiver map[arena.Coords]bool,
	acted map[arena.Coords]bool,
	moved map[arena.Coords]bool,
	hiveAnchor arena.Coords,
	hasHiveAnchor bool,
	targetHives int,
	availableFlowers uint,
	remTurns uint,
	pol botPolicy,
) ([]*arena.Order, map[arena.Coords]bool) {
	if (!pol.wallEnemyHiveSlots && !pol.wallChokePoints) || state == nil || state.NumPlayers <= 1 || state.Rules.WallCost == 0 || remTurns < 25 {
		return nil, nil
	}
	minReserve := state.Rules.BeeCost + 6
	if len(ownHives) < targetHives && remTurns >= 160 {
		minReserve = state.Rules.HiveCost + 10
	} else if remTurns < 160 {
		minReserve = state.Rules.WallCost + 4
	}
	if availableFlowers < minReserve || availableFlowers < state.Rules.WallCost {
		return nil, nil
	}

	bestScore := 0.0
	var bestBee arena.Coords
	var bestDir arena.Direction
	found := false

	for _, bee := range ownBees {
		if bee.hasFlower || acted[bee.pos] || moved[bee.pos] || emittedAction[bee.pos] || relayUsedReceiver[bee.pos] {
			continue
		}
		for _, dir := range arena.AllDirections {
			dst := bee.pos.Neighbour(dir)
			dh := state.Hexes[dst]
			if dh == nil || dh.Terrain != arena.TerrainEmpty {
				continue
			}
			if occupied[dst] || reservedDest[dst] || staticBlocked[dst] || friendlyWalls[dst] || enemyWalls[dst] {
				continue
			}
			if hasHiveAnchor && dst == hiveAnchor {
				continue
			}
			if isAdjacentToCoords(dst, ownHives) {
				continue
			}

			// Sub-tactic A: 1v1 enemy hive-adjacent empty-slot wall (1 flower vs avg 6 enemy attacks).
			if pol.wallEnemyHiveSlots && pol.is2P && len(enemyHives) > 0 && isAdjacentToCoords(dst, enemyHives) {
				if len(ownHives) == 0 || nearestDistance(dst, ownHives) >= 3 {
					adjEnemyHive := arena.Coords{}
					for _, eh := range enemyHives {
						if dst.Distance(eh) == 1 {
							adjEnemyHive = eh
							break
						}
					}
					wallCount := 0
					for _, n := range adjEnemyHive.Neighbours() {
						if friendlyWalls[n] {
							wallCount++
						}
					}
					enemyActiveNear := false
					for _, eb := range enemyBees {
						if eb.pos.Distance(adjEnemyHive) <= 3 {
							enemyActiveNear = true
							break
						}
					}
					if wallCount < 2 && enemyActiveNear {
						if _, ok := verifyWallSafe(dst, mem, ownHives, ownBees, enemyHives, staticBlocked, enemyWalls, origDistToDeposit, wallStepCost, 0); ok {
							sc := 25.0
							if !found || sc > bestScore || (sc == bestScore && compareCoords(bee.pos, bestBee) < 0) {
								bestScore = sc
								bestBee = bee.pos
								bestDir = dir
								found = true
							}
						}
					}
				}
			}

			// Sub-tactic B: Verified 1-tile bottleneck choke seal (default chokeAdvantage >= 14, overridable by lookahead).
			minChoke := 14.0
			if pol.chokeWallMinAdv > 0 {
				minChoke = pol.chokeWallMinAdv
			}
			if pol.wallChokePoints && topo != nil && topo.chokeAdvantage[dst] >= minChoke {
				if len(ownHives) == 0 || nearestDistance(dst, ownHives) >= 2 {
					if adv, ok := verifyWallSafe(dst, mem, ownHives, ownBees, enemyHives, staticBlocked, enemyWalls, origDistToDeposit, wallStepCost, minChoke); ok {
						sc := adv
						if !found || sc > bestScore || (sc == bestScore && compareCoords(bee.pos, bestBee) < 0) {
							bestScore = sc
							bestBee = bee.pos
							bestDir = dir
							found = true
						}
					}
				}
			}
		}
	}

	if !found {
		return nil, nil
	}
	builtBy := map[arena.Coords]bool{bestBee: true}
	return []*arena.Order{{
		Type:      arena.OrderBuildWall,
		Player:    playerID,
		Coords:    bestBee,
		Direction: bestDir,
	}}, builtBy
}
