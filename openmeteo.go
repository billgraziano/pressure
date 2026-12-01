package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"time"
)

// Open-Meteo (https://open-meteo.com) is free, needs no API key, and provides
// both a historical archive (ERA5 reanalysis, back to 1940) and recent data.
const (
	defaultArchiveURL  = "https://archive-api.open-meteo.com/v1/archive"
	defaultForecastURL = "https://api.open-meteo.com/v1/forecast"
	timeLayout         = "2006-01-02T15:04"
)

// Reading is one hourly sea-level pressure observation in hPa.
type Reading struct {
	Time time.Time
	HPa  float64
}

type omResponse struct {
	Hourly struct {
		Time        []string   `json:"time"`
		PressureMSL []*float64 `json:"pressure_msl"`
	} `json:"hourly"`
	Error  bool   `json:"error"`
	Reason string `json:"reason"`
}

var httpClient = &http.Client{Timeout: 60 * time.Second}

func fetch(ctx context.Context, base string, q url.Values, loc *time.Location) ([]Reading, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "pressure-web-app")
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var om omResponse
	if err := json.NewDecoder(resp.Body).Decode(&om); err != nil {
		return nil, fmt.Errorf("decode %s: %w (status %s)", base, err, resp.Status)
	}
	if om.Error || resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s %s", base, resp.Status, om.Reason)
	}
	if len(om.Hourly.Time) != len(om.Hourly.PressureMSL) {
		return nil, fmt.Errorf("%s: mismatched time/pressure arrays", base)
	}

	out := make([]Reading, 0, len(om.Hourly.Time))
	for i, ts := range om.Hourly.Time {
		p := om.Hourly.PressureMSL[i]
		if p == nil { // the archive lags a few days; trailing values are null
			continue
		}
		t, err := time.ParseInLocation(timeLayout, ts, loc)
		if err != nil {
			return nil, fmt.Errorf("parse time %q: %w", ts, err)
		}
		out = append(out, Reading{Time: t, HPa: *p})
	}
	return out, nil
}

func baseQuery(cfg Config) url.Values {
	q := url.Values{}
	q.Set("latitude", fmt.Sprintf("%.4f", cfg.Lat))
	q.Set("longitude", fmt.Sprintf("%.4f", cfg.Lon))
	q.Set("hourly", "pressure_msl")
	q.Set("timezone", cfg.TZ)
	return q
}

// History is downloaded in pieces: Open-Meteo's archive occasionally stalls
// on long date ranges, and a small request that stalls is cheap to retry.
const (
	historyChunkDays = 90
	chunkTimeout     = 30 * time.Second
	chunkAttempts    = 3
)

// chunkRanges splits the inclusive date range start..end into pieces of at
// most `days` days each.
func chunkRanges(start, end time.Time, days int) [][2]time.Time {
	var out [][2]time.Time
	for s := start; !s.After(end); s = s.AddDate(0, 0, days) {
		e := s.AddDate(0, 0, days-1)
		if e.After(end) {
			e = end
		}
		out = append(out, [2]time.Time{s, e})
	}
	return out
}

// fetchHistory returns hourly pressure from the archive between start and
// end (inclusive dates), downloading it in chunks and retrying each chunk.
func fetchHistory(ctx context.Context, cfg Config, start, end time.Time) ([]Reading, error) {
	var all []Reading
	for _, r := range chunkRanges(start, end, historyChunkDays) {
		q := baseQuery(cfg)
		q.Set("start_date", r[0].Format("2006-01-02"))
		q.Set("end_date", r[1].Format("2006-01-02"))

		var rs []Reading
		var err error
		for attempt := 1; attempt <= chunkAttempts; attempt++ {
			cctx, cancel := context.WithTimeout(ctx, chunkTimeout)
			rs, err = fetch(cctx, cfg.ArchiveURL, q, cfg.Loc)
			cancel()
			if err == nil || ctx.Err() != nil {
				break
			}
			log.Printf("history %s..%s attempt %d/%d failed: %v",
				r[0].Format("2006-01-02"), r[1].Format("2006-01-02"), attempt, chunkAttempts, err)
			if attempt == chunkAttempts {
				break
			}
			select {
			case <-ctx.Done():
			case <-time.After(time.Duration(attempt) * 5 * time.Second):
			}
		}
		if err != nil {
			return nil, fmt.Errorf("history %s..%s: %w", r[0].Format("2006-01-02"), r[1].Format("2006-01-02"), err)
		}
		all = append(all, rs...)
	}
	return all, nil
}

// fetchRecent returns hourly pressure from `pastDays` days ago through the
// end of the forecast. forecastDays counts today, so 8 = today + 7 days.
func fetchRecent(ctx context.Context, cfg Config, pastDays, forecastDays int) ([]Reading, error) {
	q := baseQuery(cfg)
	q.Set("past_days", fmt.Sprint(pastDays))
	q.Set("forecast_days", fmt.Sprint(forecastDays))
	cctx, cancel := context.WithTimeout(ctx, chunkTimeout)
	defer cancel()
	return fetch(cctx, cfg.ForecastURL, q, cfg.Loc)
}
