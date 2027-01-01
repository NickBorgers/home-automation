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
	"homeautomation/pkg/ha"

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

	// powerwallNearlyFullPercent is the charge above which an off-grid Powerwall may hold solar back, because it
	// has nowhere to put the power. It is below the real limit on purpose.
	powerwallNearlyFullPercent = 90.0
)

// powerwallReader is the part of the Fleet API client that reads Powerwall
// power flows. Each call is one billed request.
type powerwallReader interface {
	EnergySites(ctx context.Context) ([]teslaapi.EnergySite, error)
	powerwallLiveReader
}

// powerwallLiveReader reads either a Fleet site or a local proxy.
type powerwallLiveReader interface {
	LiveStatus(ctx context.Context, siteID int64) (*teslaapi.SiteLiveStatus, error)
}

// gridAvailabilityWriter is the part of the state manager that takes isGridAvailable.
type gridAvailabilityWriter interface {
	SetBool(key string, value bool) error
}

// Grid states in a live status. Any other state, for example during a
// transition, says nothing certain about the grid.
const (
	gridStatusUp   = "Active"
	gridStatusDown = "Inactive"
)

// statePublisher sets Home Assistant entity states. pkg/ha.StatePublisher
// matches it.
type statePublisher interface {
	PublishState(ctx context.Context, entityID, state string, attributes map[string]interface{}) error
}

// powerwallSensor is one kind of value built from a live status. Each kind is
// published once for the whole house, and once more per site when there are
// several sites.
type powerwallSensor struct {
	suffix      string
	label       string
	unit        string
	deviceClass string
	decimals    int
	value       func(teslaapi.SiteLiveStatus) float64
}

// powerwallSensors lists what each successful read publishes. The tesla_fleet
// prefix keeps these apart from entities a Powerwall integration in Home
// Assistant would create. state_class "measurement" lets Home Assistant keep
// long-term statistics for them.
//
// Charge has no device class because a Powerwall running low is normal operation.
// These entities have no device for a monitoring_ignore label. Sensor health
// skips charge entities whose old battery class persists across an app restart.
var powerwallSensors = []powerwallSensor{
	{"solar_power", "Solar Power", "W", "power", 0, func(s teslaapi.SiteLiveStatus) float64 { return s.SolarPower }},
	{"home_power", "Home Power", "W", "power", 0, func(s teslaapi.SiteLiveStatus) float64 { return s.LoadPower }},
	{"battery_power", "Battery Power", "W", "power", 0,
		func(s teslaapi.SiteLiveStatus) float64 { return s.BatteryPower }},
	{"grid_power", "Grid Power", "W", "power", 0, func(s teslaapi.SiteLiveStatus) float64 { return s.GridPower }},
	{"charge", "Charge", "%", "", 1, func(s teslaapi.SiteLiveStatus) float64 { return s.PercentageCharged }},
}

const powerwallEntityPrefix = "sensor.tesla_fleet_powerwall_"

// powerwallEntity is one Home Assistant entity and the reading it shows.
type powerwallEntity struct {
	sensor   powerwallSensor
	entityID string
	name     string
	status   teslaapi.SiteLiveStatus
	extra    map[string]interface{} // attributes only this entity has
}

// solarMayBeCurtailed reports whether any site may hold solar back on purpose: off grid with nearly full batteries.
// Any grid status other than "Active" counts as off grid, so an unknown status errs toward true.
func solarMayBeCurtailed(readings []teslaapi.SiteLiveStatus) bool {
	for _, r := range readings {
		if r.GridStatus != gridStatusUp && r.PercentageCharged >= powerwallNearlyFullPercent {
			return true
		}
	}
	return false
}

// powerwallEntities lists the entities for a set of sites: the whole-house
// ones, then each site's own when there is more than one site. A site's
// entity id comes from its Tesla name, so it lines up with other integrations
// that name the same system the same way.
func powerwallEntities(sites []teslaapi.EnergySite, total teslaapi.SiteLiveStatus,
	perSite []teslaapi.SiteLiveStatus, local bool) []powerwallEntity {
	source := " (Fleet API)"
	if local {
		source = " (local)"
	}
	var entities []powerwallEntity
	for _, sensor := range powerwallSensors {
		entities = append(entities, powerwallEntity{sensor: sensor, entityID: powerwallEntityPrefix + sensor.suffix,
			name: "Powerwall " + sensor.label + source, status: total})
	}
	if len(sites) < 2 {
		return entities
	}
	slugCounts := make(map[string]int, len(sites))
	for _, site := range sites {
		slugCounts[entitySlug(site.Name, site.ID)]++
	}
	for i, site := range sites {
		if local && site.Name == "" {
			continue
		}
		slug := entitySlug(site.Name, site.ID)
		if !local && slugCounts[slug] > 1 && slug != entitySlug("", site.ID) {
			id := strconv.FormatInt(site.ID, 10)
			if slugCounts[slug+"_"+id] > 0 {
				// Normalized names never contain consecutive underscores.
				slug += "__" + id
			} else {
				slug += "_" + id
			}
		}
		var status teslaapi.SiteLiveStatus
		if i < len(perSite) {
			status = perSite[i]
		}
		for _, sensor := range powerwallSensors {
			entities = append(entities, powerwallEntity{sensor: sensor,
				entityID: powerwallEntityPrefix + slug + "_" + sensor.suffix,
				name:     "Powerwall " + siteLabel(site) + " " + sensor.label + source, status: status})
		}
	}
	return entities
}

// entitySlug turns a site name into an entity id part, the way Home Assistant
// does: lower case, with each run of other characters made one underscore.
// A site without a usable name is named by its id.
func entitySlug(name string, siteID int64) string {
	var b strings.Builder
	pending := false
	for _, r := range strings.ToLower(name) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			if pending && b.Len() > 0 {
				b.WriteByte('_')
			}
			pending = false
			b.WriteRune(r)
		} else {
			pending = true
		}
	}
	if b.Len() == 0 {
		return "site_" + strconv.FormatInt(siteID, 10)
	}
	return b.String()
}

// siteLabel names a site in logs, errors and entity names.
func siteLabel(site teslaapi.EnergySite) string {
	if site.Name != "" {
		return site.Name
	}
	return "site " + strconv.FormatInt(site.ID, 10)
}

// SetStatePublisher gives the manager a way to publish Powerwall values to
// Home Assistant. Without one, the values reach shadow state only.
func (m *Manager) SetStatePublisher(p statePublisher) { m.publisher = p }

// powerwallLoop reads the Powerwall live status at the configured interval,
// starting right away.
func (m *Manager) powerwallLoop(stop <-chan struct{}, interval time.Duration) {
	m.PollPowerwall()

	ticker := time.NewTicker(interval)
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

// PollPowerwall reads every site's live status and publishes the readings.
// Fleet reads cost one request per site, plus one for site discovery.
// A failure at any site publishes no readings: a sum without that site would
// be a wrong number.
func (m *Manager) PollPowerwall() {
	local := m.proxyPowerwall != nil
	if m.proxyConfigErr != nil || (!local && (!m.enabled || m.powerwall == nil)) {
		return
	}

	m.powerwallMu.Lock()
	defer m.powerwallMu.Unlock()

	record := m.GetShadowState().Outputs.Powerwall
	previous := record

	if !local && !m.authorized.Authorized() {
		m.logger.Debug("Skipping Powerwall read: account not authorized yet")
		m.powerwallFailed(record, "tesla account is not authorized")
		return
	}

	readCtx, cancelRead := context.WithTimeout(m.ctx, powerwallTimeout)
	defer cancelRead()

	var sites []teslaapi.EnergySite
	var reader powerwallLiveReader = m.powerwall
	if local {
		changed, err := m.proxyPowerwall.lookupNames(readCtx, m.logger)
		sites = m.proxyPowerwall.sites
		if changed && len(sites) > 1 {
			// Newly named sites may still have values from an earlier process.
			m.powerwallMarkedStale = false
		}
		if err != nil {
			m.logger.Error("Powerwall proxy site name conflict", zap.Error(err))
			m.powerwallFailed(record, err.Error())
			return
		}
		reader = m.proxyPowerwall
	} else {
		var err error
		sites, err = m.powerwallSitesToRead(readCtx)
		if err != nil {
			m.powerwallFailed(record, err.Error())
			return
		}
	}

	var localReadings []localPowerwallReading
	if local && m.detailSamples != nil {
		localReadings = m.readLocalPowerwalls(readCtx, sites)
	}
	readings := make([]teslaapi.SiteLiveStatus, 0, len(sites))
	failure := ""
	for index, site := range sites {
		var status *teslaapi.SiteLiveStatus
		var err error
		if localReadings != nil {
			status, err = localReadings[index].status, localReadings[index].err
		} else {
			status, err = reader.LiveStatus(readCtx, site.ID)
		}
		if !local {
			m.recordUsage()
		}
		if err != nil {
			m.logger.Warn("Powerwall live status failed",
				zap.Int64("siteId", site.ID), zap.String("site", siteLabel(site)), zap.Error(err))
			failure = fmt.Sprintf("live status for %s: %v", siteLabel(site), err)
			if local {
				continue // the other gateways can still report an outage
			}
			break // each Fleet read is billed
		}
		if age, ok := readingAge(status.Timestamp, m.clock()); ok && age > powerwallMaxReadingAge {
			m.logger.Warn("Powerwall reading is too old to publish", zap.Int64("siteId", site.ID),
				zap.String("reading", status.Timestamp), zap.Duration("age", age))
			failure = fmt.Sprintf("live status for %s: reading from %s is too old", siteLabel(site), status.Timestamp)
			if local {
				continue
			}
			break
		}
		readings = append(readings, *status)
	}
	m.updateGridAvailability(readings, failure == "")
	if failure != "" {
		m.powerwallFailed(record, failure)
		return
	}

	total := combineReadings(readings, m.clock())

	m.powerwallLastGood = m.clock()
	m.powerwallFailedReads = 0
	m.powerwallMarkedStale = false

	record.SolarPower = total.SolarPower
	record.HomePower = total.LoadPower
	record.BatteryPower = total.BatteryPower
	record.GridPower = total.GridPower
	record.Charge = total.PercentageCharged
	record.GridStatus = total.GridStatus
	record.LastReading = total.Timestamp
	record.LastUpdate = m.powerwallLastGood
	record.Sites = make([]shadowstate.TeslaPowerwallSite, len(sites))
	for i, site := range sites {
		r := readings[i]
		record.Sites[i] = shadowstate.TeslaPowerwallSite{
			SiteID: site.ID, Name: site.Name,
			SolarPower: r.SolarPower, HomePower: r.LoadPower, BatteryPower: r.BatteryPower,
			GridPower: r.GridPower, Charge: r.PercentageCharged, GridStatus: r.GridStatus,
			LastReading: r.Timestamp,
		}
	}

	publishCtx, cancelPublish := context.WithTimeout(m.ctx, powerwallTimeout)
	defer cancelPublish()
	entities := powerwallEntities(sites, total, readings, local)
	for i := range entities {
		if entities[i].entityID == powerwallEntityPrefix+"solar_power" {
			// The solar watch in the environmental plugin reads these. last_poll changes on every poll, so Home
			// Assistant moves last_updated even when the value stays at 0 W.
			entities[i].extra = map[string]interface{}{
				"solar_may_be_curtailed": solarMayBeCurtailed(readings),
				"last_poll":              m.powerwallLastGood.Format(time.RFC3339),
			}
		}
	}
	record.LastError = m.publishPowerwall(publishCtx, entities,
		func(e powerwallEntity) string { return formatReading(e.sensor.value(e.status), e.sensor.decimals) })
	m.shadowTracker.UpdatePowerwall(record)

	if m.charger != nil {
		m.chargeMu.Lock()
		c := &m.charge
		recheck := c.seen && c.atHome && c.plugged && !c.override &&
			c.battery > energyChargingFloorPercent && c.battery < c.limit
		vehicle := m.GetShadowState().Outputs
		plan := planCharging(m.energyLevel(), c.battery, c.limit, vehicle.ChargeAmpsMax)
		m.chargeMu.Unlock()
		if recheck && vehicle.ChargingState == "Stopped" && plan.action == chargeNow &&
			surplusAmps(previous, record.LastUpdate, plan.amps, 0) == 0 &&
			surplusAmps(record, record.LastUpdate, plan.amps, 0) > 0 {
			m.schedulePollAfter(commandVerificationDelay)
		}
	}

	var requests int64
	if m.client != nil {
		requests = m.client.RequestCount()
	}
	m.logger.Debug("Powerwall live status read",
		zap.Int("sites", len(sites)),
		zap.Float64("solarPower", total.SolarPower),
		zap.Float64("homePower", total.LoadPower),
		zap.Int64("fleetApiRequests", requests),
	)
}

// updateGridAvailability sets isGridAvailable from the sites' grid states. One
// site without the grid is an outage. The grid is up only when every site was
// read and reports it up. Otherwise the last known value stays, so a failed
// read neither starts nor ends an outage.
func (m *Manager) updateGridAvailability(readings []teslaapi.SiteLiveStatus, complete bool) {
	if m.stateManager == nil {
		return
	}
	up, down := complete && len(readings) > 0, false
	for _, r := range readings {
		up = up && r.GridStatus == gridStatusUp
		down = down || r.GridStatus == gridStatusDown
	}
	if !up && !down {
		return
	}
	// SetBool does nothing when the value has not changed.
	if err := m.stateManager.SetBool("isGridAvailable", !down); err != nil {
		m.logger.Error("Failed to set isGridAvailable", zap.Bool("available", !down), zap.Error(err))
	}
}

// combineReadings sums the sites' power flows. Charge is weighted by each
// site's battery size when every site reports it, and a plain average
// otherwise. GridStatus is the first status that is not "Active", so an
// outage at any site shows. Timestamp is the oldest reading's.
func combineReadings(readings []teslaapi.SiteLiveStatus, now time.Time) teslaapi.SiteLiveStatus {
	if len(readings) == 1 {
		return readings[0]
	}
	var total teslaapi.SiteLiveStatus
	var chargeSum, energyLeft, capacity float64
	weighted := true
	var oldest time.Duration
	for _, r := range readings {
		total.SolarPower += r.SolarPower
		total.LoadPower += r.LoadPower
		total.BatteryPower += r.BatteryPower
		total.GridPower += r.GridPower
		energyLeft += r.EnergyLeft
		capacity += r.TotalPackEnergy
		chargeSum += r.PercentageCharged
		if !r.HasEnergyLeft || r.TotalPackEnergy <= 0 {
			weighted = false
		}
		if total.GridStatus == "" || (total.GridStatus == gridStatusUp && r.GridStatus != gridStatusUp) {
			total.GridStatus = r.GridStatus
		}
		if age, ok := readingAge(r.Timestamp, now); ok && (total.Timestamp == "" || age > oldest) {
			oldest = age
			total.Timestamp = r.Timestamp
		}
	}
	if weighted {
		total.PercentageCharged = energyLeft / capacity * 100
	} else {
		total.PercentageCharged = chargeSum / float64(len(readings))
	}
	return total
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
		entities := powerwallEntities(m.knownPowerwallSites(), teslaapi.SiteLiveStatus{}, nil, m.proxyPowerwall != nil)
		var lookupErr error
		if m.proxyPowerwall != nil {
			entities, lookupErr = m.retainedPowerwallEntities(entities)
		}
		failures := m.publishPowerwall(ctx, entities, func(powerwallEntity) string { return "unavailable" })
		if lookupErr != nil {
			m.logger.Warn("Could not list retained Powerwall sensors", zap.Error(lookupErr))
			failures = strings.TrimSpace(failures + " could not list retained Powerwall sensors")
		}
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

// retainedPowerwallEntities includes sensors left in Home Assistant by an
// earlier process, even if a failed proxy cannot report its site name yet.
func (m *Manager) retainedPowerwallEntities(entities []powerwallEntity) ([]powerwallEntity, error) {
	states, err := m.retainedPowerwallStates()
	if err != nil {
		return entities, err
	}
	known := make(map[string]bool, len(entities))
	for _, entity := range entities {
		known[entity.entityID] = true
	}
	for _, state := range states {
		id := strings.TrimPrefix(state.EntityID, powerwallEntityPrefix)
		if known[state.EntityID] {
			continue
		}
		for _, sensor := range powerwallSensors {
			if strings.HasSuffix(id, "_"+sensor.suffix) {
				name, _ := state.Attributes["friendly_name"].(string)
				entities = append(entities, powerwallEntity{sensor: sensor, entityID: state.EntityID, name: name})
				break
			}
		}
	}
	return entities, nil
}

func (m *Manager) retainedPowerwallStates() ([]*ha.State, error) {
	reader, ok := m.publisher.(interface{ GetAllStates() ([]*ha.State, error) })
	if !ok {
		return nil, nil
	}
	states, err := reader.GetAllStates()
	if err != nil {
		return nil, err
	}
	var retained []*ha.State
	for _, state := range states {
		if strings.HasPrefix(state.EntityID, powerwallEntityPrefix) && state.State != "unavailable" {
			retained = append(retained, state)
		}
	}
	return retained, nil
}

// knownPowerwallSites is the site list without a lookup: the configured
// sites, or the ones the last lookup found.
func (m *Manager) knownPowerwallSites() []teslaapi.EnergySite {
	if m.proxyPowerwall != nil {
		return m.proxyPowerwall.sites
	}
	if len(m.cfg.EnergySiteIDs) > 0 {
		return configuredSites(m.cfg.EnergySiteIDs)
	}
	return m.powerwallSites
}

// configuredSites turns configured site ids into sites. They have no names,
// so their entities are named by id.
func configuredSites(ids []int64) []teslaapi.EnergySite {
	sites := make([]teslaapi.EnergySite, len(ids))
	for i, id := range ids {
		sites[i] = teslaapi.EnergySite{ID: id, ResourceType: "battery"}
	}
	return sites
}

// powerwallSitesToRead returns the sites to read. The lookup is billed, so its
// outcome is kept: found sites for the life of the process, and a lookup that
// found none for powerwallSiteRetry. A failed request is tried again on the
// next read.
func (m *Manager) powerwallSitesToRead(ctx context.Context) ([]teslaapi.EnergySite, error) {
	if len(m.cfg.EnergySiteIDs) > 0 {
		return configuredSites(m.cfg.EnergySiteIDs), nil
	}
	if len(m.powerwallSites) > 0 {
		return m.powerwallSites, nil
	}
	if m.powerwallSiteErr != nil && m.clock().Sub(m.powerwallSiteErrAt) < powerwallSiteRetry {
		return nil, m.powerwallSiteErr
	}

	sites, err := m.powerwall.EnergySites(ctx)
	m.recordUsage()
	if err != nil {
		m.logger.Warn("Powerwall site lookup failed", zap.Error(err))
		return nil, fmt.Errorf("site lookup: %w", err)
	}

	if len(sites) == 0 {
		m.powerwallSiteErr = fmt.Errorf("no Powerwall system on the Tesla account")
		m.powerwallSiteErrAt = m.clock()
		m.logger.Error("Powerwall live status is off until the next site lookup",
			zap.Error(m.powerwallSiteErr), zap.Duration("retryAfter", powerwallSiteRetry))
		return nil, m.powerwallSiteErr
	}

	m.powerwallSites = sites
	if len(sites) > 1 {
		// Earlier failures could only mark the aggregate entities unavailable.
		m.powerwallMarkedStale = false
	}
	m.powerwallSiteErr = nil
	names := make([]string, len(sites))
	for i, site := range sites {
		names[i] = fmt.Sprintf("%s (%d)", siteLabel(site), site.ID)
	}
	m.logger.Info("Found the Powerwall systems", zap.Strings("sites", names))
	return sites, nil
}

// publishPowerwall sends one state per entity to Home Assistant. One failure
// does not stop the others. Each entity carries Tesla's timestamp for its reading,
// added as an attribute when known. It returns the failures, or "" when all
// succeeded or there was nothing to do.
func (m *Manager) publishPowerwall(ctx context.Context, entities []powerwallEntity,
	state func(powerwallEntity) string) string {
	if !m.canPublish() {
		if m.publisher != nil {
			m.logger.Debug("Read-only mode: not publishing Powerwall values",
				zap.String("solarPower", state(entities[0])))
		}
		return ""
	}

	var failures []string
	for _, entity := range entities {
		attributes := map[string]interface{}{
			"friendly_name":       entity.name,
			"unit_of_measurement": entity.sensor.unit,
			"state_class":         "measurement",
		}
		if entity.sensor.deviceClass != "" {
			attributes["device_class"] = entity.sensor.deviceClass
		}
		if entity.status.Timestamp != "" {
			attributes["last_reading"] = entity.status.Timestamp
		}
		for key, value := range entity.extra {
			attributes[key] = value
		}
		if err := m.publisher.PublishState(ctx, entity.entityID, state(entity), attributes); err != nil {
			m.logger.Warn("Publishing a Powerwall value failed",
				zap.String("entityId", entity.entityID), zap.Error(err))
			failures = append(failures, fmt.Sprintf("publish %s: %v", entity.entityID, err))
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
