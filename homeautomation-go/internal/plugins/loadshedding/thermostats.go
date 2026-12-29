package loadshedding

import (
	"context"
	"fmt"
	"time"

	"homeautomation/internal/ha"
	"homeautomation/internal/shadowstate"

	"go.uber.org/zap"
)

// thermostatClaim names the controller that currently owns a thermostat zone.
type thermostatClaim string

// The claims, from highest priority to lowest. A controller never calls a thermostat
// service itself. It asks the arbiter, and the arbiter records the policy claim for each zone.
const (
	// claimWindowsOpen keeps the zone off while the windows-open helper is on.
	claimWindowsOpen thermostatClaim = "windows_open"
	// claimWindowsRecovery returns the zone to its target in steps after the windows close.
	// The target is the restricted band while load shedding is engaged, else the comfort target.
	claimWindowsRecovery thermostatClaim = "windows_recovery"
	// claimGradualHeat raises the target of a cold zone in steps, with the same recovery and
	// the same goals (gradual_heat.go).
	claimGradualHeat thermostatClaim = "gradual_heat"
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
// thermostat hold switch. The controllers (load shedding, preconditioning and windows-open
// mode) decide what they want and call the arbiter. The arbiter sends the commands and
// records policy claims for shadow state without verifying that those claims match device state.
//
// A zone that a windows claim owns is invisible to the other controllers: assign,
// setHolds, setBand and anyHoldOn skip it. Windows-open mode decides for that zone, on
// each pass, from the current inputs (see windows.go).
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

	// releasedAt maps a climate entity to the time of its last hold release by this app.
	releasedAt map[string]time.Time

	// shedTargets maps a climate entity to the last targets that load shedding wrote to it.
	shedTargets map[string]shadowstate.SavedSetpoint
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
		releasedAt:    make(map[string]time.Time, len(thermostatZones)),
		shedTargets:   make(map[string]shadowstate.SavedSetpoint, len(thermostatZones)),
	}
	a.assign(claimSchedule)
	return a
}

// windowsOwned reports whether a windows claim owns the zone.
func (a *thermostatArbiter) windowsOwned(climate string) bool {
	owner := a.owner[climate]
	return owner == claimWindowsOpen || owner == claimWindowsRecovery || owner == claimGradualHeat
}

// assign records claim as the owner of every zone that no windows claim owns.
func (a *thermostatArbiter) assign(claim thermostatClaim) {
	for _, zone := range thermostatZones {
		if !a.windowsOwned(zone.climate) {
			a.owner[zone.climate] = claim
		}
	}
	a.recordOwners()
}

// assignZone records claim as the owner of one zone.
func (a *thermostatArbiter) assignZone(climate string, claim thermostatClaim) {
	if a.owner[climate] == claim {
		return
	}
	a.owner[climate] = claim
	a.recordOwners()
}

func (a *thermostatArbiter) recordOwners() {
	owners := make(map[string]string, len(thermostatZones))
	for _, zone := range thermostatZones {
		owners[zone.climate] = string(a.owner[zone.climate])
	}
	a.shadowTracker.RecordThermostatOwners(owners)
}

// holdEntities returns the hold switches of the zones that no windows claim owns.
func (a *thermostatArbiter) holdEntities() []string {
	entities := make([]string, 0, len(thermostatZones))
	for _, zone := range thermostatZones {
		if !a.windowsOwned(zone.climate) {
			entities = append(entities, zone.hold)
		}
	}
	return entities
}

// climateEntities returns the climate entities of the zones that no windows claim owns.
func (a *thermostatArbiter) climateEntities() []string {
	entities := make([]string, 0, len(thermostatZones))
	for _, zone := range thermostatZones {
		if !a.windowsOwned(zone.climate) {
			entities = append(entities, zone.climate)
		}
	}
	return entities
}

// setHolds turns the hold switches on or off. With a hold on, the thermostat's own
// schedule cannot replace the setpoints. With the hold off, the schedule resumes.
func (a *thermostatArbiter) setHolds(on bool) error {
	entities := a.holdEntities()
	if a.readOnly || len(entities) == 0 {
		return nil
	}
	if !on {
		for _, climate := range a.climateEntities() {
			a.releasedAt[climate] = time.Now()
		}
	}
	return a.haClient.CallService(a.ctx, "switch", switchService(on), map[string]interface{}{
		"entity_id": entities,
	})
}

// setZoneHold turns the hold switch of one zone on or off.
func (a *thermostatArbiter) setZoneHold(zone thermostatZone, on bool) error {
	if a.readOnly {
		return nil
	}
	if !on {
		a.releasedAt[zone.climate] = time.Now()
	}
	return a.haClient.CallService(a.ctx, "switch", switchService(on), map[string]interface{}{
		"entity_id": zone.hold,
	})
}

// holdOn reports whether the hold switch of one zone is on.
func (a *thermostatArbiter) holdOn(zone thermostatZone) (bool, error) {
	state, err := a.haClient.GetState(zone.hold)
	if err != nil {
		return false, err
	}
	return state.State == "on", nil
}

func switchService(on bool) string {
	if on {
		return "turn_on"
	}
	return "turn_off"
}

// setMode sets the HVAC mode of one zone. "off" stops heating and cooling.
func (a *thermostatArbiter) setMode(climate, mode string) error {
	if a.readOnly {
		return nil
	}
	return a.haClient.CallService(a.ctx, "climate", "set_hvac_mode", map[string]interface{}{
		"entity_id": climate,
		"hvac_mode": mode,
	})
}

// anyHoldOn reports whether at least one hold switch is on, among the zones that no
// windows claim owns. A hold of a windows-owned zone says nothing about the other controllers.
func (a *thermostatArbiter) anyHoldOn() (bool, error) {
	anyOn := false
	for _, zone := range thermostatZones {
		if a.windowsOwned(zone.climate) {
			continue
		}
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

// stillShed reports whether a released zone still shows the targets that load shedding wrote.
// Those are not its schedule targets, however new the report is. A schedule can have the same
// targets, so the answer is no once releaseWatch has passed since the release.
func (a *thermostatArbiter) stillShed(reported shadowstate.SavedSetpoint) bool {
	shed, ok := a.shedTargets[reported.EntityID]
	releasedAt, released := a.releasedAt[reported.EntityID]
	if !ok || !released || time.Since(releasedAt) > releaseWatch {
		return false
	}
	switch reported.HVACMode {
	case "heat", "cool":
		target := reported.TargetTemp
		return target != 0 && (target == shed.TargetTemp || target == shed.TargetLow || target == shed.TargetHigh)
	case "heat_cool", "auto":
		return reported.TargetLow == shed.TargetLow && reported.TargetHigh == shed.TargetHigh
	}
	return false
}

// setBand sets the same low and high targets on every zone in one call.
func (a *thermostatArbiter) setBand(low, high float64) error {
	entities := a.climateEntities()
	if a.readOnly || len(entities) == 0 {
		return nil
	}
	for _, climate := range entities {
		a.shedTargets[climate] = shadowstate.SavedSetpoint{EntityID: climate, TargetLow: low, TargetHigh: high}
	}
	return a.haClient.CallService(a.ctx, "climate", "set_temperature", map[string]interface{}{
		"entity_id":        entities,
		"target_temp_low":  low,
		"target_temp_high": high,
	})
}

// setSetpoint sends the targets in sp to its zone. The mode in sp selects the fields:
// one target for "heat" and "cool", a low and a high target for "heat_cool" and "auto".
// It does not change the mode of the thermostat.
func (a *thermostatArbiter) setSetpoint(sp shadowstate.SavedSetpoint) error {
	return a.setSetpointWithMode(sp, "")
}

func (a *thermostatArbiter) setSetpointWithMode(sp shadowstate.SavedSetpoint, mode string) error {
	if a.readOnly {
		return nil
	}
	data := map[string]interface{}{
		"entity_id": sp.EntityID,
	}
	if mode != "" {
		data["hvac_mode"] = mode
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
