package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"NPC/internal/arena"
	"NPC/internal/budget"
)

// JoinResponse matches the JSON response from GET /join.
type JoinResponse struct {
	ID    int    `json:"id"`
	Token string `json:"token"`
}

// TurnMessage matches the JSON frame sent over GET /ws.
type TurnMessage struct {
	Turn     uint `json:"turn"`
	GameOver bool `json:"gameOver"`
}

// Strategy computes orders for a turn within the context deadline.
type Strategy interface {
	Decide(ctx context.Context, state *arena.GameState, playerID int) []*arena.Order
}

// FastStrategy is optionally implemented by strategies that can provide an instant
// O(units) fallback when the cumulative budget tracker enters emergency fast-path mode.
type FastStrategy interface {
	DecideFast(state *arena.GameState, playerID int) []*arena.Order
}

// MapNameSetter is optionally implemented by strategies that can reconstruct random maps
// from the server's reported map name (e.g. "random:<seed>") via GET /status.
type MapNameSetter interface {
	SetMapName(mapName string)
}

// CandidateMapNamesSetter is optionally implemented by strategies that can verify multiple
// candidate map names from GET /status against Turn-0 FOV (useful on multi-game servers
// where ARENA_GAME_ID is a private reserved-seat joinID).
type CandidateMapNamesSetter interface {
	SetCandidateMapNames(mapNames []string)
}

// statusGame matches SessionStatus in GET /status per GAME_SPEC.md.
type statusGame struct {
	ID          string   `json:"id"`
	Map         string   `json:"map"`
	CreatedDate string   `json:"createdDate"`
	NumPlayers  int      `json:"numPlayers"`
	Players     []string `json:"players"`
	GameOver    bool     `json:"gameOver"`
}

// statusResponse matches GET /status per GAME_SPEC.md.
type statusResponse struct {
	Games []statusGame `json:"games"`
}

// HTTPError represents a non-200 HTTP response from the arena server.
type HTTPError struct {
	Endpoint   string
	StatusCode int
	Body       string
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("%s returned HTTP %d: %s", e.Endpoint, e.StatusCode, e.Body)
}

// IsBudgetExhausted reports whether the server rejected orders due to exceeding TimeBudget.
func (e *HTTPError) IsBudgetExhausted() bool {
	return e.StatusCode == http.StatusBadRequest && strings.Contains(strings.ToLower(e.Body), "time budget")
}

// IsWrongTurn reports whether the server rejected orders because the turn already advanced.
func (e *HTTPError) IsWrongTurn() bool {
	return e.StatusCode == http.StatusBadRequest && strings.Contains(strings.ToLower(e.Body), "orders are for turn")
}

// IsGameOver reports whether the server rejected a request because the game already ended.
func (e *HTTPError) IsGameOver() bool {
	body := strings.ToLower(e.Body)
	return e.StatusCode == http.StatusBadRequest && (strings.Contains(body, "game over") || strings.Contains(body, "game is over"))
}

// Client communicates with a Hive Arena server over HTTP and WebSocket.
type Client struct {
	httpBase string
	wsBase   string
	gameID   string
	name     string
	http     *http.Client
}

// New constructs an arena Client for host (e.g. "server:8080" or "http://localhost:8000").
func New(host, gameID, name string, httpClient *http.Client) *Client {
	httpBase, wsBase := normalizeBases(host)
	if httpClient == nil {
		transport := &http.Transport{
			DialContext: (&net.Dialer{
				Timeout:   5 * time.Second,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			MaxIdleConns:        8,
			MaxIdleConnsPerHost: 8,
			IdleConnTimeout:     90 * time.Second,
		}
		httpClient = &http.Client{Transport: transport}
	}
	return &Client{
		httpBase: httpBase,
		wsBase:   wsBase,
		gameID:   gameID,
		name:     name,
		http:     httpClient,
	}
}

func normalizeBases(host string) (httpBase, wsBase string) {
	h := strings.TrimSpace(host)
	h = strings.TrimRight(h, "/")
	switch {
	case strings.HasPrefix(h, "https://"):
		return h, "wss://" + strings.TrimPrefix(h, "https://")
	case strings.HasPrefix(h, "http://"):
		return h, "ws://" + strings.TrimPrefix(h, "http://")
	case strings.HasPrefix(h, "wss://"):
		return "https://" + strings.TrimPrefix(h, "wss://"), h
	case strings.HasPrefix(h, "ws://"):
		return "http://" + strings.TrimPrefix(h, "ws://"), h
	default:
		return "http://" + h, "ws://" + h
	}
}

// Join calls GET /join and returns the assigned seat ID and secret player token.
func (c *Client) Join(ctx context.Context) (JoinResponse, error) {
	q := url.Values{}
	q.Set("id", c.gameID)
	q.Set("name", c.name)
	endpoint := c.httpBase + "/join?" + q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return JoinResponse{}, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return JoinResponse{}, fmt.Errorf("GET /join: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return JoinResponse{}, fmt.Errorf("read /join response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return JoinResponse{}, &HTTPError{
			Endpoint:   "GET /join",
			StatusCode: resp.StatusCode,
			Body:       strings.TrimSpace(string(body)),
		}
	}

	var out JoinResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return JoinResponse{}, fmt.Errorf("decode /join response: %w", err)
	}
	return out, nil
}

// ConnectWS upgrades to the game's turn-notification WebSocket stream (GET /ws).
func (c *Client) ConnectWS(ctx context.Context) (*WSConn, error) {
	q := url.Values{}
	q.Set("id", c.gameID)
	wsURL := c.wsBase + "/ws?" + q.Encode()
	return DialWS(ctx, wsURL)
}

// GetState fetches the player's current visible GameState via GET /game.
func (c *Client) GetState(ctx context.Context, token string) (*arena.GameState, error) {
	q := url.Values{}
	q.Set("id", c.gameID)
	q.Set("token", token)
	endpoint := c.httpBase + "/game?" + q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("GET /game: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("read /game response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, &HTTPError{
			Endpoint:   "GET /game",
			StatusCode: resp.StatusCode,
			Body:       strings.TrimSpace(string(body)),
		}
	}

	var state arena.GameState
	if err := json.Unmarshal(body, &state); err != nil {
		return nil, fmt.Errorf("decode /game response: %w", err)
	}
	return &state, nil
}

// PostOrders submits orders for the specified turn via POST /orders.
func (c *Client) PostOrders(ctx context.Context, token string, turn uint, orders []*arena.Order) error {
	// Never marshal nil slice as JSON "null"; always send "[]".
	if orders == nil {
		orders = []*arena.Order{}
	}
	payload, err := json.Marshal(orders)
	if err != nil {
		return fmt.Errorf("encode orders: %w", err)
	}

	q := url.Values{}
	q.Set("id", c.gameID)
	q.Set("token", token)
	q.Set("turn", strconv.FormatUint(uint64(turn), 10))
	endpoint := c.httpBase + "/orders?" + q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("POST /orders: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if err != nil {
		return fmt.Errorf("read /orders response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return &HTTPError{
			Endpoint:   "POST /orders",
			StatusCode: resp.StatusCode,
			Body:       strings.TrimSpace(string(body)),
		}
	}
	return nil
}

// Run executes the full single-game lifecycle: join, connect WS, play turns safely
// within the cumulative budget until gameOver is true, and return nil for exit 0.
func (c *Client) Run(ctx context.Context, strategy Strategy, tracker *budget.Tracker, logger *log.Logger) error {
	if tracker == nil {
		tracker = budget.NewTracker(budget.DefaultConfig())
	}
	if logger == nil {
		logger = log.New(io.Discard, "", 0)
	}

	joinCtx, cancelJoin := context.WithTimeout(ctx, 15*time.Second)
	joined, err := c.Join(joinCtx)
	cancelJoin()
	if err != nil {
		return fmt.Errorf("join game %q: %w", c.gameID, err)
	}
	logger.Printf("joined game=%s seat=%d name=%s", c.gameID, joined.ID, c.name)

	// Best-effort, tightly bounded GET /status query to discover map name(s) (e.g. "random:<seed>")
	// before Turn 0 starts (uses zero cumulative turn budget). If the first attempt misses (e.g.
	// transient timeout or lobby still populating), retry once right after ConnectWS succeeds.
	mapDiscovered := false
	tryDiscoverMap := func(timeout time.Duration) {
		if mapDiscovered {
			return
		}
		candSetter, hasCand := strategy.(CandidateMapNamesSetter)
		singleSetter, hasSingle := strategy.(MapNameSetter)
		if !hasCand && !hasSingle {
			mapDiscovered = true
			return
		}
		statusCtx, cancelStatus := context.WithTimeout(ctx, timeout)
		names := c.fetchMapNames(statusCtx, joined.ID)
		cancelStatus()
		if len(names) == 0 {
			return
		}
		mapDiscovered = true
		if hasCand {
			candSetter.SetCandidateMapNames(names)
		} else {
			singleSetter.SetMapName(names[0])
		}
		logger.Printf("discovered %d map candidate(s) via /status (primary=%s)", len(names), names[0])
	}
	tryDiscoverMap(500 * time.Millisecond)

	wsCtx, cancelWS := context.WithTimeout(ctx, 15*time.Second)
	ws, err := c.ConnectWS(wsCtx)
	cancelWS()
	if err != nil {
		return fmt.Errorf("connect websocket: %w", err)
	}
	defer func() {
		if ws != nil {
			_ = ws.Close()
		}
	}()
	if !mapDiscovered {
		tryDiscoverMap(350 * time.Millisecond)
	}

	lastPlayedTurn := -1
	knownMaxTurns := uint(0)
	timedOutOnServer := false
	fastPathWarned := false
	criticalWarned := false
	fastStrategy, hasFastStrategy := strategy.(FastStrategy)

	for {
		raw, err := ws.ReadMessage(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				_ = ws.Close()
				ws = nil

				// Check if the game already ended before attempting to reconnect /ws.
				if over := c.probeGameOver(ctx, joined.Token); over {
					snap := tracker.Snapshot()
					logger.Printf("websocket closed after game ended (%d turns, estUsed=%s rem=%s)",
						snap.TurnsRecorded, snap.EstimatedUsed.Round(time.Millisecond), snap.Remaining.Round(time.Millisecond))
					return nil
				}

				reconnected, gameEnded, reconnErr := c.reconnectWS(ctx, joined.Token, logger)
				if gameEnded {
					snap := tracker.Snapshot()
					logger.Printf("game ended during websocket reconnect (%d turns, estUsed=%s rem=%s)",
						snap.TurnsRecorded, snap.EstimatedUsed.Round(time.Millisecond), snap.Remaining.Round(time.Millisecond))
					return nil
				}
				if reconnErr != nil {
					return fmt.Errorf("reconnect websocket: %w", reconnErr)
				}
				ws = reconnected
				continue
			}
			return fmt.Errorf("read ws message: %w", err)
		}

		turnStart := time.Now()

		var msg TurnMessage
		if err := json.Unmarshal(raw, &msg); err != nil {
			logger.Printf("ignoring malformed ws frame %q: %v", string(raw), err)
			continue
		}

		if msg.GameOver {
			snap := tracker.Snapshot()
			logger.Printf("game over at turn=%d (turnsPlayed=%d estUsed=%s rem=%s avgIO=%s)",
				msg.Turn, snap.TurnsRecorded,
				snap.EstimatedUsed.Round(time.Millisecond),
				snap.Remaining.Round(time.Millisecond),
				snap.AvgIO.Round(time.Millisecond))
			return nil
		}

		if int(msg.Turn) <= lastPlayedTurn {
			continue
		}

		if timedOutOnServer {
			lastPlayedTurn = int(msg.Turn)
			continue
		}

		// Account for any turns skipped before checking pre-fetch budget status.
		if lastPlayedTurn >= 0 && int(msg.Turn) > lastPlayedTurn+1 {
			skipped := int(msg.Turn) - (lastPlayedTurn + 1)
			logger.Printf("turn=%d skipped %d turn(s) since lastPlayedTurn=%d; charging TurnTimeout each",
				msg.Turn, skipped, lastPlayedTurn)
			for range skipped {
				tracker.RecordMissedTurn()
			}
			lastPlayedTurn = int(msg.Turn) - 1
		}

		// Pre-fetch critical budget guard: when remaining match budget is ultra-low (or in
		// FastPath without a FastStrategy that can use GameState), avoid the extra GET /game
		// HTTP round-trip and immediately submit [] for msg.Turn to avoid the 2s TurnTimeout
		// penalty while protecting the safety reserve.
		preAlloc := tracker.AllocateTurn(turnStart, msg.Turn, knownMaxTurns)
		if preAlloc.Critical || (preAlloc.FastPath && !hasFastStrategy) {
			if preAlloc.Critical {
				if !criticalWarned {
					criticalWarned = true
					logger.Printf("turn=%d entering critical low-budget guard (estRemaining=%s); skipping GET /game",
						msg.Turn, preAlloc.Remaining.Round(time.Millisecond))
				}
			} else if !fastPathWarned {
				fastPathWarned = true
				logger.Printf("turn=%d entering low-budget fast-path fallback without FastStrategy (estRemaining=%s); skipping GET /game",
					msg.Turn, preAlloc.Remaining.Round(time.Millisecond))
			}

			lastPlayedTurn = int(msg.Turn)
			postTimeout := max(300*time.Millisecond, budget.DefaultTurnHardCap-time.Since(turnStart))
			postStart := time.Now()
			postCtx, cancelPost := context.WithTimeout(ctx, postTimeout)
			err = c.PostOrders(postCtx, joined.Token, msg.Turn, []*arena.Order{})
			cancelPost()
			postDur := time.Since(postStart)
			totalElapsed := time.Since(turnStart)

			if err != nil {
				var httpErr *HTTPError
				if errors.As(err, &httpErr) {
					switch {
					case httpErr.IsGameOver():
						return nil
					case httpErr.IsBudgetExhausted():
						timedOutOnServer = true
						logger.Printf("turn=%d server reported time budget exhausted; waiting for gameOver", msg.Turn)
						continue
					case httpErr.IsWrongTurn():
						logger.Printf("turn=%d missed turn window (%v); charging TurnTimeout", msg.Turn, httpErr.Body)
						tracker.RecordMissedTurn()
						continue
					}
				}
				logger.Printf("turn=%d fallback post orders failed: %v", msg.Turn, err)
				tracker.RecordMissedTurn()
				continue
			}

			tracker.RecordTurn(totalElapsed, postDur)
			if msg.Turn == 0 || msg.Turn%100 == 0 {
				snap := tracker.Snapshot()
				logger.Printf("turn=%d fallback=empty orders=0 elapsed=%s estUsed=%s rem=%s",
					msg.Turn,
					totalElapsed.Round(time.Millisecond),
					snap.EstimatedUsed.Round(time.Millisecond),
					snap.Remaining.Round(time.Millisecond))
			}
			continue
		}

		// 1. Fetch visible game state with bounded per-turn HTTP timeout.
		fetchStart := time.Now()
		fetchCtx, cancelFetch := context.WithTimeout(ctx, 1200*time.Millisecond)
		state, err := c.GetState(fetchCtx, joined.Token)
		cancelFetch()
		fetchDur := time.Since(fetchStart)
		if err != nil {
			var httpErr *HTTPError
			if errors.As(err, &httpErr) && httpErr.IsGameOver() {
				return nil
			}
			logger.Printf("turn=%d fetch state failed: %v", msg.Turn, err)
			missed := max(1, int(msg.Turn)-lastPlayedTurn)
			for range missed {
				tracker.RecordMissedTurn()
			}
			if int(msg.Turn) > lastPlayedTurn {
				lastPlayedTurn = int(msg.Turn)
			}
			continue
		}

		if state.Rules.MaxTurns > 0 {
			knownMaxTurns = state.Rules.MaxTurns
		}

		if int(state.Turn) > lastPlayedTurn+1 {
			skipped := int(state.Turn) - (lastPlayedTurn + 1)
			logger.Printf("turn=%d skipped %d turn(s) since lastPlayedTurn=%d; charging TurnTimeout each",
				state.Turn, skipped, lastPlayedTurn)
			for range skipped {
				tracker.RecordMissedTurn()
			}
		}

		if state.GameOver {
			snap := tracker.Snapshot()
			logger.Printf("game over in state at turn=%d (turnsPlayed=%d estUsed=%s)",
				state.Turn, snap.TurnsRecorded, snap.EstimatedUsed.Round(time.Millisecond))
			return nil
		}

		if int(state.Turn) <= lastPlayedTurn {
			continue
		}

		lastPlayedTurn = int(state.Turn)

		// 2. Allocate safe compute time for this turn from cumulative budget.
		alloc := tracker.AllocateTurn(turnStart, state.Turn, state.Rules.MaxTurns)

		var orders []*arena.Order
		if alloc.Critical {
			if !criticalWarned {
				criticalWarned = true
				logger.Printf("turn=%d entering critical low-budget guard (estRemaining=%s)",
					state.Turn, alloc.Remaining.Round(time.Millisecond))
			}
			orders = []*arena.Order{}
		} else if alloc.FastPath {
			if !fastPathWarned {
				fastPathWarned = true
				logger.Printf("turn=%d entering low-budget fast-path mode (estRemaining=%s)",
					state.Turn, alloc.Remaining.Round(time.Millisecond))
			}
			if hasFastStrategy {
				orders = fastStrategy.DecideFast(state, joined.ID)
			} else {
				orders = []*arena.Order{}
			}
		} else {
			decideCtx, cancelDecide := context.WithDeadline(ctx, alloc.Deadline)
			orders = strategy.Decide(decideCtx, state, joined.ID)
			cancelDecide()
		}

		// 3. Sanitize orders so we never send nil elements, invalid orders, or > maxOrders.
		orders = sanitizeOrders(orders, state, joined.ID)

		// 4. Submit orders before the 2s TurnTimeout expires.
		postTimeout := max(300*time.Millisecond, budget.DefaultTurnHardCap-time.Since(turnStart))
		postStart := time.Now()
		postCtx, cancelPost := context.WithTimeout(ctx, postTimeout)
		err = c.PostOrders(postCtx, joined.Token, state.Turn, orders)
		cancelPost()
		postDur := time.Since(postStart)
		totalElapsed := time.Since(turnStart)

		if err != nil {
			var httpErr *HTTPError
			if errors.As(err, &httpErr) {
				switch {
				case httpErr.IsGameOver():
					return nil
				case httpErr.IsBudgetExhausted():
					timedOutOnServer = true
					logger.Printf("turn=%d server reported time budget exhausted; waiting for gameOver", state.Turn)
					continue
				case httpErr.IsWrongTurn():
					logger.Printf("turn=%d missed turn window (%v); charging TurnTimeout", state.Turn, httpErr.Body)
					tracker.RecordMissedTurn()
					continue
				}
			}
			logger.Printf("turn=%d post orders failed: %v", state.Turn, err)
			tracker.RecordMissedTurn()
			continue
		}

		tracker.RecordTurn(totalElapsed, fetchDur+postDur)

		// Log sparingly (turn 0 and every 100 turns) to respect Docker 1 MB / ladder 256 kB log caps.
		if state.Turn == 0 || state.Turn%100 == 0 {
			snap := tracker.Snapshot()
			logger.Printf("turn=%d flowers=%d orders=%d elapsed=%s estUsed=%s rem=%s",
				state.Turn, state.PlayerFlowers(joined.ID), len(orders),
				totalElapsed.Round(time.Millisecond),
				snap.EstimatedUsed.Round(time.Millisecond),
				snap.Remaining.Round(time.Millisecond))
		}
	}
}

func (c *Client) fetchMapNames(ctx context.Context, seatID int) []string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.httpBase+"/status", nil)
	if err != nil {
		return nil
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil
	}
	var st statusResponse
	if err := json.Unmarshal(body, &st); err != nil || len(st.Games) == 0 {
		return nil
	}

	seen := make(map[string]bool, 4)
	var out []string
	addMap := func(m string) {
		m = strings.TrimSpace(m)
		if m != "" && !seen[m] && len(out) < 8 {
			seen[m] = true
			out = append(out, m)
		}
	}

	// Tier 1: Exact public game ID match, or reserved-seat prefix match ("<publicID>-<seatHash>").
	for _, g := range st.Games {
		if g.ID == c.gameID || (g.ID != "" && strings.HasPrefix(c.gameID, g.ID+"-")) {
			addMap(g.Map)
		}
	}
	if len(out) > 0 {
		return out
	}

	// Sort remaining games newest-first by CreatedDate (RFC3339 lexicographic order) so the
	// freshly joined match is verified first on multi-game servers where c.gameID is a private joinID.
	games := append([]statusGame(nil), st.Games...)
	slices.SortStableFunc(games, func(a, b statusGame) int {
		if a.GameOver != b.GameOver {
			if !a.GameOver {
				return -1
			}
			return 1
		}
		if a.CreatedDate != b.CreatedDate {
			if a.CreatedDate > b.CreatedDate {
				return -1
			}
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})

	// Tier 2: Active games where our exact seatID holds our bot name c.name.
	if c.name != "" && seatID >= 0 {
		for _, g := range games {
			if g.GameOver {
				continue
			}
			if seatID < len(g.Players) && g.Players[seatID] == c.name {
				addMap(g.Map)
			}
		}
	}
	// Tier 3: Active games where c.name appears in g.Players (e.g. seat order still populating).
	if c.name != "" {
		for _, g := range games {
			if g.GameOver {
				continue
			}
			if slices.Contains(g.Players, c.name) {
				addMap(g.Map)
			}
		}
	}
	// Tier 4: Single active game (or single total game) fallback on dedicated container servers.
	if len(out) == 0 {
		var active []statusGame
		for _, g := range games {
			if !g.GameOver && strings.TrimSpace(g.Map) != "" {
				active = append(active, g)
			}
		}
		if len(active) == 1 {
			addMap(active[0].Map)
		} else if len(games) == 1 {
			addMap(games[0].Map)
		}
	}
	return out
}

func (c *Client) probeGameOver(ctx context.Context, token string) bool {
	probeCtx, cancel := context.WithTimeout(ctx, 1200*time.Millisecond)
	defer cancel()
	state, err := c.GetState(probeCtx, token)
	if err == nil {
		return state.GameOver
	}
	var httpErr *HTTPError
	return errors.As(err, &httpErr) && httpErr.IsGameOver()
}

func (c *Client) reconnectWS(ctx context.Context, token string, logger *log.Logger) (*WSConn, bool, error) {
	backoff := 50 * time.Millisecond
	const maxBackoff = time.Second

	for attempt := 1; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}

		dialCtx, cancelDial := context.WithTimeout(ctx, 5*time.Second)
		ws, err := c.ConnectWS(dialCtx)
		cancelDial()
		if err == nil {
			logger.Printf("reconnected websocket on attempt %d", attempt)
			return ws, false, nil
		}

		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		if c.probeGameOver(ctx, token) {
			return nil, true, nil
		}

		logger.Printf("websocket reconnect attempt %d failed: %v (retrying in %s)", attempt, err, backoff)
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, false, ctx.Err()
		case <-timer.C:
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

func sanitizeOrders(orders []*arena.Order, state *arena.GameState, playerID int) []*arena.Order {
	limit := arena.MaxOrders(state, playerID)
	clean := make([]*arena.Order, 0, min(len(orders), limit))
	for _, o := range orders {
		if len(clean) >= limit {
			break
		}
		if o == nil || !o.IsValid() {
			continue
		}
		clean = append(clean, o)
	}
	return clean
}
