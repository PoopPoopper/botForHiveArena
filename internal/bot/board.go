package bot

import (
	"slices"

	"NPC/internal/arena"
)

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
