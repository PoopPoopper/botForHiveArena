package bot

import (
	"slices"

	"NPC/internal/arena"
)

// ownTurnPlan records an unambiguous own-bee action from the previous turn so mapMemory
// can detect enemy stuns and flower steals directly from consecutive FOV GameState diffs.
type ownTurnPlan struct {
	pos       arena.Coords
	dest      arena.Coords
	orderType arena.OrderType
	hadFlower bool
	adjOwnHv  bool
}

// opponentProfile captures live observable behavioral telemetry for a single opponent
// derived strictly from FOV state diffs (no hardcoded names).
type opponentProfile struct {
	playerID       int
	peakBees       int
	lastBees       int
	peakHives      int
	firstHive2Turn uint
	beeTurns       int
	stunsOnUs      int
	stealsOnUs     int
	harassContacts int
	aggressionRate float64
	beeGrowthRate  float64
	expansionRate  float64
	isStunAggro    bool
	isEarlyRush    bool
	isSwarmBoomer  bool
	isFastExpander bool
	isPassiveLean  bool
}

// lobbyIntel summarizes live opponent archetypes observed in the current match.
type lobbyIntel struct {
	perOpp            map[int]opponentProfile
	hasSwarmBoomer    bool
	hasStunAggro      bool
	hasEarlyRush      bool
	hasFastExpander   bool
	allPassiveLean    bool
	fastExpanderID    int
	maxAggressionRate float64
	maxBeeGrowthRate  float64
	maxOppHives       int
	maxOppBees        int
}

// output since mid-game). Used by the Remote Patch Collector Hold-vs-Harvest evaluator.
func (m *mapMemory) estimateEnemyScores(
	state *arena.GameState,
	playerID int,
	ownHives []arena.Coords,
) map[int]float64 {
	out := make(map[int]float64, max(1, state.NumPlayers-1))
	if state == nil || state.NumPlayers <= 1 {
		return out
	}

	// Count alive fields adjacent to each known enemy player's hives.
	hiveAdjByPlayer := make(map[int]int, state.NumPlayers)
	unownedAdj := 0
	seenField := make(map[arena.Coords]bool)
	for eh := range m.enemyHives {
		owner := m.enemyHiveOwner[eh]
		for _, n := range eh.Neighbours() {
			if seenField[n] {
				continue
			}
			kh, ok := m.known[n]
			if !ok || kh.terrain != arena.TerrainField || kh.resources == 0 {
				continue
			}
			seenField[n] = true
			if owner >= 0 && owner != playerID {
				hiveAdjByPlayer[owner]++
			} else {
				unownedAdj++
			}
		}
	}

	ownAdj := 0
	seenOwn := make(map[arena.Coords]bool)
	for _, hv := range ownHives {
		for _, n := range hv.Neighbours() {
			if seenOwn[n] {
				continue
			}
			if kh, ok := m.known[n]; ok && kh.terrain == arena.TerrainField && kh.resources > 0 {
				seenOwn[n] = true
				ownAdj++
			}
		}
	}

	wallCountByPlayer := make(map[int]int)
	for _, owner := range m.observedEnemyWall {
		wallCountByPlayer[owner]++
	}

	interval := float64(state.Rules.RegrowInterval)
	if interval <= 0 {
		interval = 40.0
	}
	ourScore := float64(state.PlayerFlowers(playerID))
	regrowCyclesElapsed := float64(state.Turn) / interval

	for p := range state.NumPlayers {
		if p == playerID {
			continue
		}
		adjF := hiveAdjByPlayer[p]
		if adjF == 0 && unownedAdj > 0 {
			adjF = unownedAdj / max(1, state.NumPlayers-1)
		}
		extraHives := max(0, m.enemyPeakHives[p]-1)
		extraBees := max(0, m.observedEnemyBees[p]-3)
		spent := float64(extraHives)*float64(state.Rules.HiveCost) +
			float64(extraBees)*float64(state.Rules.BeeCost) +
			float64(wallCountByPlayer[p])*float64(state.Rules.WallCost)

		// Direct observation lower bound: observed deposits minus estimated non-base spend, floored >= 0.
		obsNet := max(0.0, float64(m.enemyDepositsEst[p])-spent*0.25)

		// Infrastructure-scaled estimate: enemies with more hive-adjacent fields and bees earn
		// proportionally more per regrowth cycle. Never assume an active opponent with unseen
		// remote-field income is far below our score unless we visibly dominate total bees.
		scale := 1.0
		if ownAdj > 0 && adjF > 0 {
			scale = float64(adjF) / float64(ownAdj)
			if scale < 0.85 {
				scale = 0.85
			} else if scale > 2.2 {
				scale = 2.2
			}
		}
		passiveAccum := float64(adjF) * max(0.0, regrowCyclesElapsed-3.5) * 0.85
		baseline := ourScore * 0.90 * scale
		if state.NumPlayers == 2 && m.observedEnemyBees[p] > 0 {
			// If we have seen substantial enemy bee count, assume they have been harvesting actively.
			baseline = max(baseline, ourScore*0.95)
		}
		est := max(obsNet, max(baseline, passiveAccum))
		out[p] = est
	}
	return out
}
func (m *mapMemory) recordOwnTurnPlans(state *arena.GameState, playerID int, orders []*arena.Order, ownHives []arena.Coords) {
	if m == nil || state == nil {
		return
	}
	planByPos := make(map[arena.Coords]ownTurnPlan, len(orders))
	for _, o := range orders {
		if o == nil || o.Player != playerID {
			continue
		}
		if o.Type != arena.OrderMove && o.Type != arena.OrderForage {
			continue
		}
		h := state.Hexes[o.Coords]
		if h == nil || h.Entity == nil || h.Entity.Player != playerID || h.Entity.Type != arena.EntityBee {
			continue
		}
		dest := o.Coords
		if o.Type == arena.OrderMove {
			dest = o.Coords.Neighbour(o.Direction)
		}
		planByPos[o.Coords] = ownTurnPlan{
			pos:       o.Coords,
			dest:      dest,
			orderType: o.Type,
			hadFlower: h.Entity.HasFlower,
			adjOwnHv:  isAdjacentToCoords(o.Coords, ownHives),
		}
	}
	// Also capture stationary non-hive-adjacent carriers so steals on idle/blocked carriers are observed.
	for pos, h := range state.Hexes {
		if h == nil || h.Entity == nil || h.Entity.Player != playerID || h.Entity.Type != arena.EntityBee || !h.Entity.HasFlower {
			continue
		}
		if _, exists := planByPos[pos]; exists {
			continue
		}
		planByPos[pos] = ownTurnPlan{
			pos:       pos,
			dest:      pos,
			orderType: "",
			hadFlower: true,
			adjOwnHv:  isAdjacentToCoords(pos, ownHives),
		}
	}
	plans := make([]ownTurnPlan, 0, len(planByPos))
	for _, pl := range planByPos {
		plans = append(plans, pl)
	}
	slices.SortFunc(plans, func(a, b ownTurnPlan) int { return compareCoords(a.pos, b.pos) })
	m.prevOwnPlans = plans
}

// summarizeOpponents computes live behavioral archetype metrics per opponent strictly from
// FOV observations (aggression rate, expansion rate, bee growth rate) with zero hardcoded names.
func (m *mapMemory) summarizeOpponents(state *arena.GameState, playerID int) lobbyIntel {
	intel := lobbyIntel{
		perOpp:         make(map[int]opponentProfile, max(1, state.NumPlayers-1)),
		fastExpanderID: -1,
	}
	if m == nil || state == nil || state.NumPlayers <= 1 {
		return intel
	}
	turn := float64(max(uint(1), state.Turn))
	observedAny := false
	allPassive := state.Turn >= 140
	bestExpHives := 0

	for p := range state.NumPlayers {
		if p == playerID {
			continue
		}
		peakBees := m.observedEnemyBees[p]
		lastBees := m.enemyLastBeeCount[p]
		peakHives := m.enemyPeakHives[p]
		if peakHives == 0 {
			peakHives = 1
		}
		beeTurns := m.enemyObservedBeeTurns[p]
		stuns := m.enemyStunsOnUs[p]
		steals := m.enemyStealsOnUs[p]
		contacts := m.enemyHarassContacts[p]
		firstH2 := m.enemyFirstHive2Turn[p]

		denom := max(12.0, float64(beeTurns))
		aggr := (1.2*float64(stuns) + 2.2*float64(steals) + 0.12*float64(contacts)) / denom
		beeGrowth := float64(max(0, peakBees-3)) / max(1.0, turn/40.0)
		expRate := float64(max(0, peakHives-1)) / max(1.0, turn/60.0)

		isStunAggro := (stuns+steals >= 5 && aggr >= 0.22) || (beeTurns >= 45 && aggr >= 0.25)
		isEarlyRush := (state.Turn <= 100 && (stuns+steals >= 3 || contacts >= 8)) ||
			(state.Turn <= 160 && stuns+steals >= 4 && aggr >= 0.18)
		isSwarmBoomer := (state.Turn >= 60 && peakBees >= 14 && beeGrowth >= 3.8) ||
			(state.Turn >= 110 && peakBees >= 22 && beeGrowth >= 3.2) ||
			peakBees >= 30
		isFastExpander := (peakHives >= 2 && firstH2 > 0 && firstH2 <= 48) ||
			(state.Turn >= 75 && state.Turn <= 125 && peakHives >= 3) ||
			(state.Turn >= 110 && peakHives >= 5)
		isPassiveLean := state.Turn >= 150 && peakBees > 0 && peakBees <= 10 && peakHives <= 2 && aggr < 0.05

		prof := opponentProfile{
			playerID:       p,
			peakBees:       peakBees,
			lastBees:       lastBees,
			peakHives:      peakHives,
			firstHive2Turn: firstH2,
			beeTurns:       beeTurns,
			stunsOnUs:      stuns,
			stealsOnUs:     steals,
			harassContacts: contacts,
			aggressionRate: aggr,
			beeGrowthRate:  beeGrowth,
			expansionRate:  expRate,
			isStunAggro:    isStunAggro,
			isEarlyRush:    isEarlyRush,
			isSwarmBoomer:  isSwarmBoomer,
			isFastExpander: isFastExpander,
			isPassiveLean:  isPassiveLean,
		}
		intel.perOpp[p] = prof

		if peakBees > 0 || beeTurns > 0 {
			observedAny = true
			if !isPassiveLean {
				allPassive = false
			}
		} else {
			allPassive = false
		}
		if isSwarmBoomer {
			intel.hasSwarmBoomer = true
		}
		if isStunAggro {
			intel.hasStunAggro = true
		}
		if isEarlyRush {
			intel.hasEarlyRush = true
		}
		if isFastExpander {
			intel.hasFastExpander = true
			if peakHives > bestExpHives || (peakHives == bestExpHives && (intel.fastExpanderID < 0 || p < intel.fastExpanderID)) {
				bestExpHives = peakHives
				intel.fastExpanderID = p
			}
		}
		if aggr > intel.maxAggressionRate {
			intel.maxAggressionRate = aggr
		}
		if beeGrowth > intel.maxBeeGrowthRate {
			intel.maxBeeGrowthRate = beeGrowth
		}
		if peakHives > intel.maxOppHives {
			intel.maxOppHives = peakHives
		}
		if peakBees > intel.maxOppBees {
			intel.maxOppBees = peakBees
		}
	}
	intel.allPassiveLean = observedAny && allPassive
	return intel
}
