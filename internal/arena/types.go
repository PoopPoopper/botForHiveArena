package arena

import (
	"fmt"
	"strconv"
	"strings"
)

// Coords represents a pointy-top hex coordinate in doubled-width format (row, col).
// It marshals and unmarshals as "<row>,<col>" for both JSON map keys and fields.
type Coords struct {
	Row int
	Col int
}

// String returns the "<row>,<col>" wire representation.
func (c Coords) String() string {
	return strconv.Itoa(c.Row) + "," + strconv.Itoa(c.Col)
}

// MarshalText implements encoding.TextMarshaler.
func (c Coords) MarshalText() ([]byte, error) {
	return []byte(c.String()), nil
}

// UnmarshalText implements encoding.TextUnmarshaler.
func (c *Coords) UnmarshalText(text []byte) error {
	rowStr, colStr, ok := strings.Cut(string(text), ",")
	if !ok {
		return fmt.Errorf("invalid coords %q: missing comma", string(text))
	}
	row, err := strconv.Atoi(strings.TrimSpace(rowStr))
	if err != nil {
		return fmt.Errorf("invalid coords %q: row: %w", string(text), err)
	}
	col, err := strconv.Atoi(strings.TrimSpace(colStr))
	if err != nil {
		return fmt.Errorf("invalid coords %q: col: %w", string(text), err)
	}
	c.Row = row
	c.Col = col
	return nil
}

// Terrain represents the underlying ground type of a hex.
type Terrain string

const (
	TerrainEmpty Terrain = "EMPTY"
	TerrainRock  Terrain = "ROCK"
	TerrainField Terrain = "FIELD"
)

// IsWalkable reports whether units can move onto or build on this terrain.
func (t Terrain) IsWalkable() bool {
	return t != TerrainRock
}

// EntityType identifies the kind of entity occupying a hex.
type EntityType string

const (
	EntityWall EntityType = "WALL"
	EntityHive EntityType = "HIVE"
	EntityBee  EntityType = "BEE"
)

// OrderType identifies an action submitted by a player.
type OrderType string

const (
	OrderMove      OrderType = "MOVE"
	OrderAttack    OrderType = "ATTACK"
	OrderBuildWall OrderType = "BUILD_WALL"
	OrderBuildHive OrderType = "BUILD_HIVE"
	OrderForage    OrderType = "FORAGE"
	OrderSpawn     OrderType = "SPAWN"
)

// Direction represents one of the six hex directions.
type Direction string

const (
	DirE  Direction = "E"
	DirNE Direction = "NE"
	DirNW Direction = "NW"
	DirW  Direction = "W"
	DirSW Direction = "SW"
	DirSE Direction = "SE"
)

// AllDirections lists all six valid hex directions in canonical order.
var AllDirections = [6]Direction{DirE, DirNE, DirNW, DirW, DirSW, DirSE}

// IsValid reports whether d is one of the six valid hex directions.
func (d Direction) IsValid() bool {
	switch d {
	case DirE, DirNE, DirNW, DirW, DirSW, DirSE:
		return true
	default:
		return false
	}
}

// DirectionOffset returns the (dRow, dCol) delta for a direction in doubled-width coords.
func DirectionOffset(d Direction) (dRow, dCol int, ok bool) {
	switch d {
	case DirE:
		return 0, 2, true
	case DirNE:
		return -1, 1, true
	case DirNW:
		return -1, -1, true
	case DirW:
		return 0, -2, true
	case DirSW:
		return 1, -1, true
	case DirSE:
		return 1, 1, true
	default:
		return 0, 0, false
	}
}

// Neighbour returns the adjacent hex in direction d.
func (c Coords) Neighbour(d Direction) Coords {
	dRow, dCol, _ := DirectionOffset(d)
	return Coords{Row: c.Row + dRow, Col: c.Col + dCol}
}

// Neighbours returns all six adjacent coordinates in AllDirections order.
func (c Coords) Neighbours() [6]Coords {
	var out [6]Coords
	for i, d := range AllDirections {
		out[i] = c.Neighbour(d)
	}
	return out
}

// Distance computes the hex grid distance between two doubled-width coordinates.
func (c Coords) Distance(other Coords) int {
	dcol := absInt(c.Col - other.Col)
	drow := absInt(c.Row - other.Row)
	return drow + max(0, (dcol-drow)/2)
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// OrderStatus represents the server-assigned resolution status of an order.
type OrderStatus string

const (
	StatusPending            OrderStatus = "PENDING"
	StatusInvalidOrder       OrderStatus = "INVALID_ORDER"
	StatusInvalidUnit        OrderStatus = "INVALID_UNIT"
	StatusBlocked            OrderStatus = "BLOCKED"
	StatusInvalidTarget      OrderStatus = "INVALID_TARGET"
	StatusCannotForage       OrderStatus = "CANNOT_FORAGE"
	StatusNotEnoughResources OrderStatus = "NOT_ENOUGH_RESOURCES"
	StatusUnitAlreadyActed   OrderStatus = "UNIT_ALREADY_ACTED"
	StatusUnitStunned        OrderStatus = "UNIT_STUNNED"
	StatusOK                 OrderStatus = "OK"
)

// GameState matches the JSON payload returned by GET /game.
type GameState struct {
	NumPlayers      int             `json:"numPlayers"`
	Turn            uint            `json:"turn"`
	Rules           Rules           `json:"rules"`
	Hexes           map[Coords]*Hex `json:"hexes"`
	PlayerResources []uint          `json:"playerResources"`
	Winners         []int           `json:"winners,omitempty"`
	GameOver        bool            `json:"gameOver"`
}

// Rules matches the tunable rule parameters in GameState.
type Rules struct {
	FieldFlowers     uint    `json:"fieldFlowers"`
	RegrowInterval   uint    `json:"regrowInterval"`
	BeeCost          uint    `json:"beeCost"`
	HiveCost         uint    `json:"hiveCost"`
	WallCost         uint    `json:"wallCost"`
	WallAttackChance float64 `json:"wallAttackChance"`
	StunChance       float64 `json:"stunChance"`
	FieldOfView      int     `json:"fieldOfView"`
	MaxTurns         uint    `json:"maxTurns"`
}

// Hex represents a single visible map hex.
type Hex struct {
	Terrain   Terrain `json:"terrain"`
	Resources uint    `json:"resources,omitzero"`
	Entity    *Entity `json:"entity,omitempty"`
}

// Entity represents a bee, hive, or wall occupying a hex.
type Entity struct {
	Type      EntityType `json:"type"`
	Player    int        `json:"player"`
	HasFlower bool       `json:"hasFlower,omitzero"`
}

// Order matches the JSON element sent in POST /orders.
type Order struct {
	Type      OrderType   `json:"type"`
	Player    int         `json:"player"`
	Coords    Coords      `json:"coords"`
	Direction Direction   `json:"direction"`
	Status    OrderStatus `json:"status"`
}

// RequiresDirection reports whether this order type requires a valid Direction.
func (t OrderType) RequiresDirection() bool {
	switch t {
	case OrderMove, OrderAttack, OrderBuildWall, OrderSpawn:
		return true
	default:
		return false
	}
}

// IsValid performs basic structural validation of an order before submission.
func (o *Order) IsValid() bool {
	if o == nil {
		return false
	}
	switch o.Type {
	case OrderMove, OrderAttack, OrderBuildWall, OrderSpawn:
		return o.Direction.IsValid()
	case OrderForage, OrderBuildHive:
		return true
	default:
		return false
	}
}

// MaxOrders returns the server-enforced maximum number of orders a player may submit
// on this turn: 2*units + 16, where units is the count of player's BEE and HIVE entities.
func MaxOrders(state *GameState, playerID int) int {
	if state == nil {
		return 16
	}
	units := 0
	for _, h := range state.Hexes {
		if h != nil && h.Entity != nil && h.Entity.Player == playerID && h.Entity.Type != EntityWall {
			units++
		}
	}
	return 2*units + 16
}

// PlayerFlowers safely returns the flower count for playerID (0 if out of range).
func (gs *GameState) PlayerFlowers(playerID int) uint {
	if gs == nil || playerID < 0 || playerID >= len(gs.PlayerResources) {
		return 0
	}
	return gs.PlayerResources[playerID]
}
