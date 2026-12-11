package bot

import (
	"cmp"
	"math"
	"slices"

	"NPC/internal/arena"
)

type beeRole uint8

const (
	roleNone beeRole = iota
	roleHiveHarvester
	roleHiveHarvesterRecruit
	roleCollector
	roleCourier
	roleEnemyBlocker
	roleBodyguard
	roleHarasser
)

type relayPlan struct {
	collectorPos arena.Coords
	harvestNow   bool
	couriers     []arena.Coords // empty adjacent bees executing Phase C relay-take ATTACK
	escortStuns  []scoredOrder  // adjacent bees executing Phase B stun ATTACK on enemy next to collector
}

// roleState holds the per-turn role assignments and pre-classified actions produced by
// the v2.0.0 Role Assignment & Endgame State Machine.
type roleState struct {
	roleByBee          map[arena.Coords]beeRole
	goalByBee          map[arena.Coords]arena.Coords
	lockedStationary   map[arena.Coords]bool
	harvesterDeposits  []*arena.Order // threatened deposits go in urgentDeposits, safe in safeDeposits
	harvesterThreatDep []*arena.Order
	harvesterHarvests  []*arena.Order // placed at the VERY END of Phase C
	phaseBStuns        []scoredOrder  // urgent crowd control stuns (strictly Phase B)
	idleHarassStuns    []scoredOrder  // low-priority idle stationary pokes (tail after Phase C)
	phaseCSteals       []scoredOrder  // opportunistic steals (strictly Phase C)
	relayPlans         []relayPlan    // Phase C1 collector harvest -> Phase C2 courier relay-take
	winningPassiveRace bool
	isDryMap           bool
	isEndgame          bool
	ourProjected       float64
	bestEnemyProjected float64
	dominantOpp        int
	ourRank            int
	comfortableTop2    bool
}

func newRoleState(numBees int) *roleState {
	return &roleState{
		roleByBee:        make(map[arena.Coords]beeRole, numBees),
		goalByBee:        make(map[arena.Coords]arena.Coords, numBees),
		lockedStationary: make(map[arena.Coords]bool, numBees),
		dominantOpp:      -1,
	}
}

// computeRoleState executes the deterministic v2.0.0 role assignment and endgame state machine:
//  1. Stationary Hive Harvesters (never move once on an alive hive-adjacent FIELD)
//  2. Score-based passive race projection (our Hive Harvesters vs enemy Hive Harvesters)
//  3. Remote Patch Collectors (never move once locked; HOLD when winning passive race,
//     or activate 1..3 patches with 2+ couriers + Phase B stun + Phase C same-turn relay)
//  4. Enemy Hive Denial Blockers (occupy tiles on/next to enemy hive flower patches)
//  5. Bodyguard Ring around our stationary Hive Harvesters
//  6. Endgame Harassers (steal, delay, and body-block enemy deliveries)
func (b *Bot) computeRoleState(
	state *arena.GameState,
	playerID int,
	ownBees []beeInfo,
	ownHives []arena.Coords,
	enemyBees []enemyBeeInfo,
	enemyHives []arena.Coords,
	knownFields []arena.Coords,
	frontiers []arena.Coords,
	distToDeposit map[arena.Coords]int,
	staticBlocked map[arena.Coords]bool,
	occupied map[arena.Coords]bool,
	targetHives int,
	remTurns uint,
	stunChance float64,
	pol botPolicy,
) *roleState {
	rs := newRoleState(len(ownBees))
	if state == nil || len(ownBees) == 0 {
		return rs
	}

	if b.lockedHarvesters == nil {
		b.lockedHarvesters = make(map[arena.Coords]bool, 32)
	}
	if b.lockedCollectors == nil {
		b.lockedCollectors = make(map[arena.Coords]bool, 32)
	}
	if b.activeCollectors == nil {
		b.activeCollectors = make(map[arena.Coords]bool, 8)
	}

	ownBeeMap := make(map[arena.Coords]beeInfo, len(ownBees))
	for _, bee := range ownBees {
		ownBeeMap[bee.pos] = bee
	}
	enemyBeeMap := make(map[arena.Coords]enemyBeeInfo, len(enemyBees))
	for _, eb := range enemyBees {
		enemyBeeMap[eb.pos] = eb
	}

	// Classify alive hive-adjacent fields vs remote fields (both alive and dried-out).
	hiveAdjFieldSet := make(map[arena.Coords]bool, len(ownHives)*6)
	var hiveAdjFields []arena.Coords
	var remoteAliveFields []arena.Coords
	richRemoteFields := 0
	openRichHiveAdj := 0

	// Exclude enemy-hive-adjacent fields AND distant far-map fields belonging to other players
	// (critical in 5P/6P where 20-40 remote fields across the map previously inflated minMobileBees
	// and unlocked our own stationary Hive Harvesters, leaving 40-50% of our hive-adjacent slots empty!).
	openRichRemote := 0
	localRemoteRadius := pol.localRemoteRadius
	if localRemoteRadius <= 0 {
		localRemoteRadius = 10
	}
	for _, f := range knownFields {
		kh, ok := b.mem.known[f]
		if !ok || kh.terrain != arena.TerrainField || kh.resources == 0 {
			continue
		}
		if isAdjacentToCoords(f, ownHives) {
			if !hiveAdjFieldSet[f] {
				hiveAdjFieldSet[f] = true
				hiveAdjFields = append(hiveAdjFields, f)
				if kh.resources >= 2 && !occupied[f] {
					openRichHiveAdj++
				}
			}
		} else {
			remoteAliveFields = append(remoteAliveFields, f)
			if kh.resources >= 2 {
				richRemoteFields++
				if !isAdjacentToCoords(f, enemyHives) {
					dDep := lookupDist(distToDeposit, f)
					if dDep >= infDist && len(ownHives) > 0 {
						dDep = max(0, nearestDistance(f, ownHives)-1)
					}
					onOurSide := len(enemyHives) == 0 || len(ownHives) == 0 ||
						nearestDistance(f, ownHives) <= nearestDistance(f, enemyHives)+2
					if dDep <= localRemoteRadius && (!pol.isCrowded5P6P || onOurSide || dDep <= 6) {
						openRichRemote++
					}
				}
			}
		}
	}
	totalKnownRemoteFields := 0
	deadRemoteFields := 0
	for pos, kh := range b.mem.known {
		if kh.terrain == arena.TerrainField && !isAdjacentToCoords(pos, ownHives) {
			totalKnownRemoteFields++
			if kh.resources == 0 {
				deadRemoteFields++
			}
		}
	}
	slices.SortFunc(hiveAdjFields, compareCoords)
	slices.SortFunc(remoteAliveFields, compareCoords)

	// "Dry map": most remote flower patches are genuinely dried out (dead=0) OR only a small
	// number of remote patches remain alive that our spare bees can actually lock/control.
	// Never falsely mark a map with 15+ alive regrowing remote fields as "dry" just because
	// they sit at 1-flower between regrowth ticks — otherwise our mobile bees freeze while
	// opponents harvest all remaining unoccupied remote fields!
	mapWellKnown := b.mem.seedVerified || len(frontiers) <= 6 || totalKnownRemoteFields >= 8
	spareBeyondHiveAdj := max(0, len(ownBees)-len(hiveAdjFields))
	mostlyDeadRemote := totalKnownRemoteFields >= 4 && deadRemoteFields*2 >= totalKnownRemoteFields && richRemoteFields <= 3
	manageableRemote := (b.mem.seedVerified || len(frontiers) == 0) &&
		len(remoteAliveFields) <= max(4, spareBeyondHiveAdj) && richRemoteFields <= 2 && state.Turn >= 180
	rs.isDryMap = state.NumPlayers > 1 && len(ownBees) >= 4 && mapWellKnown && state.Turn >= 60 &&
		(mostlyDeadRemote || manageableRemote || (remTurns <= 240 && richRemoteFields <= 2 && len(remoteAliveFields) <= max(6, spareBeyondHiveAdj+2)))

	maxTurns := state.Rules.MaxTurns
	if maxTurns == 0 {
		maxTurns = 1000
	}
	endgameWindow := min(uint(250), maxTurns/4)
	rs.isEndgame = state.NumPlayers > 1 && state.Turn >= 60 &&
		(remTurns <= endgameWindow || (rs.isDryMap && state.Turn >= max(uint(180), maxTurns/5)))

	// -------------------------------------------------------------------------
	// 1. Refresh & Lock Stationary Hive Harvesters (never move while alive!).
	// -------------------------------------------------------------------------
	prevLockedHarv := make(map[arena.Coords]bool, len(b.lockedHarvesters))
	for pos := range b.lockedHarvesters {
		if _, hasOwn := ownBeeMap[pos]; !hasOwn || !hiveAdjFieldSet[pos] {
			delete(b.lockedHarvesters, pos)
			continue
		}
		prevLockedHarv[pos] = true
	}
	// Promote any locked collector that is now adjacent to a newly built own hive.
	for pos := range b.lockedCollectors {
		if _, hasOwn := ownBeeMap[pos]; !hasOwn {
			delete(b.lockedCollectors, pos)
			continue
		}
		if hiveAdjFieldSet[pos] {
			delete(b.lockedCollectors, pos)
			b.lockedHarvesters[pos] = true
			continue
		}
		kh, ok := b.mem.known[pos]
		if !ok || kh.terrain != arena.TerrainField || kh.resources == 0 {
			delete(b.lockedCollectors, pos)
		}
	}

	// Keep enough mobile bees during early/mid rich-field booms so locking passive 1-flower Hive
	// Harvesters NEVER starves early foraging, bee spawning, or hive expansion — while strictly
	// locking 100% of our hive-adjacent ranches once local rich fields drain (fixing v2.1.0's 6P
	// mid/late hive-adjacent abandonment where 1-flower remote fields kept minMobileBees elevated!).
	minMobileBees := 0
	unlockCutoffTurn := uint(210)
	if state.NumPlayers >= 6 {
		unlockCutoffTurn = 175
	} else if state.NumPlayers == 5 {
		unlockCutoffTurn = 200
	} else if pol.is3P4P {
		unlockCutoffTurn = 200
	}
	if state.NumPlayers > 1 && !rs.isDryMap && state.Turn < unlockCutoffTurn {
		switch {
		case pol.isCrowded5P6P:
			// Crowded 5P/6P: harvest local rich 8-flower patches vigorously during early boom,
			// then immediately staff 100% of zero-travel hive-adjacent ranches once rich fields drain!
			switch {
			case openRichRemote >= 10:
				minMobileBees = min(len(ownBees)-1, max(7, (len(ownBees)*2)/3))
			case openRichRemote >= 5:
				minMobileBees = min(len(ownBees)-2, max(5, len(ownBees)/2))
			case openRichRemote >= 3:
				minMobileBees = min(4, max(2, len(ownBees)/3))
			}
		case pol.is3P4P:
			switch {
			case openRichRemote >= 10:
				minMobileBees = max(9, (len(ownBees)*3)/4)
				if len(ownBees) < 16 {
					minMobileBees = max(minMobileBees, len(ownBees)-1)
				}
			case openRichRemote >= 5:
				minMobileBees = max(7, (len(ownBees)*2)/3)
				if len(ownBees) < 18 {
					minMobileBees = max(minMobileBees, len(ownBees)-2)
				}
			case openRichRemote >= 3:
				minMobileBees = max(5, len(ownBees)/2)
			case len(ownHives) < targetHives && state.Turn < 200 && openRichRemote >= 1:
				minMobileBees = max(4, len(ownBees)/3)
			}
		default: // 2P zero-sum duel: strong early mobility to boom rapidly and contest mid-map!
			switch {
			case openRichRemote >= 10:
				minMobileBees = max(10, (len(ownBees)*3)/4)
				if len(ownBees) < 16 {
					minMobileBees = max(minMobileBees, len(ownBees)-1)
				}
			case openRichRemote >= 5:
				minMobileBees = max(8, (len(ownBees)*2)/3)
				if len(ownBees) < 18 {
					minMobileBees = max(minMobileBees, len(ownBees)-2)
				}
			case openRichRemote >= 3:
				minMobileBees = max(6, len(ownBees)/2)
				if state.Turn < 200 && len(ownBees) < 16 {
					minMobileBees = max(minMobileBees, (len(ownBees)*2)/3)
				}
			case len(ownHives) < targetHives && state.Turn < 220 && openRichRemote >= 1:
				minMobileBees = max(4, len(ownBees)/3)
			}
		}
		// On large 2P/3P/4P maps with plenty of open rich remote fields still alive, keep enough
		// mobile bees to harvest them; once 3+ hives unlock >= 8 adjacent ranch fields, cap mobile
		// demand so zero-travel hive ranches lock promptly instead of stalling HAO@T300!
		if !pol.isCrowded5P6P && openRichRemote >= 3 && len(remoteAliveFields) >= 18 && len(ownBees) >= 14 {
			wantRemoteMobile := min(len(ownBees)/2, max(6, len(remoteAliveFields)/3))
			if len(ownHives) >= 3 && len(hiveAdjFields) >= 8 && len(ownBees) >= 16 {
				wantRemoteMobile = min((len(ownBees)*2)/5, max(5, len(remoteAliveFields)/4))
			}
			if wantRemoteMobile > minMobileBees {
				minMobileBees = wantRemoteMobile
			}
		}
	} else if state.NumPlayers <= 1 && openRichRemote >= 2 {
		minMobileBees = max(1, len(ownBees)/2)
	}

	hiveTicks := fieldRemainingRegrowthTicks(state, 0, 0)
	turnsUntilRegrow := turnsUntilNextRegrow(state)

	// Helper: for an ALREADY-locked stationary Hive Harvester, enemies cannot step onto pos
	// before the final regrowth tick, so wait for T960 regrowth instead of self-killing at T921!
	harvesterShouldForage := func(pos arena.Coords, res uint, alreadyLocked bool) bool {
		if res == 0 || !canCompleteHarvestCycle(state, 0, 0) {
			return false
		}
		if alreadyLocked && res == 1 && hiveTicks >= 1 {
			return false
		}
		return harvestableAmount(state, b.mem, pos, res, 0, hiveTicks, ownHives, enemyBees, enemyHives, pol) > 0
	}

	// Unlock passive idle 1-flower hive-adjacent campers ONLY during early expansion (Turn < unlockCutoffTurn)
	// when local rich remote fields are open and mobile workforce falls below minMobileBees.
	// NEVER unlock a harvester that is actively carrying, harvesting (res >= 2 / harvNow), within
	// 5 turns of regrowth, or threatened by an enemy bee within hiveDefenseRadius!
	guardRad := pol.hiveDefenseRadius
	if guardRad < 3 {
		guardRad = 3
	}
	if state.NumPlayers > 1 && !rs.isDryMap && state.Turn < unlockCutoffTurn && openRichRemote >= 3 && len(b.lockedHarvesters)+minMobileBees > len(ownBees) {
		var releasable []arena.Coords
		for pos := range b.lockedHarvesters {
			bee := ownBeeMap[pos]
			if bee.hasFlower {
				continue
			}
			res := b.mem.known[pos].resources
			if h := state.Hexes[pos]; h != nil {
				res = h.Resources
			}
			harvNow := harvesterShouldForage(pos, res, prevLockedHarv[pos])
			if res >= 2 || harvNow || turnsUntilRegrow <= 5 || enemyBeeNear(pos, enemyBees, guardRad) {
				continue
			}
			releasable = append(releasable, pos)
		}
		slices.SortFunc(releasable, func(a, c arena.Coords) int {
			if len(enemyHives) > 0 {
				da, dc := nearestDistance(a, enemyHives), nearestDistance(c, enemyHives)
				if da != dc {
					// Release safest home-side idle campers first (farthest from enemy hives).
					return cmp.Compare(dc, da)
				}
			}
			return compareCoords(a, c)
		})
		for _, pos := range releasable {
			if len(b.lockedHarvesters)+minMobileBees <= len(ownBees) {
				break
			}
			delete(b.lockedHarvesters, pos)
		}
	}

	// Lock bees standing on alive hive-adjacent FIELDs:
	//  - Actively harvesting / depositing bees (res >= 2, carrying, or harvNow) ALWAYS lock into
	//    Phase C4 for zero-travel 0.5 fl/turn income and full steal immunity.
	//  - Passive 1-flower campers respect minMobileBees so bees release to harvest open remote
	//    patches and fuel bee spawning once their hive-adjacent patch hits 1 flower!
	for _, f := range hiveAdjFields {
		if b.lockedHarvesters[f] {
			continue
		}
		bee, hasBee := ownBeeMap[f]
		if !hasBee {
			continue
		}
		h := state.Hexes[f]
		res := b.mem.known[f].resources
		if h != nil {
			res = h.Resources
		}
		if state.NumPlayers <= 1 {
			if res >= 2 || bee.hasFlower || openRichRemote == 0 || hiveTicks == 0 {
				b.lockedHarvesters[f] = true
			}
			continue
		}
		harvNow := harvesterShouldForage(f, res, prevLockedHarv[f])
		if res >= 2 || bee.hasFlower || harvNow {
			b.lockedHarvesters[f] = true
			continue
		}
		urgentGuard := enemyBeeNear(f, enemyBees, 3) || turnsUntilRegrow <= 5
		// Never violate minMobileBees for an unthreatened passive 1-flower camper!
		if len(b.lockedHarvesters)+minMobileBees >= len(ownBees) {
			if !(enemyBeeNear(f, enemyBees, 2) && len(ownBees) >= 5 && len(b.lockedHarvesters) < len(ownBees)-3) {
				continue
			}
		}
		// 1-flower preserved seed next to our hive:
		// Don't lock onto a safe, non-imminent 1-flower seed while rich hive-adjacent fields sit
		// open OR while our bee count is still small (< 16) with rich remote patches wide open.
		if openRichHiveAdj > 0 && turnsUntilRegrow > 4 && len(b.lockedHarvesters)+openRichHiveAdj+minMobileBees >= len(ownBees) {
			continue
		}
		if !rs.isDryMap && !urgentGuard && openRichRemote >= 5 && len(ownBees) < 14 {
			continue
		}
		b.lockedHarvesters[f] = true
	}

	// Track which Phase B stun targets already have an attacker so we don't over-dogpile.
	phaseBTargetCount := make(map[arena.Coords]int)
	phaseCTargetCount := make(map[arena.Coords]int)

	// Precompute which locked Hive Harvesters are actively carrying or harvesting this turn
	// so bodyguards and neighbor harvesters prioritize protecting active harvesters.
	activeHarvThisTurn := make(map[arena.Coords]bool, len(b.lockedHarvesters))
	var lockedHarvList []arena.Coords
	for pos := range b.lockedHarvesters {
		lockedHarvList = append(lockedHarvList, pos)
		bee := ownBeeMap[pos]
		if bee.hasFlower {
			activeHarvThisTurn[pos] = true
			continue
		}
		h := state.Hexes[pos]
		if h != nil && h.Terrain == arena.TerrainField && harvesterShouldForage(pos, h.Resources, prevLockedHarv[pos]) {
			activeHarvThisTurn[pos] = true
		}
	}
	slices.SortFunc(lockedHarvList, compareCoords)

	// Emit actions for all locked stationary Hive Harvesters.
	// Note: carrying Hive Harvesters already had their deposit emitted in step 1A of Decide
	// (classified into threatened vs safe deposits), so we only lock them here and skip duplicate emission.
	for _, pos := range lockedHarvList {
		bee := ownBeeMap[pos]
		rs.roleByBee[pos] = roleHiveHarvester
		rs.lockedStationary[pos] = true

		if bee.hasFlower {
			continue
		}

		// Empty stationary Hive Harvester: harvest in Phase C when harvestableAmount > 0
		// (covers res >= 2, final endgame drain hiveTicks == 0, and final contested regrowth tick!).
		if activeHarvThisTurn[pos] {
			rs.harvesterHarvests = append(rs.harvesterHarvests, &arena.Order{
				Type:   arena.OrderForage,
				Player: playerID,
				Coords: pos,
			})
			continue
		}

		// Otherwise waiting on 1-flower seed for next regrow tick: NEVER move!
		// Opportunistically steal an adjacent carrying enemy in Phase C, or stun an enemy
		// threatening an adjacent active friendly unit (or free 2P harassment while camped).
		bestStealDir := arena.Direction("")
		bestStealVal := -1.0
		var bestStealPos arena.Coords
		for _, dir := range arena.AllDirections {
			n := pos.Neighbour(dir)
			eb, ok := enemyBeeMap[n]
			if !ok || !eb.hasFlower {
				continue
			}
			val := 120.0
			if isAdjacentToCoords(n, enemyHives) {
				val += 40.0
			}
			if val > bestStealVal {
				bestStealVal = val
				bestStealDir = dir
				bestStealPos = n
			}
		}
		if bestStealDir != "" {
			rs.phaseCSteals = append(rs.phaseCSteals, scoredOrder{
				order: &arena.Order{
					Type:      arena.OrderAttack,
					Player:    playerID,
					Coords:    pos,
					Direction: bestStealDir,
				},
				score: bestStealVal,
			})
			phaseCTargetCount[bestStealPos]++
			continue
		}

		// Protect neighboring carrying/actively-harvesting friendly units in Phase B, or
		// zero-cost stun an adjacent enemy when camped with nothing else to do in 2P.
		bestStunDir := arena.Direction("")
		bestStunScore := -1.0
		var bestStunTarget arena.Coords
		for _, dir := range arena.AllDirections {
			n := pos.Neighbour(dir)
			eb, ok := enemyBeeMap[n]
			if !ok || eb.hasFlower || phaseBTargetCount[n] >= 1 {
				continue
			}
			sc := -1.0
			if enemyThreatensFriendlyHarvesterOrCarrier(n, ownBees, activeHarvThisTurn, b.activeCollectors) {
				sc = 95.0
			} else if nh := state.Hexes[n]; nh != nil && nh.Terrain == arena.TerrainField && nh.Resources > 0 {
				sc = 55.0
			} else if pol.is2P {
				sc = 25.0
			}
			if sc > bestStunScore {
				bestStunScore = sc
				bestStunDir = dir
				bestStunTarget = n
			}
		}
		if bestStunDir != "" {
			so := scoredOrder{
				order: &arena.Order{
					Type:      arena.OrderAttack,
					Player:    playerID,
					Coords:    pos,
					Direction: bestStunDir,
				},
				score: bestStunScore,
			}
			// Keep urgent protective stuns (active harvesters/carriers/fields) in Phase B, and
			// defer low-priority idle pokes to the tail so they NEVER delay Phase C steals!
			if bestStunScore >= 50.0 {
				rs.phaseBStuns = append(rs.phaseBStuns, so)
			} else {
				rs.idleHarassStuns = append(rs.idleHarassStuns, so)
			}
			phaseBTargetCount[bestStunTarget]++
		}
	}

	// -------------------------------------------------------------------------
	// 2. Score-Based Passive Race Projection (Our Hive Harvesters vs Enemies).
	// -------------------------------------------------------------------------
	var oppProjByOwner map[int]float64
	rs.ourProjected, rs.bestEnemyProjected, rs.winningPassiveRace, oppProjByOwner = b.evaluatePassiveRace(
		state, playerID, ownBees, ownHives, enemyBees, enemyHives, hiveAdjFields, remoteAliveFields,
	)
	rs.dominantOpp, rs.ourRank, rs.comfortableTop2 = computeFFARankAndTarget(state.NumPlayers, rs.ourProjected, oppProjByOwner)

	// Helper: collect unassigned mobile empty bees.
	unassignedEmpty := func() []beeInfo {
		var out []beeInfo
		for _, bee := range ownBees {
			if bee.hasFlower {
				continue
			}
			if rs.roleByBee[bee.pos] != roleNone {
				continue
			}
			out = append(out, bee)
		}
		return out
	}

	// Recruit closest available mobile empty bees onto open alive hive-adjacent FIELD hexes.
	// CRITICAL: NEVER recruit a bee that is ALREADY standing on a hive-adjacent field or a rich
	// (res >= 2) harvestable field — doing so prevented harvesting in place and caused infinite
	// ping-pong oscillation between neighboring hive-adjacent fields!
	recruitedHarv := len(b.lockedHarvesters)
	for _, f := range hiveAdjFields {
		if occupied[f] {
			continue
		}
		kh := b.mem.known[f]
		isUrgentSeed := turnsUntilRegrow <= 6 || enemyBeeNear(f, enemyBees, 3)
		// Respect minMobileBees for 1-flower hive-adjacent seeds (only recruit early if urgent or dry).
		if kh.resources < 2 {
			if recruitedHarv+minMobileBees >= len(ownBees) {
				continue
			}
			if !rs.isDryMap && !isUrgentSeed && openRichRemote >= 5 && len(ownBees) < 14 {
				continue
			}
		}
		avail := unassignedEmpty()
		if len(avail) == 0 {
			break
		}
		bestIdx := -1
		bestDist := infDist
		for i, bee := range avail {
			// Never pull a bee already standing on another hive-adjacent field or rich field!
			if hiveAdjFieldSet[bee.pos] {
				continue
			}
			if bh := state.Hexes[bee.pos]; bh != nil && bh.Terrain == arena.TerrainField && bh.Resources >= 2 {
				continue
			}
			d := bee.pos.Distance(f)
			if d > 10 && !rs.isDryMap {
				continue
			}
			if bestIdx < 0 || d < bestDist || (d == bestDist && compareCoords(bee.pos, avail[bestIdx].pos) < 0) {
				bestIdx = i
				bestDist = d
			}
		}
		if bestIdx >= 0 {
			chosen := avail[bestIdx]
			rs.roleByBee[chosen.pos] = roleHiveHarvesterRecruit
			rs.goalByBee[chosen.pos] = f
			recruitedHarv++
		}
	}

	// -------------------------------------------------------------------------
	// 3. Remote Patch Collectors (Hold vs. Tactical Relay Harvesting).
	// -------------------------------------------------------------------------
	if state.NumPlayers > 1 {
		// Lock any unassigned empty bee currently standing on an alive remote patch when map is dry!
		// CRITICAL: When we are BEHIND in the passive race (!rs.winningPassiveRace), NEVER lock so many
		// Collectors that we have fewer than 2 spare bees left to act as couriers! (Each active Collector
		// patch needs 2+ couriers to relay flowers; if total spare bees < 3, let mobile bees forage freely.)
		if rs.isDryMap {
			for _, bee := range unassignedEmpty() {
				if b.lockedCollectors[bee.pos] {
					continue
				}
				h := state.Hexes[bee.pos]
				if h == nil || h.Terrain != arena.TerrainField || h.Resources == 0 {
					continue
				}
				if hiveAdjFieldSet[bee.pos] {
					continue
				}
				// Fields directly adjacent to enemy hives are handled as Enemy Blockers (which also hold!).
				if isAdjacentToCoords(bee.pos, enemyHives) {
					continue
				}
				if !rs.winningPassiveRace {
					// Count remaining unassigned bees AFTER locking this bee as a Collector.
					remAfterLock := len(unassignedEmpty()) - 1
					neededCouriers := max(2, (len(b.lockedCollectors)+1)*2)
					if remAfterLock < neededCouriers {
						continue
					}
				}
				b.lockedCollectors[bee.pos] = true
			}
		}

		// Endgame final-drain unlock (T960-T1000): once no future regrowth tick can be banked
		// from a locked Collector's remote patch and no adjacent courier is present to relay it,
		// unlock the Collector in the last window so it harvests and walks the flower home before T1000!
		if remTurns <= 45 {
			for pos := range b.lockedCollectors {
				depDist := lookupDist(distToDeposit, pos)
				if depDist >= infDist || fieldRemainingRegrowthTicks(state, 0, depDist) > 0 {
					continue
				}
				if !canCompleteHarvestCycle(state, 0, depDist) {
					continue
				}
				hasAdjCourier := false
				for _, n := range pos.Neighbours() {
					if nb, ok := ownBeeMap[n]; ok && !nb.hasFlower && rs.roleByBee[n] == roleNone {
						hasAdjCourier = true
						break
					}
				}
				if !hasAdjCourier && remTurns <= uint(depDist+6) {
					delete(b.lockedCollectors, pos)
				}
			}
		}

		// Mark all locked Collectors as stationary (never move from their patch while alive!).
		var lockedColList []arena.Coords
		for pos := range b.lockedCollectors {
			if _, ok := ownBeeMap[pos]; !ok {
				delete(b.lockedCollectors, pos)
				continue
			}
			rs.roleByBee[pos] = roleCollector
			rs.lockedStationary[pos] = true
			lockedColList = append(lockedColList, pos)
		}
		slices.SortFunc(lockedColList, compareCoords)

		// Decide Hold vs. Tactical Harvest for locked Collectors.
		// In the final drain wave (remTurns <= 45, fieldRemainingRegrowthTicks == 0), ALWAYS harvest
		// and convert remote flowers into banked score instead of holding them until GameOver!
		finalDrainActive := remTurns <= 45 && fieldRemainingRegrowthTicks(state, 0, 0) == 0
		if (rs.winningPassiveRace && !finalDrainActive) || len(lockedColList) == 0 {
			clear(b.activeCollectors)
			// Even while holding, if a locked Collector is already carrying a flower from a prior
			// relay turn, let any adjacent empty friendly bee relieve it in Phase C!
			for _, cPos := range lockedColList {
				if !ownBeeMap[cPos].hasFlower {
					continue
				}
				var plan relayPlan
				plan.collectorPos = cPos
				for _, n := range cPos.Neighbours() {
					if nb, ok := ownBeeMap[n]; ok && !nb.hasFlower && rs.roleByBee[n] == roleNone {
						rs.roleByBee[n] = roleCourier
						rs.lockedStationary[n] = true
						plan.couriers = append(plan.couriers, n)
						if len(plan.couriers) >= 2 {
							break
						}
					}
				}
				if len(plan.couriers) > 0 {
					rs.relayPlans = append(rs.relayPlans, plan)
				}
			}
		} else {
			// Count mobile spare bees available for courier/escort relay support.
			availForRelay := unassignedEmpty()
			// Reserve 1-2 bees for enemy blockers / bodyguards if we have plenty; always allow at least 1 active patch when >= 2 spare bees!
			maxActive := 0
			if len(availForRelay) >= 2 {
				maxActive = min(3, len(availForRelay)/2)
				if len(availForRelay) >= 10 {
					maxActive = min(4, len(availForRelay)/3)
				}
			}

			type colCand struct {
				pos   arena.Coords
				score float64
			}
			var cands []colCand
			for _, cPos := range lockedColList {
				cBee := ownBeeMap[cPos]
				h := state.Hexes[cPos]
				res := b.mem.known[cPos].resources
				if h != nil {
					res = h.Resources
				}
				depDist := lookupDist(distToDeposit, cPos)
				if depDist >= infDist {
					continue
				}
				fTicks := fieldRemainingRegrowthTicks(state, 0, depDist)
				canHarv := cBee.hasFlower || (res >= 2 && canCompleteHarvestCycle(state, 0, depDist)) ||
					(fTicks == 0 && res >= 1 && canCompleteHarvestCycle(state, 0, depDist))
				if !canHarv {
					continue
				}

				adjReady := 0
				for _, n := range cPos.Neighbours() {
					if nb, ok := ownBeeMap[n]; ok && !nb.hasFlower && rs.roleByBee[n] == roleNone {
						adjReady++
					}
				}
				sc := 100.0/float64(depDist+2) + float64(min(res, 8))*6.0 + float64(adjReady)*10.0
				if cBee.hasFlower {
					sc += 35.0
				}
				if b.activeCollectors[cPos] {
					sc += 15.0
				}
				if enemyBeeNear(cPos, enemyBees, 2) {
					sc -= 8.0
				}
				cands = append(cands, colCand{pos: cPos, score: sc})
			}

			slices.SortFunc(cands, func(a, b colCand) int {
				if c := cmp.Compare(b.score, a.score); c != 0 {
					return c
				}
				return compareCoords(a.pos, b.pos)
			})

			nextActive := make(map[arena.Coords]bool, maxActive)
			for i := 0; i < len(cands) && i < maxActive; i++ {
				nextActive[cands[i].pos] = true
			}
			b.activeCollectors = nextActive

			// Execute tactical support for each active Collector patch:
			//  1. Position 2+ support/courier bees adjacent to the active Collector.
			//  2. Phase B: Stun enemy bees adjacent to the active Collector BEFORE pickup.
			//  3. Phase C1: Collector harvests (FORAGE) if empty & >= 2 ready couriers.
			//  4. Phase C2: Ready adjacent couriers execute ATTACK toward Collector to relay flower!
			for i := 0; i < len(cands) && i < maxActive; i++ {
				cPos := cands[i].pos
				cBee := ownBeeMap[cPos]
				depDist := lookupDist(distToDeposit, cPos)

				// Find enemy bees adjacent to this Collector.
				var adjEnemies []arena.Coords
				for _, n := range cPos.Neighbours() {
					if _, isEnemy := enemyBeeMap[n]; isEnemy {
						adjEnemies = append(adjEnemies, n)
					}
				}

				// Find all unassigned empty own bees currently adjacent to cPos (potential couriers/escorts).
				var adjFriendly []arena.Coords
				for _, n := range cPos.Neighbours() {
					if nb, ok := ownBeeMap[n]; ok && !nb.hasFlower && rs.roleByBee[n] == roleNone {
						adjFriendly = append(adjFriendly, n)
					}
				}
				slices.SortFunc(adjFriendly, compareCoords)

				// Assign Phase B escorts to stun enemies adjacent to this Collector!
				// Prefer non-adjacent-to-cPos bees that are adjacent to adjEnemies first, so
				// adjFriendly stays free as couriers!
				var plan relayPlan
				plan.collectorPos = cPos
				usedForEscort := make(map[arena.Coords]bool)

				for _, ePos := range adjEnemies {
					if phaseBTargetCount[ePos] >= 1 {
						continue
					}
					// First look for an unassigned empty bee adjacent to ePos that is NOT one of cPos's couriers.
					escortFound := false
					for _, bee := range ownBees {
						if bee.hasFlower || rs.roleByBee[bee.pos] != roleNone || usedForEscort[bee.pos] {
							continue
						}
						if bee.pos.Distance(ePos) != 1 || bee.pos.Distance(cPos) == 1 {
							continue
						}
						dir := directionBetween(bee.pos, ePos)
						if dir == "" {
							continue
						}
						rs.roleByBee[bee.pos] = roleCourier
						rs.lockedStationary[bee.pos] = true
						usedForEscort[bee.pos] = true
						so := scoredOrder{
							order: &arena.Order{
								Type:      arena.OrderAttack,
								Player:    playerID,
								Coords:    bee.pos,
								Direction: dir,
							},
							score: 140.0,
						}
						rs.phaseBStuns = append(rs.phaseBStuns, so)
						plan.escortStuns = append(plan.escortStuns, so)
						phaseBTargetCount[ePos]++
						escortFound = true
						break
					}
					// Fallback: if we have >= 3 adjacent friendly bees around cPos, use one as Phase B escort!
					if !escortFound && len(adjFriendly) >= 3 {
						for _, fPos := range adjFriendly {
							if usedForEscort[fPos] || fPos.Distance(ePos) != 1 {
								continue
							}
							dir := directionBetween(fPos, ePos)
							if dir == "" {
								continue
							}
							rs.roleByBee[fPos] = roleCourier
							rs.lockedStationary[fPos] = true
							usedForEscort[fPos] = true
							so := scoredOrder{
								order: &arena.Order{
									Type:      arena.OrderAttack,
									Player:    playerID,
									Coords:    fPos,
									Direction: dir,
								},
								score: 135.0,
							}
							rs.phaseBStuns = append(rs.phaseBStuns, so)
							plan.escortStuns = append(plan.escortStuns, so)
							phaseBTargetCount[ePos]++
							break
						}
					}
				}

				// Remaining adjacent empty bees act as couriers.
				var readyCouriers []arena.Coords
				for _, fPos := range adjFriendly {
					if !usedForEscort[fPos] && rs.roleByBee[fPos] == roleNone {
						readyCouriers = append(readyCouriers, fPos)
					}
				}

				// Determine whether to harvest & relay this turn!
				// Require >= 2 couriers adjacent (or >= 1 in final endgame crunch with no adjacent enemy).
				minCouriersToFire := 2
				if len(adjEnemies) == 0 && remTurns <= uint(depDist+6) {
					minCouriersToFire = 1
				}
				if cBee.hasFlower && len(readyCouriers) >= 1 {
					// Collector already carries a flower -> couriers take it immediately in Phase C!
					useN := min(3, len(readyCouriers))
					for k := 0; k < useN; k++ {
						cp := readyCouriers[k]
						rs.roleByBee[cp] = roleCourier
						rs.lockedStationary[cp] = true
						plan.couriers = append(plan.couriers, cp)
					}
					rs.relayPlans = append(rs.relayPlans, plan)
				} else if !cBee.hasFlower && len(readyCouriers) >= minCouriersToFire {
					h := state.Hexes[cPos]
					res := uint(0)
					if h != nil && h.Terrain == arena.TerrainField {
						res = h.Resources
					}
					fTicks := fieldRemainingRegrowthTicks(state, 0, depDist)
					if res > 0 && (res >= 2 || fTicks == 0) && canCompleteHarvestCycle(state, 0, depDist) {
						plan.harvestNow = true
						useN := min(3, len(readyCouriers))
						for k := 0; k < useN; k++ {
							cp := readyCouriers[k]
							rs.roleByBee[cp] = roleCourier
							rs.lockedStationary[cp] = true
							plan.couriers = append(plan.couriers, cp)
						}
						rs.relayPlans = append(rs.relayPlans, plan)
					}
				} else if len(readyCouriers) > 0 {
					// Keep existing ready courier(s) staged adjacent while 2nd courier arrives!
					for _, cp := range readyCouriers {
						rs.roleByBee[cp] = roleCourier
						rs.lockedStationary[cp] = true
					}
				}

				// Dispatch additional courier bees if fewer than wantCouriers are adjacent.
				wantCouriers := 2
				if len(adjEnemies) > 0 {
					wantCouriers = 3
				}
				needCouriers := wantCouriers - len(readyCouriers)
				if needCouriers > 0 {
					var openAdj []arena.Coords
					for _, n := range cPos.Neighbours() {
						if !b.mem.isWalkable(n) || staticBlocked[n] || occupied[n] {
							continue
						}
						openAdj = append(openAdj, n)
					}
					slices.SortFunc(openAdj, func(a, b arena.Coords) int {
						if c := cmp.Compare(lookupDist(distToDeposit, a), lookupDist(distToDeposit, b)); c != 0 {
							return c
						}
						return compareCoords(a, b)
					})
					usedSlot := make(map[arena.Coords]bool)
					for needCouriers > 0 && len(openAdj) > 0 {
						avail := unassignedEmpty()
						if len(avail) == 0 {
							break
						}
						bestBeeIdx := -1
						var bestSlot arena.Coords
						bestD := infDist
						for _, slot := range openAdj {
							if usedSlot[slot] {
								continue
							}
							for bi, bee := range avail {
								d := bee.pos.Distance(slot)
								if bestBeeIdx < 0 || d < bestD || (d == bestD && compareCoords(bee.pos, avail[bestBeeIdx].pos) < 0) {
									bestBeeIdx = bi
									bestSlot = slot
									bestD = d
								}
							}
						}
						if bestBeeIdx < 0 {
							break
						}
						chosen := avail[bestBeeIdx]
						rs.roleByBee[chosen.pos] = roleCourier
						rs.goalByBee[chosen.pos] = bestSlot
						usedSlot[bestSlot] = true
						needCouriers--
					}
				}

				// Multi-hop courier staging for distant active Collectors (depDist >= 3):
				// when Hop-1 couriers are already staffed and spare mobile bees exist, stage a
				// Hop-2 relay courier strictly closer to our deposit zone adjacent to a Hop-1 slot
				// so returning flowers jump 2 hexes per turn via Phase A Move -> Phase C Relay!
				if depDist >= 3 && len(readyCouriers) >= 2 && len(unassignedEmpty()) >= 2 {
					var hop2Cands []arena.Coords
					seenHop2 := make(map[arena.Coords]bool)
					for _, h1 := range readyCouriers {
						h1Dep := lookupDist(distToDeposit, h1)
						if h1Dep >= infDist {
							continue
						}
						for _, n := range h1.Neighbours() {
							if seenHop2[n] || n.Distance(cPos) != 2 || !b.mem.isWalkable(n) || staticBlocked[n] {
								continue
							}
							if lookupDist(distToDeposit, n) >= h1Dep {
								continue
							}
							if _, hasEnemy := enemyBeeMap[n]; hasEnemy {
								continue
							}
							seenHop2[n] = true
							hop2Cands = append(hop2Cands, n)
						}
					}
					slices.SortFunc(hop2Cands, func(a, c arena.Coords) int {
						if cmpD := cmp.Compare(lookupDist(distToDeposit, a), lookupDist(distToDeposit, c)); cmpD != 0 {
							return cmpD
						}
						return compareCoords(a, c)
					})
					hop2Staffed := false
					for _, h2 := range hop2Cands {
						if ob, hasOwn := ownBeeMap[h2]; hasOwn && !ob.hasFlower && rs.roleByBee[h2] == roleNone {
							rs.roleByBee[h2] = roleCourier
							rs.lockedStationary[h2] = true
							hop2Staffed = true
							break
						}
					}
					if !hop2Staffed {
						avail := unassignedEmpty()
						bestIdx := -1
						var bestH2 arena.Coords
						bestD := infDist
						for _, h2 := range hop2Cands {
							if occupied[h2] {
								continue
							}
							for bi, bee := range avail {
								d := bee.pos.Distance(h2)
								if d <= 6 && (bestIdx < 0 || d < bestD || (d == bestD && compareCoords(bee.pos, avail[bestIdx].pos) < 0)) {
									bestIdx = bi
									bestH2 = h2
									bestD = d
								}
							}
						}
						if bestIdx >= 0 {
							chosen := avail[bestIdx]
							rs.roleByBee[chosen.pos] = roleCourier
							rs.goalByBee[chosen.pos] = bestH2
						}
					}
				}
			}
		}

		// Idle locked Collectors (holding without harvesting or carrying this turn):
		// opportunistically steal adjacent carrying enemies in Phase C or stun threatening
		// enemies in Phase B without moving off their patch!
		harvestingCollector := make(map[arena.Coords]bool, len(rs.relayPlans))
		for _, rp := range rs.relayPlans {
			if rp.harvestNow {
				harvestingCollector[rp.collectorPos] = true
			}
		}
		for _, cPos := range lockedColList {
			if harvestingCollector[cPos] || ownBeeMap[cPos].hasFlower {
				continue
			}
			stole := false
			for _, dir := range arena.AllDirections {
				nb := cPos.Neighbour(dir)
				if eb, ok := enemyBeeMap[nb]; ok && eb.hasFlower && phaseCTargetCount[nb] < 2 {
					rs.phaseCSteals = append(rs.phaseCSteals, scoredOrder{
						order: &arena.Order{
							Type:      arena.OrderAttack,
							Player:    playerID,
							Coords:    cPos,
							Direction: dir,
						},
						score: 145.0,
					})
					phaseCTargetCount[nb]++
					stole = true
					break
				}
			}
			if stole {
				continue
			}
			for _, dir := range arena.AllDirections {
				nb := cPos.Neighbour(dir)
				if eb, ok := enemyBeeMap[nb]; ok && !eb.hasFlower && phaseBTargetCount[nb] < 1 &&
					enemyThreatensFriendlyHarvesterOrCarrier(nb, ownBees, activeHarvThisTurn, b.activeCollectors) {
					rs.phaseBStuns = append(rs.phaseBStuns, scoredOrder{
						order: &arena.Order{
							Type:      arena.OrderAttack,
							Player:    playerID,
							Coords:    cPos,
							Direction: dir,
						},
						score: 100.0,
					})
					phaseBTargetCount[nb]++
					break
				}
			}
		}
	}

	// -------------------------------------------------------------------------
	// 4. Enemy Hive Denial Squad (Blockers standing on/next to enemy hive patches).
	// -------------------------------------------------------------------------
	// Do NOT pull early-game boom bees on a cross-map march during T0..T100 while rich fields
	// are still wide open; engage once our economy is established, earlier against fast-expanding
	// multi-hive ranchers (online archetype counter), or when the map dries up.
	fastExpActive := pol.intel.hasFastExpander && pol.blockerBonus > 0
	allowEnemyBlockers := state.NumPlayers > 1 && len(enemyHives) > 0 &&
		(rs.isDryMap ||
			(pol.is2P && ((len(ownBees) >= 11 && state.Turn >= 110) || (fastExpActive && len(ownBees) >= 11 && state.Turn >= 100))) ||
			(pol.is3P4P && ((len(ownBees) >= 14 && state.Turn >= 150) || (fastExpActive && len(ownBees) >= 13 && state.Turn >= 130))) ||
			(pol.isCrowded5P6P && rs.isDryMap) ||
			(!pol.isCrowded5P6P && richRemoteFields <= 4 && len(ownBees) >= 7 && state.Turn >= 110))
	if allowEnemyBlockers {
		type blockerSlot struct {
			pos      arena.Coords
			owner    int
			tier     int // 1=alive FIELD adj to enemy hive, 2=empty adj to enemy hive & enemy field
			priority float64
		}
		// Identify a clearly leading opponent in multi-player games (deterministic, requiring a real
		// >= 12-flower lead over the next rival so blockers never ping-pong between tied opponents!).
		leadingOpp := rs.dominantOpp

		seenSlot := make(map[arena.Coords]bool)
		var slots []blockerSlot
		for _, eh := range enemyHives {
			owner := b.mem.enemyHiveOwner[eh]
			leaderBonus := 0.0
			if pol.isFFA && owner >= 0 && owner == leadingOpp {
				leaderBonus = 28.0
			}
			if fastExpActive && owner >= 0 && owner == pol.intel.fastExpanderID {
				leaderBonus += 15.0
			}
			for _, n := range eh.Neighbours() {
				if seenSlot[n] || !b.mem.isWalkable(n) || staticBlocked[n] || hiveAdjFieldSet[n] {
					continue
				}
				seenSlot[n] = true
				// Skip if occupied by an enemy bee (cannot step onto it).
				if _, hasEnemy := enemyBeeMap[n]; hasEnemy {
					continue
				}
				// Skip if occupied by an already-assigned own bee of another role.
				if _, hasOwn := ownBeeMap[n]; hasOwn && rs.roleByBee[n] != roleNone {
					continue
				}
				kh := b.mem.known[n]
				if kh.terrain == arena.TerrainField && kh.resources > 0 {
					slots = append(slots, blockerSlot{
						pos:      n,
						owner:    owner,
						tier:     1,
						priority: 100.0 + float64(kh.resources)*4.0 + leaderBonus,
					})
					continue
				}
				// Tier 2: adjacent to an enemy hive AND adjacent to an alive field next to that enemy hive
				// (blocks enemy hive harvesters & enables opportunistic steals). Never waste bees blocking
				// dead enemy hives that have zero alive adjacent flower patches!
				adjEnemyField := false
				for _, fn := range n.Neighbours() {
					if fkh, ok := b.mem.known[fn]; ok && fkh.terrain == arena.TerrainField && fkh.resources > 0 && fn.Distance(eh) == 1 {
						adjEnemyField = true
						break
					}
				}
				if adjEnemyField {
					slots = append(slots, blockerSlot{pos: n, owner: owner, tier: 2, priority: 55.0 + leaderBonus})
				}
			}
		}

		slices.SortFunc(slots, func(a, b blockerSlot) int {
			if c := cmp.Compare(a.tier, b.tier); c != 0 {
				return c
			}
			if c := cmp.Compare(b.priority, a.priority); c != 0 {
				return c
			}
			return compareCoords(a.pos, b.pos)
		})

		maxBlockers := min(2, max(1, (len(ownBees)-8)/4))
		if rs.isDryMap {
			if pol.is2P {
				maxBlockers = min(4+pol.blockerBonus, max(1, len(ownBees)/5))
			} else if pol.isCrowded5P6P {
				maxBlockers = min(1, max(1, len(ownBees)/10))
			} else {
				maxBlockers = min(2+pol.blockerBonus, max(1, len(ownBees)/7))
			}
		} else if pol.isCrowded5P6P {
			maxBlockers = 1
		} else if pol.isFFA {
			maxBlockers = min(2+pol.blockerBonus, maxBlockers+pol.blockerBonus)
		} else if pol.blockerBonus > 0 {
			maxBlockers = min(3, maxBlockers+pol.blockerBonus)
		}
		// Multi-player 4P-6P Top-2 survival discipline:
		//  - Do not start early cross-map blocker attrition wars before 3+ hives / 14+ bees (unless dry).
		//  - When comfortably Rank #1/#2 over Rank #3, play defensive containment (at most 1 blocker).
		if state.NumPlayers >= 4 {
			if !rs.isDryMap && (len(ownHives) < 3 || len(ownBees) < 14) {
				maxBlockers = 0
			} else if rs.comfortableTop2 {
				maxBlockers = min(1, maxBlockers)
			}
		}
		// When we are BEHIND on a dry map and still need courier relays, cap blockers so we
		// never starve our 2+ couriers needed to score remote patches!
		if rs.isDryMap && !rs.winningPassiveRace && len(b.lockedCollectors) > 0 {
			maxBlockers = min(maxBlockers, max(1, len(unassignedEmpty())-2))
		}

		assignedBlockers := 0
		usedBlockerSlot := make(map[arena.Coords]bool)
		blockersByOwner := make(map[int]int, state.NumPlayers)

		// First lock any unassigned empty bee ALREADY standing on a blocker slot!
		for _, sl := range slots {
			if assignedBlockers >= maxBlockers {
				break
			}
			if bee, hasOwn := ownBeeMap[sl.pos]; hasOwn && !bee.hasFlower && rs.roleByBee[sl.pos] == roleNone {
				rs.roleByBee[sl.pos] = roleEnemyBlocker
				rs.lockedStationary[sl.pos] = true
				usedBlockerSlot[sl.pos] = true
				assignedBlockers++
				if sl.owner >= 0 {
					blockersByOwner[sl.owner]++
				}

				// While holding the enemy blocker tile, opportunistically steal adjacent carrying
				// enemies in Phase C (never moving off the tile!).
				stoleAdj := false
				for _, dir := range arena.AllDirections {
					nb := sl.pos.Neighbour(dir)
					if eb, ok := enemyBeeMap[nb]; ok && eb.hasFlower && phaseCTargetCount[nb] < 2 {
						rs.phaseCSteals = append(rs.phaseCSteals, scoredOrder{
							order: &arena.Order{
								Type:      arena.OrderAttack,
								Player:    playerID,
								Coords:    sl.pos,
								Direction: dir,
							},
							score: 150.0,
						})
						phaseCTargetCount[nb]++
						stoleAdj = true
						break
					}
				}
				// Asymmetric 2P niche: if an Enemy Blocker stands on an enemy hive-adjacent 1-flower seed
				// with no adjacent enemy threat, harvest (1->0) to permanently destroy the opponent's patch.
				if !stoleAdj && pol.is2P && remTurns > 200 && sl.tier == 1 && !hasAdjacentEnemyBee(sl.pos, enemyBees) {
					if h := state.Hexes[sl.pos]; h != nil && h.Terrain == arena.TerrainField && h.Resources == 1 {
						dOpp := nearestDistance(sl.pos, enemyHives)
						dOwn := infDist
						if len(ownHives) > 0 {
							dOwn = nearestDistance(sl.pos, ownHives)
						}
						if dOpp <= 2 && dOwn >= 3 && canCompleteHarvestCycle(state, 0, max(0, dOwn-1)) {
							rs.harvesterHarvests = append(rs.harvesterHarvests, &arena.Order{
								Type:   arena.OrderForage,
								Player: playerID,
								Coords: sl.pos,
							})
						}
					}
				}
			}
		}

		// Dispatch mobile empty bees to open Tier 1 / Tier 2 blocker slots!
		// In 3P/FFA, spread blockers across distinct opponents (max 1 per opponent on pass 1)
		// prioritizing the leading opponent so we never tunnel on a lagging opponent!
		maxPerOwnerPass := maxBlockers
		if pol.isFFA && maxBlockers >= 2 {
			maxPerOwnerPass = 1
		}
		for pass := 0; pass < 2 && assignedBlockers < maxBlockers; pass++ {
			limitOwner := maxPerOwnerPass
			if pass == 1 {
				limitOwner = maxBlockers
			}
			for _, sl := range slots {
				if assignedBlockers >= maxBlockers {
					break
				}
				if usedBlockerSlot[sl.pos] || occupied[sl.pos] {
					continue
				}
				if sl.owner >= 0 && blockersByOwner[sl.owner] >= limitOwner {
					continue
				}
				// Before dry-map, only dispatch mobile blockers to Tier 1 (actual alive enemy-hive fields!)
				// so we don't pull early harvesters away to stand on empty tiles.
				if !rs.isDryMap && sl.tier > 1 {
					continue
				}
				avail := unassignedEmpty()
				if len(avail) == 0 {
					break
				}
				bestIdx := -1
				bestDist := infDist
				for i, bee := range avail {
					// Don't pull a bee standing on a rich harvestable field early.
					if !rs.isDryMap {
						if h := state.Hexes[bee.pos]; h != nil && h.Terrain == arena.TerrainField && h.Resources >= 2 {
							continue
						}
					}
					d := bee.pos.Distance(sl.pos)
					if bestIdx < 0 || d < bestDist || (d == bestDist && compareCoords(bee.pos, avail[bestIdx].pos) < 0) {
						bestIdx = i
						bestDist = d
					}
				}
				if bestIdx >= 0 {
					chosen := avail[bestIdx]
					rs.roleByBee[chosen.pos] = roleEnemyBlocker
					rs.goalByBee[chosen.pos] = sl.pos
					usedBlockerSlot[sl.pos] = true
					assignedBlockers++
					if sl.owner >= 0 {
						blockersByOwner[sl.owner]++
					}
				}
			}
			if !pol.isFFA {
				break
			}
		}
	}

	// -------------------------------------------------------------------------
	// 5. Bodyguard Ring around our Stationary Hive Harvesters (extra bees!).
	// -------------------------------------------------------------------------
	if state.NumPlayers > 1 && len(b.lockedHarvesters) > 0 && (rs.isDryMap || len(unassignedEmpty()) >= 4) {
		type guardSlot struct {
			pos   arena.Coords
			score float64
		}
		seenGuard := make(map[arena.Coords]bool)
		var gSlots []guardSlot

		for hPos := range b.lockedHarvesters {
			for _, n := range hPos.Neighbours() {
				if seenGuard[n] || !b.mem.isWalkable(n) || staticBlocked[n] || hiveAdjFieldSet[n] {
					continue
				}
				seenGuard[n] = true
				if _, isEnemy := enemyBeeMap[n]; isEnemy {
					continue
				}
				if _, isOwn := ownBeeMap[n]; isOwn && rs.roleByBee[n] != roleNone {
					continue
				}
				// Never block a hex that is an alive remote field when we still need collectors.
				if kh, ok := b.mem.known[n]; ok && kh.terrain == arena.TerrainField && kh.resources > 0 {
					continue
				}

				coveredHarv := 0
				for _, hn := range n.Neighbours() {
					if b.lockedHarvesters[hn] {
						coveredHarv++
					}
				}
				if coveredHarv == 0 {
					continue
				}
				sc := float64(coveredHarv) * 25.0
				if enemyBeeNear(n, enemyBees, 3) {
					sc += 35.0
				}
				if len(enemyHives) > 0 {
					sc -= 1.2 * float64(nearestDistance(n, enemyHives))
				}
				gSlots = append(gSlots, guardSlot{pos: n, score: sc})
			}
		}

		slices.SortFunc(gSlots, func(a, b guardSlot) int {
			if c := cmp.Compare(b.score, a.score); c != 0 {
				return c
			}
			return compareCoords(a.pos, b.pos)
		})

		// Allocate bodyguards ONLY from spare bees beyond core roles (and leave room for remote
		// collectors on dry maps if we have unoccupied remote patches).
		openRemoteCount := 0
		for _, rf := range remoteAliveFields {
			if !occupied[rf] && !isAdjacentToCoords(rf, enemyHives) {
				openRemoteCount++
			}
		}
		spareForGuards := len(unassignedEmpty())
		enemiesNearHarv := false
		harvDefRad := 2
		if pol.intel.hasStunAggro || pol.protectLead2P {
			harvDefRad = 3
		}
		for hPos := range b.lockedHarvesters {
			if enemyBeeNear(hPos, enemyBees, harvDefRad) {
				enemiesNearHarv = true
				break
			}
		}
		if rs.isDryMap {
			// Occupy all open remote patches first, then put extra bees into the Bodyguard Ring
			// (always allow up to 2+guardBonus urgent bodyguards if an enemy threatens a Harvester).
			extra := max(0, spareForGuards-openRemoteCount)
			minUrgent := 2 + pol.guardBonus
			if enemiesNearHarv && extra < minUrgent {
				extra = min(minUrgent, spareForGuards)
			}
			spareForGuards = extra
		} else {
			// Non-dry map: only commit a tight Bodyguard Ring when enemies actually threaten our
			// Hive Harvesters so we NEVER starve remote-field harvesting!
			if !enemiesNearHarv {
				spareForGuards = 0
			} else if state.Turn >= 200 || (pol.protectLead2P && remTurns <= 150) {
				capGuards := min(4+pol.guardBonus, max(2, spareForGuards-5))
				if richRemoteFields >= 8 {
					capGuards = min(capGuards, 2+pol.guardBonus)
				}
				spareForGuards = max(0, capGuards)
			} else {
				spareForGuards = min(2+pol.guardBonus, max(0, spareForGuards-5))
			}
		}

		assignedGuards := 0
		usedGuard := make(map[arena.Coords]bool)

		// Lock any spare empty bee already standing on a Bodyguard Ring slot.
		for _, gs := range gSlots {
			if assignedGuards >= spareForGuards {
				break
			}
			if bee, hasOwn := ownBeeMap[gs.pos]; hasOwn && !bee.hasFlower && rs.roleByBee[gs.pos] == roleNone {
				rs.roleByBee[gs.pos] = roleBodyguard
				rs.lockedStationary[gs.pos] = true
				usedGuard[gs.pos] = true
				assignedGuards++

				// Bodyguard actions: Phase B stun enemy threatening an active harvester/carrier/collector
				// (or standing on a field), else Phase C steal carrier!
				stunned := false
				for _, dir := range arena.AllDirections {
					nb := gs.pos.Neighbour(dir)
					eb, ok := enemyBeeMap[nb]
					if !ok || eb.hasFlower || phaseBTargetCount[nb] >= 1 {
						continue
					}
					if enemyThreatensFriendlyHarvesterOrCarrier(nb, ownBees, activeHarvThisTurn, b.activeCollectors) {
						rs.phaseBStuns = append(rs.phaseBStuns, scoredOrder{
							order: &arena.Order{
								Type:      arena.OrderAttack,
								Player:    playerID,
								Coords:    gs.pos,
								Direction: dir,
							},
							score: 125.0,
						})
						phaseBTargetCount[nb]++
						stunned = true
						break
					}
				}
				if !stunned {
					for _, dir := range arena.AllDirections {
						nb := gs.pos.Neighbour(dir)
						if eb, ok := enemyBeeMap[nb]; ok && eb.hasFlower && phaseCTargetCount[nb] < 2 {
							rs.phaseCSteals = append(rs.phaseCSteals, scoredOrder{
								order: &arena.Order{
									Type:      arena.OrderAttack,
									Player:    playerID,
									Coords:    gs.pos,
									Direction: dir,
								},
								score: 145.0,
							})
							phaseCTargetCount[nb]++
							break
						}
					}
				}
			}
		}

		// Dispatch remaining spare bees to top open Bodyguard Ring slots.
		for _, gs := range gSlots {
			if assignedGuards >= spareForGuards {
				break
			}
			if usedGuard[gs.pos] || occupied[gs.pos] {
				continue
			}
			avail := unassignedEmpty()
			if len(avail) == 0 {
				break
			}
			bestIdx := -1
			bestDist := infDist
			for i, bee := range avail {
				d := bee.pos.Distance(gs.pos)
				if bestIdx < 0 || d < bestDist || (d == bestDist && compareCoords(bee.pos, avail[bestIdx].pos) < 0) {
					bestIdx = i
					bestDist = d
				}
			}
			if bestIdx >= 0 {
				chosen := avail[bestIdx]
				rs.roleByBee[chosen.pos] = roleBodyguard
				rs.goalByBee[chosen.pos] = gs.pos
				usedGuard[gs.pos] = true
				assignedGuards++
			}
		}
	}

	// -------------------------------------------------------------------------
	// 6. Send Remaining Unassigned Dry-Map Bees to Occupy Remote Patches (Collectors).
	// -------------------------------------------------------------------------
	if rs.isDryMap {
		usedRemote := make(map[arena.Coords]bool)
		for pos := range b.lockedCollectors {
			usedRemote[pos] = true
		}
		var openRemotes []arena.Coords
		for _, rf := range remoteAliveFields {
			if usedRemote[rf] || occupied[rf] || isAdjacentToCoords(rf, enemyHives) {
				continue
			}
			openRemotes = append(openRemotes, rf)
		}
		// Prefer remote patches closer to our hives (easier to relay if needed, better territory control).
		slices.SortFunc(openRemotes, func(a, b arena.Coords) int {
			da, db := lookupDist(distToDeposit, a), lookupDist(distToDeposit, b)
			if c := cmp.Compare(da, db); c != 0 {
				return c
			}
			return compareCoords(a, b)
		})

		for _, rf := range openRemotes {
			avail := unassignedEmpty()
			if len(avail) == 0 {
				break
			}
			// When BEHIND in the passive race, keep >= 2 spare bees per active Collector
			// so couriers always exist to relay flowers back to our hives!
			if !rs.winningPassiveRace {
				remAfter := len(avail) - 1
				neededCouriers := max(2, (len(b.lockedCollectors)+1)*2)
				if remAfter < neededCouriers {
					break
				}
			}
			bestIdx := -1
			bestDist := infDist
			for i, bee := range avail {
				d := bee.pos.Distance(rf)
				if bestIdx < 0 || d < bestDist || (d == bestDist && compareCoords(bee.pos, avail[bestIdx].pos) < 0) {
					bestIdx = i
					bestDist = d
				}
			}
			if bestIdx >= 0 {
				chosen := avail[bestIdx]
				rs.roleByBee[chosen.pos] = roleCollector
				rs.goalByBee[chosen.pos] = rf
				usedRemote[rf] = true
			}
		}
	}

	// -------------------------------------------------------------------------
	// 7. Endgame Harassment (Spare bees with NO higher-priority harvesting,
	//    guarding, collecting, or blocking task steal, delay, and body-block).
	//    Activates on dry maps AND in the final 150 turns (T850-T1000) for bees
	//    without a completable rich field harvest, targeting dominantOpponent in 3P+!
	// -------------------------------------------------------------------------
	finalEndgameHarass := remTurns <= 150 && (richRemoteFields == 0 || remTurns <= 45)
	if state.NumPlayers > 1 && (rs.isDryMap || (rs.isEndgame && richRemoteFields == 0 && len(frontiers) == 0) || finalEndgameHarass) {
		avail := unassignedEmpty()
		if len(avail) > 0 {
			// Build list of harassment targets: carrying enemies first (prioritizing dominantOpponent
			// in 3P-6P FFA!), then enemy bees heading to enemy hives, then open enemy hive deposit hexes.
			var enemyCarriers []enemyBeeInfo
			var enemyEmpty []enemyBeeInfo
			for _, eb := range enemyBees {
				if eb.hasFlower {
					enemyCarriers = append(enemyCarriers, eb)
				} else {
					enemyEmpty = append(enemyEmpty, eb)
				}
			}
			slices.SortFunc(enemyCarriers, func(a, b enemyBeeInfo) int {
				if pol.isFFA && rs.dominantOpp >= 0 {
					aDom := a.player == rs.dominantOpp
					bDom := b.player == rs.dominantOpp
					if aDom != bDom {
						if aDom {
							return -1
						}
						return 1
					}
				}
				return compareCoords(a.pos, b.pos)
			})
			slices.SortFunc(enemyEmpty, func(a, b enemyBeeInfo) int { return compareCoords(a.pos, b.pos) })

			carrierHunters := make(map[arena.Coords]int)
			usedHarassGoal := make(map[arena.Coords]bool)
			for _, bee := range avail {
				// Never pull a bee standing on a field it can profitably harvest right now!
				if h := state.Hexes[bee.pos]; h != nil && h.Terrain == arena.TerrainField && h.Resources > 0 {
					depDist := lookupDist(distToDeposit, bee.pos)
					fTicks := fieldRemainingRegrowthTicks(state, 0, depDist)
					if canCompleteHarvestCycle(state, 0, depDist) &&
						harvestableAmount(state, b.mem, bee.pos, h.Resources, depDist, fTicks, ownHives, enemyBees, enemyHives, pol) > 0 {
						continue
					}
				}
				// First check immediate adjacent steal (Phase C) before checking completable field harvests!
				bestStealDir := arena.Direction("")
				bestStealScore := -math.MaxFloat64
				var bestStealTgt arena.Coords
				for _, dir := range arena.AllDirections {
					nb := bee.pos.Neighbour(dir)
					if eb, ok := enemyBeeMap[nb]; ok && eb.hasFlower && phaseCTargetCount[nb] < 3 {
						sc := 160.0 - float64(phaseCTargetCount[nb])*35.0
						if isAdjacentToCoords(nb, enemyHives) {
							sc += 45.0
						}
						if remTurns <= 45 {
							sc += 35.0
						}
						if pol.isFFA && rs.dominantOpp >= 0 && eb.player == rs.dominantOpp {
							sc += 40.0
						}
						if sc > bestStealScore {
							bestStealScore = sc
							bestStealDir = dir
							bestStealTgt = nb
						}
					}
				}
				if bestStealDir != "" {
					rs.roleByBee[bee.pos] = roleHarasser
					rs.lockedStationary[bee.pos] = true
					rs.phaseCSteals = append(rs.phaseCSteals, scoredOrder{
						order: &arena.Order{
							Type:      arena.OrderAttack,
							Player:    playerID,
							Coords:    bee.pos,
							Direction: bestStealDir,
						},
						score: bestStealScore,
					})
					phaseCTargetCount[bestStealTgt]++
					continue
				}

				// In T850-T1000, keep mobile bees harvesting nearby completable fields:
				// before final regrowth drain, preserve >= 2 rich fields; once fieldRemainingRegrowthTicks == 0
				// (post-T960 final drain), ALSO harvest guaranteed 1->0 seeds instead of chasing empty enemies!
				if !rs.isDryMap && (richRemoteFields > 0 || remTurns <= 42) {
					hasNearbyCompletable := false
					for _, rf := range remoteAliveFields {
						if occupied[rf] || isAdjacentToCoords(rf, enemyHives) {
							continue
						}
						kh := b.mem.known[rf]
						dBee := bee.pos.Distance(rf)
						dDep := lookupDist(distToDeposit, rf)
						if dBee > 6 || !canCompleteHarvestCycle(state, dBee, dDep) {
							continue
						}
						rfTicks := fieldRemainingRegrowthTicks(state, dBee, dDep)
						if kh.resources >= 2 || (rfTicks == 0 && harvestableAmount(state, b.mem, rf, kh.resources, dDep, rfTicks, ownHives, enemyBees, enemyHives, pol) > 0) {
							hasNearbyCompletable = true
							break
						}
					}
					if hasNearbyCompletable {
						continue
					}
				}

				// Hunt visible enemy carriers (body-block & intercept on path to enemy hive!).
				if len(enemyCarriers) > 0 {
					bestScore := -math.MaxFloat64
					var bestGoal arena.Coords
					var bestEC arena.Coords
					found := false
					for _, ec := range enemyCarriers {
						if carrierHunters[ec.pos] >= 3 {
							continue
						}
						ig := pickInterceptGoalExcluding(state, ec.pos, enemyHives, b.mem, staticBlocked, distToDeposit, enemyBees, usedHarassGoal)
						d := bee.pos.Distance(ig)
						sc := -float64(d) * 3.0
						if pol.isFFA && rs.dominantOpp >= 0 && ec.player == rs.dominantOpp {
							sc += 9.0
						}
						if remTurns <= 45 && isAdjacentToCoords(ig, enemyHives) {
							sc += 5.0
						}
						if !found || sc > bestScore || (sc == bestScore && compareCoords(ec.pos, bestEC) < 0) {
							found = true
							bestScore = sc
							bestGoal = ig
							bestEC = ec.pos
						}
					}
					if found {
						rs.roleByBee[bee.pos] = roleHarasser
						rs.goalByBee[bee.pos] = bestGoal
						carrierHunters[bestEC]++
						usedHarassGoal[bestGoal] = true
						continue
					}
				}

				// Otherwise, move to delay/body-block enemy bees near enemy hives or active lanes!
				if len(enemyEmpty) > 0 {
					bestD := infDist
					var bestGoal arena.Coords
					found := false
					for _, ee := range enemyEmpty {
						if pol.isFFA && rs.dominantOpp >= 0 && ee.player != rs.dominantOpp && remTurns > 45 {
							continue
						}
						// Prefer blocking the hive-facing side of active enemy bees without stacking on one tile.
						goal := pickInterceptGoalExcluding(state, ee.pos, enemyHives, b.mem, staticBlocked, distToDeposit, enemyBees, usedHarassGoal)
						if usedHarassGoal[goal] {
							continue
						}
						d := bee.pos.Distance(goal)
						if !found || d < bestD || (d == bestD && compareCoords(goal, bestGoal) < 0) {
							found = true
							bestD = d
							bestGoal = goal
						}
					}
					if found && bestD > 0 {
						rs.roleByBee[bee.pos] = roleHarasser
						rs.goalByBee[bee.pos] = bestGoal
						usedHarassGoal[bestGoal] = true
						continue
					}
				}

				// If no enemy bees are in FOV, patrol toward enemy hives (biasing toward a clearly
				// leading opponent in 3P+ FFA so harassers disrupt the leader's final deliveries!).
				if len(enemyHives) > 0 {
					leadingOpp := rs.dominantOpp
					bestScore := -math.MaxFloat64
					var bestEH arena.Coords
					for _, eh := range enemyHives {
						sc := -float64(bee.pos.Distance(eh))
						if pol.isFFA && leadingOpp >= 0 && b.mem.enemyHiveOwner[eh] == leadingOpp {
							sc += 8.0
						}
						if sc > bestScore || (sc == bestScore && compareCoords(eh, bestEH) < 0) {
							bestScore = sc
							bestEH = eh
						}
					}
					for _, n := range bestEH.Neighbours() {
						if b.mem.isWalkable(n) && !staticBlocked[n] && !occupied[n] && !usedHarassGoal[n] {
							rs.roleByBee[bee.pos] = roleHarasser
							rs.goalByBee[bee.pos] = n
							usedHarassGoal[n] = true
							break
						}
					}
				}
			}
		}
	}

	_ = stunChance
	return rs
}

// evaluatePassiveRace projects final scores comparing:
//   (Our current score + projected flowers from our stationary Hive Harvesters)
// vs.
//   (Best enemy estimated score + projected flowers from enemies around their hives).
func (b *Bot) evaluatePassiveRace(
	state *arena.GameState,
	playerID int,
	ownBees []beeInfo,
	ownHives []arena.Coords,
	enemyBees []enemyBeeInfo,
	enemyHives []arena.Coords,
	hiveAdjFields []arena.Coords,
	remoteAliveFields []arena.Coords,
) (ourProjected, bestEnemyProjected float64, winning bool, oppProj map[int]float64) {
	oppProj = make(map[int]float64, max(1, state.NumPlayers-1))
	if state == nil || state.NumPlayers <= 1 {
		return float64(state.PlayerFlowers(playerID)), 0, false, oppProj
	}

	ticksLeft := float64(fieldRemainingRegrowthTicks(state, 0, 0))
	enemyPos := make(map[arena.Coords]bool, len(enemyBees))
	for _, eb := range enemyBees {
		enemyPos[eb.pos] = true
	}
	ownPos := make(map[arena.Coords]bool, len(ownBees))
	for _, ob := range ownBees {
		ownPos[ob.pos] = true
	}

	// Our projected passive flowers from hive-adjacent fields (not blocked by enemies).
	ourFuture := 0.0
	for _, f := range hiveAdjFields {
		if enemyPos[f] {
			continue
		}
		kh := b.mem.known[f]
		if kh.resources == 0 {
			continue
		}
		// Credit full future yield if we already occupy it or have bees to occupy it.
		ourFuture += float64(kh.resources) + ticksLeft
	}
	for _, ob := range ownBees {
		if ob.hasFlower {
			ourFuture += 1.0
		}
	}
	ourProjected = float64(state.PlayerFlowers(playerID)) + ourFuture

	// Enemy projected passive flowers per opponent.
	estScores := b.mem.estimateEnemyScores(state, playerID, ownHives)
	enemyFutureByOwner := make(map[int]float64, state.NumPlayers)
	unownedFuture := 0.0
	seenEnemyField := make(map[arena.Coords]bool)

	for _, eh := range enemyHives {
		owner := b.mem.enemyHiveOwner[eh]
		for _, n := range eh.Neighbours() {
			if seenEnemyField[n] {
				continue
			}
			kh, ok := b.mem.known[n]
			if !ok || kh.terrain != arena.TerrainField || kh.resources == 0 {
				continue
			}
			seenEnemyField[n] = true
			// If our own blocker bee stands on this enemy hive field, enemy gets 0 from it!
			if ownPos[n] {
				continue
			}
			yield := float64(kh.resources) + ticksLeft
			if owner >= 0 && owner != playerID {
				enemyFutureByOwner[owner] += yield
			} else {
				unownedFuture += yield
			}
		}
	}

	// Account for UNOCCUPIED remote alive patches: any remote patch NOT locked by our Collectors
	// can still be harvested by opponents! In 3P FFA, an uncontested leading 3rd player can capture
	// up to ~80% of open remote patches, so keep the threshold conservative before HOLDing.
	unoccupiedRemoteYield := 0.0
	for _, rf := range remoteAliveFields {
		if ownPos[rf] || seenEnemyField[rf] {
			continue
		}
		kh := b.mem.known[rf]
		if kh.resources == 0 {
			continue
		}
		unoccupiedRemoteYield += float64(kh.resources) + ticksLeft
	}
	remoteSharePerOpp := unoccupiedRemoteYield * 0.90
	if state.NumPlayers == 3 {
		remoteSharePerOpp = unoccupiedRemoteYield * 0.80
	} else if state.NumPlayers >= 4 {
		remoteSharePerOpp = unoccupiedRemoteYield * 0.55
	}

	bestEnemyProjected = 0.0
	for p := range state.NumPlayers {
		if p == playerID {
			continue
		}
		fut := enemyFutureByOwner[p]
		if fut == 0 && unownedFuture > 0 {
			fut = unownedFuture
		}
		proj := estScores[p] + fut + remoteSharePerOpp
		oppProj[p] = estScores[p] + fut
		if proj > bestEnemyProjected {
			bestEnemyProjected = proj
		}
	}

	// Require a comfortable safety cushion (+10 in 2P, +16 in 3P+ FFA to protect against
	// an unseen leading 3rd player scaling faster!) before passively holding remote patches.
	safetyMargin := 10.0
	if state.NumPlayers >= 3 {
		safetyMargin = 16.0
	}
	winning = ourProjected > bestEnemyProjected+safetyMargin
	return ourProjected, bestEnemyProjected, winning, oppProj
}

// dominantOpponent returns the player ID of the unique opponent leading the second-best
// opponent by at least minLead projected flowers, or -1 if no clear leader exists.
// Deterministic across Go map iteration orders.
func dominantOpponent(oppProj map[int]float64, minLead float64) int {
	if len(oppProj) < 2 {
		return -1
	}
	bestOpp := -1
	bestVal := -math.MaxFloat64
	secondVal := -math.MaxFloat64
	for opp, val := range oppProj {
		if val > bestVal || (val == bestVal && opp < bestOpp) {
			secondVal = bestVal
			bestVal = val
			bestOpp = opp
		} else if val > secondVal {
			secondVal = val
		}
	}
	if bestOpp >= 0 && bestVal >= secondVal+minLead {
		return bestOpp
	}
	return -1
}

// computeFFARankAndTarget computes our projected leaderboard rank (1..NumPlayers), whether
// we hold a comfortable >=18-flower Top-2 survival cushion over Rank #3 in 4P+, and which
// rival to focus on (in 4P+, Rank #3+ focuses on the reachable Rank #2 bubble opponent when
// Rank #1 is far ahead).
func computeFFARankAndTarget(numPlayers int, ourProjected float64, oppProj map[int]float64) (targetOpp int, ourRank int, comfortableTop2 bool) {
	ourRank = 1
	if len(oppProj) == 0 {
		return -1, 1, false
	}
	type oppScore struct {
		id  int
		val float64
	}
	opps := make([]oppScore, 0, len(oppProj))
	for id, val := range oppProj {
		opps = append(opps, oppScore{id: id, val: val})
		if val > ourProjected {
			ourRank++
		}
	}
	slices.SortFunc(opps, func(a, b oppScore) int {
		if a.val != b.val {
			if a.val > b.val {
				return -1
			}
			return 1
		}
		return a.id - b.id
	})
	targetOpp = dominantOpponent(oppProj, 12.0)
	if numPlayers >= 4 && len(opps) >= 2 {
		if ourRank <= 2 && ourProjected > opps[1].val+18.0 {
			comfortableTop2 = true
		} else if ourRank >= 3 && opps[0].val > opps[1].val+35.0 {
			// Focus disruption on Rank #2 bubble rival rather than feeding a runaway leader.
			targetOpp = opps[1].id
		}
	}
	return targetOpp, ourRank, comfortableTop2
}

// enemyThreatensFriendlyHarvesterOrCarrier reports whether an empty enemy bee at enemyPos
// is directly adjacent to one of our flower-carrying bees, locked Hive Harvesters, or locked Collectors.
func enemyThreatensFriendlyHarvesterOrCarrier(
	enemyPos arena.Coords,
	ownBees []beeInfo,
	lockedHarvesters map[arena.Coords]bool,
	lockedCollectors map[arena.Coords]bool,
) bool {
	for _, ob := range ownBees {
		if ob.pos.Distance(enemyPos) != 1 {
			continue
		}
		if ob.hasFlower || lockedHarvesters[ob.pos] || lockedCollectors[ob.pos] {
			return true
		}
	}
	return false
}
