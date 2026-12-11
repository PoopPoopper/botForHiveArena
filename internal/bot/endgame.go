package bot

import "NPC/internal/arena"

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
	pol botPolicy,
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
	if pol.maxTargetHives == 0 && state != nil {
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
