package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"strings"
)

type ContextPrice struct {
	ServiceTier   string `json:"service_tier"`
	Threshold     int64  `json:"threshold_tokens"`
	Input         int64  `json:"input"`
	Output        int64  `json:"output"`
	CacheRead     int64  `json:"cache_read"`
	CacheCreation int64  `json:"cache_creation"`
}

type ModelPriceRule struct {
	PricingVersionID           int64
	Model                      string
	InputNanoPerToken          int64
	OutputNanoPerToken         int64
	CacheReadNanoPerToken      int64
	CacheCreationNanoPerToken  int64
	PriorityInputNano          *int64
	PriorityOutputNano         *int64
	PriorityCacheReadNano      *int64
	PriorityCacheCreationNano  *int64
	FlexInputNano              *int64
	FlexOutputNano             *int64
	FlexCacheReadNano          *int64
	FlexCacheCreationNano      *int64
	LongThresholdTokens        *int64
	LongInputMultiplierPPM     int64
	LongOutputMultiplierPPM    int64
	ContextTiersJSON           string
	InputConfigured            bool
	OutputConfigured           bool
	CacheReadConfigured        bool
	CacheCreationConfigured    bool
	RawJSON                    string
	ContextPrices              []ContextPrice
	MultiplierPPM              *int64
}

func NanoRateFromPerMillion(val string) (int64, error) {
	return ParseDecimalUnits(val, 3, false, RatZero(), nil)
}

func NormalizeContextPrices(prices []ContextPrice) ([]ContextPrice, error) {
	seen := make(map[string]bool)
	out := make([]ContextPrice, 0, len(prices))
	for _, p := range prices {
		if p.Threshold <= 0 {
			return nil, errors.New("context threshold must be a positive integer")
		}
		tier := p.ServiceTier
		if tier == "" {
			tier = "default"
		}
		if tier != "default" && tier != "priority" && tier != "flex" {
			return nil, errors.New("unsupported context service tier")
		}
		key := fmt.Sprintf("%s:%d", tier, p.Threshold)
		if seen[key] {
			return nil, errors.New("duplicate context threshold for service tier")
		}
		seen[key] = true
		if p.Input < 0 || p.Output < 0 || p.CacheRead < 0 || p.CacheCreation < 0 {
			return nil, errors.New("context prices must be non-negative integers")
		}
		out = append(out, ContextPrice{
			ServiceTier:   tier,
			Threshold:     p.Threshold,
			Input:         p.Input,
			Output:        p.Output,
			CacheRead:     p.CacheRead,
			CacheCreation: p.CacheCreation,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ServiceTier != out[j].ServiceTier {
			return out[i].ServiceTier < out[j].ServiceTier
		}
		return out[i].Threshold < out[j].Threshold
	})
	return out, nil
}

func ContextPricesForRule(rule *ModelPriceRule) []ContextPrice {
	if rule.ContextPrices != nil {
		return rule.ContextPrices
	}
	if rule.ContextTiersJSON != "" && rule.ContextTiersJSON != "[]" {
		var parsed []ContextPrice
		if err := json.Unmarshal([]byte(rule.ContextTiersJSON), &parsed); err == nil {
			rule.ContextPrices = parsed
			return parsed
		}
	}
	if rule.LongThresholdTokens == nil {
		rule.ContextPrices = []ContextPrice{}
		return rule.ContextPrices
	}
	thresh := *rule.LongThresholdTokens
	result := make([]ContextPrice, 0, 3)
	for _, tier := range []string{"default", "priority", "flex"} {
		inRate := rule.InputNanoPerToken
		outRate := rule.OutputNanoPerToken
		crRate := rule.CacheReadNanoPerToken
		ccRate := rule.CacheCreationNanoPerToken
		if tier == "priority" {
			if rule.PriorityInputNano != nil {
				inRate = *rule.PriorityInputNano
			}
			if rule.PriorityOutputNano != nil {
				outRate = *rule.PriorityOutputNano
			}
			if rule.PriorityCacheReadNano != nil {
				crRate = *rule.PriorityCacheReadNano
			}
			if rule.PriorityCacheCreationNano != nil {
				ccRate = *rule.PriorityCacheCreationNano
			}
		} else if tier == "flex" {
			if rule.FlexInputNano != nil {
				inRate = *rule.FlexInputNano
			}
			if rule.FlexOutputNano != nil {
				outRate = *rule.FlexOutputNano
			}
			if rule.FlexCacheReadNano != nil {
				crRate = *rule.FlexCacheReadNano
			}
			if rule.FlexCacheCreationNano != nil {
				ccRate = *rule.FlexCacheCreationNano
			}
		}
		scale := func(rate, mult int64) int64 {
			return (rate*mult + 500_000) / 1_000_000
		}
		result = append(result, ContextPrice{
			ServiceTier:   tier,
			Threshold:     thresh,
			Input:         scale(inRate, rule.LongInputMultiplierPPM),
			Output:        scale(outRate, rule.LongOutputMultiplierPPM),
			CacheRead:     scale(crRate, rule.LongInputMultiplierPPM),
			CacheCreation: scale(ccRate, rule.LongInputMultiplierPPM),
		})
	}
	rule.ContextPrices = result
	return result
}

func SelectContextPrice(rule *ModelPriceRule, inputTokens int64, tier string) *ContextPrice {
	if tier == "fast" {
		tier = "priority"
	}
	if tier != "priority" && tier != "flex" {
		tier = "default"
	}
	prices := ContextPricesForRule(rule)
	if tier != "default" {
		hasTierInCtx := false
		for _, p := range prices {
			if p.ServiceTier == tier {
				hasTierInCtx = true
				break
			}
		}
		hasTierScalar := false
		if tier == "priority" {
			hasTierScalar = rule.PriorityInputNano != nil || rule.PriorityOutputNano != nil ||
				rule.PriorityCacheReadNano != nil || rule.PriorityCacheCreationNano != nil
		} else if tier == "flex" {
			hasTierScalar = rule.FlexInputNano != nil || rule.FlexOutputNano != nil ||
				rule.FlexCacheReadNano != nil || rule.FlexCacheCreationNano != nil
		}
		if !hasTierInCtx && !hasTierScalar {
			tier = "default"
		}
	}
	var best *ContextPrice
	for i := range prices {
		p := &prices[i]
		if p.ServiceTier == tier && inputTokens > p.Threshold {
			if best == nil || p.Threshold > best.Threshold {
				best = p
			}
		}
	}
	return best
}

type EventTokens struct {
	InputTokens         int64
	OutputTokens        int64
	ReasoningTokens     int64
	CachedTokens        int64
	CacheTokens         int64
	CacheReadTokens     int64
	CacheCreationTokens int64
	TotalTokens         int64
}

func CompatibleCachedTokens(t EventTokens) int64 {
	cached := t.CachedTokens
	if t.CacheTokens > cached {
		cached = t.CacheTokens
	}
	rem := cached - t.CacheReadTokens - t.CacheCreationTokens
	if rem < 0 {
		return 0
	}
	return rem
}

func EffectiveCacheReadTokens(t EventTokens) int64 {
	return CompatibleCachedTokens(t) + t.CacheReadTokens
}

func BillingServiceTier(requestTier, responseTier, legacyTier string) string {
	req := strings.ToLower(strings.TrimSpace(requestTier))
	if req == "priority" {
		return "priority"
	}
	for _, v := range []string{responseTier, legacyTier} {
		n := strings.ToLower(strings.TrimSpace(v))
		if n != "" {
			return n
		}
	}
	return "default"
}

func RateEvent(rule *ModelPriceRule, t EventTokens, tier string) (costNano int64, longContext bool) {
	inRate := rule.InputNanoPerToken
	outRate := rule.OutputNanoPerToken
	crRate := rule.CacheReadNanoPerToken
	ccRate := rule.CacheCreationNanoPerToken

	if tier == "priority" || tier == "fast" {
		if rule.PriorityInputNano != nil {
			inRate = *rule.PriorityInputNano
		}
		if rule.PriorityOutputNano != nil {
			outRate = *rule.PriorityOutputNano
		}
		if rule.PriorityCacheReadNano != nil {
			crRate = *rule.PriorityCacheReadNano
		}
		if rule.PriorityCacheCreationNano != nil {
			ccRate = *rule.PriorityCacheCreationNano
		}
	} else if tier == "flex" {
		if rule.FlexInputNano != nil {
			inRate = *rule.FlexInputNano
		}
		if rule.FlexOutputNano != nil {
			outRate = *rule.FlexOutputNano
		}
		if rule.FlexCacheReadNano != nil {
			crRate = *rule.FlexCacheReadNano
		}
		if rule.FlexCacheCreationNano != nil {
			ccRate = *rule.FlexCacheCreationNano
		}
	}

	ctxPrice := SelectContextPrice(rule, t.InputTokens, tier)
	if ctxPrice != nil {
		longContext = true
		inRate = ctxPrice.Input
		outRate = ctxPrice.Output
		crRate = ctxPrice.CacheRead
		ccRate = ctxPrice.CacheCreation
	}

	readTokens := EffectiveCacheReadTokens(t)
	uncached := t.InputTokens - readTokens - t.CacheCreationTokens
	if uncached < 0 {
		uncached = 0
	}

	// Token * rate can fit in int64 up to ~9e18, use big.Int for guaranteed safety
	total := new(big.Int)
	addTerm := func(count, rate int64) {
		if count > 0 && rate > 0 {
			total.Add(total, new(big.Int).Mul(big.NewInt(count), big.NewInt(rate)))
		}
	}
	addTerm(uncached, inRate)
	addTerm(readTokens, crRate)
	addTerm(t.CacheCreationTokens, ccRate)
	addTerm(t.OutputTokens, outRate)
	if rule.MultiplierPPM != nil {
		mult := *rule.MultiplierPPM
		if mult <= 0 {
			return 0, longContext
		}
		if mult != 1_000_000 {
			total.Mul(total, big.NewInt(mult))
			total.Add(total, big.NewInt(500_000))
			total.Div(total, big.NewInt(1_000_000))
		}
	}
	return total.Int64(), longContext
}

// ParseCPAMPContextRules mirrors Python context_prices.cpamp_rules for models.dev raw_json.
func ParseCPAMPContextRules(source string, rawJSON string, baseInput, baseOutput, baseCR, baseCC int64, rule *ModelPriceRule) error {
	rule.LongThresholdTokens = nil
	rule.LongInputMultiplierPPM = 1_000_000
	rule.LongOutputMultiplierPPM = 1_000_000
	rule.ContextTiersJSON = "[]"
	if source != "models.dev" || strings.TrimSpace(rawJSON) == "" {
		return nil
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(rawJSON), &raw); err != nil {
		return err
	}
	base := map[string]int64{
		"input":          baseInput,
		"output":         baseOutput,
		"cache_read":     baseCR,
		"cache_creation": baseCC,
	}
	var contexts []ContextPrice

	parseCtx := func(cost map[string]any, serviceTier string, baseline map[string]int64) error {
		if cost == nil {
			return nil
		}
		tiersRaw, _ := cost["tiers"].([]any)
		if _, hasOver200k := cost["context_over_200k"]; hasOver200k && len(tiersRaw) == 0 {
			return errors.New("context prices have no explicit context threshold")
		}
		for _, itemAny := range tiersRaw {
			item, ok := itemAny.(map[string]any)
			if !ok {
				continue
			}
			desc, _ := item["tier"].(map[string]any)
			if fmt.Sprint(desc["type"]) != "context" {
				return errors.New("unsupported pricing tier type")
			}
			sizeVal, _ := anyToDecimalStr(desc["size"])
			thresh, err := ParseDecimalUnits(sizeVal, 0, true, RatInt(1), nil)
			if err != nil {
				return err
			}
			rates := map[string]int64{
				"input":          baseline["input"],
				"output":         baseline["output"],
				"cache_read":     baseline["cache_read"],
				"cache_creation": baseline["cache_creation"],
			}
			for field, upstream := range map[string]string{
				"input": "input", "output": "output", "cache_read": "cache_read", "cache_creation": "cache_write",
			} {
				if v, ok := item[upstream]; ok && v != nil {
					vs, _ := anyToDecimalStr(v)
					nr, err := NanoRateFromPerMillion(vs)
					if err != nil {
						return err
					}
					rates[field] = nr
				}
			}
			contexts = append(contexts, ContextPrice{
				ServiceTier:   serviceTier,
				Threshold:     thresh,
				Input:         rates["input"],
				Output:        rates["output"],
				CacheRead:     rates["cache_read"],
				CacheCreation: rates["cache_creation"],
			})
		}
		return nil
	}

	if cost, ok := raw["cost"].(map[string]any); ok {
		if err := parseCtx(cost, "default", base); err != nil {
			return err
		}
	}
	seenTiers := make(map[string]bool)
	if exp, ok := raw["experimental"].(map[string]any); ok {
		if modes, ok := exp["modes"].(map[string]any); ok {
			for modeName, modeAny := range modes {
				mode, ok := modeAny.(map[string]any)
				if !ok {
					continue
				}
				var tier string
				if prov, ok := mode["provider"].(map[string]any); ok {
					if body, ok := prov["body"].(map[string]any); ok {
						if st, ok := body["service_tier"].(string); ok {
							tier = st
						}
					}
				}
				if tier == "" && modeName == "fast" {
					tier = "priority"
				}
				costMap, hasCost := mode["cost"].(map[string]any)
				if (tier != "priority" && tier != "flex") || !hasCost {
					continue
				}
				if seenTiers[tier] {
					return fmt.Errorf("multiple prices for service tier %s", tier)
				}
				seenTiers[tier] = true
				rates := map[string]int64{
					"input":          base["input"],
					"output":         base["output"],
					"cache_read":     base["cache_read"],
					"cache_creation": base["cache_creation"],
				}
				for field, upstream := range map[string]string{
					"input": "input", "output": "output", "cache_read": "cache_read", "cache_creation": "cache_write",
				} {
					if v, ok := costMap[upstream]; ok && v != nil {
						vs, _ := anyToDecimalStr(v)
						nr, err := NanoRateFromPerMillion(vs)
						if err != nil {
							return err
						}
						rates[field] = nr
						val := nr
						switch tier + ":" + field {
						case "priority:input":
							rule.PriorityInputNano = &val
						case "priority:output":
							rule.PriorityOutputNano = &val
						case "priority:cache_read":
							rule.PriorityCacheReadNano = &val
						case "priority:cache_creation":
							rule.PriorityCacheCreationNano = &val
						case "flex:input":
							rule.FlexInputNano = &val
						case "flex:output":
							rule.FlexOutputNano = &val
						case "flex:cache_read":
							rule.FlexCacheReadNano = &val
						case "flex:cache_creation":
							rule.FlexCacheCreationNano = &val
						}
					}
				}
				if err := parseCtx(costMap, tier, rates); err != nil {
					return err
				}
			}
		}
	}
	norm, err := NormalizeContextPrices(contexts)
	if err != nil {
		return err
	}
	encoded, err := json.Marshal(norm)
	if err != nil {
		return err
	}
	rule.ContextTiersJSON = string(encoded)
	rule.ContextPrices = norm
	return nil
}
