package bot

import (
	"cmp"
	"context"
	"math/rand/v2"
	"slices"
	"time"

	"NPC/internal/arena"
)

func (b *Bot) buildEndgameSpecs(state *arena.GameState, snap *turnSnapshot) []planSpec {
	basePol := snap.basePol
	specs := make([]planSpec, 0, 8)

	// 1. Deposit & relay maximization (high carrier safety + zero idle harass).
	{
		p := basePol
		p.allowIdleEnemyHarass = false
		p.carrierSafetyMult = max(p.carrierSafetyMult, 1.18)
		p.guardBonus += 1
		specs = append(specs, planSpec{name: "eg-deposit-relay", pol: p, antiRush: true, relaySprint: true})
	}

	// 2. All-in carrier denial & stealing (divert spare empty bees to intercept/block enemy deposits).
	if len(snap.enemyBees) > 0 {
		p := basePol
		p.allowIdleEnemyHarass = true
		p.stealBaseVal *= 1.30
		p.stealDepositBonus *= 1.25
		p.interceptMaxChase = max(p.interceptMaxChase, 5)
		p.interceptSwingNum *= 1.25
		specs = append(specs, planSpec{name: "eg-denial-allin", pol: p, aggro: true, allInDenial: true})
	}

	// 3. Steal-first order priority (emit high-confidence steals ahead of uncontested moves).
	if len(snap.enemyBees) > 0 {
		p := basePol
		p.stealBaseVal *= 1.15
		specs = append(specs, planSpec{name: "eg-steal-first", pol: p, stealFirstOrder: true, aggro: true})
	}

	// 4. Lead-protect / Top-2 safe banking.
	{
		p := basePol
		p.protectLead2P = true
		p.allowIdleEnemyHarass = false
		p.carrierSafetyMult = max(p.carrierSafetyMult, 1.25)
		p.guardBonus += 2
		specs = append(specs, planSpec{name: "eg-lead-protect", pol: p, antiRush: true})
	}

	// 5. Symmetric flank variation in case multiple enemy carriers/fields tie.
	if len(snap.ownBees) >= 3 {
		pCW := basePol
		pCW.flankSign = 1
		specs = append(specs, planSpec{name: "eg-flank-cw", pol: pCW})

		pCCW := basePol
		pCCW.flankSign = -1
		specs = append(specs, planSpec{name: "eg-flank-ccw", pol: pCCW})
	}

	return specs
}

// runEndgameSearch performs exact-horizon rollouts to MaxTurns for remTurns <= 25,
// scoring candidates strictly by terminal banked flowers (unbanked carried flowers = 0)
// and Top-2 survival margin.
func (b *Bot) runEndgameSearch(
	ctx context.Context,
	state *arena.GameState,
	playerID int,
	snap *turnSnapshot,
	basePlan plannedCandidate,
	initState botPlanState,
	searchDeadline time.Time,
) plannedCandidate {
	candBudget := time.Until(searchDeadline) / 3
	if candBudget > 70*time.Millisecond {
		candBudget = 70 * time.Millisecond
	}
	candDeadline := time.Now().Add(candBudget)

	baseSim := buildSimLayoutAndState(state, b.mem, playerID, snap.ownHives)
	baseSim.rebuildUnits()

	specs := b.buildEndgameSpecs(state, snap)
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
		cand.orderSig = hashOrderSlice(cand.orders)
		if !isDup(cand) {
			cand.simOrders = arenaOrdersToSim(baseSim, playerID, cand.orders)
			cands = append(cands, cand)
		}
	}

	if len(cands) <= 1 || time.Now().After(searchDeadline) {
		return basePlan
	}

	horizon := int(snap.remTurns)
	if horizon <= 0 {
		return basePlan
	}
	initScoreEst := b.mem.estimateEnemyScores(state, playerID, snap.ownHives)
	heroBankedStart := float64(state.PlayerFlowers(playerID))

	crnSeed1 := uint64(state.Turn)*0x9e3779b97f4a7c15 + 0xa0761d6478bd642f
	crnSeed2 := uint64(state.Turn)*0xbf58476d1ce4e5b9 + 0xe7037ed1a0b428db

	evalExact := func(c plannedCandidate, seed uint64, mode oppMode, workSim *simState) (float64, float64) {
		baseSim.cloneInto(workSim)
		workSim.rebuildUnits()
		rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))

		var ordersBuf [6][]simOrder
		for stepIdx := 0; stepIdx < horizon && !workSim.gameOver; stepIdx++ {
			workSim.rebuildUnits()
			for p := 0; p < workSim.numPlayers; p++ {
				if p == playerID {
					if stepIdx == 0 {
						ordersBuf[p] = c.simOrders
					} else {
						ordersBuf[p] = fastRolloutDecide(
							workSim, playerID, true,
							c.spec.antiRush, c.spec.aggro, false, true,
							oppModeEcon, ordersBuf[p],
						)
					}
				} else {
					ordersBuf[p] = fastRolloutDecide(
						workSim, p, false,
						false, false, false, true,
						mode, ordersBuf[p],
					)
				}
			}
			workSim.step(ordersBuf, rng)
		}
		return evalSimState(workSim, playerID, heroBankedStart, initScoreEst)
	}

	workSim := &simState{}
	ranked := make([]scoredCandidate, 0, len(cands))
	for i, c := range cands {
		if i > 0 && time.Now().After(searchDeadline) {
			break
		}
		if state.NumPlayers == 2 {
			e1, a1 := evalExact(c, crnSeed1, oppModeEcon, workSim)
			e2, a2 := e1, a1
			if !time.Now().After(searchDeadline) {
				e2, a2 = evalExact(c, crnSeed2, oppModeEcon, workSim)
			}
			econAvg := 0.5 * (e1 + e2)
			rushAvg := econAvg
			if !time.Now().After(searchDeadline) {
				r1, _ := evalExact(c, crnSeed1, oppModeRush, workSim)
				r2 := r1
				if !time.Now().After(searchDeadline) {
					r2, _ = evalExact(c, crnSeed2, oppModeRush, workSim)
				}
				rushAvg = 0.5 * (r1 + r2)
			}
			comb := 0.55*econAvg + 0.45*min(econAvg, rushAvg)
			if i == 0 {
				comb += 0.25
			}
			ranked = append(ranked, scoredCandidate{idx: i, score: comb, heroAbsEval: 0.5 * (a1 + a2)})
		} else {
			f1, a1 := evalExact(c, crnSeed1, oppModeFFA, workSim)
			f2 := f1
			a2 := a1
			if !time.Now().After(searchDeadline) {
				f2, a2 = evalExact(c, crnSeed2, oppModeFFA, workSim)
			}
			comb := 0.5 * (f1 + f2)
			if i == 0 {
				comb += 0.25
			}
			ranked = append(ranked, scoredCandidate{idx: i, score: comb, heroAbsEval: 0.5 * (a1 + a2)})
		}
	}

	if len(ranked) <= 1 {
		return basePlan
	}
	slices.SortFunc(ranked, func(a, b scoredCandidate) int {
		if c := cmp.Compare(b.score, a.score); c != 0 {
			return c
		}
		return cmp.Compare(a.idx, b.idx)
	})

	bestIdx := b.selectCandidateIndex(ranked, 0.35)
	return cands[bestIdx]
}
