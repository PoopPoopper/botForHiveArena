package bot

import (
	"NPC/internal/arena"
)

const infDist = 1 << 28

// dialQueue is a zero-boxing circular bucket priority queue (Dial's algorithm) for small
// positive integer edge weights (1..maxStepCost). Pushing and popping are O(1) amortized
// and produce exact, mathematically unique shortest distances.
type dialQueue struct {
	buckets [][]arena.Coords
	curDist int
	size    int
}

func newDialQueue(maxStepCost int) dialQueue {
	if maxStepCost < 1 {
		maxStepCost = 1
	}
	return dialQueue{
		buckets: make([][]arena.Coords, maxStepCost+1),
	}
}

func (q *dialQueue) push(pos arena.Coords, dist int) {
	idx := dist % len(q.buckets)
	q.buckets[idx] = append(q.buckets[idx], pos)
	q.size++
}

func (q *dialQueue) pop() (arena.Coords, int, bool) {
	if q.size == 0 {
		return arena.Coords{}, 0, false
	}
	n := len(q.buckets)
	for {
		idx := q.curDist % n
		b := q.buckets[idx]
		if len(b) > 0 {
			last := len(b) - 1
			pos := b[last]
			q.buckets[idx] = b[:last]
			q.size--
			return pos, q.curDist, true
		}
		q.curDist++
	}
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
	return distanceFieldWeightedWithCosts(mem, sources, nil, blocked, enemyWalls, wallStepCost)
}

// distanceFieldWeightedWithCosts generalizes distanceFieldWeighted with optional per-source
// initial costs (e.g., penalizing deposit hexes currently occupied by enemy bees so carrying
// bees prefer open deposit hexes or breaking enemy-wall hive blockades).
func distanceFieldWeightedWithCosts(
	mem *mapMemory,
	sources []arena.Coords,
	sourceCosts map[arena.Coords]int,
	blocked map[arena.Coords]bool,
	enemyWalls map[arena.Coords]bool,
	wallStepCost int,
) map[arena.Coords]int {
	if len(enemyWalls) == 0 && len(sourceCosts) == 0 {
		return distanceField(mem, sources, blocked)
	}
	dist := make(map[arena.Coords]int, len(mem.known))
	if len(sources) == 0 {
		return dist
	}

	maxCost := max(1, wallStepCost)
	for _, c := range sourceCosts {
		if c > maxCost {
			maxCost = c
		}
	}

	q := newDialQueue(maxCost)
	for _, src := range sources {
		initCost := 0
		if sourceCosts != nil {
			initCost = max(0, sourceCosts[src])
		}
		if old, seen := dist[src]; seen && old <= initCost {
			continue
		}
		dist[src] = initCost
		q.push(src, initCost)
	}

	for {
		cur, curDist, ok := q.pop()
		if !ok {
			break
		}
		if curDist != dist[cur] {
			continue
		}
		// A bee moves from neighbor `prev` INTO `cur`, so entering an enemy wall at `cur`
		// incurs wallStepCost (expected attacks to destroy + 1 step onto it).
		stepCost := 1
		if enemyWalls[cur] && wallStepCost > 1 {
			stepCost = wallStepCost
		}
		nextDist := curDist + stepCost
		for _, dir := range arena.AllDirections {
			prev := cur.Neighbour(dir)
			if !mem.isWalkable(prev) || blocked[prev] {
				continue
			}
			if old, seen := dist[prev]; !seen || nextDist < old {
				dist[prev] = nextDist
				q.push(prev, nextDist)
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

	q := newDialQueue(max(1, max(wallStepCost, softCost)))
	for _, src := range sources {
		if _, seen := dist[src]; seen {
			continue
		}
		dist[src] = 0
		q.push(src, 0)
	}

	for {
		cur, curDist, ok := q.pop()
		if !ok {
			break
		}
		if curDist != dist[cur] {
			continue
		}
		stepCost := 1
		if enemyWalls[cur] && wallStepCost > stepCost {
			stepCost = wallStepCost
		}
		if softBlocked[cur] && softCost > stepCost {
			stepCost = softCost
		}
		nextDist := curDist + stepCost
		for _, dir := range arena.AllDirections {
			prev := cur.Neighbour(dir)
			if !mem.isWalkable(prev) || blocked[prev] {
				continue
			}
			if old, seen := dist[prev]; !seen || nextDist < old {
				dist[prev] = nextDist
				q.push(prev, nextDist)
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

	q := newDialQueue(max(1, wallStepCost))
	q.push(start, 0)

	for {
		cur, curDist, ok := q.pop()
		if !ok {
			break
		}
		if curDist != dist[cur] {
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
			nextDist := curDist + stepCost
			if old, seen := dist[next]; !seen || nextDist < old {
				dist[next] = nextDist
				q.push(next, nextDist)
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
