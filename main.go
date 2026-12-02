package main

import (
	"context"
	"embed"
	"encoding/json"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"syscall"
	"time"
	_ "time/tzdata" // container images may not ship zoneinfo
)

//go:embed static
var staticFS embed.FS

// Config is read from environment variables so the location can change
// without a rebuild. Defaults are Kansas City, MO 64112 (Country Club Plaza).
type Config struct {
	Place       string
	Lat, Lon    float64
	TZ          string
	Loc         *time.Location
	HistoryDays int
	Port        string
	ArchiveURL  string // Open-Meteo endpoints; overridable for testing
	ForecastURL string
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envFloat(key string, def float64) float64 {
	if v, err := strconv.ParseFloat(os.Getenv(key), 64); err == nil {
		return v
	}
	return def
}

func loadConfig() Config {
	cfg := Config{
		Place:       env("PLACE", "Kansas City, MO 64112"),
		Lat:         envFloat("LATITUDE", 39.0390),
		Lon:         envFloat("LONGITUDE", -94.5920),
		TZ:          env("TIMEZONE", "America/Chicago"),
		HistoryDays: int(envFloat("HISTORY_DAYS", 730)),
		Port:        env("PORT", "8080"),
		ArchiveURL:  env("ARCHIVE_URL", defaultArchiveURL),
		ForecastURL: env("FORECAST_URL", defaultForecastURL),
	}
	loc, err := time.LoadLocation(cfg.TZ)
	if err != nil {
		log.Fatalf("bad TIMEZONE %q: %v", cfg.TZ, err)
	}
	cfg.Loc = loc
	return cfg
}

// Point is one hourly value sent to the browser.
type Point struct {
	T string   `json:"t"`           // local time, YYYY-MM-DDTHH:MM
	P float64  `json:"p"`           // hPa
	C *float64 `json:"c,omitempty"` // change from 24 hours earlier, hPa
}

// Snapshot is the JSON payload served at /api/pressure.
type Snapshot struct {
	Place        string      `json:"place"`
	Lat          float64     `json:"lat"`
	Lon          float64     `json:"lon"`
	Timezone     string      `json:"timezone"`
	Hourly       []Point     `json:"hourly"`       // observed, last 7 days
	Days         []DayRange  `json:"days"`         // observed daily high/low
	Forecast     []Point     `json:"forecast"`     // hourly forecast, rest of today + next 7 days
	ForecastDays []DayRange  `json:"forecastDays"` // forecast daily high/low, days after today
	Current      *Point      `json:"current,omitempty"`
	Change24     *float64    `json:"change24,omitempty"`
	Trend3h      float64     `json:"trend3h"`
	TrendLabel   string      `json:"trendLabel"`
	LinePct      float64     `json:"linePct"`              // percentile the lines are drawn at (linePercentile)
	Thresholds   *Thresholds `json:"thresholds,omitempty"` // nil until the history has downloaded
	BigChanges   []BigChange `json:"bigChanges"`           // largest 24-hour changes over the last BigDays days; empty until history loads
	BigDays      int         `json:"bigDays"`
	RecentAt     time.Time   `json:"recentUpdated"`
	HistoryAt    time.Time   `json:"historyUpdated"`
	Source       string      `json:"source"`
}

type store struct {
	cfg Config

	mu         sync.RWMutex
	thresholds Thresholds
	historyAt  time.Time
	lately     []Reading // archive readings from the last bigChangeDays+1 days
	recent     []Reading
	forecast   []Reading
	recentAt   time.Time
}

func (s *store) refreshHistory(ctx context.Context) error {
	now := time.Now().In(s.cfg.Loc)
	end := now.AddDate(0, 0, -1)
	start := end.AddDate(0, 0, -s.cfg.HistoryDays+1)
	rs, err := fetchHistory(ctx, s.cfg, start, end)
	if err != nil {
		return err
	}
	days := dailyRanges(rs, 20)
	if len(days) == 0 {
		return errNoData
	}
	th := computeThresholds(days, changes24(rs))
	var lately []Reading
	keep := now.AddDate(0, 0, -bigChangeDays-1)
	for _, r := range rs {
		if r.Time.After(keep) {
			lately = append(lately, r)
		}
	}
	s.mu.Lock()
	s.thresholds, s.historyAt, s.lately = th, time.Now(), lately
	s.mu.Unlock()
	log.Printf("history: %d days %s..%s  P%.0f high=%.1f hPa  low=%.1f hPa  24h rise=%+.1f fall=%+.1f hPa",
		th.Days, th.From, th.To, th.Pct, th.High, th.Low, th.Rise, th.Fall)
	return nil
}

func (s *store) refreshRecent(ctx context.Context) error {
	// Fetch 8 past days so every hour in the 7-day chart has a 24-hour
	// change, plus today and the next 7 days of forecast.
	rs, err := fetchRecent(ctx, s.cfg, 8, 8)
	if err != nil {
		return err
	}
	// Split at now: the last 8 days of observed hours, and every future hour.
	now := time.Now()
	var kept, future []Reading
	for _, r := range rs {
		switch {
		case r.Time.After(now):
			future = append(future, r)
		case r.Time.After(now.Add(-8 * 24 * time.Hour)):
			kept = append(kept, r)
		}
	}
	if len(kept) == 0 {
		return errNoData
	}
	s.mu.Lock()
	s.recent, s.forecast, s.recentAt = kept, future, time.Now()
	s.mu.Unlock()
	log.Printf("recent: %d hourly readings, latest %s = %.1f hPa; forecast: %d hours through %s",
		len(kept), kept[len(kept)-1].Time.Format(timeLayout), kept[len(kept)-1].HPa,
		len(future), lastTime(future))
	return nil
}

func lastTime(rs []Reading) string {
	if len(rs) == 0 {
		return "-"
	}
	return rs[len(rs)-1].Time.Format(timeLayout)
}

type errString string

func (e errString) Error() string { return string(e) }

const errNoData = errString("no data returned")

// retryDelays is how long to wait after the 1st, 2nd, ... consecutive
// failure; after the last one, keep waiting that long.
var retryDelays = []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute}

func retryDelay(failures int) time.Duration {
	if failures < 1 {
		failures = 1
	}
	if failures > len(retryDelays) {
		failures = len(retryDelays)
	}
	return retryDelays[failures-1]
}

// loop runs fn now and then every interval. After a failure it retries
// sooner, backing off the more times in a row it fails.
func loop(ctx context.Context, name string, interval time.Duration, fn func(context.Context) error) {
	failures := 0
	for {
		wait := interval
		if err := fn(ctx); err != nil {
			failures++
			wait = retryDelay(failures)
			log.Printf("%s refresh failed (%d in a row): %v (retrying in %s)", name, failures, err, wait)
		} else {
			failures = 0
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// bigChangeDays is how far back the "biggest 24-hour changes" table looks.
const bigChangeDays = 90

// bigChanges finds the largest observed 24-hour changes over the last
// bigChangeDays days. The archive lags a few days behind, so its readings are
// combined with the recent observed hours (which win where both exist).
// Callers must hold s.mu.
func (s *store) bigChanges() []BigChange {
	if len(s.recent) == 0 {
		return nil
	}
	byTime := map[int64]Reading{}
	for _, rs := range [][]Reading{s.lately, s.recent} {
		for _, r := range rs {
			byTime[r.Time.Unix()] = r
		}
	}
	merged := make([]Reading, 0, len(byTime))
	for _, r := range byTime {
		merged = append(merged, r)
	}
	cutoff := s.recent[len(s.recent)-1].Time.AddDate(0, 0, -bigChangeDays)
	var recent []Change
	for _, c := range changes24(merged) {
		if c.Time.After(cutoff) {
			recent = append(recent, c)
		}
	}
	return biggestChanges(recent, 5)
}

func (s *store) snapshot() (Snapshot, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	// The charts only need recent data; the percentile lines are added once
	// the (slower) history download finishes.
	if len(s.recent) == 0 {
		return Snapshot{}, false
	}
	snap := Snapshot{
		Place:     s.cfg.Place,
		Lat:       s.cfg.Lat,
		Lon:       s.cfg.Lon,
		Timezone:  s.cfg.TZ,
		RecentAt:  s.recentAt,
		HistoryAt: s.historyAt,
		LinePct:   linePercentile,
		Source:    "Open-Meteo (open-meteo.com), sea-level pressure",
	}
	snap.BigDays = bigChangeDays
	if !s.historyAt.IsZero() {
		th := s.thresholds
		snap.Thresholds = &th
		snap.BigChanges = s.bigChanges()
	}

	// s.recent holds 8 days; show the last 7, using the extra day so each
	// hour can be compared with 24 hours earlier.
	last := s.recent[len(s.recent)-1].Time
	cutoff := last.Add(-7 * 24 * time.Hour)
	var week []Reading
	for _, r := range s.recent {
		if r.Time.After(cutoff) {
			week = append(week, r)
		}
	}
	// 24-hour changes run across observed and forecast hours together, so the
	// first forecast day compares against observed pressure.
	all := append(append([]Reading(nil), s.recent...), s.forecast...)
	delta := map[int64]float64{}
	for _, c := range changes24(all) {
		delta[c.Time.Unix()] = c.Delta
	}
	points := func(rs []Reading) []Point {
		out := make([]Point, 0, len(rs))
		for _, r := range rs {
			pt := Point{T: r.Time.Format(timeLayout), P: r.HPa}
			if d, ok := delta[r.Time.Unix()]; ok {
				pt.C = &d
			}
			out = append(out, pt)
		}
		return out
	}
	snap.Hourly = points(week)
	snap.Forecast = points(s.forecast)
	snap.Days = dailyRanges(week, 1)
	// Forecast table: whole days after today (today stays in the observed table).
	today := s.recent[len(s.recent)-1].Time.Format("2006-01-02")
	for _, d := range dailyRanges(s.forecast, 20) {
		if d.Date > today {
			snap.ForecastDays = append(snap.ForecastDays, d)
		}
	}
	snap.Current = &snap.Hourly[len(snap.Hourly)-1]
	snap.Change24 = snap.Current.C
	snap.Trend3h, snap.TrendLabel = trend(week)
	return snap, true
}

func main() {
	cfg := loadConfig()
	s := &store{cfg: cfg}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go loop(ctx, "history", 24*time.Hour, s.refreshHistory)
	go loop(ctx, "recent", time.Hour, s.refreshRecent)

	static, _ := fs.Sub(staticFS, "static")
	mux := http.NewServeMux()
	mux.Handle("GET /", http.FileServerFS(static))
	mux.HandleFunc("GET /api/pressure", func(w http.ResponseWriter, r *http.Request) {
		snap, ok := s.snapshot()
		if !ok {
			w.Header().Set("Retry-After", "10")
			http.Error(w, "data is loading, try again shortly", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if snap.Thresholds == nil {
			w.Header().Set("Cache-Control", "no-store") // page polls until history arrives
		} else {
			w.Header().Set("Cache-Control", "public, max-age=300")
		}
		json.NewEncoder(w).Encode(snap)
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("ok"))
	})

	srv := &http.Server{Addr: ":" + cfg.Port, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(shutdown)
	}()
	log.Printf("listening on :%s for %s (%.4f, %.4f)", cfg.Port, cfg.Place, cfg.Lat, cfg.Lon)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}
