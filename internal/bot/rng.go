package bot

import (
	cryptorand "crypto/rand"
	"encoding/binary"
	"math/rand/v2"
	"os"
	"strconv"
	"strings"
	"time"
)

const rngMixConst = uint64(0x9e3779b97f4a7c15)

// newMatchRNG returns a per-match PRNG seeded from crypto/rand.Read by default,
// or deterministically from NPC_RNG_SEED when provided (e.g., deterministic regression runs).
func newMatchRNG() *rand.Rand {
	if raw := strings.TrimSpace(os.Getenv("NPC_RNG_SEED")); raw != "" {
		if seed, err := strconv.ParseUint(raw, 10, 64); err == nil {
			return rand.New(rand.NewPCG(seed, seed^rngMixConst))
		}
	}
	var buf [16]byte
	if _, err := cryptorand.Read(buf[:]); err == nil {
		s1 := binary.LittleEndian.Uint64(buf[:8])
		s2 := binary.LittleEndian.Uint64(buf[8:])
		return rand.New(rand.NewPCG(s1, s2))
	}
	fallback := uint64(time.Now().UnixNano())
	return rand.New(rand.NewPCG(fallback, fallback^rngMixConst))
}

// NewWithSeed constructs a Bot with a deterministic per-match PRNG seeded by seed.
func NewWithSeed(seed uint64) *Bot {
	b := New()
	b.rng = rand.New(rand.NewPCG(seed, seed^rngMixConst))
	return b
}
