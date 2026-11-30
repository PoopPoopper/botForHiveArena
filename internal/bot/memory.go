package bot

import (
	"cmp"
	"slices"

	"NPC/internal/arena"
)

type knownHex struct {
	terrain           arena.Terrain
	resources         uint // effective estimate (observed + conservative out-of-FOV regrowth)
	observedResources uint // exact flower count when last directly seen in FOV
	lastSeenTurn      uint
}

// mapMemory maintains persistent knowledge of discovered hexes, conservative simulated
// out-of-FOV flower regrowth, permanent enemy hive locations, recent enemy bee activity,
// and proven off-map coordinates across turns.
type mapMemory struct {
	known             map[arena.Coords]knownHex
	outOfBounds       map[arena.Coords]bool
	enemyHives        map[arena.Coords]bool
	enemyActivity     map[arena.Coords]uint
	observedEnemyBees map[int]int
	lastTurn          uint
	initialized       bool
}

func newMapMemory() *mapMemory {
	return &mapMemory{
		known:             make(map[arena.Coords]knownHex, 256),
		outOfBounds:       make(map[arena.Coords]bool, 64),
		enemyHives:        make(map[arena.Coords]bool, 8),
		enemyActivity:     make(map[arena.Coords]uint, 16),
		observedEnemyBees: make(map[int]int, 6),
	}
}

// Update merges the current visible PlayerView into persistent memory and applies
// conservative out-of-FOV regrowth projection for any regrow intervals elapsed.
func (m *mapMemory) Update(state *arena.GameState, playerID int) {
	if state == nil {
		return
	}

	// Reset memory if a new match starts on a reused Bot instance.
	if m.initialized && state.Turn < m.lastTurn {
		clear(m.known)
		clear(m.outOfBounds)
		clear(m.enemyHives)
		clear(m.enemyActivity)
		clear(m.observedEnemyBees)
		m.initialized = false
	}

	var ownEntities []arena.Coords
	seenEnemyBeesThisTurn := make(map[int]int, 6)
	for pos, h := range state.Hexes {
		if h == nil {
			continue
		}
		delete(m.outOfBounds, pos)
		m.known[pos] = knownHex{
			terrain:           h.Terrain,
			resources:         h.Resources,
			observedResources: h.Resources,
			lastSeenTurn:      state.Turn,
		}
		if h.Entity != nil {
			if h.Entity.Player == playerID {
				ownEntities = append(ownEntities, pos)
			} else if h.Entity.Type == arena.EntityHive {
				m.enemyHives[pos] = true
			} else if h.Entity.Type == arena.EntityBee {
				m.enemyActivity[pos] = state.Turn
				seenEnemyBeesThisTurn[h.Entity.Player]++
			}
		}
	}
	for oppID, cnt := range seenEnemyBeesThisTurn {
		if cnt > m.observedEnemyBees[oppID] {
			m.observedEnemyBees[oppID] = cnt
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

		if state.Rules.RegrowInterval > 0 {
			capFlowers := state.Rules.FieldFlowers
			if capFlowers == 0 {
				capFlowers = 8
			}
			for pos, kh := range m.known {
				if kh.lastSeenTurn == state.Turn {
					continue
				}
				if kh.terrain != arena.TerrainField || kh.observedResources == 0 || kh.observedResources >= capFlowers {
					continue
				}
				projected := m.projectedFieldResources(pos, kh, state.Turn, state.NumPlayers, state.Rules.RegrowInterval, capFlowers)
				if kh.resources != projected {
					kh.resources = projected
					m.known[pos] = kh
				}
			}
		}
	}

	// Any coordinate within FieldOfView of one of our own entities that is absent from
	// state.Hexes is guaranteed to be outside the map boundary.
	fov := state.Rules.FieldOfView
	if fov > 0 && len(ownEntities) > 0 {
		for _, pos := range ownEntities {
			markOutOfBoundsAround(pos, fov, state.Hexes, m.outOfBounds)
		}
	}

	m.lastTurn = state.Turn
	m.initialized = true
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
		// In multiplayer, only trust at most 1 regrowth tick while the observation is fresh
		// (within one regrowth interval). Once stale, stop projecting unverified regrowth.
		if age <= interval {
			credited = min(rawTicks, 1)
		}
	} else {
		// In single-player, cap unverified regrowth conservatively to +1 when stale so old
		// estimates never inflate to FieldFlowers before being re-observed.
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
		// Doubled-width hex invariant: (row + col) parity matches (origin.Row + origin.Col).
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

// fieldSurvivalStats returns (aliveFields, deadFields, survivalRatio) across all discovered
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
		} else {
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
// neutral discovered fields (excluding fields strictly closer to an enemy hive than to any own
// hive). This prevents our own intentional enemy-seed denial from falsely triggering scorched-earth
// survival penalties or self-sabotage on our own regrowth ranch.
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
		} else {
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

func compareCoords(a, b arena.Coords) int {
	if c := cmp.Compare(a.Row, b.Row); c != 0 {
		return c
	}
	return cmp.Compare(a.Col, b.Col)
}
