package bot

import (
	"math/rand/v2"
	"slices"

	"NPC/internal/arena"
)

const (
	simTerrainEmpty uint8 = 0
	simTerrainRock  uint8 = 1
	simTerrainField uint8 = 2

	simEntNone uint8 = 0
	simEntBee  uint8 = 1
	simEntHive uint8 = 2
	simEntWall uint8 = 3

	simFlagHasFlower uint8 = 1 << 0
	simFlagActed     uint8 = 1 << 1
	simFlagStunned   uint8 = 1 << 2
)

type simCell struct {
	terrain   uint8
	resources uint8
	entType   uint8
	player    int8
	flags     uint8
}

type simLayout struct {
	minRow      int
	maxRow      int
	minCol      int
	maxCol      int
	stride      int
	numCells    int
	idxToCoords []arena.Coords
	neighbors   [][6]int32
	fieldCells  []int32
	walkCells   []int32
}

func (l *simLayout) index(c arena.Coords) int32 {
	if c.Row < l.minRow || c.Row > l.maxRow || c.Col < l.minCol || c.Col > l.maxCol {
		return -1
	}
	return int32((c.Row-l.minRow)*l.stride + (c.Col - l.minCol))
}

type simState struct {
	layout        *simLayout
	cells         []simCell
	resources     [6]uint
	initResources [6]uint
	turn          uint
	numPlayers    int
	rules         arena.Rules
	gameOver      bool
	beesScratch   [6][]int32
	hivesScratch  [6][]int32
	distCache     [6][]int16
	distDirty     [6]bool
	bfsQueue      []int32
}

func buildSimLayoutAndState(
	state *arena.GameState,
	mem *mapMemory,
	playerID int,
	ownHives []arena.Coords,
) *simState {
	minRow, maxRow := 1<<20, -(1 << 20)
	minCol, maxCol := 1<<20, -(1 << 20)
	expand := func(c arena.Coords) {
		if c.Row < minRow {
			minRow = c.Row
		}
		if c.Row > maxRow {
			maxRow = c.Row
		}
		if c.Col < minCol {
			minCol = c.Col
		}
		if c.Col > maxCol {
			maxCol = c.Col
		}
	}
	for c := range state.Hexes {
		expand(c)
	}
	if mem != nil {
		for c := range mem.known {
			expand(c)
		}
		for c := range mem.enemyHives {
			expand(c)
		}
	}
	if minRow > maxRow {
		minRow, maxRow, minCol, maxCol = 0, 0, 0, 0
	}

	stride := maxCol - minCol + 1
	numCells := (maxRow - minRow + 1) * stride
	layout := &simLayout{
		minRow:      minRow,
		maxRow:      maxRow,
		minCol:      minCol,
		maxCol:      maxCol,
		stride:      stride,
		numCells:    numCells,
		idxToCoords: make([]arena.Coords, numCells),
		neighbors:   make([][6]int32, numCells),
	}
	for r := minRow; r <= maxRow; r++ {
		for c := minCol; c <= maxCol; c++ {
			pos := arena.Coords{Row: r, Col: c}
			idx := int((r-minRow)*stride + (c - minCol))
			layout.idxToCoords[idx] = pos
			for dIdx, dir := range arena.AllDirections {
				layout.neighbors[idx][dIdx] = -1
				n := pos.Neighbour(dir)
				if n.Row >= minRow && n.Row <= maxRow && n.Col >= minCol && n.Col <= maxCol {
					layout.neighbors[idx][dIdx] = int32((n.Row-minRow)*stride + (n.Col - minCol))
				}
			}
		}
	}

	cells := make([]simCell, numCells)
	// Mark out-of-grid/unknown cells as ROCK so rollout bees never step into void.
	for i := range cells {
		cells[i].terrain = simTerrainRock
	}

	// Populate remembered terrain/resources first.
	if mem != nil {
		for c, kh := range mem.known {
			idx := layout.index(c)
			if idx < 0 {
				continue
			}
			switch kh.terrain {
			case arena.TerrainEmpty:
				cells[idx].terrain = simTerrainEmpty
			case arena.TerrainField:
				cells[idx].terrain = simTerrainField
				res := kh.resources
				if res > 255 {
					res = 255
				}
				cells[idx].resources = uint8(res)
			default:
				cells[idx].terrain = simTerrainRock
			}
		}
		for c, owner := range mem.observedEnemyWall {
			idx := layout.index(c)
			if idx < 0 || owner < 0 || owner >= state.NumPlayers {
				continue
			}
			if cells[idx].terrain != simTerrainRock {
				cells[idx].entType = simEntWall
				cells[idx].player = int8(owner)
			}
		}
		// Remembered enemy hives (if owner unknown, assign round-robin among opponents).
		nextOpp := 0
		if nextOpp == playerID && state.NumPlayers > 1 {
			nextOpp = 1
		}
		for eh := range mem.enemyHives {
			idx := layout.index(eh)
			if idx < 0 {
				continue
			}
			if cells[idx].terrain == simTerrainRock {
				cells[idx].terrain = simTerrainEmpty
			}
			owner := mem.enemyHiveOwner[eh]
			if owner < 0 || owner == playerID || owner >= state.NumPlayers {
				owner = nextOpp
				if state.NumPlayers > 1 {
					nextOpp = (nextOpp + 1) % state.NumPlayers
					if nextOpp == playerID {
						nextOpp = (nextOpp + 1) % state.NumPlayers
					}
				}
			}
			cells[idx].entType = simEntHive
			cells[idx].player = int8(owner)
		}
	}

	// Overlay exact live visible state.Hexes.
	visBeesByPlayer := [6]int{}
	for c, h := range state.Hexes {
		if h == nil {
			continue
		}
		idx := layout.index(c)
		if idx < 0 {
			continue
		}
		var terr uint8 = simTerrainRock
		switch h.Terrain {
		case arena.TerrainEmpty:
			terr = simTerrainEmpty
		case arena.TerrainField:
			terr = simTerrainField
		}
		res := h.Resources
		if res > 255 {
			res = 255
		}
		cells[idx] = simCell{
			terrain:   terr,
			resources: uint8(res),
		}
		if h.Entity != nil {
			cells[idx].player = int8(h.Entity.Player)
			switch h.Entity.Type {
			case arena.EntityBee:
				cells[idx].entType = simEntBee
				if h.Entity.HasFlower {
					cells[idx].flags = simFlagHasFlower
				}
				if h.Entity.Player >= 0 && h.Entity.Player < 6 {
					visBeesByPlayer[h.Entity.Player]++
				}
			case arena.EntityHive:
				cells[idx].entType = simEntHive
			case arena.EntityWall:
				cells[idx].entType = simEntWall
			}
		}
	}

	// Populate layout fieldCells and walkCells.
	for i := int32(0); i < int32(numCells); i++ {
		if cells[i].terrain != simTerrainRock {
			layout.walkCells = append(layout.walkCells, i)
			if cells[i].terrain == simTerrainField {
				layout.fieldCells = append(layout.fieldCells, i)
			}
		}
	}

	// Place conservative proxy out-of-FOV enemy bees next to remembered enemy hives so
	// rollouts do not assume an unseen enemy has 0 bees.
	if mem != nil && state.NumPlayers > 1 {
		for p := 0; p < state.NumPlayers && p < 6; p++ {
			if p == playerID {
				continue
			}
			obsBees := mem.enemyLastBeeCount[p]
			if obsBees <= visBeesByPlayer[p] {
				continue
			}
			need := min(5, obsBees-visBeesByPlayer[p])
			for eh, owner := range mem.enemyHiveOwner {
				if need <= 0 {
					break
				}
				if owner != p {
					continue
				}
				ehIdx := layout.index(eh)
				if ehIdx < 0 {
					continue
				}
				for dIdx := range 6 {
					if need <= 0 {
						break
					}
					nIdx := layout.neighbors[ehIdx][dIdx]
					if nIdx >= 0 && cells[nIdx].terrain != simTerrainRock && cells[nIdx].entType == simEntNone {
						if _, inVis := state.Hexes[layout.idxToCoords[nIdx]]; !inVis {
							cells[nIdx].entType = simEntBee
							cells[nIdx].player = int8(p)
							need--
						}
					}
				}
			}
		}
	}

	np := min(6, max(1, state.NumPlayers))
	s := &simState{
		layout:     layout,
		cells:      cells,
		turn:       state.Turn,
		numPlayers: np,
		rules:      state.Rules,
		gameOver:   state.GameOver,
		bfsQueue:   make([]int32, 0, len(layout.walkCells)),
	}
	if s.rules.StunChance <= 0 {
		s.rules.StunChance = 0.5
	}
	if s.rules.WallAttackChance <= 0 {
		s.rules.WallAttackChance = 1.0 / 6.0
	}
	s.resources[playerID] = state.PlayerFlowers(playerID)
	s.initResources[playerID] = s.resources[playerID]
	if mem != nil && np > 1 {
		for p := 0; p < np; p++ {
			if p == playerID {
				continue
			}
			// Calibrated conservative enemy flower pocket by turn and observed bees.
			var fl uint
			switch {
			case state.Turn < 16:
				beeCost := state.Rules.BeeCost
				if beeCost == 0 {
					beeCost = 6
				}
				fl = min(beeCost-1, state.Turn/2)
			case mem.observedEnemyBees[p] >= 12 && state.Turn >= 50:
				fl = 12
			case mem.observedEnemyBees[p] >= 8:
				fl = 10
			default:
				fl = 8
			}
			s.resources[p] = fl
			s.initResources[p] = fl
		}
	}
	for p := 0; p < np; p++ {
		s.distCache[p] = make([]int16, numCells)
		s.distDirty[p] = true
	}
	_ = ownHives
	return s
}

func (s *simState) cloneInto(dst *simState) {
	dst.layout = s.layout
	if cap(dst.cells) < len(s.cells) {
		dst.cells = make([]simCell, len(s.cells))
	} else {
		dst.cells = dst.cells[:len(s.cells)]
	}
	copy(dst.cells, s.cells)
	dst.resources = s.resources
	dst.initResources = s.initResources
	dst.turn = s.turn
	dst.numPlayers = s.numPlayers
	dst.rules = s.rules
	dst.gameOver = s.gameOver
	for p := 0; p < s.numPlayers; p++ {
		if cap(dst.distCache[p]) < len(s.distCache[p]) {
			dst.distCache[p] = make([]int16, len(s.distCache[p]))
		} else {
			dst.distCache[p] = dst.distCache[p][:len(s.distCache[p])]
		}
		if !s.distDirty[p] {
			copy(dst.distCache[p], s.distCache[p])
		}
		dst.distDirty[p] = s.distDirty[p]
	}
	if cap(dst.bfsQueue) < len(s.layout.walkCells) {
		dst.bfsQueue = make([]int32, 0, len(s.layout.walkCells))
	}
}

func (s *simState) clone() *simState {
	dst := &simState{}
	s.cloneInto(dst)
	return dst
}

func (s *simState) rebuildUnits() {
	for p := 0; p < s.numPlayers; p++ {
		s.beesScratch[p] = s.beesScratch[p][:0]
		s.hivesScratch[p] = s.hivesScratch[p][:0]
	}
	for _, idx := range s.layout.walkCells {
		c := s.cells[idx]
		if c.entType == simEntNone || c.player < 0 || int(c.player) >= s.numPlayers {
			continue
		}
		p := int(c.player)
		switch c.entType {
		case simEntBee:
			s.beesScratch[p] = append(s.beesScratch[p], idx)
		case simEntHive:
			s.hivesScratch[p] = append(s.hivesScratch[p], idx)
		}
	}
}

// ensureDepositDist computes shortest BFS step distance from any open/walkable hex adjacent
// to player p's hives (0 at deposit hexes, 10000 if unreachable).
func (s *simState) ensureDepositDist(p int) []int16 {
	dist := s.distCache[p]
	if !s.distDirty[p] {
		return dist
	}
	for i := range dist {
		dist[i] = 10000
	}
	q := s.bfsQueue[:0]
	for _, hvIdx := range s.hivesScratch[p] {
		for d := range 6 {
			nIdx := s.layout.neighbors[hvIdx][d]
			if nIdx < 0 {
				continue
			}
			nc := s.cells[nIdx]
			if nc.terrain == simTerrainRock {
				continue
			}
			if nc.entType == simEntHive || (nc.entType == simEntWall && int(nc.player) == p) {
				continue
			}
			if dist[nIdx] > 0 {
				dist[nIdx] = 0
				q = append(q, nIdx)
			}
		}
	}
	for head := 0; head < len(q); head++ {
		cur := q[head]
		nd := dist[cur] + 1
		for d := range 6 {
			nIdx := s.layout.neighbors[cur][d]
			if nIdx < 0 || dist[nIdx] <= nd {
				continue
			}
			nc := s.cells[nIdx]
			if nc.terrain == simTerrainRock {
				continue
			}
			if nc.entType == simEntHive || (nc.entType == simEntWall && int(nc.player) == p) {
				continue
			}
			dist[nIdx] = nd
			q = append(q, nIdx)
		}
	}
	s.bfsQueue = q
	s.distDirty[p] = false
	return dist
}

type simOrder struct {
	typ    arena.OrderType
	player int8
	srcIdx int32
	dirIdx int8
}

func arenaOrdersToSim(s *simState, playerID int, orders []*arena.Order) []simOrder {
	out := make([]simOrder, 0, len(orders))
	for _, o := range orders {
		if o == nil {
			continue
		}
		idx := s.layout.index(o.Coords)
		if idx < 0 {
			continue
		}
		dirIdx := int8(-1)
		if o.Type.RequiresDirection() {
			for i, d := range arena.AllDirections {
				if d == o.Direction {
					dirIdx = int8(i)
					break
				}
			}
			if dirIdx < 0 {
				continue
			}
		}
		out = append(out, simOrder{
			typ:    o.Type,
			player: int8(playerID),
			srcIdx: idx,
			dirIdx: dirIdx,
		})
	}
	return out
}

func (s *simState) step(ordersByPlayer [6][]simOrder, rng *rand.Rand) {
	if s.gameOver {
		return
	}
	// Clear per-turn acted/stunned flags.
	for _, idx := range s.layout.walkCells {
		s.cells[idx].flags &^= simFlagActed | simFlagStunned
	}

	maxRound := 0
	for p := 0; p < s.numPlayers; p++ {
		units := len(s.beesScratch[p]) + len(s.hivesScratch[p])
		limit := 2*units + 16
		if len(ordersByPlayer[p]) > limit {
			ordersByPlayer[p] = ordersByPlayer[p][:limit]
		}
		if len(ordersByPlayer[p]) > maxRound {
			maxRound = len(ordersByPlayer[p])
		}
	}

	var roundOrders [6]simOrder
	for round := 0; round < maxRound; round++ {
		nRound := 0
		for p := 0; p < s.numPlayers; p++ {
			if round < len(ordersByPlayer[p]) {
				roundOrders[nRound] = ordersByPlayer[p][round]
				nRound++
			}
		}
		if nRound > 1 {
			for i := nRound - 1; i > 0; i-- {
				j := rng.IntN(i + 1)
				roundOrders[i], roundOrders[j] = roundOrders[j], roundOrders[i]
			}
		}
		for i := 0; i < nRound; i++ {
			s.applySimOrder(roundOrders[i], rng)
		}
	}

	// Post-turn updates: Turn++, Regrowth, GameOver.
	s.turn++
	if s.rules.RegrowInterval > 0 && s.turn%s.rules.RegrowInterval == 0 {
		capFl := uint8(min(255, int(s.rules.FieldFlowers)))
		for _, idx := range s.layout.fieldCells {
			if s.cells[idx].resources > 0 && s.cells[idx].resources < capFl {
				s.cells[idx].resources++
			}
		}
	}

	resLeft := uint(0)
	for _, idx := range s.layout.fieldCells {
		resLeft += uint(s.cells[idx].resources)
	}
	if resLeft == 0 {
		for _, idx := range s.layout.walkCells {
			if s.cells[idx].entType == simEntBee && (s.cells[idx].flags&simFlagHasFlower) != 0 {
				resLeft++
				break
			}
		}
	}
	if resLeft == 0 || (s.rules.MaxTurns > 0 && s.turn >= s.rules.MaxTurns) {
		s.gameOver = true
	}
}

func (s *simState) applySimOrder(o simOrder, rng *rand.Rand) {
	if o.srcIdx < 0 || int(o.srcIdx) >= len(s.cells) {
		return
	}
	src := &s.cells[o.srcIdx]
	if src.entType == simEntNone || src.player != o.player {
		return
	}
	wantEnt := uint8(simEntBee)
	if o.typ == arena.OrderSpawn {
		wantEnt = simEntHive
	}
	if src.entType != wantEnt {
		return
	}
	if (src.flags&simFlagActed) != 0 || (src.flags&simFlagStunned) != 0 {
		return
	}
	src.flags |= simFlagActed

	p := int(o.player)
	switch o.typ {
	case arena.OrderMove:
		if o.dirIdx < 0 || o.dirIdx >= 6 {
			return
		}
		dstIdx := s.layout.neighbors[o.srcIdx][o.dirIdx]
		if dstIdx < 0 {
			return
		}
		dst := &s.cells[dstIdx]
		if dst.terrain == simTerrainRock || dst.entType != simEntNone {
			return
		}
		dst.entType = src.entType
		dst.player = src.player
		dst.flags = src.flags
		src.entType = simEntNone
		src.player = 0
		src.flags = 0

	case arena.OrderAttack:
		if o.dirIdx < 0 || o.dirIdx >= 6 {
			return
		}
		dstIdx := s.layout.neighbors[o.srcIdx][o.dirIdx]
		if dstIdx < 0 {
			return
		}
		dst := &s.cells[dstIdx]
		switch dst.entType {
		case simEntWall:
			if rng.Float64() < s.rules.WallAttackChance {
				owner := int(dst.player)
				dst.entType = simEntNone
				dst.player = 0
				dst.flags = 0
				if owner >= 0 && owner < s.numPlayers {
					s.distDirty[owner] = true
				}
			}
		case simEntBee:
			if rng.Float64() < s.rules.StunChance {
				dst.flags |= simFlagStunned
				if (dst.flags & simFlagHasFlower) != 0 {
					dst.flags &^= simFlagHasFlower
					src.flags |= simFlagHasFlower
				}
			}
		}

	case arena.OrderBuildWall:
		if o.dirIdx < 0 || o.dirIdx >= 6 || s.resources[p] < s.rules.WallCost {
			return
		}
		dstIdx := s.layout.neighbors[o.srcIdx][o.dirIdx]
		if dstIdx < 0 {
			return
		}
		dst := &s.cells[dstIdx]
		if dst.terrain == simTerrainRock || dst.entType != simEntNone {
			return
		}
		s.resources[p] -= s.rules.WallCost
		dst.entType = simEntWall
		dst.player = o.player
		dst.flags = 0
		s.distDirty[p] = true

	case arena.OrderBuildHive:
		if s.resources[p] < s.rules.HiveCost {
			return
		}
		s.resources[p] -= s.rules.HiveCost
		src.entType = simEntHive
		src.flags = 0
		s.distDirty[p] = true

	case arena.OrderForage:
		if (src.flags & simFlagHasFlower) != 0 {
			for d := range 6 {
				nIdx := s.layout.neighbors[o.srcIdx][d]
				if nIdx >= 0 && s.cells[nIdx].entType == simEntHive && s.cells[nIdx].player == o.player {
					src.flags &^= simFlagHasFlower
					s.resources[p]++
					return
				}
			}
			return
		}
		if src.terrain == simTerrainField && src.resources > 0 {
			src.resources--
			src.flags |= simFlagHasFlower
		}

	case arena.OrderSpawn:
		if o.dirIdx < 0 || o.dirIdx >= 6 || s.resources[p] < s.rules.BeeCost {
			return
		}
		dstIdx := s.layout.neighbors[o.srcIdx][o.dirIdx]
		if dstIdx < 0 {
			return
		}
		dst := &s.cells[dstIdx]
		if dst.terrain == simTerrainRock || dst.entType != simEntNone {
			return
		}
		s.resources[p] -= s.rules.BeeCost
		dst.entType = simEntBee
		dst.player = o.player
		dst.flags = 0
	}
}

type oppMode uint8

const (
	oppModeEcon oppMode = iota
	oppModeRush
	oppModeFFA
)

// fastRolloutDecide computes fast, legal rollout orders in ~15 microseconds per player.
// Used for opponent simulation (2-ply best-response / FFA) and Hero turns 1..H-1.
func fastRolloutDecide(
	s *simState,
	playerID int,
	isHero bool,
	antiRush bool,
	aggro bool,
	hiveRush bool,
	suppressHive bool,
	mode oppMode,
	buf []simOrder,
) []simOrder {
	orders := buf[:0]
	bees := s.beesScratch[playerID]
	hives := s.hivesScratch[playerID]
	if len(bees) == 0 {
		return orders
	}
	dist := s.ensureDepositDist(playerID)
	maxOrd := 2*(len(bees)+len(hives)) + 16
	remTurns := uint(1000)
	if s.rules.MaxTurns > 0 {
		if s.turn >= s.rules.MaxTurns {
			remTurns = 0
		} else {
			remTurns = s.rules.MaxTurns - s.turn
		}
	}

	var oppHives []int32
	var oppBees []int32
	var oppCarriers []int32
	for p := 0; p < s.numPlayers; p++ {
		if p == playerID {
			continue
		}
		oppHives = append(oppHives, s.hivesScratch[p]...)
		for _, bi := range s.beesScratch[p] {
			oppBees = append(oppBees, bi)
			if (s.cells[bi].flags & simFlagHasFlower) != 0 {
				oppCarriers = append(oppCarriers, bi)
			}
		}
	}

	// Track acted bees & reserved destinations via small linear slice/map-free check.
	// Using a tiny bitset over cell indices isn't even needed if we use a scratch slice or
	// check reserved in a small array (usually <= 50 bees!).
	var actedBuf [64]int32
	var reservedBuf [64]int32
	nActed := 0
	nReserved := 0
	isActed := func(idx int32) bool {
		for i := 0; i < nActed; i++ {
			if actedBuf[i] == idx {
				return true
			}
		}
		return false
	}
	markActed := func(idx int32) {
		if nActed < len(actedBuf) {
			actedBuf[nActed] = idx
			nActed++
		}
	}
	isReserved := func(idx int32) bool {
		for i := 0; i < nReserved; i++ {
			if reservedBuf[i] == idx {
				return true
			}
		}
		return false
	}
	markReserved := func(idx int32) {
		if nReserved < len(reservedBuf) {
			reservedBuf[nReserved] = idx
			nReserved++
		}
	}

	availFl := s.resources[playerID]

	hasAdjEmptyEnemy := func(cellIdx int32) int {
		cnt := 0
		for d := range 6 {
			nIdx := s.layout.neighbors[cellIdx][d]
			if nIdx >= 0 && s.cells[nIdx].entType == simEntBee && int(s.cells[nIdx].player) != playerID && (s.cells[nIdx].flags&simFlagHasFlower) == 0 {
				cnt++
			}
		}
		return cnt
	}
	pickCarrierStep := func(bIdx int32) (int8, int32, bool) {
		if int(dist[bIdx])+1 > int(remTurns) {
			return -1, -1, false
		}
		threatPenalty := 18.0
		if isHero && antiRush {
			threatPenalty = 26.0
		}
		zeroSlack := remTurns <= 10 && int(dist[bIdx])+2 >= int(remTurns)
		curScore := -float64(dist[bIdx]) * 20.0
		if !zeroSlack {
			curScore -= float64(hasAdjEmptyEnemy(bIdx)) * threatPenalty
		}
		bestDir := int8(-1)
		bestScore := curScore - 0.5
		bestDest := int32(-1)
		for d := range 6 {
			nIdx := s.layout.neighbors[bIdx][d]
			if nIdx < 0 {
				continue
			}
			nc := s.cells[nIdx]
			if nc.terrain == simTerrainRock || nc.entType != simEntNone || isReserved(nIdx) {
				continue
			}
			sc := -float64(dist[nIdx]) * 20.0
			if remTurns > 10 || int(dist[nIdx])+2 < int(remTurns) {
				sc -= float64(hasAdjEmptyEnemy(nIdx)) * threatPenalty
			}
			if sc > bestScore {
				bestScore = sc
				bestDir = int8(d)
				bestDest = nIdx
			}
		}
		return bestDir, bestDest, bestDir >= 0
	}

	// 1a. Urgent threatened deposits (Round 0) and threatened carrier escapes (Phase A)
	// before steals/harvests so rollouts mirror real Phase A -> Phase C2 interleaving.
	for _, bIdx := range bees {
		if len(orders) >= maxOrd {
			break
		}
		c := s.cells[bIdx]
		if (c.flags&simFlagHasFlower) == 0 || hasAdjEmptyEnemy(bIdx) == 0 {
			continue
		}
		if dist[bIdx] == 0 {
			orders = append(orders, simOrder{typ: arena.OrderForage, player: int8(playerID), srcIdx: bIdx})
			markActed(bIdx)
			availFl++
			continue
		}
		if bestDir, bestDest, ok := pickCarrierStep(bIdx); ok {
			orders = append(orders, simOrder{typ: arena.OrderMove, player: int8(playerID), srcIdx: bIdx, dirIdx: bestDir})
			markReserved(bestDest)
			markActed(bIdx)
		}
	}

	// 1b. Safe immediate deposits and adjacent carrier steals.
	for _, bIdx := range bees {
		if len(orders) >= maxOrd || isActed(bIdx) {
			continue
		}
		c := s.cells[bIdx]
		if (c.flags&simFlagHasFlower) != 0 && dist[bIdx] == 0 {
			orders = append(orders, simOrder{typ: arena.OrderForage, player: int8(playerID), srcIdx: bIdx})
			markActed(bIdx)
			availFl++
			continue
		}
		if (c.flags & simFlagHasFlower) == 0 {
			for d := range 6 {
				nIdx := s.layout.neighbors[bIdx][d]
				if nIdx >= 0 && s.cells[nIdx].entType == simEntBee && int(s.cells[nIdx].player) != playerID && (s.cells[nIdx].flags&simFlagHasFlower) != 0 {
					orders = append(orders, simOrder{typ: arena.OrderAttack, player: int8(playerID), srcIdx: bIdx, dirIdx: int8(d)})
					markActed(bIdx)
					break
				}
			}
		}
	}

	// 2. Rush harassment / anti-rush escort stun before harvest/move.
	if (!isHero && mode == oppModeRush) || (isHero && antiRush) {
		for _, bIdx := range bees {
			if len(orders) >= maxOrd || isActed(bIdx) {
				continue
			}
			if (s.cells[bIdx].flags & simFlagHasFlower) != 0 {
				continue
			}
			for d := range 6 {
				nIdx := s.layout.neighbors[bIdx][d]
				if nIdx < 0 || s.cells[nIdx].entType != simEntBee || int(s.cells[nIdx].player) == playerID {
					continue
				}
				shouldAtk := !isHero && mode == oppModeRush
				if isHero && antiRush {
					// Stun empty enemy if it threatens an adjacent friendly carrier.
					for d2 := range 6 {
						cIdx := s.layout.neighbors[nIdx][d2]
						if cIdx >= 0 && s.cells[cIdx].entType == simEntBee && int(s.cells[cIdx].player) == playerID && (s.cells[cIdx].flags&simFlagHasFlower) != 0 {
							shouldAtk = true
							break
						}
					}
				}
				if shouldAtk {
					orders = append(orders, simOrder{typ: arena.OrderAttack, player: int8(playerID), srcIdx: bIdx, dirIdx: int8(d)})
					markActed(bIdx)
					break
				}
			}
		}
	}

	// 3. Build Hive if standing on a 3+ adjacent alive-field spot (and affordable),
	// or reserve HiveCost & advance a nearby empty bee onto a prime 3+ field cluster.
	targetHives := 6
	if hiveRush {
		targetHives = 8
	}
	hiveReserve := uint(0)
	hiveBuilderIdx := int32(-1)
	hiveAnchorIdx := int32(-1)
	if !suppressHive && s.rules.HiveCost > 0 && len(hives) < targetHives && len(bees) >= 5 && remTurns >= 140 {
		bestAnchorIdx := int32(-1)
		bestAdjF := 2
		for _, cIdx := range s.layout.walkCells {
			c := s.cells[cIdx]
			if c.terrain != simTerrainEmpty || dist[cIdx] < 3 {
				continue
			}
			if c.entType != simEntNone && !(c.entType == simEntBee && int(c.player) == playerID && (c.flags&simFlagHasFlower) == 0) {
				continue
			}
			adjF := 0
			for d := range 6 {
				nIdx := s.layout.neighbors[cIdx][d]
				if nIdx >= 0 && s.cells[nIdx].terrain == simTerrainField && s.cells[nIdx].resources > 0 {
					adjF++
				}
			}
			if adjF > bestAdjF {
				bestAdjF = adjF
				bestAnchorIdx = cIdx
			}
		}
		if bestAnchorIdx >= 0 {
			if availFl >= s.rules.HiveCost && s.cells[bestAnchorIdx].entType == simEntBee && int(s.cells[bestAnchorIdx].player) == playerID && !isActed(bestAnchorIdx) {
				orders = append(orders, simOrder{typ: arena.OrderBuildHive, player: int8(playerID), srcIdx: bestAnchorIdx})
				markActed(bestAnchorIdx)
				availFl -= s.rules.HiveCost
			} else if availFl+6 >= s.rules.HiveCost {
				anchorPos := s.layout.idxToCoords[bestAnchorIdx]
				bestB := int32(-1)
				bestD := 4
				for _, bIdx := range bees {
					if isActed(bIdx) || (s.cells[bIdx].flags&simFlagHasFlower) != 0 {
						continue
					}
					if d := s.layout.idxToCoords[bIdx].Distance(anchorPos); d <= 3 && d < bestD {
						bestD = d
						bestB = bIdx
					}
				}
				if bestB >= 0 {
					hiveReserve = s.rules.HiveCost
					hiveBuilderIdx = bestB
					hiveAnchorIdx = bestAnchorIdx
				}
			}
		}
	}

	// 4. Local harvests (respecting 1-flower seed preservation except in endgame drain).
	for _, bIdx := range bees {
		if len(orders) >= maxOrd || isActed(bIdx) {
			continue
		}
		if (s.cells[bIdx].flags & simFlagHasFlower) != 0 {
			continue
		}
		c := s.cells[bIdx]
		if c.terrain == simTerrainField && c.resources > 0 {
			d := int(dist[bIdx])
			canBank := uint(d+2) <= remTurns
			if !canBank {
				continue
			}
			lastRegrowTurn := uint(0)
			if s.rules.RegrowInterval > 0 && s.rules.MaxTurns > uint(d+2) {
				lastRegrowTurn = ((s.rules.MaxTurns - uint(d+2)) / s.rules.RegrowInterval) * s.rules.RegrowInterval
			}
			endgameDrain := remTurns <= 25 && s.turn >= lastRegrowTurn
			seedDeny := false
			if !isHero && mode == oppModeRush && c.resources == 1 && d >= 3 && len(oppHives) > 0 {
				bPos := s.layout.idxToCoords[bIdx]
				for _, oh := range oppHives {
					if bPos.Distance(s.layout.idxToCoords[oh]) <= 3 {
						seedDeny = true
						break
					}
				}
			}
			if c.resources > 1 || endgameDrain || seedDeny {
				orders = append(orders, simOrder{typ: arena.OrderForage, player: int8(playerID), srcIdx: bIdx})
				markActed(bIdx)
			}
		}
	}

	// 5. Movement: carriers return to hive; empty bees move to best alive field (or chase/raid).
	// Collect up to 16 best alive fields for fast distance check.
	var aliveFields [64]int32
	nFields := 0
	for _, fIdx := range s.layout.fieldCells {
		if s.cells[fIdx].resources > 1 || (remTurns <= 35 && s.cells[fIdx].resources > 0) {
			if nFields < len(aliveFields) {
				aliveFields[nFields] = fIdx
				nFields++
			}
		}
	}

	raidersUsed := 0
	maxRaiders := 0
	if !isHero && mode == oppModeRush {
		if len(bees) >= 12 {
			maxRaiders = min(3, len(bees)/4)
		} else if len(bees) >= 6 {
			maxRaiders = 2
		} else if len(bees) >= 4 {
			maxRaiders = 1
		}
	} else if isHero && aggro && len(oppCarriers) > 0 {
		maxRaiders = min(2, max(1, len(bees)/5))
	}

	for _, bIdx := range bees {
		if len(orders) >= maxOrd || isActed(bIdx) {
			continue
		}
		hasFl := (s.cells[bIdx].flags & simFlagHasFlower) != 0
		bPos := s.layout.idxToCoords[bIdx]

		if hasFl {
			if bestDir, bestDest, ok := pickCarrierStep(bIdx); ok {
				orders = append(orders, simOrder{typ: arena.OrderMove, player: int8(playerID), srcIdx: bIdx, dirIdx: bestDir})
				markReserved(bestDest)
				markActed(bIdx)
			}
			continue
		}

		// Empty bee: choose target (hive builder -> raid/intercept -> alive field).
		var target arena.Coords
		hasTarget := false
		if hiveBuilderIdx == bIdx && hiveAnchorIdx >= 0 {
			target = s.layout.idxToCoords[hiveAnchorIdx]
			hasTarget = true
		}
		if !hasTarget && raidersUsed < maxRaiders {
			if len(oppCarriers) > 0 {
				bestD := 999
				chaseLim := 5
				if !isHero && mode == oppModeRush {
					chaseLim = 6
				}
				for _, oc := range oppCarriers {
					ocPos := s.layout.idxToCoords[oc]
					if d := bPos.Distance(ocPos); d < bestD && d <= chaseLim {
						bestD = d
						target = ocPos
						hasTarget = true
					}
				}
			} else if !isHero && mode == oppModeRush && len(oppHives) > 0 {
				bestD := 999
				for _, oh := range oppHives {
					ohPos := s.layout.idxToCoords[oh]
					// Prefer enemy hive-adjacent alive fields when raiding.
					for d := range 6 {
						nIdx := s.layout.neighbors[oh][d]
						if nIdx >= 0 && s.cells[nIdx].terrain == simTerrainField && s.cells[nIdx].resources > 0 {
							nPos := s.layout.idxToCoords[nIdx]
							if dd := bPos.Distance(nPos); dd < bestD {
								bestD = dd
								target = nPos
								hasTarget = true
							}
						}
					}
					if !hasTarget {
						if d := bPos.Distance(ohPos); d < bestD {
							bestD = d
							target = ohPos
							hasTarget = true
						}
					}
				}
			}
			if hasTarget {
				raidersUsed++
			}
		}
		if !hasTarget && nFields > 0 {
			bestScore := -1e9
			for i := 0; i < nFields; i++ {
				fIdx := aliveFields[i]
				if s.cells[fIdx].entType != simEntNone && fIdx != bIdx {
					continue
				}
				fPos := s.layout.idxToCoords[fIdx]
				dBF := bPos.Distance(fPos)
				dFH := int(dist[fIdx])
				if uint(dBF+dFH+2) > remTurns {
					continue
				}
				sc := float64(s.cells[fIdx].resources)*3.0 - float64(dBF*2+dFH)
				if sc > bestScore {
					bestScore = sc
					target = fPos
					hasTarget = true
				}
			}
		}
		if !hasTarget && remTurns <= 25 && len(oppCarriers) > 0 {
			bestD := 999
			for _, oc := range oppCarriers {
				ocPos := s.layout.idxToCoords[oc]
				if d := bPos.Distance(ocPos); d < bestD {
					bestD = d
					target = ocPos
					hasTarget = true
				}
			}
		}
		if !hasTarget {
			continue
		}

		bestDir := int8(-1)
		bestD := bPos.Distance(target)
		bestDest := int32(-1)
		for d := range 6 {
			nIdx := s.layout.neighbors[bIdx][d]
			if nIdx < 0 {
				continue
			}
			nc := s.cells[nIdx]
			if nc.terrain == simTerrainRock || nc.entType != simEntNone || isReserved(nIdx) {
				continue
			}
			nd := s.layout.idxToCoords[nIdx].Distance(target)
			if nd < bestD {
				bestD = nd
				bestDir = int8(d)
				bestDest = nIdx
			}
		}
		if bestDir >= 0 {
			orders = append(orders, simOrder{typ: arena.OrderMove, player: int8(playerID), srcIdx: bIdx, dirIdx: bestDir})
			markReserved(bestDest)
			markActed(bIdx)
		}
	}

	// 6. Fast economic spawning when affordable and not in final 24 turns.
	spawnFl := uint(0)
	if availFl > hiveReserve {
		spawnFl = availFl - hiveReserve
	}
	beeCap := min(40, len(hives)*7+6)
	if !isHero && mode == oppModeFFA {
		beeCap = min(30, len(hives)*6+4)
	}
	if s.rules.BeeCost > 0 && spawnFl >= s.rules.BeeCost && len(bees) < beeCap && remTurns > 24 {
		curBees := len(bees)
		for _, hvIdx := range hives {
			if len(orders)+1 >= maxOrd || spawnFl < s.rules.BeeCost || curBees >= beeCap {
				break
			}
			bestDir := int8(-1)
			bestDest := int32(-1)
			bestField := false
			for d := range 6 {
				nIdx := s.layout.neighbors[hvIdx][d]
				if nIdx < 0 {
					continue
				}
				nc := s.cells[nIdx]
				if nc.terrain == simTerrainRock || nc.entType != simEntNone || isReserved(nIdx) {
					continue
				}
				isF := nc.terrain == simTerrainField && nc.resources > 1
				if bestDir < 0 || (isF && !bestField) {
					bestDir = int8(d)
					bestDest = nIdx
					bestField = isF
				}
			}
			if bestDir >= 0 {
				orders = append(orders, simOrder{typ: arena.OrderSpawn, player: int8(playerID), srcIdx: hvIdx, dirIdx: bestDir})
				markReserved(bestDest)
				spawnFl -= s.rules.BeeCost
				availFl -= s.rules.BeeCost
				curBees++
				if bestField && len(orders) < maxOrd {
					orders = append(orders, simOrder{typ: arena.OrderForage, player: int8(playerID), srcIdx: bestDest})
				}
			}
		}
	}
	return orders
}

func minInt32(a, b int32) int32 {
	if a < b {
		return a
	}
	return b
}

var _ = slices.Sort[[]int32]
