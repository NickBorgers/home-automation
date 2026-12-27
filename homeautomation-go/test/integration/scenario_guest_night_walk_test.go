package integration

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"homeautomation/internal/plugins/picos"
	"homeautomation/internal/state"
	"homeautomation/internal/testlogger"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ============================================================================
// Guest Night Walk Scenarios
//
// User story:
//   "We have a guest staying over. At bedtime we mark the guest asleep by hand
//    (input_boolean.guest_asleep). In the night the guest presses the up button
//    on the Pico by their door. The back hall light comes on, and the two north
//    living cans and the guest's bathroom light come on very dim and warm
//    (the bathroom dimmer takes the brightness only), so they can find their way. The
//    rest of the house stays asleep. A down press on the same Pico turns it
//    all off again."
//
// These tests use the shipped configs/pico_config.yaml, so they also catch a
// config change that drops the guest's Pico or its path lights.
//
// The house sleeps only when everyone is asleep: the master, and the guest if
// there is one (isAnyoneHomeAndAwake follows isEveryoneAsleep).
//
// INVARIANTS:
//   - A guest asleep with the hosts up leaves the house awake. A guest up with
//     the master asleep leaves the house awake. With no guests, the master
//     asleep puts the house to sleep.
//   - While the house is awake, the guest's Pico lights only the back hall.
//   - An up press while asleep turns on the upward hall light at on_pct
//     and the path lights (two north living cans and the bathroom light) at
//     their brightness and kelvin.
//   - The guest's Pico never starts early wake.
//   - A down press that turns the back hall off also turns off the path lights.
//   - The hosts waking up wakes the house, even while the guest is still
//     marked asleep.
// ============================================================================

const (
	guestHallUpLight    = "light.example_guest_hall_up"
	guestDoorButtonName = "Hallway Between Bedrooms"
	guestBathroomLight  = "light.kids_bathroom_main_lights"
)

type guestWalkEnv struct {
	server  *MockHAServer
	manager *state.Manager
	cfg     *picos.Config
	button  picos.Button
	target  picos.Target
}

// setupGuestWalkTest runs computed state and the Picos plugin with the shipped config and a synthetic sleep target. The
// house starts at night: Nick home and awake, guests staying, the guest awake, every light off.
func setupGuestWalkTest(t *testing.T) (*guestWalkEnv, func()) {
	t.Helper()
	server, client, manager, baseCleanup := setupTest(t)
	require.NoError(t, manager.SetupComputedStateV2())

	cfg, err := picos.LoadConfig(filepath.Join(repoConfigDir, "pico_config.yaml"))
	require.NoError(t, err)

	var button picos.Button
	for _, b := range cfg.Buttons {
		if b.Name == guestDoorButtonName {
			require.NotEmpty(t, b.SleepTarget, "the guest Pico must configure a sleep target")
			button = b
		}
	}
	require.NotEmpty(t, button.DeviceID, "pico_config.yaml must list the guest's Pico %q", guestDoorButtonName)
	require.NotNil(t, button.PathLights, "the guest's Pico must have path lights")
	var target picos.Target
	for _, tg := range cfg.Targets {
		if tg.Name == button.Target {
			target = tg
		}
	}
	require.NotEmpty(t, target.Lights, "the guest's Pico must drive a target with lights")

	for i := range cfg.Targets {
		if cfg.Targets[i].Name == button.SleepTarget {
			cfg.Targets[i].Lights = []string{guestHallUpLight}
		}
	}
	require.NoError(t, cfg.Validate())

	server.SetState(guestHallUpLight, "off", nil)
	for _, l := range target.Lights {
		server.SetState(l, "off", map[string]interface{}{})
	}
	for _, l := range button.PathLights.Lights {
		modes := []interface{}{"color_temp", "xy"}
		if l == guestBathroomLight {
			modes = []interface{}{"brightness"} // a Lutron dimmer: brightness only
		}
		server.SetState(l, "off", map[string]interface{}{"supported_color_modes": modes})
	}
	server.SetState("input_boolean.nick_home", "on", nil)
	server.SetState("input_boolean.master_asleep", "off", nil)
	server.SetState("input_boolean.have_guests", "on", nil)
	server.SetState("input_boolean.guest_asleep", "off", nil)
	server.SetState("input_text.day_phase", "night", nil)
	waitForBoolState(t, manager, "isHaveGuests", true)
	waitForBoolState(t, manager, "isAnyoneHomeAndAwake", true, "the house starts awake")

	plugin := picos.NewManager(context.Background(), client, cfg, testlogger.New(), false)
	plugin.SetStateManager(manager)
	require.NoError(t, plugin.Start())
	waitForProcessing(t, manager)

	env := &guestWalkEnv{server: server, manager: manager, cfg: cfg, button: button, target: target}
	return env, func() {
		plugin.Stop()
		baseCleanup()
	}
}

// press sends a Pico press and release, as Lutron Caseta does.
func (e *guestWalkEnv) press(buttonType string) {
	for _, action := range []string{"press", "release"} {
		e.server.FireEvent("lutron_caseta_button_event", map[string]interface{}{
			"device_id":   e.button.DeviceID,
			"device_name": e.button.Name,
			"button_type": buttonType,
			"action":      action,
		})
	}
}

// requireLightCall waits for a light service call to entityID after snapshot and returns its data.
func (e *guestWalkEnv) requireLightCall(t *testing.T, snapshot int, service, entityID string) map[string]interface{} {
	t.Helper()
	var data map[string]interface{}
	require.Eventually(t, func() bool {
		for _, c := range e.server.GetServiceCallsSince(snapshot) {
			if c.Domain == "light" && c.Service == service && c.ServiceData["entity_id"] == entityID {
				data = c.ServiceData
				return true
			}
		}
		return false
	}, stateWaitTimeout, statePollInterval, "expected light.%s for %s", service, entityID)
	return data
}

func TestScenario_GuestNightWalk_PicoLightsTheWay(t *testing.T) {
	t.Parallel()
	env, cleanup := setupGuestWalkTest(t)
	defer cleanup()
	require.NoError(t, env.manager.SetString("dayPhase", "winddown"))

	t.Log("GIVEN: the guest is marked asleep in HomeKit, and the hosts go to bed")
	env.server.SetState("input_boolean.guest_asleep", "on", nil)
	waitForBoolState(t, env.manager, "isGuestAsleep", true)
	env.server.SetState("input_boolean.master_asleep", "on", nil)
	waitForBoolState(t, env.manager, "isEveryoneAsleep", true)
	waitForBoolState(t, env.manager, "isAnyoneHomeAndAwake", false, "with everyone asleep the house sleeps")

	t.Log("WHEN: the guest presses up on the Pico by their door")
	snapshot := env.server.ServiceCallCount()
	env.press("on")

	t.Log("THEN: the upward hall light turns on at on_pct")
	data := env.requireLightCall(t, snapshot, "turn_on", guestHallUpLight)
	assert.EqualValues(t, env.cfg.OnPct, data["brightness_pct"])

	t.Log("AND: the two north living cans and the bathroom light turn on dim and warm")
	pl := env.button.PathLights
	assert.ElementsMatch(t, []string{
		"light.hue_color_downlight_1", "light.hue_color_downlight_3", "light.kids_bathroom_main_lights",
	}, pl.Lights, "the guest path is the two north living cans plus the guest's bathroom")
	for _, l := range pl.Lights {
		data := env.requireLightCall(t, snapshot, "turn_on", l)
		assert.EqualValues(t, pl.BrightnessPct, data["brightness_pct"], "path level for %s", l)
		if l == guestBathroomLight {
			assert.NotContains(t, data, "color_temp_kelvin", "the brightness-only bathroom light takes no kelvin")
		} else {
			assert.EqualValues(t, pl.Kelvin, data["color_temp_kelvin"], "path kelvin for %s", l)
		}
	}

	t.Log("AND: the house stays asleep")
	requireStaysFalse(t, env.manager, "isEarlyWakeActive", "the guest's Pico must never wake the house")
	requireStaysFalse(t, env.manager, "isAnyoneHomeAndAwake", "the house must stay asleep")

	t.Log("WHEN: Home Assistant reports the lights on, and the guest presses down on the way back")
	for _, c := range env.server.GetServiceCallsSince(snapshot) {
		for _, l := range env.target.Lights {
			assert.NotEqual(t, l, c.ServiceData["entity_id"], "leave the normal hall target alone during the night walk")
		}
	}
	env.server.SetState(guestHallUpLight, "on", map[string]interface{}{"brightness": float64(env.cfg.OnPct) * 255 / 100})
	for _, l := range pl.Lights {
		env.server.SetState(l, "on", map[string]interface{}{"brightness": float64(pl.BrightnessPct) * 255 / 100})
	}
	// Let the press-memory window pass so the down press reads the reported level.
	time.Sleep(time.Duration(env.cfg.RecentSeconds)*time.Second + 200*time.Millisecond)
	snapshot = env.server.ServiceCallCount()
	env.press("off")

	t.Log("THEN: the back hall and the path lights turn off")
	for _, l := range append([]string{guestHallUpLight}, pl.Lights...) {
		env.requireLightCall(t, snapshot, "turn_off", l)
	}
}

func TestScenario_GuestNightWalk_PicoLeavesAllNightLightAlone(t *testing.T) {
	t.Parallel()
	env, cleanup := setupGuestWalkTest(t)
	defer cleanup()

	t.Log("GIVEN: everyone is asleep during scheduled night and the hall night light is at minimum")
	env.server.SetState("input_boolean.guest_asleep", "on", nil)
	env.server.SetState("input_boolean.master_asleep", "on", nil)
	waitForBoolState(t, env.manager, "isAnyoneHomeAndAwake", false)
	env.server.SetState(guestHallUpLight, "on", map[string]interface{}{"brightness": 1})

	t.Log("WHEN: the guest presses up to walk the path and down on the way back")
	snapshot := env.server.ServiceCallCount()
	env.press("on")
	for _, entity := range env.button.PathLights.Lights {
		env.requireLightCall(t, snapshot, "turn_on", entity)
	}
	for _, call := range env.server.GetServiceCallsSince(snapshot) {
		require.NotContains(t, serviceEntities(call), guestHallUpLight, "up must leave the night light at minimum")
	}
	env.press("off")
	for _, entity := range env.button.PathLights.Lights {
		env.requireLightCall(t, snapshot, "turn_off", entity)
	}

	t.Log("THEN: neither press changes the hall night light")
	for _, call := range env.server.GetServiceCallsSince(snapshot) {
		assert.NotContains(t, serviceEntities(call), guestHallUpLight)
	}
}

// While the hosts are up the house is awake, so the guest's Pico is an ordinary switch.
func TestScenario_GuestNightWalk_HostsUpPicoLightsOnlyTheBackHall(t *testing.T) {
	t.Parallel()
	env, cleanup := setupGuestWalkTest(t)
	defer cleanup()

	t.Log("GIVEN: the guest is marked asleep, and the hosts are still up")
	env.server.SetState("input_boolean.guest_asleep", "on", nil)
	waitForBoolState(t, env.manager, "isGuestAsleep", true)
	requireStaysTrue(t, env.manager, "isAnyoneHomeAndAwake", "the house stays awake while the hosts are up")

	t.Log("WHEN: the guest presses up on the Pico by their door")
	snapshot := env.server.ServiceCallCount()
	env.press("on")

	t.Log("THEN: the back hall turns on, and no path light does")
	for _, l := range env.target.Lights {
		env.requireLightCall(t, snapshot, "turn_on", l)
	}
	waitForServiceCallQuiescenceSince(t, env.server, snapshot, 200*time.Millisecond)
	for _, c := range env.server.GetServiceCallsSince(snapshot) {
		assert.NotEqual(t, guestHallUpLight, c.ServiceData["entity_id"], "leave the upward hall light alone while awake")
		for _, l := range env.button.PathLights.Lights {
			assert.NotEqual(t, l, c.ServiceData["entity_id"], "path lights are for a sleeping house")
		}
	}
}

// TestScenario_GuestStay_HouseSleepsOnlyWhenEveryoneIsAsleep pins the house's sleep rule.
func TestScenario_GuestStay_HouseSleepsOnlyWhenEveryoneIsAsleep(t *testing.T) {
	tests := []struct {
		name         string
		haveGuests   bool
		guestAsleep  bool
		masterAsleep bool
		wantAwake    bool
	}{
		{"no guests, master asleep", false, false, true, false},
		{"no guests, master awake", false, false, false, true},
		{"guest asleep, hosts up", true, true, false, true},
		{"guest up, master asleep", true, false, true, true},
		{"guest and master asleep", true, true, true, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			env, cleanup := setupGuestWalkTest(t)
			defer cleanup()

			t.Log("GIVEN/WHEN: guests, the guest's flag and the master's sleep are set")
			env.server.SetState("input_boolean.have_guests", boolToOnOff(tt.haveGuests), nil)
			waitForBoolState(t, env.manager, "isHaveGuests", tt.haveGuests)
			env.server.SetState("input_boolean.guest_asleep", boolToOnOff(tt.guestAsleep), nil)
			waitForBoolState(t, env.manager, "isGuestAsleep", tt.guestAsleep)
			env.server.SetState("input_boolean.master_asleep", boolToOnOff(tt.masterAsleep), nil)
			waitForBoolState(t, env.manager, "isMasterAsleep", tt.masterAsleep)

			t.Log("THEN: the house sleeps only when everyone is asleep")
			waitForBoolState(t, env.manager, "isAnyoneHomeAndAwake", tt.wantAwake)
			waitForProcessing(t, env.manager)
			assert.Equal(t, tt.wantAwake, mustGetBool(t, env.manager, "isAnyoneHomeAndAwake"))
		})
	}
}

// The guest's flag stays on in the morning, but the hosts waking up wakes the house.
func TestScenario_GuestStay_HostsWakingWakesTheHouse(t *testing.T) {
	t.Parallel()
	env, cleanup := setupGuestWalkTest(t)
	defer cleanup()

	t.Log("GIVEN: the hosts and the guest are asleep")
	env.server.SetState("input_boolean.guest_asleep", "on", nil)
	env.server.SetState("input_boolean.master_asleep", "on", nil)
	waitForBoolState(t, env.manager, "isEveryoneAsleep", true)
	waitForBoolState(t, env.manager, "isAnyoneHomeAndAwake", false)

	t.Log("WHEN: the hosts wake up, and the guest sleeps in")
	env.server.SetState("input_boolean.master_asleep", "off", nil)

	t.Log("THEN: the house wakes up")
	waitForBoolState(t, env.manager, "isAnyoneHomeAndAwake", true)
	assert.True(t, mustGetBool(t, env.manager, "isGuestAsleep"), "the guest is still marked asleep")
}

// requireStaysTrue checks that a bool state is still true after the system had time to react.
// The extra 200 ms sleep guards against a WebSocket event from SetStateWithContext still being
// in transit when waitForProcessing returns — same rationale as requireStaysFalse in
// scenario_early_wake_test.go.
func requireStaysTrue(t *testing.T, manager *state.Manager, key, msg string) {
	t.Helper()
	waitForProcessing(t, manager)
	time.Sleep(200 * time.Millisecond)
	got, err := manager.GetBool(key)
	require.NoError(t, err)
	assert.True(t, got, msg)
}
