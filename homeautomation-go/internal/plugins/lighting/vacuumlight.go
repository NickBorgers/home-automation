package lighting

import (
	"context"
	"fmt"
	"maps"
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

// updateVacuumLight turns a room's vacuum light on or off, in a room whose conditions turn it off. The handlers run
// in the vacuum plugin's loop, so the light commands run on their own goroutine, one at a time.
func (m *Manager) updateVacuumLight(room *RoomConfig, trigger string) {
	go func() {
		m.vacuumLightMu.Lock()
		defer m.vacuumLightMu.Unlock()
		ctx, done := m.vacuumLightContext(room)
		defer done()
		// Read the state only now: a newer change may have come in while this one waited for its turn.
		if action, _ := m.evaluateConditions(room); action != "off" {
			delete(m.vacuumTaken, room.HueGroup)
			return // the room is on, or another feature controls it
		}
		if m.vacuumLightActive(room) {
			m.turnOnVacuumLight(ctx, room, m.freeVacuumLights(room), trigger)
			return
		}
		m.turnOffVacuumLight(ctx, room, trigger)
	}()
}

// applyVacuumLight sets the vacuum light of a room that was just turned off. kept means that the turn-off left the
// vacuum lights on. They can still have the level of the room that was on, so they get the vacuum light's level,
// or they turn off when the robot has left in the meantime.
func (m *Manager) applyVacuumLight(roomCtx context.Context, room *RoomConfig, kept bool, trigger string) {
	m.vacuumLightMu.Lock()
	defer m.vacuumLightMu.Unlock()
	if roomCtx.Err() != nil {
		return
	}
	if kept {
		m.vacuumTaken[room.HueGroup] = m.withoutHeld(room.VacuumLight.Lights)
	}
	if m.vacuumLightActive(room) {
		m.turnOnVacuumLight(roomCtx, room, m.withoutHeld(room.VacuumLight.Lights), trigger)
		return
	}
	m.turnOffVacuumLight(roomCtx, room, trigger)
}

// vacuumLightContext returns a context for one vacuum light command. cancelVacuumLight ends it.
func (m *Manager) vacuumLightContext(room *RoomConfig) (context.Context, func()) {
	ctx, cancel := context.WithCancel(m.ctx)
	m.vacuumCancelsMu.Lock()
	m.vacuumCancels[room.HueGroup] = cancel
	m.vacuumCancelsMu.Unlock()
	return ctx, cancel
}

// cancelVacuumLight stops a vacuum light command that still retries, so it cannot arrive after the room
// is on or another feature controls it.
func (m *Manager) cancelVacuumLight(room *RoomConfig) {
	m.vacuumCancelsMu.Lock()
	defer m.vacuumCancelsMu.Unlock()
	if cancel := m.vacuumCancels[room.HueGroup]; cancel != nil {
		cancel()
	}
}

// freeVacuumLights returns the room's vacuum lights that nobody uses: lights that are off, and lights that are on
// only as this room's away night light or because the plugin took them earlier. A light that someone turned on by
// hand is left alone. A light whose state cannot be read counts as in use.
func (m *Manager) freeVacuumLights(room *RoomConfig) []string {
	ours := slices.Clone(m.vacuumTaken[room.HueGroup])
	if room.AwayNightLight != nil && m.awayNightLightActive() {
		ours = append(ours, room.AwayNightLight.Lights...)
	}
	var free []string
	for _, light := range m.withoutHeld(room.VacuumLight.Lights) {
		st, err := m.haClient.GetState(light)
		if slices.Contains(ours, light) || (err == nil && st != nil && st.State != "on") {
			free = append(free, light)
		}
	}
	return free
}

// withoutHeld drops the lights that another feature holds.
func (m *Manager) withoutHeld(lights []string) []string {
	if m.lightHolds == nil {
		return lights
	}
	return without(lights, slices.Collect(maps.Keys(m.lightHolds.HeldEntities(m.clock.Now()))))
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

// turnOnVacuumLight turns the given lights on and notes that they must turn off later. It notes this first, so a
// command that fails after it reached the light is still undone. It needs vacuumLightMu.
func (m *Manager) turnOnVacuumLight(ctx context.Context, room *RoomConfig, lights []string, trigger string) {
	if len(lights) == 0 {
		return
	}
	v := room.VacuumLight
	m.vacuumTaken[room.HueGroup] = lights
	if !m.readOnly {
		data := map[string]interface{}{"entity_id": lights, "brightness_pct": v.BrightnessPct}
		if v.Kelvin > 0 {
			data["color_temp_kelvin"] = v.Kelvin
		}
		if err := m.haClient.CallService(ctx, "light", "turn_on", data); err != nil {
			m.logger.Error("Failed to turn on vacuum light", zap.String("room", room.HueGroup), zap.Error(err))
			return
		}
	}
	m.logger.Info("Vacuum light on", zap.String("room", room.HueGroup), zap.Strings("lights", lights),
		zap.Float64("brightness_pct", v.BrightnessPct), zap.Bool("read_only", m.readOnly))
	m.recordAction(room.HueGroup, "vacuum_light", fmt.Sprintf("Vacuum light on at %g%%: %v", v.BrightnessPct, lights),
		"", false, trigger)
}

// turnOffVacuumLight turns off the lights that the vacuum light took. A light that another feature holds by now
// stays on, and the away night light goes back to its own level. It needs vacuumLightMu.
func (m *Manager) turnOffVacuumLight(ctx context.Context, room *RoomConfig, trigger string) {
	taken := m.vacuumTaken[room.HueGroup]
	if len(taken) == 0 {
		return
	}
	off := m.withoutHeld(taken)
	var night []string
	if room.AwayNightLight != nil && m.awayNightLightActive() {
		night = m.withoutHeld(room.AwayNightLight.Lights)
		off = without(off, night)
	}
	if !m.readOnly {
		if len(off) > 0 {
			if err := m.haClient.CallService(ctx, "light", "turn_off", map[string]interface{}{"entity_id": off}); err != nil {
				m.logger.Error("Failed to turn off vacuum light", zap.String("room", room.HueGroup), zap.Error(err))
				return
			}
		}
		if len(night) > 0 {
			m.turnOnAwayNightLight(ctx, room, night)
		}
	}
	delete(m.vacuumTaken, room.HueGroup)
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
