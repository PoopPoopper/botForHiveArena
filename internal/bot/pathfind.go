package bot

import (
	"container/heap"

	"NPC/internal/arena"
)

const infDist = 1 << 28

type pqItem struct {
	pos  arena.Coords
	dist int
}

type coordPQ []pqItem

func (pq coordPQ) Len() int { return len(pq) }
func (pq coordPQ) Less(i, j int) bool {
	if pq[i].dist != pq[j].dist {
		return pq[i].dist < pq[j].dist
	}
	return compareCoords(pq[i].pos, pq[j].pos) < 0
}
func (pq coordPQ) Swap(i, j int) { pq[i], pq[j] = pq[j], pq[i] }
func (pq *coordPQ) Push(x any)   { *pq = append(*pq, x.(pqItem)) }
func (pq *coordPQ) Pop() any {
	old := *pq
	n := len(old)
	item := old[n-1]
	*pq = old[:n-1]
	return item
}

// distanceField runs a deterministic multi-source BFS on the known walkable hex graph,
// avoiding any coordinates in blocked. Returns shortest step distance from the nearest source.
func distanceField(mem *mapMemory, sources []arena.Coords, blocked map[arena.Coords]bool) map[arena.Coords]int {
	dist := make(map[arena.Coords]int, len(mem.known))
	if len(sources) == 0 {
		return dist
	}

	queue := make([]arena.Coords, 0, len(mem.known))
	for _, src := range sources {
		if _, seen := dist[src]; seen {
			continue
		}
		dist[src] = 0
		queue = append(queue, src)
	}

	for head := 0; head < len(queue); head++ {
		cur := queue[head]
		nextDist := dist[cur] + 1
		for _, dir := range arena.AllDirections {
			next := cur.Neighbour(dir)
			if _, seen := dist[next]; seen {
				continue
			}
			if !mem.isWalkable(next) || blocked[next] {
				continue
			}
			dist[next] = nextDist
			queue = append(queue, next)
		}
	}
	return dist
}

// distanceFieldWeighted computes shortest expected turn distance to the nearest source,
// treating enemyWalls as traversable at cost wallStepCost (expected break turns + 1 move)
// when stepping into an enemy wall hex. Falls back to unweighted BFS when no enemy walls exist.
func distanceFieldWeighted(
	mem *mapMemory,
	sources []arena.Coords,
	blocked map[arena.Coords]bool,
	enemyWalls map[arena.Coords]bool,
	wallStepCost int,
) map[arena.Coords]int {
	if len(enemyWalls) == 0 || wallStepCost <= 0 {
		return distanceField(mem, sources, blocked)
	}
	dist := make(map[arena.Coords]int, len(mem.known))
	if len(sources) == 0 {
		return dist
	}

	pq := make(coordPQ, 0, len(mem.known))
	for _, src := range sources {
		if _, seen := dist[src]; seen {
			continue
		}
		dist[src] = 0
		pq = append(pq, pqItem{pos: src, dist: 0})
	}
	heap.Init(&pq)

	for pq.Len() > 0 {
		item := heap.Pop(&pq).(pqItem)
		cur := item.pos
		if item.dist != dist[cur] {
			continue
		}
		// A bee moves from neighbor `prev` INTO `cur`, so entering an enemy wall at `cur`
		// incurs wallStepCost (expected attacks to destroy + 1 step onto it).
		stepCost := 1
		if enemyWalls[cur] {
			stepCost = wallStepCost
		}
		nextDist := item.dist + stepCost
		for _, dir := range arena.AllDirections {
			prev := cur.Neighbour(dir)
			if !mem.isWalkable(prev) || blocked[prev] {
				continue
			}
			if old, seen := dist[prev]; !seen || nextDist < old {
				dist[prev] = nextDist
				heap.Push(&pq, pqItem{pos: prev, dist: nextDist})
			}
		}
	}
	return dist
}

// distanceFieldDynamic computes shortest expected turn distance to the nearest source while
// penalizing currently occupied/reserved hexes (softBlocked at softCost) and enemy walls
// (at wallStepCost). Used as a deadlock/detour fallback for bees blocked by non-yielding obstacles.
func distanceFieldDynamic(
	mem *mapMemory,
	sources []arena.Coords,
	blocked map[arena.Coords]bool,
	enemyWalls map[arena.Coords]bool,
	wallStepCost int,
	softBlocked map[arena.Coords]bool,
	softCost int,
) map[arena.Coords]int {
	dist := make(map[arena.Coords]int, len(mem.known))
	if len(sources) == 0 {
		return dist
	}

	pq := make(coordPQ, 0, len(mem.known))
	for _, src := range sources {
		if _, seen := dist[src]; seen {
			continue
		}
		dist[src] = 0
		pq = append(pq, pqItem{pos: src, dist: 0})
	}
	heap.Init(&pq)

	for pq.Len() > 0 {
		item := heap.Pop(&pq).(pqItem)
		cur := item.pos
		if item.dist != dist[cur] {
			continue
		}
		stepCost := 1
		if enemyWalls[cur] && wallStepCost > stepCost {
			stepCost = wallStepCost
		}
		if softBlocked[cur] && softCost > stepCost {
			stepCost = softCost
		}
		nextDist := item.dist + stepCost
		for _, dir := range arena.AllDirections {
			prev := cur.Neighbour(dir)
			if !mem.isWalkable(prev) || blocked[prev] {
				continue
			}
			if old, seen := dist[prev]; !seen || nextDist < old {
				dist[prev] = nextDist
				heap.Push(&pq, pqItem{pos: prev, dist: nextDist})
			}
		}
	}
	return dist
}

// bfsPaths holds single-source shortest distances from an origin hex.
type bfsPaths struct {
	dist map[arena.Coords]int
}

// computeBFS runs a deterministic single-source BFS from start over walkable known hexes
// not in blocked.
func computeBFS(mem *mapMemory, start arena.Coords, blocked map[arena.Coords]bool) bfsPaths {
	dist := make(map[arena.Coords]int, len(mem.known))
	dist[start] = 0

	queue := make([]arena.Coords, 0, len(mem.known))
	queue = append(queue, start)

	for head := 0; head < len(queue); head++ {
		cur := queue[head]
		nextDist := dist[cur] + 1
		for _, dir := range arena.AllDirections {
			next := cur.Neighbour(dir)
			if _, seen := dist[next]; seen {
				continue
			}
			if !mem.isWalkable(next) || blocked[next] {
				continue
			}
			dist[next] = nextDist
			queue = append(queue, next)
		}
	}
	return bfsPaths{dist: dist}
}

// computeBFSWeighted runs single-source shortest paths from start, allowing traversal through
// enemyWalls at cost wallStepCost. Falls back to unweighted BFS when no enemy walls exist.
func computeBFSWeighted(
	mem *mapMemory,
	start arena.Coords,
	blocked map[arena.Coords]bool,
	enemyWalls map[arena.Coords]bool,
	wallStepCost int,
) bfsPaths {
	if len(enemyWalls) == 0 || wallStepCost <= 0 {
		return computeBFS(mem, start, blocked)
	}
	dist := make(map[arena.Coords]int, len(mem.known))
	dist[start] = 0

	pq := coordPQ{{pos: start, dist: 0}}
	heap.Init(&pq)

	for pq.Len() > 0 {
		item := heap.Pop(&pq).(pqItem)
		cur := item.pos
		if item.dist != dist[cur] {
			continue
		}
		for _, dir := range arena.AllDirections {
			next := cur.Neighbour(dir)
			if !mem.isWalkable(next) || blocked[next] {
				continue
			}
			stepCost := 1
			if enemyWalls[next] {
				stepCost = wallStepCost
			}
			nextDist := item.dist + stepCost
			if old, seen := dist[next]; !seen || nextDist < old {
				dist[next] = nextDist
				heap.Push(&pq, pqItem{pos: next, dist: nextDist})
			}
		}
	}
	return bfsPaths{dist: dist}
}

func (p bfsPaths) distance(target arena.Coords) int {
	if d, ok := p.dist[target]; ok {
		return d
	}
	return infDist
}

// distanceToAdjacent returns the minimum distance in distMap among the 6 neighbors of target.
// Useful for reaching a hex adjacent to a hive (which itself is occupied and not walkable).
func distanceToAdjacent(distMap map[arena.Coords]int, target arena.Coords) int {
	best := infDist
	for _, n := range target.Neighbours() {
		if d, ok := distMap[n]; ok && d < best {
			best = d
		}
	}
	return best
}
