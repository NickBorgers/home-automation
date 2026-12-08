package environmental

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"homeautomation/internal/alert"
	"homeautomation/internal/clock"
	"homeautomation/internal/ha"
	"homeautomation/internal/notify"
	"homeautomation/internal/ntfy"
	"homeautomation/internal/shadowstate"

	"go.uber.org/zap"
)

// Freeze watch thresholds. A temperature sensor on a device labelled freeze_watch alerts below
// FreezeAlertBelowF. The cold episode ends at FreezeClearAtF or above. The gap between them keeps a
// sensor that wobbles around the alert line from sending alert after alert.
const (
	FreezeAlertBelowF    = 33.0
	FreezeClearAtF       = 36.0
	FreezeRepeatInterval = 1 * time.Hour
)

// FreezeWatchSensor is a temperature sensor on a device labelled freeze_watch.
type FreezeWatchSensor struct {
	EntityID     string
	DeviceID     string
	FriendlyName string
	Location     string // Place name used in alerts
	ValueF       float64
	Valid        bool
	Freezing     bool // true from a reading below FreezeAlertBelowF until a reading at FreezeClearAtF or above

	// repeatTimer fires the next repeat alert while the sensor stays cold. repeatGen is bumped each time the
	// timer is replaced or cancelled, so a callback that was already running can tell it is stale.
	repeatTimer clock.Timer
	repeatGen   uint64
}

type freezeAction int

const (
	freezeActionNone freezeAction = iota
	freezeActionAlert
	freezeActionRecover
)

// discoverFreezeWatchSensors finds temperature sensors whose device carries the freeze_watch label.
func (m *Manager) discoverFreezeWatchSensors() error {
	states, err := m.haClient.GetAllStates()
	if err != nil {
		return fmt.Errorf("failed to get entity states: %w", err)
	}

	var tempStates []*ha.State
	for _, s := range states {
		if !strings.HasPrefix(s.EntityID, "sensor.") {
			continue
		}
		if deviceClass, _ := s.Attributes["device_class"].(string); deviceClass == "temperature" {
			tempStates = append(tempStates, s)
		}
	}
	if len(tempStates) == 0 {
		return nil
	}

	var errs []error
	entityRegistry, err := m.haClient.GetEntityRegistry()
	if err != nil {
		errs = append(errs, fmt.Errorf("failed to get entity registry: %w", err))
	}
	entityToDevice := make(map[string]string, len(entityRegistry))
	for _, entry := range entityRegistry {
		entityToDevice[entry.EntityID] = entry.DeviceID
	}

	devices, err := m.haClient.GetDevices()
	if err != nil {
		errs = append(errs, fmt.Errorf("failed to get device registry: %w", err))
	}
	labelChecker := ha.NewDeviceLabelChecker(devices)
	deviceNames := make(map[string]string, len(devices))
	for _, d := range devices {
		if d.NameByUser != "" {
			deviceNames[d.ID] = d.NameByUser
		} else {
			deviceNames[d.ID] = d.Name
		}
	}

	var subscribe []string
	m.mu.Lock()
	for _, s := range tempStates {
		deviceID := entityToDevice[s.EntityID]
		if deviceID == "" || !labelChecker.HasLabelIgnoreCase(deviceID, ha.FreezeWatchLabel) {
			continue
		}
		friendlyName, _ := s.Attributes["friendly_name"].(string)
		sensor := &FreezeWatchSensor{
			EntityID:     s.EntityID,
			DeviceID:     deviceID,
			FriendlyName: friendlyName,
			Location:     freezeLocation(deviceNames[deviceID], friendlyName, s.EntityID),
		}
		if v, err := parseTemperatureF(s); err == nil {
			sensor.ValueF = v
			sensor.Valid = true
		}
		m.freezeSensors[s.EntityID] = sensor
		subscribe = append(subscribe, s.EntityID)
		m.logger.Info("Watching temperature sensor for freezing",
			zap.String("entity_id", s.EntityID),
			zap.String("location", sensor.Location))
	}
	m.mu.Unlock()

	for _, entityID := range subscribe {
		if err := m.subHelper.SubscribeToEntity(entityID, m.handleFreezeWatchChange); err != nil {
			m.mu.Lock()
			delete(m.freezeSensors, entityID)
			m.mu.Unlock()
			errs = append(errs, fmt.Errorf("failed to subscribe to %s: %w", entityID, err))
		}
	}
	return errors.Join(errs...)
}

// evaluateFreezeWatchAtStartup alerts at once for any watched sensor that is already cold.
func (m *Manager) evaluateFreezeWatchAtStartup() {
	m.mu.Lock()
	var cold []string
	for entityID, sensor := range m.freezeSensors {
		if sensor.Valid && m.freezeTransitionLocked(sensor) == freezeActionAlert {
			cold = append(cold, entityID)
		}
	}
	m.mu.Unlock()

	m.updateShadowFreezeWatchSensors()
	for _, entityID := range cold {
		m.sendFreezeAlert(entityID, false, 0)
	}
}

// handleFreezeWatchChange processes a new reading from a watched temperature sensor.
// A reading that is not a number (for example "unavailable") changes nothing: it does not mean the space is warm.
func (m *Manager) handleFreezeWatchChange(entityID string, _, newState *ha.State) {
	if newState == nil {
		return
	}
	valueF, err := parseTemperatureF(newState)

	m.mu.Lock()
	sensor, ok := m.freezeSensors[entityID]
	if !ok {
		m.mu.Unlock()
		return
	}
	if err != nil {
		m.mu.Unlock()
		m.logger.Debug("Ignoring non-numeric freeze watch reading",
			zap.String("entity_id", entityID),
			zap.String("state", newState.State))
		return
	}
	sensor.ValueF = valueF
	sensor.Valid = true
	action := m.freezeTransitionLocked(sensor)
	m.mu.Unlock()

	m.updateShadowFreezeWatchSensors()

	switch action {
	case freezeActionAlert:
		m.sendFreezeAlert(entityID, false, 0)
	case freezeActionRecover:
		m.sendFreezeRecovery(entityID)
	}
}

// freezeTransitionLocked moves a sensor into or out of a cold episode. The caller must hold m.mu.
func (m *Manager) freezeTransitionLocked(s *FreezeWatchSensor) freezeAction {
	switch {
	case !s.Freezing && s.ValueF < FreezeAlertBelowF:
		s.Freezing = true
		return freezeActionAlert
	case s.Freezing && s.ValueF >= FreezeClearAtF:
		s.Freezing = false
		cancelFreezeRepeatLocked(s)
		return freezeActionRecover
	}
	return freezeActionNone
}

// cancelFreezeRepeatLocked stops a sensor's repeat timer. The caller must hold m.mu.
func cancelFreezeRepeatLocked(s *FreezeWatchSensor) {
	if s.repeatTimer != nil {
		s.repeatTimer.Stop()
		s.repeatTimer = nil
	}
	s.repeatGen++
}

// armFreezeRepeatLocked schedules the next repeat alert, replacing any earlier timer. The caller must hold m.mu.
func (m *Manager) armFreezeRepeatLocked(s *FreezeWatchSensor) {
	cancelFreezeRepeatLocked(s)
	if m.alertRepeatStopped || !s.Freezing {
		return
	}
	gen := s.repeatGen
	entityID := s.EntityID
	s.repeatTimer = m.clock.AfterFunc(FreezeRepeatInterval, func() {
		m.sendFreezeAlert(entityID, true, gen)
	})
}

// sendFreezeAlert sends an urgent freeze alert and arms the next repeat.
// expectedGen is the repeatGen of the timer that called it; pass 0 for a first alert.
// A stale timer, or a sensor that has warmed up since, sends nothing.
func (m *Manager) sendFreezeAlert(entityID string, repeat bool, expectedGen uint64) {
	m.mu.Lock()
	sensor, ok := m.freezeSensors[entityID]
	if !ok || !sensor.Freezing || m.alertRepeatStopped || (expectedGen != 0 && sensor.repeatGen != expectedGen) {
		m.mu.Unlock()
		return
	}
	location, valueF := sensor.Location, sensor.ValueF
	m.armFreezeRepeatLocked(sensor)
	m.mu.Unlock()

	body := fmt.Sprintf("%s is %.1f°F", location, valueF)
	speech := fmt.Sprintf("Freeze warning. The %s is %.0f degrees. Pipes there could freeze.", location, valueF)
	if repeat {
		body = fmt.Sprintf("%s is still %.1f°F", location, valueF)
		speech = fmt.Sprintf("Freeze warning. The %s is still %.0f degrees.", location, valueF)
	}

	m.logger.Warn("Freeze watch temperature below alert line",
		zap.String("entity_id", entityID),
		zap.Float64("temperature_f", valueF),
		zap.Bool("repeat", repeat))
	m.shadowTracker.RecordFreezeNotice("freeze", body, location)

	m.sendFreezeNotice(entityID, alert.Alert{
		Title:    "Freeze risk",
		Body:     body,
		Speech:   speech,
		Urgency:  notify.UrgencyUrgent,
		Tags:     []string{"warning", "snowflake"},
		Priority: ntfy.PriorityUrgent,
	})
}

// sendFreezeRecovery tells the household that a cold episode is over.
func (m *Manager) sendFreezeRecovery(entityID string) {
	m.mu.Lock()
	sensor, ok := m.freezeSensors[entityID]
	if !ok {
		m.mu.Unlock()
		return
	}
	location, valueF := sensor.Location, sensor.ValueF
	m.mu.Unlock()

	body := fmt.Sprintf("%s is back to %.1f°F", location, valueF)
	m.logger.Info("Freeze watch temperature recovered",
		zap.String("entity_id", entityID),
		zap.Float64("temperature_f", valueF))
	m.shadowTracker.RecordFreezeNotice("resolved", body, location)

	m.sendFreezeNotice(entityID, alert.Alert{
		Title:    "Freeze risk over",
		Body:     body,
		Urgency:  notify.UrgencyDeferable,
		Tags:     []string{"white_check_mark", "snowflake"},
		Priority: ntfy.PriorityDefault,
	})
}

func (m *Manager) sendFreezeNotice(entityID string, a alert.Alert) {
	if m.readOnly {
		m.logger.Info("Skipping freeze notification send in read-only mode",
			zap.String("entity_id", entityID), zap.String("message", a.Body))
		return
	}
	if m.alerter == nil {
		m.logger.Warn("alerter not configured, cannot send freeze notification", zap.String("entity_id", entityID))
		return
	}
	if err := m.alerter.Send(context.Background(), a); err != nil {
		m.logger.Error("Failed to send freeze notification", zap.String("entity_id", entityID), zap.Error(err))
	}
}

// updateShadowFreezeWatchSensors copies the watched sensors into shadow state.
func (m *Manager) updateShadowFreezeWatchSensors() {
	m.mu.Lock()
	data := make([]shadowstate.FreezeWatchSensorData, 0, len(m.freezeSensors))
	for _, s := range m.freezeSensors {
		data = append(data, shadowstate.FreezeWatchSensorData{
			EntityID:     s.EntityID,
			FriendlyName: s.FriendlyName,
			DeviceID:     s.DeviceID,
			Location:     s.Location,
			ValueF:       s.ValueF,
			Valid:        s.Valid,
			Freezing:     s.Freezing,
		})
	}
	m.mu.Unlock()
	m.shadowTracker.UpdateFreezeWatchSensors(data)
}

// parseTemperatureF reads a temperature state as °F. A sensor that reports °C is converted.
func parseTemperatureF(s *ha.State) (float64, error) {
	v, err := strconv.ParseFloat(s.State, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid temperature state %q: %w", s.State, err)
	}
	if unit, _ := s.Attributes["unit_of_measurement"].(string); unit == "°C" {
		v = v*9/5 + 32
	}
	return v, nil
}

var freezeNameSuffix = regexp.MustCompile(`(?i)\s+((air\s+)?temperature(\s+and\s+humidity)?(\s+sensor)?|sensor)$`)

// freezeLocation returns a short place name for a watched sensor. It prefers the device name, then the
// friendly name, then the entity ID. Trailing "Temperature" style words are removed.
func freezeLocation(deviceName, friendlyName, entityID string) string {
	name := strings.TrimSpace(deviceName)
	if name == "" {
		name = strings.TrimSpace(friendlyName)
	}
	if name == "" {
		return entityID
	}
	for i := 0; i < 3; i++ {
		stripped := strings.TrimSpace(freezeNameSuffix.ReplaceAllString(name, ""))
		if stripped == "" || stripped == name {
			break
		}
		name = stripped
	}
	return name
}
