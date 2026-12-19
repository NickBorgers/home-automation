package tesla

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"homeautomation/internal/shadowstate"
	teslaapi "homeautomation/internal/tesla"

	"go.uber.org/zap"
)

const (
	// powerwallSiteRetry is how long a site lookup that found no usable site
	// is trusted. After that the next read looks again, so a fixed account or
	// a new login takes effect without a restart. Each lookup is billed.
	powerwallSiteRetry = 24 * time.Hour

	// powerwallStaleAfterReads is how many reads in a row may fail before the
	// sensors are marked unavailable. A frozen value would otherwise enter
	// history and long-term statistics as real data. Counting reads, not time,
	// keeps a slow read or an early tick from adding an extra interval.
	powerwallStaleAfterReads = 3

	// powerwallMaxReadingAge is the oldest a reading may be, by Tesla's own
	// timestamp, and still be published. An older one means Tesla's cloud has
	// stopped hearing from the gateway and repeats its last reading.
	powerwallMaxReadingAge = 30 * time.Minute

	// powerwallTimeout bounds the Tesla read, and separately the publishes,
	// so a slow Tesla reply cannot starve the Home Assistant writes.
	powerwallTimeout = 60 * time.Second
)

// powerwallReader is the part of the Fleet API client that reads Powerwall
// power flows. Each call is one billed request.
type powerwallReader interface {
	EnergySites(ctx context.Context) ([]teslaapi.EnergySite, error)
	LiveStatus(ctx context.Context, siteID int64) (*teslaapi.SiteLiveStatus, error)
}

// statePublisher sets Home Assistant entity states. pkg/ha.StatePublisher
// matches it.
type statePublisher interface {
	PublishState(ctx context.Context, entityID, state string, attributes map[string]interface{}) error
}

// powerwallSensor is one Home Assistant entity built from a live status.
type powerwallSensor struct {
	entityID    string
	name        string
	unit        string
	deviceClass string
	decimals    int
	value       func(teslaapi.SiteLiveStatus) float64
}

// powerwallSensors lists what each successful read publishes. The tesla_fleet
// prefix keeps these apart from entities a Powerwall integration in Home
// Assistant would create. state_class "measurement" lets Home Assistant keep
// long-term statistics for them.
var powerwallSensors = []powerwallSensor{
	{"sensor.tesla_fleet_powerwall_solar_power", "Powerwall Solar Power (Fleet API)", "W", "power", 0,
		func(s teslaapi.SiteLiveStatus) float64 { return s.SolarPower }},
	{"sensor.tesla_fleet_powerwall_home_power", "Powerwall Home Power (Fleet API)", "W", "power", 0,
		func(s teslaapi.SiteLiveStatus) float64 { return s.LoadPower }},
	{"sensor.tesla_fleet_powerwall_battery_power", "Powerwall Battery Power (Fleet API)", "W", "power", 0,
		func(s teslaapi.SiteLiveStatus) float64 { return s.BatteryPower }},
	{"sensor.tesla_fleet_powerwall_grid_power", "Powerwall Grid Power (Fleet API)", "W", "power", 0,
		func(s teslaapi.SiteLiveStatus) float64 { return s.GridPower }},
	{"sensor.tesla_fleet_powerwall_charge", "Powerwall Charge (Fleet API)", "%", "battery", 1,
		func(s teslaapi.SiteLiveStatus) float64 { return s.PercentageCharged }},
}

// SetStatePublisher gives the manager a way to publish Powerwall values to
// Home Assistant. Without one, the values reach shadow state only.
func (m *Manager) SetStatePublisher(p statePublisher) { m.publisher = p }

// powerwallLoop reads the Powerwall live status at the configured interval,
// starting right away.
func (m *Manager) powerwallLoop(stop <-chan struct{}) {
	m.PollPowerwall()

	ticker := time.NewTicker(m.cfg.EnergyPollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-stop:
			return
		case <-m.ctx.Done():
			return
		case <-ticker.C:
			m.PollPowerwall()
		}
	}
}

// PollPowerwall reads the site's live status and publishes it. It costs one
// billed request, plus one more when it looks the site up.
func (m *Manager) PollPowerwall() {
	if !m.enabled || m.powerwall == nil {
		return
	}

	m.powerwallMu.Lock()
	defer m.powerwallMu.Unlock()

	record := m.GetShadowState().Outputs.Powerwall

	if !m.authorized.Authorized() {
		m.logger.Debug("Skipping Powerwall read: account not authorized yet")
		m.powerwallFailed(record, "tesla account is not authorized")
		return
	}

	readCtx, cancelRead := context.WithTimeout(m.ctx, powerwallTimeout)
	defer cancelRead()

	siteID, err := m.powerwallSite(readCtx)
	if err != nil {
		m.powerwallFailed(record, err.Error())
		return
	}
	record.SiteID = siteID

	status, err := m.powerwall.LiveStatus(readCtx, siteID)
	m.recordUsage()
	if err != nil {
		m.logger.Warn("Powerwall live status failed", zap.Int64("siteId", siteID), zap.Error(err))
		m.powerwallFailed(record, fmt.Sprintf("live status: %v", err))
		return
	}
	if age, ok := readingAge(status.Timestamp, m.clock()); ok && age > powerwallMaxReadingAge {
		m.logger.Warn("Powerwall reading is too old to publish",
			zap.Int64("siteId", siteID), zap.String("reading", status.Timestamp), zap.Duration("age", age))
		m.powerwallFailed(record, fmt.Sprintf("live status: reading from %s is too old", status.Timestamp))
		return
	}

	m.powerwallLastGood = m.clock()
	m.powerwallFailedReads = 0
	m.powerwallMarkedStale = false

	record.SolarPower = status.SolarPower
	record.HomePower = status.LoadPower
	record.BatteryPower = status.BatteryPower
	record.GridPower = status.GridPower
	record.Charge = status.PercentageCharged
	record.GridStatus = status.GridStatus
	record.LastReading = status.Timestamp
	record.LastUpdate = m.powerwallLastGood

	publishCtx, cancelPublish := context.WithTimeout(m.ctx, powerwallTimeout)
	defer cancelPublish()
	record.LastError = m.publishPowerwall(publishCtx, func(sensor powerwallSensor) string {
		return formatReading(sensor.value(*status), sensor.decimals)
	}, status.Timestamp)
	m.shadowTracker.UpdatePowerwall(record)

	m.logger.Debug("Powerwall live status read",
		zap.Int64("siteId", siteID),
		zap.Float64("solarPower", status.SolarPower),
		zap.Float64("homePower", status.LoadPower),
		zap.Int64("fleetApiRequests", m.client.RequestCount()),
	)
}

// powerwallFailed records a read that produced no usable reading. After
// powerwallStaleAfterReads failed reads in a row, it marks the sensors
// unavailable, once, so history shows a gap instead of a frozen value. Reads
// that fail before the first good one count too: Home Assistant may still hold
// values an earlier process published.
func (m *Manager) powerwallFailed(record shadowstate.TeslaPowerwall, message string) {
	record.LastError = message
	m.powerwallFailedReads++

	stale := m.powerwallFailedReads >= powerwallStaleAfterReads
	if stale && !m.powerwallMarkedStale && m.canPublish() {
		ctx, cancel := context.WithTimeout(m.ctx, powerwallTimeout)
		defer cancel()
		failures := m.publishPowerwall(ctx, func(powerwallSensor) string { return "unavailable" }, "")
		if failures == "" {
			m.powerwallMarkedStale = true
			m.logger.Warn("Powerwall values are stale, marked unavailable",
				zap.Time("lastGoodReading", m.powerwallLastGood), zap.Int("failedReads", m.powerwallFailedReads),
				zap.String("reason", message))
		} else {
			record.LastError = message + "; " + failures
		}
	}

	m.shadowTracker.UpdatePowerwall(record)
}

// powerwallSite returns the site to read. The lookup is billed, so its outcome
// is kept: a found site for the life of the process, and a lookup that found
// no usable site for powerwallSiteRetry. A failed request is tried again on
// the next read.
func (m *Manager) powerwallSite(ctx context.Context) (int64, error) {
	if m.cfg.EnergySiteID != 0 {
		return m.cfg.EnergySiteID, nil
	}
	if m.powerwallSiteID != 0 {
		return m.powerwallSiteID, nil
	}
	if m.powerwallSiteErr != nil && m.clock().Sub(m.powerwallSiteErrAt) < powerwallSiteRetry {
		return 0, m.powerwallSiteErr
	}

	sites, err := m.powerwall.EnergySites(ctx)
	m.recordUsage()
	if err != nil {
		m.logger.Warn("Powerwall site lookup failed", zap.Error(err))
		return 0, fmt.Errorf("site lookup: %w", err)
	}

	switch len(sites) {
	case 0:
		m.powerwallSiteErr = fmt.Errorf("no Powerwall system on the Tesla account")
	case 1:
		m.powerwallSiteID = sites[0].ID
		m.powerwallSiteErr = nil
		m.logger.Info("Found the Powerwall system", zap.Int64("siteId", sites[0].ID))
		return sites[0].ID, nil
	default:
		ids := make([]string, len(sites))
		for i, site := range sites {
			ids[i] = strconv.FormatInt(site.ID, 10)
		}
		m.powerwallSiteErr = fmt.Errorf("%d Powerwall systems on the account (%s): set TESLA_ENERGY_SITE_ID",
			len(sites), strings.Join(ids, ", "))
	}
	m.powerwallSiteErrAt = m.clock()
	m.logger.Error("Powerwall live status is off until the next site lookup",
		zap.Error(m.powerwallSiteErr), zap.Duration("retryAfter", powerwallSiteRetry))
	return 0, m.powerwallSiteErr
}

// publishPowerwall sends one state per sensor to Home Assistant. One failure
// does not stop the others. lastReading is Tesla's timestamp for the reading,
// added as an attribute when known. It returns the failures, or "" when all
// succeeded or there was nothing to do.
func (m *Manager) publishPowerwall(ctx context.Context, state func(powerwallSensor) string,
	lastReading string) string {
	if m.publisher == nil {
		return ""
	}
	if !m.canPublish() {
		m.logger.Debug("Read-only mode: not publishing Powerwall values",
			zap.String("solarPower", state(powerwallSensors[0])))
		return ""
	}

	var failures []string
	for _, sensor := range powerwallSensors {
		attributes := map[string]interface{}{
			"friendly_name":       sensor.name,
			"unit_of_measurement": sensor.unit,
			"device_class":        sensor.deviceClass,
			"state_class":         "measurement",
		}
		if lastReading != "" {
			attributes["last_reading"] = lastReading
		}
		if err := m.publisher.PublishState(ctx, sensor.entityID, state(sensor), attributes); err != nil {
			m.logger.Warn("Publishing a Powerwall value failed",
				zap.String("entityId", sensor.entityID), zap.Error(err))
			failures = append(failures, fmt.Sprintf("publish %s: %v", sensor.entityID, err))
		}
	}
	return strings.Join(failures, "; ")
}

// canPublish reports whether a publish would reach Home Assistant.
func (m *Manager) canPublish() bool { return m.publisher != nil && !m.readOnly }

// readingAge returns how old a reading is by Tesla's timestamp. ok is false
// when the timestamp is missing or unreadable; such a reading is used as is.
func readingAge(timestamp string, now time.Time) (age time.Duration, ok bool) {
	if timestamp == "" {
		return 0, false
	}
	read, err := time.Parse(time.RFC3339, timestamp)
	if err != nil {
		return 0, false
	}
	return now.Sub(read), true
}

// formatReading rounds a reading for Home Assistant. It never writes "-0".
func formatReading(value float64, decimals int) string {
	scale := math.Pow(10, float64(decimals))
	rounded := math.Round(value*scale) / scale
	if rounded == 0 {
		rounded = 0
	}
	return strconv.FormatFloat(rounded, 'f', decimals, 64)
}
