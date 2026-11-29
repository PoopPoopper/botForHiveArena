package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"NPC/internal/bot"
	"NPC/internal/budget"
	"NPC/internal/client"
)

const defaultAgentName = "NPC"

type config struct {
	host       string
	gameID     string
	name       string
	timeBudget time.Duration
}

func loadConfig(args []string) (config, error) {
	var cfg config
	if len(args) > 2 {
		cfg.host = args[1]
		cfg.gameID = args[2]
		if len(args) > 3 {
			cfg.name = args[3]
		}
	} else {
		cfg.host = os.Getenv("ARENA_HOST")
		cfg.gameID = os.Getenv("ARENA_GAME_ID")
	}

	cfg.host = strings.TrimSpace(cfg.host)
	cfg.gameID = strings.TrimSpace(cfg.gameID)
	cfg.name = strings.TrimSpace(cfg.name)

	if cfg.name == "" {
		cfg.name = strings.TrimSpace(os.Getenv("ARENA_NAME"))
	}
	if cfg.name == "" {
		cfg.name = defaultAgentName
	}

	if cfg.host == "" || cfg.gameID == "" {
		return cfg, fmt.Errorf("missing configuration: set ARENA_HOST and ARENA_GAME_ID or pass <host> <gameid> [name]")
	}

	cfg.timeBudget = budget.DefaultTotalBudget
	if raw := os.Getenv("ARENA_TIME_BUDGET"); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil || d <= 0 {
			return cfg, fmt.Errorf("invalid ARENA_TIME_BUDGET %q: must be a positive Go duration", raw)
		}
		cfg.timeBudget = d
	}
	return cfg, nil
}

func main() {
	logger := log.New(os.Stderr, "[agent] ", log.LstdFlags|log.LUTC)

	cfg, err := loadConfig(os.Args)
	if err != nil {
		logger.Fatalf("config error: %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	bCfg := budget.DefaultConfig()
	bCfg.TotalBudget = cfg.timeBudget
	tracker := budget.NewTracker(bCfg)

	arenaClient := client.New(cfg.host, cfg.gameID, cfg.name, nil)
	strategy := bot.New()

	if err := arenaClient.Run(ctx, strategy, tracker, logger); err != nil {
		logger.Fatalf("agent exited with error: %v", err)
	}
}
