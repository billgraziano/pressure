package main

import (
	"math"
	"sort"
	"time"
)

// DayRange is the high and low pressure for one local calendar day.
type DayRange struct {
	Date  string  `json:"date"` // YYYY-MM-DD
	High  float64 `json:"high"`
	Low   float64 `json:"low"`
	Hours int     `json:"hours"`
}

// dailyRanges groups readings by local calendar day. Days with fewer than
// minHours readings are dropped so partial days don't skew the statistics.
func dailyRanges(rs []Reading, minHours int) []DayRange {
	byDay := map[string]*DayRange{}
	for _, r := range rs {
		d := r.Time.Format("2006-01-02")
		dr, ok := byDay[d]
		if !ok {
			dr = &DayRange{Date: d, High: math.Inf(-1), Low: math.Inf(1)}
			byDay[d] = dr
		}
		dr.High = math.Max(dr.High, r.HPa)
		dr.Low = math.Min(dr.Low, r.HPa)
		dr.Hours++
	}
	out := make([]DayRange, 0, len(byDay))
	for _, dr := range byDay {
		if dr.Hours >= minHours {
			out = append(out, *dr)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Date < out[j].Date })
	return out
}

// percentile returns the p-th percentile (0-100) of vals using linear
// interpolation between closest ranks. It returns NaN for empty input.
func percentile(vals []float64, p float64) float64 {
	if len(vals) == 0 {
		return math.NaN()
	}
	s := append([]float64(nil), vals...)
	sort.Float64s(s)
	if p <= 0 {
		return s[0]
	}
	if p >= 100 {
		return s[len(s)-1]
	}
	rank := p / 100 * float64(len(s)-1)
	lo := int(math.Floor(rank))
	frac := rank - float64(lo)
	if lo+1 >= len(s) {
		return s[lo]
	}
	return s[lo] + frac*(s[lo+1]-s[lo])
}

// linePercentile sets where the "unusual" lines are drawn: highs and rises
// above this percentile, and lows and falls below 100 minus it.
const linePercentile = 95

// Thresholds are the historical percentile lines drawn on the chart.
type Thresholds struct {
	Pct  float64 `json:"pct"`  // upper percentile used for every line, e.g. 95 (the lower one is 100-Pct)
	High float64 `json:"high"` // Pct percentile of daily highs: only (100-Pct)% of days peak above this
	Low  float64 `json:"low"`  // (100-Pct) percentile of daily lows: only (100-Pct)% of days bottom out below this
	Days int     `json:"days"`
	From string  `json:"from"`
	To   string  `json:"to"`

	// 24-hour change percentiles, over every hourly reading in the history.
	Rise    float64 `json:"rise"`    // only (100-Pct)% of 24-hour changes rise more than this
	Fall    float64 `json:"fall"`    // only (100-Pct)% of 24-hour changes fall more than this (negative)
	Changes int     `json:"changes"` // number of 24-hour changes the percentiles are based on
}

// Change is the difference between a reading and the one 24 hours earlier.
type Change struct {
	Time  time.Time
	Delta float64 // hPa; positive = rising
}

// changes24 returns, for each reading that has a reading exactly 24 hours
// earlier, the change in pressure over those 24 hours.
func changes24(rs []Reading) []Change {
	byTime := make(map[int64]float64, len(rs))
	for _, r := range rs {
		byTime[r.Time.Unix()] = r.HPa
	}
	out := make([]Change, 0, len(rs))
	for _, r := range rs {
		if prev, ok := byTime[r.Time.Add(-24*time.Hour).Unix()]; ok {
			out = append(out, Change{Time: r.Time, Delta: r.HPa - prev})
		}
	}
	return out
}

// BigChange is one of the largest 24-hour changes.
type BigChange struct {
	Date   string  `json:"date"`   // YYYY-MM-DD
	Time   string  `json:"time"`   // local time of the reading, YYYY-MM-DDTHH:MM
	Change float64 `json:"change"` // hPa; positive = rising
}

// biggestChanges returns the n largest 24-hour changes (rises or falls, by
// size). A weather system moves the 24-hour change for many hours in a row,
// so a change within 24 hours of one already picked is skipped: each row is
// a separate event. The result is largest first.
func biggestChanges(changes []Change, n int) []BigChange {
	cs := append([]Change(nil), changes...)
	sort.SliceStable(cs, func(i, j int) bool { return math.Abs(cs[i].Delta) > math.Abs(cs[j].Delta) })
	var picked []Change
	for _, c := range cs {
		if len(picked) == n {
			break
		}
		near := false
		for _, p := range picked {
			if d := c.Time.Sub(p.Time); d < 24*time.Hour && d > -24*time.Hour {
				near = true
				break
			}
		}
		if !near {
			picked = append(picked, c)
		}
	}
	out := make([]BigChange, len(picked))
	for i, c := range picked {
		out[i] = BigChange{Date: c.Time.Format("2006-01-02"), Time: c.Time.Format("2006-01-02T15:04"), Change: c.Delta}
	}
	return out
}

func computeThresholds(days []DayRange, changes []Change) Thresholds {
	highs := make([]float64, len(days))
	lows := make([]float64, len(days))
	for i, d := range days {
		highs[i] = d.High
		lows[i] = d.Low
	}
	t := Thresholds{
		Pct:  linePercentile,
		High: percentile(highs, linePercentile),
		Low:  percentile(lows, 100-linePercentile),
		Days: len(days),
	}
	deltas := make([]float64, len(changes))
	for i, c := range changes {
		deltas[i] = c.Delta
	}
	t.Rise = percentile(deltas, linePercentile)
	t.Fall = percentile(deltas, 100-linePercentile)
	t.Changes = len(deltas)
	if len(days) > 0 {
		t.From = days[0].Date
		t.To = days[len(days)-1].Date
	}
	return t
}

// trend compares the latest reading with the one ~3 hours earlier, the
// standard window meteorologists use for pressure tendency.
func trend(rs []Reading) (change float64, label string) {
	if len(rs) < 2 {
		return 0, "unknown"
	}
	last := rs[len(rs)-1]
	target := last.Time.Add(-3 * time.Hour)
	prev := rs[0]
	for _, r := range rs {
		if r.Time.After(target) {
			break
		}
		prev = r
	}
	change = last.HPa - prev.HPa
	switch {
	case change >= 1:
		label = "rising"
	case change <= -1:
		label = "falling"
	default:
		label = "steady"
	}
	return change, label
}
