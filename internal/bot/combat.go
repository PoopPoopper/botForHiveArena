package bot

import (
	"math"

	"NPC/internal/arena"
)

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
				if d > 3 && safeExits >= 2 && !(pol.is2P && (pol.intel.hasEarlyRush || pol.intel.hasStunAggro) && d <= 5 && safeExits == 2) {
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
		escortBonus := 15.0
		if pol.is2P && (pol.intel.hasEarlyRush || pol.intel.hasStunAggro) {
			escortBonus = 24.0
		}
		total += stunChance * (50.0/float64(minCarrierDepDist+2) + escortBonus)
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
	pol botPolicy,
) bool {
	for _, n := range pos.Neighbours() {
		if occupied[n] {
			continue
		}
		if nh := state.Hexes[n]; nh != nil && nh.Terrain == arena.TerrainField && nh.Resources > 0 {
			depDist := lookupDist(distToDeposit, n)
			fieldTicks := fieldRemainingRegrowthTicks(state, 1, depDist)
			if canCompleteHarvestCycle(state, 1, depDist) &&
				harvestableAmount(state, mem, n, nh.Resources, depDist, fieldTicks, ownHives, enemyBees, enemyHives, pol) > 0 {
				return true
			}
		}
	}
	return false
}

// pickInterceptGoalExcluding returns the best hex to target when intercepting an enemy bee:
// if enemy hives are known, it prefers walkable hexes closer to the nearest enemy hive
// while avoiding hexes already claimed in usedGoals so 2+ hunters form a pincer across
// distinct deposit lanes instead of queuing on a single hex.
func pickInterceptGoalExcluding(
	state *arena.GameState,
	enemyPos arena.Coords,
	enemyHives []arena.Coords,
	mem *mapMemory,
	staticBlocked map[arena.Coords]bool,
	distToDeposit map[arena.Coords]int,
	enemyBees []enemyBeeInfo,
	usedGoals map[arena.Coords]bool,
) arena.Coords {
	if len(enemyHives) == 0 {
		return enemyPos
	}
	curDist := nearestDistance(enemyPos, enemyHives)
	bestProgressTier := -1 // 2: strictly closer to enemy hive; 1: parallel flank (d == curDist)
	bestUnused := false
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
		if d > curDist {
			continue
		}
		if d == curDist && len(usedGoals) == 0 {
			continue
		}
		progressTier := 1
		if d < curDist {
			progressTier = 2
		}
		unused := usedGoals == nil || !usedGoals[n]
		exp := countOtherEmptyEnemiesNear(n, enemyPos, enemyBees, 1)
		occ := false
		if state != nil {
			if nh := state.Hexes[n]; nh != nil && nh.Entity != nil {
				occ = true
			}
		}
		home := lookupDist(distToDeposit, n)
		better := !found || unused != bestUnused && unused
		if !better && found && unused == bestUnused {
			if progressTier != bestProgressTier {
				better = progressTier > bestProgressTier
			} else if d != bestDist {
				better = d < bestDist
			} else if exp != bestExposure {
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
			bestProgressTier = progressTier
			bestUnused = unused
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

func pickInterceptGoal(
	state *arena.GameState,
	enemyPos arena.Coords,
	enemyHives []arena.Coords,
	mem *mapMemory,
	staticBlocked map[arena.Coords]bool,
	distToDeposit map[arena.Coords]int,
	enemyBees []enemyBeeInfo,
) arena.Coords {
	return pickInterceptGoalExcluding(state, enemyPos, enemyHives, mem, staticBlocked, distToDeposit, enemyBees, nil)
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
		nearEmptyThreat := 0
		for _, eb := range enemyBees {
			ed := pos.Distance(eb.pos)
			if ed == 1 {
				if !eb.hasFlower {
					score -= emptyAdjPenalty
					nearEmptyThreat++
				} else {
					score -= 10.0 * stunChance
				}
			} else if ed == 2 && !eb.hasFlower && !zeroSlackEndgame {
				score -= 4.0 * stunChance * safetyMult
				nearEmptyThreat++
			}
		}
		if !zeroSlackEndgame && nearEmptyThreat >= 2 && pol.is2P && (pol.intel.hasEarlyRush || pol.intel.hasStunAggro) {
			score -= float64(nearEmptyThreat-1) * 6.0 * stunChance * safetyMult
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
