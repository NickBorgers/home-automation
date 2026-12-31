package lighting

import (
	"context"
	"fmt"
	"slices"

	"go.uber.org/zap"
)

// vacuumLightOwner names the vacuum light where held lights are logged.
const vacuumLightOwner = "vacuum light"

func (m *Manager) hasVacuumLights() bool {
	return slices.ContainsFunc(m.config.Rooms, func(r RoomConfig) bool { return r.VacuumLight != nil })
}

// handleVacuumAreaChange turns a room's vacuum light on when the robot comes into one of its areas, and off when
// the robot leaves them. A move between two of its areas changes nothing.
func (m *Manager) handleVacuumAreaChange(key string, oldValue, newValue interface{}) {
	was, _ := oldValue.(string)
	is, _ := newValue.(string)
	for i := range m.config.Rooms {
		room := &m.config.Rooms[i]
		if v := room.VacuumLight; v != nil && slices.Contains(v.Areas, was) != slices.Contains(v.Areas, is) {
			m.updateVacuumLight(room, key)
		}
	}
}

// handleVacuumDarkChange handles dusk and dawn while the robot is near.
func (m *Manager) handleVacuumDarkChange(key string, _, _ interface{}) {
	area, _ := m.stateManager.GetString("robotVacuumArea")
	for i := range m.config.Rooms {
		room := &m.config.Rooms[i]
		if v := room.VacuumLight; v != nil && slices.Contains(v.Areas, area) {
			m.updateVacuumLight(room, key)
		}
	}
}

// updateVacuumLight turns a room's vacuum light on or off, in a room whose conditions turn it off. It does not
// touch the room's other lights, so a light that someone turned on by hand stays on. State handlers run one after
// the other, in the vacuum plugin's loop, so the light commands run on their own goroutine, in order.
func (m *Manager) updateVacuumLight(room *RoomConfig, trigger string) {
	go func() {
		m.vacuumLightMu.Lock()
		defer m.vacuumLightMu.Unlock()
		// Read the state again: a newer change may have come in while this one waited for its turn.
		if action, _ := m.evaluateConditions(room); action != "off" {
			delete(m.vacuumLit, room.HueGroup)
			return // the room is on, or another feature controls it
		}
		if m.vacuumLightActive(room) {
			m.turnOnVacuumLight(m.ctx, room, trigger)
			return
		}
		if m.vacuumLit[room.HueGroup] {
			m.turnOffVacuumLight(room, trigger)
		}
	}()
}

// applyVacuumLight turns on the vacuum light of a room that was just turned off while the robot is near.
func (m *Manager) applyVacuumLight(ctx context.Context, room *RoomConfig, trigger string) {
	m.vacuumLightMu.Lock()
	defer m.vacuumLightMu.Unlock()
	if ctx.Err() == nil && m.vacuumLightActive(room) {
		m.turnOnVacuumLight(ctx, room, trigger)
	}
}

// vacuumLightActive reports whether the robot is in one of the room's areas, it is dark outside, and the room's
// conditions turn it off. It is false when a state cannot be read.
func (m *Manager) vacuumLightActive(room *RoomConfig) bool {
	if room.VacuumLight == nil {
		return false
	}
	if dark, err := m.stateManager.GetBool("isDarkOutside"); err != nil || !dark {
		return false
	}
	area, err := m.stateManager.GetString("robotVacuumArea")
	if err != nil || !slices.Contains(room.VacuumLight.Areas, area) {
		return false
	}
	action, _ := m.evaluateConditions(room)
	return action == "off"
}

// turnOnVacuumLight needs vacuumLightMu.
func (m *Manager) turnOnVacuumLight(ctx context.Context, room *RoomConfig, trigger string) {
	v := room.VacuumLight
	reason := fmt.Sprintf("Vacuum light on at %g%%: %v", v.BrightnessPct, v.Lights)
	if !m.readOnly {
		data := map[string]interface{}{"entity_id": v.Lights, "brightness_pct": v.BrightnessPct}
		if v.Kelvin > 0 {
			data["color_temp_kelvin"] = v.Kelvin
		}
		if err := m.haClient.CallService(ctx, "light", "turn_on", data); err != nil {
			m.logger.Error("Failed to turn on vacuum light", zap.String("room", room.HueGroup), zap.Error(err))
			return
		}
	}
	m.vacuumLit[room.HueGroup] = true
	m.logger.Info("Vacuum light on", zap.String("room", room.HueGroup), zap.Strings("lights", v.Lights),
		zap.Float64("brightness_pct", v.BrightnessPct), zap.Bool("read_only", m.readOnly))
	m.recordAction(room.HueGroup, "vacuum_light", reason, "", false, trigger)
}

// turnOffVacuumLight turns the vacuum lights off. A light that another feature keeps on is left on, and the away
// night light goes back to its own level. It needs vacuumLightMu.
func (m *Manager) turnOffVacuumLight(room *RoomConfig, trigger string) {
	off := room.VacuumLight.Lights
	var night []string
	if room.AwayNightLight != nil && m.awayNightLightActive() {
		night = room.AwayNightLight.Lights
		off = without(off, night)
	}
	if m.lightHolds != nil {
		for light := range m.lightHolds.HeldEntities(m.clock.Now()) {
			off = without(off, []string{light})
		}
	}
	if !m.readOnly {
		if len(off) > 0 {
			if err := m.haClient.CallService(m.ctx, "light", "turn_off", map[string]interface{}{"entity_id": off}); err != nil {
				m.logger.Error("Failed to turn off vacuum light", zap.String("room", room.HueGroup), zap.Error(err))
				return
			}
		}
		if len(night) > 0 {
			m.turnOnAwayNightLight(m.ctx, room, night)
		}
	}
	delete(m.vacuumLit, room.HueGroup)
	m.logger.Info("Vacuum light off", zap.String("room", room.HueGroup), zap.Strings("lights", off),
		zap.Bool("read_only", m.readOnly))
	m.recordAction(room.HueGroup, "turn_off", fmt.Sprintf("Vacuum light off: %v", off), "", true, trigger)
}

// without returns the entries of list that are not in drop.
func without(list, drop []string) []string {
	var out []string
	for _, s := range list {
		if !slices.Contains(drop, s) {
			out = append(out, s)
		}
	}
	return out
}
