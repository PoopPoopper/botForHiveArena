package arena

import (
	"encoding/json"
	"testing"
)

func TestGameStateAndOrderJSONRoundTrip(t *testing.T) {
	raw := `{
		"numPlayers": 2,
		"turn": 7,
		"rules": {
			"fieldFlowers": 8,
			"regrowInterval": 40,
			"beeCost": 6,
			"hiveCost": 16,
			"wallCost": 1,
			"wallAttackChance": 0.16666666666666666,
			"stunChance": 0.5,
			"fieldOfView": 4,
			"maxTurns": 1000
		},
		"hexes": {
			"4,10": {"terrain": "FIELD", "resources": 5, "entity": {"type": "BEE", "player": 1, "hasFlower": true}},
			"4,12": {"terrain": "EMPTY", "entity": {"type": "HIVE", "player": 1}},
			"3,11": {"terrain": "ROCK"},
			"5,11": {"terrain": "EMPTY", "entity": {"type": "WALL", "player": 1}}
		},
		"playerResources": [0, 12],
		"gameOver": false
	}`

	var gs GameState
	if err := json.Unmarshal([]byte(raw), &gs); err != nil {
		t.Fatalf("unmarshal GameState: %v", err)
	}

	if gs.NumPlayers != 2 || gs.Turn != 7 || gs.GameOver {
		t.Fatalf("unexpected header fields: %+v", gs)
	}
	if gs.Rules.BeeCost != 6 || gs.Rules.MaxTurns != 1000 || gs.Rules.FieldOfView != 4 {
		t.Fatalf("unexpected rules: %+v", gs.Rules)
	}
	if got := gs.PlayerFlowers(1); got != 12 {
		t.Fatalf("PlayerFlowers(1) = %d, want 12", got)
	}
	if got := gs.PlayerFlowers(99); got != 0 {
		t.Fatalf("PlayerFlowers(99) = %d, want 0", got)
	}

	beeHex := gs.Hexes[Coords{Row: 4, Col: 10}]
	if beeHex == nil || beeHex.Terrain != TerrainField || beeHex.Resources != 5 || beeHex.Entity == nil {
		t.Fatalf("unexpected hex at 4,10: %+v", beeHex)
	}
	if beeHex.Entity.Type != EntityBee || beeHex.Entity.Player != 1 || !beeHex.Entity.HasFlower {
		t.Fatalf("unexpected entity at 4,10: %+v", beeHex.Entity)
	}

	// Player 1 has 1 BEE + 1 HIVE + 1 WALL => units = 2 => MaxOrders = 2*2 + 16 = 20.
	if got := MaxOrders(&gs, 1); got != 20 {
		t.Fatalf("MaxOrders = %d, want 20", got)
	}

	order := Order{
		Type:      OrderMove,
		Player:    1,
		Coords:    Coords{Row: 4, Col: 10},
		Direction: DirE,
	}
	data, err := json.Marshal(order)
	if err != nil {
		t.Fatalf("marshal Order: %v", err)
	}
	var decoded Order
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("unmarshal Order: %v", err)
	}
	if decoded.Coords != (Coords{Row: 4, Col: 10}) || decoded.Direction != DirE || decoded.Type != OrderMove {
		t.Fatalf("order round-trip mismatch: got %+v", decoded)
	}
}

func TestCoordsNeighboursAndDistance(t *testing.T) {
	origin := Coords{Row: 4, Col: 10}
	want := map[Direction]Coords{
		DirE:  {Row: 4, Col: 12},
		DirNE: {Row: 3, Col: 11},
		DirNW: {Row: 3, Col: 9},
		DirW:  {Row: 4, Col: 8},
		DirSW: {Row: 5, Col: 9},
		DirSE: {Row: 5, Col: 11},
	}

	for dir, expected := range want {
		got := origin.Neighbour(dir)
		if got != expected {
			t.Errorf("origin.Neighbour(%s) = %v, want %v", dir, got, expected)
		}
		if d := origin.Distance(got); d != 1 {
			t.Errorf("Distance(%v, %v) = %d, want 1", origin, got, d)
		}
	}

	// Two steps East = (4, 14), distance 2.
	if d := origin.Distance(Coords{Row: 4, Col: 14}); d != 2 {
		t.Errorf("two steps E distance = %d, want 2", d)
	}
	// SE then E = (5, 13), distance 2.
	if d := origin.Distance(Coords{Row: 5, Col: 13}); d != 2 {
		t.Errorf("SE+E distance = %d, want 2", d)
	}
	// Self distance = 0.
	if d := origin.Distance(origin); d != 0 {
		t.Errorf("self distance = %d, want 0", d)
	}
}
