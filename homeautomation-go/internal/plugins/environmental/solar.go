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
	"homeautomation/internal/ha"
	"homeautomation/internal/notify"
	"homeautomation/internal/shadowstate"

	"go.uber.org/zap"
)

const (
	solarPowerEntity   = "sensor.tesla_fleet_powerwall_solar_power"
	solarSunEntity     = "sun.sun"
	solarSamplePeriod  = time.Minute
	solarWindowSamples = int(4 * time.Hour / solarSamplePeriod)
	solarRepeatPeriod  = 24 * time.Hour
)

type solarSample struct{ watts, irradiance float64 }

type solarWatch struct {
	irradianceEntity, temperatureEntity                    string
	minIrradiance, alertRatio, recoverRatio, expectedRatio float64
	samples                                                [solarWindowSamples]solarSample
	next, count                                            int
	lastSample, lastAlert                                  time.Time
	active                                                 bool
}

func (m *Manager) startSolarWatch() {
	watch := &solarWatch{
		irradianceEntity:  strings.TrimSpace(os.Getenv("SOLAR_WATCH_IRRADIANCE_ENTITY")),
		temperatureEntity: strings.TrimSpace(os.Getenv("SOLAR_WATCH_TEMPERATURE_ENTITY")),
		minIrradiance:     200, alertRatio: 4, recoverRatio: 7, expectedRatio: 14,
	}
	if watch.irradianceEntity == "" {
		return
	}
	if watch.temperatureEntity == "" {
		watch.temperatureEntity = "sensor.weather_station_temperature"
	}
	for name, setting := range map[string]*float64{
		"SOLAR_WATCH_MIN_IRRADIANCE": &watch.minIrradiance,
		"SOLAR_WATCH_ALERT_RATIO":    &watch.alertRatio,
		"SOLAR_WATCH_RECOVERY_RATIO": &watch.recoverRatio,
		"SOLAR_WATCH_EXPECTED_RATIO": &watch.expectedRatio,
	} {
		if raw := os.Getenv(name); raw != "" {
			value, err := strconv.ParseFloat(raw, 64)
			if err != nil || value <= 0 || math.IsNaN(value) || math.IsInf(value, 0) {
				m.logger.Warn("Solar watch disabled: invalid positive setting", zap.String("setting", name))
				return
			}
			*setting = value
		}
	}
	if watch.alertRatio >= watch.recoverRatio || watch.expectedRatio < watch.recoverRatio {
		m.logger.Warn("Solar watch disabled: require alert ratio < recovery ratio <= expected ratio")
		return
	}
	m.mu.Lock()
	m.solarWatch = watch
	m.mu.Unlock()
	m.checkSolarWatch(watch)
}

func (m *Manager) checkSolarWatch(watch *solarWatch) {
	inputs := make(map[string]interface{})
	read := func(key, entity string) *ha.State {
		reading, err := m.haClient.GetState(entity)
		inputs[key] = nil
		inputs[key+"Updated"] = nil
		if err != nil || reading == nil {
			return nil
		}
		inputs[key] = reading.State
		inputs[key+"Updated"] = reading.LastUpdated
		return reading
	}
	sun := read("solarWatchSun", solarSunEntity)
	solar := read("solarWatchPower", solarPowerEntity)
	light := read("solarWatchIrradiance", watch.irradianceEntity)
	temperature := read("solarWatchTemperature", watch.temperatureEntity)
	now := m.clock.Now()
	watts, wattsOK := solarValue(solar, now, 30*time.Minute)
	irradiance, lightOK := solarValue(light, now, 10*time.Minute)
	var curtailment string
	if solar != nil {
		curtailment, _ = solar.Attributes["solar_curtailment"].(string)
		if raw, ok := solar.Attributes["last_reading"].(string); ok {
			inputs["solarWatchSourceTimestamp"] = raw
			stamp, err := time.Parse(time.RFC3339Nano, raw)
			wattsOK = wattsOK && err == nil && now.Sub(stamp) <= 30*time.Minute
		}
	}
	inputs["solarWatchCurtailment"] = curtailment
	if _, ok := inputs["solarWatchSourceTimestamp"]; !ok {
		inputs["solarWatchSourceTimestamp"] = nil
	}

	m.mu.Lock()
	if m.alertRepeatStopped || m.solarWatch != watch {
		m.mu.Unlock()
		return
	}
	output := shadowstate.SolarWatchStatus{Status: "collecting"}
	var title string
	switch {
	case sun == nil || sun.State != "above_horizon":
		output.Status = "not_daylight"
	case !wattsOK || !lightOK:
		output.Status = "missing_or_stale"
	case curtailment != "clear":
		output.Status = "curtailment_not_excluded"
	default:
		if watch.lastSample.IsZero() || now.Sub(watch.lastSample) > 2*solarSamplePeriod ||
			sun.LastChanged.After(watch.lastSample) {
			watch.next, watch.count = 0, 0
		} else {
			watch.samples[watch.next] = solarSample{watts, irradiance}
			watch.next = (watch.next + 1) % len(watch.samples)
			watch.count = min(watch.count+1, len(watch.samples))
		}
		watch.lastSample = now
	}
	if output.Status != "collecting" {
		watch.next, watch.count, watch.lastSample = 0, 0, time.Time{}
	}
	if watch.count == len(watch.samples) {
		var sum solarSample
		for _, sample := range watch.samples {
			sum.watts += sample.watts
			sum.irradiance += sample.irradiance
		}
		output.MeanSolarPower = sum.watts / float64(watch.count)
		output.MeanIrradiance = sum.irradiance / float64(watch.count)
		output.ExpectedPower = output.MeanIrradiance * watch.expectedRatio
		output.Status = "low_light"
		if output.MeanIrradiance >= watch.minIrradiance {
			output.Status = "evaluated"
			output.Ratio = sum.watts / sum.irradiance
			switch {
			case output.Ratio < watch.alertRatio && (!watch.active || now.Sub(watch.lastAlert) >= solarRepeatPeriod):
				watch.active, watch.lastAlert = true, now
				title = "Solar production is unusually low"
			case output.Ratio > watch.recoverRatio && watch.active:
				watch.active = false
				title = "Solar production recovered"
			}
		}
	}
	output.Active, output.LastAlert, output.SampleCount = watch.active, watch.lastAlert, watch.count
	m.shadowTracker.UpdateCurrentInputs(inputs)
	m.shadowTracker.Lock()
	m.shadowTracker.State().Outputs.SolarWatch = &output
	m.shadowTracker.Unlock()
	m.solarWatchTimer = m.clock.AfterFunc(solarSamplePeriod, func() { m.checkSolarWatch(watch) })
	m.mu.Unlock()

	if title == "" {
		return
	}
	body := fmt.Sprintf("Four-hour averages: %.0f W/m² irradiance, %.0f W solar output, %.0f W expected.",
		output.MeanIrradiance, output.MeanSolarPower, output.ExpectedPower)
	if output.Active {
		cause := " Check for snow or ice or an inverter fault."
		if temperature != nil && !temperature.LastUpdated.IsZero() && now.Sub(temperature.LastUpdated) <= 30*time.Minute {
			if degrees, err := parseTemperatureF(temperature); err == nil && !math.IsNaN(degrees) && !math.IsInf(degrees, 0) {
				cause = " An inverter or array fault is likely."
				if degrees <= 32 {
					cause = " Snow or ice is likely."
				}
			}
		}
		body += cause + " If clearing is needed, do it only if you can do so safely from the ground."
	}
	m.logger.Info(title)
	if m.readOnly || m.alerter == nil {
		return
	}
	if err := m.alerter.Send(context.Background(), alert.Alert{
		Title: title, Body: body, Urgency: notify.UrgencyDeferable, Tags: []string{"sunny"},
	}); err != nil && !errors.Is(err, notify.ErrSuppressedAsleep) {
		m.logger.Error("Failed to send solar watch notification", zap.Error(err))
	}
}

func solarValue(reading *ha.State, now time.Time, maxAge time.Duration) (float64, bool) {
	if reading == nil || reading.LastUpdated.IsZero() || now.Sub(reading.LastUpdated) > maxAge {
		return 0, false
	}
	value, err := strconv.ParseFloat(reading.State, 64)
	return value, err == nil && value >= 0 && !math.IsInf(value, 0)
}
