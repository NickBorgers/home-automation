package tesla

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.uber.org/zap"
)

const detailStaleAfter = time.Minute

type detailSample struct {
	siteID int64
	phase  detailPhase
	at     time.Time
	values map[string]detailValue
}

type detailEntry struct {
	suffix  string
	value   detailValue
	attrs   map[string]any
	last    time.Time
	missing bool
	stale   bool
}

func (m *Manager) offerDetail(sample detailSample) {
	select {
	case m.detailSamples <- sample:
	default:
	}
}

func (m *Manager) powerwallVitalsLoop(ctx context.Context, siteID int64) {
	proxy := m.proxyPowerwall
	interval := proxy.interval
	if proxy.detailInterval > 0 {
		interval = min(interval, proxy.detailInterval)
	}
	timer := time.NewTimer(0)
	defer timer.Stop()
	var nextFast, nextSlow time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			started := time.Now()
			values, err := proxy.vitals(ctx, siteID)
			if err != nil && ctx.Err() == nil {
				m.logger.Debug("Powerwall vitals read failed", zap.Int64("siteId", siteID), zap.Error(err))
			}
			at := m.clock()
			if proxy.detailInterval > 0 && !started.Before(nextFast) {
				m.offerDetail(detailSample{siteID, detailFast, at, values})
				nextFast = started.Add(proxy.detailInterval)
			}
			if !started.Before(nextSlow) {
				m.offerDetail(detailSample{siteID, detailSlowVitals, at, values})
				nextSlow = started.Add(proxy.interval)
			}
			timer.Reset(max(0, interval-time.Since(started)))
		}
	}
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
	for index := range m.proxyPowerwall.urls {
		go m.powerwallVitalsLoop(ctx, int64(index+1))
	}
	entries := make(map[string]detailEntry)
	if m.canPublish() {
		m.loadRetainedDetail(entries)
	}
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case sample := <-m.detailSamples:
			writeCtx, cancelWrite := context.WithTimeout(ctx, 5*time.Second)
			m.applyDetail(writeCtx, entries, sample)
			cancelWrite()
		case <-ticker.C:
			writeCtx, cancelWrite := context.WithTimeout(ctx, 5*time.Second)
			m.expireDetail(writeCtx, entries)
			cancelWrite()
		}
	}
}

func (m *Manager) loadRetainedDetail(entries map[string]detailEntry) {
	states, err := m.retainedPowerwallStates()
	if err != nil {
		m.logger.Warn("Could not list retained Powerwall detail sensors", zap.Error(err))
		return
	}
	for _, state := range states {
		id := strings.TrimPrefix(state.EntityID, powerwallEntityPrefix)
		for suffix, spec := range detailSpecs {
			if id != suffix && !strings.HasSuffix(id, "_"+suffix) ||
				spec.phase == detailFast && m.proxyPowerwall.detailInterval == 0 {
				continue
			}
			number, _ := strconv.ParseFloat(state.State, 64)
			attrs := make(map[string]any)
			for _, key := range []string{"friendly_name", "device_class", "unit_of_measurement", "state_class", "alerts"} {
				if value, ok := state.Attributes[key]; ok {
					attrs[key] = value
				}
			}
			entries[state.EntityID] = detailEntry{
				suffix: suffix, value: detailValue{state: state.State, number: number},
				attrs: attrs, last: m.clock(), missing: true,
			}
			break
		}
	}
}

func (m *Manager) applyDetail(ctx context.Context, entries map[string]detailEntry, sample detailSample) {
	base, label := powerwallEntityPrefix, "Powerwall "
	if sample.siteID > 0 && len(m.proxyPowerwall.urls) > 1 {
		name := m.proxyPowerwall.siteName(sample.siteID)
		if name == "" {
			return
		}
		base += entitySlug(name, sample.siteID) + "_"
		label += name + " "
	}
	oldStates, newStates := make(map[string]any), make(map[string]any)
	for suffix, spec := range detailSpecs {
		if spec.phase != sample.phase {
			continue
		}
		id := base + suffix
		entry, exists := entries[id]
		value, good := sample.values[suffix]
		if !good {
			if exists {
				entry.missing = true
				entries[id] = entry
			}
			continue
		}
		if suffix == "home_energy" && exists && entry.value.number > value.number &&
			entry.value.number-value.number < 1 {
			if !entry.stale {
				entry.last, entry.missing = sample.at, false
				entries[id] = entry
				continue
			}
			value = entry.value
		}
		friendly := label
		if strings.HasPrefix(suffix, "inverter_") || spec.class == "temperature" {
			friendly += "Leader "
		}
		attrs := map[string]any{"friendly_name": friendly + strings.ReplaceAll(suffix, "_", " ") + " (local)"}
		if spec.class != "" {
			attrs["device_class"] = spec.class
			attrs["unit_of_measurement"] = detailFormats[spec.class].unit
			attrs["state_class"] = "measurement"
			if spec.class == "energy" {
				attrs["state_class"] = "total_increasing"
			}
		}
		if suffix == "alerts" {
			attrs["alerts"] = value.alerts
		}
		if sample.siteID > 0 {
			switch suffix {
			case "grid_status", "grid_state", "grid_connection", "inverter_state":
				if exists && entry.value.state != value.state {
					oldStates[suffix], newStates[suffix] = entry.value.state, value.state
				}
			case "alerts":
				if !slices.Equal(entry.value.alerts, value.alerts) {
					oldStates[suffix] = append([]string{}, entry.value.alerts...)
					newStates[suffix] = value.alerts
				}
			}
		}
		entries[id] = detailEntry{suffix: suffix, value: value, attrs: attrs, last: sample.at}
		m.publishDetail(ctx, id, value.state, attrs)
	}
	if len(newStates) > 0 {
		logFields := []zap.Field{zap.Int64("siteId", sample.siteID), zap.Any("old", oldStates), zap.Any("new", newStates)}
		for _, suffix := range []string{"grid_voltage_l1", "grid_voltage_l2", "home_voltage_l1", "home_voltage_l2"} {
			voltage, ok := entries[base+suffix]
			if ok && !voltage.stale && m.clock().Sub(voltage.last) < detailStaleAfter {
				rounded, _ := strconv.ParseFloat(voltage.value.state, 64)
				logFields = append(logFields, zap.Float64(suffix, rounded))
			} else {
				logFields = append(logFields, zap.Any(suffix, nil))
			}
		}
		m.logger.Info("Powerwall detail changed", logFields...)
	}
}

func (m *Manager) expireDetail(ctx context.Context, entries map[string]detailEntry) {
	now := m.clock()
	for id, entry := range entries {
		if entry.stale || now.Sub(entry.last) < detailStaleAfter ||
			!entry.missing && detailSpecs[entry.suffix].phase != detailFast {
			continue
		}
		if m.publishDetail(ctx, id, "unavailable", entry.attrs) {
			entry.stale = true
			entries[id] = entry
		}
	}
}

func (m *Manager) publishDetail(ctx context.Context, id, state string, attrs map[string]any) bool {
	if m.canPublish() {
		if err := m.publisher.PublishState(ctx, id, state, attrs); err != nil {
			m.logger.Warn("Could not publish Powerwall detail", zap.String("entity", id), zap.Error(err))
			return false
		}
	}
	return true
}
