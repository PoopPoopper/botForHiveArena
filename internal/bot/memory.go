package bot

import (
	"cmp"
	"context"
	"slices"
	"time"

	"NPC/internal/arena"
)

type knownHex struct {
	terrain           arena.Terrain
	resources         uint // effective estimate (observed + conservative out-of-FOV regrowth)
	observedResources uint // exact flower count when last directly seen in FOV
	lastSeenTurn      uint
	directlySeen      bool // true once directly observed in FOV; false if seed/symmetry-inferred
}

type prevEnemyCarry struct {
	player   int
	nearHive bool
}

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
	isSwarmBoomer  bool
	isFastExpander bool
	isPassiveLean  bool
}

// lobbyIntel summarizes live opponent archetypes observed in the current match.
type lobbyIntel struct {
	perOpp            map[int]opponentProfile
	hasSwarmBoomer    bool
	hasStunAggro      bool
	hasFastExpander   bool
	allPassiveLean    bool
	fastExpanderID    int
	maxAggressionRate float64
	maxBeeGrowthRate  float64
	maxOppHives       int
	maxOppBees        int
}

// mapMemory maintains persistent knowledge of discovered hexes, verified seed/symmetry-reconstructed
// full-map terrain, conservative simulated out-of-FOV flower regrowth, permanent enemy hive locations
// with ownership, opponent score estimates, recent enemy bee activity, and proven off-map coordinates.
type mapMemory struct {
	known             map[arena.Coords]knownHex
	outOfBounds       map[arena.Coords]bool
	enemyHives        map[arena.Coords]bool
	enemyHiveOwner    map[arena.Coords]int // -1 when inferred from seed/symmetry before sighting
	enemyActivity     map[arena.Coords]uint
	observedEnemyBees map[int]int
	observedEnemyWall map[arena.Coords]int
	enemyDepositsEst  map[int]int
	enemyPeakHives    map[int]int
	prevEnemyCarriers map[arena.Coords]prevEnemyCarry

	// Online opponent behavioral telemetry (derived strictly from FOV state diffs).
	enemyObservedBeeTurns map[int]int
	enemyStunsOnUs        map[int]int
	enemyStealsOnUs       map[int]int
	enemyHarassContacts   map[int]int
	enemyFirstHive2Turn   map[int]uint
	enemyLastBeeCount     map[int]int
	prevEnemyBees         map[arena.Coords]int
	prevOwnPlans          []ownTurnPlan

	// Early-round seed reconstruction & symmetry state.
	pendingMapNames []string
	seedAttempted   bool
	seedVerified    bool
	seedMap         *generatedMap
	sym            symmetryModel
	startHive      arena.Coords
	hasStartHive   bool
	startBees      []arena.Coords
	capturedStart  bool

	lastTurn    uint
	initialized bool
}

func newMapMemory() *mapMemory {
	return &mapMemory{
		known:             make(map[arena.Coords]knownHex, 512),
		outOfBounds:       make(map[arena.Coords]bool, 128),
		enemyHives:        make(map[arena.Coords]bool, 16),
		enemyHiveOwner:    make(map[arena.Coords]int, 16),
		enemyActivity:     make(map[arena.Coords]uint, 32),
		observedEnemyBees: make(map[int]int, 6),
		observedEnemyWall: make(map[arena.Coords]int, 32),
		enemyDepositsEst:      make(map[int]int, 6),
		enemyPeakHives:        make(map[int]int, 6),
		prevEnemyCarriers:     make(map[arena.Coords]prevEnemyCarry, 16),
		enemyObservedBeeTurns: make(map[int]int, 6),
		enemyStunsOnUs:        make(map[int]int, 6),
		enemyStealsOnUs:       make(map[int]int, 6),
		enemyHarassContacts:   make(map[int]int, 6),
		enemyFirstHive2Turn:   make(map[int]uint, 6),
		enemyLastBeeCount:     make(map[int]int, 6),
		prevEnemyBees:         make(map[arena.Coords]int, 32),
	}
}

func (m *mapMemory) reset() {
	clear(m.known)
	clear(m.outOfBounds)
	clear(m.enemyHives)
	clear(m.enemyHiveOwner)
	clear(m.enemyActivity)
	clear(m.observedEnemyBees)
	clear(m.observedEnemyWall)
	clear(m.enemyDepositsEst)
	clear(m.enemyPeakHives)
	clear(m.prevEnemyCarriers)
	clear(m.enemyObservedBeeTurns)
	clear(m.enemyStunsOnUs)
	clear(m.enemyStealsOnUs)
	clear(m.enemyHarassContacts)
	clear(m.enemyFirstHive2Turn)
	clear(m.enemyLastBeeCount)
	clear(m.prevEnemyBees)
	m.prevOwnPlans = nil
	m.seedAttempted = false
	m.seedVerified = false
	m.seedMap = nil
	m.sym = symmetryModel{}
	m.hasStartHive = false
	m.startBees = nil
	m.capturedStart = false
	m.initialized = false
}

// SetMapName records a single map string (e.g., "random:4826612787145169124") for verified
// early-round seed-based full map reconstruction.
func (m *mapMemory) SetMapName(mapName string) {
	if m == nil {
		return
	}
	if mapName == "" {
		m.pendingMapNames = nil
	} else {
		m.pendingMapNames = []string{mapName}
	}
	m.seedAttempted = false
	m.seedVerified = false
	m.seedMap = nil
}

// SetCandidateMapNames records an ordered list of candidate map strings discovered via GET /status;
// each candidate is verified 100% against Turn-0 FOV before applying.
func (m *mapMemory) SetCandidateMapNames(mapNames []string) {
	if m == nil {
		return
	}
	m.pendingMapNames = append([]string(nil), mapNames...)
	m.seedAttempted = false
	m.seedVerified = false
	m.seedMap = nil
}

// Update merges the current visible PlayerView into persistent memory, performs amortized
// early-round seed/symmetry full-map reconstruction (strictly verified against FOV), updates
// opponent score estimates, and applies conservative out-of-FOV regrowth projection.
func (m *mapMemory) Update(state *arena.GameState, playerID int) {
	m.UpdateWithContext(context.Background(), state, playerID)
}

func (m *mapMemory) UpdateWithContext(ctx context.Context, state *arena.GameState, playerID int) {
	if state == nil {
		return
	}

	// Reset memory if a new match starts on a reused Bot instance.
	if m.initialized && state.Turn < m.lastTurn {
		m.reset()
	}

	var ownEntities []arena.Coords
	var ownHivePos []arena.Coords
	var ownCarrierPos []arena.Coords
	seenEnemyBeesThisTurn := make(map[int]int, 6)
	seenEnemyHivesByOwner := make(map[int]int, 6)
	curEnemyCarriers := make(map[arena.Coords]prevEnemyCarry, 16)
	curEnemyBees := make(map[arena.Coords]int, 32)
	symContradiction := false

	// Capture starting hive & bees on Turn 0 (or earliest observed turn) for symmetry verification.
	if !m.capturedStart && state.Turn <= 1 {
		for pos, h := range state.Hexes {
			if h == nil || h.Entity == nil || h.Entity.Player != playerID {
				continue
			}
			switch h.Entity.Type {
			case arena.EntityHive:
				m.startHive = pos
				m.hasStartHive = true
			case arena.EntityBee:
				m.startBees = append(m.startBees, pos)
			}
		}
		if m.hasStartHive {
			slices.SortFunc(m.startBees, compareCoords)
			m.capturedStart = true
		}
	}

	for pos, h := range state.Hexes {
		if h == nil {
			continue
		}
		// Check if a direct FOV sighting contradicts a previously symmetry-inferred terrain.
		if prev, exists := m.known[pos]; exists && !prev.directlySeen && prev.terrain != h.Terrain {
			symContradiction = true
		}
		delete(m.outOfBounds, pos)
		m.known[pos] = knownHex{
			terrain:           h.Terrain,
			resources:         h.Resources,
			observedResources: h.Resources,
			lastSeenTurn:      state.Turn,
			directlySeen:      true,
		}
		if h.Entity != nil {
			if h.Entity.Player == playerID {
				ownEntities = append(ownEntities, pos)
				if h.Entity.Type == arena.EntityHive {
					ownHivePos = append(ownHivePos, pos)
				} else if h.Entity.Type == arena.EntityBee && h.Entity.HasFlower {
					ownCarrierPos = append(ownCarrierPos, pos)
				}
			} else if h.Entity.Type == arena.EntityHive {
				m.enemyHives[pos] = true
				m.enemyHiveOwner[pos] = h.Entity.Player
			} else if h.Entity.Type == arena.EntityBee {
				m.enemyActivity[pos] = state.Turn
				seenEnemyBeesThisTurn[h.Entity.Player]++
				curEnemyBees[pos] = h.Entity.Player
				if h.Entity.HasFlower {
					nearHive := false
					for _, n := range pos.Neighbours() {
						if nh := state.Hexes[n]; nh != nil && nh.Entity != nil &&
							nh.Entity.Type == arena.EntityHive && nh.Entity.Player == h.Entity.Player {
							nearHive = true
							break
						}
					}
					curEnemyCarriers[pos] = prevEnemyCarry{player: h.Entity.Player, nearHive: nearHive}
				}
			} else if h.Entity.Type == arena.EntityWall {
				m.observedEnemyWall[pos] = h.Entity.Player
			}
		}
	}

	// Online opponent aggression tracking: detect enemy steals & stuns from consecutive turn diffs,
	// plus count live enemy bee-turns and pressure contacts around our hives/carriers.
	if m.initialized && state.Turn == m.lastTurn+1 && len(m.prevOwnPlans) > 0 && len(m.prevEnemyBees) > 0 {
		for _, pl := range m.prevOwnPlans {
			// Find distinct enemy players who had a bee directly adjacent to pl.pos on lastTurn.
			var adjOpps [6]int
			adjCnt := 0
			for _, n := range pl.pos.Neighbours() {
				if ep, ok := m.prevEnemyBees[n]; ok {
					dup := false
					for k := 0; k < adjCnt; k++ {
						if adjOpps[k] == ep {
							dup = true
							break
						}
					}
					if !dup && adjCnt < len(adjOpps) {
						adjOpps[adjCnt] = ep
						adjCnt++
					}
				}
			}
			if adjCnt == 0 {
				continue
			}

			// Detect flower steal: our non-hive-adjacent carrier lost its flower this turn.
			if pl.hadFlower && !pl.adjOwnHv {
				checkPos := pl.pos
				if pl.orderType == arena.OrderMove {
					if dh := state.Hexes[pl.dest]; dh != nil && dh.Entity != nil &&
						dh.Entity.Player == playerID && dh.Entity.Type == arena.EntityBee {
						checkPos = pl.dest
					}
				}
				if ch := state.Hexes[checkPos]; ch != nil && ch.Entity != nil &&
					ch.Entity.Player == playerID && ch.Entity.Type == arena.EntityBee && !ch.Entity.HasFlower {
					// Prefer attributing steal to an adjacent enemy that now carries a flower.
					attributed := false
					for _, n := range pl.pos.Neighbours() {
						if ep, ok := m.prevEnemyBees[n]; ok {
							if nh := state.Hexes[n]; nh != nil && nh.Entity != nil &&
								nh.Entity.Player == ep && nh.Entity.Type == arena.EntityBee && nh.Entity.HasFlower {
								m.enemyStealsOnUs[ep]++
								attributed = true
								break
							}
						}
					}
					if !attributed {
						m.enemyStealsOnUs[adjOpps[0]]++
					}
					continue
				}
			}

			// Detect stun: our unambiguous MOVE into an empty hex or FORAGE on an alive field failed
			// with our bee staying at pl.pos and unchanged carry state while dest remained unoccupied.
			if ch := state.Hexes[pl.pos]; ch != nil && ch.Entity != nil &&
				ch.Entity.Player == playerID && ch.Entity.Type == arena.EntityBee && ch.Entity.HasFlower == pl.hadFlower {
				stunned := false
				if pl.orderType == arena.OrderMove {
					if dh := state.Hexes[pl.dest]; dh != nil && dh.Terrain.IsWalkable() && dh.Entity == nil {
						stunned = true
					}
				} else if pl.orderType == arena.OrderForage && !pl.hadFlower && ch.Terrain == arena.TerrainField && ch.Resources > 0 {
					stunned = true
				}
				if stunned {
					m.enemyStunsOnUs[adjOpps[0]]++
				}
			}
		}
	}
	for pos, ep := range curEnemyBees {
		m.enemyObservedBeeTurns[ep]++
		pressured := false
		for _, hv := range ownHivePos {
			if pos.Distance(hv) <= 2 {
				pressured = true
				break
			}
		}
		if !pressured {
			for _, cp := range ownCarrierPos {
				if pos.Distance(cp) <= 1 {
					pressured = true
					break
				}
			}
		}
		if pressured {
			m.enemyHarassContacts[ep]++
		}
	}
	m.prevEnemyBees = curEnemyBees
	m.prevOwnPlans = nil

	// Track enemy deposits: if an enemy bee carrying a flower adjacent to its hive last turn
	// is observed empty at the same hex this turn, credit an observed deposit.
	if m.initialized && state.Turn == m.lastTurn+1 {
		for pos, prev := range m.prevEnemyCarriers {
			if !prev.nearHive {
				continue
			}
			h := state.Hexes[pos]
			if h != nil && h.Entity != nil && h.Entity.Type == arena.EntityBee &&
				h.Entity.Player == prev.player && !h.Entity.HasFlower {
				m.enemyDepositsEst[prev.player]++
			}
		}
	}
	m.prevEnemyCarriers = curEnemyCarriers

	for oppID, cnt := range seenEnemyBeesThisTurn {
		m.enemyLastBeeCount[oppID] = cnt
		if cnt > m.observedEnemyBees[oppID] {
			m.observedEnemyBees[oppID] = cnt
		}
	}
	for _, owner := range m.enemyHiveOwner {
		if owner >= 0 {
			seenEnemyHivesByOwner[owner]++
		}
	}
	for oppID, cnt := range seenEnemyHivesByOwner {
		if cnt >= 2 && m.enemyFirstHive2Turn[oppID] == 0 {
			m.enemyFirstHive2Turn[oppID] = state.Turn
		}
		if cnt > m.enemyPeakHives[oppID] {
			m.enemyPeakHives[oppID] = cnt
		}
	}

	if symContradiction && m.sym.locked {
		m.disableSymmetryProjection()
	}

	// Any coordinate within FieldOfView of one of our own entities that is absent from
	// state.Hexes is guaranteed to be outside the map boundary.
	fov := state.Rules.FieldOfView
	if fov > 0 && len(ownEntities) > 0 {
		for _, pos := range ownEntities {
			markOutOfBoundsAround(pos, fov, state.Hexes, m.outOfBounds)
		}
	}

	// Layer 1: Early-round verified seed-based full-map reconstruction (Turns 0..3).
	if !m.seedAttempted && len(m.pendingMapNames) > 0 && state.Turn <= 3 && (ctx == nil || ctx.Err() == nil) {
		m.tryApplySeedMap(ctx, state, playerID)
	}

	// Layer 2: Exact geometric symmetry inference & projection (fallback when seed unavailable).
	// Allow up to Turn 60 to lock initial symmetry (and up to Turn 120 to upgrade even-radius 4P
	// partial rot180 symmetry into full 4-way mirror symmetry once cross-quadrant terrain is seen).
	if !m.seedVerified && !m.sym.disabled && state.NumPlayers > 1 && (ctx == nil || ctx.Err() == nil) {
		if (!m.sym.locked && state.Turn <= 60) || (m.sym.partial4P && state.Turn <= 120) {
			m.tryLockSymmetry(state)
		}
		if m.sym.locked {
			m.projectSymmetry(state)
		}
	}

	// Prune aged enemy bee sightings and conservatively project out-of-FOV field regrowth.
	if m.initialized && state.Turn > m.lastTurn {
		activityWindow := enemyActivityWindow(state.Rules.RegrowInterval)
		for pos, seenTurn := range m.enemyActivity {
			if state.Turn > seenTurn && state.Turn-seenTurn > activityWindow {
				delete(m.enemyActivity, pos)
			}
		}

		capFlowers := state.Rules.FieldFlowers
		if capFlowers == 0 {
			capFlowers = 8
		}
		var enemyHiveList []arena.Coords
		if state.NumPlayers > 1 && len(m.enemyHives) > 0 {
			enemyHiveList = m.knownEnemyHives()
		}
		for pos, kh := range m.known {
			if kh.lastSeenTurn == state.Turn || kh.terrain != arena.TerrainField {
				continue
			}
			if !kh.directlySeen {
				// Never-seen fields populated by verified seed mapgen start at capFlowers (8) on
				// Turn 0, while enemies actively drain their own side. Gently decay unvisited
				// enemy-side estimates (8 -> 2 by mid-game, -> 1 after Turn 160) so phantom
				// 8-flower enemy-home fields never lure early hive anchors or mobile harvesters
				// into enemy swarms, while keeping mid-map contesting active during early boom.
				if m.seedVerified && state.NumPlayers > 1 && len(enemyHiveList) > 0 && kh.resources > 1 {
					dEnemy := nearestDistance(pos, enemyHiveList)
					dOwn := infDist
					if m.hasStartHive {
						dOwn = pos.Distance(m.startHive)
					}
					decayed := capFlowers
					switch {
					case dEnemy < dOwn || dEnemy <= 5:
						if state.Turn > 35 {
							drop := (state.Turn - 35) / 14
							floorVal := uint(2)
							if state.Turn >= 160 {
								floorVal = 1
							}
							if drop >= capFlowers-floorVal {
								decayed = floorVal
							} else {
								decayed = capFlowers - drop
							}
						}
					case dEnemy <= dOwn+2:
						if state.Turn > 90 {
							drop := (state.Turn - 90) / 16
							floorVal := uint(2)
							if state.Turn >= 200 {
								floorVal = 1
							}
							if drop >= capFlowers-floorVal {
								decayed = floorVal
							} else {
								decayed = capFlowers - drop
							}
						}
					}
					if decayed < kh.resources {
						kh.resources = decayed
						kh.observedResources = decayed
						m.known[pos] = kh
					}
				}
				continue
			}
			if state.Rules.RegrowInterval == 0 || kh.observedResources == 0 || kh.observedResources >= capFlowers {
				continue
			}
			projected := m.projectedFieldResources(pos, kh, state.Turn, state.NumPlayers, state.Rules.RegrowInterval, capFlowers)
			if kh.resources != projected {
				kh.resources = projected
				m.known[pos] = kh
			}
		}
	}

	m.lastTurn = state.Turn
	m.initialized = true
}

func (m *mapMemory) tryApplySeedMap(ctx context.Context, state *arena.GameState, playerID int) {
	deadline := time.Now().Add(15 * time.Millisecond)
	var matchedMap *generatedMap
	matchedSlot := -1

	for _, name := range m.pendingMapNames {
		if (ctx != nil && ctx.Err() != nil) || time.Now().After(deadline) {
			// Budget hit before finishing candidates: retry next turn instead of marking attempted.
			return
		}
		seed, ok := parseRandomMapSeed(name)
		if !ok {
			continue
		}
		gm, generated := generateOfficialMap(ctx, state.NumPlayers, seed)
		if !generated {
			if ctx != nil && ctx.Err() != nil {
				return
			}
			continue
		}
		if slot, verified := verifyGeneratedMap(gm, state, playerID); verified {
			matchedMap = gm
			matchedSlot = slot
			break
		}
	}
	m.seedAttempted = true
	if matchedMap == nil {
		return
	}
	gm := matchedMap
	ownSlot := matchedSlot

	m.seedVerified = true
	m.seedMap = gm
	initFlowers := state.Rules.FieldFlowers
	if initFlowers == 0 {
		initFlowers = 8
	}

	// Populate every unobserved hex of the full verified map!
	for pos, terr := range gm.terrain {
		if prev, exists := m.known[pos]; exists && prev.directlySeen {
			continue
		}
		res := uint(0)
		if terr == arena.TerrainField {
			res = initFlowers
		}
		m.known[pos] = knownHex{
			terrain:           terr,
			resources:         res,
			observedResources: res,
			lastSeenTurn:      0,
			directlySeen:      false,
		}
	}

	// Mark the outer boundary ring outside gm.terrain as out-of-bounds so frontierHexes()
	// immediately recognizes there are zero unknown tiles left on the map.
	for pos := range gm.terrain {
		for _, n := range pos.Neighbours() {
			if _, inMap := gm.terrain[n]; !inMap {
				m.outOfBounds[n] = true
			}
		}
	}

	// Record all enemy starting hive positions immediately on Turn 0!
	for slot, hc := range gm.hiveCoords {
		if slot == ownSlot {
			continue
		}
		m.enemyHives[hc] = true
		if _, hasOwner := m.enemyHiveOwner[hc]; !hasOwner {
			m.enemyHiveOwner[hc] = -1
		}
	}
}

func (m *mapMemory) disableSymmetryProjection() {
	m.sym.disabled = true
	m.sym.locked = false
	for pos, kh := range m.known {
		if !kh.directlySeen {
			delete(m.known, pos)
		}
	}
	for pos, owner := range m.enemyHiveOwner {
		if owner < 0 {
			delete(m.enemyHiveOwner, pos)
			delete(m.enemyHives, pos)
		}
	}
}

func (m *mapMemory) tryLockSymmetry(state *arena.GameState) {
	baseR := officialBaseRadius(state.NumPlayers)
	if baseR < 5 || !m.hasStartHive {
		return
	}
	// Require enough directly observed hexes and OOB boundary hexes so tiny unit-test maps
	// never falsely trigger full-disc symmetry projection.
	directCount := 0
	for _, kh := range m.known {
		if kh.directlySeen {
			directCount++
		}
	}
	if directCount < 28 || len(m.outOfBounds) < 2 {
		return
	}

	type symCandidate struct {
		radius        int
		parityShift   bool
		fourPlayerSim bool
	}

	var matched []symCandidate

	for r := baseR; r <= baseR+2; r++ {
		parityOpts := []bool{true}
		if r%2 == 1 {
			parityOpts = []bool{true, false}
		}
		for _, pShift := range parityOpts {
			// Starting hive must sit in the valid outer band [r-4, r-1].
			hc, ok := coordsToCube(m.startHive, r, pShift)
			if !ok {
				continue
			}
			hd := hc.norm()
			if hd < max(2, r-4) || hd > r-1 {
				continue
			}

			// Verify all directly observed hexes lie inside disc(r) and all OOB hexes lie outside disc(r).
			validBounds := true
			for pos, kh := range m.known {
				if !kh.directlySeen {
					continue
				}
				cb, ok := coordsToCube(pos, r, pShift)
				if !ok || cb.norm() > r {
					validBounds = false
					break
				}
			}
			if !validBounds {
				continue
			}
			for pos := range m.outOfBounds {
				cb, ok := coordsToCube(pos, r, pShift)
				if ok && cb.norm() <= r {
					validBounds = false
					break
				}
			}
			if !validBounds {
				continue
			}

			// If we captured all 3 starting bees on Turn 0, verify they face the center (dist <= hive dist).
			if len(m.startBees) == 3 {
				validBees := true
				for _, bp := range m.startBees {
					bc, ok := coordsToCube(bp, r, pShift)
					if !ok || bc.norm() > hd {
						validBees = false
						break
					}
				}
				if !validBees {
					continue
				}
			}

			// On odd-radius 4P maps, parityShift UNIQUELY distinguishes official hive-arena
			// (parityShift=true => fourPlayerSim=false) from local sim (parityShift=false => fourPlayerSim=true)!
			fourModes := []bool{false}
			if state.NumPlayers == 4 {
				if r%2 == 1 {
					fourModes = []bool{!pShift}
				} else {
					fourModes = []bool{false, true}
				}
			}
			for _, fpSim := range fourModes {
				syms := mapSymmetries(state.NumPlayers, fpSim)
				// Verify every directly seen pair of symmetric hexes agrees on terrain.
				consistent := true
				for pos, kh := range m.known {
					if !kh.directlySeen {
						continue
					}
					cb, _ := coordsToCube(pos, r, pShift)
					for _, s := range syms[1:] {
						img := cubeToCoords(s(cb), r, pShift)
						if other, seen := m.known[img]; seen && other.directlySeen && other.terrain != kh.terrain {
							consistent = false
							break
						}
					}
					if !consistent {
						break
					}
				}
				if consistent {
					matched = append(matched, symCandidate{radius: r, parityShift: pShift, fourPlayerSim: fpSim})
				}
			}
		}
	}

	// Lock only when radius+parity is uniquely determined!
	if len(matched) == 0 {
		return
	}
	first := matched[0]
	ambiguous4P := false
	for _, c := range matched[1:] {
		if c.radius != first.radius || c.parityShift != first.parityShift {
			return
		}
		if c.fourPlayerSim != first.fourPlayerSim {
			ambiguous4P = true
		}
	}

	var syms []func(mapCube) mapCube
	if ambiguous4P {
		// Both 4P mirror conventions share exact rot180 (-x,-y,-z) and exact outer OOB boundary!
		// Lock rot180 immediately and upgrade to full 4-way symmetry once cross-quadrant terrain resolves it.
		if m.sym.locked && m.sym.partial4P {
			return
		}
		syms = []func(mapCube) mapCube{
			func(c mapCube) mapCube { return c },
			func(c mapCube) mapCube { return rotateCube(c, 3) },
		}
	} else {
		syms = mapSymmetries(state.NumPlayers, first.fourPlayerSim)
	}

	m.sym = symmetryModel{
		locked:        true,
		partial4P:     ambiguous4P,
		radius:        first.radius,
		parityShift:   first.parityShift,
		fourPlayerSim: first.fourPlayerSim,
		numPlayers:    state.NumPlayers,
		syms:          syms,
	}

	// Mark exact outer disc boundary ring as out-of-bounds.
	r := first.radius
	for x := -r; x <= r; x++ {
		for y := max(-r, -x-r); y <= min(r, -x+r); y++ {
			cb := mapCube{x: x, y: y, z: -x - y}
			if cb.norm() != r {
				continue
			}
			pos := cubeToCoords(cb, r, first.parityShift)
			for _, n := range pos.Neighbours() {
				nc, ok := coordsToCube(n, r, first.parityShift)
				if !ok || nc.norm() > r {
					m.outOfBounds[n] = true
				}
			}
		}
	}

	// Immediately project enemy starting hive locations from our own starting hive!
	hc, ok := coordsToCube(m.startHive, first.radius, first.parityShift)
	if ok {
		for _, s := range m.sym.syms[1:] {
			eh := cubeToCoords(s(hc), first.radius, first.parityShift)
			if eh != m.startHive {
				m.enemyHives[eh] = true
				if _, hasOwner := m.enemyHiveOwner[eh]; !hasOwner {
					m.enemyHiveOwner[eh] = -1
				}
			}
		}
	}
}

func (m *mapMemory) projectSymmetry(state *arena.GameState) {
	if !m.sym.locked || len(m.sym.syms) <= 1 {
		return
	}
	initFlowers := state.Rules.FieldFlowers
	if initFlowers == 0 {
		initFlowers = 8
	}
	type projItem struct {
		pos arena.Coords
		kh  knownHex
	}
	var toAdd []projItem
	for pos, kh := range m.known {
		if !kh.directlySeen {
			continue
		}
		cb, ok := coordsToCube(pos, m.sym.radius, m.sym.parityShift)
		if !ok || cb.norm() > m.sym.radius {
			continue
		}
		for _, s := range m.sym.syms[1:] {
			img := cubeToCoords(s(cb), m.sym.radius, m.sym.parityShift)
			if existing, exists := m.known[img]; exists {
				if existing.directlySeen && existing.terrain != kh.terrain {
					m.disableSymmetryProjection()
					return
				}
				continue
			}
			res := uint(0)
			if kh.terrain == arena.TerrainField {
				// Conservative initial resource estimate until directly observed.
				res = initFlowers
				if state.Turn >= 120 {
					res = min(initFlowers, max(uint(1), kh.observedResources))
				}
			}
			toAdd = append(toAdd, projItem{
				pos: img,
				kh: knownHex{
					terrain:           kh.terrain,
					resources:         res,
					observedResources: res,
					lastSeenTurn:      0,
					directlySeen:      false,
				},
			})
		}
	}
	for _, it := range toAdd {
		if _, exists := m.known[it.pos]; !exists {
			m.known[it.pos] = it.kh
		}
	}
}

// estimateEnemyScores returns a conservative estimate of each enemy player's current banked
// flowers (combining observed deposits, observed infrastructure spending, and passive hive-field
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

func enemyActivityWindow(interval uint) uint {
	if interval == 0 {
		return 80
	}
	return max(interval*2, 80)
}

// isNearEnemyActivity reports whether pos lies near a permanent enemy hive or a
// recent enemy bee sighting that could realistically harvest or drain the field out of FOV.
func (m *mapMemory) isNearEnemyActivity(pos arena.Coords, fieldLastSeenTurn, curTurn, interval uint) bool {
	for eh := range m.enemyHives {
		if pos.Distance(eh) <= 5 {
			return true
		}
	}
	window := enemyActivityWindow(interval)
	for epos, seenTurn := range m.enemyActivity {
		if pos.Distance(epos) > 4 {
			continue
		}
		if seenTurn >= fieldLastSeenTurn || (curTurn >= seenTurn && curTurn-seenTurn <= window) {
			return true
		}
	}
	return false
}

// projectedFieldResources computes a conservative out-of-FOV flower estimate for a remembered
// field: emptied fields never regrow (per GAME_SPEC.md), fields near enemy activity receive no
// unverified regrowth credit, and stale unobserved fields are capped conservatively.
func (m *mapMemory) projectedFieldResources(
	pos arena.Coords,
	kh knownHex,
	curTurn uint,
	numPlayers int,
	interval uint,
	capFlowers uint,
) uint {
	if kh.observedResources == 0 || kh.observedResources >= capFlowers || interval == 0 || curTurn <= kh.lastSeenTurn {
		return kh.observedResources
	}
	rawTicks := countRegrowTicks(kh.lastSeenTurn, curTurn, interval)
	if rawTicks == 0 {
		return kh.observedResources
	}
	if m.isNearEnemyActivity(pos, kh.lastSeenTurn, curTurn, interval) {
		return kh.observedResources
	}

	age := curTurn - kh.lastSeenTurn
	var credited uint
	if numPlayers > 1 {
		if age <= interval {
			credited = min(rawTicks, 1)
		}
	} else {
		if age <= interval {
			credited = rawTicks
		} else {
			credited = min(rawTicks, 1)
		}
	}
	return min(capFlowers, kh.observedResources+credited)
}

func countRegrowTicks(prevTurn, curTurn, interval uint) uint {
	if interval == 0 || curTurn <= prevTurn {
		return 0
	}
	return curTurn/interval - prevTurn/interval
}

func markOutOfBoundsAround(origin arena.Coords, fov int, visible map[arena.Coords]*arena.Hex, oob map[arena.Coords]bool) {
	for dr := -fov; dr <= fov; dr++ {
		absDR := dr
		if absDR < 0 {
			absDR = -absDR
		}
		maxDC := 2*fov - absDR
		for dc := -maxDC; dc <= maxDC; dc++ {
			if ((dr + dc) & 1) != 0 {
				continue
			}
			c := arena.Coords{Row: origin.Row + dr, Col: origin.Col + dc}
			if origin.Distance(c) > fov {
				continue
			}
			if _, ok := visible[c]; !ok {
				oob[c] = true
			}
		}
	}
}

func (m *mapMemory) isWalkable(c arena.Coords) bool {
	kh, ok := m.known[c]
	return ok && kh.terrain.IsWalkable()
}

// frontierHexes returns walkable discovered hexes that border at least one
// unexplored (neither known nor proven out-of-bounds) coordinate.
func (m *mapMemory) frontierHexes() []arena.Coords {
	var out []arena.Coords
	for pos, kh := range m.known {
		if !kh.terrain.IsWalkable() {
			continue
		}
		for _, n := range pos.Neighbours() {
			if _, seen := m.known[n]; seen {
				continue
			}
			if m.outOfBounds[n] {
				continue
			}
			out = append(out, pos)
			break
		}
	}
	slices.SortFunc(out, compareCoords)
	return out
}

// knownFields returns all remembered FIELD coordinates with resources > 0, sorted deterministically.
func (m *mapMemory) knownFields() []arena.Coords {
	var out []arena.Coords
	for pos, kh := range m.known {
		if kh.terrain == arena.TerrainField && kh.resources > 0 {
			out = append(out, pos)
		}
	}
	slices.SortFunc(out, compareCoords)
	return out
}

// estimatedFieldsPerPlayer estimates total alive fields per player across the full map,
// combining discovered fields with the empirical directly-seen field density over unexplored
// hexes of the expected hex disc. In verified-seed mode (or once the map is fully known),
// it returns the exact observed fields/player with zero distortion.
func (m *mapMemory) estimatedFieldsPerPlayer(state *arena.GameState, aliveFields int, frontierCount int) float64 {
	if state == nil {
		return 0
	}
	np := float64(max(1, state.NumPlayers))
	obsFPP := float64(aliveFields) / np
	if m == nil || m.seedVerified || state.NumPlayers <= 1 || frontierCount < 6 {
		return obsFPP
	}
	baseR := officialBaseRadius(state.NumPlayers)
	if baseR < 5 && state.NumPlayers == 5 {
		baseR = 12
	}
	if baseR < 5 {
		return obsFPP
	}
	directHexes := 0
	directAliveFields := 0
	for _, kh := range m.known {
		if !kh.directlySeen {
			continue
		}
		directHexes++
		if kh.terrain == arena.TerrainField && kh.resources > 0 {
			directAliveFields++
		}
	}
	if directHexes < 45 {
		return obsFPP
	}
	estR := baseR + 1
	if m.sym.locked && m.sym.radius >= baseR {
		estR = m.sym.radius
	}
	totalDiscHexes := float64(1 + 3*estR*(estR+1))
	knownHexes := float64(len(m.known))
	if knownHexes >= totalDiscHexes {
		return obsFPP
	}
	density := min(0.20, max(0.06, float64(directAliveFields)/float64(directHexes)))
	unexplored := totalDiscHexes - knownHexes
	estTotalFields := float64(aliveFields) + unexplored*density*0.80
	return max(obsFPP, estTotalFields/np)
}

// fieldSurvivalStats returns (aliveFields, deadFields, survivalRatio) across all directly observed
// TerrainField hexes in persistent memory so the bot can empirically distinguish regrowth-preserving
// lobbies from scorched-earth seed-killing lobbies.
func (m *mapMemory) fieldSurvivalStats() (alive int, dead int, ratio float64) {
	if m == nil {
		return 0, 0, 1.0
	}
	for _, kh := range m.known {
		if kh.terrain != arena.TerrainField {
			continue
		}
		if kh.resources > 0 {
			alive++
		} else if kh.directlySeen {
			dead++
		}
	}
	total := alive + dead
	if total == 0 {
		return 0, 0, 1.0
	}
	return alive, dead, float64(alive) / float64(total)
}

// territoryFieldSurvivalStats returns (alive, dead, survivalRatio) restricted to own-side and
// neutral discovered fields (excluding fields strictly closer to an enemy hive than to any own hive).
func (m *mapMemory) territoryFieldSurvivalStats(ownHives, enemyHives []arena.Coords) (alive int, dead int, ratio float64) {
	if m == nil {
		return 0, 0, 1.0
	}
	if len(ownHives) == 0 || len(enemyHives) == 0 {
		return m.fieldSurvivalStats()
	}
	for pos, kh := range m.known {
		if kh.terrain != arena.TerrainField {
			continue
		}
		if nearestDistance(pos, enemyHives) < nearestDistance(pos, ownHives) {
			continue
		}
		if kh.resources > 0 {
			alive++
		} else if kh.directlySeen {
			dead++
		}
	}
	total := alive + dead
	if total == 0 {
		return m.fieldSurvivalStats()
	}
	return alive, dead, float64(alive) / float64(total)
}

// knownEnemyHives returns all remembered enemy HIVE coordinates, sorted deterministically.
func (m *mapMemory) knownEnemyHives() []arena.Coords {
	if len(m.enemyHives) == 0 {
		return nil
	}
	out := make([]arena.Coords, 0, len(m.enemyHives))
	for pos := range m.enemyHives {
		out = append(out, pos)
	}
	slices.SortFunc(out, compareCoords)
	return out
}

// totalObservedEnemyBees returns the sum of peak simultaneously observed bee counts
// across all enemy players seen so far in this match.
func (m *mapMemory) totalObservedEnemyBees() int {
	if m == nil || len(m.observedEnemyBees) == 0 {
		return 0
	}
	total := 0
	for _, cnt := range m.observedEnemyBees {
		total += cnt
	}
	return total
}

// maxObservedEnemyBees returns the highest peak simultaneously observed bee count
// of any single opponent seen so far in this match.
func (m *mapMemory) maxObservedEnemyBees() int {
	if m == nil || len(m.observedEnemyBees) == 0 {
		return 0
	}
	best := 0
	for _, cnt := range m.observedEnemyBees {
		if cnt > best {
			best = cnt
		}
	}
	return best
}

// recordOwnTurnPlans snapshots our own submitted MOVE/FORAGE orders and carrier positions
// so the next turn's UpdateWithContext can detect enemy stuns and steals strictly from FOV diffs.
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

func compareCoords(a, b arena.Coords) int {
	if c := cmp.Compare(a.Row, b.Row); c != 0 {
		return c
	}
	return cmp.Compare(a.Col, b.Col)
}
