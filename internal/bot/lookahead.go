package bot

import (
	"cmp"
	"context"
	"hash/fnv"
	"math"
	"math/bits"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"time"

	"NPC/internal/arena"
)

const (
	defaultLookaheadMs        = 240
	defaultEndgameLookaheadMs = 300
	cumulativeSoftCap         = 120 * time.Second
	throttledLookaheadBudget  = 40 * time.Millisecond
)

type planSpec struct {
	name             string
	pol              botPolicy
	forceSuppressHiv bool
	forceAllowHive   bool
	forceChokeWall   bool
	stealFirstOrder  bool
	antiRush         bool
	aggro            bool
	hiveRush         bool
	relaySprint      bool
	allInDenial      bool
}

type botPlanState struct {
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

type plannedCandidate struct {
	spec         planSpec
	orders       []*arena.Order
	simOrders    []simOrder
	state        botPlanState
	ownHives     []arena.Coords
	hasBuiltHive bool
	builtHivePos arena.Coords
	orderSig     uint64
}

type turnSnapshot struct {
	ownHives            []arena.Coords
	ownBees             []beeInfo
	ownCarriers         []beeInfo
	enemyBees           []enemyBeeInfo
	enemyHives          []arena.Coords
	staticBlocked       map[arena.Coords]bool
	enemyWalls          map[arena.Coords]bool
	friendlyWalls       map[arena.Coords]bool
	occupied            map[arena.Coords]bool
	wallBreakTurns      int
	wallStepCost        int
	maxOrders           int
	depositHexes        []arena.Coords
	depositCosts        map[arena.Coords]int
	distToDeposit       map[arena.Coords]int
	remTurns            uint
	basePol             botPolicy
	stunChance          float64
	knownFields         []arena.Coords
	frontiers           []arena.Coords
	noKnownFieldFlowers bool
	baseBeeBFS          map[arena.Coords]bfsPaths
}

func (b *Bot) snapshotPlanState() botPlanState {
	cloneBoolMap := func(m map[arena.Coords]bool) map[arena.Coords]bool {
		if len(m) == 0 {
			return make(map[arena.Coords]bool, 8)
		}
		cp := make(map[arena.Coords]bool, len(m))
		for k, v := range m {
			cp[k] = v
		}
		return cp
	}
	var detourCp map[arena.Coords]detourEntry
	if len(b.recentDetourFrom) > 0 {
		detourCp = make(map[arena.Coords]detourEntry, len(b.recentDetourFrom))
		for k, v := range b.recentDetourFrom {
			detourCp[k] = v
		}
	}
	var moveCp map[arena.Coords]detourEntry
	if len(b.lastMoveFrom) > 0 {
		moveCp = make(map[arena.Coords]detourEntry, len(b.lastMoveFrom))
		for k, v := range b.lastMoveFrom {
			moveCp[k] = v
		}
	}
	return botPlanState{
		lockedHarvesters:  cloneBoolMap(b.lockedHarvesters),
		lockedCollectors:  cloneBoolMap(b.lockedCollectors),
		activeCollectors:  cloneBoolMap(b.activeCollectors),
		lastHiveAnchor:    b.lastHiveAnchor,
		hasLastHiveAnchor: b.hasLastHiveAnchor,
		recentDetourTurn:  b.recentDetourTurn,
		recentDetourFrom:  detourCp,
		lastMoveTurn:      b.lastMoveTurn,
		lastMoveFrom:      moveCp,
	}
}

func (b *Bot) restorePlanState(st botPlanState) {
	b.lockedHarvesters = st.lockedHarvesters
	b.lockedCollectors = st.lockedCollectors
	b.activeCollectors = st.activeCollectors
	b.lastHiveAnchor = st.lastHiveAnchor
	b.hasLastHiveAnchor = st.hasLastHiveAnchor
	b.recentDetourTurn = st.recentDetourTurn
	b.recentDetourFrom = st.recentDetourFrom
	b.lastMoveTurn = st.lastMoveTurn
	b.lastMoveFrom = st.lastMoveFrom
}

func parseLookaheadBudget(remTurns uint, totalUsed time.Duration) (time.Duration, bool) {
	raw := os.Getenv("NPC_LOOKAHEAD_MS")
	if raw == "0" {
		return 0, false
	}
	ms := defaultLookaheadMs
	if remTurns <= 25 {
		ms = defaultEndgameLookaheadMs
	}
	if raw != "" {
		if v, err := strconv.Atoi(raw); err == nil {
			if v <= 0 {
				return 0, false
			}
			ms = min(400, v)
		}
	}
	budget := time.Duration(ms) * time.Millisecond
	if totalUsed > cumulativeSoftCap && remTurns > 25 {
		budget = min(budget, throttledLookaheadBudget)
	}
	return budget, true
}

func computeSearchDeadline(ctx context.Context, turnStart time.Time, budget time.Duration) (time.Time, bool) {
	deadline := turnStart.Add(budget)
	if ctx != nil {
		if ctxDL, ok := ctx.Deadline(); ok {
			safeDL := ctxDL.Add(-25 * time.Millisecond)
			if safeDL.Before(deadline) {
				deadline = safeDL
			}
		}
	}
	if time.Until(deadline) < 22*time.Millisecond {
		return deadline, false
	}
	return deadline, true
}

func (b *Bot) shouldRunLookahead(state *arena.GameState, playerID int, snap *turnSnapshot, basePlan plannedCandidate) bool {
	if state == nil || state.NumPlayers <= 1 || len(snap.ownBees) == 0 {
		return false
	}
	if state.Rules.MaxTurns > 0 && snap.remTurns <= 25 && snap.remTurns > 0 {
		return true
	}
	// High-signal tactical contact: enemy bee near own carrier, own empty near enemy carrier, or enemy near own hive.
	for _, eb := range snap.enemyBees {
		for _, ob := range snap.ownBees {
			if ob.hasFlower && eb.pos.Distance(ob.pos) <= 2 {
				return true
			}
			if !ob.hasFlower && eb.hasFlower && eb.pos.Distance(ob.pos) <= 2 {
				return true
			}
		}
		for _, hv := range snap.ownHives {
			if eb.pos.Distance(hv) <= 3 {
				return true
			}
		}
	}
	// Actionable choke check: only evaluate choke walls when player has enough flowers to wall.
	if b.topo != nil && len(b.topo.chokeAdvantage) > 0 && state.Turn >= 12 && state.Turn%4 == 0 &&
		state.Rules.WallCost > 0 && state.PlayerFlowers(playerID) >= state.Rules.WallCost {
		return true
	}
	// Opening flank/posture checks and periodic macro/FFA checks.
	if state.Turn >= 10 && state.Turn <= 26 && state.Turn%4 == 2 {
		return true
	}
	if (state.NumPlayers >= 3 && state.Turn >= 12 && state.Turn%8 == 0) ||
		(state.NumPlayers == 2 && state.Turn >= 12 && state.Turn%8 == 0 && (len(snap.knownFields) >= 4 || len(snap.enemyHives) > 0)) {
		return true
	}
	return false
}

func hashOrderSlice(orders []*arena.Order) uint64 {
	h := fnv.New64a()
	var buf [8]byte
	for _, o := range orders {
		if o == nil {
			continue
		}
		buf[0] = byte(len(o.Type))
		if len(o.Type) > 0 {
			buf[1] = o.Type[0]
		}
		if len(o.Type) > 1 {
			buf[2] = o.Type[1]
		}
		buf[3] = byte(o.Coords.Row)
		buf[4] = byte(o.Coords.Row >> 8)
		buf[5] = byte(o.Coords.Col)
		buf[6] = byte(o.Coords.Col >> 8)
		if len(o.Direction) > 0 {
			buf[7] = o.Direction[0]
		} else {
			buf[7] = 0
		}
		_, _ = h.Write(buf[:])
		if len(o.Direction) > 1 {
			_, _ = h.Write([]byte(o.Direction))
		}
	}
	return h.Sum64()
}

func ordersEqual(a, b []*arena.Order) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] == nil || b[i] == nil {
			if a[i] != b[i] {
				return false
			}
			continue
		}
		if *a[i] != *b[i] {
			return false
		}
	}
	return true
}

func flankTieBias(pos arena.Coords, ownHives, enemyHives []arena.Coords, flankSign int) float64 {
	if flankSign == 0 || len(ownHives) == 0 {
		return 0
	}
	var ox, oy int
	for _, hv := range ownHives {
		ox += hv.Col
		oy += hv.Row
	}
	ox /= len(ownHives)
	oy /= len(ownHives)

	var tx, ty int
	if len(enemyHives) > 0 {
		for _, eh := range enemyHives {
			tx += eh.Col
			ty += eh.Row
		}
		tx /= len(enemyHives)
		ty /= len(enemyHives)
	}
	vx := tx - ox
	vy := ty - oy
	if vx == 0 && vy == 0 {
		vx, vy = 1, 0
	}
	dx := pos.Col - ox
	dy := pos.Row - oy
	cross := vx*dy - vy*dx
	if cross > 0 {
		return float64(flankSign)
	}
	if cross < 0 {
		return -float64(flankSign)
	}
	return 0
}

func (b *Bot) buildCandidateSpecs(state *arena.GameState, playerID int, snap *turnSnapshot, basePlan plannedCandidate) []planSpec {
	basePol := snap.basePol
	specs := make([]planSpec, 0, 11)
	availFl := state.PlayerFlowers(playerID)

	// 0. In 3P-6P, prioritize FFA survival vs kingmaker posture first so candDeadline never drops them.
	if state.NumPlayers >= 3 {
		pTurt := basePol
		pTurt.allowIdleEnemyHarass = false
		pTurt.guardBonus += 1
		pTurt.carrierSafetyMult = max(pTurt.carrierSafetyMult, 1.22)
		pTurt.interceptMaxChase = min(pTurt.interceptMaxChase, 2)
		specs = append(specs, planSpec{name: "ffa-turtle", pol: pTurt, antiRush: true})

		pKing := basePol
		pKing.stealBaseVal *= 1.15
		pKing.interceptMaxChase = max(pKing.interceptMaxChase, 3)
		pKing.blockerBonus += 1
		specs = append(specs, planSpec{name: "ffa-kingmaker", pol: pKing, aggro: true})
	}

	// 1. Anti-rush / defensive carrier safety posture in 2P (3P-6P covered by ffa-turtle).
	if state.NumPlayers == 2 && (len(snap.enemyBees) > 0 || state.Turn >= 8) {
		p := basePol
		p.guardBonus += 2
		p.hiveDefenseRadius = max(p.hiveDefenseRadius, 5)
		p.carrierSafetyMult = max(p.carrierSafetyMult, 1.18)
		p.allowIdleEnemyHarass = false
		p.enemyClusterPenalty += 3.0
		p.interceptMaxChase = min(p.interceptMaxChase, 3)
		specs = append(specs, planSpec{name: "anti-rush", pol: p, antiRush: true})
	}

	// 2. Aggro pressure / counter-punch in 2P (3P-6P covered by ffa-kingmaker without over-brawling).
	if state.NumPlayers == 2 && (len(snap.enemyBees) > 0 || len(snap.enemyHives) > 0) {
		intel := b.mem.summarizeOpponents(state, playerID)
		p := basePol
		if !basePol.protectLead2P && !intel.hasEarlyRush && !intel.hasStunAggro &&
			len(snap.ownBees) >= 8 && state.Turn >= 100 {
			p.allowIdleEnemyHarass = true
		}
		p.stealBaseVal *= 1.16
		p.interceptSwingNum *= 1.12
		p.blockerBonus += 1
		p.enemySeedDenyMaxOppDist = max(p.enemySeedDenyMaxOppDist, 6)
		specs = append(specs, planSpec{name: "aggro-pressure", pol: p, aggro: true})
	}

	// 2b. Steal-first order priority when an own empty bee is near an enemy carrier.
	if len(snap.enemyBees) > 0 {
		nearCarrier := false
		for _, eb := range snap.enemyBees {
			if !eb.hasFlower {
				continue
			}
			for _, ob := range snap.ownBees {
				if !ob.hasFlower && eb.pos.Distance(ob.pos) <= 2 {
					nearCarrier = true
					break
				}
			}
			if nearCarrier {
				break
			}
		}
		if nearCarrier {
			specs = append(specs, planSpec{name: "steal-first", pol: basePol, stealFirstOrder: true})
		}
	}

	// 3. Tactical hive inflection: only adjust hiveInfraBonus when HiveCost is already in hand
	// and all v3 bee-floor / thinArmy guards remain respected (never override forceAllowHive).
	if !basePlan.hasBuiltHive && len(snap.ownHives) < basePol.maxTargetHives && snap.remTurns >= 200 &&
		len(snap.ownBees) >= max(6, basePol.minBeesThirdPlusHive) && availFl >= state.Rules.HiveCost {
		p := basePol
		p.hiveInfraBonus += 1.5
		specs = append(specs, planSpec{name: "hive-inflection", pol: p, hiveRush: true})
	}

	// 5. Choke wall lockdown.
	if b.topo != nil && len(b.topo.chokeAdvantage) > 0 && state.Rules.WallCost > 0 && snap.remTurns >= 30 {
		p := basePol
		p.wallChokePoints = true
		p.chokeWallMinAdv = 8.0
		specs = append(specs, planSpec{name: "choke-wall", pol: p, forceChokeWall: true})
	}

	// 6. Symmetric flank exploration (CW vs CCW), gated to opening or active enemy presence.
	if state.Turn >= 6 && len(snap.ownBees) >= 3 && (state.Turn <= 60 || len(snap.enemyBees) > 0) {
		pCW := basePol
		pCW.flankSign = 1
		specs = append(specs, planSpec{name: "flank-cw", pol: pCW})

		pCCW := basePol
		pCCW.flankSign = -1
		specs = append(specs, planSpec{name: "flank-ccw", pol: pCCW})
	}

	// 7. Carrier relay sprint.
	if len(snap.ownCarriers) > 0 && len(snap.ownBees) >= 4 {
		p := basePol
		p.carrierSafetyMult = max(p.carrierSafetyMult, 1.12)
		specs = append(specs, planSpec{name: "relay-sprint", pol: p, relaySprint: true})
	}

	return specs
}

func (b *Bot) runLookaheadSearch(
	ctx context.Context,
	state *arena.GameState,
	playerID int,
	snap *turnSnapshot,
	basePlan plannedCandidate,
	initState botPlanState,
	searchDeadline time.Time,
) plannedCandidate {
	candBudget := time.Until(searchDeadline) / 3
	if candBudget > 75*time.Millisecond {
		candBudget = 75 * time.Millisecond
	}
	candDeadline := time.Now().Add(candBudget)

	baseSim := buildSimLayoutAndState(state, b.mem, playerID, snap.ownHives)
	baseSim.rebuildUnits()

	specs := b.buildCandidateSpecs(state, playerID, snap, basePlan)

	cands := make([]plannedCandidate, 0, len(specs)+1)
	basePlan.orderSig = hashOrderSlice(basePlan.orders)
	basePlan.simOrders = arenaOrdersToSim(baseSim, playerID, basePlan.orders)
	cands = append(cands, basePlan)

	isDup := func(cand plannedCandidate) bool {
		for _, ex := range cands {
			if ex.orderSig == cand.orderSig && ordersEqual(ex.orders, cand.orders) {
				return true
			}
		}
		return false
	}

	for _, sp := range specs {
		if time.Now().After(candDeadline) || (ctx != nil && ctx.Err() != nil) {
			break
		}
		b.restorePlanState(clonePlanState(initState))
		cand := b.planCandidateOrders(ctx, state, playerID, snap, sp.pol, sp)
		// Never allow tactical lookahead candidates to cancel a basePlan macro hive build.
		if basePlan.hasBuiltHive && !cand.hasBuiltHive {
			continue
		}
		cand.orderSig = hashOrderSlice(cand.orders)
		if !isDup(cand) {
			cand.simOrders = arenaOrdersToSim(baseSim, playerID, cand.orders)
			cands = append(cands, cand)
		}
	}

	if len(cands) <= 1 || time.Now().After(searchDeadline) {
		return basePlan
	}

	initScoreEst := b.mem.estimateEnemyScores(state, playerID, snap.ownHives)
	heroBankedStart := float64(state.PlayerFlowers(playerID))

	type scoredCand = scoredCandidate
	scores := make([]scoredCand, len(cands))
	for i := range scores {
		scores[i] = scoredCand{idx: i, score: -math.MaxFloat64}
	}

	// CRN seeds so all candidates face identical turn-0 shuffles and RNG sequences.
	crnSeed1 := uint64(state.Turn)*0x9e3779b97f4a7c15 + 0x517cc1b727220a95
	crnSeed2 := uint64(state.Turn)*0xbf58476d1ce4e5b9 + 0x94d049bb133111eb

	baseAntiRush := state.NumPlayers == 2 && (snap.basePol.intel.hasEarlyRush || snap.basePol.intel.hasStunAggro)

	evalCandidate := func(c plannedCandidate, horizon int, seed uint64, mode oppMode, workSim *simState) (float64, float64) {
		baseSim.cloneInto(workSim)
		workSim.rebuildUnits()
		rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))

		var ordersBuf [6][]simOrder
		for turnStep := 0; turnStep < horizon && !workSim.gameOver; turnStep++ {
			workSim.rebuildUnits()
			for p := 0; p < workSim.numPlayers; p++ {
				if p == playerID {
					if turnStep == 0 {
						ordersBuf[p] = c.simOrders
					} else {
						// Uniform continuation policy so Turn 1..H-1 compares Turn-0 choices fairly.
						ordersBuf[p] = fastRolloutDecide(
							workSim, playerID, true,
							baseAntiRush, false, false, false,
							oppModeEcon, ordersBuf[p],
						)
					}
				} else {
					ordersBuf[p] = fastRolloutDecide(
						workSim, p, false,
						false, false, false, false,
						mode, ordersBuf[p],
					)
				}
			}
			workSim.step(ordersBuf, rng)
		}
		return evalSimState(workSim, playerID, heroBankedStart, initScoreEst)
	}

	workSim := &simState{}

	// Pass 1: 4-turn horizon across all unique candidates.
	basePrior := 2.40
	if state.NumPlayers == 2 {
		basePrior = 1.25
	}
	pass1Horizon := min(4, max(1, int(snap.remTurns)))
	evaluatedCount := 0
	for i, c := range cands {
		if i > 0 && time.Now().After(searchDeadline) {
			break
		}
		if state.NumPlayers == 2 {
			e1, a1 := evalCandidate(c, pass1Horizon, crnSeed1, oppModeEcon, workSim)
			e2, a2 := e1, a1
			if !time.Now().After(searchDeadline) {
				e2, a2 = evalCandidate(c, pass1Horizon, crnSeed2, oppModeEcon, workSim)
			}
			econAvg := 0.5 * (e1 + e2)
			rushAvg := econAvg
			if !time.Now().After(searchDeadline) {
				r1, _ := evalCandidate(c, pass1Horizon, crnSeed1, oppModeRush, workSim)
				r2 := r1
				if !time.Now().After(searchDeadline) {
					r2, _ = evalCandidate(c, pass1Horizon, crnSeed2, oppModeRush, workSim)
				}
				rushAvg = 0.5 * (r1 + r2)
			}
			scores[i].score = 0.55*econAvg + 0.45*min(econAvg, rushAvg)
			scores[i].heroAbsEval = 0.5 * (a1 + a2)
		} else {
			f1, a1 := evalCandidate(c, pass1Horizon, crnSeed1, oppModeFFA, workSim)
			f2 := f1
			a2 := a1
			if !time.Now().After(searchDeadline) {
				f2, a2 = evalCandidate(c, pass1Horizon, crnSeed2, oppModeFFA, workSim)
			}
			scores[i].score = 0.5 * (f1 + f2)
			scores[i].heroAbsEval = 0.5 * (a1 + a2)
		}
		evaluatedCount++
	}

	if evaluatedCount <= 1 {
		return basePlan
	}
	// Stability prior on base heuristic so small Monte Carlo noise does not override it.
	scores[0].score += basePrior

	ranked := slices.Clone(scores[:evaluatedCount])
	slices.SortFunc(ranked, func(a, b scoredCand) int {
		if c := cmp.Compare(b.score, a.score); c != 0 {
			return c
		}
		return cmp.Compare(a.idx, b.idx)
	})

	// Pass 2: Iterative deepening to 8 turns (or 6 if >= 24 own bees) on top 4 contenders,
	// always including idx == 0 (basePlan) so all contenders are compared at the same horizon.
	pass2Horizon := 8
	if len(snap.ownBees) >= 24 || state.NumPlayers >= 5 {
		pass2Horizon = 6
	}
	if int(snap.remTurns) < pass2Horizon {
		pass2Horizon = int(snap.remTurns)
	}
	if pass2Horizon > pass1Horizon && time.Until(searchDeadline) >= 25*time.Millisecond {
		topK := min(4, len(ranked))
		pass2List := make([]scoredCand, 0, topK)
		hasBase := false
		for k := 0; k < topK; k++ {
			if ranked[k].idx == 0 {
				hasBase = true
			}
			pass2List = append(pass2List, ranked[k])
		}
		if !hasBase && topK > 0 {
			for k := topK; k < len(ranked); k++ {
				if ranked[k].idx == 0 {
					pass2List[topK-1] = ranked[k]
					break
				}
			}
		}

		pass2Done := make([]scoredCand, 0, len(pass2List))
		for _, candRank := range pass2List {
			if time.Now().After(searchDeadline) {
				break
			}
			idx := candRank.idx
			c := cands[idx]
			if state.NumPlayers == 2 {
				e1, a1 := evalCandidate(c, pass2Horizon, crnSeed1, oppModeEcon, workSim)
				if time.Now().After(searchDeadline) {
					break
				}
				e2, a2 := evalCandidate(c, pass2Horizon, crnSeed2, oppModeEcon, workSim)
				if time.Now().After(searchDeadline) {
					break
				}
				r1, _ := evalCandidate(c, pass2Horizon, crnSeed1, oppModeRush, workSim)
				if time.Now().After(searchDeadline) {
					break
				}
				r2, _ := evalCandidate(c, pass2Horizon, crnSeed2, oppModeRush, workSim)
				econAvg := 0.5 * (e1 + e2)
				rushAvg := 0.5 * (r1 + r2)
				comb := 0.55*econAvg + 0.45*min(econAvg, rushAvg)
				pass2Done = append(pass2Done, scoredCand{idx: idx, score: comb, heroAbsEval: 0.5 * (a1 + a2)})
			} else {
				f1, a1 := evalCandidate(c, pass2Horizon, crnSeed1, oppModeFFA, workSim)
				if time.Now().After(searchDeadline) {
					break
				}
				f2, a2 := evalCandidate(c, pass2Horizon, crnSeed2, oppModeFFA, workSim)
				pass2Done = append(pass2Done, scoredCand{idx: idx, score: 0.5 * (f1 + f2), heroAbsEval: 0.5 * (a1 + a2)})
			}
		}
		// Only replace rankings if all selected contenders completed Pass 2.
		if len(pass2Done) == len(pass2List) {
			for k := range pass2Done {
				if pass2Done[k].idx == 0 {
					pass2Done[k].score += basePrior
					break
				}
			}
			slices.SortFunc(pass2Done, func(a, b scoredCand) int {
				if c := cmp.Compare(b.score, a.score); c != 0 {
					return c
				}
				return cmp.Compare(a.idx, b.idx)
			})
			ranked = pass2Done
		}
	}

	tolCap := 1.15
	if state.NumPlayers == 2 {
		tolCap = 0.90
	}
	bestIdx := b.selectCandidateIndex(ranked, tolCap)
	return cands[bestIdx]
}

// selectCandidateIndex picks among near-optimal candidates (within ~1.5% of best, bounded by maxTolCap)
// using low-temperature softmax sampled from the match's crypto/rand-seeded PRNG.
type scoredCandidate struct {
	idx         int
	score       float64
	heroAbsEval float64
}

func (b *Bot) selectCandidateIndex(ranked []scoredCandidate, maxTolCap float64) int {
	if len(ranked) == 0 {
		return 0
	}
	best := ranked[0]
	scale := max(15.0, math.Abs(best.score), best.heroAbsEval)
	tol := min(0.015*scale, maxTolCap)
	if best.idx == 0 {
		// Prevent softmax from diluting a winning basePlan with weaker tactical overrides
		// that only fall inside tol due to basePrior padding.
		tol = min(tol, 0.55)
	}
	if tol <= 0 || len(ranked) == 1 {
		return best.idx
	}

	eligible := make([]scoredCandidate, 0, len(ranked))
	for _, c := range ranked {
		if best.score-c.score <= tol {
			eligible = append(eligible, c)
		}
	}
	if len(eligible) <= 1 {
		return best.idx
	}

	temp := max(0.20, 0.25*tol)
	weights := make([]float64, len(eligible))
	totalW := 0.0
	for i, c := range eligible {
		w := math.Exp((c.score - best.score) / temp)
		weights[i] = w
		totalW += w
	}
	if totalW <= 0 || math.IsNaN(totalW) || math.IsInf(totalW, 0) {
		return best.idx
	}
	if b.rng == nil {
		b.rng = newMatchRNG()
	}
	r := b.rng.Float64() * totalW
	acc := 0.0
	for i, w := range weights {
		acc += w
		if r <= acc {
			return eligible[i].idx
		}
	}
	return eligible[len(eligible)-1].idx
}

// evalSimState evaluates a rollout terminal/horizon state for playerID.
// Returns (relativeObjective, heroAbsoluteEstateValue).
func evalSimState(
	s *simState,
	playerID int,
	heroBankedStart float64,
	initScoreEst map[int]float64,
) (float64, float64) {
	s.rebuildUnits()
	remTurns := uint(1000)
	if s.rules.MaxTurns > 0 {
		if s.turn >= s.rules.MaxTurns {
			remTurns = 0
		} else {
			remTurns = s.rules.MaxTurns - s.turn
		}
	}

	estates := [6]float64{}
	totals := [6]float64{}

	for p := 0; p < s.numPlayers; p++ {
		dist := s.ensureDepositDist(p)
		bankedDelta := float64(s.resources[p]) - float64(s.initResources[p])

		carrierVal := 0.0
		beeVal := 0.0
		if !s.gameOver && remTurns > 24 {
			horizonScale := min(1.0, float64(remTurns-24)/140.0)
			satBees := max(8, len(s.hivesScratch[p])*6+4)
			underSatWorth := float64(s.rules.BeeCost) * 0.98 * horizonScale
			overSatWorth := float64(s.rules.BeeCost) * 0.85 * horizonScale
			for bi := range s.beesScratch[p] {
				if bi < satBees {
					beeVal += underSatWorth
				} else {
					beeVal += overSatWorth
				}
			}
		}
		for _, bIdx := range s.beesScratch[p] {
			if (s.cells[bIdx].flags & simFlagHasFlower) == 0 {
				continue
			}
			if s.gameOver {
				continue
			}
			d := int(dist[bIdx])
			if d+1 > int(remTurns) || d >= 1000 {
				continue
			}
			cv := 0.68 - 0.04*float64(d)
			if d == 0 {
				cv = 0.85
			}
			if cv < 0.15 {
				cv = 0.15
			}
			// Discount if an empty enemy stands adjacent.
			adjEnemy := false
			for dir := range 6 {
				nIdx := s.layout.neighbors[bIdx][dir]
				if nIdx >= 0 && s.cells[nIdx].entType == simEntBee && int(s.cells[nIdx].player) != p && (s.cells[nIdx].flags&simFlagHasFlower) == 0 {
					adjEnemy = true
					break
				}
			}
			if adjEnemy {
				cv *= 0.55
			}
			carrierVal += cv
		}

		hiveVal := 0.0
		if !s.gameOver && remTurns > 25 {
			hiveHorizon := min(1.0, float64(remTurns-25)/100.0)
			ranchMult := min(2.8, float64(remTurns)/120.0)
			baseHiveWorth := float64(s.rules.HiveCost+s.rules.BeeCost) * 1.05 * hiveHorizon
			// Credit each hive plus alive fields adjacent/near player p's hives (d=1..2).
			hiveVal += float64(len(s.hivesScratch[p])) * baseHiveWorth
			for _, hvIdx := range s.hivesScratch[p] {
				for dir := range 6 {
					nIdx := s.layout.neighbors[hvIdx][dir]
					if nIdx < 0 {
						continue
					}
					nc := s.cells[nIdx]
					if nc.terrain == simTerrainField && nc.resources > 0 && nc.entType == simEntBee && int(nc.player) == p {
						hiveVal += 0.65
					}
				}
			}
			for _, fIdx := range s.layout.fieldCells {
				fc := s.cells[fIdx]
				if fc.resources == 0 {
					continue
				}
				fPos := s.layout.idxToCoords[fIdx]
				bestD := 999
				for _, hvIdx := range s.hivesScratch[p] {
					if d := fPos.Distance(s.layout.idxToCoords[hvIdx]); d < bestD {
						bestD = d
					}
				}
				switch bestD {
				case 1:
					hiveVal += ranchMult
				case 2:
					hiveVal += 0.40 * ranchMult
				}
			}
		}

		estates[p] = bankedDelta + carrierVal + beeVal + hiveVal
		baseStanding := initScoreEst[p]
		if p == playerID {
			baseStanding = heroBankedStart
		}
		totals[p] = baseStanding + estates[p]
	}

	heroEstate := estates[playerID]
	if s.numPlayers <= 1 {
		return heroEstate, max(0.0, totals[playerID])
	}
	if s.numPlayers == 2 {
		oppID := 1 - playerID
		return heroEstate - estates[oppID], max(15.0, totals[playerID])
	}

	// 3P-6P FFA Top-2 survival evaluation.
	var oppTotalsBuf [6]float64
	nOpps := 0
	bestOppEstate := -1e9
	for p := 0; p < s.numPlayers; p++ {
		if p == playerID {
			continue
		}
		oppTotalsBuf[nOpps] = totals[p]
		nOpps++
		if estates[p] > bestOppEstate {
			bestOppEstate = estates[p]
		}
	}
	oppTotals := oppTotalsBuf[:nOpps]
	slices.SortFunc(oppTotals, func(a, b float64) int { return cmp.Compare(b, a) })
	// Bubble target: 2nd-best opponent (top-2 threshold is staying ahead of the 2nd-best rival in a 3P+ lobby!).
	bubbleOppTotal := oppTotals[0]
	if len(oppTotals) >= 2 {
		bubbleOppTotal = oppTotals[1]
	}
	survivalMargin := totals[playerID] - bubbleOppTotal

	if s.numPlayers == 3 {
		score := heroEstate + 0.45*survivalMargin - 0.12*bestOppEstate
		return score, max(15.0, totals[playerID])
	}

	// 4P-6P crossfire & sandwiched-hive penalties + Rank #2 bubble protection.
	crossfirePen := 0.0
	if !s.gameOver {
		for _, bIdx := range s.beesScratch[playerID] {
			var oppMask uint8
			for d1 := range 6 {
				n1 := s.layout.neighbors[bIdx][d1]
				if n1 < 0 {
					continue
				}
				c1 := s.cells[n1]
				if c1.entType == simEntBee && int(c1.player) != playerID && c1.player >= 0 && int(c1.player) < 6 {
					oppMask |= uint8(1) << uint(c1.player)
				}
				for d2 := range 6 {
					n2 := s.layout.neighbors[n1][d2]
					if n2 < 0 {
						continue
					}
					c2 := s.cells[n2]
					if c2.entType == simEntBee && int(c2.player) != playerID && c2.player >= 0 && int(c2.player) < 6 {
						oppMask |= uint8(1) << uint(c2.player)
					}
				}
			}
			if bits.OnesCount8(oppMask) >= 2 {
				if (s.cells[bIdx].flags & simFlagHasFlower) != 0 {
					crossfirePen += 0.85
				} else {
					crossfirePen += 0.30
				}
			}
		}
		if remTurns > 25 {
			heroBees := len(s.beesScratch[playerID])
			heroHives := len(s.hivesScratch[playerID])
			for _, hvIdx := range s.hivesScratch[playerID] {
				hvPos := s.layout.idxToCoords[hvIdx]
				nearRivals := 0
				largerNearRivals := 0
				for p := 0; p < s.numPlayers; p++ {
					if p == playerID {
						continue
					}
					nearThis := false
					for _, ehIdx := range s.hivesScratch[p] {
						if hvPos.Distance(s.layout.idxToCoords[ehIdx]) <= 4 {
							nearThis = true
							break
						}
					}
					if nearThis {
						nearRivals++
						if len(s.beesScratch[p]) > heroBees || len(s.hivesScratch[p]) > heroHives {
							largerNearRivals++
						}
					}
				}
				if nearRivals >= 2 {
					crossfirePen += 3.5
					if largerNearRivals >= 2 {
						crossfirePen += 2.0
					}
				}
			}
		}
	}

	var score float64
	if remTurns > 150 && !s.gameOver {
		score = heroEstate - crossfirePen + 0.45*survivalMargin + 4.0*math.Tanh(survivalMargin/18.0) - 0.12*bestOppEstate
	} else {
		oppLeadW := 0.10
		if survivalMargin > 6.0 {
			oppLeadW = 0.03
		}
		score = heroEstate - crossfirePen + 0.60*survivalMargin + 9.0*math.Tanh(survivalMargin/12.0) - oppLeadW*bestOppEstate
	}
	if s.gameOver || remTurns <= 25 {
		score += 14.0 * math.Tanh(survivalMargin/5.0)
		if s.gameOver {
			if survivalMargin > 0 {
				score += 10.0
			} else if survivalMargin < 0 {
				score -= 10.0
			}
		}
	}
	return score, max(15.0, totals[playerID])
}

func clonePlanState(st botPlanState) botPlanState {
	cloneBool := func(m map[arena.Coords]bool) map[arena.Coords]bool {
		cp := make(map[arena.Coords]bool, len(m))
		for k, v := range m {
			cp[k] = v
		}
		return cp
	}
	var dCp map[arena.Coords]detourEntry
	if len(st.recentDetourFrom) > 0 {
		dCp = make(map[arena.Coords]detourEntry, len(st.recentDetourFrom))
		for k, v := range st.recentDetourFrom {
			dCp[k] = v
		}
	}
	var mCp map[arena.Coords]detourEntry
	if len(st.lastMoveFrom) > 0 {
		mCp = make(map[arena.Coords]detourEntry, len(st.lastMoveFrom))
		for k, v := range st.lastMoveFrom {
			mCp[k] = v
		}
	}
	return botPlanState{
		lockedHarvesters:  cloneBool(st.lockedHarvesters),
		lockedCollectors:  cloneBool(st.lockedCollectors),
		activeCollectors:  cloneBool(st.activeCollectors),
		lastHiveAnchor:    st.lastHiveAnchor,
		hasLastHiveAnchor: st.hasLastHiveAnchor,
		recentDetourTurn:  st.recentDetourTurn,
		recentDetourFrom:  dCp,
		lastMoveTurn:      st.lastMoveTurn,
		lastMoveFrom:      mCp,
	}
}
