package integration

import (
	"context"
	"testing"
	"time"

	"homeautomation/internal/config"
	"homeautomation/internal/plugins/energy"
	"homeautomation/internal/plugins/loadshedding"
	"homeautomation/internal/shadowstate"
	"homeautomation/internal/testlogger"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ============================================================================
// Load shedding during a grid outage
//
// Story: "The power is out and it is very cold outside. The battery is all we
// have. I accept a cold house, but the pipes must not freeze. So heating must
// keep running, at the lowest target that protects the house, and it must last
// as long as possible."
//
// Invariants:
//   - At yellow or red without the grid, both zones hold the outage band.
//   - The thermostats are never turned off. The low target always stays set.
//   - The one-hour rate limit never delays the start of the outage band.
//   - A command that fails is sent again, without a new energy or grid event.
//   - At yellow with the grid, shedding that only the outage started ends.
//     Shedding that red started continues until green, at the normal band.
//
// The entities and temperatures below are made-up examples.
// ============================================================================

const (
	outageLow     = 55.0
	restrictedLow = 65.0
	comfortLow    = 70.0 // the simulator's starting low target
)

type outageFixture struct {
	*windowsFixture
}

func newOutageFixture(t *testing.T, level string, grid bool) *outageFixture {
	t.Helper()
	f := &outageFixture{newWindowsFixture(t, "auto")}
	f.ev = exampleEVCharger
	require.NoError(t, f.state.SetBool("isGridAvailable", grid))
	require.NoError(t, f.state.SetString("currentEnergyLevel", level))
	return f
}

// startWithRateLimit starts the manager with the given limit between actions.
func (f *outageFixture) startWithRateLimit(limit time.Duration) {
	f.t.Helper()
	f.ls = loadshedding.NewManager(context.Background(), f.client, f.state, testlogger.New(), false,
		shadowstate.NewSubscriptionRegistry(), nil, f.ev)
	f.ls.SetRateLimitIntervalForTesting(limit)
	f.ls.SetThermalBatteryPollIntervalForTesting(windowsPoll)
	f.ls.SetThermalBatteryHoldRevertDelayForTesting(0)
	require.NoError(f.t, f.ls.Start())
}

func (f *outageFixture) grid(up bool) {
	f.t.Helper()
	require.NoError(f.t, f.state.SetBool("isGridAvailable", up))
}

func (f *outageFixture) level(level string) {
	f.t.Helper()
	require.NoError(f.t, f.state.SetString("currentEnergyLevel", level))
}

func (f *outageFixture) held(low float64) bool {
	return f.sim.all(func(z hvacSimZone) bool { return z.running() && z.holdOn && z.low == low })
}

func (f *outageFixture) released() bool {
	return f.sim.all(func(z hvacSimZone) bool { return z.running() && !z.holdOn })
}

func (f *outageFixture) requireHeld(low float64, msg string) {
	f.t.Helper()
	require.Eventually(f.t, func() bool { return f.held(low) }, 2*time.Second, 5*time.Millisecond, msg)
}

func TestScenario_GridOutage_YellowHoldsFreezeProtectionBand(t *testing.T) {
	t.Parallel()
	f := newOutageFixture(t, "yellow", true)
	f.startWithRateLimit(0)

	t.Log("GIVEN: Yellow with the grid up, so the zones follow their schedule")
	require.True(t, f.released())
	snapshot := f.server.ServiceCallCount()

	t.Log("WHEN: The grid goes down")
	f.grid(false)

	t.Log("THEN: Both zones hold the outage band and the EV charger is off")
	f.requireHeld(outageLow, "yellow without the grid must hold the outage band")
	waitForServiceCallWithEntitySince(t, f.server, snapshot, "switch", "turn_off", exampleEVCharger.Switch)
	assert.Equal(t, outageLow, f.ls.GetShadowState().Outputs.ThermostatSettings.TempLow)

	t.Log("WHEN: The battery falls to red, THEN: the outage band stays")
	f.level("red")
	assert.True(t, f.held(outageLow), "red during an outage must not heat more than yellow does")

	t.Log("WHEN: The battery recovers to green, THEN: the schedule resumes")
	f.level("green")
	assert.True(t, f.released())
}

func TestScenario_GridOutage_StartsWhenBatteryFallsToYellow(t *testing.T) {
	t.Parallel()
	f := newOutageFixture(t, "green", true)
	f.startWithRateLimit(0)

	t.Log("GIVEN: The grid is down while the battery is still green")
	f.grid(false)
	require.True(t, f.released(), "green keeps comfort, even without the grid")

	t.Log("WHEN: The battery falls to yellow, THEN: the outage band applies")
	f.level("yellow")
	assert.True(t, f.held(outageLow))
}

func TestScenario_GridOutage_GridReturn(t *testing.T) {
	t.Parallel()
	t.Run("at yellow the schedule resumes", func(t *testing.T) {
		f := newOutageFixture(t, "yellow", false)
		f.startWithRateLimit(0)
		require.True(t, f.held(outageLow))

		f.grid(true)
		assert.True(t, f.released(), "only the outage caused this shedding")
	})
	t.Run("shedding that red started stays until green", func(t *testing.T) {
		f := newOutageFixture(t, "yellow", false)
		f.startWithRateLimit(0)
		f.level("red")
		f.level("yellow")
		require.True(t, f.held(outageLow))

		f.grid(true)
		assert.True(t, f.held(restrictedLow), "the normal band replaces the outage band")
		f.level("green")
		assert.True(t, f.released())
	})
}

func TestScenario_GridOutage_RateLimit(t *testing.T) {
	t.Parallel()
	f := newOutageFixture(t, "yellow", true)
	f.startWithRateLimit(time.Hour)

	t.Log("GIVEN: Red engaged shedding moments ago, so the one-hour rate limit is running")
	f.level("red")
	require.True(t, f.held(restrictedLow))

	t.Log("WHEN: The grid goes down, THEN: the outage band applies at once")
	f.grid(false)
	assert.True(t, f.held(outageLow))

	t.Log("WHEN: Green and then a short grid return ask for a release")
	f.level("green")
	f.grid(true)
	assert.True(t, f.held(outageLow), "the release waits for the rate limit")

	t.Log("THEN: A second outage cancels the waiting release")
	f.grid(false)
	f.level("yellow")
	assert.True(t, f.held(outageLow))
	assert.True(t, f.ls.IsLoadSheddingOn())
}

func TestScenario_GridOutage_FailedCommandIsRetried(t *testing.T) {
	t.Parallel()
	f := newOutageFixture(t, "yellow", true)

	t.Log("GIVEN: The thermostat service rejects commands when the outage starts")
	f.sim.rejectTargets(true)
	f.startWithRateLimit(time.Hour)
	f.grid(false)
	require.False(t, f.held(outageLow))

	t.Log("WHEN: The service works again, THEN: the outage band applies without a new event")
	f.sim.rejectTargets(false)
	f.requireHeld(outageLow, "a failed outage command must be sent again")
}

func TestScenario_GridOutage_RestartKeepsProtection(t *testing.T) {
	t.Parallel()
	f := newOutageFixture(t, "yellow", false)
	f.startWithRateLimit(time.Hour)
	require.True(t, f.held(outageLow))
	f.ls.Stop()

	t.Log("WHEN: The app restarts during the outage")
	snapshot := f.server.ServiceCallCount()
	f.startWithRateLimit(time.Hour)

	t.Log("THEN: The band is still held, and the holds were never released")
	assert.True(t, f.held(outageLow))
	assert.Empty(t, thermostatHoldCalls(f.server.GetServiceCallsSince(snapshot), "turn_off"))
	assert.True(t, f.ls.IsLoadSheddingOn())
}

func TestScenario_GridOutage_RestartAtRedAfterGridReturn(t *testing.T) {
	t.Parallel()
	f := newOutageFixture(t, "red", false)
	f.startWithRateLimit(0)
	require.True(t, f.held(outageLow))
	f.ls.Stop()

	t.Log("WHEN: The grid returns while the app is down, and the battery is still red")
	f.grid(true)
	f.startWithRateLimit(0)

	t.Log("THEN: The normal band replaces the outage band")
	assert.True(t, f.held(restrictedLow))
}

func TestScenario_GridOutage_ManualHoldDoesNotBlockProtection(t *testing.T) {
	t.Parallel()
	f := newOutageFixture(t, "yellow", true)
	f.startWithRateLimit(0)

	t.Log("GIVEN: Someone turned on the thermostat holds at a comfortable target")
	require.NoError(t, f.client.CallService(context.Background(), "switch", "turn_on", map[string]interface{}{
		"entity_id": []string{"switch.most_of_house_thermostat_hold", "switch.primary_suite_thermostat_hold"},
	}))
	require.Eventually(t, func() bool { return f.held(comfortLow) }, time.Second, 5*time.Millisecond)

	t.Log("WHEN: The grid goes down, THEN: the outage band still applies")
	f.grid(false)
	assert.True(t, f.held(outageLow))
}

func TestScenario_GridOutage_WindowsRecoveryUsesOutageBand(t *testing.T) {
	t.Parallel()
	f := newOutageFixture(t, "yellow", false)
	f.startWithRateLimit(0)
	require.True(t, f.held(outageLow))

	t.Log("WHEN: Someone opens and closes the windows during the outage")
	f.server.SetState(windowsHelper, "on", nil)
	require.Eventually(t, func() bool {
		return f.sim.all(func(z hvacSimZone) bool { return !z.running() })
	}, 2*time.Second, 5*time.Millisecond)
	f.server.SetState(windowsHelper, "off", nil)

	t.Log("THEN: Heating is on again, at the outage band")
	f.requireHeld(outageLow, "recovery must return to the outage band")
}

// The grid sensors drive the whole chain: sensor, isGridAvailable, thermostats.
func TestScenario_GridOutage_GridSensorsDriveShedding(t *testing.T) {
	t.Parallel()
	const sensorA, sensorB = "sensor.example_panel_a_grid_state", "sensor.example_panel_b_grid_state"
	f := &outageFixture{newWindowsFixture(t, "auto")}
	f.ev = config.EVChargerConfig{}
	f.server.SetState(sensorA, "example_up", nil)
	f.server.SetState(sensorB, "example_up", nil)
	f.server.SetState("sensor.tesla_fleet_powerwall_charge", "40", nil)
	f.server.SetState("input_boolean.grid_available", "on", nil)
	require.NoError(t, f.state.SyncFromHA())

	cfg := &energy.EnergyConfig{Grid: energy.GridConfig{Sensors: []energy.GridSensor{
		{EntityID: sensorA, OnGridState: "example_up", OffGridState: "example_down"},
		{EntityID: sensorB, OnGridState: "example_up", OffGridState: "example_down"},
	}}}
	cfg.Energy.EnergyStates = []energy.EnergyState{
		{ConditionName: "red"}, {ConditionName: "yellow", BatteryMinimumPercentage: 15},
		{ConditionName: "green", BatteryMinimumPercentage: 60},
	}
	em := energy.NewManager(context.Background(), f.client, f.state, cfg, testlogger.New(), false, time.UTC, nil)
	require.NoError(t, em.Start())
	defer em.Stop()
	f.level("yellow")
	f.startWithRateLimit(0)
	require.True(t, f.released())

	gridIs := func(want bool) func() bool {
		return func() bool { got, err := f.state.GetBool("isGridAvailable"); return err == nil && got == want }
	}

	t.Log("WHEN: One sensor becomes unavailable, THEN: nothing changes")
	f.server.SetState(sensorA, "unavailable", nil)
	assert.Never(t, gridIs(false), 100*time.Millisecond, 5*time.Millisecond)

	t.Log("WHEN: The other sensor reports the grid down, THEN: the outage band applies")
	f.server.SetState(sensorB, "example_down", nil)
	f.requireHeld(outageLow, "an off-grid sensor must start outage shedding")

	t.Log("WHEN: Every sensor is unavailable, THEN: the outage continues")
	f.server.SetState(sensorB, "unknown", nil)
	assert.Never(t, gridIs(true), 100*time.Millisecond, 5*time.Millisecond)

	t.Log("WHEN: A sensor reports the grid up, THEN: the schedule resumes")
	f.server.SetState(sensorA, "example_up", nil)
	require.Eventually(t, f.released, 2*time.Second, 5*time.Millisecond)
}
