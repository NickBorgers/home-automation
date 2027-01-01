package environmental

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	"homeautomation/internal/alert"
	"homeautomation/internal/clock"
	"homeautomation/internal/ha"
	"homeautomation/internal/notify"
	"homeautomation/internal/shadowstate"

	"go.uber.org/zap"
)

const (
	solarPowerEntityID  = "sensor.tesla_fleet_powerwall_solar_power"
	solarSunEntityID    = "sun.sun"
	outdoorTempEntityID = "sensor.weather_station_temperature"

	// solarCurtailedAttribute is set on the solar power sensor by the Tesla plugin.
	solarCurtailedAttribute = "solar_may_be_curtailed"

	solarSampleInterval = time.Minute
	solarWindow         = 4 * time.Hour
	solarRepeatInterval = 24 * time.Hour

	// solarMinSamples lets a few minutes be unusable without waiting another four hours.
	solarMinSamples = int(solarWindow/solarSampleInterval) * 9 / 10

	// solarMaxReadingAge covers the default 15-minute Fleet API interval with one missed poll.
	solarMaxReadingAge = 30 * time.Minute

	// irradianceMaxUnchanged is how long a daylight reading may keep one value. Real sunlight moves every few
	// minutes, so a value that holds longer means the sensor is stuck.
	irradianceMaxUnchanged = 30 * time.Minute

	// solarColdBelowF is where snow or ice is the likely cause. Snow stays on panels for a while after the air
	// warms above freezing.
	solarColdBelowF = 40.0
)

// solarSettings are the SOLAR_WATCH_* environment settings. The ratios are watts of solar per W/m² of irradiance.
type solarSettings struct {
	irradianceEntity                                        string
	minIrradiance, alertRatio, recoveryRatio, expectedRatio float64
}

type solarSample struct {
	at                time.Time
	watts, irradiance float64
}

// solarWatch alerts when strong sun gives almost no solar power. The manager's mu protects it.
type solarWatch struct {
	solarSettings
	samples   []solarSample
	timer     clock.Timer
	active    bool
	lastAlert time.Time
	status    string
}

// loadSolarSettings reads the settings. It returns nil when no irradiance entity is set, which turns the watch off.
func loadSolarSettings() (*solarSettings, error) {
	s := &solarSettings{
		irradianceEntity: strings.TrimSpace(os.Getenv("SOLAR_WATCH_IRRADIANCE_ENTITY")),
		minIrradiance:    200, alertRatio: 4, recoveryRatio: 7, expectedRatio: 14,
	}
	if s.irradianceEntity == "" {
		return nil, nil
	}
	for _, setting := range []struct {
		name  string
		value *float64
	}{
		{"SOLAR_WATCH_MIN_IRRADIANCE", &s.minIrradiance},
		{"SOLAR_WATCH_ALERT_RATIO", &s.alertRatio},
		{"SOLAR_WATCH_RECOVERY_RATIO", &s.recoveryRatio},
		{"SOLAR_WATCH_EXPECTED_RATIO", &s.expectedRatio},
	} {
		raw := strings.TrimSpace(os.Getenv(setting.name))
		if raw == "" {
			continue
		}
		value, err := strconv.ParseFloat(raw, 64)
		if err != nil || math.IsNaN(value) || math.IsInf(value, 0) || value <= 0 {
			return nil, fmt.Errorf("%s must be a positive number, got %q", setting.name, raw)
		}
		*setting.value = value
	}
	if s.alertRatio >= s.recoveryRatio || s.recoveryRatio > s.expectedRatio {
		return nil, fmt.Errorf("solar watch ratios must satisfy alert < recovery <= expected, got %g, %g, %g",
			s.alertRatio, s.recoveryRatio, s.expectedRatio)
	}
	return s, nil
}

// startSolarWatch starts the periodic check when an irradiance entity is configured.
func (m *Manager) startSolarWatch() {
	settings, err := loadSolarSettings()
	if err != nil {
		m.logger.Error("Solar watch is off: invalid setting", zap.Error(err))
		return
	}
	if settings == nil {
		return
	}
	watch := &solarWatch{solarSettings: *settings}
	m.mu.Lock()
	m.solarWatch = watch
	m.mu.Unlock()
	m.logger.Info("Watching for low solar production", zap.String("irradiance_entity", watch.irradianceEntity))
	m.runSolarWatch(watch)
}

// runSolarWatch does one check and schedules the next.
func (m *Manager) runSolarWatch(watch *solarWatch) {
	m.checkSolarWatch(watch)
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.alertRepeatStopped {
		watch.timer = m.clock.AfterFunc(solarSampleInterval, func() { m.runSolarWatch(watch) })
	}
}

// checkSolarWatch adds the current readings to the window, then alerts or recovers on the window's averages.
// Readings that say nothing about the panels are left out, and the incident keeps its state.
func (m *Manager) checkSolarWatch(watch *solarWatch) {
	sun := m.solarInput(solarSunEntityID)
	light := m.solarInput(watch.irradianceEntity)
	solar := m.solarInput(solarPowerEntityID)
	outdoor := m.solarInput(outdoorTempEntityID)
	now := m.clock.Now()
	sample, unusable := readSolarSample(sun, light, solar, now)

	m.mu.Lock()
	if m.alertRepeatStopped {
		m.mu.Unlock()
		return
	}
	for len(watch.samples) > 0 && now.Sub(watch.samples[0].at) > solarWindow {
		watch.samples = watch.samples[1:]
	}
	out := shadowstate.SolarWatchStatus{Status: unusable}
	var title string
	if unusable == "" {
		watch.samples = append(watch.samples, sample)
		title = watch.evaluate(now, &out)
	}
	out.Active, out.LastAlert, out.UsableMinutes = watch.active, watch.lastAlert, len(watch.samples)
	statusChanged := out.Status != watch.status
	watch.status = out.Status
	m.mu.Unlock()

	m.shadowTracker.UpdateSolarWatch(out)
	if statusChanged {
		log := m.logger.Info
		if strings.HasSuffix(out.Status, "_unusable") {
			log = m.logger.Warn
		}
		log("Solar watch status changed", zap.String("status", out.Status))
	}
	if title != "" {
		m.sendSolarNotice(title, out, outdoor)
	}
}

// evaluate decides on a full window. It returns the title of the notice to send, or "". The caller must hold m.mu.
func (w *solarWatch) evaluate(now time.Time, out *shadowstate.SolarWatchStatus) string {
	// Timers run a little late, so the oldest sample in a full window can be just under four hours old.
	full := now.Sub(w.samples[0].at) >= solarWindow-2*solarSampleInterval
	if !full || len(w.samples) < solarMinSamples {
		out.Status = "collecting"
		return ""
	}
	var watts, irradiance float64
	for _, s := range w.samples {
		watts += s.watts
		irradiance += s.irradiance
	}
	count := float64(len(w.samples))
	out.MeanSolarPower, out.MeanIrradiance = watts/count, irradiance/count
	out.ExpectedPower = out.MeanIrradiance * w.expectedRatio
	if out.MeanIrradiance < w.minIrradiance {
		out.Status = "low_light"
		return ""
	}
	out.Status = "evaluated"
	out.Ratio = watts / irradiance
	switch {
	case out.Ratio < w.alertRatio && (!w.active || now.Sub(w.lastAlert) >= solarRepeatInterval):
		w.active, w.lastAlert = true, now
		return "Solar production is very low"
	case out.Ratio > w.recoveryRatio && w.active:
		w.active = false
		return "Solar production recovered"
	}
	return ""
}

// solarInput reads an entity and records it as a shadow input. It returns nil when the entity cannot be read.
func (m *Manager) solarInput(entityID string) *ha.State {
	reading, err := m.haClient.GetState(entityID)
	if err != nil || reading == nil {
		m.shadowTracker.UpdateCurrentInputs(map[string]interface{}{entityID: nil})
		return nil
	}
	m.shadowTracker.UpdateCurrentInputs(map[string]interface{}{entityID: reading.State})
	return reading
}

// readSolarSample pairs the readings, or returns the reason why they say nothing about the panels.
func readSolarSample(sun, light, solar *ha.State, now time.Time) (solarSample, string) {
	if sun == nil || sun.State != "above_horizon" {
		return solarSample{}, "night"
	}
	irradiance, ok := nonNegative(light)
	if !ok || now.Sub(light.LastChanged) > irradianceMaxUnchanged {
		return solarSample{}, "irradiance_unusable"
	}
	watts, ok := nonNegative(solar)
	if !ok || now.Sub(solar.LastUpdated) > solarMaxReadingAge {
		return solarSample{}, "solar_unusable"
	}
	if curtailed, ok := solar.Attributes[solarCurtailedAttribute].(bool); !ok || curtailed {
		return solarSample{}, "curtailment_possible"
	}
	return solarSample{at: now, watts: watts, irradiance: irradiance}, ""
}

// nonNegative parses a reading. Inverters draw a few watts at low light, so a small negative value counts as 0.
func nonNegative(reading *ha.State) (float64, bool) {
	if reading == nil {
		return 0, false
	}
	value, err := strconv.ParseFloat(reading.State, 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
		return 0, false
	}
	return math.Max(value, 0), true
}

// sendSolarNotice sends an alert, a daily repeat or a recovery message.
func (m *Manager) sendSolarNotice(title string, out shadowstate.SolarWatchStatus, outdoor *ha.State) {
	body := fmt.Sprintf("Solar panels averaged %.0f W over the last 4 hours. "+
		"At %.0f W/m² of sunlight, about %.0f W is normal.", out.MeanSolarPower, out.MeanIrradiance, out.ExpectedPower)
	speech := "Solar production is back to normal."
	if out.Active {
		cause := "Snow or ice on the panels, or an equipment fault, is likely."
		if outdoor != nil {
			if degrees, err := parseTemperatureF(outdoor); err == nil {
				cause = "An inverter or array fault is likely."
				if degrees < solarColdBelowF {
					cause = "Snow or ice on the panels is likely."
				}
			}
		}
		safety := "If the panels need clearing, do it only from the ground."
		body += " " + cause + " " + safety
		speech = "The sun is strong, but the solar panels make almost no power. " + cause + " " + safety
	}

	m.logger.Warn(title, zap.Bool("active", out.Active), zap.Float64("mean_solar_w", out.MeanSolarPower),
		zap.Float64("mean_irradiance", out.MeanIrradiance), zap.Float64("ratio", out.Ratio))
	if m.readOnly {
		m.logger.Info("Skipping solar watch notification send in read-only mode", zap.String("message", body))
		return
	}
	if m.alerter == nil {
		m.logger.Warn("alerter not configured, cannot send solar watch notification")
		return
	}
	err := m.alerter.Send(context.Background(), alert.Alert{
		Title:   title,
		Body:    body,
		Speech:  speech,
		Urgency: notify.UrgencyDeferable,
		Tags:    []string{"sunny"},
	})
	if err != nil && !errors.Is(err, notify.ErrSuppressedAsleep) {
		m.logger.Error("Failed to send solar watch notification", zap.Error(err))
	}
}
