package bot

import "NPC/internal/arena"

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
	enemyOnOwnRing := false
	for _, hv := range ownHives {
		if enemyBeeNear(hv, enemyBees, 2) {
			enemyOnOwnRing = true
		}
		if enemyBeeNear(hv, enemyBees, 5) {
			enemyNearOwnHive = true
			break
		}
	}
	if !intel.hasEarlyRush && pol.is2P && state.Turn <= 80 && enemyOnOwnRing && intel.maxAggressionRate >= 0.14 {
		intel.hasEarlyRush = true
		pol.intel.hasEarlyRush = true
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

	// 2. Counter Early-Rush & Hyper-Stun-Aggro opponents: route carriers & mobile bees more cautiously around
	//    stun clusters, protect early bee parity before rushing Hive #2, and stop futile stun-wars/chases.
	if intel.hasStunAggro || (pol.is2P && intel.hasEarlyRush) {
		if enemyNearOwnHive || enemyOnOwnRing {
			pol.guardBonus = max(pol.guardBonus, 1)
			pol.hiveDefenseRadius = max(pol.hiveDefenseRadius, 4)
		}
		if pol.is2P {
			pol.allowIdleEnemyHarass = false
			pol.carrierSafetyMult = max(pol.carrierSafetyMult, 1.14)
			pol.enemyClusterPenalty += 2.5
			if ownHiveCount == 1 && ownBeeCount < 5 && (intel.hasEarlyRush || enemyOnOwnRing) {
				pol.minBeesSecondHiveRich = max(pol.minBeesSecondHiveRich, 5)
			}
			if state.Turn < 250 {
				pol.interceptSwingNum = min(pol.interceptSwingNum, 325.0)
				pol.interceptMaxChase = min(pol.interceptMaxChase, 3)
			}
			// Counter-punch once we repel the rush and hold bee parity or advantage.
			if intel.hasEarlyRush && ownBeeCount >= max(6, intel.maxOppBees) && state.Turn >= 80 {
				pol.enemySeedDenyMaxOppDist = max(pol.enemySeedDenyMaxOppDist, 6)
			}
		} else {
			pol.carrierSafetyMult = max(pol.carrierSafetyMult, 1.08)
			pol.enemyClusterPenalty += 2.0
			if pol.isCrowded5P6P {
				pol.interceptMaxChase = min(pol.interceptMaxChase, 2)
			}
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
