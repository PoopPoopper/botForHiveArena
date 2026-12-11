package bot

import (
	"math"
	"slices"

	"NPC/internal/arena"
)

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
		harv := harvestableAmount(state, mem, f, kh.resources, dFH, fieldTicks, ownHives, enemyBees, enemyHives, pol)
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
				harvestableAmount(state, mem, dest, nh.Resources, destDepDist, destTicks, ownHives, enemyBees, enemyHives, pol) > 0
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
	// Strictly prevent negative-ROI late-game bee spawns (T880-T1000) that cannot repay BeeCost=6
	// before MaxTurns when mobile capacity already matches remaining non-hive-adjacent fields.
	if state.NumPlayers > 1 && remTurns <= 24 {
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
	if state.NumPlayers > 1 && remTurns <= 120 && curBees >= ownHiveAdjAlive+3 {
		nonHiveAdjAlive := max(0, est.activeFields-ownHiveAdjAlive)
		mobileBees := curBees - ownHiveAdjAlive
		if mobileBees >= nonHiveAdjAlive+2 && float64(est.currentSupply) < float64(mobileBees+2)*cost {
			return false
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
		mobPad := 12
		if estFPPDensity >= 14.0 && est.survivalFactor >= 0.55 {
			mobPad = 16
		}
		fieldCap = max(ownHiveAdjAlive+mobPad, int(estFPP*2.05*(0.65+0.35*est.survivalFactor))+7)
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
		if estFPPDensity >= 13.0 && est.survivalFactor >= 0.55 {
			supplyDivisor = 1.56
		}
		if pol.intel.hasSwarmBoomer {
			supplyDivisor = min(supplyDivisor, 1.48)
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
			if estFPPDensity >= 14.0 && est.survivalFactor >= 0.55 {
				desiredFloor = ownHiveAdjAlive + 16
			} else if estFPPDensity >= 8.0 {
				desiredFloor = ownHiveAdjAlive + 14
			} else {
				desiredFloor = ownHiveAdjAlive + 10
			}
			// Match booming opponents on healthy 2P regrowth maps so we never get overrun 20 vs 40!
			if est.survivalFactor >= 0.50 && remTurns >= 260 && maxOppBees > desiredFloor {
				desiredFloor = min(ownHiveAdjAlive+22, maxOppBees+3)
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
		case state.NumPlayers == 3 && estFPPDensity < 13.5:
			desiredFloor = ownHiveAdjAlive + 6
		case estFPPDensity >= 12.0 && !leanFFA && est.survivalFactor >= 0.65:
			if state.NumPlayers >= 4 {
				desiredFloor = ownHiveAdjAlive + 8
			} else {
				desiredFloor = ownHiveAdjAlive + 10
			}
			if remTurns >= 280 && maxOppBees > desiredFloor {
				desiredFloor = min(ownHiveAdjAlive+14, maxOppBees+1)
			}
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
	if pol.is2P && estFPPDensity >= 13.0 && est.survivalFactor >= 0.55 {
		margin = min(margin, 1.03)
	}
	return expectedMarginalReturn > cost*margin
}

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
	// Fast Hive #2 rush at minBeesSecondHiveRich (4 bees) qualifies in crowded 5P/6P for 3+ usable-adj
	// clusters and in 2P-4P ONLY for prime 4+ usable-adj monster clusters (preserving tempo on lean maps).
	if ownHiveCount == 1 && !pol.isSolo && ownBeeCount < pol.minBeesSecondHive {
		richGate := pol.minBeesSecondHiveRich
		if richGate <= 0 {
			richGate = pol.minBeesSecondHive
		}
		if ownBeeCount < richGate {
			return 0, false
		}
		qualifiesRichH2 := (pol.isCrowded5P6P && usableNewAdj >= 3) || (!pol.isCrowded5P6P && usableNewAdj >= 4)
		if !qualifiesRichH2 {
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
		if state.NumPlayers >= 3 && state.Turn < 150 && usableNewAdj < 2 {
			return 0, false
		}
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
	if state.NumPlayers > 1 && ownHiveCount >= 5 && effectiveHorizon < 200.0 && chokeBonus < 15.0 {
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
		adjScore := sc - 2.35*float64(minDist) + flankTieBias(pos, ownHives, enemyHives, pol.flankSign)*1.6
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
