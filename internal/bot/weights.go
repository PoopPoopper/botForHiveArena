package bot

// Centralized tunable strategy parameters and player-count presets for NPC v3.

// botPolicy centralizes player-count-aware strategy parameters (1P, 2P, 3P, 4P, 5P, 6P)
// plus online opponent-adaptation modifiers derived strictly from live FOV observations.
type botPolicy struct {
	isSolo                     bool
	is2P                       bool
	is3P4P                     bool
	isCrowded5P6P              bool
	isFFA                      bool
	minBeesSecondHive          int
	minBeesSecondHiveRich      int
	minBeesThirdPlusHive       int
	hiveStepBees               int
	maxTargetHives             int
	richnessHiveDivisor        float64
	hardBeeCap                 int
	localRemoteRadius          int
	enemySeedDenyMaxOppDist    int
	enemySeedDenyMinOwnDist    int
	campRegrowWindow           uint
	campEnemyGuardRadius       int
	stealBaseVal               float64
	stealDepositBonus          float64
	interceptMaxChase          int
	interceptMaxHome           int
	interceptSwingNum          float64
	oscillationPenalty         float64
	enemyClusterPenalty        float64
	crossfireHivePenalty       float64
	centralClusterFieldPenalty float64
	allowIdleEnemyHarass       bool
	wallEnemyHiveSlots         bool
	wallChokePoints            bool

	// Dynamic online adaptation modifiers (populated per turn from live FOV intel).
	intel             lobbyIntel
	spawnMargin       float64
	beeFloorBonus     int
	guardBonus        int
	blockerBonus      int
	hiveDefenseRadius int
	carrierSafetyMult float64
	hiveInfraBonus    float64
	dominantOpp       int
	protectLead2P     bool
	flankSign         int
	chokeWallMinAdv   float64
}

func policyForGame(numPlayers int) botPolicy {
	switch {
	case numPlayers <= 1:
		return botPolicy{
			isSolo:                  true,
			minBeesSecondHive:       5,
			minBeesSecondHiveRich:   5,
			minBeesThirdPlusHive:    5,
			hiveStepBees:            3,
			maxTargetHives:          3,
			richnessHiveDivisor:     4.5,
			hardBeeCap:              12,
			localRemoteRadius:       10,
			enemySeedDenyMaxOppDist: 0,
			enemySeedDenyMinOwnDist: infDist,
			campRegrowWindow:        4,
			campEnemyGuardRadius:    0,
			stealBaseVal:            180.0,
			stealDepositBonus:       45.0,
			interceptMaxChase:       3,
			interceptMaxHome:        7,
			interceptSwingNum:       260.0,
			oscillationPenalty:      5.0,
			enemyClusterPenalty:     6.0,
			allowIdleEnemyHarass:    false,
			spawnMargin:             1.08,
			hiveDefenseRadius:       3,
			carrierSafetyMult:       1.0,
			dominantOpp:             -1,
		}
	case numPlayers == 2:
		// 2P Zero-Sum Duel: disciplined high-ROI hive scaling (up to 6 hives), high bee parity
		// ceiling (44), aggressive carrier steal/denial trades, and strict final-150-turn lead protection.
		return botPolicy{
			is2P:                       true,
			minBeesSecondHive:          5,
			minBeesSecondHiveRich:      4,
			minBeesThirdPlusHive:       7,
			hiveStepBees:               4,
			maxTargetHives:             9,
			richnessHiveDivisor:        2.35,
			hardBeeCap:                 48,
			localRemoteRadius:          12,
			enemySeedDenyMaxOppDist:    5,
			enemySeedDenyMinOwnDist:    3,
			campRegrowWindow:           5,
			campEnemyGuardRadius:       2,
			stealBaseVal:               270.0,
			stealDepositBonus:          70.0,
			interceptMaxChase:          4,
			interceptMaxHome:           9,
			interceptSwingNum:          360.0,
			oscillationPenalty:         7.0,
			enemyClusterPenalty:        6.0,
			crossfireHivePenalty:       0.0,
			centralClusterFieldPenalty: 0.0,
			allowIdleEnemyHarass:       true,
			wallEnemyHiveSlots:         false,
			wallChokePoints:            true,
			spawnMargin:                1.06,
			hiveDefenseRadius:          3,
			carrierSafetyMult:          1.0,
			dominantOpp:                -1,
		}
	case numPlayers == 3:
		// 3P Multi-Front Economy & Third-Party Punish: fast safe expansion avoiding crossfire tie-breaks,
		// avoid 1v1 attrition wars against non-leaders, and focus harassers/stealers on dominantOpponent.
		return botPolicy{
			is3P4P:                     true,
			isFFA:                      true,
			minBeesSecondHive:          5,
			minBeesSecondHiveRich:      4,
			minBeesThirdPlusHive:       7,
			hiveStepBees:               4,
			maxTargetHives:             8,
			richnessHiveDivisor:        2.65,
			hardBeeCap:                 40,
			localRemoteRadius:          10,
			enemySeedDenyMaxOppDist:    3,
			enemySeedDenyMinOwnDist:    5,
			campRegrowWindow:           4,
			campEnemyGuardRadius:       2,
			stealBaseVal:               205.0,
			stealDepositBonus:          50.0,
			interceptMaxChase:          3,
			interceptMaxHome:           6,
			interceptSwingNum:          270.0,
			oscillationPenalty:         7.2,
			enemyClusterPenalty:        7.0,
			crossfireHivePenalty:       4.0,
			centralClusterFieldPenalty: 2.0,
			allowIdleEnemyHarass:       true,
			wallChokePoints:            true,
			spawnMargin:                1.05,
			hiveDefenseRadius:          3,
			carrierSafetyMult:          1.0,
			dominantOpp:                -1,
		}
	case numPlayers == 4:
		// 4P Multi-Front Economy: build 4-6 zero-travel hive ranches preferring clean wings away from
		// 2+ distinct rivals; punish the scoreboard leader while keeping bee economy efficient.
		return botPolicy{
			is3P4P:                     true,
			isFFA:                      true,
			minBeesSecondHive:          5,
			minBeesSecondHiveRich:      4,
			minBeesThirdPlusHive:       7,
			hiveStepBees:               4,
			maxTargetHives:             8,
			richnessHiveDivisor:        2.40,
			hardBeeCap:                 36,
			localRemoteRadius:          10,
			enemySeedDenyMaxOppDist:    3,
			enemySeedDenyMinOwnDist:    4,
			campRegrowWindow:           4,
			campEnemyGuardRadius:       2,
			stealBaseVal:               195.0,
			stealDepositBonus:          45.0,
			interceptMaxChase:          3,
			interceptMaxHome:           5,
			interceptSwingNum:          255.0,
			oscillationPenalty:         7.5,
			enemyClusterPenalty:        7.5,
			crossfireHivePenalty:       6.5,
			centralClusterFieldPenalty: 4.5,
			allowIdleEnemyHarass:       false,
			wallChokePoints:            true,
			spawnMargin:                1.05,
			hiveDefenseRadius:          3,
			carrierSafetyMult:          1.0,
			dominantOpp:                -1,
		}
	case numPlayers == 5:
		// 5P Crowded Asymmetric Arena (no rotational symmetry -> pure FOV scouting early):
		// spawn Bee #5-#6 to uncover 4-5 field clusters before locking Hive #2, then staff
		// zero-travel ranches cleanly with anti-cluster stun-lock avoidance.
		return botPolicy{
			isCrowded5P6P:              true,
			isFFA:                      true,
			minBeesSecondHive:          5,
			minBeesSecondHiveRich:      5,
			minBeesThirdPlusHive:       7,
			hiveStepBees:               4,
			maxTargetHives:             7,
			richnessHiveDivisor:        2.65,
			hardBeeCap:                 34,
			localRemoteRadius:          10,
			enemySeedDenyMaxOppDist:    3,
			enemySeedDenyMinOwnDist:    4,
			campRegrowWindow:           4,
			campEnemyGuardRadius:       2,
			stealBaseVal:               190.0,
			stealDepositBonus:          44.0,
			interceptMaxChase:          3,
			interceptMaxHome:           5,
			interceptSwingNum:          250.0,
			oscillationPenalty:         8.2,
			enemyClusterPenalty:        8.5,
			crossfireHivePenalty:       5.0,
			centralClusterFieldPenalty: 3.0,
			allowIdleEnemyHarass:       false,
			wallChokePoints:            true,
			spawnMargin:                1.07,
			hiveDefenseRadius:          3,
			carrierSafetyMult:          1.03,
			dominantOpp:                -1,
		}
	default: // 6P High-Density Crowded Arena
		return botPolicy{
			isCrowded5P6P:              true,
			isFFA:                      true,
			minBeesSecondHive:          5,
			minBeesSecondHiveRich:      4,
			minBeesThirdPlusHive:       7,
			hiveStepBees:               4,
			maxTargetHives:             7,
			richnessHiveDivisor:        2.55,
			hardBeeCap:                 32,
			localRemoteRadius:          8,
			enemySeedDenyMaxOppDist:    3,
			enemySeedDenyMinOwnDist:    4,
			campRegrowWindow:           4,
			campEnemyGuardRadius:       2,
			stealBaseVal:               180.0,
			stealDepositBonus:          40.0,
			interceptMaxChase:          2,
			interceptMaxHome:           4,
			interceptSwingNum:          235.0,
			oscillationPenalty:         9.0,
			enemyClusterPenalty:        10.0,
			crossfireHivePenalty:       8.0,
			centralClusterFieldPenalty: 7.0,
			allowIdleEnemyHarass:       false,
			wallChokePoints:            true,
			spawnMargin:                1.09,
			hiveDefenseRadius:          3,
			carrierSafetyMult:          1.05,
			dominantOpp:                -1,
		}
	}
}
func (p botPolicy) minBeesForNextHive(ownHiveCount int) int {
	step := p.hiveStepBees
	if step <= 0 {
		step = 4
	}
	if ownHiveCount <= 1 {
		return p.minBeesSecondHive
	}
	return p.minBeesThirdPlusHive + (ownHiveCount-2)*step
}
