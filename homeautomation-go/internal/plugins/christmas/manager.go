package christmas

import (
	"context"
	"sync"

	"homeautomation/internal/ha"
	"homeautomation/internal/shadowstate"

	"go.uber.org/zap"
)

// HolidayLightLabelID is the Home Assistant label ID (slug) for holiday lights
const HolidayLightLabelID = ha.HolidayLightLabel

// Manager turns every holiday light off when Christmas mode (input_boolean.christmas)
// turns off. The lighting plugin owns turning holiday lights on, because it knows
// which rooms are on. This plugin never writes input_boolean.christmas: the mode
// belongs to the person who sets it.
type Manager struct {
	ctx           context.Context
	haClient      ha.HAClient
	logger        *zap.Logger
	readOnly      bool
	shadowTracker *shadowstate.ChristmasTracker

	// Subscription helper for automatic shadow state input capture
	subHelper *shadowstate.SubscriptionHelper

	// State tracking
	mu sync.Mutex
}

// NewManager creates a new Christmas lights manager
func NewManager(ctx context.Context, haClient ha.HAClient, logger *zap.Logger, readOnly bool, registry *shadowstate.SubscriptionRegistry) *Manager {
	shadowTracker := shadowstate.NewChristmasTracker()

	return &Manager{
		ctx:           ctx,
		haClient:      haClient,
		logger:        logger.Named("christmas"),
		readOnly:      readOnly,
		shadowTracker: shadowTracker,
		subHelper:     shadowstate.NewSubscriptionHelper(haClient, nil, registry, shadowTracker, "christmas", logger.Named("christmas")),
	}
}

// Start begins monitoring for christmas mode activation
func (m *Manager) Start() error {
	m.logger.Info("Starting Christmas Lights Manager")

	// Subscribe to input_boolean.christmas state changes (shadow inputs captured automatically)
	if err := m.subHelper.SubscribeToEntity("input_boolean.christmas", m.handleChristmasChange); err != nil {
		return err
	}

	// Initialize shadow state with current input values (after subscriptions registered)
	m.subHelper.CaptureInitialInputs()

	m.logger.Info("Christmas Lights Manager started successfully")
	return nil
}

// Stop stops the Christmas Lights Manager and cleans up subscriptions
func (m *Manager) Stop() {
	m.logger.Info("Stopping Christmas Lights Manager")

	// Unsubscribe from all subscriptions
	m.subHelper.UnsubscribeAll()

	m.logger.Info("Christmas Lights Manager stopped")
}

// handleChristmasChange processes input_boolean.christmas state changes
func (m *Manager) handleChristmasChange(entity string, oldState, newState *ha.State) {
	if newState == nil {
		return
	}

	// Shadow state inputs are automatically captured by SubscriptionHelper before this handler runs

	oldStateStr := "nil"
	if oldState != nil {
		oldStateStr = oldState.State
	}
	m.logger.Info("Christmas mode state changed",
		zap.String("old", oldStateStr),
		zap.String("new", newState.State))

	// Only a change into "off" acts; an attribute-only update while off does not.
	if newState.State == "off" && oldStateStr != "off" {
		m.turnOffHolidayLights("Christmas mode turned off")
	}
	// Turning the mode on is handled by the lighting plugin, which turns on the
	// holiday lights in rooms that are on and the ones that belong to no room.
}

// turnOffHolidayLights turns off every light with the holiday_light label.
// A label target reaches lights labelled on the entity, the device or the area.
func (m *Manager) turnOffHolidayLights(reason string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.shadowTracker.SnapshotInputsForAction()

	if m.readOnly {
		m.logger.Info("READ-ONLY: Would turn off lights with label",
			zap.String("label_id", HolidayLightLabelID), zap.String("reason", reason))
		m.shadowTracker.RecordAction("turn_off_holiday_lights", "Would turn off holiday lights: "+reason)
		return
	}

	target := &ha.ServiceTarget{LabelID: []string{HolidayLightLabelID}}
	if err := m.haClient.CallServiceWithTarget(m.ctx, "light", "turn_off", target, nil); err != nil {
		m.logger.Error("Failed to turn off holiday lights",
			zap.String("label_id", HolidayLightLabelID), zap.Error(err))
		m.shadowTracker.RecordAction("turn_off_holiday_lights_failed", reason+": "+err.Error())
		return
	}

	m.logger.Info("Holiday lights turned off",
		zap.String("label_id", HolidayLightLabelID), zap.String("reason", reason))
	m.shadowTracker.RecordAction("turn_off_holiday_lights", "Turned off holiday lights: "+reason)
}

// GetShadowState returns the current shadow state
func (m *Manager) GetShadowState() *shadowstate.ChristmasShadowState {
	return m.shadowTracker.GetState()
}

// Reset re-applies the mode-off rule: while Christmas mode is off, every holiday
// light is turned off. While it is on, the lighting plugin's own Reset turns on
// the holiday lights in rooms that are on, so this plugin does nothing.
func (m *Manager) Reset() error {
	m.logger.Info("Resetting Christmas - checking current state")

	state, err := m.haClient.GetState("input_boolean.christmas")
	if err != nil {
		m.logger.Error("Failed to get input_boolean.christmas state", zap.Error(err))
		return err
	}

	if state.State == "off" {
		m.turnOffHolidayLights("reset while Christmas mode is off")
	} else {
		m.logger.Info("Christmas mode is on; the lighting plugin handles holiday lights")
	}

	m.logger.Info("Successfully reset Christmas")
	return nil
}
