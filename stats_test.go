package main

import (
	"math"
	"testing"
	"time"
)

func TestPercentile(t *testing.T) {
	vals := []float64{5, 1, 4, 2, 3} // sorted: 1..5
	cases := map[float64]float64{0: 1, 50: 3, 90: 4.6, 10: 1.4, 100: 5}
	for p, want := range cases {
		if got := percentile(vals, p); math.Abs(got-want) > 1e-9 {
			t.Errorf("percentile(%v) = %v, want %v", p, got, want)
		}
	}
	if !math.IsNaN(percentile(nil, 50)) {
		t.Error("expected NaN for empty input")
	}
}

func TestDailyRangesAndTrend(t *testing.T) {
	loc := time.UTC
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, loc)
	var rs []Reading
	for h := 0; h < 30; h++ { // 24 hours of day 1, 6 hours of day 2
		rs = append(rs, Reading{Time: base.Add(time.Duration(h) * time.Hour), HPa: 1000 + float64(h)})
	}
	days := dailyRanges(rs, 20)
	if len(days) != 1 {
		t.Fatalf("got %d days, want 1 (partial day dropped)", len(days))
	}
	if days[0].High != 1023 || days[0].Low != 1000 {
		t.Errorf("got %+v", days[0])
	}
	cs := changes24(rs)
	if len(cs) != 6 || cs[0].Delta != 24 {
		t.Errorf("changes24 = %d changes (first %+v), want 6 with delta 24", len(cs), cs[0])
	}
	change, label := trend(rs)
	if change != 3 || label != "rising" {
		t.Errorf("trend = %v %q, want 3 rising", change, label)
	}
}

func TestBiggestChanges(t *testing.T) {
	at := func(s string) time.Time { v, _ := time.Parse("2006-01-02T15:04", s); return v }
	cs := []Change{
		{at("2026-11-01T03:00"), 5},
		{at("2026-11-01T09:00"), -12}, // 25 hours before the +14, so a separate event
		{at("2026-11-02T10:00"), 14},
		{at("2026-11-02T23:00"), 13}, // same event as the +14: skipped
		{at("2026-11-03T10:00"), -2},
		{at("2026-11-04T10:00"), 8},
		{at("2026-11-05T10:00"), -9},
		{at("2026-11-06T10:00"), 1},
	}
	got := biggestChanges(cs, 3)
	want := []BigChange{
		{"2026-11-02", "2026-11-02T10:00", 14},
		{"2026-11-01", "2026-11-01T09:00", -12},
		{"2026-11-05", "2026-11-05T10:00", -9},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d rows, want %d: %v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("row %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}
