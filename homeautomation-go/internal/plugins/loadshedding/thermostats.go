package loadshedding

import (
	"context"
	"fmt"

	"homeautomation/internal/ha"
	"homeautomation/internal/shadowstate"

	"go.uber.org/zap"
)

// thermostatClaim names the controller that currently owns a thermostat zone.
type thermostatClaim string

// The claims, from highest priority to lowest. A controller never calls a thermostat
// service itself. It asks the arbiter, and the arbiter records the policy claim for each zone.
const (
	// claimLoadShedding holds the zone at the restricted band while load shedding is engaged.
	claimLoadShedding thermostatClaim = "load_shedding"
	// claimPreconditioning shifts the setpoints in steps while energy is abundant.
	claimPreconditioning thermostatClaim = "preconditioning"
	// claimCoasting keeps a widened band after a preconditioning run, so the equipment stays idle.
	claimCoasting thermostatClaim = "preconditioning_coast"
	// claimSchedule means the arbiter records no policy claim by either controller.
	claimSchedule thermostatClaim = "schedule"
)

// thermostatZone pairs a climate entity with the switch that holds its setpoints.
type thermostatZone struct {
	climate string
	hold    string
}

// thermostatZones lists the zones the arbiter controls.
var thermostatZones = []thermostatZone{
	{climate: climateHouse, hold: thermostatHoldHouse},
	{climate: climateSuite, hold: thermostatHoldSuite},
}

// thermostatArbiter is the only code in this plugin that calls a climate service or a
// thermostat hold switch. The controllers (load shedding and preconditioning) decide what
// they want and call the arbiter. The arbiter sends the commands and records policy claims
// for shadow state without verifying that those claims match device state.
//
// The arbiter has no lock of its own. Every method must be called with Manager.mu held.
type thermostatArbiter struct {
	ctx           context.Context
	haClient      ha.HAClient
	logger        *zap.Logger
	readOnly      bool
	shadowTracker *shadowstate.LoadSheddingTracker

	// owner maps a climate entity to its last recorded policy claim.
	owner map[string]thermostatClaim
}

func newThermostatArbiter(ctx context.Context, haClient ha.HAClient, logger *zap.Logger, readOnly bool,
	shadowTracker *shadowstate.LoadSheddingTracker) *thermostatArbiter {
	a := &thermostatArbiter{
		ctx:           ctx,
		haClient:      haClient,
		logger:        logger,
		readOnly:      readOnly,
		shadowTracker: shadowTracker,
		owner:         make(map[string]thermostatClaim, len(thermostatZones)),
	}
	a.assign(claimSchedule)
	return a
}

// assign records the policy claim for every zone.
func (a *thermostatArbiter) assign(claim thermostatClaim) {
	owners := make(map[string]string, len(thermostatZones))
	for _, zone := range thermostatZones {
		a.owner[zone.climate] = claim
		owners[zone.climate] = string(claim)
	}
	a.shadowTracker.RecordThermostatOwners(owners)
}

// holdEntities returns the hold switches of the zones.
func (a *thermostatArbiter) holdEntities() []string {
	entities := make([]string, 0, len(thermostatZones))
	for _, zone := range thermostatZones {
		entities = append(entities, zone.hold)
	}
	return entities
}

// climateEntities returns the climate entities of the zones.
func (a *thermostatArbiter) climateEntities() []string {
	entities := make([]string, 0, len(thermostatZones))
	for _, zone := range thermostatZones {
		entities = append(entities, zone.climate)
	}
	return entities
}

// setHolds turns the hold switches on or off. With a hold on, the thermostat's own
// schedule cannot replace the setpoints. With the hold off, the schedule resumes.
func (a *thermostatArbiter) setHolds(on bool) error {
	if a.readOnly {
		return nil
	}
	service := "turn_off"
	if on {
		service = "turn_on"
	}
	return a.haClient.CallService(a.ctx, "switch", service, map[string]interface{}{
		"entity_id": a.holdEntities(),
	})
}

// anyHoldOn reports whether at least one hold switch is on.
func (a *thermostatArbiter) anyHoldOn() (bool, error) {
	anyOn := false
	for _, zone := range thermostatZones {
		state, err := a.haClient.GetState(zone.hold)
		if err != nil {
			return false, fmt.Errorf("failed to get thermostat hold state for %s: %w", zone.hold, err)
		}
		if state.State == "on" {
			anyOn = true
		}
	}
	return anyOn, nil
}

// setBand sets the same low and high targets on every zone in one call.
func (a *thermostatArbiter) setBand(low, high float64) error {
	if a.readOnly {
		return nil
	}
	return a.haClient.CallService(a.ctx, "climate", "set_temperature", map[string]interface{}{
		"entity_id":        a.climateEntities(),
		"target_temp_low":  low,
		"target_temp_high": high,
	})
}

// setSetpoint sends the targets in sp to its zone. The mode in sp selects the fields:
// one target for "heat" and "cool", a low and a high target for "heat_cool" and "auto".
// It does not change the mode of the thermostat.
func (a *thermostatArbiter) setSetpoint(sp shadowstate.SavedSetpoint) error {
	if a.readOnly {
		return nil
	}
	data := map[string]interface{}{
		"entity_id": sp.EntityID,
	}
	switch sp.HVACMode {
	case "heat", "cool":
		data["temperature"] = sp.TargetTemp
	case "heat_cool", "auto":
		data["target_temp_low"] = sp.TargetLow
		data["target_temp_high"] = sp.TargetHigh
	}
	if err := a.haClient.CallService(a.ctx, "climate", "set_temperature", data); err != nil {
		return fmt.Errorf("failed to set temperature for %s: %w", sp.EntityID, err)
	}
	return nil
}

// readSetpoint reads the reported mode and targets of one zone. The second result is the
// raw state, for callers that need other attributes such as current_temperature.
func (a *thermostatArbiter) readSetpoint(entityID string) (shadowstate.SavedSetpoint, *ha.State, error) {
	sp := shadowstate.SavedSetpoint{EntityID: entityID}
	state, err := a.haClient.GetState(entityID)
	if err != nil {
		return sp, nil, err
	}
	sp.HVACMode = state.State
	switch sp.HVACMode {
	case "heat", "cool":
		if temp, ok := state.Attributes["temperature"].(float64); ok {
			sp.TargetTemp = temp
		}
	case "heat_cool", "auto":
		if low, ok := state.Attributes["target_temp_low"].(float64); ok {
			sp.TargetLow = low
		}
		if high, ok := state.Attributes["target_temp_high"].(float64); ok {
			sp.TargetHigh = high
		}
	}
	return sp, state, nil
}
