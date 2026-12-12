package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"strconv"
	"strings"
	"time"
)

const NanoUSD int64 = 1_000_000_000

var DefaultTiers = []TierSpec{
	{Left: "0", Right: ptrStr("300"), Multiplier: "1"},
	{Left: "300", Right: ptrStr("800"), Multiplier: "0.9"},
	{Left: "800", Right: ptrStr("1400"), Multiplier: "0.8"},
	{Left: "1400", Right: ptrStr("2000"), Multiplier: "0.7"},
	{Left: "2000", Right: nil, Multiplier: "0.6"},
}

func ptrStr(s string) *string { return &s }

type DecimalInputError struct {
	Kind string // "format", "range", "precision"
}

func (e *DecimalInputError) Error() string {
	switch e.Kind {
	case "format":
		return "invalid number"
	case "range":
		return "number is not finite or out of range"
	case "precision":
		return "too many decimal places"
	default:
		return "invalid decimal"
	}
}

// ParseDecimalUnits parses a decimal string into an integer count of 10^-places units,
// rounding half-up unless exact=true.
func ParseDecimalUnits(value string, places int, exact bool, minVal, maxVal *big.Rat) (int64, error) {
	s := strings.TrimSpace(value)
	if s == "" || strings.ContainsAny(s, " \t\r\n") {
		return 0, &DecimalInputError{Kind: "format"}
	}
	lower := strings.ToLower(s)
	if lower == "nan" || lower == "inf" || lower == "+inf" || lower == "-inf" || lower == "infinity" {
		return 0, &DecimalInputError{Kind: "range"}
	}
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		return 0, &DecimalInputError{Kind: "format"}
	}
	if minVal != nil && r.Cmp(minVal) < 0 {
		return 0, &DecimalInputError{Kind: "range"}
	}
	if maxVal != nil && r.Cmp(maxVal) > 0 {
		return 0, &DecimalInputError{Kind: "range"}
	}
	scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(places)), nil)
	scaled := new(big.Rat).Mul(r, new(big.Rat).SetInt(scale))
	if exact && !scaled.IsInt() {
		return 0, &DecimalInputError{Kind: "precision"}
	}
	rounded := roundHalfUpRat(scaled)
	if !rounded.IsInt64() {
		return 0, &DecimalInputError{Kind: "range"}
	}
	return rounded.Int64(), nil
}

// roundHalfUpRat rounds a rational number using ROUND_HALF_UP (away from zero on .5 ties).
func roundHalfUpRat(r *big.Rat) *big.Int {
	sign := r.Sign()
	if sign == 0 {
		return big.NewInt(0)
	}
	abs := new(big.Rat).Abs(r)
	num := abs.Num()
	den := abs.Denom()
	q, rem := new(big.Int).QuoRem(num, den, new(big.Int))
	// Round up if 2*rem >= den
	twiceRem := new(big.Int).Lsh(rem, 1)
	if twiceRem.Cmp(den) >= 0 {
		q.Add(q, big.NewInt(1))
	}
	if sign < 0 {
		q.Neg(q)
	}
	return q
}

func RatZero() *big.Rat { return big.NewRat(0, 1) }

func RatInt(v int64) *big.Rat { return big.NewRat(v, 1) }

type TierSpec struct {
	Left       jsonNumberOrStr `json:"left"`
	Right      *string         `json:"right"`
	Multiplier jsonNumberOrStr `json:"multiplier"`
}

// TierRaw accepts both JSON numbers (0, 300, 0.9) and strings ("0", "300", "0.9") like Python's JSON.
type jsonNumberOrStr = string

type TierRaw struct {
	Left       any `json:"left"`
	Right      any `json:"right"`
	Multiplier any `json:"multiplier"`
}

type Tier struct {
	LeftNano      int64
	RightNano     *int64
	MultiplierPPM int64
}

func anyToDecimalStr(v any) (string, bool) {
	switch x := v.(type) {
	case nil:
		return "", false
	case string:
		s := strings.TrimSpace(x)
		return s, s != ""
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64), true
	case int64:
		return strconv.FormatInt(x, 10), true
	case int:
		return strconv.Itoa(x), true
	case json.Number:
		return x.String(), x.String() != ""
	default:
		s := strings.TrimSpace(fmt.Sprintf("%v", v))
		return s, s != "" && s != "<nil>"
	}
}

func normalizeDecimalText(s string) (string, error) {
	r, ok := new(big.Rat).SetString(strings.TrimSpace(s))
	if !ok {
		return "", errors.New("invalid decimal")
	}
	// Format cleanly up to 9 decimals trimming trailing zeroes
	if r.IsInt() {
		return r.Num().String(), nil
	}
	// Check exact decimal representation via float/fixed string up to 12 places
	f, _ := r.Float64()
	_ = f
	// Exact base-10 conversion for rationals with denominator 2^a * 5^b
	str := r.FloatString(12)
	str = strings.TrimRight(str, "0")
	str = strings.TrimRight(str, ".")
	if str == "-0" || str == "" {
		return "0", nil
	}
	return str, nil
}

func CanonicalTiersFromJSON(rawJSON string) ([]TierSpec, []Tier, error) {
	var rawItems []TierRaw
	dec := json.NewDecoder(strings.NewReader(rawJSON))
	dec.UseNumber()
	if err := dec.Decode(&rawItems); err != nil {
		return nil, nil, err
	}
	return CanonicalTiers(rawItems)
}

func CanonicalTiers(items []TierRaw) ([]TierSpec, []Tier, error) {
	if len(items) == 0 {
		return nil, nil, errors.New("tiers must not be empty")
	}
	specs := make([]TierSpec, 0, len(items))
	tiers := make([]Tier, 0, len(items))
	expectedLeft := big.NewRat(0, 1)

	for idx, item := range items {
		leftStr, ok := anyToDecimalStr(item.Left)
		if !ok {
			return nil, nil, errors.New("missing left boundary")
		}
		leftRat, ok := new(big.Rat).SetString(leftStr)
		if !ok || leftRat.Cmp(expectedLeft) != 0 {
			return nil, nil, errors.New("tiers must be continuous starting at 0")
		}
		multStr, ok := anyToDecimalStr(item.Multiplier)
		if !ok {
			return nil, nil, errors.New("missing multiplier")
		}
		multRat, ok := new(big.Rat).SetString(multStr)
		if !ok || multRat.Sign() < 0 {
			return nil, nil, errors.New("multiplier must be non-negative")
		}
		leftNano, err := ParseDecimalUnits(leftStr, 9, false, RatZero(), nil)
		if err != nil {
			return nil, nil, err
		}
		multPPM, err := ParseDecimalUnits(multStr, 6, false, RatZero(), nil)
		if err != nil {
			return nil, nil, err
		}
		leftCanon, _ := normalizeDecimalText(leftStr)
		multCanon, _ := normalizeDecimalText(multStr)

		var rightNano *int64
		var rightCanon *string
		if rightStr, hasRight := anyToDecimalStr(item.Right); hasRight {
			rightRat, ok := new(big.Rat).SetString(rightStr)
			if !ok || rightRat.Cmp(leftRat) <= 0 {
				return nil, nil, errors.New("tier right boundary must exceed left boundary")
			}
			rn, err := ParseDecimalUnits(rightStr, 9, false, RatZero(), nil)
			if err != nil {
				return nil, nil, err
			}
			rc, _ := normalizeDecimalText(rightStr)
			rightNano = &rn
			rightCanon = &rc
			expectedLeft = rightRat
		} else {
			if idx != len(items)-1 {
				return nil, nil, errors.New("only the last tier may be open ended")
			}
		}

		specs = append(specs, TierSpec{Left: leftCanon, Right: rightCanon, Multiplier: multCanon})
		tiers = append(tiers, Tier{LeftNano: leftNano, RightNano: rightNano, MultiplierPPM: multPPM})
		if rightNano == nil {
			break
		}
	}
	if len(tiers) == 0 || tiers[len(tiers)-1].RightNano != nil {
		return nil, nil, errors.New("last tier must be open ended")
	}
	return specs, tiers, nil
}

// TieredWeight matches Python domain.tiered_weight exactly using arbitrary precision for segment * multiplier_ppm.
func TieredWeight(actualNano int64, tiers []Tier) int64 {
	if actualNano <= 0 {
		return 0
	}
	var result int64
	half := big.NewInt(500_000)
	million := big.NewInt(1_000_000)
	for _, tier := range tiers {
		upper := actualNano
		if tier.RightNano != nil {
			upper = *tier.RightNano
		}
		bound := actualNano
		if upper < bound {
			bound = upper
		}
		segment := bound - tier.LeftNano
		if segment < 0 {
			segment = 0
		}
		if segment > 0 && tier.MultiplierPPM > 0 {
			prod := new(big.Int).Mul(big.NewInt(segment), big.NewInt(tier.MultiplierPPM))
			prod.Add(prod, half)
			prod.Div(prod, million)
			result += prod.Int64()
		}
		if tier.RightNano == nil || actualNano <= upper {
			break
		}
	}
	return result
}

// LargestRemainder matches Python domain.largest_remainder exactly, breaking remainder ties by smaller key.
func LargestRemainder(totalCents int64, weights map[int64]int64) map[int64]int64 {
	out := make(map[int64]int64, len(weights))
	totalWeight := new(big.Int)
	var posKeys []int64
	for k, w := range weights {
		out[k] = 0
		if w > 0 {
			posKeys = append(posKeys, k)
			totalWeight.Add(totalWeight, big.NewInt(w))
		}
	}
	if totalCents == 0 || len(posKeys) == 0 {
		return out
	}
	sort.Slice(posKeys, func(i, j int) bool { return posKeys[i] < posKeys[j] })

	var sign int64 = 1
	absCents := totalCents
	if totalCents < 0 {
		sign = -1
		absCents = -totalCents
	}
	centsBig := big.NewInt(absCents)

	type remEntry struct {
		key int64
		rem *big.Int
	}
	remainders := make([]remEntry, 0, len(posKeys))
	base := make(map[int64]int64, len(posKeys))
	var sumBase int64

	for _, k := range posKeys {
		numerator := new(big.Int).Mul(centsBig, big.NewInt(weights[k]))
		q, rem := new(big.Int).QuoRem(numerator, totalWeight, new(big.Int))
		base[k] = q.Int64()
		sumBase += base[k]
		remainders = append(remainders, remEntry{key: k, rem: rem})
	}
	missing := absCents - sumBase
	sort.Slice(remainders, func(i, j int) bool {
		cmp := remainders[i].rem.Cmp(remainders[j].rem)
		if cmp != 0 {
			return cmp > 0
		}
		return remainders[i].key < remainders[j].key
	})
	for i := int64(0); i < missing && i < int64(len(remainders)); i++ {
		base[remainders[i].key]++
	}
	for _, k := range posKeys {
		out[k] = sign * base[k]
	}
	return out
}

// MeteredAmountCents computes round_half_up((actual_nano_usd * multiplier_ppm * 100) / (1e9 * 1e6)).
func MeteredAmountCents(actualNanoUSD, multiplierPPM int64) int64 {
	if actualNanoUSD == 0 || multiplierPPM == 0 {
		return 0
	}
	denom := new(big.Int).Mul(big.NewInt(NanoUSD), big.NewInt(1_000_000))
	halfDenom := new(big.Int).Rsh(denom, 1)
	num := new(big.Int).Mul(big.NewInt(actualNanoUSD), big.NewInt(multiplierPPM))
	num.Mul(num, big.NewInt(100))
	num.Add(num, halfDenom)
	num.Div(num, denom)
	return num.Int64()
}

func addCommaGrouping(intPart string) string {
	n := len(intPart)
	if n <= 3 {
		return intPart
	}
	var b strings.Builder
	rem := n % 3
	if rem > 0 {
		b.WriteString(intPart[:rem])
	}
	for i := rem; i < n; i += 3 {
		if b.Len() > 0 {
			b.WriteByte(',')
		}
		b.WriteString(intPart[i : i+3])
	}
	return b.String()
}

func FormatFixed(value int64, decimals int, displayDecimals int) string {
	neg := value < 0
	abs := value
	if neg {
		abs = -value
	}
	// Scale if displayDecimals < decimals (not needed here since FormatUSDNano=9->4, FormatCents=2->2)
	scale := int64(1)
	for i := 0; i < decimals; i++ {
		scale *= 10
	}
	div := int64(1)
	for i := 0; i < decimals-displayDecimals; i++ {
		div *= 10
	}
	rounded := (abs + div/2) / div
	dispScale := scale / div
	intPart := rounded / dispScale
	fracPart := rounded % dispScale

	intStr := addCommaGrouping(strconv.FormatInt(intPart, 10))
	if neg && rounded > 0 {
		intStr = "-" + intStr
	}
	if displayDecimals == 0 {
		return intStr
	}
	return fmt.Sprintf("%s.%0*d", intStr, displayDecimals, fracPart)
}

func FormatUSDNano(value int64) string {
	return FormatFixed(value, 9, 4)
}

func FormatCents(value int64) string {
	return FormatFixed(value, 2, 2)
}

func FormatYuanPerUSD(amountCents, usageNanoUSD int64) *string {
	if usageNanoUSD == 0 {
		return nil
	}
	num := new(big.Int).Mul(big.NewInt(amountCents), big.NewInt(NanoUSD))
	den := new(big.Int).Mul(big.NewInt(usageNanoUSD), big.NewInt(100))
	r := new(big.Rat).SetFrac(num, den)
	s := r.FloatString(6)
	return &s
}

func FormatPlainDecimal(value int64, scale int) string {
	r := new(big.Rat).SetFrac(big.NewInt(value), new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(scale)), nil))
	s := r.FloatString(scale)
	if strings.Contains(s, ".") {
		s = strings.TrimRight(s, "0")
		s = strings.TrimRight(s, ".")
	}
	if s == "" || s == "-0" {
		return "0"
	}
	return s
}

func addCalendarMonths(t time.Time, months int) time.Time {
	year, month, day := t.Date()
	hour, min, sec := t.Clock()
	nsec := t.Nanosecond()
	loc := t.Location()

	monthIdx := int(month) - 1 + months
	newYear := year + monthIdx/12
	if monthIdx < 0 {
		newYear = year + (monthIdx-11)/12
	}
	newMonth := time.Month(((monthIdx%12)+12)%12 + 1)
	// Last day of newMonth in newYear: day 0 of next month
	maxDay := time.Date(newYear, newMonth+1, 0, 0, 0, 0, 0, loc).Day()
	if day > maxDay {
		day = maxDay
	}
	return time.Date(newYear, newMonth, day, hour, min, sec, nsec, loc)
}

func overlapMs(startA, endA, startB, endB int64) int64 {
	s := startA
	if startB > s {
		s = startB
	}
	e := endA
	if endB < e {
		e = endB
	}
	if e <= s {
		return 0
	}
	return e - s
}

func ProrateSubscriptionCost(
	mode string,
	periodCostCents int64,
	startMs int64,
	endMs *int64,
	recurringUnit string,
	recurringInterval int,
	cycleStartMs int64,
	cycleEndMs int64,
	loc *time.Location,
) (int64, error) {
	if periodCostCents < 0 {
		return 0, errors.New("subscription cost cannot be negative")
	}
	if cycleEndMs <= cycleStartMs || periodCostCents == 0 {
		return 0, nil
	}
	type intervalPeriod struct {
		start int64
		end   int64
	}
	var periods []intervalPeriod
	switch mode {
	case "one_time":
		if endMs == nil || *endMs <= startMs {
			return 0, errors.New("one-time subscription requires a valid end time")
		}
		periods = append(periods, intervalPeriod{startMs, *endMs})
	case "recurring":
		unit := recurringUnit
		if unit == "" {
			unit = "month"
		}
		interval := recurringInterval
		if interval == 0 {
			interval = 1
		}
		if (unit != "month" && unit != "day") || interval < 1 {
			return 0, errors.New("recurring subscription period is invalid")
		}
		start := time.UnixMilli(startMs).In(loc)
		var hardEnd *time.Time
		if endMs != nil {
			t := time.UnixMilli(*endMs).In(loc)
			hardEnd = &t
		}
		limit := time.UnixMilli(cycleEndMs).In(loc)
		found := false
		for index := 0; index <= 2400; index++ {
			var pStart, pEnd time.Time
			if unit == "month" {
				pStart = addCalendarMonths(start, index*interval)
				pEnd = addCalendarMonths(start, (index+1)*interval)
			} else {
				pStart = start.AddDate(0, 0, interval*index)
				pEnd = start.AddDate(0, 0, interval*(index+1))
			}
			if hardEnd != nil {
				if !pStart.Before(*hardEnd) {
					found = true
					break
				}
				if pEnd.After(*hardEnd) {
					pEnd = *hardEnd
				}
			}
			if !pStart.Before(limit) {
				found = true
				break
			}
			psMs := pStart.UnixMilli()
			peMs := pEnd.UnixMilli()
			if peMs > cycleStartMs {
				periods = append(periods, intervalPeriod{psMs, peMs})
			}
			if index == 2400 {
				return 0, errors.New("subscription period iteration exceeded limit")
			}
		}
		_ = found
	default:
		return 0, fmt.Errorf("unsupported subscription mode: %s", mode)
	}

	total := new(big.Rat)
	costRat := big.NewRat(periodCostCents, 1)
	for _, p := range periods {
		dur := p.end - p.start
		ov := overlapMs(p.start, p.end, cycleStartMs, cycleEndMs)
		if dur <= 0 || ov <= 0 {
			continue
		}
		frac := new(big.Rat).SetFrac(big.NewInt(ov), big.NewInt(dur))
		term := new(big.Rat).Mul(costRat, frac)
		total.Add(total, term)
	}
	return roundHalfUpRat(total).Int64(), nil
}
