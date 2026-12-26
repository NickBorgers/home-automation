package loadshedding

import (
	"encoding/json"
	"fmt"
	"time"

	"go.uber.org/zap"
)

type forecastEntry struct {
	Temperature float64 `json:"temperature"`
	TempLow     float64 `json:"templow"`
}

// hourlyForecastEntry represents a single hourly forecast entry from HA.
// Only Temperature and DateTime are used; other fields are ignored.
type hourlyForecastEntry struct {
	DateTime    string  `json:"datetime"`
	Temperature float64 `json:"temperature"`
}

// getForecastHighLow fetches the forecast daily high and low for today.
// Returns (high, low, true) if forecast is available, or (0, 0, false) if unavailable.
// Results are cached for forecastCacheDuration. Failures are negative-cached for
// forecastNegativeCacheDuration to avoid spamming HA when the service is durably down.
// Tries forecastWeatherEntityPrimary first, then forecastWeatherEntitySecondary.
func (m *Manager) getForecastHighLow() (float64, float64, bool) {
	m.forecastMu.Lock()
	defer m.forecastMu.Unlock()

	// Return cached forecast if still fresh
	if !m.forecastCachedAt.IsZero() && time.Since(m.forecastCachedAt) < forecastCacheDuration {
		return m.forecastHigh, m.forecastLow, true
	}

	// Negative cache: don't retry if we failed recently
	if !m.forecastFailedAt.IsZero() && time.Since(m.forecastFailedAt) < forecastNegativeCacheDuration {
		m.logger.Debug("Skipping forecast fetch: within negative cache window",
			zap.Duration("since_failure", time.Since(m.forecastFailedAt)))
		return 0, 0, false
	}

	// Try each forecast entity in priority order
	entities := []string{forecastWeatherEntityPrimary, forecastWeatherEntitySecondary}
	for _, entity := range entities {
		high, low, ok := m.tryFetchForecast(entity)
		if ok {
			m.forecastHigh = high
			m.forecastLow = low
			m.forecastCachedAt = time.Now()
			m.forecastFailedAt = time.Time{} // clear negative cache on success

			m.logger.Info("Fetched weather forecast for thermal battery",
				zap.String("source", entity),
				zap.Float64("forecast_high", high),
				zap.Float64("forecast_low", low))

			return high, low, true
		}
	}

	// All sources failed — set negative cache
	m.forecastFailedAt = time.Now()
	m.logger.Warn("All forecast sources failed, will fall back to current outdoor temp")
	return 0, 0, false
}

// tryFetchForecast attempts to fetch a daily forecast from a single weather entity.
// Returns (high, low, true) on success, or (0, 0, false) on any failure.
func (m *Manager) tryFetchForecast(entity string) (float64, float64, bool) {
	result, err := m.haClient.CallServiceWithResponse(m.ctx, "weather", "get_forecasts", map[string]interface{}{
		"entity_id": entity,
		"type":      "daily",
	})
	if err != nil {
		m.logger.Warn("Failed to fetch weather forecast",
			zap.String("entity", entity), zap.Error(err))
		return 0, 0, false
	}

	if result == nil {
		m.logger.Warn("Weather forecast returned nil response",
			zap.String("entity", entity))
		return 0, 0, false
	}

	// The HA WebSocket API wraps entity data under a "response" key when using
	// call_service with return_response:true. Unwrap it before parsing entity data.
	var wrapper struct {
		Response json.RawMessage `json:"response"`
	}
	if err := json.Unmarshal(result, &wrapper); err != nil {
		m.logger.Warn("Weather forecast response JSON malformed",
			zap.String("entity", entity), zap.Error(err))
		return 0, 0, false
	}
	if wrapper.Response == nil {
		m.logger.Warn("Weather forecast response missing 'response' key",
			zap.String("entity", entity))
		return 0, 0, false
	}

	var parsed map[string]struct {
		Forecast []forecastEntry `json:"forecast"`
	}
	if err := json.Unmarshal(wrapper.Response, &parsed); err != nil {
		m.logger.Warn("Failed to parse weather forecast response",
			zap.String("entity", entity), zap.Error(err))
		return 0, 0, false
	}

	entityData, ok := parsed[entity]
	if !ok || len(entityData.Forecast) == 0 {
		m.logger.Warn("No forecast entries found in response",
			zap.String("entity", entity))
		return 0, 0, false
	}

	today := entityData.Forecast[0]
	return today.Temperature, today.TempLow, true
}

// getHourlyForecast fetches hourly forecast entries for thermal battery timing.
// Only entries with non-empty datetimes are returned; entries without datetimes
// (e.g., daily forecast data mistakenly fetched as hourly) are filtered out.
// Cached for forecastCacheDuration; failures negatively cached separately from daily.
// Shares forecastMu with getForecastHighLow.
func (m *Manager) getHourlyForecast() ([]hourlyForecastEntry, bool) {
	m.forecastMu.Lock()
	defer m.forecastMu.Unlock()

	// Return cached entries if still fresh
	if !m.hourlyForecastAt.IsZero() && time.Since(m.hourlyForecastAt) < forecastCacheDuration {
		return m.hourlyForecastEntries, true
	}

	// Negative cache: don't retry if we failed recently
	if !m.hourlyForecastFailedAt.IsZero() && time.Since(m.hourlyForecastFailedAt) < forecastNegativeCacheDuration {
		m.logger.Debug("Skipping hourly forecast fetch: within negative cache window",
			zap.Duration("since_failure", time.Since(m.hourlyForecastFailedAt)))
		return nil, false
	}

	entities := []string{forecastWeatherEntityPrimary, forecastWeatherEntitySecondary}
	for _, entity := range entities {
		entries, ok := m.tryFetchHourlyForecast(entity)
		if ok {
			m.hourlyForecastEntries = entries
			m.hourlyForecastAt = time.Now()
			m.hourlyForecastFailedAt = time.Time{} // clear negative cache on success
			m.logger.Info("Fetched hourly forecast for thermal battery timing",
				zap.String("source", entity),
				zap.Int("entries", len(entries)))
			return entries, true
		}
	}

	m.hourlyForecastFailedAt = time.Now()
	m.logger.Warn("All hourly forecast sources failed, cannot check timing")
	return nil, false
}

// tryFetchHourlyForecast fetches hourly forecast entries from a single weather entity.
// Filters out entries with empty datetimes (e.g., malformed or daily data served as hourly).
func (m *Manager) tryFetchHourlyForecast(entity string) ([]hourlyForecastEntry, bool) {
	result, err := m.haClient.CallServiceWithResponse(m.ctx, "weather", "get_forecasts", map[string]interface{}{
		"entity_id": entity,
		"type":      "hourly",
	})
	if err != nil {
		m.logger.Warn("Failed to fetch hourly weather forecast",
			zap.String("entity", entity), zap.Error(err))
		return nil, false
	}
	if result == nil {
		m.logger.Warn("Hourly weather forecast returned nil response",
			zap.String("entity", entity))
		return nil, false
	}

	var wrapper struct {
		Response json.RawMessage `json:"response"`
	}
	if err := json.Unmarshal(result, &wrapper); err != nil || wrapper.Response == nil {
		m.logger.Warn("Hourly weather forecast response malformed",
			zap.String("entity", entity))
		return nil, false
	}

	var parsed map[string]struct {
		Forecast []hourlyForecastEntry `json:"forecast"`
	}
	if err := json.Unmarshal(wrapper.Response, &parsed); err != nil {
		m.logger.Warn("Failed to parse hourly forecast response",
			zap.String("entity", entity), zap.Error(err))
		return nil, false
	}

	entityData, ok := parsed[entity]
	if !ok || len(entityData.Forecast) == 0 {
		m.logger.Warn("No hourly forecast entries found",
			zap.String("entity", entity))
		return nil, false
	}

	// Filter out entries without parseable datetimes
	var valid []hourlyForecastEntry
	for _, e := range entityData.Forecast {
		if e.DateTime == "" {
			continue
		}
		valid = append(valid, e)
	}
	if len(valid) == 0 {
		m.logger.Warn("Hourly forecast has no entries with valid datetimes",
			zap.String("entity", entity))
		return nil, false
	}
	return valid, true
}

// findHourlyStressEvent scans hourly forecast entries (forward from now) to find the first
// hour where outdoor temp crosses outside the comfort band: below targetLow-margin or above
// targetHigh+margin. Returns (stressTime, stressTemp, direction, true) if found, or
// (zero, 0, "", false) if not. direction is "up" (pre-heat) or "down" (pre-cool).
func findHourlyStressEvent(entries []hourlyForecastEntry, targetLow, targetHigh, margin float64) (time.Time, float64, string, bool) {
	stressLow := targetLow - margin
	stressHigh := targetHigh + margin
	now := time.Now()

	for _, entry := range entries {
		// Parse datetime (RFC3339 with timezone, or without)
		t, err := time.Parse(time.RFC3339, entry.DateTime)
		if err != nil {
			t, err = time.Parse("2006-01-02T15:04:05", entry.DateTime)
			if err != nil {
				continue
			}
		}
		// Skip past entries
		if !t.After(now) {
			continue
		}
		if entry.Temperature < stressLow {
			return t, entry.Temperature, "up", true // cold stress — pre-heat
		}
		if entry.Temperature > stressHigh {
			return t, entry.Temperature, "down", true // hot stress — pre-cool
		}
	}
	return time.Time{}, 0, "", false
}

// formatForecastStress produces a human-readable description of the upcoming
// stress event for logging and shadow state, e.g. "up: 37.0°F at 05:00".
func formatForecastStress(direction string, stressTemp float64, stressTime time.Time) string {
	return fmt.Sprintf("%s: %.1f°F at %s", direction, stressTemp, stressTime.Local().Format("15:04"))
}
