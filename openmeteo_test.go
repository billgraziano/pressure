package main

import (
	"testing"
	"time"
)

func TestChunkRanges(t *testing.T) {
	d := func(s string) time.Time { v, _ := time.Parse("2006-01-02", s); return v }
	got := chunkRanges(d("2024-01-01"), d("2024-01-10"), 4)
	want := [][2]string{{"2024-01-01", "2024-01-04"}, {"2024-01-05", "2024-01-08"}, {"2024-01-09", "2024-01-10"}}
	if len(got) != len(want) {
		t.Fatalf("got %d chunks, want %d", len(got), len(want))
	}
	for i, r := range got {
		if r[0].Format("2006-01-02") != want[i][0] || r[1].Format("2006-01-02") != want[i][1] {
			t.Errorf("chunk %d = %s..%s, want %s..%s", i, r[0].Format("2006-01-02"), r[1].Format("2006-01-02"), want[i][0], want[i][1])
		}
	}
	// 730 days in 90-day pieces -> 9 requests
	end := d("2026-11-29")
	if n := len(chunkRanges(end.AddDate(0, 0, -729), end, historyChunkDays)); n != 9 {
		t.Errorf("730 days -> %d chunks, want 9", n)
	}
}

func TestRetryDelay(t *testing.T) {
	cases := map[int]time.Duration{1: 30 * time.Second, 2: time.Minute, 3: 2 * time.Minute, 5: 10 * time.Minute, 50: 10 * time.Minute}
	for n, want := range cases {
		if got := retryDelay(n); got != want {
			t.Errorf("retryDelay(%d) = %s, want %s", n, got, want)
		}
	}
}
