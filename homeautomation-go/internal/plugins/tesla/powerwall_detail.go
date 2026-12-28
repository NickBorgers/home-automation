package tesla

import (
	"context"
	"slices"
	"strings"
	"time"

	"homeautomation/pkg/ha"

	"go.uber.org/zap"
	"golang.org/x/sync/errgroup"
)

const (
	detailStaleAfter      = 60 * time.Second
	detailMaxPollInterval = 40 * time.Second
	detailPublishLimit    = 8
)

var energySuffixes = [...]string{
	"grid_energy_imported", "grid_energy_exported", "solar_energy",
	"battery_energy_discharged", "battery_energy_charged", "home_energy",
}

type detailSample struct {
	siteID   int64
	values   detailValues
	logVolts detailValues
}

type detailEntity struct {
	attrs    map[string]any
	lastGood time.Time
	stale    bool
}

func (m *Manager) powerwallDetailLoop(stop <-chan struct{}) {
	ctx, cancel := context.WithCancel(m.ctx)
	defer cancel()
	go func() {
		select {
		case <-stop:
			cancel()
		case <-ctx.Done():
		}
	}()

	proxy := m.proxyPowerwall
	samples := make(chan detailSample)
	for index := range proxy.urls {
		go m.pollPowerwallVitals(ctx, samples, int64(index+1))
	}
	go m.pollPowerwallCounters(ctx, samples)

	retained := make(chan []*ha.State, 1)
	if m.canPublish() {
		go func() {
			states, err := m.retainedPowerwallEntities()
			if err != nil {
				m.logger.Debug("Could not list retained Powerwall detail entities", zap.Error(err))
			}
			retained <- states
		}()
	}

	started := m.clock()
	entities := make(map[string]detailEntity)
	latest := make(map[int64]detailValues)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case states := <-retained:
			for _, state := range states {
				if _, tracked := entities[state.EntityID]; tracked {
					continue
				}
				id := strings.TrimPrefix(state.EntityID, powerwallEntityPrefix)
				for suffix := range detailSensors {
					if id == suffix || strings.HasSuffix(id, "_"+suffix) {
						name, _ := state.Attributes["friendly_name"].(string)
						entities[state.EntityID] = detailEntity{
							attrs: detailAttributes(suffix, name), lastGood: started,
						}
						break
					}
				}
			}
		case sample := <-samples:
			prefix, site, label := powerwallEntityPrefix, "", "Powerwall "
			if sample.siteID > 0 {
				proxy.namesMu.RLock()
				identity := proxy.sites[sample.siteID-1]
				proxy.namesMu.RUnlock()
				site = siteLabel(identity)
				if len(proxy.urls) > 1 {
					if identity.Name == "" {
						prefix = ""
					} else {
						prefix += entitySlug(identity.Name, identity.ID) + "_"
						label += identity.Name + " "
					}
				}
				if latest[sample.siteID] == nil {
					latest[sample.siteID] = make(detailValues)
				}
				m.logPowerwallDetail(site, sample, latest[sample.siteID])
			}
			if prefix != "" && m.canPublish() {
				publishCtx, done := context.WithTimeout(ctx, 5*time.Second)
				var writes errgroup.Group
				writes.SetLimit(detailPublishLimit)
				now := m.clock()
				for suffix, value := range sample.values {
					entityID := prefix + suffix
					attributes := detailAttributes(suffix, label+detailLabel(suffix))
					if value.alerts != nil {
						attributes["alerts"] = value.alerts
					}
					entities[entityID] = detailEntity{attrs: attributes, lastGood: now}
					writes.Go(func() error {
						m.publishPowerwallDetail(publishCtx, entityID, value.state, attributes)
						return nil
					})
				}
				_ = writes.Wait()
				done()
			}
		case <-ticker.C:
			if !m.canPublish() {
				continue
			}
			publishCtx, done := context.WithTimeout(ctx, 5*time.Second)
			for id, entity := range entities {
				if !entity.stale && m.clock().Sub(entity.lastGood) >= detailStaleAfter {
					entity.stale = m.publishPowerwallDetail(publishCtx, id, "unavailable", entity.attrs)
					entities[id] = entity
				}
			}
			done()
		}
	}
}

func detailAttributes(suffix, name string) map[string]any {
	attributes := map[string]any{"friendly_name": name}
	sensor := detailSensors[suffix]
	if sensor.class != "" {
		attributes["device_class"] = sensor.class
		attributes["unit_of_measurement"] = sensor.unit
		attributes["state_class"] = "measurement"
		if sensor.class == "energy" {
			attributes["state_class"] = "total_increasing"
		}
	} else if suffix == "alerts" {
		attributes["state_class"] = "measurement"
	}
	return attributes
}

func detailLabel(suffix string) string {
	words := strings.Split(suffix, "_")
	for i, word := range words {
		words[i] = strings.ToUpper(word[:1]) + word[1:]
	}
	label := strings.Join(words, " ")
	if strings.HasPrefix(suffix, "inverter_") || detailSensors[suffix].class == "temperature" {
		return "Leader " + label
	}
	return label
}

func (m *Manager) publishPowerwallDetail(ctx context.Context, id, state string, attrs map[string]any) bool {
	if err := m.publisher.PublishState(ctx, id, state, attrs); err != nil {
		m.logger.Debug("Publishing a Powerwall detail value failed", zap.String("entityId", id))
		return false
	}
	return true
}

func (m *Manager) logPowerwallDetail(site string, sample detailSample, latest detailValues) {
	oldValues, newValues := make(map[string]any), make(map[string]any)
	for suffix, value := range sample.values {
		old, known := latest[suffix]
		switch suffix {
		case "grid_status", "grid_state", "grid_connection", "inverter_state":
			if known && old.state != value.state {
				oldValues[suffix], newValues[suffix] = old.state, value.state
			}
		case "alerts":
			if !slices.Equal(old.alerts, value.alerts) {
				oldValues[suffix], newValues[suffix] = old.alerts, value.alerts
			}
		}
		if isPowerwallVoltageContext(suffix) || suffix == "alerts" || suffix == "grid_status" ||
			suffix == "grid_state" || suffix == "grid_connection" || suffix == "inverter_state" {
			latest[suffix] = value
		}
	}
	for suffix, value := range sample.logVolts {
		latest[suffix] = value
	}
	if len(newValues) > 0 {
		m.logger.Info("Powerwall electrical state changed", zap.String("site", site),
			zap.Any("old", oldValues), zap.Any("new", newValues),
			zap.String("grid_voltage_l1", latest["grid_voltage_l1"].state),
			zap.String("grid_voltage_l2", latest["grid_voltage_l2"].state),
			zap.String("home_voltage_l1", latest["home_voltage_l1"].state),
			zap.String("home_voltage_l2", latest["home_voltage_l2"].state))
	}
}

func (m *Manager) pollPowerwallVitals(ctx context.Context, out chan<- detailSample, id int64) {
	proxy := m.proxyPowerwall
	fastInterval := min(proxy.detailInterval, detailMaxPollInterval)
	slowInterval := min(proxy.interval, detailMaxPollInterval)
	nextFast := time.Now()
	nextSlow := nextFast
	wake := time.NewTimer(0)
	defer wake.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-wake.C:
		}
		now := time.Now()
		fast := fastInterval > 0 && !now.Before(nextFast)
		slow := !now.Before(nextSlow)
		if fast {
			nextFast = now.Add(fastInterval - now.Sub(nextFast)%fastInterval)
		}
		if slow {
			nextSlow = now.Add(slowInterval - now.Sub(nextSlow)%slowInterval)
		}
		readCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		values, err := proxy.vitals(readCtx, id, fast, slow)
		cancel()
		if err == nil {
			sample := detailSample{siteID: id, values: values}
			if slow && !fast {
				sample.logVolts = make(detailValues)
				for suffix, value := range values {
					if isPowerwallVoltageContext(suffix) {
						sample.logVolts[suffix] = value
						delete(values, suffix)
					}
				}
			}
			select {
			case out <- sample:
			case <-ctx.Done():
				return
			}
		} else if ctx.Err() == nil {
			m.logger.Debug("Powerwall /vitals read failed", zap.Int64("siteId", id))
		}
		next := nextSlow
		if fastInterval > 0 && nextFast.Before(next) {
			next = nextFast
		}
		wake.Reset(time.Until(next))
	}
}

type proxyEnergyMeter struct {
	Timestamp string   `json:"last_communication_time"`
	Imported  *float64 `json:"energy_imported"`
	Exported  *float64 `json:"energy_exported"`
}

func (m *Manager) pollPowerwallCounters(ctx context.Context, out chan<- detailSample) {
	proxy := m.proxyPowerwall
	ticker := time.NewTicker(min(proxy.interval, detailMaxPollInterval))
	defer ticker.Stop()
	count := len(proxy.urls)
	type counters struct {
		id     int64
		grid   string
		energy [len(energySuffixes)]*float64
	}
	for {
		results := make(chan counters, count)
		for index := range proxy.urls {
			go func(id int64) {
				result := counters{id: id}
				var meters struct {
					Site    proxyEnergyMeter `json:"site"`
					Battery proxyEnergyMeter `json:"battery"`
					Load    proxyEnergyMeter `json:"load"`
					Solar   proxyEnergyMeter `json:"solar"`
				}
				if err := proxy.get(ctx, id, proxyAggregates, &meters); err == nil {
					if age, ok := readingAge(meters.Site.Timestamp, m.clock()); !ok || age <= detailStaleAfter {
						result.energy = [len(energySuffixes)]*float64{
							meters.Site.Imported, meters.Site.Exported, meters.Solar.Exported,
							meters.Battery.Exported, meters.Battery.Imported, meters.Load.Imported,
						}
					}
				}
				result.grid, _ = proxy.gridStatus(ctx, id)
				results <- result
			}(int64(index + 1))
		}
		var totals [len(energySuffixes)]float64
		var included [len(energySuffixes)]int
		gridStatuses := make([]string, count)
		for range count {
			select {
			case <-ctx.Done():
				return
			case result := <-results:
				values := make(detailValues)
				for index, number := range result.energy {
					if number != nil {
						values[energySuffixes[index]] = detailValue{state: formatReading(*number/1000, 3)}
						totals[index] += *number
						included[index]++
					}
				}
				gridStatuses[result.id-1] = result.grid
				if result.grid != "" {
					values["grid_status"] = detailValue{state: result.grid}
				}
				select {
				case out <- detailSample{siteID: result.id, values: values}:
				case <-ctx.Done():
					return
				}
			}
		}
		if count > 1 {
			values := make(detailValues)
			for index, total := range totals {
				if included[index] == count {
					values[energySuffixes[index]] = detailValue{state: formatReading(total/1000, 3)}
				}
			}
			grid := "Active"
			for _, status := range gridStatuses {
				if status == "" {
					grid = ""
					break
				}
				if grid == "Active" {
					grid = status
				}
			}
			if grid != "" {
				values["grid_status"] = detailValue{state: grid}
			}
			select {
			case out <- detailSample{values: values}:
			case <-ctx.Done():
				return
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
