package domain

import (
	"testing"
	"time"
)

func TestTieredWeightAndLargestRemainder(t *testing.T) {
	_, tiers, err := CanonicalTiers([]TierRaw{
		{Left: 0, Right: 300, Multiplier: 1},
		{Left: 300, Right: nil, Multiplier: 0.9},
	})
	if err != nil {
		t.Fatalf("CanonicalTiers error: %v", err)
	}
	// $500 actual: first $300 * 1.0 + next $200 * 0.9 = $480 = 480_000_000_000 nanoUSD
	w := TieredWeight(500_000_000_000, tiers)
	if w != 480_000_000_000 {
		t.Fatalf("expected 480B nanoUSD, got %d", w)
	}

	alloc := LargestRemainder(1000, map[int64]int64{1: 1, 2: 1, 3: 1})
	if alloc[1]+alloc[2]+alloc[3] != 1000 {
		t.Fatalf("sum mismatch: %v", alloc)
	}
	if alloc[1] != 334 || alloc[2] != 333 || alloc[3] != 333 {
		t.Fatalf("unexpected largest remainder split: %v", alloc)
	}
}

func TestProrateSubscriptionCost(t *testing.T) {
	// Half a 10-day period => half cost.
	end := int64(10 * 86400_000)
	got, err := ProrateSubscriptionCost("one_time", 1000, 0, &end, "", 1, 0, 5*86400_000, time.UTC)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != 500 {
		t.Fatalf("expected 500, got %d", got)
	}
}

func TestRateEventWithContextAndTiers(t *testing.T) {
	thresh := int64(200_000)
	rule := &ModelPriceRule{
		Model:                   "claude-sonnet-4",
		InputNanoPerToken:       3_000,  // $3 / 1M = 3000 nano/token
		OutputNanoPerToken:      15_000, // $15 / 1M = 15000 nano/token
		CacheReadNanoPerToken:   300,    // $0.30 / 1M = 300 nano/token
		LongThresholdTokens:     &thresh,
		LongInputMultiplierPPM:  2_000_000,
		LongOutputMultiplierPPM: 1_500_000,
		InputConfigured:         true,
		OutputConfigured:        true,
		CacheReadConfigured:     true,
		CacheCreationConfigured: false,
	}
	// 100k input (including 50k cached read => 50k uncached input), 10k output.
	cost, longCtx := RateEvent(rule, EventTokens{
		InputTokens:     100_000,
		OutputTokens:    10_000,
		ReasoningTokens: 2_000,
		CacheReadTokens: 50_000,
	}, "default")
	if longCtx {
		t.Fatalf("expected non-long-context")
	}
	// uncached input: 50_000 * 3000 = 150_000_000 nano
	// cache read:     50_000 * 300  = 15_000_000 nano
	// output:         10_000 * 15000 = 150_000_000 nano
	// total = 315_000_000 nano
	if cost != 315_000_000 {
		t.Fatalf("expected 315000000, got %d", cost)
	}

	// Long context (>200k total input): 250k input (0 cached), 10k output -> doubled input & 1.5x output.
	costLC, isLC := RateEvent(rule, EventTokens{
		InputTokens:  250_000,
		OutputTokens: 10_000,
	}, "default")
	if !isLC {
		t.Fatalf("expected long context applied")
	}
	wantLC := int64(250_000*6_000 + 10_000*22_500)
	if costLC != wantLC {
		t.Fatalf("expected %d, got %d", wantLC, costLC)
	}
}

func TestRateEventWithModelMultiplier(t *testing.T) {
	m3 := int64(3_000_000)
	rule := &ModelPriceRule{
		Model:              "gpt-6.3-astra",
		InputNanoPerToken:  2_000,
		OutputNanoPerToken: 10_000,
		MultiplierPPM:      &m3,
	}
	cost, _ := RateEvent(rule, EventTokens{InputTokens: 1_000, OutputTokens: 500}, "default")
	// base = 1000*2000 + 500*10000 = 7_000_000; 3x = 21_000_000
	if cost != 21_000_000 {
		t.Fatalf("expected 21000000, got %d", cost)
	}
	mZero := int64(0)
	rule.MultiplierPPM = &mZero
	costZero, _ := RateEvent(rule, EventTokens{InputTokens: 1_000, OutputTokens: 500}, "default")
	if costZero != 0 {
		t.Fatalf("expected 0, got %d", costZero)
	}
}
