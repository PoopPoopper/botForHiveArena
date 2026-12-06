package bot

import (
	"cmp"
	"context"
	"math/rand"
	"slices"
	"strconv"
	"strings"
	"time"

	"NPC/internal/arena"
)

// mapCube is a center-origin cube coordinate matching the official Hive Arena map generator.
type mapCube struct {
	x, y, z int
}

func (c mapCube) add(o mapCube) mapCube {
	return mapCube{x: c.x + o.x, y: c.y + o.y, z: c.z + o.z}
}

func (c mapCube) dist(o mapCube) int {
	return max(absIntBot(c.x-o.x), max(absIntBot(c.y-o.y), absIntBot(c.z-o.z)))
}

func (c mapCube) norm() int {
	return max(absIntBot(c.x), max(absIntBot(c.y), absIntBot(c.z)))
}

func absIntBot(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

var officialCubeDirs = [6]mapCube{
	{1, -1, 0},
	{1, 0, -1},
	{0, 1, -1},
	{-1, 1, 0},
	{-1, 0, 1},
	{0, -1, 1},
}

func rotateCube60(c mapCube) mapCube {
	return mapCube{x: -c.z, y: -c.x, z: -c.y}
}

func rotateCube(c mapCube, times int) mapCube {
	s := ((times % 6) + 6) % 6
	for range s {
		c = rotateCube60(c)
	}
	return c
}

// mapSymmetries returns the exact Hive Arena symmetry transforms for numPlayers (1,2,3,4,6).
func mapSymmetries(n int, fourPlayerMirrorY bool) []func(mapCube) mapCube {
	switch n {
	case 1, 2, 3, 6:
		res := make([]func(mapCube) mapCube, 0, n)
		for i := range n {
			turns := i * 6 / n
			res = append(res, func(c mapCube) mapCube { return rotateCube(c, turns) })
		}
		return res
	case 4:
		if fourPlayerMirrorY {
			// Local sim.GenerateMap 4P symmetry: {c, (y,x,z), -c, (-y,-x,-z)}.
			return []func(mapCube) mapCube{
				func(c mapCube) mapCube { return c },
				func(c mapCube) mapCube { return mapCube{x: c.y, y: c.x, z: c.z} },
				func(c mapCube) mapCube { return mapCube{x: -c.x, y: -c.y, z: -c.z} },
				func(c mapCube) mapCube { return mapCube{x: -c.y, y: -c.x, z: -c.z} },
			}
		}
		// Official hive-arena 4P symmetry: identity, mirror(x,z,y), rot180, mirror(-x,-z,-y).
		return []func(mapCube) mapCube{
			func(c mapCube) mapCube { return c },
			func(c mapCube) mapCube { return mapCube{x: c.x, y: c.z, z: c.y} },
			func(c mapCube) mapCube { return rotateCube(c, 3) },
			func(c mapCube) mapCube { return mapCube{x: -c.x, y: -c.z, z: -c.y} },
		}
	default:
		return nil
	}
}

func officialBaseRadius(numPlayers int) int {
	switch numPlayers {
	case 1:
		return 6
	case 2:
		return 8
	case 3:
		return 10
	case 4:
		return 11
	case 6:
		return 12
	default:
		return 0
	}
}

// cubeToCoords converts a cube coordinate into doubled-width arena.Coords.
// Official hive-arena uses parityShift=true (Col += radius%2 so Row+Col is always even).
// Local sim.GenerateMap uses parityShift=false (center at (radius, 2*radius)).
func cubeToCoords(c mapCube, radius int, parityShift bool) arena.Coords {
	shift := 0
	if parityShift {
		shift = radius % 2
	}
	return arena.Coords{
		Row: c.z + radius,
		Col: 2*c.x + c.z + 2*radius + shift,
	}
}

func coordsToCube(pos arena.Coords, radius int, parityShift bool) (mapCube, bool) {
	shift := 0
	if parityShift {
		shift = radius % 2
	}
	z := pos.Row - radius
	num := pos.Col - z - 2*radius - shift
	if (num & 1) != 0 {
		return mapCube{}, false
	}
	x := num / 2
	y := -x - z
	return mapCube{x: x, y: y, z: z}, true
}

// generatedMap holds a verified reconstructed full map from the official seed generator.
type generatedMap struct {
	radius     int
	terrain    map[arena.Coords]arena.Terrain
	hiveCoords []arena.Coords
	beeCoords  [][]arena.Coords
}

// parseRandomMapSeed extracts the decimal int64 seed from "random:<seed>".
func parseRandomMapSeed(mapName string) (int64, bool) {
	s, ok := strings.CutPrefix(strings.TrimSpace(mapName), "random:")
	if !ok || s == "" {
		return 0, false
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, false
	}
	return v, true
}

// generateOfficialMap reproduces hive-arena's exact deterministic random map generator
// (DefaultMapSettings) while respecting ctx / step budget so it can never stall a turn.
func generateOfficialMap(ctx context.Context, numPlayers int, seed int64) (*generatedMap, bool) {
	baseR := officialBaseRadius(numPlayers)
	syms := mapSymmetries(numPlayers, false)
	if baseR < 5 || syms == nil {
		return nil, false
	}

	rng := rand.New(rand.NewSource(seed))
	between := func(lo, hi float64) float64 { return lo + rng.Float64()*(hi-lo) }
	radius := baseR + rng.Intn(3)
	fieldShare := between(0.08, 0.20)
	rockShare := between(0.03, 0.20)
	const homeLo, homeHi = 2, 4

	totalCells := 1 + 3*radius*(radius+1)
	cells := make([]mapCube, 0, totalCells)
	for x := -radius; x <= radius; x++ {
		for y := max(-radius, -x-radius); y <= min(radius, -x+radius); y++ {
			cells = append(cells, mapCube{x: x, y: y, z: -x - y})
		}
	}
	center := mapCube{}

	for attempt := 0; attempt < 1000; attempt++ {
		if attempt&7 == 7 && ctx != nil && ctx.Err() != nil {
			return nil, false
		}

		terrain := make(map[mapCube]arena.Terrain, totalCells)
		for _, c := range cells {
			terrain[c] = arena.TerrainEmpty
		}
		inMap := func(c mapCube) bool {
			_, ok := terrain[c]
			return ok
		}
		stamp := func(c mapCube, t arena.Terrain) {
			for _, s := range syms {
				if p := s(c); inMap(p) {
					terrain[p] = t
				}
			}
		}

		var base mapCube
		for {
			base = cells[rng.Intn(len(cells))]
			d := base.norm()
			if d < radius-3 || d > radius-1 {
				continue
			}
			far := true
			for _, s := range syms[1:] {
				if s(base).dist(base) < radius*3/4 {
					far = false
					break
				}
			}
			if far {
				break
			}
		}
		bases := make([]mapCube, numPlayers)
		for i, s := range syms {
			bases[i] = s(base)
		}
		nearBase := func(c mapCube, dist int) bool {
			for _, b := range bases {
				if c.dist(b) <= dist {
					return true
				}
			}
			return false
		}

		// Rocks: ridges (random walks) away from bases.
		rockTarget := int(rockShare * float64(len(cells)) / float64(numPlayers))
		for placed := 0; placed < rockTarget; {
			c := cells[rng.Intn(len(cells))]
			if c.norm() > radius-3 {
				continue
			}
			length := 2 + rng.Intn(5)
			dir := rng.Intn(6)
			for range length {
				if !nearBase(c, 3) && c != center {
					stamp(c, arena.TerrainRock)
					placed++
				}
				if rng.Intn(3) == 0 {
					turn := 1
					if rng.Intn(2) == 1 {
						turn = 5
					}
					dir = (dir + turn) % 6
				}
				c = c.add(officialCubeDirs[dir])
				if !inMap(c) {
					break
				}
			}
		}

		// Fields: home cluster + contested clusters.
		cluster := func(c mapCube, size int) int {
			placed := 0
			for range size * 3 {
				if placed >= size {
					break
				}
				if inMap(c) && terrain[c] != arena.TerrainField && !nearBase(c, 1) {
					stamp(c, arena.TerrainField)
					placed++
				}
				c = c.add(officialCubeDirs[rng.Intn(6)])
			}
			return placed
		}
		for {
			c := base
			for range homeLo + rng.Intn(homeHi-homeLo+1) {
				c = c.add(officialCubeDirs[rng.Intn(6)])
			}
			if d := c.dist(base); d >= homeLo && d <= homeHi && inMap(c) {
				cluster(c, 3+rng.Intn(3))
				break
			}
		}
		fieldTarget := int(fieldShare * float64(len(cells)) / float64(numPlayers))
		for placed := 0; placed < fieldTarget; {
			c := cells[rng.Intn(len(cells))]
			if nearBase(c, homeHi) {
				continue
			}
			placed += cluster(c, 2+rng.Intn(5))
		}

		// Clear ground around every base.
		for _, b := range bases {
			for _, c := range cells {
				if c.dist(b) <= 1 {
					terrain[c] = arena.TerrainEmpty
				}
			}
		}

		// Reachability check from bases[0]; unreachable pockets become ROCK.
		reached := make(map[mapCube]bool, totalCells)
		reached[bases[0]] = true
		queue := make([]mapCube, 0, totalCells)
		queue = append(queue, bases[0])
		for head := 0; head < len(queue); head++ {
			cur := queue[head]
			for _, d := range officialCubeDirs {
				n := cur.add(d)
				if inMap(n) && terrain[n] != arena.TerrainRock && !reached[n] {
					reached[n] = true
					queue = append(queue, n)
				}
			}
		}
		allBasesReached := true
		for _, b := range bases {
			if !reached[b] {
				allBasesReached = false
				break
			}
		}
		if !allBasesReached {
			continue
		}

		fieldCount := 0
		for _, c := range cells {
			if terrain[c] != arena.TerrainRock && !reached[c] {
				terrain[c] = arena.TerrainRock
			}
			if terrain[c] == arena.TerrainField {
				fieldCount++
			}
		}
		if fieldCount < numPlayers*8 {
			continue
		}

		outTerrain := make(map[arena.Coords]arena.Terrain, totalCells)
		for c, t := range terrain {
			outTerrain[cubeToCoords(c, radius, true)] = t
		}

		around := make([]mapCube, 0, 6)
		for _, d := range officialCubeDirs {
			around = append(around, base.add(d))
		}
		slices.SortStableFunc(around, func(a, b mapCube) int {
			return cmp.Compare(a.norm(), b.norm())
		})

		hives := make([]arena.Coords, numPlayers)
		bees := make([][]arena.Coords, numPlayers)
		for p, s := range syms {
			hives[p] = cubeToCoords(bases[p], radius, true)
			pb := make([]arena.Coords, 0, 3)
			for _, bc := range around[:3] {
				pb = append(pb, cubeToCoords(s(bc), radius, true))
			}
			bees[p] = pb
		}

		return &generatedMap{
			radius:     radius,
			terrain:    outTerrain,
			hiveCoords: hives,
			beeCoords:  bees,
		}, true
	}
	return nil, false
}

// verifyGeneratedMap verifies that 100% of currently observed hexes in state match the
// generated terrain and that our own starting hive is present in the generated hive list.
func verifyGeneratedMap(gm *generatedMap, state *arena.GameState, playerID int) (int, bool) {
	if gm == nil || state == nil || len(state.Hexes) == 0 {
		return -1, false
	}
	var ownHive arena.Coords
	foundOwnHive := false
	for pos, h := range state.Hexes {
		if h == nil {
			continue
		}
		gt, exists := gm.terrain[pos]
		if !exists || gt != h.Terrain {
			return -1, false
		}
		if h.Entity != nil && h.Entity.Player == playerID && h.Entity.Type == arena.EntityHive {
			ownHive = pos
			foundOwnHive = true
		}
	}
	if !foundOwnHive {
		return -1, false
	}
	// Verify every out-of-bounds hex within FOV of our own entities is indeed outside gm.terrain.
	fov := state.Rules.FieldOfView
	if fov > 0 {
		for pos, h := range state.Hexes {
			if h == nil || h.Entity == nil || h.Entity.Player != playerID {
				continue
			}
			for dr := -fov; dr <= fov; dr++ {
				maxDC := 2*fov - absIntBot(dr)
				for dc := -maxDC; dc <= maxDC; dc++ {
					if ((dr + dc) & 1) != 0 {
						continue
					}
					c := arena.Coords{Row: pos.Row + dr, Col: pos.Col + dc}
					if pos.Distance(c) > fov {
						continue
					}
					_, inState := state.Hexes[c]
					_, inGen := gm.terrain[c]
					if inState != inGen {
						return -1, false
					}
				}
			}
		}
	}

	// Match ownHive to its seat index in gm.hiveCoords (the arena server assigns seats randomly,
	// so playerID may map to any symmetry index in gm.hiveCoords).
	matchedSlot := -1
	for i, hc := range gm.hiveCoords {
		if hc == ownHive {
			matchedSlot = i
			break
		}
	}
	if matchedSlot < 0 {
		return -1, false
	}
	return matchedSlot, true
}

// symmetryModel stores a verified geometric symmetry hypothesis (radius + parity convention)
// so every observed hex can be projected across all symmetric player zones even when no seed
// was provided via /status.
type symmetryModel struct {
	locked          bool
	partial4P       bool // true when 4P even-radius rot180 is locked while awaiting 4-way mirror resolution
	disabled        bool
	radius          int
	parityShift     bool
	fourPlayerSim   bool
	numPlayers      int
	syms            []func(mapCube) mapCube
	lastProjectedSz int
}

// mapTopology caches global strategic map intelligence:
// - 1-tile narrow passages / articulation choke points
// - globally ranked optimal hive placement sites (both EMPTY and FIELD-centered blobs)
type mapTopology struct {
	computedAtKnown int
	computedTurn    uint
	articulation    map[arena.Coords]bool
	chokeAdvantage  map[arena.Coords]float64
}

func newMapTopology() *mapTopology {
	return &mapTopology{
		articulation:   make(map[arena.Coords]bool),
		chokeAdvantage: make(map[arena.Coords]float64),
	}
}

// chokeEval evaluates placing a permanent impassable hive on candidate hex pos:
//   - Returns (advantage, safeToBlock).
//   - safeToBlock is false if blocking pos would trap any own bee or disconnect our hives
//     from each other or from a substantial portion of our accessible fields.
//   - advantage > 0 when pos is a genuine 1-tile narrow passage whose blockage either
//     disconnects enemy hives from valuable flowers on our side OR imposes a large detour
//     on enemy routing while keeping our own routing intact.
func evaluateChokeBlock(
	pos arena.Coords,
	mem *mapMemory,
	ownHives []arena.Coords,
	ownBees []beeInfo,
	enemyHives []arena.Coords,
	staticBlocked map[arena.Coords]bool,
) (float64, bool) {
	if mem == nil || !mem.isWalkable(pos) {
		return 0, false
	}

	// Quick local check: must have >= 2 walkable neighbors and at least 2 blocked/OOB neighbors
	// (a 1-tile passage sits between rocks/map-edges/hives).
	walkNeighs := make([]arena.Coords, 0, 6)
	for _, n := range pos.Neighbours() {
		if mem.isWalkable(n) && !staticBlocked[n] {
			walkNeighs = append(walkNeighs, n)
		}
	}
	if len(walkNeighs) < 2 {
		return 0, false
	}

	// Count local connected components among walkNeighs when pos is removed.
	// If all walkNeighs are directly connected to each other in a single local arc, pos is NOT
	// a 1-tile narrow choke.
	localComps := 0
	seenLocal := make(map[arena.Coords]bool, 6)
	walkSet := make(map[arena.Coords]bool, 6)
	for _, wn := range walkNeighs {
		walkSet[wn] = true
	}
	for _, wn := range walkNeighs {
		if seenLocal[wn] {
			continue
		}
		localComps++
		q := []arena.Coords{wn}
		seenLocal[wn] = true
		for head := 0; head < len(q); head++ {
			cur := q[head]
			for _, cn := range cur.Neighbours() {
				if walkSet[cn] && !seenLocal[cn] {
					seenLocal[cn] = true
					q = append(q, cn)
				}
			}
		}
	}
	if localComps < 2 {
		// Not even a local choke — safe to place (not a choke), advantage=0.
		return 0, true
	}

	// Build temporary blocked map including pos to simulate global connectivity!
	simBlocked := make(map[arena.Coords]bool, len(staticBlocked)+1)
	for c := range staticBlocked {
		simBlocked[c] = true
	}
	simBlocked[pos] = true

	// BFS from all walkable neighbors of our existing own hives (plus pos's own neighbors if no hive yet).
	ownSources := collectDepositHexes(mem, ownHives, simBlocked)
	if len(ownSources) == 0 {
		return 0, false
	}
	ownReach := distanceField(mem, ownSources, simBlocked)

	// Safety invariant 1: NEVER trap any of our own bees (other than the builder currently on pos)!
	for _, bee := range ownBees {
		if bee.pos == pos {
			continue
		}
		if _, ok := ownReach[bee.pos]; !ok {
			return 0, false
		}
	}

	// Safety invariant 2: EVERY existing own hive must still have at least one neighbor in ownReach
	// connected to the same component (do not split our own hive network!).
	baseSources := collectDepositHexes(mem, ownHives[:1], simBlocked)
	if len(baseSources) > 0 && len(ownHives) > 1 {
		baseReach := distanceField(mem, baseSources, simBlocked)
		for _, hv := range ownHives[1:] {
			connected := false
			for _, n := range hv.Neighbours() {
				if _, ok := baseReach[n]; ok {
					connected = true
					break
				}
			}
			if !connected {
				return 0, false
			}
		}
	}

	// Safety invariant 3 & positional advantage:
	// Compare reachable alive fields before vs after blocking pos for both our hives and enemy hives.
	origSources := collectDepositHexes(mem, ownHives, staticBlocked)
	origOwnReach := distanceField(mem, origSources, staticBlocked)

	var enemyBefore, enemyAfter map[arena.Coords]int
	if len(enemyHives) > 0 {
		enemyOrigSources := collectDepositHexes(mem, enemyHives, staticBlocked)
		enemySimSources := collectDepositHexes(mem, enemyHives, simBlocked)
		if len(enemyOrigSources) > 0 {
			enemyBefore = distanceField(mem, enemyOrigSources, staticBlocked)
		}
		if len(enemySimSources) > 0 {
			enemyAfter = distanceField(mem, enemySimSources, simBlocked)
		}
	}

	lostOwnSideFields := 0
	lostEnemySideFields := 0
	keptOwnFields := 0
	disconnectedEnemyFields := 0
	detourSum := 0
	detouredFields := 0
	ownDetourPenalty := 0

	for c, kh := range mem.known {
		if kh.terrain != arena.TerrainField || kh.resources == 0 || c == pos {
			continue
		}
		dOwnBefore, hadBefore := origOwnReach[c]
		dOwnAfter, hasAfter := ownReach[c]
		dEnBefore, enHadBefore := enemyBefore[c]
		dEnAfter, enHasAfter := enemyAfter[c]

		if hadBefore && !hasAfter {
			// Blocking pos cut us off from field c.
			// Never cut ourselves off from a field that was closer to us (or equidistant) vs enemy!
			if !enHadBefore || dOwnBefore <= dEnBefore {
				lostOwnSideFields++
			} else {
				lostEnemySideFields++
			}
			continue
		}
		if hasAfter {
			keptOwnFields++
			if hadBefore && dOwnAfter > dOwnBefore+3 {
				ownDetourPenalty += (dOwnAfter - dOwnBefore)
			}
			// Credit fields we still reach that become disconnected or heavily detoured for enemies!
			if enHadBefore {
				if !enHasAfter {
					disconnectedEnemyFields++
				} else if dEnAfter >= dEnBefore+4 {
					detourSum += (dEnAfter - dEnBefore)
					detouredFields++
				}
			}
		}
	}

	// Reject if blocking cuts us off from ANY field on our side / neutral territory,
	// or cuts off enemy-side fields without sealing at least as many fields exclusively for us.
	if lostOwnSideFields > 0 {
		return 0, false
	}
	if lostEnemySideFields > 0 && disconnectedEnemyFields < lostEnemySideFields {
		return 0, false
	}
	if len(enemyBefore) == 0 || len(enemyAfter) == 0 {
		return 0, true
	}
	if ownDetourPenalty > detourSum+6 && disconnectedEnemyFields == 0 {
		return 0, false
	}

	netSealed := disconnectedEnemyFields - lostEnemySideFields
	advantage := float64(max(0, netSealed))*18.0 + float64(detourSum)*1.1 - float64(ownDetourPenalty)*0.8
	if disconnectedEnemyFields > 0 && disconnectedEnemyFields == lostEnemySideFields && keptOwnFields >= 1 {
		// Cleanly locking out enemy incursions into our own chamber while keeping our fields safe.
		advantage += 10.0
	}
	if detouredFields >= 3 {
		advantage += 6.0
	}
	if advantage < 0 {
		advantage = 0
	}
	return advantage, true
}

// updateTopology refreshes Tarjan articulation points and choke advantages in an amortized,
// time-bounded manner so per-turn execution time stays far below the timeout.
func (t *mapTopology) update(
	ctx context.Context,
	state *arena.GameState,
	mem *mapMemory,
	ownHives []arena.Coords,
	ownBees []beeInfo,
	enemyHives []arena.Coords,
	staticBlocked map[arena.Coords]bool,
) {
	if t == nil || mem == nil || state == nil || len(mem.known) < 16 {
		return
	}
	// Throttle recomputation: run on early turns when map grows, or every 25 turns.
	knownSz := len(mem.known)
	if t.computedAtKnown > 0 && knownSz-t.computedAtKnown < 18 && state.Turn < t.computedTurn+25 {
		return
	}
	deadline := time.Now().Add(4 * time.Millisecond)

	// Build walkable node list for Tarjan's articulation-point algorithm (O(V+E)).
	walkable := make([]arena.Coords, 0, knownSz)
	for pos, kh := range mem.known {
		if kh.terrain.IsWalkable() && !staticBlocked[pos] {
			walkable = append(walkable, pos)
		}
	}
	if len(walkable) < 8 {
		return
	}
	slices.SortFunc(walkable, compareCoords)

	disc := make(map[arena.Coords]int, len(walkable))
	low := make(map[arena.Coords]int, len(walkable))
	parent := make(map[arena.Coords]arena.Coords, len(walkable))
	hasParent := make(map[arena.Coords]bool, len(walkable))
	arts := make(map[arena.Coords]bool, 16)
	timer := 0

	// Iterative DFS Tarjan articulation points (zero recursion stack risk).
	type frame struct {
		u        arena.Coords
		dirIdx   int
		children int
	}
	stack := make([]frame, 0, len(walkable))
	for _, root := range walkable {
		if disc[root] != 0 {
			continue
		}
		timer++
		disc[root] = timer
		low[root] = timer
		stack = append(stack, frame{u: root, dirIdx: 0})
		for len(stack) > 0 {
			top := &stack[len(stack)-1]
			u := top.u
			if top.dirIdx < len(arena.AllDirections) {
				v := u.Neighbour(arena.AllDirections[top.dirIdx])
				top.dirIdx++
				if !mem.isWalkable(v) || staticBlocked[v] {
					continue
				}
				if disc[v] == 0 {
					top.children++
					parent[v] = u
					hasParent[v] = true
					timer++
					disc[v] = timer
					low[v] = timer
					stack = append(stack, frame{u: v, dirIdx: 0})
				} else if !hasParent[u] || v != parent[u] {
					if disc[v] < low[u] {
						low[u] = disc[v]
					}
				}
			} else {
				finished := *top
				stack = stack[:len(stack)-1]
				if len(stack) > 0 {
					p := &stack[len(stack)-1]
					if low[finished.u] < low[p.u] {
						low[p.u] = low[finished.u]
					}
					if hasParent[p.u] && low[finished.u] >= disc[p.u] {
						arts[p.u] = true
					}
				} else if finished.children > 1 {
					arts[finished.u] = true
				}
			}
		}
	}

	t.articulation = arts
	clear(t.chokeAdvantage)

	// Evaluate positional choke advantage ONLY for articulation points near fields (fast & bounded).
	if len(ownHives) > 0 && len(enemyHives) > 0 {
		var artList []arena.Coords
		for c := range arts {
			artList = append(artList, c)
		}
		slices.SortFunc(artList, compareCoords)
		for _, c := range artList {
			if time.Now().After(deadline) || (ctx != nil && ctx.Err() != nil) {
				break
			}
			// Only evaluate chokes within distance 3 of at least one field.
			nearField := false
			for _, n := range c.Neighbours() {
				if kh, ok := mem.known[n]; ok && kh.terrain == arena.TerrainField {
					nearField = true
					break
				}
			}
			if !nearField {
				continue
			}
			if adv, safe := evaluateChokeBlock(c, mem, ownHives, ownBees, enemyHives, staticBlocked); safe && adv > 0 {
				t.chokeAdvantage[c] = adv
			}
		}
	}

	t.computedAtKnown = knownSz
	t.computedTurn = state.Turn
}

// countNewAdjacentFields counts alive FIELD hexes directly adjacent (dist == 1) to pos
// that are NOT already adjacent to any existing own hive (so every new hive expands our
// zero-travel Hive Harvester network!).
func countNewAdjacentFields(
	pos arena.Coords,
	state *arena.GameState,
	mem *mapMemory,
	ownHives []arena.Coords,
) (newAdjAlive int, totalAdjAlive int, totalAdjFlowers uint) {
	for _, n := range pos.Neighbours() {
		var terr arena.Terrain
		var res uint
		if h := state.Hexes[n]; h != nil {
			terr = h.Terrain
			res = h.Resources
		} else if kh, ok := mem.known[n]; ok {
			terr = kh.terrain
			res = kh.resources
		} else {
			continue
		}
		if terr != arena.TerrainField || res == 0 {
			continue
		}
		totalAdjAlive++
		totalAdjFlowers += res
		if !isAdjacentToCoords(n, ownHives) {
			newAdjAlive++
		}
	}
	return newAdjAlive, totalAdjAlive, totalAdjFlowers
}

// hiveAdjFieldStats breaks down the adjacent flower patches and enemy presence around a
// candidate forward hive hex so scoreForwardHiveSite never builds a wasted hive next to
// an enemy-occupied hive whose surrounding flowers are already controlled by enemy bees.
type hiveAdjFieldStats struct {
	newAdjAlive     int  // alive adj FIELDs not adjacent to any existing own hive
	totalAdjAlive   int  // all alive adj FIELDs
	totalAdjFlowers uint // total flowers on alive adj FIELDs
	usableNewAdj    int  // newAdjAlive neither occupied by enemy bees nor dominated by an occupied enemy hive
	enemyOccAdj     int  // newAdjAlive currently occupied by a visible enemy bee
	enemyHiveAdj    int  // newAdjAlive also directly adjacent to a known enemy hive
	enemyBeesD1     int  // visible enemy bees at dist == 1 from pos
	enemyBeesD2     int  // visible enemy bees at dist <= 2 from pos
	ownBeesD2       int  // visible own bees at dist <= 2 from pos (excluding pos itself)
}

func analyzeHiveAdjacentFields(
	pos arena.Coords,
	state *arena.GameState,
	mem *mapMemory,
	ownHives []arena.Coords,
	enemyHives []arena.Coords,
	ownBees []beeInfo,
	enemyBees []enemyBeeInfo,
) hiveAdjFieldStats {
	var st hiveAdjFieldStats
	enemyAt := make(map[arena.Coords]bool, len(enemyBees))
	for _, eb := range enemyBees {
		enemyAt[eb.pos] = true
		d := pos.Distance(eb.pos)
		if d == 1 {
			st.enemyBeesD1++
		}
		if d <= 2 {
			st.enemyBeesD2++
		}
	}
	for _, ob := range ownBees {
		if ob.pos != pos && pos.Distance(ob.pos) <= 2 {
			st.ownBeesD2++
		}
	}
	dEnHive := infDist
	if len(enemyHives) > 0 {
		dEnHive = nearestDistance(pos, enemyHives)
	}

	for _, n := range pos.Neighbours() {
		var terr arena.Terrain
		var res uint
		if h := state.Hexes[n]; h != nil {
			terr = h.Terrain
			res = h.Resources
		} else if kh, ok := mem.known[n]; ok {
			terr = kh.terrain
			res = kh.resources
		} else {
			continue
		}
		if terr != arena.TerrainField || res == 0 {
			continue
		}
		st.totalAdjAlive++
		st.totalAdjFlowers += res
		if isAdjacentToCoords(n, ownHives) {
			continue
		}
		st.newAdjAlive++
		isEnemyOcc := enemyAt[n]
		if isEnemyOcc {
			st.enemyOccAdj++
		}
		isEnemyHiveField := len(enemyHives) > 0 && isAdjacentToCoords(n, enemyHives)
		if isEnemyHiveField {
			st.enemyHiveAdj++
		}
		// A field already occupied by an enemy bee is NOT a free zero-travel slot for our new hive;
		// likewise a field adjacent to an enemy hive that has nearby enemy bees/presence (or where
		// our candidate touches the enemy hive) is enemy-controlled rather than usable.
		if isEnemyOcc {
			continue
		}
		if isEnemyHiveField && (dEnHive <= 1 || st.enemyBeesD2 > 0 || enemyBeeNear(n, enemyBees, 2)) {
			continue
		}
		st.usableNewAdj++
	}
	return st
}
