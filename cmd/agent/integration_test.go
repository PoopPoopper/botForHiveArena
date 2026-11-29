package main

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"NPC/internal/arena"
)

const testWSGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

func TestLoadConfig(t *testing.T) {
	t.Run("CLIArgsOverrideEnv", func(t *testing.T) {
		t.Setenv("ARENA_HOST", "env-host:8080")
		t.Setenv("ARENA_GAME_ID", "env-game")
		t.Setenv("ARENA_NAME", "env-bot")
		t.Setenv("ARENA_TIME_BUDGET", "3m")

		cfg, err := loadConfig([]string{"agent", "localhost:8000", "cli-game", "cli-bot"})
		if err != nil {
			t.Fatalf("loadConfig returned error: %v", err)
		}
		if cfg.host != "localhost:8000" || cfg.gameID != "cli-game" || cfg.name != "cli-bot" {
			t.Fatalf("unexpected cfg: %+v", cfg)
		}
		if cfg.timeBudget != 3*time.Minute {
			t.Fatalf("timeBudget = %s, want 3m", cfg.timeBudget)
		}
	})

	t.Run("EnvVars", func(t *testing.T) {
		t.Setenv("ARENA_HOST", "server:8080")
		t.Setenv("ARENA_GAME_ID", "game-42")
		t.Setenv("ARENA_NAME", "npc-bot")
		t.Setenv("ARENA_TIME_BUDGET", "")

		cfg, err := loadConfig([]string{"agent"})
		if err != nil {
			t.Fatalf("loadConfig returned error: %v", err)
		}
		if cfg.host != "server:8080" || cfg.gameID != "game-42" || cfg.name != "npc-bot" {
			t.Fatalf("unexpected cfg: %+v", cfg)
		}
	})

	t.Run("DefaultsNameToNPC", func(t *testing.T) {
		t.Run("EnvUnset", func(t *testing.T) {
			t.Setenv("ARENA_HOST", "server:8080")
			t.Setenv("ARENA_GAME_ID", "game-42")
			t.Setenv("ARENA_NAME", "")

			cfg, err := loadConfig([]string{"agent"})
			if err != nil {
				t.Fatalf("loadConfig returned error: %v", err)
			}
			if cfg.host != "server:8080" || cfg.gameID != "game-42" || cfg.name != "NPC" {
				t.Fatalf("unexpected cfg: %+v", cfg)
			}
		})

		t.Run("CLIOmittedName", func(t *testing.T) {
			t.Setenv("ARENA_NAME", "")

			cfg, err := loadConfig([]string{"agent", "localhost:8000", "cli-game"})
			if err != nil {
				t.Fatalf("loadConfig returned error: %v", err)
			}
			if cfg.host != "localhost:8000" || cfg.gameID != "cli-game" || cfg.name != "NPC" {
				t.Fatalf("unexpected cfg: %+v", cfg)
			}
		})

		t.Run("CLIEmptyName", func(t *testing.T) {
			t.Setenv("ARENA_NAME", "")

			cfg, err := loadConfig([]string{"agent", "localhost:8000", "cli-game", ""})
			if err != nil {
				t.Fatalf("loadConfig returned error: %v", err)
			}
			if cfg.host != "localhost:8000" || cfg.gameID != "cli-game" || cfg.name != "NPC" {
				t.Fatalf("unexpected cfg: %+v", cfg)
			}
		})

		t.Run("CLIOmittedOrEmptyFallsBackToEnvName", func(t *testing.T) {
			t.Setenv("ARENA_NAME", "env-bot")

			for _, args := range [][]string{
				{"agent", "localhost:8000", "cli-game"},
				{"agent", "localhost:8000", "cli-game", ""},
			} {
				cfg, err := loadConfig(args)
				if err != nil {
					t.Fatalf("loadConfig(%v) returned error: %v", args, err)
				}
				if cfg.host != "localhost:8000" || cfg.gameID != "cli-game" || cfg.name != "env-bot" {
					t.Fatalf("loadConfig(%v) = %+v, want name env-bot", args, cfg)
				}
			}
		})
	})

	t.Run("MissingConfigErrors", func(t *testing.T) {
		t.Setenv("ARENA_HOST", "")
		t.Setenv("ARENA_GAME_ID", "")
		t.Setenv("ARENA_NAME", "")
		if _, err := loadConfig([]string{"agent"}); err == nil {
			t.Fatalf("expected error when configuration is missing")
		}
	})

	t.Run("WhitespaceOnlyConfigErrors", func(t *testing.T) {
		t.Setenv("ARENA_HOST", "   \t ")
		t.Setenv("ARENA_GAME_ID", "   ")
		t.Setenv("ARENA_NAME", "  bot-name  ")
		if _, err := loadConfig([]string{"agent"}); err == nil {
			t.Fatalf("expected error when ARENA_HOST and ARENA_GAME_ID are whitespace-only")
		}

		t.Setenv("ARENA_HOST", "  server:8080  ")
		t.Setenv("ARENA_GAME_ID", "  game-99  ")
		cfg, err := loadConfig([]string{"agent"})
		if err != nil {
			t.Fatalf("loadConfig returned error: %v", err)
		}
		if cfg.host != "server:8080" || cfg.gameID != "game-99" || cfg.name != "bot-name" {
			t.Fatalf("expected trimmed values, got %+v", cfg)
		}
	})
}

// TestAgentBinaryEndToEndMatch builds and runs the actual cmd/agent binary with
// ladder-style environment variables (ARENA_HOST, ARENA_GAME_ID, ARENA_NAME) against
// a stateful in-process Hive Arena server that enforces GAME_SPEC.md rules.
func TestAgentBinaryEndToEndMatch(t *testing.T) {
	sim := newStatefulArenaServer(t, "smoke-test-game")
	defer sim.Close()

	// Build the real agent binary into a temp directory.
	binName := "agent"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binPath := filepath.Join(t.TempDir(), binName)

	buildCmd := exec.Command("go", "build", "-o", binPath, ".")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("build agent binary failed: %v\n%s", err, string(out))
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// Strip scheme from httptest URL to match ladder ARENA_HOST format ("host:port").
	hostPort := strings.TrimPrefix(sim.URL(), "http://")

	cmd := exec.CommandContext(ctx, binPath)
	cmd.Env = append(os.Environ(),
		"ARENA_HOST="+hostPort,
		"ARENA_GAME_ID=smoke-test-game",
		"ARENA_NAME=tracer-bot",
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		t.Fatalf("agent exited with error: %v\nstdout:\n%s\nstderr:\n%s", err, stdout.String(), stderr.String())
	}

	stats := sim.Stats()
	t.Logf("E2E match completed: turns=%d finalFlowers=%d beesOnBoard=%d totalOrders=%d statusCounts=%v typeCounts=%v",
		stats.turnsPlayed, stats.finalFlowers, stats.beesOnBoard, stats.totalOrders, stats.statusCounts, stats.typeCounts)
	t.Logf("agent stderr:\n%s", strings.TrimSpace(stderr.String()))

	if !stats.joined {
		t.Fatalf("agent never called GET /join")
	}
	if !stats.wsConnected {
		t.Fatalf("agent never upgraded GET /ws")
	}
	if !stats.wsPingAcked {
		t.Fatalf("agent did not reply to WebSocket Ping with matching Pong")
	}
	if !stats.gameOver {
		t.Fatalf("expected match to reach gameOver=true")
	}
	if stats.turnsPlayed == 0 {
		t.Fatalf("expected at least 1 turn played")
	}
	if stats.typeCounts[arena.OrderMove] == 0 {
		t.Fatalf("expected MOVE orders to be executed, got counts=%v", stats.typeCounts)
	}
	if stats.typeCounts[arena.OrderForage] < 2 {
		t.Fatalf("expected FORAGE (harvest + deposit) orders, got counts=%v", stats.typeCounts)
	}
	if stats.typeCounts[arena.OrderSpawn] == 0 {
		t.Fatalf("expected at least 1 SPAWN order once flowers >= beeCost, got counts=%v", stats.typeCounts)
	}
	if stats.beesOnBoard < 2 {
		t.Fatalf("expected spawned bee on board, got beesOnBoard=%d", stats.beesOnBoard)
	}
	// With 32 initial flowers across 4 fields + regrowth ticks before MaxTurns=120,
	// our bot spawns extra bee(s), harvests sustainably, drains in endgame, and beats
	// the raw initial map count minus spawn cost.
	if stats.finalFlowers < 24 {
		t.Fatalf("finalFlowers = %d, want >= 24 (sustainable harvest + profitable spawn)", stats.finalFlowers)
	}
	if stats.statusCounts[arena.StatusOK] == 0 {
		t.Fatalf("expected successful OK orders, got statusCounts=%v", stats.statusCounts)
	}
	for status, count := range stats.statusCounts {
		if status != arena.StatusOK && count > 0 {
			t.Fatalf("expected all orders to succeed (OK), got %s=%d (all=%v)", status, count, stats.statusCounts)
		}
	}
	if stats.hiddenHexLeaked {
		t.Fatalf("FOV filtering sanity check failed: out-of-FOV hex (4,24) was included in GET /game")
	}
}

// TestAgentMultiPlayerStatefulMatch verifies a 2-player stateful match where the agent
// is assigned seat 1 (non-zero), opponent resources are masked, opponent entities block
// movement, and the match terminates cleanly when MaxTurns is reached.
func TestAgentMultiPlayerStatefulMatch(t *testing.T) {
	sim := newStatefulArenaServerWithConfig(t, statefulConfig{
		gameID:   "two-player-match",
		seatID:   1,
		maxTurns: 12,
		state: &arena.GameState{
			NumPlayers: 2,
			Turn:       0,
			Rules: arena.Rules{
				FieldFlowers:   8,
				RegrowInterval: 40,
				BeeCost:        6,
				HiveCost:       16,
				WallCost:       1,
				FieldOfView:    4,
				MaxTurns:       12,
			},
			// Player 0 has 99 flowers (must be masked to 0 in Player 1's view).
			PlayerResources: []uint{99, 0},
			Hexes: map[arena.Coords]*arena.Hex{
				// Opponent hive + wall nearby (unwalkable/occupied)
				{Row: 4, Col: 6}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
				{Row: 4, Col: 8}:  {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityWall, Player: 0}},
				// Agent (player 1) hive + bee + nearby field
				{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 1}},
				{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 1}},
				{Row: 5, Col: 11}: {Terrain: arena.TerrainEmpty},
				{Row: 4, Col: 14}: {Terrain: arena.TerrainField, Resources: 8},
				{Row: 5, Col: 13}: {Terrain: arena.TerrainField, Resources: 8},
				// Out-of-FOV hex
				{Row: 4, Col: 24}: {Terrain: arena.TerrainField, Resources: 8},
			},
		},
	})
	defer sim.Close()

	binName := "agent"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binPath := filepath.Join(t.TempDir(), binName)
	if out, err := exec.Command("go", "build", "-o", binPath, ".").CombinedOutput(); err != nil {
		t.Fatalf("build agent binary failed: %v\n%s", err, string(out))
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	hostPort := strings.TrimPrefix(sim.URL(), "http://")
	cmd := exec.CommandContext(ctx, binPath, hostPort, "two-player-match", "npc-seat1")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		t.Fatalf("agent exited with error: %v\nstderr:\n%s", err, stderr.String())
	}

	stats := sim.Stats()
	t.Logf("2-player match completed: turns=%d seat1Flowers=%d totalOrders=%d statusCounts=%v typeCounts=%v",
		stats.turnsPlayed, stats.finalFlowers, stats.totalOrders, stats.statusCounts, stats.typeCounts)

	if !stats.gameOver || stats.turnsPlayed != 12 {
		t.Fatalf("expected clean MaxTurns=12 termination, got gameOver=%t turns=%d", stats.gameOver, stats.turnsPlayed)
	}
	if stats.finalFlowers == 0 {
		t.Fatalf("expected seat 1 to deposit flowers within 12 turns, got 0")
	}
	if stats.hiddenHexLeaked || stats.opponentResLeaked {
		t.Fatalf("visibility masking failed: hiddenHexLeaked=%t opponentResLeaked=%t", stats.hiddenHexLeaked, stats.opponentResLeaked)
	}
	for status, count := range stats.statusCounts {
		if status != arena.StatusOK && count > 0 {
			t.Fatalf("expected all seat-1 orders to be legal (OK), got %s=%d", status, count)
		}
	}
}

type matchStats struct {
	joined            bool
	wsConnected       bool
	wsPingAcked       bool
	gameOver          bool
	turnsPlayed       uint
	finalFlowers      uint
	beesOnBoard       int
	totalOrders       int
	typeCounts        map[arena.OrderType]int
	statusCounts      map[arena.OrderStatus]int
	hiddenHexLeaked   bool
	opponentResLeaked bool
}

type statefulConfig struct {
	gameID   string
	seatID   int
	maxTurns uint
	state    *arena.GameState
}

// statefulArenaServer simulates a Hive Arena match conforming to GAME_SPEC.md.
type statefulArenaServer struct {
	t      *testing.T
	srv    *httptest.Server
	gameID string
	seatID int
	token  string

	mu                sync.Mutex
	state             *arena.GameState
	joined            bool
	wsConnected       bool
	wsPingAcked       bool
	hiddenHexLeaked   bool
	opponentResLeaked bool
	totalOrders       int
	typeCounts        map[arena.OrderType]int
	statusCounts      map[arena.OrderStatus]int
	turnDoneCh        chan struct{}
}

func newStatefulArenaServer(t *testing.T, gameID string) *statefulArenaServer {
	t.Helper()

	// Build a small connected hex map with:
	// - 1 HIVE at (4,10)
	// - 1 BEE at (4,12) (distance 1 E from hive)
	// - 4 FIELDs nearby with 8 flowers each (32 total) so spawning additional bees is ROI-positive
	// - 1 ROCK obstacle at (3,11)
	// - 1 far hex at (4,24) (distance 7 from hive, outside FieldOfView=4) to verify FOV filtering
	state := &arena.GameState{
		NumPlayers: 1,
		Turn:       0,
		Rules: arena.Rules{
			FieldFlowers:     8,
			RegrowInterval:   40,
			BeeCost:          6,
			HiveCost:         16,
			WallCost:         1,
			WallAttackChance: 1.0 / 6.0,
			StunChance:       0.5,
			FieldOfView:      4,
			MaxTurns:         120,
		},
		PlayerResources: []uint{0},
		Hexes: map[arena.Coords]*arena.Hex{
			{Row: 4, Col: 10}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityHive, Player: 0}},
			{Row: 4, Col: 12}: {Terrain: arena.TerrainEmpty, Entity: &arena.Entity{Type: arena.EntityBee, Player: 0}},
			{Row: 4, Col: 8}:  {Terrain: arena.TerrainEmpty},
			{Row: 3, Col: 9}:  {Terrain: arena.TerrainEmpty},
			{Row: 3, Col: 11}: {Terrain: arena.TerrainRock},
			{Row: 5, Col: 9}:  {Terrain: arena.TerrainEmpty},
			{Row: 5, Col: 11}: {Terrain: arena.TerrainEmpty},
			{Row: 3, Col: 13}: {Terrain: arena.TerrainField, Resources: 8},
			{Row: 4, Col: 14}: {Terrain: arena.TerrainField, Resources: 8},
			{Row: 5, Col: 13}: {Terrain: arena.TerrainField, Resources: 8},
			{Row: 6, Col: 12}: {Terrain: arena.TerrainField, Resources: 8},
			{Row: 4, Col: 24}: {Terrain: arena.TerrainEmpty}, // outside FOV (dist > 4)
		},
	}

	return newStatefulArenaServerWithConfig(t, statefulConfig{
		gameID:   gameID,
		seatID:   0,
		maxTurns: state.Rules.MaxTurns,
		state:    state,
	})
}

func newStatefulArenaServerWithConfig(t *testing.T, cfg statefulConfig) *statefulArenaServer {
	t.Helper()
	if cfg.maxTurns > 0 {
		cfg.state.Rules.MaxTurns = cfg.maxTurns
	}

	s := &statefulArenaServer{
		t:            t,
		gameID:       cfg.gameID,
		seatID:       cfg.seatID,
		token:        "e2e-secret-token",
		state:        cfg.state,
		typeCounts:   make(map[arena.OrderType]int),
		statusCounts: make(map[arena.OrderStatus]int),
		turnDoneCh:   make(chan struct{}, 1),
	}

	s.srv = httptest.NewServer(http.HandlerFunc(s.handleHTTP))
	return s
}

func (s *statefulArenaServer) URL() string { return s.srv.URL }
func (s *statefulArenaServer) Close()      { s.srv.Close() }

func (s *statefulArenaServer) Stats() matchStats {
	s.mu.Lock()
	defer s.mu.Unlock()

	bees := 0
	for _, h := range s.state.Hexes {
		if h.Entity != nil && h.Entity.Type == arena.EntityBee && h.Entity.Player == s.seatID {
			bees++
		}
	}
	tc := make(map[arena.OrderType]int, len(s.typeCounts))
	for k, v := range s.typeCounts {
		tc[k] = v
	}
	sc := make(map[arena.OrderStatus]int, len(s.statusCounts))
	for k, v := range s.statusCounts {
		sc[k] = v
	}
	return matchStats{
		joined:            s.joined,
		wsConnected:       s.wsConnected,
		wsPingAcked:       s.wsPingAcked,
		gameOver:          s.state.GameOver,
		turnsPlayed:       s.state.Turn,
		finalFlowers:      s.state.PlayerFlowers(s.seatID),
		beesOnBoard:       bees,
		totalOrders:       s.totalOrders,
		typeCounts:        tc,
		statusCounts:      sc,
		hiddenHexLeaked:   s.hiddenHexLeaked,
		opponentResLeaked: s.opponentResLeaked,
	}
}

func (s *statefulArenaServer) handleHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/join":
		s.handleJoin(w, r)
	case "/ws":
		s.handleWS(w, r)
	case "/game":
		s.handleGame(w, r)
	case "/orders":
		s.handleOrders(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (s *statefulArenaServer) handleJoin(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("id") != s.gameID || strings.TrimSpace(r.URL.Query().Get("name")) == "" {
		http.Error(w, `"invalid join params"`, http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	if s.joined {
		s.mu.Unlock()
		http.Error(w, `"game full"`, http.StatusBadRequest)
		return
	}
	s.joined = true
	s.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"id":    s.seatID,
		"token": s.token,
	})
}

func (s *statefulArenaServer) handleGame(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("id") != s.gameID {
		http.Error(w, `"invalid game id"`, http.StatusBadRequest)
		return
	}
	if r.URL.Query().Get("token") != s.token {
		http.Error(w, `"invalid token"`, http.StatusForbidden)
		return
	}

	s.mu.Lock()
	view := s.playerViewLocked(s.seatID)
	if _, leaked := view.Hexes[arena.Coords{Row: 4, Col: 24}]; leaked {
		s.hiddenHexLeaked = true
	}
	for i, res := range view.PlayerResources {
		if i != s.seatID && res != 0 {
			s.opponentResLeaked = true
		}
	}
	s.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(view)
}

func (s *statefulArenaServer) playerViewLocked(playerID int) *arena.GameState {
	var ownEntities []arena.Coords
	for c, h := range s.state.Hexes {
		if h.Entity != nil && h.Entity.Player == playerID {
			ownEntities = append(ownEntities, c)
		}
	}

	visible := make(map[arena.Coords]*arena.Hex)
	for c, h := range s.state.Hexes {
		for _, ePos := range ownEntities {
			if ePos.Distance(c) <= s.state.Rules.FieldOfView {
				hexCopy := *h
				if h.Entity != nil {
					entCopy := *h.Entity
					hexCopy.Entity = &entCopy
				}
				visible[c] = &hexCopy
				break
			}
		}
	}

	res := make([]uint, len(s.state.PlayerResources))
	res[playerID] = s.state.PlayerResources[playerID]

	return &arena.GameState{
		NumPlayers:      s.state.NumPlayers,
		Turn:            s.state.Turn,
		Rules:           s.state.Rules,
		Hexes:           visible,
		PlayerResources: res,
		Winners:         append([]int(nil), s.state.Winners...),
		GameOver:        s.state.GameOver,
	}
}

func (s *statefulArenaServer) handleOrders(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, `"method not allowed"`, http.StatusMethodNotAllowed)
		return
	}
	if r.URL.Query().Get("id") != s.gameID {
		http.Error(w, `"invalid game id"`, http.StatusBadRequest)
		return
	}
	if r.URL.Query().Get("token") != s.token {
		http.Error(w, `"invalid token"`, http.StatusForbidden)
		return
	}
	turnVal, err := strconv.ParseUint(r.URL.Query().Get("turn"), 10, 64)
	if err != nil {
		http.Error(w, `"invalid turn"`, http.StatusBadRequest)
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, `"read failed"`, http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(string(body)) == "null" {
		http.Error(w, `"Invalid order: null"`, http.StatusBadRequest)
		return
	}
	var orders []*arena.Order
	if err := json.Unmarshal(body, &orders); err != nil {
		http.Error(w, `"invalid json"`, http.StatusBadRequest)
		return
	}
	for _, o := range orders {
		if o == nil {
			http.Error(w, `"Invalid order: null"`, http.StatusBadRequest)
			return
		}
	}

	s.mu.Lock()
	if s.state.GameOver {
		s.mu.Unlock()
		http.Error(w, `"game is over"`, http.StatusBadRequest)
		return
	}
	if uint(turnVal) != s.state.Turn {
		cur := s.state.Turn
		s.mu.Unlock()
		http.Error(w, fmt.Sprintf(`"Orders are for turn %d, but the current turn is %d"`, turnVal, cur), http.StatusBadRequest)
		return
	}
	maxOrders := arena.MaxOrders(s.state, s.seatID)
	if len(orders) > maxOrders {
		s.mu.Unlock()
		http.Error(w, `"too many orders"`, http.StatusBadRequest)
		return
	}

	s.processOrdersLocked(s.seatID, orders)
	s.mu.Unlock()

	select {
	case s.turnDoneCh <- struct{}{}:
	default:
	}

	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `"OK"`)
}

func (s *statefulArenaServer) processOrdersLocked(playerID int, orders []*arena.Order) {
	acted := make(map[*arena.Entity]bool)

	for _, o := range orders {
		o.Player = playerID
		s.totalOrders++
		s.typeCounts[o.Type]++

		if !o.IsValid() {
			o.Status = arena.StatusInvalidOrder
			s.statusCounts[o.Status]++
			continue
		}

		srcHex := s.state.Hexes[o.Coords]
		if srcHex == nil || srcHex.Entity == nil || srcHex.Entity.Player != playerID {
			o.Status = arena.StatusInvalidUnit
			s.statusCounts[o.Status]++
			continue
		}
		unit := srcHex.Entity
		wantType := arena.EntityBee
		if o.Type == arena.OrderSpawn {
			wantType = arena.EntityHive
		}
		if unit.Type != wantType {
			o.Status = arena.StatusInvalidUnit
			s.statusCounts[o.Status]++
			continue
		}
		if acted[unit] {
			o.Status = arena.StatusUnitAlreadyActed
			s.statusCounts[o.Status]++
			continue
		}

		acted[unit] = true
		switch o.Type {
		case arena.OrderMove:
			dest := o.Coords.Neighbour(o.Direction)
			dstHex := s.state.Hexes[dest]
			if dstHex == nil || !dstHex.Terrain.IsWalkable() || dstHex.Entity != nil {
				o.Status = arena.StatusBlocked
			} else {
				dstHex.Entity = unit
				srcHex.Entity = nil
				o.Status = arena.StatusOK
			}

		case arena.OrderForage:
			if unit.HasFlower {
				deposited := false
				for _, n := range o.Coords.Neighbours() {
					if nh := s.state.Hexes[n]; nh != nil && nh.Entity != nil &&
						nh.Entity.Type == arena.EntityHive && nh.Entity.Player == playerID {
						unit.HasFlower = false
						s.state.PlayerResources[playerID]++
						deposited = true
						break
					}
				}
				if deposited {
					o.Status = arena.StatusOK
				} else {
					o.Status = arena.StatusCannotForage
				}
			} else {
				if srcHex.Terrain == arena.TerrainField && srcHex.Resources > 0 {
					srcHex.Resources--
					unit.HasFlower = true
					o.Status = arena.StatusOK
				} else {
					o.Status = arena.StatusCannotForage
				}
			}

		case arena.OrderSpawn:
			dest := o.Coords.Neighbour(o.Direction)
			dstHex := s.state.Hexes[dest]
			if dstHex == nil || !dstHex.Terrain.IsWalkable() || dstHex.Entity != nil {
				o.Status = arena.StatusBlocked
			} else if s.state.PlayerResources[playerID] < s.state.Rules.BeeCost {
				o.Status = arena.StatusNotEnoughResources
			} else {
				s.state.PlayerResources[playerID] -= s.state.Rules.BeeCost
				dstHex.Entity = &arena.Entity{Type: arena.EntityBee, Player: playerID}
				o.Status = arena.StatusOK
			}

		case arena.OrderBuildWall:
			dest := o.Coords.Neighbour(o.Direction)
			dstHex := s.state.Hexes[dest]
			if dstHex == nil || !dstHex.Terrain.IsWalkable() || dstHex.Entity != nil {
				o.Status = arena.StatusBlocked
			} else if s.state.PlayerResources[playerID] < s.state.Rules.WallCost {
				o.Status = arena.StatusNotEnoughResources
			} else {
				s.state.PlayerResources[playerID] -= s.state.Rules.WallCost
				dstHex.Entity = &arena.Entity{Type: arena.EntityWall, Player: playerID}
				o.Status = arena.StatusOK
			}

		case arena.OrderBuildHive:
			if s.state.PlayerResources[playerID] < s.state.Rules.HiveCost {
				o.Status = arena.StatusNotEnoughResources
			} else {
				s.state.PlayerResources[playerID] -= s.state.Rules.HiveCost
				srcHex.Entity = &arena.Entity{Type: arena.EntityHive, Player: playerID}
				o.Status = arena.StatusOK
			}

		default:
			o.Status = arena.StatusOK
		}
		s.statusCounts[o.Status]++
	}

	// Post-turn updates per GAME_SPEC.md: increment Turn, regrow, checkEndGame.
	s.state.Turn++
	if s.state.Rules.RegrowInterval > 0 && s.state.Turn%s.state.Rules.RegrowInterval == 0 {
		for _, h := range s.state.Hexes {
			if h.Terrain == arena.TerrainField && h.Resources > 0 && h.Resources < s.state.Rules.FieldFlowers {
				h.Resources++
			}
		}
	}

	resourcesLeft := uint(0)
	for _, h := range s.state.Hexes {
		resourcesLeft += h.Resources
		if h.Entity != nil && h.Entity.Type == arena.EntityBee && h.Entity.HasFlower {
			resourcesLeft++
		}
	}
	if resourcesLeft == 0 || (s.state.Rules.MaxTurns > 0 && s.state.Turn >= s.state.Rules.MaxTurns) {
		s.state.GameOver = true
		s.state.Winners = []int{0}
	}
}

func (s *statefulArenaServer) handleWS(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("id") != s.gameID {
		http.Error(w, `"invalid game id"`, http.StatusBadRequest)
		return
	}
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, `"hijack unsupported"`, http.StatusInternalServerError)
		return
	}
	key := r.Header.Get("Sec-WebSocket-Key")
	conn, rw, err := hijacker.Hijack()
	if err != nil {
		return
	}
	defer conn.Close()

	h := sha1.New()
	_, _ = io.WriteString(h, key+testWSGUID)
	accept := base64.StdEncoding.EncodeToString(h.Sum(nil))

	_, _ = fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", accept)
	_ = rw.Flush()

	s.mu.Lock()
	s.wsConnected = true
	s.mu.Unlock()

	// Verify RFC 6455 Ping -> masked Pong handling before starting turn 0.
	writeTestWSFrame(conn, true, 0x9, []byte("ping-check"))
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	op, payload, err := readTestClientFrame(rw.Reader)
	_ = conn.SetReadDeadline(time.Time{})
	if err == nil && op == 0xA && string(payload) == "ping-check" {
		s.mu.Lock()
		s.wsPingAcked = true
		s.mu.Unlock()
	}

	for {
		s.mu.Lock()
		turn := s.state.Turn
		gameOver := s.state.GameOver
		s.mu.Unlock()

		msg := fmt.Sprintf(`{"turn":%d,"gameOver":%t}`, turn, gameOver)
		writeTestWSFrame(conn, true, 0x1, []byte(msg))

		if gameOver {
			writeTestWSFrame(conn, true, 0x8, nil)
			_ = conn.SetReadDeadline(time.Now().Add(time.Second))
			_, _, _ = readTestClientFrame(rw.Reader)
			return
		}

		select {
		case <-s.turnDoneCh:
		case <-time.After(2 * time.Second):
			return
		}
	}
}

func writeTestWSFrame(w io.Writer, fin bool, opcode byte, payload []byte) {
	b0 := opcode & 0x0F
	if fin {
		b0 |= 0x80
	}
	_, _ = w.Write([]byte{b0, byte(len(payload))})
	if len(payload) > 0 {
		_, _ = w.Write(payload)
	}
}

func readTestClientFrame(r io.Reader) (byte, []byte, error) {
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
