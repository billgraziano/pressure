package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

// Open-Meteo (https://open-meteo.com) is free, needs no API key, and provides
// both a historical archive (ERA5 reanalysis, back to 1940) and recent data.
const (
	archiveURL  = "https://archive-api.open-meteo.com/v1/archive"
	forecastURL = "https://api.open-meteo.com/v1/forecast"
	timeLayout  = "2006-01-02T15:04"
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

// fetchHistory returns hourly pressure from the archive between start and end (inclusive dates).
func fetchHistory(ctx context.Context, cfg Config, start, end time.Time) ([]Reading, error) {
	q := baseQuery(cfg)
	q.Set("start_date", start.Format("2006-01-02"))
	q.Set("end_date", end.Format("2006-01-02"))
	return fetch(ctx, archiveURL, q, cfg.Loc)
}

// fetchRecent returns hourly pressure for the past `days` days through the end of today.
func fetchRecent(ctx context.Context, cfg Config, days int) ([]Reading, error) {
	q := baseQuery(cfg)
	q.Set("past_days", fmt.Sprint(days))
	q.Set("forecast_days", "1")
	return fetch(ctx, forecastURL, q, cfg.Loc)
}
