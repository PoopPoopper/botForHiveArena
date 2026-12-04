package client

import (
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"NPC/internal/arena"
	"NPC/internal/bot"
	"NPC/internal/budget"
)

func TestClientRunFullMatchLifecycle(t *testing.T) {
	var (
		mu             sync.Mutex
		receivedTurns  []uint
		receivedOrders [][]*arena.Order
		turnAdvanced   = make(chan uint, 4)
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/join":
			if r.URL.Query().Get("id") != "game-1" || r.URL.Query().Get("name") != "tester" {
				http.Error(w, "bad join params", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":0,"token":"secret-tok"}`)

		case "/game":
			if r.URL.Query().Get("token") != "secret-tok" {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			mu.Lock()
			turn := uint(len(receivedTurns))
			mu.Unlock()

			state := arena.GameState{
				NumPlayers:      1,
				Turn:            turn,
				Rules:           arena.Rules{BeeCost: 6, FieldOfView: 4, MaxTurns: 1000},
				PlayerResources: []uint{0},
				Hexes: map[arena.Coords]*arena.Hex{
					{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
					{Row: 4, Col: 12}: {Terrain: arena.TerrainField, Resources: 8, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
					{Row: 4, Col: 14}: {Terrain: arena.TerrainEmpty},
				},
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(state)

		case "/orders":
			if r.URL.Query().Get("token") != "secret-tok" {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			turnVal, err := strconv.ParseUint(r.URL.Query().Get("turn"), 10, 64)
			if err != nil {
				http.Error(w, "bad turn", http.StatusBadRequest)
				return
			}
			body, _ := io.ReadAll(r.Body)
			if string(body) == "null" {
				http.Error(w, "null body forbidden", http.StatusBadRequest)
				return
			}
			var orders []*arena.Order
			if err := json.Unmarshal(body, &orders); err != nil {
				http.Error(w, "bad json", http.StatusBadRequest)
				return
			}
			for _, o := range orders {
				if o == nil {
					http.Error(w, "Invalid order: null", http.StatusBadRequest)
					return
				}
			}

			mu.Lock()
			receivedTurns = append(receivedTurns, uint(turnVal))
			receivedOrders = append(receivedOrders, orders)
			mu.Unlock()

			turnAdvanced <- uint(turnVal)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `"OK"`)

		case "/ws":
			hijacker, ok := w.(http.Hijacker)
			if !ok {
				http.Error(w, "hijack unsupported", http.StatusInternalServerError)
				return
			}
			key := r.Header.Get("Sec-WebSocket-Key")
			conn, rw, err := hijacker.Hijack()
			if err != nil {
				return
			}
			defer conn.Close()

			accept := mockAccept(key)
			_, _ = fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", accept)
			_ = rw.Flush()

			// Send a Ping frame first and verify client replies with a masked Pong echoing "hi".
			writeServerWSFrame(conn, true, opPing, []byte("hi"))
			gotOp, gotPayload, err := readMaskedClientFrame(rw.Reader)
			if err != nil || gotOp != opPong || string(gotPayload) != "hi" {
				t.Errorf("expected masked Pong 'hi', got op=0x%x payload=%q err=%v", gotOp, string(gotPayload), err)
				return
			}

			// Turn 0 sent as two fragmented frames.
			writeServerWSFrame(conn, false, opText, []byte(`{"turn":0,`))
			writeServerWSFrame(conn, true, opContinuation, []byte(`"gameOver":false}`))

			// Duplicate turn 0 should be ignored by client.
			writeServerWSFrame(conn, true, opText, []byte(`{"turn":0,"gameOver":false}`))

			<-turnAdvanced

			// Turn 1 normal frame.
			writeServerWSFrame(conn, true, opText, []byte(`{"turn":1,"gameOver":false}`))
			<-turnAdvanced

			// Game over frame + clean close; wait for client close frame before closing socket.
			writeServerWSFrame(conn, true, opText, []byte(`{"turn":2,"gameOver":true}`))
			writeServerWSFrame(conn, true, opClose, nil)
			_ = conn.SetReadDeadline(time.Now().Add(time.Second))
			_, _, _ = readMaskedClientFrame(rw.Reader)
		}
	}))
	defer srv.Close()

	c := New(srv.URL, "game-1", "tester", srv.Client())
	tr := budget.NewTracker(budget.DefaultConfig())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := c.Run(ctx, bot.New(), tr, log.New(io.Discard, "", 0)); err != nil {
		t.Fatalf("Client.Run returned error: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(receivedTurns) != 2 || receivedTurns[0] != 0 || receivedTurns[1] != 1 {
		t.Fatalf("receivedTurns = %v, want [0 1]", receivedTurns)
	}
	if len(receivedOrders[0]) != 1 || receivedOrders[0][0].Type != arena.OrderForage {
		t.Fatalf("turn 0 orders = %+v, want 1 FORAGE order", receivedOrders[0])
	}
	if snap := tr.Snapshot(); snap.TurnsRecorded != 2 {
		t.Fatalf("TurnsRecorded = %d, want 2", snap.TurnsRecorded)
	}
}

func TestClientRunHandlesServerTimeBudgetExhausted(t *testing.T) {
	var (
		mu        sync.Mutex
		postCalls int
		posted    = make(chan struct{}, 2)
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/join":
			_, _ = io.WriteString(w, `{"id":0,"token":"tok"}`)
		case "/game":
			state := arena.GameState{
				NumPlayers:      1,
				Turn:            0,
				Rules:           arena.Rules{MaxTurns: 1000},
				PlayerResources: []uint{0},
				Hexes:           map[arena.Coords]*arena.Hex{},
			}
			_ = json.NewEncoder(w).Encode(state)
		case "/orders":
			mu.Lock()
			postCalls++
			mu.Unlock()
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `"You have used up your time budget (5m0s) and no longer play"`)
			posted <- struct{}{}
		case "/ws":
			conn, rw, err := w.(http.Hijacker).Hijack()
			if err != nil {
				return
			}
			defer conn.Close()
			_, _ = fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", mockAccept(r.Header.Get("Sec-WebSocket-Key")))
			_ = rw.Flush()

			writeServerWSFrame(conn, true, opText, []byte(`{"turn":0,"gameOver":false}`))
			<-posted
			// Subsequent turns should not trigger more POST /orders; client waits cleanly for gameOver.
			writeServerWSFrame(conn, true, opText, []byte(`{"turn":1,"gameOver":false}`))
			writeServerWSFrame(conn, true, opText, []byte(`{"turn":2,"gameOver":true}`))
			_ = conn.SetReadDeadline(time.Now().Add(time.Second))
			_, _, _ = readMaskedClientFrame(rw.Reader)
		}
	}))
	defer srv.Close()

	c := New(srv.URL, "game-2", "tester", srv.Client())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := c.Run(ctx, bot.New(), budget.NewTracker(budget.DefaultConfig()), log.New(io.Discard, "", 0)); err != nil {
		t.Fatalf("expected clean exit on gameOver after budget exhaustion, got: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if postCalls != 1 {
		t.Fatalf("postCalls = %d, want 1 (should stop posting after budget exhausted)", postCalls)
	}
}

type spyFastStrategy struct {
	mu           sync.Mutex
	decideTurns  []uint
	fastTurns    []uint
	onDecide     func(turn uint)
	decideOrders []*arena.Order
	fastOrders   []*arena.Order
}

func (s *spyFastStrategy) Decide(_ context.Context, state *arena.GameState, _ int) []*arena.Order {
	s.mu.Lock()
	s.decideTurns = append(s.decideTurns, state.Turn)
	cb := s.onDecide
	orders := s.decideOrders
	s.mu.Unlock()
	if cb != nil {
		cb(state.Turn)
	}
	return orders
}

func (s *spyFastStrategy) DecideFast(state *arena.GameState, _ int) []*arena.Order {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fastTurns = append(s.fastTurns, state.Turn)
	return s.fastOrders
}

type slowOnlyStrategy struct {
	decideCalls int
}

func (s *slowOnlyStrategy) Decide(_ context.Context, _ *arena.GameState, _ int) []*arena.Order {
	s.decideCalls++
	return []*arena.Order{{Type: arena.OrderForage, Coords: arena.Coords{Row: 4, Col: 12}}}
}

func TestClientRunFastPathFallbackWhenBudgetLow(t *testing.T) {
	t.Run("SwitchesToDecideFastWhen5mBudgetDropsLow", func(t *testing.T) {
		var (
			mu             sync.Mutex
			receivedOrders = make(map[uint][]*arena.Order)
			turnPosted     = make(chan uint, 4)
			currentTurn    uint
		)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/join":
				_, _ = io.WriteString(w, `{"id":0,"token":"tok"}`)
			case "/game":
				mu.Lock()
				turn := currentTurn
				mu.Unlock()
				state := arena.GameState{
					NumPlayers:      1,
					Turn:            turn,
					Rules:           arena.Rules{BeeCost: 6, FieldOfView: 4, MaxTurns: 1000},
					PlayerResources: []uint{0},
					Hexes: map[arena.Coords]*arena.Hex{
						{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
						{Row: 4, Col: 12}: {Terrain: arena.TerrainField, Resources: 8, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
					},
				}
				_ = json.NewEncoder(w).Encode(state)
			case "/orders":
				turnVal, _ := strconv.ParseUint(r.URL.Query().Get("turn"), 10, 64)
				var orders []*arena.Order
				if err := json.NewDecoder(r.Body).Decode(&orders); err != nil {
					http.Error(w, "bad json", http.StatusBadRequest)
					return
				}
				mu.Lock()
				receivedOrders[uint(turnVal)] = orders
				mu.Unlock()
				turnPosted <- uint(turnVal)
				_, _ = io.WriteString(w, `"OK"`)
			case "/ws":
				conn, rw, err := w.(http.Hijacker).Hijack()
				if err != nil {
					return
				}
				defer conn.Close()
				_, _ = fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", mockAccept(r.Header.Get("Sec-WebSocket-Key")))
				_ = rw.Flush()

				for turn := uint(0); turn < 3; turn++ {
					mu.Lock()
					currentTurn = turn
					mu.Unlock()
					writeServerWSFrame(conn, true, opText, []byte(fmt.Sprintf(`{"turn":%d,"gameOver":false}`, turn)))
					<-turnPosted
				}
				writeServerWSFrame(conn, true, opText, []byte(`{"turn":3,"gameOver":true}`))
				writeServerWSFrame(conn, true, opClose, nil)
				_ = conn.SetReadDeadline(time.Now().Add(time.Second))
				_, _, _ = readMaskedClientFrame(rw.Reader)
			}
		}))
		defer srv.Close()

		// Start with standard 5m budget; after turn 0, simulate heavy cumulative consumption
		// pushing estimatedUsed past 4m45s (TotalBudget - SafetyReserve).
		tr := budget.NewTracker(budget.DefaultConfig())
		strat := &spyFastStrategy{
			decideOrders: []*arena.Order{{Type: arena.OrderMove, Coords: arena.Coords{Row: 4, Col: 12}, Direction: arena.DirE}},
			fastOrders:   []*arena.Order{{Type: arena.OrderForage, Coords: arena.Coords{Row: 4, Col: 12}}},
			onDecide: func(turn uint) {
				if turn == 0 {
					// 143 missed-turn penalties = 286s > 285s (5m - 15s safety reserve).
					for range 143 {
						tr.RecordMissedTurn()
					}
				}
			},
		}

		c := New(srv.URL, "budget-game", "tester", srv.Client())
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		if err := c.Run(ctx, strat, tr, log.New(io.Discard, "", 0)); err != nil {
			t.Fatalf("Client.Run returned error: %v", err)
		}

		if len(strat.decideTurns) != 1 || strat.decideTurns[0] != 0 {
			t.Fatalf("decideTurns = %v, want [0]", strat.decideTurns)
		}
		if len(strat.fastTurns) != 2 || strat.fastTurns[0] != 1 || strat.fastTurns[1] != 2 {
			t.Fatalf("fastTurns = %v, want [1 2]", strat.fastTurns)
		}
		if len(receivedOrders[0]) != 1 || receivedOrders[0][0].Type != arena.OrderMove {
			t.Fatalf("turn 0 orders = %+v, want normal MOVE", receivedOrders[0])
		}
		if len(receivedOrders[1]) != 1 || receivedOrders[1][0].Type != arena.OrderForage {
			t.Fatalf("turn 1 orders = %+v, want fast-path FORAGE", receivedOrders[1])
		}
	})

	t.Run("StrategyWithoutFastStrategySendsEmptyJSONArray", func(t *testing.T) {
		var (
			mu       sync.Mutex
			rawBody  string
			postedCh = make(chan struct{}, 1)
		)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/join":
				_, _ = io.WriteString(w, `{"id":0,"token":"tok"}`)
			case "/game":
				_ = json.NewEncoder(w).Encode(arena.GameState{
					NumPlayers:      1,
					Turn:            0,
					Rules:           arena.Rules{MaxTurns: 1000},
					PlayerResources: []uint{0},
					Hexes:           map[arena.Coords]*arena.Hex{},
				})
			case "/orders":
				b, _ := io.ReadAll(r.Body)
				mu.Lock()
				rawBody = strings.TrimSpace(string(b))
				mu.Unlock()
				postedCh <- struct{}{}
				_, _ = io.WriteString(w, `"OK"`)
			case "/ws":
				conn, rw, err := w.(http.Hijacker).Hijack()
				if err != nil {
					return
				}
				defer conn.Close()
				_, _ = fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", mockAccept(r.Header.Get("Sec-WebSocket-Key")))
				_ = rw.Flush()
				writeServerWSFrame(conn, true, opText, []byte(`{"turn":0,"gameOver":false}`))
				<-postedCh
				writeServerWSFrame(conn, true, opText, []byte(`{"turn":1,"gameOver":true}`))
				_ = conn.SetReadDeadline(time.Now().Add(time.Second))
				_, _, _ = readMaskedClientFrame(rw.Reader)
			}
		}))
		defer srv.Close()

		tr := budget.NewTracker(budget.DefaultConfig())
		for range 145 {
			tr.RecordMissedTurn()
		}
		strat := &slowOnlyStrategy{}

		c := New(srv.URL, "budget-fallback", "tester", srv.Client())
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		if err := c.Run(ctx, strat, tr, log.New(io.Discard, "", 0)); err != nil {
			t.Fatalf("Client.Run returned error: %v", err)
		}
		if strat.decideCalls != 0 {
			t.Fatalf("expected Decide to be skipped in FastPath, got %d calls", strat.decideCalls)
		}
		mu.Lock()
		got := rawBody
		mu.Unlock()
		if got != "[]" {
			t.Fatalf("POST /orders payload = %q, want %q", got, "[]")
		}
	})

	t.Run("CriticalBudgetGuardSkipsGetStateEvenWithFastStrategy", func(t *testing.T) {
		var (
			mu          sync.Mutex
			gameCalls   int
			postBodies  = make(map[uint]string)
			turnPosted  = make(chan uint, 4)
			currentTurn uint
		)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/join":
				_, _ = io.WriteString(w, `{"id":0,"token":"tok"}`)
			case "/game":
				mu.Lock()
				gameCalls++
				turn := currentTurn
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(arena.GameState{
					NumPlayers:      1,
					Turn:            turn,
					Rules:           arena.Rules{BeeCost: 6, FieldOfView: 4, MaxTurns: 1000},
					PlayerResources: []uint{0},
					Hexes: map[arena.Coords]*arena.Hex{
						{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
						{Row: 4, Col: 12}: {Terrain: arena.TerrainField, Resources: 8, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
					},
				})
			case "/orders":
				turnVal, _ := strconv.ParseUint(r.URL.Query().Get("turn"), 10, 64)
				b, _ := io.ReadAll(r.Body)
				mu.Lock()
				postBodies[uint(turnVal)] = strings.TrimSpace(string(b))
				mu.Unlock()
				turnPosted <- uint(turnVal)
				_, _ = io.WriteString(w, `"OK"`)
			case "/ws":
				conn, rw, err := w.(http.Hijacker).Hijack()
				if err != nil {
					return
				}
				defer conn.Close()
				_, _ = fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", mockAccept(r.Header.Get("Sec-WebSocket-Key")))
				_ = rw.Flush()

				for turn := uint(0); turn < 3; turn++ {
					mu.Lock()
					currentTurn = turn
					mu.Unlock()
					writeServerWSFrame(conn, true, opText, []byte(fmt.Sprintf(`{"turn":%d,"gameOver":false}`, turn)))
					<-turnPosted
				}
				writeServerWSFrame(conn, true, opText, []byte(`{"turn":3,"gameOver":true}`))
				writeServerWSFrame(conn, true, opClose, nil)
				_ = conn.SetReadDeadline(time.Now().Add(time.Second))
				_, _, _ = readMaskedClientFrame(rw.Reader)
			}
		}))
		defer srv.Close()

		// 5m budget; after turn 0, simulate ultra-low remaining budget (4s <= DefaultCriticalReserve=5s).
		tr := budget.NewTracker(budget.DefaultConfig())
		strat := &spyFastStrategy{
			decideOrders: []*arena.Order{{Type: arena.OrderMove, Coords: arena.Coords{Row: 4, Col: 12}, Direction: arena.DirE}},
			fastOrders:   []*arena.Order{{Type: arena.OrderForage, Coords: arena.Coords{Row: 4, Col: 12}}},
			onDecide: func(turn uint) {
				if turn == 0 {
					// 148 missed turns = 296s used => 4s remaining (<= 5s CriticalReserve).
					for range 148 {
						tr.RecordMissedTurn()
					}
				}
			},
		}

		c := New(srv.URL, "critical-guard-game", "tester", srv.Client())
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		if err := c.Run(ctx, strat, tr, log.New(io.Discard, "", 0)); err != nil {
			t.Fatalf("Client.Run returned error: %v", err)
		}

		mu.Lock()
		gotGameCalls := gameCalls
		b1 := postBodies[1]
		b2 := postBodies[2]
		mu.Unlock()

		// Turn 0 fetches /game once; turns 1 and 2 must skip GET /game completely.
		if gotGameCalls != 1 {
			t.Fatalf("gameCalls = %d, want 1 (critical budget guard must skip GET /game on turns 1..2)", gotGameCalls)
		}
		if len(strat.decideTurns) != 1 || strat.decideTurns[0] != 0 {
			t.Fatalf("decideTurns = %v, want [0]", strat.decideTurns)
		}
		if len(strat.fastTurns) != 0 {
			t.Fatalf("expected DecideFast to be skipped in critical guard mode, got fastTurns=%v", strat.fastTurns)
		}
		if b1 != "[]" || b2 != "[]" {
			t.Fatalf("expected empty JSON array [] on critical turns 1 & 2, got turn1=%q turn2=%q", b1, b2)
		}
	})

	t.Run("FastPathWithoutFastStrategySkipsGetState", func(t *testing.T) {
		var (
			mu        sync.Mutex
			gameCalls int
			rawBody   string
			postedCh  = make(chan struct{}, 1)
		)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/join":
				_, _ = io.WriteString(w, `{"id":0,"token":"tok"}`)
			case "/game":
				mu.Lock()
				gameCalls++
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(arena.GameState{
					NumPlayers:      1,
					Turn:            0,
					Rules:           arena.Rules{MaxTurns: 1000},
					PlayerResources: []uint{0},
					Hexes:           map[arena.Coords]*arena.Hex{},
				})
			case "/orders":
				b, _ := io.ReadAll(r.Body)
				mu.Lock()
				rawBody = strings.TrimSpace(string(b))
				mu.Unlock()
				postedCh <- struct{}{}
				_, _ = io.WriteString(w, `"OK"`)
			case "/ws":
				conn, rw, err := w.(http.Hijacker).Hijack()
				if err != nil {
					return
				}
				defer conn.Close()
				_, _ = fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", mockAccept(r.Header.Get("Sec-WebSocket-Key")))
				_ = rw.Flush()
				writeServerWSFrame(conn, true, opText, []byte(`{"turn":0,"gameOver":false}`))
				<-postedCh
				writeServerWSFrame(conn, true, opText, []byte(`{"turn":1,"gameOver":true}`))
				_ = conn.SetReadDeadline(time.Now().Add(time.Second))
				_, _, _ = readMaskedClientFrame(rw.Reader)
			}
		}))
		defer srv.Close()

		// 145 missed turns = 290s used => 10s remaining (FastPath=true, Critical=false).
		tr := budget.NewTracker(budget.DefaultConfig())
		for range 145 {
			tr.RecordMissedTurn()
		}
		strat := &slowOnlyStrategy{}

		c := New(srv.URL, "fast-no-get", "tester", srv.Client())
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		if err := c.Run(ctx, strat, tr, log.New(io.Discard, "", 0)); err != nil {
			t.Fatalf("Client.Run returned error: %v", err)
		}
		mu.Lock()
		gotGameCalls := gameCalls
		gotBody := rawBody
		mu.Unlock()
		if gotGameCalls != 0 {
			t.Fatalf("gameCalls = %d, want 0 (FastPath fallback without FastStrategy must skip GET /game)", gotGameCalls)
		}
		if strat.decideCalls != 0 {
			t.Fatalf("decideCalls = %d, want 0", strat.decideCalls)
		}
		if gotBody != "[]" {
			t.Fatalf("POST /orders payload = %q, want %q", gotBody, "[]")
		}
	})
}

type noisyStrategy struct{}

func (noisyStrategy) Decide(_ context.Context, _ *arena.GameState, playerID int) []*arena.Order {
	// Intentionally emit nil pointers, invalid orders, and > MaxOrders entries to verify sanitization.
	out := []*arena.Order{
		nil,
		{Type: arena.OrderMove, Player: playerID, Coords: arena.Coords{Row: 4, Col: 10}, Direction: ""},       // missing direction
		{Type: arena.OrderType("TELEPORT"), Player: playerID, Coords: arena.Coords{Row: 4, Col: 10}},         // unknown type
		{Type: arena.OrderForage, Player: playerID, Coords: arena.Coords{Row: 4, Col: 10}},                   // valid
	}
	for range 40 {
		out = append(out, &arena.Order{Type: arena.OrderForage, Player: playerID, Coords: arena.Coords{Row: 4, Col: 10}})
	}
	return out
}

func TestClientRunMalformedAndUnexpectedServerMessages(t *testing.T) {
	var (
		mu             sync.Mutex
		gameCalls      int
		postCalls      int
		acceptedOrders [][]*arena.Order
		stepCh         = make(chan struct{}, 8)
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/join":
			_, _ = io.WriteString(w, `{"id":2,"token":"tok"}`)
		case "/game":
			mu.Lock()
			gameCalls++
			call := gameCalls
			mu.Unlock()

			switch call {
			case 1:
				// Turn 0: malformed JSON body -> client must log, charge missed turn, and continue without panicking.
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"numPlayers":3,"hexes":{corrupt`)
				stepCh <- struct{}{}
			case 2:
				// Turn 1: sparse/unexpected payload (null hex entry, unknown terrain/entity, empty playerResources, zero rules).
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{
					"numPlayers": 3,
					"turn": 1,
					"rules": {},
					"hexes": {
						"4,10": null,
						"4,12": {"terrain": "LAVA", "entity": {"type": "QUEEN", "player": 2}}
					},
					"playerResources": [],
					"gameOver": false
				}`)
			case 3:
				// Turn 2: valid state, but POST /orders will reply HTTP 400 wrong turn.
				_ = json.NewEncoder(w).Encode(arena.GameState{
					NumPlayers:      3,
					Turn:            2,
					Rules:           arena.Rules{MaxTurns: 1000},
					PlayerResources: []uint{0, 0, 5},
					Hexes: map[arena.Coords]*arena.Hex{
						{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 2}},
					},
				})
			default:
				// Turn 3: server reports gameOver=true inside GET /game before WS gameOver arrives.
				_ = json.NewEncoder(w).Encode(arena.GameState{
					NumPlayers:      3,
					Turn:            3,
					Rules:           arena.Rules{MaxTurns: 1000},
					PlayerResources: []uint{0, 0, 5},
					Hexes:           map[arena.Coords]*arena.Hex{},
					GameOver:        true,
				})
			}

		case "/orders":
			mu.Lock()
			postCalls++
			call := postCalls
			mu.Unlock()

			var orders []*arena.Order
			if err := json.NewDecoder(r.Body).Decode(&orders); err != nil {
				http.Error(w, "bad json", http.StatusBadRequest)
				return
			}
			for _, o := range orders {
				if o == nil || !o.IsValid() {
					http.Error(w, "unsanitized order received", http.StatusBadRequest)
					return
				}
			}

			if call == 1 {
				// Turn 1 accepted; verify sanitization capped orders at MaxOrders (2*1 + 16 = 18).
				if len(orders) > 18 {
					http.Error(w, "too many orders", http.StatusBadRequest)
					return
				}
				mu.Lock()
				acceptedOrders = append(acceptedOrders, orders)
				mu.Unlock()
				stepCh <- struct{}{}
				_, _ = io.WriteString(w, `"OK"`)
				return
			}

			// Turn 2: simulate late submission -> HTTP 400 wrong turn.
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `"Orders are for turn 2, but the current turn is 3"`)
			stepCh <- struct{}{}

		case "/ws":
			conn, rw, err := w.(http.Hijacker).Hijack()
			if err != nil {
				return
			}
			defer conn.Close()
			_, _ = fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", mockAccept(r.Header.Get("Sec-WebSocket-Key")))
			_ = rw.Flush()

			// Unsolicited Pong + malformed WS text frames must be safely ignored.
			writeServerWSFrame(conn, true, opPong, []byte("unsolicited"))
			writeServerWSFrame(conn, true, opText, []byte(`not valid json at all`))
			writeServerWSFrame(conn, true, opText, []byte(``))
			writeServerWSFrame(conn, true, opText, []byte(`{"turn":"wrong-type","gameOver":false}`))

			// Turn 0 triggers corrupt /game response.
			writeServerWSFrame(conn, true, opText, []byte(`{"turn":0,"gameOver":false}`))
			<-stepCh

			// Turn 1 triggers sparse state + sanitized POST /orders.
			writeServerWSFrame(conn, true, opText, []byte(`{"turn":1,"gameOver":false}`))
			<-stepCh

			// Stale/duplicate turn 0 and turn 1 must be ignored.
			writeServerWSFrame(conn, true, opText, []byte(`{"turn":0,"gameOver":false}`))
			writeServerWSFrame(conn, true, opText, []byte(`{"turn":1,"gameOver":false}`))

			// Turn 2 triggers HTTP 400 wrong-turn response on POST /orders.
			writeServerWSFrame(conn, true, opText, []byte(`{"turn":2,"gameOver":false}`))
			<-stepCh

			// Turn 3 returns gameOver=true inside GET /game.
			writeServerWSFrame(conn, true, opText, []byte(`{"turn":3,"gameOver":false}`))
			_ = conn.SetReadDeadline(time.Now().Add(time.Second))
			_, _, _ = readMaskedClientFrame(rw.Reader)
		}
	}))
	defer srv.Close()

	tr := budget.NewTracker(budget.DefaultConfig())
	c := New(srv.URL, "malformed-game", "tester", srv.Client())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := c.Run(ctx, noisyStrategy{}, tr, log.New(io.Discard, "", 0)); err != nil {
		t.Fatalf("Client.Run should handle malformed/unexpected messages cleanly, got error: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if gameCalls != 4 {
		t.Fatalf("gameCalls = %d, want 4", gameCalls)
	}
	if postCalls != 2 {
		t.Fatalf("postCalls = %d, want 2", postCalls)
	}
	if len(acceptedOrders) != 1 || len(acceptedOrders[0]) != 18 {
		t.Fatalf("expected 1 sanitized batch of 18 orders, got %d batches (len0=%d)", len(acceptedOrders), len(acceptedOrders[0]))
	}
	// Turn 0 (corrupt /game) + Turn 2 (wrong-turn 400) both record 2s missed-turn penalties.
	if snap := tr.Snapshot(); snap.EstimatedUsed < 4*time.Second {
		t.Fatalf("expected >= 4s estimatedUsed from two missed turns, got %s", snap.EstimatedUsed)
	}
}

func TestWSMalformedHandshakeAndProtocolErrors(t *testing.T) {
	t.Run("RejectsNon101Upgrade", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, `"invalid game id"`, http.StatusBadRequest)
		}))
		defer srv.Close()

		c := New(srv.URL, "bad-id", "tester", srv.Client())
		_, err := c.ConnectWS(context.Background())
		if err == nil || !strings.Contains(err.Error(), "HTTP 400") {
			t.Fatalf("expected HTTP 400 upgrade error, got: %v", err)
		}
	})

	t.Run("RejectsInvalidAcceptKey", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			conn, rw, err := w.(http.Hijacker).Hijack()
			if err != nil {
				return
			}
			defer conn.Close()
			_, _ = io.WriteString(rw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: wrong-key\r\n\r\n")
			_ = rw.Flush()
		}))
		defer srv.Close()

		c := New(srv.URL, "bad-key", "tester", srv.Client())
		_, err := c.ConnectWS(context.Background())
		if err == nil || !strings.Contains(err.Error(), "Sec-WebSocket-Accept") {
			t.Fatalf("expected Sec-WebSocket-Accept error, got: %v", err)
		}
	})

	cases := []struct {
		name      string
		sendFrame func(w io.Writer)
		wantErr   string
	}{
		{
			name: "UnexpectedContinuationFrame",
			sendFrame: func(w io.Writer) {
				writeServerWSFrame(w, true, opContinuation, []byte("orphan"))
			},
			wantErr: "unexpected continuation",
		},
		{
			name: "UnsupportedOpcode",
			sendFrame: func(w io.Writer) {
				writeServerWSFrame(w, true, 0x5, []byte("reserved"))
			},
			wantErr: "unsupported opcode",
		},
		{
			name: "OversizedFrameRejectedWithoutOOM",
			sendFrame: func(w io.Writer) {
				// 64-bit extended length claiming 100 MiB (well above maxWSMessageBytes = 1 MiB).
				hdr := []byte{0x81, 127, 0, 0, 0, 0, 0x06, 0x40, 0x00, 0x00}
				_, _ = w.Write(hdr)
			},
			wantErr: "too large",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, rw, err := w.(http.Hijacker).Hijack()
				if err != nil {
					return
				}
				defer conn.Close()
				_, _ = fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", mockAccept(r.Header.Get("Sec-WebSocket-Key")))
				_ = rw.Flush()
				tc.sendFrame(conn)
			}))
			defer srv.Close()

			c := New(srv.URL, "proto-err", "tester", srv.Client())
			ws, err := c.ConnectWS(context.Background())
			if err != nil {
				t.Fatalf("ConnectWS failed: %v", err)
			}
			defer ws.Close()

			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_, err = ws.ReadMessage(ctx)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("ReadMessage error = %v, want substring %q", err, tc.wantErr)
			}
		})
	}
}

func TestClientRunRecordsMissedTurnsWhenStateTurnSkips(t *testing.T) {
	var (
		mu          sync.Mutex
		currentTurn uint
		postedCh    = make(chan uint, 4)
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/join":
			_, _ = io.WriteString(w, `{"id":0,"token":"tok"}`)
		case "/game":
			mu.Lock()
			turn := currentTurn
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(arena.GameState{
				NumPlayers:      1,
				Turn:            turn,
				Rules:           arena.Rules{MaxTurns: 1000},
				PlayerResources: []uint{0},
				Hexes:           map[arena.Coords]*arena.Hex{},
			})
		case "/orders":
			turnVal, _ := strconv.ParseUint(r.URL.Query().Get("turn"), 10, 64)
			postedCh <- uint(turnVal)
			_, _ = io.WriteString(w, `"OK"`)
		case "/ws":
			conn, rw, err := w.(http.Hijacker).Hijack()
			if err != nil {
				return
			}
			defer conn.Close()
			_, _ = fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", mockAccept(r.Header.Get("Sec-WebSocket-Key")))
			_ = rw.Flush()

			// Turn 0 plays normally.
			mu.Lock()
			currentTurn = 0
			mu.Unlock()
			writeServerWSFrame(conn, true, opText, []byte(`{"turn":0,"gameOver":false}`))
			<-postedCh

			// Turns 1 and 2 are skipped; server jumps straight to turn 3.
			mu.Lock()
			currentTurn = 3
			mu.Unlock()
			writeServerWSFrame(conn, true, opText, []byte(`{"turn":3,"gameOver":false}`))
			<-postedCh

			writeServerWSFrame(conn, true, opText, []byte(`{"turn":4,"gameOver":true}`))
			writeServerWSFrame(conn, true, opClose, nil)
			_ = conn.SetReadDeadline(time.Now().Add(time.Second))
			_, _, _ = readMaskedClientFrame(rw.Reader)
		}
	}))
	defer srv.Close()

	tr := budget.NewTracker(budget.DefaultConfig())
	c := New(srv.URL, "skip-game", "tester", srv.Client())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := c.Run(ctx, bot.New(), tr, log.New(io.Discard, "", 0)); err != nil {
		t.Fatalf("Client.Run returned error: %v", err)
	}

	snap := tr.Snapshot()
	// 2 skipped turns (turns 1 & 2) must charge at least 2 * 2s = 4s.
	if snap.EstimatedUsed < 4*time.Second {
		t.Fatalf("EstimatedUsed = %s, want >= 4s for 2 skipped turns", snap.EstimatedUsed)
	}
	// Turn 0 + 2 skipped turns + Turn 3 = 4 turns recorded.
	if snap.TurnsRecorded != 4 {
		t.Fatalf("TurnsRecorded = %d, want 4", snap.TurnsRecorded)
	}
}

func TestClientRunReconnectsWebSocketOnMidGameEOF(t *testing.T) {
	t.Run("ReconnectsAndFinishesMatch", func(t *testing.T) {
		var (
			mu            sync.Mutex
			wsConnects    int
			currentTurn   uint
			receivedTurns []uint
			postedCh      = make(chan uint, 4)
		)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/join":
				_, _ = io.WriteString(w, `{"id":0,"token":"tok"}`)
			case "/game":
				mu.Lock()
				turn := currentTurn
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(arena.GameState{
					NumPlayers:      1,
					Turn:            turn,
					Rules:           arena.Rules{MaxTurns: 1000},
					PlayerResources: []uint{0},
					Hexes:           map[arena.Coords]*arena.Hex{},
					GameOver:        false,
				})
			case "/orders":
				turnVal, _ := strconv.ParseUint(r.URL.Query().Get("turn"), 10, 64)
				mu.Lock()
				receivedTurns = append(receivedTurns, uint(turnVal))
				mu.Unlock()
				postedCh <- uint(turnVal)
				_, _ = io.WriteString(w, `"OK"`)
			case "/ws":
				conn, rw, err := w.(http.Hijacker).Hijack()
				if err != nil {
					return
				}
				defer conn.Close()
				_, _ = fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", mockAccept(r.Header.Get("Sec-WebSocket-Key")))
				_ = rw.Flush()

				mu.Lock()
				wsConnects++
				connNum := wsConnects
				mu.Unlock()

				if connNum == 1 {
					// Turn 0 succeeds, then server abruptly drops WS mid-game (opClose -> io.EOF).
					mu.Lock()
					currentTurn = 0
					mu.Unlock()
					writeServerWSFrame(conn, true, opText, []byte(`{"turn":0,"gameOver":false}`))
					<-postedCh

					mu.Lock()
					currentTurn = 1
					mu.Unlock()
					writeServerWSFrame(conn, true, opClose, nil)
					_ = conn.SetReadDeadline(time.Now().Add(time.Second))
					_, _, _ = readMaskedClientFrame(rw.Reader)
					return
				}

				// Second WS connection resumes at turn 1 and finishes cleanly.
				writeServerWSFrame(conn, true, opText, []byte(`{"turn":1,"gameOver":false}`))
				<-postedCh
				writeServerWSFrame(conn, true, opText, []byte(`{"turn":2,"gameOver":true}`))
				writeServerWSFrame(conn, true, opClose, nil)
				_ = conn.SetReadDeadline(time.Now().Add(time.Second))
				_, _, _ = readMaskedClientFrame(rw.Reader)
			}
		}))
		defer srv.Close()

		c := New(srv.URL, "reconn-game", "tester", srv.Client())
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		if err := c.Run(ctx, bot.New(), budget.NewTracker(budget.DefaultConfig()), log.New(io.Discard, "", 0)); err != nil {
			t.Fatalf("Client.Run returned error after mid-game WS drop: %v", err)
		}

		mu.Lock()
		defer mu.Unlock()
		if wsConnects != 2 {
			t.Fatalf("wsConnects = %d, want 2", wsConnects)
		}
		if len(receivedTurns) != 2 || receivedTurns[0] != 0 || receivedTurns[1] != 1 {
			t.Fatalf("receivedTurns = %v, want [0 1]", receivedTurns)
		}
	})

	t.Run("StopsReconnectingOnContextCancel", func(t *testing.T) {
		var (
			mu         sync.Mutex
			wsAttempts int
		)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/join":
				_, _ = io.WriteString(w, `{"id":0,"token":"tok"}`)
			case "/game":
				_ = json.NewEncoder(w).Encode(arena.GameState{
					NumPlayers:      1,
					Turn:            0,
					Rules:           arena.Rules{MaxTurns: 1000},
					PlayerResources: []uint{0},
					Hexes:           map[arena.Coords]*arena.Hex{},
					GameOver:        false,
				})
			case "/ws":
				mu.Lock()
				wsAttempts++
				attempt := wsAttempts
				mu.Unlock()

				if attempt == 1 {
					conn, rw, err := w.(http.Hijacker).Hijack()
					if err != nil {
						return
					}
					defer conn.Close()
					_, _ = fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", mockAccept(r.Header.Get("Sec-WebSocket-Key")))
					_ = rw.Flush()
					// Drop immediately before gameOver.
					writeServerWSFrame(conn, true, opClose, nil)
					return
				}
				// Subsequent reconnect attempts fail while server is unavailable.
				http.Error(w, `"server temporarily unavailable"`, http.StatusServiceUnavailable)
			}
		}))
		defer srv.Close()

		c := New(srv.URL, "cancel-reconn", "tester", srv.Client())
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()

		err := c.Run(ctx, bot.New(), budget.NewTracker(budget.DefaultConfig()), log.New(io.Discard, "", 0))
		if err == nil {
			t.Fatalf("expected error on context deadline during reconnect, got nil")
		}
		mu.Lock()
		attempts := wsAttempts
		mu.Unlock()
		if attempts < 2 {
			t.Fatalf("expected at least 1 reconnect attempt after EOF, got wsAttempts=%d", attempts)
		}
	})
}

type mapNameRecorderStrategy struct {
	mu      sync.Mutex
	mapName string
}

func (s *mapNameRecorderStrategy) SetMapName(name string) {
	s.mu.Lock()
	s.mapName = name
	s.mu.Unlock()
}

func (s *mapNameRecorderStrategy) Decide(_ context.Context, _ *arena.GameState, _ int) []*arena.Order {
	return nil
}

func TestClientFetchesMapNameFromStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/join":
			_, _ = io.WriteString(w, `{"id":0,"token":"tok"}`)
		case "/status":
			_, _ = io.WriteString(w, `{"gitRevision":"abc","games":[{"id":"other","map":"random:111"},{"id":"g-map","map":"random:4826612787145169124"}]}`)
		case "/game":
			_ = json.NewEncoder(w).Encode(arena.GameState{
				NumPlayers:      2,
				Turn:            0,
				Rules:           arena.Rules{MaxTurns: 1000},
				PlayerResources: []uint{0, 0},
				Hexes:           map[arena.Coords]*arena.Hex{},
				GameOver:        true,
			})
		case "/ws":
			conn, rw, err := w.(http.Hijacker).Hijack()
			if err != nil {
				return
			}
			defer conn.Close()
			_, _ = fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", mockAccept(r.Header.Get("Sec-WebSocket-Key")))
			_ = rw.Flush()
			writeServerWSFrame(conn, true, opClose, nil)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	strat := &mapNameRecorderStrategy{}
	c := New(srv.URL, "g-map", "tester", srv.Client())
	if err := c.Run(context.Background(), strat, budget.NewTracker(budget.DefaultConfig()), log.New(io.Discard, "", 0)); err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	strat.mu.Lock()
	got := strat.mapName
	strat.mu.Unlock()
	if got != "random:4826612787145169124" {
		t.Fatalf("expected mapName random:4826612787145169124 from /status, got %q", got)
	}
}

type candidateMapNamesRecorder struct {
	mu         sync.Mutex
	candidates []string
}

func (r *candidateMapNamesRecorder) Decide(_ context.Context, _ *arena.GameState, _ int) []*arena.Order {
	return nil
}

func (r *candidateMapNamesRecorder) SetCandidateMapNames(names []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.candidates = append([]string(nil), names...)
}

func TestClientStatusDiscoveryMultiGameOpaqueJoinIDAndWSRetry(t *testing.T) {
	t.Run("MatchesNewestActiveSeatWhenJoinIDOpaque", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/join":
				_, _ = io.WriteString(w, `{"id":1,"token":"tok-multi"}`)
			case "/status":
				_, _ = io.WriteString(w, `{"games":[
					{"id":"pub-old-done","map":"random:111","createdDate":"2026-12-04T10:00:00Z","numPlayers":2,"players":["other","NPC"],"gameOver":true},
					{"id":"pub-unrelated","map":"random:222","createdDate":"2026-12-04T12:00:00Z","numPlayers":2,"players":["alice","bob"],"gameOver":false},
					{"id":"pub-older-active","map":"random:333","createdDate":"2026-12-04T11:00:00Z","numPlayers":2,"players":["alice","NPC"],"gameOver":false},
					{"id":"pub-newest-match","map":"random:444","createdDate":"2026-12-04T12:05:00Z","numPlayers":2,"players":["alice","NPC"],"gameOver":false}
				]}`)
			case "/game":
				_ = json.NewEncoder(w).Encode(arena.GameState{
					NumPlayers:      2,
					Turn:            0,
					Rules:           arena.Rules{MaxTurns: 1000},
					PlayerResources: []uint{0, 0},
					Hexes:           map[arena.Coords]*arena.Hex{},
					GameOver:        true,
				})
			case "/ws":
				conn, rw, err := w.(http.Hijacker).Hijack()
				if err != nil {
					return
				}
				defer conn.Close()
				_, _ = fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", mockAccept(r.Header.Get("Sec-WebSocket-Key")))
				_ = rw.Flush()
				writeServerWSFrame(conn, true, opClose, nil)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		strat := &candidateMapNamesRecorder{}
		c := New(srv.URL, "opaque-private-join-id", "NPC", srv.Client())
		if err := c.Run(context.Background(), strat, budget.NewTracker(budget.DefaultConfig()), log.New(io.Discard, "", 0)); err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		strat.mu.Lock()
		got := append([]string(nil), strat.candidates...)
		strat.mu.Unlock()
		if len(got) < 2 || got[0] != "random:444" || got[1] != "random:333" {
			t.Fatalf("expected candidates [random:444 random:333 ...], got %v", got)
		}
	})

	t.Run("RetriesStatusAfterWSConnectWhenInitialStatusFails", func(t *testing.T) {
		var (
			mu          sync.Mutex
			statusCalls int
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/join":
				_, _ = io.WriteString(w, `{"id":0,"token":"tok-retry"}`)
			case "/status":
				mu.Lock()
				statusCalls++
				call := statusCalls
				mu.Unlock()
				if call == 1 {
					http.Error(w, "busy", http.StatusServiceUnavailable)
					return
				}
				_, _ = io.WriteString(w, `{"games":[{"id":"pub-1","map":"random:999888","createdDate":"2026-12-04T12:10:00Z","numPlayers":3,"players":["NPC","opp1","opp2"],"gameOver":false}]}`)
			case "/game":
				_ = json.NewEncoder(w).Encode(arena.GameState{
					NumPlayers:      3,
					Turn:            0,
					Rules:           arena.Rules{MaxTurns: 1000},
					PlayerResources: []uint{0, 0, 0},
					Hexes:           map[arena.Coords]*arena.Hex{},
					GameOver:        true,
				})
			case "/ws":
				conn, rw, err := w.(http.Hijacker).Hijack()
				if err != nil {
					return
				}
				defer conn.Close()
				_, _ = fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", mockAccept(r.Header.Get("Sec-WebSocket-Key")))
				_ = rw.Flush()
				writeServerWSFrame(conn, true, opClose, nil)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		strat := &candidateMapNamesRecorder{}
		c := New(srv.URL, "opaque-join-2", "NPC", srv.Client())
		if err := c.Run(context.Background(), strat, budget.NewTracker(budget.DefaultConfig()), log.New(io.Discard, "", 0)); err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		strat.mu.Lock()
		got := append([]string(nil), strat.candidates...)
		strat.mu.Unlock()
		if len(got) == 0 || got[0] != "random:999888" {
			t.Fatalf("expected post-WS retry to discover random:999888, got %v", got)
		}
	})
}

func readMaskedClientFrame(r io.Reader) (byte, []byte, error) {
	var hdr [2]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, nil, err
	}
	opcode := hdr[0] & 0x0F
	masked := (hdr[1] & 0x80) != 0
	length := int(hdr[1] & 0x7F)
	var mask [4]byte
	if masked {
		if _, err := io.ReadFull(r, mask[:]); err != nil {
			return 0, nil, err
		}
	}
	payload := make([]byte, length)
	if length > 0 {
		if _, err := io.ReadFull(r, payload); err != nil {
			return 0, nil, err
		}
		if masked {
			for i := range payload {
				payload[i] ^= mask[i%4]
			}
		}
	}
	return opcode, payload, nil
}

func mockAccept(key string) string {
	h := sha1.New()
	_, _ = io.WriteString(h, key+wsGUID)
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}

func writeServerWSFrame(w io.Writer, fin bool, opcode byte, payload []byte) {
	b0 := opcode & 0x0F
	if fin {
		b0 |= 0x80
	}
	hdr := []byte{b0, byte(len(payload))}
	_, _ = w.Write(hdr)
	if len(payload) > 0 {
		_, _ = w.Write(payload)
	}
}
