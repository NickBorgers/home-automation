package integration

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"homeautomation/internal/plugins/loadshedding"
	"homeautomation/internal/plugins/tesla"
	"homeautomation/internal/powerwallsim"
	"homeautomation/internal/shadowstate"
	"homeautomation/internal/state"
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
//     The EV charger and the thermostats do not wait for each other here.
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

func (f *outageFixture) evCharger(on bool) func() bool {
	return func() bool { return f.sim.switchIs(exampleEVCharger.Switch, on) }
}

func TestScenario_GridOutage_FailedEVCommandIsRetried(t *testing.T) {
	t.Parallel()
	f := newOutageFixture(t, "yellow", true)
	f.startWithRateLimit(0)

	t.Log("GIVEN: The charger rejects one command when the outage starts")
	f.sim.failNextSwitch("turn_off", exampleEVCharger.Switch)
	f.grid(false)
	require.True(t, f.held(outageLow))
	writes := f.sim.writeCount()

	t.Log("THEN: The charger is turned off later, and the thermostats get no new target")
	f.eventually(f.evCharger(false), "a car must not keep charging from the battery")
	assert.Equal(t, writes, f.sim.writeCount())

	t.Log("WHEN: The grid returns at yellow and the charger rejects one command")
	f.sim.failNextSwitch("turn_on", exampleEVCharger.Switch)
	f.grid(true)
	require.True(t, f.released())

	t.Log("THEN: The charger is turned on later")
	f.eventually(f.evCharger(true), "charging must come back without a new event")
}

func TestScenario_GridOutage_EVShedsWithoutThermostats(t *testing.T) {
	t.Parallel()
	f := newOutageFixture(t, "yellow", true)
	f.sim.rejectTargets(true)
	f.startWithRateLimit(0)

	t.Log("WHEN: The grid goes down and the thermostat service is not reachable")
	f.grid(false)
	t.Log("THEN: The charger is still turned off")
	f.eventually(f.evCharger(false), "the charger must not wait for the thermostats")
	require.False(t, f.held(outageLow))
	require.True(t, f.held(comfortLow), "both holds took effect even though the band write failed")

	t.Log("WHEN: The grid returns at yellow, THEN: charging and both thermostat schedules resume")
	f.grid(true)
	f.eventually(f.evCharger(true), "charging must come back")
	f.eventually(f.released, "both holds must release even if the band never applied")
}

func TestScenario_LoadShedding_ExistingHoldStillShedsEV(t *testing.T) {
	t.Parallel()
	f := newOutageFixture(t, "yellow", true)
	f.startWithRateLimit(0)
	require.NoError(t, f.client.CallService(context.Background(), "switch", "turn_on", map[string]interface{}{
		"entity_id": []string{"switch.most_of_house_thermostat_hold", "switch.primary_suite_thermostat_hold"},
	}))
	f.eventually(func() bool { return f.held(comfortLow) }, "someone holds the thermostats")

	t.Log("WHEN: The battery falls to red, THEN: the hold does not keep the charger on")
	f.level("red")
	f.eventually(f.evCharger(false), "red must turn the charger off")
}

func TestScenario_LoadShedding_ExistingHoldReleasesWithoutDelay(t *testing.T) {
	for _, mode := range []struct {
		name     string
		readOnly bool
	}{
		{name: "write-enabled"},
		{name: "read-only", readOnly: true},
	} {
		t.Run(mode.name, func(t *testing.T) {
			f := newOutageFixture(t, "yellow", true)
			f.ls = loadshedding.NewManager(context.Background(), f.client, f.state, testlogger.New(), mode.readOnly,
				shadowstate.NewSubscriptionRegistry(), nil, f.ev)
			f.ls.SetRateLimitIntervalForTesting(time.Hour)
			require.NoError(t, f.ls.Start())

			t.Log("GIVEN: The grid is up and the thermostats are held before any shedding action")
			require.NoError(t, f.client.CallService(context.Background(), "switch", "turn_on", map[string]interface{}{
				"entity_id": []string{"switch.most_of_house_thermostat_hold", "switch.primary_suite_thermostat_hold"},
			}))
			f.eventually(func() bool { return f.held(comfortLow) }, "someone holds the thermostats")
			snapshot := f.server.ServiceCallCount()

			t.Log("WHEN: Energy falls to red and then returns to green")
			f.level("red")
			f.eventually(f.ls.IsLoadSheddingOn, "red must adopt the existing hold")
			if mode.readOnly {
				outputs := f.ls.GetShadowState().Outputs
				assert.True(t, outputs.Active, "shadow state must show active shedding")
				assert.True(t, outputs.ThermostatSettings.HoldMode, "shadow state must show the adopted hold")
				assert.Zero(t, outputs.ThermostatSettings.TempLow, "adopting the hold must not propose a new band")
			}
			f.level("green")

			t.Log("THEN: Shedding ends without waiting for the rate limit")
			f.eventually(func() bool {
				return !f.ls.IsLoadSheddingOn() && f.ls.GetShadowState().Outputs.LastActionType == "disable"
			}, "adopting the hold must not delay release")
			if mode.readOnly {
				assert.True(t, f.held(comfortLow), "read-only mode must leave the holds unchanged")
				for _, call := range f.server.GetServiceCallsSince(snapshot) {
					assert.Equal(t, "input_text", call.Domain, "read-only mode must not command a device")
				}
			} else {
				assert.True(t, f.released(), "write-enabled mode must release the holds")
			}
		})
	}
}

func TestScenario_GridOutage_FailedReleaseIsRetried(t *testing.T) {
	t.Parallel()
	f := newOutageFixture(t, "yellow", false)
	f.startWithRateLimit(0)
	require.True(t, f.held(outageLow))

	t.Log("WHEN: Solar brings the battery to green, and one release command fails")
	f.sim.failNextSwitch("turn_off", "switch.most_of_house_thermostat_hold")
	f.level("green")

	t.Log("THEN: The schedule and the charger come back without a new event")
	f.eventually(f.released, "a failed release must be sent again")
	f.eventually(f.evCharger(true), "charging must come back")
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

func TestScenario_GridOutage_ColdRoomAppliesOutageBand(t *testing.T) {
	t.Parallel()
	for _, level := range []string{"yellow", "red"} {
		t.Run(level, func(t *testing.T) {
			f := newOutageFixture(t, level, true)
			f.sim.setMinHeatTarget(outageLow)
			f.startWithRateLimit(0)
			if level == "red" {
				require.True(t, f.held(restrictedLow))
			}

			t.Log("GIVEN: The room is colder than the thermostat's lowest supported heating target")
			f.sim.setRoom(52)
			t.Log("WHEN: The grid goes down, THEN: the outage band applies without the room warming")
			f.grid(false)
			f.requireHeld(outageLow, "the thermostat must accept the outage band while the room is cold")
			for _, owner := range f.ls.GetShadowState().Outputs.ThermostatOwners {
				assert.Equal(t, "load_shedding", owner, "the outage band must not start gradual heat")
			}
		})
	}
	t.Run("already recovering", func(t *testing.T) {
		f := newOutageFixture(t, "red", true)
		f.sim.setMinHeatTarget(outageLow)
		f.sim.setRoom(52)
		f.startWithRateLimit(0)
		for _, owner := range f.ls.GetShadowState().Outputs.ThermostatOwners {
			require.Equal(t, "gradual_heat", owner)
		}

		t.Log("WHEN: The grid goes down during paced recovery, THEN: recovery applies the outage band")
		f.grid(false)
		f.requireHeld(outageLow, "paced recovery must not request a target below the heating minimum")
	})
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

// The Powerwall gateways drive the whole chain: gateway, isGridAvailable, thermostats.
// It sets an environment variable, so it cannot run in parallel.
func TestScenario_GridOutage_PowerwallsDriveShedding(t *testing.T) {
	f := newOutageFixture(t, "yellow", true)
	f.startWithRateLimit(0)
	siteA, siteB := powerwallsim.New("Example A"), powerwallsim.New("Example B")
	urls := make([]string, 0, 2)
	for _, site := range []*powerwallsim.Site{siteA, siteB} {
		server := httptest.NewServer(site)
		defer server.Close()
		urls = append(urls, server.URL)
	}
	t.Setenv("TESLA_CLIENT_ID", "")
	t.Setenv("POWERWALL_PROXY_URLS", strings.Join(urls, ","))
	powerwalls := tesla.NewManager(context.Background(), testlogger.New(), false, f.state,
		shadowstate.NewSubscriptionRegistry(), 0, 0)
	poll := func(faultA, faultB string) {
		require.NoError(t, siteA.SetFault(faultA))
		require.NoError(t, siteB.SetFault(faultB))
		powerwalls.PollPowerwall()
	}

	t.Log("GIVEN: Both gateways are connected to the grid")
	poll("clear", "clear")
	require.True(t, f.released())

	t.Log("WHEN: One gateway reports an outage, THEN: the outage band applies")
	poll("clear", "grid_down")
	f.requireHeld(outageLow, "a gateway without the grid must start outage shedding")

	t.Log("WHEN: That gateway cannot be read, THEN: the outage continues")
	poll("clear", "missing_value")
	assert.True(t, f.held(outageLow), "a failed read says nothing about the grid")

	t.Log("WHEN: Both gateways are connected again, THEN: the schedule resumes")
	poll("clear", "clear")
	require.Eventually(t, f.released, 2*time.Second, 5*time.Millisecond)

	t.Log("WHEN: One gateway reports an outage and the other cannot be read, THEN: the outage band applies")
	poll("missing_value", "grid_down")
	f.requireHeld(outageLow, "a failed read must not hide an outage")
}

// Read-only mode still publishes computed state, so its load shedding decision follows the
// Powerwalls. It sends no command to a device. It sets an environment variable, so it cannot
// run in parallel.
func TestScenario_GridOutage_RecoveryFollowsPowerwalls(t *testing.T) {
	for _, scenario := range []struct {
		name          string
		recoveryLevel string
		readOnly      bool
	}{
		{name: "read-only yellow", recoveryLevel: "yellow", readOnly: true},
		{name: "read-only white", recoveryLevel: "white", readOnly: true},
		{name: "write-enabled white", recoveryLevel: "white"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			checkOutageRecovery(t, scenario.recoveryLevel, scenario.readOnly)
		})
	}
}

// fireDeferredRelease fires the timers of the scheduled releases until one ends shedding. The
// reconciler can see white before the energy handler runs. Both then schedule a release, and
// the later one replaces the earlier one. A replaced release does nothing.
func (f *outageFixture) fireDeferredRelease(deferred <-chan func()) {
	f.t.Helper()
	for f.ls.IsLoadSheddingOn() {
		select {
		case release := <-deferred:
			release()
		case <-time.After(3 * time.Second):
			f.t.Fatal("expected a deferred release that ends shedding")
		}
	}
}

func checkOutageRecovery(t *testing.T, recoveryLevel string, readOnly bool) {
	t.Helper()
	f := newOutageFixture(t, "yellow", true)
	f.sim.setSchedule(comfortLow)
	if !readOnly {
		f.server.SetState("sensor.weather_station_temperature", "30.0", nil)
	}
	stateManager := f.state
	if readOnly {
		stateManager = state.NewManager(f.client, testlogger.New(), true)
		require.NoError(t, stateManager.SyncFromHA())
	}
	f.ls = loadshedding.NewManager(context.Background(), f.client, stateManager, testlogger.New(), readOnly,
		shadowstate.NewSubscriptionRegistry(), nil, f.ev)
	f.ls.SetThermalBatteryPollIntervalForTesting(windowsPoll)
	f.ls.SetThermalBatteryHoldRevertDelayForTesting(0)
	f.ls.SetRateLimitIntervalForTesting(0)
	deferred := make(chan func(), 1)
	if recoveryLevel == "white" {
		f.ls.SetRateLimitIntervalForTesting(time.Hour)
		f.ls.SetDeferredActionTimerForTesting(func(run func()) { deferred <- run })
	}
	require.NoError(t, f.ls.Start())
	site := powerwallsim.New("Example A")
	server := httptest.NewServer(site)
	defer server.Close()
	t.Setenv("TESLA_CLIENT_ID", "")
	t.Setenv("POWERWALL_PROXY_URLS", server.URL)
	powerwalls := tesla.NewManager(context.Background(), testlogger.New(), readOnly, stateManager,
		shadowstate.NewSubscriptionRegistry(), 0, 0)
	snapshot := f.server.ServiceCallCount()

	t.Log("WHEN: The gateway reports an outage")
	require.NoError(t, site.SetFault("grid_down"))
	powerwalls.PollPowerwall()

	t.Log("THEN: The decision is the outage band")
	f.eventually(func() bool { return f.ls.GetShadowState().Outputs.ThermostatSettings.TempLow == outageLow },
		"the shedding decision must follow the grid")
	if !readOnly {
		f.requireHeld(outageLow, "the outage band must apply before recovery")
	}

	if recoveryLevel == "white" {
		t.Log("WHEN: Energy reaches white before the delayed release")
		require.NoError(t, stateManager.SetString("currentEnergyLevel", "white"))
		f.eventually(func() bool {
			outputs := f.ls.GetShadowState().Outputs
			return outputs.Active && outputs.ThermalBattery.SkipReason == "load shedding active"
		}, "shedding must block preconditioning while release is pending")

		beforeRelease := f.server.ServiceCallCount()
		if !readOnly {
			t.Log("WHEN: The hold switches report off before the climate entities report their schedules")
			f.sim.setSchedule(0)
		}
		f.fireDeferredRelease(deferred)
		if !readOnly {
			t.Log("THEN: No hold or target is reapplied while the outage targets are still visible")
			f.never(func() bool {
				return !f.sim.all(func(zone hvacSimZone) bool { return !zone.holdOn && zone.low == outageLow })
			}, "released zones must wait for schedule targets")
			for _, call := range f.server.GetServiceCallsSince(beforeRelease) {
				assert.False(t, call.Domain == "climate" && call.Service == "set_temperature",
					"the deferred release must not write a target before the schedule report")
			}
			t.Log("WHEN: The climate entities report their schedules, THEN: preconditioning starts at steady white")
			f.sim.changeAtThermostat(func(zone *hvacSimZone) { zone.low = comfortLow })
			f.eventually(func() bool { return f.ls.GetShadowState().Outputs.ThermalBattery.Active },
				"the schedule reports must trigger preconditioning")
			// The room is warm, so the first step lasts only one poll. Wait for the last step, which stays.
			f.requireHeld(comfortLow+2, "preconditioning must raise both heating targets above their schedules")
		}
		require.True(t, f.ls.GetShadowState().Outputs.ThermalBattery.Active,
			"the deferred release must reevaluate preconditioning")
	} else {
		t.Log("WHEN: The grid returns while yellow stays steady, THEN: the read-only decision clears")
		require.NoError(t, site.SetFault("clear"))
		powerwalls.PollPowerwall()
	}
	f.eventually(func() bool {
		output := f.ls.GetShadowState().Outputs
		return !output.Active && !output.ThermostatSettings.HoldMode && output.ThermostatSettings.TempLow == 0
	}, "the shedding decision must clear on recovery")
	if !readOnly {
		return
	}
	for _, call := range f.server.GetServiceCallsSince(snapshot) {
		if recoveryLevel == "white" &&
			(call.Domain == "input_text" || (call.Domain == "weather" && call.Service == "get_forecasts")) {
			continue
		}
		assert.Equal(t, "input_boolean", call.Domain, "read-only mode must not command a device")
	}
}

// Story: "The battery is full again after an outage. Store heat on top of my normal schedule,
// not on top of the freeze protection targets."
//
// Invariant: preconditioning never starts from the outage targets, however late or in whatever
// order the climate reports arrive. It starts once both zones report their schedules.
func TestScenario_GridOutage_PreconditioningStartsFromSchedule(t *testing.T) {
	t.Parallel()
	for _, scenario := range []struct {
		name     string
		delayed  bool
		readOnly bool
	}{
		{name: "delayed release", delayed: true},
		{name: "immediate release"},
		{name: "read-only delayed release", delayed: true, readOnly: true},
		{name: "read-only immediate release", readOnly: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			checkPreconditioningBaseline(t, scenario.delayed, scenario.readOnly)
		})
	}
}

func checkPreconditioningBaseline(t *testing.T, delayed, readOnly bool) {
	t.Helper()
	f := newOutageFixture(t, "yellow", false)
	f.server.SetState("sensor.weather_station_temperature", "30.0", nil)
	f.ls = loadshedding.NewManager(context.Background(), f.client, f.state, testlogger.New(), readOnly,
		shadowstate.NewSubscriptionRegistry(), nil, f.ev)
	f.ls.SetThermalBatteryPollIntervalForTesting(windowsPoll)
	f.ls.SetThermalBatteryHoldRevertDelayForTesting(0)
	f.ls.SetRateLimitIntervalForTesting(0)
	deferred := make(chan func(), 1)
	if delayed {
		f.ls.SetRateLimitIntervalForTesting(time.Hour)
		f.ls.SetDeferredActionTimerForTesting(func(run func()) { deferred <- run })
	}
	require.NoError(t, f.ls.Start())

	t.Log("GIVEN: The outage band applies at yellow")
	require.Equal(t, outageLow, f.ls.GetShadowState().Outputs.ThermostatSettings.TempLow)
	if !readOnly {
		f.requireHeld(outageLow, "the outage band must apply before recovery")
	}

	t.Log("WHEN: Energy reaches white and the holds are released, but the schedules are not reported yet")
	f.level("white")
	if delayed {
		f.fireDeferredRelease(deferred)
	}
	battery := func() shadowstate.ThermalBatteryState { return f.ls.GetShadowState().Outputs.ThermalBattery }
	if !readOnly {
		waiting := func(msg string) {
			t.Helper()
			f.never(func() bool {
				return battery().Active || !f.sim.all(func(z hvacSimZone) bool { return !z.holdOn && z.low <= comfortLow })
			}, msg)
		}
		waiting("the outage targets are not the schedule")

		t.Log("WHEN: The climate entities report a new room temperature, still with the outage targets")
		f.sim.setRoom(72.5)
		waiting("a fresh report with the outage targets is not the schedule either")

		t.Log("WHEN: Only one zone reports its schedule")
		first := true
		f.sim.changeAtThermostat(func(z *hvacSimZone) {
			if first {
				z.low, z.high = comfortLow, 74
			}
			first = false
		})
		waiting("preconditioning must wait for the other zone")

		t.Log("WHEN: Both zones report their schedules")
		f.sim.changeAtThermostat(func(z *hvacSimZone) { z.low, z.high = comfortLow, 74 })
	}

	t.Log("THEN: Preconditioning starts at steady white, from the schedule targets")
	f.eventually(func() bool { return battery().Active }, "preconditioning must start without a new energy event")
	require.Len(t, battery().SavedSetpoints, 2)
	for _, saved := range battery().SavedSetpoints {
		assert.Equal(t, comfortLow, saved.TargetLow, "the saved target must be the schedule target")
	}
	if !readOnly {
		f.requireHeld(comfortLow+2, "preconditioning must raise the schedule targets")
	}
}

// The same invariant for a cold zone that the paced recovery releases. After a restart the
// recovery knows no comfort target, so it releases the zone at a load shedding target.
func TestScenario_GridOutage_PreconditioningAfterPacedRelease(t *testing.T) {
	t.Parallel()
	f := newOutageFixture(t, "red", false)
	f.server.SetState("sensor.weather_station_temperature", "30.0", nil)
	f.startWithRateLimit(0)
	require.True(t, f.held(outageLow))

	t.Log("GIVEN: The app restarts after the grid returned, and walks a cold room to the normal band")
	f.ls.Stop()
	f.sim.setRoom(60)
	f.grid(true)
	f.startWithRateLimit(0)
	f.requireHeld(62, "the target must stay two degrees above the room")

	t.Log("WHEN: Energy reaches white, and a room report still carries the paced target")
	f.level("white")
	f.eventually(f.released, "the zones return to their schedules")
	f.sim.setRoom(61)
	t.Log("THEN: Preconditioning waits")
	f.never(f.ls.IsThermalBatteryActive, "the paced target is not the schedule")

	t.Log("WHEN: Both zones report a schedule near the room, THEN: preconditioning starts from it")
	f.sim.changeAtThermostat(func(z *hvacSimZone) { z.low, z.high = 63, 74 })
	f.eventually(f.ls.IsThermalBatteryActive, "preconditioning must start without a new energy event")
	for _, saved := range f.ls.GetShadowState().Outputs.ThermalBattery.SavedSetpoints {
		assert.Equal(t, 63.0, saved.TargetLow)
	}
}
