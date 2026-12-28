package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"sync"
	"testing"
	"time"

	"homeautomation/internal/config"
	"homeautomation/internal/ha"
	"homeautomation/internal/plugins/loadshedding"
	"homeautomation/internal/shadowstate"
	"homeautomation/internal/state"
	"homeautomation/internal/testlogger"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ============================================================================
// Windows-open mode
//
// Story: "When I open the windows I turn on one helper. Heating and cooling
// stop. When I close the windows I turn the helper off. Each thermostat then
// returns to its target in small steps, so the heat pump recovers without a
// large gap between the room and the target."
//
// Invariants:
//   - While the helper is on, every thermostat that was running is off, at any
//     energy level.
//   - During recovery a target is never more than two degrees beyond the room
//     temperature in the direction that makes the equipment run.
//   - Recovery ends with the thermostat on, at its comfort target (or at the
//     restricted band while load shedding is engaged), and the hold released
//     when no other controller needs it. HVAC is never left off.
//   - Preconditioning does not run while the windows are open or recover.
//   - A restart changes none of this.
//   - Without the helpers, nothing changes.
//
// The thermostats, targets and room temperatures below are made-up examples.
// ============================================================================

const (
	windowsHelper        = "input_boolean.hvac_windows_open"
	windowsComfortHelper = "input_text.hvac_windows_comfort"
	windowsPoll          = 40 * time.Millisecond
)

// hvacSimZone is one simulated thermostat zone.
type hvacSimZone struct {
	climate string
	hold    string
	dual    bool // true: low and high targets; false: one target
	onMode  string
	modes   []string
	mode    string
	low     float64
	high    float64
	temp    float64
	room    float64
	holdOn  bool
	// pendingOff is true when an "off" command was accepted but is not applied yet.
	pendingOff bool
	// dropNextTarget makes a running zone accept its next target without applying it.
	dropNextTarget bool
	enableHeatGap  float64
	// schedule is the low target that the thermostat's own schedule sets when the hold
	// is released. Zero keeps the last commanded target.
	schedule float64
}

// hvacSim is a small thermostat simulator. It applies climate and hold-switch service
// calls to the mock HA states, so the plugin sees reports like those of a real thermostat.
type hvacSim struct {
	server *MockHAServer

	mu    sync.Mutex
	zones []*hvacSimZone
	// delayOff makes the simulator accept "off" commands without applying them.
	// deliverPendingOff applies them later.
	delayOff bool
	// dropWhileOff makes the simulator ignore a target that arrives while the zone is off.
	dropWhileOff   bool
	rejectCombined bool
	// rejectAll makes the simulator fail every target command.
	rejectAll     bool
	minHeatTarget float64
	// ignoreCombined makes the simulator accept a combined mode and target command
	// without applying it.
	ignoreCombined bool
	// maxHeatGap and maxCoolGap record the largest distance between a written target
	// and the room temperature, in the direction that makes the equipment run.
	maxHeatGap float64
	maxCoolGap float64
	writes     int
	// releaseGap is the largest heating gap that a schedule caused at the release of a hold.
	releaseGap float64
	// failSwitch counts the commands to fail, by service and entity, such as "turn_on switch.x".
	failSwitch map[string]int
	// switchOn is the last applied state of each commanded switch.
	switchOn map[string]bool
}

func newHVACSim(server *MockHAServer, mode string) *hvacSim {
	sim := &hvacSim{server: server, maxHeatGap: math.Inf(-1), maxCoolGap: math.Inf(-1),
		failSwitch: map[string]int{}, switchOn: map[string]bool{}}
	for _, z := range []struct{ climate, hold string }{
		{"climate.most_of_house_thermostat", "switch.most_of_house_thermostat_hold"},
		{"climate.primary_suite_thermostat", "switch.primary_suite_thermostat_hold"},
	} {
		zone := &hvacSimZone{climate: z.climate, hold: z.hold, onMode: mode, mode: mode, room: 72}
		zone.modes = []string{"off", mode}
		switch mode {
		case "heat":
			zone.temp, zone.room = 70, 70
		case "cool":
			zone.temp, zone.room = 74, 74
		default:
			zone.dual, zone.low, zone.high = true, 70, 74
		}
		sim.zones = append(sim.zones, zone)
		server.SetState(zone.hold, "off", nil)
		sim.publish(zone)
	}

	server.SetServiceResponder("climate", "set_hvac_mode", func(call ServiceCall) (interface{}, error) {
		mode, _ := call.ServiceData["hvac_mode"].(string)
		var modeErr error
		sim.forZones(call, func(zone *hvacSimZone) {
			if !slices.Contains(zone.modes, mode) {
				modeErr = fmt.Errorf("unsupported mode %s", mode)
				return
			}
			if mode == "off" && sim.delayOff {
				zone.pendingOff = true
				return
			}
			zone.setMode(mode)
			sim.publish(zone)
		})
		return nil, modeErr
	})
	server.SetServiceResponder("climate", "set_temperature", func(call ServiceCall) (interface{}, error) {
		mode, _ := call.ServiceData["hvac_mode"].(string)
		var modeErr error
		sim.forZones(call, func(zone *hvacSimZone) {
			if sim.rejectAll {
				modeErr = fmt.Errorf("thermostat service is not reachable")
				return
			}
			if sim.minHeatTarget != 0 {
				low, ok := call.ServiceData["target_temp_low"].(float64)
				if !ok && (mode == "heat" || (mode == "" && zone.onMode == "heat")) {
					low, ok = call.ServiceData["temperature"].(float64)
				}
				if ok && low < sim.minHeatTarget {
					modeErr = fmt.Errorf("heating target %.0f is below minimum %.0f", low, sim.minHeatTarget)
					return
				}
			}
			if mode != "" && (sim.rejectCombined || !slices.Contains(zone.modes, mode)) {
				modeErr = fmt.Errorf("unsupported combined command in mode %s", mode)
				return
			}
			if mode != "" && sim.ignoreCombined {
				return
			}
			if mode == "" && sim.dropWhileOff && zone.mode == "off" {
				return
			}
			if zone.dropNextTarget && zone.mode != "off" {
				zone.dropNextTarget = false
				return
			}
			sim.writes++
			if v, ok := call.ServiceData["temperature"].(float64); ok {
				zone.temp = v
				if zone.onMode == "heat" {
					sim.maxHeatGap = math.Max(sim.maxHeatGap, v-zone.room)
				} else {
					sim.maxCoolGap = math.Max(sim.maxCoolGap, zone.room-v)
				}
			}
			if v, ok := call.ServiceData["target_temp_low"].(float64); ok {
				zone.low = v
				sim.maxHeatGap = math.Max(sim.maxHeatGap, v-zone.room)
			}
			if v, ok := call.ServiceData["target_temp_high"].(float64); ok {
				zone.high = v
				sim.maxCoolGap = math.Max(sim.maxCoolGap, zone.room-v)
			}
			if mode != "" {
				zone.setMode(mode)
			}
			sim.publish(zone)
		})
		return nil, modeErr
	})
	for _, service := range []string{"turn_on", "turn_off"} {
		on := service == "turn_on"
		server.SetServiceResponder("switch", service, func(call ServiceCall) (interface{}, error) {
			if err := sim.commandSwitches(call, service, on); err != nil {
				return nil, err
			}
			sim.forZones(call, func(zone *hvacSimZone) {
				zone.holdOn = on
				state := "off"
				if on {
					state = "on"
				}
				server.SetState(zone.hold, state, nil)
				if !on && zone.schedule != 0 {
					zone.low = zone.schedule
					sim.releaseGap = math.Max(sim.releaseGap, zone.low-zone.room)
					sim.publish(zone)
				}
			})
			return nil, nil
		})
	}
	return sim
}

// entityIDs returns the entities that a call names. The entity_id is one string or a list.
func entityIDs(call ServiceCall) []string {
	var ids []string
	switch v := call.ServiceData["entity_id"].(type) {
	case string:
		ids = []string{v}
	case []interface{}:
		for _, id := range v {
			if s, ok := id.(string); ok {
				ids = append(ids, s)
			}
		}
	}
	return ids
}

// commandSwitches records the new state of the named switches, or fails the whole call.
func (sim *hvacSim) commandSwitches(call ServiceCall, service string, on bool) error {
	sim.mu.Lock()
	defer sim.mu.Unlock()
	ids := entityIDs(call)
	for _, id := range ids {
		if key := service + " " + id; sim.failSwitch[key] > 0 {
			sim.failSwitch[key]--
			return fmt.Errorf("%s is not reachable", id)
		}
	}
	for _, id := range ids {
		sim.switchOn[id] = on
	}
	return nil
}

// failNextSwitch makes the next command of this kind to the switch fail.
func (sim *hvacSim) failNextSwitch(service, entity string) {
	sim.mu.Lock()
	defer sim.mu.Unlock()
	sim.failSwitch[service+" "+entity]++
}

// switchIs reports whether the last applied command left the switch in this state.
func (sim *hvacSim) switchIs(entity string, on bool) bool {
	sim.mu.Lock()
	defer sim.mu.Unlock()
	state, known := sim.switchOn[entity]
	return known && state == on
}

func (sim *hvacSim) scheduleGap() float64 {
	sim.mu.Lock()
	defer sim.mu.Unlock()
	return sim.releaseGap
}

// forZones runs fn, under the lock, for each zone that the call names by its climate
// entity or its hold switch.
func (sim *hvacSim) forZones(call ServiceCall, fn func(zone *hvacSimZone)) {
	ids := entityIDs(call)
	sim.mu.Lock()
	defer sim.mu.Unlock()
	for _, id := range ids {
		for _, zone := range sim.zones {
			if id == zone.climate || id == zone.hold {
				fn(zone)
			}
		}
	}
}

// publish reports the zone to HA. The caller holds the lock, or the simulator is not shared yet.
func (sim *hvacSim) publish(zone *hvacSimZone) {
	attrs := map[string]interface{}{"current_temperature": zone.room, "hvac_modes": zone.modes}
	if zone.dual {
		attrs["target_temp_low"] = zone.low
		attrs["target_temp_high"] = zone.high
	} else {
		attrs["temperature"] = zone.temp
	}
	sim.server.SetState(zone.climate, zone.mode, attrs)
}

func (zone *hvacSimZone) setMode(mode string) {
	if zone.mode == "off" && mode != "off" {
		zone.enableHeatGap = zone.heatTarget() - zone.room
	}
	zone.mode = mode
}

// rejectTargets makes every target command fail, or work again.
func (sim *hvacSim) rejectTargets(reject bool) {
	sim.mu.Lock()
	defer sim.mu.Unlock()
	sim.rejectAll = reject
}

func (sim *hvacSim) setMinHeatTarget(minimum float64) {
	sim.mu.Lock()
	defer sim.mu.Unlock()
	sim.minHeatTarget = minimum
}

// setRoom moves the room temperature of every zone.
func (sim *hvacSim) setRoom(room float64) {
	sim.mu.Lock()
	defer sim.mu.Unlock()
	for _, zone := range sim.zones {
		zone.room = room
		sim.publish(zone)
	}
}

// setSchedule sets the low target that each zone's own schedule applies without a hold.
func (sim *hvacSim) setSchedule(low float64) {
	sim.mu.Lock()
	defer sim.mu.Unlock()
	for _, zone := range sim.zones {
		zone.schedule = low
	}
}

// changeAtThermostat changes every zone as a person does at the thermostat.
func (sim *hvacSim) changeAtThermostat(change func(zone *hvacSimZone)) {
	sim.mu.Lock()
	defer sim.mu.Unlock()
	for _, zone := range sim.zones {
		change(zone)
		sim.publish(zone)
	}
}

// deliverPendingOff applies the "off" commands that delayOff held back.
func (sim *hvacSim) deliverPendingOff() {
	sim.mu.Lock()
	defer sim.mu.Unlock()
	sim.delayOff = false
	for _, zone := range sim.zones {
		if zone.pendingOff {
			zone.pendingOff = false
			zone.mode = "off"
			sim.publish(zone)
		}
	}
}

// all reports whether check holds for every zone.
func (sim *hvacSim) all(check func(zone hvacSimZone) bool) bool {
	sim.mu.Lock()
	defer sim.mu.Unlock()
	for _, zone := range sim.zones {
		if !check(*zone) {
			return false
		}
	}
	return true
}

func (sim *hvacSim) writeCount() int {
	sim.mu.Lock()
	defer sim.mu.Unlock()
	return sim.writes
}

func (sim *hvacSim) gaps() (heat, cool float64) {
	sim.mu.Lock()
	defer sim.mu.Unlock()
	return sim.maxHeatGap, sim.maxCoolGap
}

// heatTarget is the target that starts heating: the low target, or the one target in heat mode.
func (z hvacSimZone) heatTarget() float64 {
	if z.dual {
		return z.low
	}
	return z.temp
}

// coolTarget is the target that starts cooling: the high target, or the one target in cool mode.
func (z hvacSimZone) coolTarget() float64 {
	if z.dual {
		return z.high
	}
	return z.temp
}

func (z hvacSimZone) running() bool { return z.mode != "off" }

// windowsFixture is a load shedding manager wired to the mock HA server and the simulator.
type windowsFixture struct {
	t        *testing.T
	server   *MockHAServer
	client   *ha.Client
	state    *state.Manager
	sim      *hvacSim
	ls       *loadshedding.Manager
	ev       config.EVChargerConfig
	poll     time.Duration
	stepWait time.Duration
}

// newWindowsFixture seeds the helpers and two zones in the given mode, at green energy.
// The caller starts the manager with start().
func newWindowsFixture(t *testing.T, mode string) *windowsFixture {
	t.Helper()
	return newWindowsFixtureWithHelpers(t, mode, true)
}

// newWindowsFixtureWithHelpers is newWindowsFixture, with or without the two HA helpers.
func newWindowsFixtureWithHelpers(t *testing.T, mode string, helpers bool) *windowsFixture {
	t.Helper()
	server, client, manager, cleanup := setupTest(t)
	f := &windowsFixture{t: t, server: server, client: client, state: manager, poll: windowsPoll}
	t.Cleanup(func() {
		if f.ls != nil {
			f.ls.Stop()
		}
		cleanup()
	})

	if helpers {
		server.SetState(windowsHelper, "off", nil)
		server.SetState(windowsComfortHelper, "", map[string]interface{}{"max": 255.0})
	}
	server.SetState("sensor.weather_station_temperature", "35.0", nil)
	f.sim = newHVACSim(server, mode)
	require.NoError(t, manager.SyncFromHA())
	require.NoError(t, manager.SetBool("isAnyoneHome", true))
	require.NoError(t, manager.SetBool("isEveryoneAsleep", false))
	require.NoError(t, manager.SetString("currentEnergyLevel", "green"))
	return f
}

// start creates and starts a manager. Calling it again models a restart of the app.
func (f *windowsFixture) start() {
	f.t.Helper()
	if f.ls != nil {
		f.ls.Stop()
	}
	f.ls = loadshedding.NewManager(context.Background(), f.client, f.state, testlogger.New(), false,
		shadowstate.NewSubscriptionRegistry(), nil, f.ev)
	f.ls.SetRateLimitIntervalForTesting(0)
	f.ls.SetThermalBatteryPollIntervalForTesting(f.poll)
	if f.stepWait > 0 {
		f.ls.SetThermalBatteryMaxStepWaitForTesting(f.stepWait)
	}
	f.ls.SetThermalBatteryHoldRevertDelayForTesting(0)
	require.NoError(f.t, f.ls.Start())
}

func (f *windowsFixture) eventually(check func() bool, msg string) {
	f.t.Helper()
	require.Eventually(f.t, check, 3*time.Second, 5*time.Millisecond, msg)
}

// never checks that the condition stays false for several reconcile passes.
func (f *windowsFixture) never(check func() bool, msg string) {
	f.t.Helper()
	assert.Never(f.t, check, 6*f.poll, 5*time.Millisecond, msg)
}

func (f *windowsFixture) openWindows() {
	f.t.Helper()
	f.server.SetState(windowsHelper, "on", nil)
	f.eventually(func() bool { return f.sim.all(func(z hvacSimZone) bool { return !z.running() }) },
		"open windows must turn every zone off")
}

func (f *windowsFixture) closeWindows() { f.server.SetState(windowsHelper, "off", nil) }

// modeCommands counts the commands that asked for the given mode, alone or with a target.
func (f *windowsFixture) modeCommands(mode string) int {
	count := 0
	for _, call := range f.server.GetServiceCalls() {
		if sent, _ := call.ServiceData["hvac_mode"].(string); call.Domain == "climate" && sent == mode {
			count++
		}
	}
	return count
}

func (f *windowsFixture) comfortRecord() string {
	entity := f.server.GetState(windowsComfortHelper)
	if entity == nil {
		return ""
	}
	return entity.State
}

func (f *windowsFixture) owners() map[string]string {
	return f.ls.GetShadowState().Outputs.ThermostatOwners
}

func (f *windowsFixture) allOwnedBy(claim string) bool {
	owners := f.owners()
	return owners["climate.most_of_house_thermostat"] == claim && owners["climate.primary_suite_thermostat"] == claim
}

// released reports that recovery is complete: every zone runs, no hold is on, and nothing is saved.
func (f *windowsFixture) released() bool {
	return f.sim.all(func(z hvacSimZone) bool { return z.running() && !z.holdOn }) &&
		f.comfortRecord() == "" && f.allOwnedBy("schedule")
}

// warmTo raises the room one degree at a time and checks that the heating target stays
// two degrees ahead of the room, up to goal.
func (f *windowsFixture) warmTo(from, goal float64) {
	f.t.Helper()
	for room := from; room <= goal; room++ {
		f.sim.setRoom(room)
		want := math.Min(goal, room+2)
		f.eventually(func() bool { return f.sim.all(func(z hvacSimZone) bool { return z.heatTarget() == want }) },
			"the heating target must follow the room two degrees ahead")
	}
}

// coolTo lowers the room one degree at a time and checks that the cooling target stays
// two degrees ahead of the room, down to goal.
func (f *windowsFixture) coolTo(from, goal float64) {
	f.t.Helper()
	for room := from; room >= goal; room-- {
		f.sim.setRoom(room)
		want := math.Max(goal, room-2)
		f.eventually(func() bool { return f.sim.all(func(z hvacSimZone) bool { return z.coolTarget() == want }) },
			"the cooling target must follow the room two degrees ahead")
	}
}

func (f *windowsFixture) assertPaced() {
	f.t.Helper()
	heat, cool := f.sim.gaps()
	assert.LessOrEqual(f.t, heat, 2.0, "a heating target was more than two degrees above the room")
	assert.LessOrEqual(f.t, cool, 2.0, "a cooling target was more than two degrees below the room")
}

func TestScenario_WindowsOpen_PausesHeatingAndCooling(t *testing.T) {
	t.Parallel()
	for _, level := range []string{"green", "red", "white"} {
		t.Run(level, func(t *testing.T) {
			// GIVEN: Both zones run at some energy level
			f := newWindowsFixture(t, "heat_cool")
			require.NoError(t, f.state.SetString("currentEnergyLevel", level))
			f.start()

			// WHEN: The windows open
			t.Log("WHEN: The windows helper turns on")
			f.openWindows()

			// THEN: Both zones are off, the comfort targets are saved, and they stay off
			t.Log("THEN: Heating and cooling stay off while the windows are open")
			f.eventually(func() bool { return f.allOwnedBy("windows_open") }, "shadow state must show the owner")
			assert.Contains(t, f.comfortRecord(), `"l":70`, "the comfort target is saved before the pause")
			f.sim.setRoom(60)
			f.never(func() bool { return !f.sim.all(func(z hvacSimZone) bool { return !z.running() }) },
				"a zone must not run while the windows are open")
			assert.False(t, f.ls.IsThermalBatteryActive(), "preconditioning must not run while the windows are open")
		})
	}
}

func TestScenario_WindowsOpen_InertWithoutHelpers(t *testing.T) {
	t.Parallel()
	// GIVEN: A deployment that has not created the helpers
	f := newWindowsFixtureWithHelpers(t, "heat_cool", false)
	f.start()

	// WHEN: Load shedding runs a full cycle
	require.NoError(t, f.state.SetString("currentEnergyLevel", "red"))
	f.eventually(func() bool { return f.sim.all(func(z hvacSimZone) bool { return z.holdOn && z.low == 65 }) },
		"load shedding still restricts the band")
	require.NoError(t, f.state.SetString("currentEnergyLevel", "green"))
	f.eventually(func() bool { return f.sim.all(func(z hvacSimZone) bool { return !z.holdOn }) },
		"load shedding still releases the holds")

	// THEN: The windows-open code sent nothing
	assert.Zero(t, f.server.CountServiceCalls("climate", "set_hvac_mode"), "no mode command without the helpers")
	assert.Nil(t, f.server.FindServiceCall("input_text", "set_value", windowsComfortHelper),
		"nothing is saved without the helpers")
	assert.True(t, f.allOwnedBy("schedule"))
}

func TestScenario_WindowsClose_PacedRecovery(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		mode     string
		heating  bool
		autoBand bool
	}{
		{"heat_cool heating", "heat_cool", true, false},
		{"heat_cool cooling", "heat_cool", false, false},
		{"auto-only cooling", "auto", false, false},
		{"auto with heat_cool", "auto", true, true},
		{"heat", "heat", true, false},
		{"cool", "cool", false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// GIVEN: The windows were open and the room drifted far from the comfort target
			f := newWindowsFixture(t, tc.mode)
			f.stepWait = 4 * f.poll // shorter than the waits below, so they cover the timeout
			if tc.autoBand {
				for _, zone := range f.sim.zones {
					zone.modes = append(zone.modes, "heat_cool")
					f.sim.publish(zone)
				}
			}
			f.start()
			f.openWindows()
			drift := 64.0
			if !tc.heating {
				drift = 80.0
			}
			f.sim.setRoom(drift)

			// WHEN: The windows close
			t.Log("WHEN: The windows helper turns off")
			f.closeWindows()

			// THEN: The zone runs again, held, with a target two degrees from the room
			t.Log("THEN: The first target is two degrees from the room, and it waits for the room")
			if tc.heating {
				f.eventually(func() bool {
					return f.sim.all(func(z hvacSimZone) bool { return z.running() && z.holdOn && z.heatTarget() == 66 })
				}, "first heating target must be two degrees above the room")
				if tc.autoBand {
					assert.True(t, f.sim.all(func(zone hvacSimZone) bool { return zone.mode == "heat_cool" }))
				}
				f.never(func() bool { return !f.sim.all(func(z hvacSimZone) bool { return z.heatTarget() == 66 }) },
					"the target must not move before the room does")
				assert.True(t, f.allOwnedBy("windows_recovery"))
				f.sim.setRoom(64.25)
				f.never(func() bool { heat, _ := f.sim.gaps(); return heat > 2 }, "timed heating step must stay bounded")
				f.warmTo(65, 70)
			} else {
				f.eventually(func() bool {
					return f.sim.all(func(z hvacSimZone) bool { return z.running() && z.holdOn && z.coolTarget() == 78 })
				}, "first cooling target must be two degrees below the room")
				f.never(func() bool { return !f.sim.all(func(z hvacSimZone) bool { return z.coolTarget() == 78 }) },
					"the target must not move before the room does")
				f.sim.setRoom(79.75)
				f.never(func() bool { _, cool := f.sim.gaps(); return cool > 2 }, "timed cooling step must stay bounded")
				f.coolTo(79, 74)
			}

			// THEN: At the comfort target the hold is released and the schedule owns the zone
			t.Log("THEN: Recovery ends at the comfort target with the hold released")
			f.eventually(f.released, "recovery must end with the zones running and released")
			f.assertPaced()
			if tc.mode == "heat_cool" || tc.mode == "auto" {
				assert.True(t, f.sim.all(func(zone hvacSimZone) bool {
					return zone.mode == tc.mode && zone.low == 70 && zone.high == 74
				}), "the original mode and both comfort targets are back")
			}
		})
	}
}

// A thermostat can stop a little short of its target. Recovery must still finish.
func TestScenario_WindowsClose_RoomSettlesShortOfEachTarget(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		heating bool
	}{
		{"heating", true},
		{"cooling", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// GIVEN: The windows were open and the room drifted far from the comfort target
			f := newWindowsFixture(t, "heat_cool")
			f.start()
			f.openWindows()
			target, goal, direction := 66.0, 70.0, 1.0
			activeTarget := hvacSimZone.heatTarget
			if !tc.heating {
				target, goal, direction = 78.0, 74.0, -1.0
				activeTarget = hvacSimZone.coolTarget
			}
			f.sim.setRoom(target - 2*direction)
			f.closeWindows()
			f.eventually(func() bool {
				return f.sim.all(func(z hvacSimZone) bool { return z.running() && activeTarget(z) == target })
			}, "the first target must be two degrees from the room")

			// WHEN: The room settles half a degree short of every target
			for target != goal {
				f.sim.setRoom(target - direction*0.5)
				next := target + direction // a copy: never can leave a check running
				f.eventually(func() bool {
					return f.sim.all(func(z hvacSimZone) bool { return activeTarget(z) == next })
				}, fmt.Sprintf("the target must move on to %.1f", next))
				if next != goal {
					f.never(func() bool {
						return !f.sim.all(func(z hvacSimZone) bool { return activeTarget(z) == next })
					}, "the target must then wait for the room")
				}
				target = next
			}

			// THEN: Recovery finishes, and the gap stayed within its bound
			f.eventually(f.released, "recovery must end with the zones running and released")
			heat, cool := f.sim.gaps()
			assert.LessOrEqual(t, heat, 2.0)
			assert.LessOrEqual(t, cool, 2.0)
		})
	}
}

func TestScenario_WindowsClose_LostTargetIsSentAgain(t *testing.T) {
	// GIVEN: Recovery is running, and the room waits for the first target
	f := newWindowsFixture(t, "heat_cool")
	f.start()
	f.openWindows()
	f.sim.setRoom(64)
	f.closeWindows()
	f.eventually(func() bool { return f.sim.all(func(z hvacSimZone) bool { return z.running() && z.low == 66 }) },
		"recovery starts two degrees above the room")

	// WHEN: The thermostats accept the next target but do not apply it, and the room stays still
	f.sim.mu.Lock()
	for _, zone := range f.sim.zones {
		zone.dropNextTarget = true
	}
	f.sim.mu.Unlock()
	f.sim.setRoom(65)

	// THEN: The same target is sent again
	f.eventually(func() bool { return f.sim.all(func(z hvacSimZone) bool { return !z.dropNextTarget && z.low == 67 }) },
		"a target that was not applied must be sent again")
	f.warmTo(66, 70)
	f.eventually(f.released, "recovery must end released at the comfort target")
	f.assertPaced()
}

// When someone picks another mode during the recovery, the saved targets no longer apply.
// A heating target sent in cool mode would cool the house to it.
func TestScenario_WindowsClose_ModeChangedDuringRecovery(t *testing.T) {
	for _, shedding := range []bool{false, true} {
		t.Run(fmt.Sprintf("shedding=%t", shedding), func(t *testing.T) {
			// GIVEN: Recovery is heating a cold room
			f := newWindowsFixture(t, "heat")
			f.start()
			f.openWindows()
			f.sim.setRoom(60)
			if shedding {
				require.NoError(t, f.state.SetString("currentEnergyLevel", "red"))
			}
			f.closeWindows()
			f.eventually(func() bool { return f.sim.all(func(z hvacSimZone) bool { return z.running() && z.temp == 62 }) },
				"recovery starts two degrees above the room")

			// WHEN: Someone switches to cool, and the room temperature changes
			t.Log("WHEN: Someone switches to cool during the recovery")
			f.sim.mu.Lock()
			for _, zone := range f.sim.zones {
				zone.modes = append(zone.modes, "cool")
				zone.mode, zone.onMode, zone.temp = "cool", "cool", 74
				f.sim.publish(zone)
			}
			f.sim.mu.Unlock()
			f.sim.setRoom(61)

			// THEN: Nobody overwrites that choice. Load shedding keeps its hold until it ends.
			t.Log("THEN: The chosen mode and target stay, and the zone is handed back")
			if shedding {
				f.never(func() bool {
					return !f.sim.all(func(z hvacSimZone) bool { return z.holdOn && z.mode == "cool" && z.temp == 74 })
				}, "shedding keeps the hold, and no heating target is sent")
				require.NoError(t, f.state.SetString("currentEnergyLevel", "green"))
			}
			f.eventually(f.released, "the zone must be handed back")
			assert.True(t, f.sim.all(func(z hvacSimZone) bool { return z.mode == "cool" && z.temp == 74 }),
				"the chosen mode and target stay")
		})
	}
}

func TestScenario_WindowsClose_InsideDeadband(t *testing.T) {
	t.Parallel()
	// GIVEN: The windows were open, and the room is still between the heat and cool targets
	f := newWindowsFixture(t, "heat_cool")
	f.start()
	f.openWindows()
	f.sim.setRoom(72)
	writes := f.sim.writeCount()

	// WHEN: The windows close
	f.closeWindows()

	// THEN: The zones run again at the comfort targets and are released. Nothing waits for
	// a temperature change that will not come.
	f.eventually(f.released, "recovery inside the deadband must finish without a temperature change")
	assert.True(t, f.sim.all(func(z hvacSimZone) bool { return z.low == 70 && z.high == 74 }))
	assert.Greater(t, f.sim.writeCount(), writes, "the comfort targets are written before the zone resumes")
	f.assertPaced()
}

func TestScenario_WindowsOpen_DuringLoadShedding(t *testing.T) {
	t.Parallel()
	// GIVEN: Load shedding is engaged at red: holds on, restricted band, EV charger off
	f := newWindowsFixture(t, "heat_cool")
	f.ev = exampleEVCharger
	f.start()
	require.NoError(t, f.state.SetString("currentEnergyLevel", "red"))
	f.eventually(func() bool {
		return f.sim.all(func(z hvacSimZone) bool { return z.holdOn && z.low == 65 && z.high == 80 })
	},
		"red restricts the band")

	// WHEN: The windows open, and energy recovers to green while they are open
	t.Log("WHEN: The windows open during shedding, and shedding ends while they are open")
	f.openWindows()
	writes := f.sim.writeCount()
	require.NoError(t, f.state.SetString("currentEnergyLevel", "green"))
	require.False(t, f.ls.IsLoadSheddingOn(), "shedding ends at green")
	assert.NotNil(t, f.server.FindServiceCall("switch", "turn_on", exampleEVCharger.Switch), "the EV charger is restored")

	// THEN: The zones stay off and held. Ending shedding must not release them.
	f.never(func() bool { return !f.sim.all(func(z hvacSimZone) bool { return !z.running() && z.holdOn }) },
		"the end of shedding must not resume or release a zone while the windows are open")
	assert.Equal(t, writes, f.sim.writeCount(), "no target is written while the windows are open")

	// WHEN: The windows close with a cold room
	t.Log("WHEN: The windows close, THEN: recovery paces to the comfort target from before shedding")
	f.sim.setRoom(64)
	f.closeWindows()
	f.eventually(func() bool { return f.sim.all(func(z hvacSimZone) bool { return z.running() && z.low == 66 }) },
		"first heating target must be two degrees above the room")
	f.warmTo(65, 70)
	f.eventually(f.released, "recovery must end released at the comfort target")
	assert.True(t, f.sim.all(func(z hvacSimZone) bool { return z.low == 70 && z.high == 74 }))
	f.assertPaced()
}

func TestScenario_WindowsOpen_DuringLoadSheddingAfterModeChange(t *testing.T) {
	t.Parallel()
	fixture := newWindowsFixture(t, "heat_cool")
	fixture.start()
	require.NoError(t, fixture.state.SetString("currentEnergyLevel", "red"))
	fixture.eventually(func() bool {
		return fixture.sim.all(func(zone hvacSimZone) bool { return zone.holdOn && zone.low == 65 && zone.high == 80 })
	}, "GIVEN: shedding has saved the original dual targets and applied the restricted band")
	fixture.sim.mu.Lock()
	for _, zone := range fixture.sim.zones {
		zone.modes = append(zone.modes, "cool")
		zone.mode, zone.dual, zone.temp, zone.onMode = "cool", false, 74, "cool"
		fixture.sim.publish(zone)
	}
	fixture.sim.mu.Unlock()
	fixture.openWindows()
	fixture.closeWindows()
	fixture.eventually(func() bool {
		return fixture.sim.all(func(zone hvacSimZone) bool { return zone.mode == "cool" && zone.temp == 80 })
	}, "THEN: recovery uses the selected cool mode even while shedding continues")
	require.NoError(t, fixture.state.SetString("currentEnergyLevel", "green"))
	fixture.eventually(fixture.released, "the cool-only mode and its target must recover")
	for _, call := range fixture.server.GetServiceCalls() {
		mode, _ := call.ServiceData["hvac_mode"].(string)
		assert.NotContains(t, []string{"heat", "heat_cool", "auto"}, mode, "recovery must never re-enable heating")
	}
}

func TestScenario_WindowsOpen_ComfortHelperCapacity(t *testing.T) {
	t.Parallel()
	fixture := newWindowsFixture(t, "heat_cool")
	fixture.server.SetState(windowsComfortHelper, "", map[string]interface{}{"max": 100.0})
	fixture.start()
	fixture.server.SetState(windowsHelper, "on", nil)
	fixture.eventually(func() bool {
		return fixture.comfortRecord() != "" && fixture.server.CountServiceCalls("climate", "set_hvac_mode") >= 1
	}, "WHEN: the windows open and at least one zone fits in the default-sized helper")
	fixture.never(func() bool {
		var saved map[string]json.RawMessage
		return json.Unmarshal([]byte(fixture.comfortRecord()), &saved) != nil ||
			!fixture.sim.all(func(zone hvacSimZone) bool { return zone.running() || saved[zone.climate] != nil })
	}, "THEN: no zone may be off without a saved record, even if HA acknowledges oversized writes")
	fixture.start()
	fixture.closeWindows()
	fixture.eventually(fixture.released, "any recorded pause must still recover after restart")
}

func TestScenario_WindowsOpen_LeavesUnsupportedModeUnclaimed(t *testing.T) {
	t.Parallel()
	fixture := newWindowsFixture(t, "fan_only")
	fixture.start()
	fixture.server.SetState(windowsHelper, "on", nil)
	fixture.never(func() bool {
		return fixture.comfortRecord() != "" || fixture.server.CountServiceCalls("climate", "set_hvac_mode") != 0
	}, "a zone without a paced resume mode must not be saved or paused")
}

func TestScenario_WindowsOpen_SheddingStartsWhileOpenAndOutlastsIt(t *testing.T) {
	t.Parallel()
	// GIVEN: The windows are open at green
	f := newWindowsFixture(t, "heat_cool")
	f.ev = exampleEVCharger
	f.start()
	f.openWindows()
	writes := f.sim.writeCount()

	// WHEN: Energy drops to red while the windows are open
	t.Log("WHEN: Red arrives while the windows are open")
	require.NoError(t, f.state.SetString("currentEnergyLevel", "red"))

	// THEN: Shedding engages for the other loads, and the zones stay off
	require.True(t, f.ls.IsLoadSheddingOn(), "the windows pause must not be mistaken for engaged shedding")
	assert.NotNil(t, f.server.FindServiceCall("switch", "turn_off", exampleEVCharger.Switch), "the EV charger is shed")
	f.never(func() bool { return !f.sim.all(func(z hvacSimZone) bool { return !z.running() }) },
		"red must not resume a zone while the windows are open")
	assert.Equal(t, writes, f.sim.writeCount(), "no target is written while the windows are open")

	// WHEN: The windows close during shedding, with a room below the restricted band
	t.Log("WHEN: The windows close at red, THEN: recovery paces to the restricted band and keeps the hold")
	f.sim.setRoom(61)
	f.closeWindows()
	f.eventually(func() bool {
		return f.sim.all(func(z hvacSimZone) bool { return z.running() && z.holdOn && z.low == 63 && z.high == 80 })
	}, "first target must be two degrees above the room, with the restricted high target")
	f.warmTo(62, 65)
	require.NoError(t, f.state.SetString("currentEnergyLevel", "yellow"))
	f.never(func() bool {
		return !f.sim.all(func(z hvacSimZone) bool { return z.holdOn && z.low == 65 && z.high == 80 }) ||
			f.comfortRecord() == ""
	}, "while shedding is engaged the zone stays held at the restricted band")

	// WHEN: Shedding ends
	t.Log("WHEN: Green returns, THEN: recovery continues in steps to the comfort target")
	require.NoError(t, f.state.SetString("currentEnergyLevel", "green"))
	f.warmTo(65, 70)
	f.eventually(f.released, "recovery must end released at the comfort target")
	assert.True(t, f.sim.all(func(z hvacSimZone) bool { return z.low == 70 && z.high == 74 }))
	f.assertPaced()
}

func TestScenario_WindowsOpen_PreconditioningWaitsAndResumes(t *testing.T) {
	t.Parallel()
	// GIVEN: Energy is white and preconditioning has shifted the setpoints up
	f := newWindowsFixture(t, "heat_cool")
	f.start()
	require.NoError(t, f.state.SetString("currentEnergyLevel", "white"))
	require.True(t, f.ls.IsThermalBatteryActive())
	f.eventually(func() bool { return f.sim.all(func(z hvacSimZone) bool { return z.low > 70 }) },
		"preconditioning shifts the band up")

	// WHEN: The windows open
	t.Log("WHEN: The windows open during preconditioning")
	f.openWindows()

	// THEN: Preconditioning ends, and the saved comfort target is the one from before the shift
	assert.False(t, f.ls.IsThermalBatteryActive(), "the windows pause ends preconditioning")
	assert.Contains(t, f.comfortRecord(), `"l":70`, "the comfort target is the unshifted one")

	// WHEN: Energy dips to green and returns to white while the windows are open
	writes := f.sim.writeCount()
	require.NoError(t, f.state.SetString("currentEnergyLevel", "green"))
	require.NoError(t, f.state.SetString("currentEnergyLevel", "white"))
	f.never(f.ls.IsThermalBatteryActive, "a new white level must not start preconditioning while the windows are open")
	assert.Equal(t, writes, f.sim.writeCount(), "no target is written while the windows are open")

	// WHEN: The windows close with a cold room, and energy stays white
	t.Log("WHEN: The windows close, THEN: only the paced recovery writes targets")
	f.sim.setRoom(66)
	f.closeWindows()
	f.eventually(func() bool { return f.sim.all(func(z hvacSimZone) bool { return z.running() && z.low == 68 }) },
		"first heating target must be two degrees above the room")
	require.NoError(t, f.state.SetString("currentEnergyLevel", "green"))
	require.NoError(t, f.state.SetString("currentEnergyLevel", "white"))
	f.never(func() bool {
		return f.ls.IsThermalBatteryActive() || !f.sim.all(func(z hvacSimZone) bool { return z.low == 68 })
	}, "a new white level must not start preconditioning during recovery")
	f.warmTo(67, 70)

	// THEN: After recovery, preconditioning is evaluated again without a new energy change
	t.Log("THEN: Preconditioning starts again after recovery")
	f.eventually(f.ls.IsThermalBatteryActive, "preconditioning must be evaluated again when recovery ends")
	f.eventually(func() bool { return f.sim.all(func(z hvacSimZone) bool { return z.low > 70 && z.holdOn }) },
		"preconditioning shifts the band again")
	assert.Equal(t, "", f.comfortRecord())
}

func TestScenario_WindowsOpen_RestartDuringPause(t *testing.T) {
	t.Parallel()
	// GIVEN: The windows are open and the zones are off
	f := newWindowsFixture(t, "heat_cool")
	f.start()
	f.openWindows()
	f.sim.setRoom(64)
	record := f.comfortRecord()
	require.NotEmpty(t, record)

	// WHEN: The app restarts
	t.Log("WHEN: The app restarts while the windows are open")
	f.start()

	// THEN: The zones stay off and held, and the saved targets survive
	f.never(func() bool { return !f.sim.all(func(z hvacSimZone) bool { return !z.running() && z.holdOn }) },
		"a restart must not resume or release a paused zone")
	assert.Equal(t, record, f.comfortRecord())

	// WHEN: The windows close
	t.Log("WHEN: The windows close, THEN: recovery uses the saved targets")
	f.closeWindows()
	f.eventually(func() bool { return f.sim.all(func(z hvacSimZone) bool { return z.running() && z.low == 66 }) },
		"first heating target must be two degrees above the room")
	f.warmTo(65, 70)
	f.eventually(f.released, "recovery must end released at the comfort target")
	f.assertPaced()
}

func TestScenario_WindowsOpen_RestartDuringRecovery(t *testing.T) {
	t.Parallel()
	// GIVEN: Recovery is half done: the room and the target are between the start and comfort
	f := newWindowsFixture(t, "heat_cool")
	f.start()
	f.openWindows()
	f.sim.setRoom(64)
	f.closeWindows()
	f.eventually(func() bool { return f.sim.all(func(z hvacSimZone) bool { return z.running() && z.low == 66 }) },
		"first heating target must be two degrees above the room")
	f.sim.setRoom(66)
	f.eventually(func() bool { return f.sim.all(func(z hvacSimZone) bool { return z.low == 68 }) },
		"the heating target follows the room")

	// WHEN: The app restarts, and the room has settled just below the current target
	t.Log("WHEN: The app restarts during recovery")
	f.sim.setRoom(66.6)
	f.start()

	// THEN: The zones stay held and running, and recovery goes on to the comfort target
	t.Log("THEN: Recovery continues from the room temperature")
	f.never(func() bool { return !f.sim.all(func(z hvacSimZone) bool { return z.running() && z.holdOn }) },
		"a restart must not stop or release a recovering zone")
	f.warmTo(67, 70)
	f.eventually(f.released, "recovery must end released at the comfort target")
	heat, _ := f.sim.gaps()
	assert.LessOrEqual(t, heat, 2.0, "a heating target was too far above the room")
}

func TestScenario_WindowsOpen_LatePauseReport(t *testing.T) {
	t.Parallel()
	// GIVEN: A thermostat that accepts the pause command but applies and reports it late
	f := newWindowsFixture(t, "heat_cool")
	f.poll = 100 * time.Millisecond
	f.start()
	f.sim.mu.Lock()
	f.sim.delayOff = true
	f.sim.mu.Unlock()

	// WHEN: The windows open, and close again before the thermostat reports "off"
	t.Log("WHEN: The windows close before the thermostat reports the pause")
	f.server.SetState(windowsHelper, "on", nil)
	f.eventually(func() bool { return f.server.CountServiceCalls("climate", "set_hvac_mode") >= 2 },
		"the pause command is sent to both zones")

	// Another pass while the pause is outstanding must not send a second "off". It could
	// arrive after recovery released the zone, and nothing would turn the zone on again.
	f.sim.setRoom(71)
	f.never(func() bool { return f.server.CountServiceCalls("climate", "set_hvac_mode") > 2 },
		"only one accepted pause per zone may be outstanding")
	f.closeWindows()
	f.eventually(func() bool { return f.modeCommands("heat_cool") >= 2 },
		"closing must send a resume command even though the thermostat still reports the old mode")

	// The windows open and close once more, still without a report. The first pause is still
	// outstanding, so a second one must not be sent here either.
	t.Log("WHEN: The windows open and close once more before the report")
	f.server.SetState(windowsHelper, "on", nil)
	f.eventually(func() bool { return f.allOwnedBy("windows_open") }, "the pause owns the zones again")
	f.never(func() bool { return f.modeCommands("off") > 2 }, "reopening must not send a second pause")
	f.closeWindows()
	f.eventually(func() bool { return f.modeCommands("heat_cool") >= 4 }, "closing resumes both zones again")
	f.never(f.released, "pre-pause mode and targets cannot confirm that the outstanding pause has applied")
	f.sim.deliverPendingOff()

	// THEN: The late "off" does not stick. The zones run again and are released.
	t.Log("THEN: HVAC is not left off")
	f.eventually(f.released, "the zones must run again after the late pause report")
	f.never(func() bool { return !f.sim.all(func(z hvacSimZone) bool { return z.running() }) },
		"the zones must stay on")
}

func TestScenario_WindowsOpen_LostPauseIsSentAgain(t *testing.T) {
	t.Parallel()
	// GIVEN: A thermostat that accepts the pause command but never applies it
	f := newWindowsFixture(t, "heat_cool")
	f.stepWait = 5 * f.poll
	f.start()
	f.sim.mu.Lock()
	f.sim.delayOff = true
	f.sim.mu.Unlock()
	f.server.SetState(windowsHelper, "on", nil)
	f.eventually(func() bool { return f.server.CountServiceCalls("climate", "set_hvac_mode") >= 2 },
		"the pause command is sent to both zones")

	// WHEN: The longest wait passes without a report
	// THEN: The pause is sent again, so the zones do not run until the windows close
	f.eventually(func() bool { return f.server.CountServiceCalls("climate", "set_hvac_mode") >= 4 },
		"a lost pause must be sent again")

	// WHEN: The windows close and no pause was ever applied
	// THEN: The claim does not hold the zones forever
	f.closeWindows()
	f.eventually(f.released, "a lost pause must not keep the zones held")
}

func TestScenario_WindowsClose_ThermostatDropsTargetWhileOff(t *testing.T) {
	t.Parallel()
	t.Run("combined", func(t *testing.T) {
		// GIVEN: A thermostat that ignores a target while it is off, and a cold room
		f := newWindowsFixture(t, "heat_cool")
		f.start()
		f.sim.mu.Lock()
		f.sim.dropWhileOff = true
		f.sim.mu.Unlock()
		f.openWindows()
		f.sim.setRoom(64)

		// WHEN: The windows close. A separate target command while off would be ignored.
		f.closeWindows()

		// THEN: The effective target at turn-on is paced, not just the target after a retry.
		f.eventually(func() bool { return f.sim.all(func(z hvacSimZone) bool { return z.running() && z.low == 66 }) },
			"the first recovery target must be applied")
		assert.True(t, f.sim.all(func(zone hvacSimZone) bool { return zone.enableHeatGap == 2 }),
			"the effective heating target must be paced at turn-on")
		f.warmTo(65, 70)
		f.eventually(f.released, "recovery must end released at the comfort target")
	})
	t.Run("separate commands required", func(t *testing.T) {
		fixture := newWindowsFixture(t, "heat_cool")
		fixture.poll = 2 * time.Second
		fixture.sim.dropWhileOff, fixture.sim.rejectCombined = true, true
		fixture.start()
		fixture.openWindows()
		fixture.sim.setRoom(64)
		fixture.closeWindows()
		require.Eventually(t, func() bool {
			return fixture.sim.all(func(zone hvacSimZone) bool { return zone.running() && zone.low == 66 })
		}, fixture.poll/2, 5*time.Millisecond, "the paced target must be reissued after turn-on in the same pass")
	})
	t.Run("combined command accepted but ignored", func(t *testing.T) {
		// GIVEN: An integration that acknowledges the combined command and does nothing
		f := newWindowsFixture(t, "heat_cool")
		f.sim.dropWhileOff, f.sim.ignoreCombined = true, true
		f.start()
		f.openWindows()
		f.sim.setRoom(64)

		// WHEN: The windows close
		f.closeWindows()

		// THEN: The next try turns the zone on with a separate command, at the paced target
		f.eventually(func() bool { return f.sim.all(func(z hvacSimZone) bool { return z.running() && z.low == 66 }) },
			"an ignored combined command must not leave the zone off")
		f.warmTo(65, 70)
		f.eventually(f.released, "recovery must end released at the comfort target")
	})
}

func TestScenario_WindowsOpen_ReopenDuringRecovery(t *testing.T) {
	t.Parallel()
	// GIVEN: Recovery is in progress
	f := newWindowsFixture(t, "heat_cool")
	f.start()
	f.openWindows()
	f.sim.setRoom(64)
	f.closeWindows()
	f.eventually(func() bool { return f.sim.all(func(z hvacSimZone) bool { return z.running() && z.low == 66 }) },
		"recovery starts")

	// WHEN: The windows open again
	t.Log("WHEN: The windows open again during recovery")
	f.openWindows()
	assert.Contains(t, f.comfortRecord(), `"l":70`, "the saved comfort target is the original one")

	// THEN: The next close recovers to the original comfort target
	f.sim.setRoom(62)
	f.closeWindows()
	f.eventually(func() bool { return f.sim.all(func(z hvacSimZone) bool { return z.running() && z.low == 64 }) },
		"recovery starts again two degrees above the room")
	f.warmTo(63, 70)
	f.eventually(f.released, "recovery must end released at the comfort target")
	f.assertPaced()
}
