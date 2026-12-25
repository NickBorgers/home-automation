package loadshedding

import (
	"context"
	"testing"
	"time"

	"homeautomation/pkg/testutil"

	"github.com/stretchr/testify/assert"
)

// setupLoadSheddingEnv creates a test environment with thermostat hold switches initialized.
func setupLoadSheddingEnv(t *testing.T) *testutil.Env {
	t.Helper()
	env := testutil.NewEnv(t)
	env.MockHA.SetState(thermostatHoldHouse, "off", nil)
	env.MockHA.SetState(thermostatHoldSuite, "off", nil)
	err := env.StateMgr.SyncFromHA()
	assert.NoError(t, err)
	return env
}

func TestLoadShedding_EnergyStateRed(t *testing.T) {
	t.Parallel()
	env := setupLoadSheddingEnv(t)

	ls := NewManager(context.Background(), env.MockHA, env.StateMgr, env.Logger, false, nil, nil, testEVCharger)
	err := ls.Start()
	assert.NoError(t, err)
	defer ls.Stop()

	// Set energy state to red (handler executes synchronously via state subscriber)
	err = env.StateMgr.SetString("currentEnergyLevel", "red")
	assert.NoError(t, err)

	// Verify service calls
	calls := env.MockHA.GetServiceCalls()
	assert.GreaterOrEqual(t, len(calls), 4, "Expected at least 4 service calls (thermostat hold, temp range, EV charger, dehumidifier)")

	// Check for switch.turn_on call (thermostat holds)
	call := testutil.AssertServiceCall(t, calls, "switch", "turn_on")
	entities, ok := call.Data["entity_id"].([]string)
	assert.True(t, ok, "entity_id should be []string")
	assert.Contains(t, entities, thermostatHoldHouse)
	assert.Contains(t, entities, thermostatHoldSuite)

	// Check for climate.set_temperature call
	climateCall := testutil.AssertServiceCall(t, calls, "climate", "set_temperature")
	climateEntities, ok := climateCall.Data["entity_id"].([]string)
	assert.True(t, ok, "entity_id should be []string")
	assert.Contains(t, climateEntities, climateHouse)
	assert.Contains(t, climateEntities, climateSuite)
	assert.Equal(t, tempLowRestricted, climateCall.Data["target_temp_low"])
	assert.Equal(t, tempHighRestricted, climateCall.Data["target_temp_high"])

	// Check for switch.turn_off call (EV charger)
	evCall := testutil.FindServiceCallWithEntity(calls, "switch", "turn_off", testEVCharger.Switch)
	assert.NotNil(t, evCall, "Expected switch.turn_off service call for EV charger")

	// Check for switch.turn_off call (dehumidifier)
	dehumCall := testutil.FindServiceCallWithEntity(calls, "switch", "turn_off", dehumidifierSwitch)
	assert.NotNil(t, dehumCall, "Expected switch.turn_off service call for dehumidifier")
}

func TestLoadShedding_EnergyStateGreen(t *testing.T) {
	t.Parallel()
	env := testutil.NewEnv(t)

	// Initialize thermostat hold switches in mock (start with them on - load shedding active)
	env.MockHA.SetState(thermostatHoldHouse, "on", nil)
	env.MockHA.SetState(thermostatHoldSuite, "on", nil)

	err := env.StateMgr.SyncFromHA()
	assert.NoError(t, err)

	ls := NewManager(context.Background(), env.MockHA, env.StateMgr, env.Logger, false, nil, nil, testEVCharger)
	// Manually set loadSheddingOn to true to simulate that load shedding was previously enabled
	ls.loadSheddingOn = true
	ls.nonHVACLoadsShed = true

	err = ls.Start()
	assert.NoError(t, err)
	defer ls.Stop()

	// Set energy state to green (handler executes synchronously, should disable load shedding)
	err = env.StateMgr.SetString("currentEnergyLevel", "green")
	assert.NoError(t, err)

	// Verify service calls
	calls := env.MockHA.GetServiceCalls()
	assert.GreaterOrEqual(t, len(calls), 3, "Expected at least 3 service calls (thermostat hold off, EV charger on, dehumidifier off)")

	// Check for switch.turn_off call (thermostat holds)
	foundThermostatOff := false
	for _, call := range calls {
		if call.Domain == "switch" && call.Service == "turn_off" {
			entities, ok := call.Data["entity_id"].([]string)
			if ok {
				foundThermostatOff = true
				assert.Contains(t, entities, thermostatHoldHouse)
				assert.Contains(t, entities, thermostatHoldSuite)
			}
		}
	}
	assert.True(t, foundThermostatOff, "Expected switch.turn_off service call for thermostat holds")

	// Check for switch.turn_on call (EV charger)
	evCall := testutil.FindServiceCallWithEntity(calls, "switch", "turn_on", testEVCharger.Switch)
	assert.NotNil(t, evCall, "Expected switch.turn_on service call for EV charger")

	// Green leaves both EV charging policies available, but the dehumidifier is white-only.
	dehumCall := testutil.FindServiceCallWithEntity(calls, "switch", "turn_off", dehumidifierSwitch)
	assert.NotNil(t, dehumCall, "Expected switch.turn_off service call for dehumidifier")
	assert.Nil(t, testutil.FindServiceCallWithEntity(calls, "switch", "turn_on", dehumidifierSwitch),
		"Green must not turn on the dehumidifier")
}

func TestLoadShedding_EnergyStateWhite(t *testing.T) {
	t.Parallel()
	env := testutil.NewEnv(t)

	// Initialize thermostat hold switches in mock (start with them on - load shedding active)
	env.MockHA.SetState(thermostatHoldHouse, "on", nil)
	env.MockHA.SetState(thermostatHoldSuite, "on", nil)

	err := env.StateMgr.SyncFromHA()
	assert.NoError(t, err)

	ls := NewManager(context.Background(), env.MockHA, env.StateMgr, env.Logger, false, nil, nil, testEVCharger)
	// Manually set loadSheddingOn to true to simulate that load shedding was previously enabled
	ls.loadSheddingOn = true
	ls.nonHVACLoadsShed = true

	err = ls.Start()
	assert.NoError(t, err)
	defer ls.Stop()

	// Set energy state to white (handler executes synchronously, should disable load shedding)
	err = env.StateMgr.SetString("currentEnergyLevel", "white")
	assert.NoError(t, err)

	// Verify service calls: white restores HVAC, EV charger, and dehumidifier.
	// Unlike green (which sheds the dehumidifier), white is the only level that turns it on.
	calls := env.MockHA.GetServiceCalls()
	assert.GreaterOrEqual(t, len(calls), 3, "Expected at least 3 service calls (thermostat hold off, EV charger on, dehumidifier on)")

	foundThermostatOff := false
	for _, call := range calls {
		if call.Domain == "switch" && call.Service == "turn_off" {
			_, ok := call.Data["entity_id"].([]string)
			if ok {
				foundThermostatOff = true
			}
		}
	}
	assert.True(t, foundThermostatOff, "Expected switch.turn_off for thermostat holds")

	// Check for switch.turn_on call (EV charger)
	evCall := testutil.FindServiceCallWithEntity(calls, "switch", "turn_on", testEVCharger.Switch)
	assert.NotNil(t, evCall, "Expected switch.turn_on service call for EV charger")

	// Check for switch.turn_on call (dehumidifier)
	dehumCall := testutil.FindServiceCallWithEntity(calls, "switch", "turn_on", dehumidifierSwitch)
	assert.NotNil(t, dehumCall, "Expected switch.turn_on service call for dehumidifier")
}

func TestLoadShedding_RateLimiting(t *testing.T) {
	t.Parallel()
	env := setupLoadSheddingEnv(t)

	ls := NewManager(context.Background(), env.MockHA, env.StateMgr, env.Logger, false, nil, nil, testEVCharger)

	// Override minimum action interval for testing
	err := ls.Start()
	assert.NoError(t, err)
	defer ls.Stop()

	// First change to red (handler executes synchronously)
	err = env.StateMgr.SetString("currentEnergyLevel", "red")
	assert.NoError(t, err)

	initialCallCount := len(env.MockHA.GetServiceCalls())
	assert.Greater(t, initialCallCount, 0, "First action should execute")

	// Snapshot service call count to make counting easier
	snapshot := env.MockHA.ServiceCallCount()

	// Immediately change to green (should be rate limited)
	err = env.StateMgr.SetString("currentEnergyLevel", "green")
	assert.NoError(t, err)

	// The thermostat and EV charger restore is rate limited. Dehumidifier shedding is not,
	// because it must turn off promptly outside white.
	calls := env.MockHA.GetServiceCallsSince(snapshot)
	assert.Len(t, calls, 2, "Expected: input_text.set_value for currentEnergyLevel + switch.turn_off for dehumidifier; thermostat/EV restore is rate limited")
	assert.NotNil(t, testutil.FindServiceCallWithEntity(calls, "switch", "turn_off", dehumidifierSwitch))
	assert.Nil(t, testutil.FindServiceCallWithEntity(calls, "switch", "turn_on", dehumidifierSwitch),
		"A deferred EV/HVAC restore must not restore the dehumidifier at green")
	assert.Nil(t, testutil.FindServiceCallWithEntity(calls, "switch", "turn_on", testEVCharger.Switch),
		"EV charger restore should be rate limited")
}

func TestLoadShedding_StartStop(t *testing.T) {
	t.Parallel()
	env := setupLoadSheddingEnv(t)

	ls := NewManager(context.Background(), env.MockHA, env.StateMgr, env.Logger, false, nil, nil, testEVCharger)

	// Start
	err := ls.Start()
	assert.NoError(t, err)
	assert.True(t, ls.enabled)

	// Try starting again (should fail)
	err = ls.Start()
	assert.Error(t, err)

	// Stop
	ls.Stop()
	assert.False(t, ls.enabled)

	// Stopping again should be safe
	ls.Stop()
	assert.False(t, ls.enabled)
}

func TestLoadShedding_UnknownState(t *testing.T) {
	t.Parallel()
	env := setupLoadSheddingEnv(t)

	ls := NewManager(context.Background(), env.MockHA, env.StateMgr, env.Logger, false, nil, nil, testEVCharger)
	err := ls.Start()
	assert.NoError(t, err)
	defer ls.Stop()

	// Set unknown state (handler executes synchronously)
	err = env.StateMgr.SetString("currentEnergyLevel", "purple")
	assert.NoError(t, err)

	// Should only have the SetString call, no load shedding actions for unknown state
	calls := env.MockHA.GetServiceCalls()
	assert.Equal(t, 1, len(calls), "Unknown state should only have SetString call, no load shedding actions")
	// Verify it's the SetString call
	assert.Equal(t, "input_text", calls[0].Domain)
	assert.Equal(t, "set_value", calls[0].Service)
}

// Yellow is the wide hysteresis band covering normal arbitrage operation.
// It sheds only the dehumidifier, which runs only at white. HVAC and the EV
// charger are not touched.
func TestLoadShedding_EnergyStateYellow_ShedsOnlyDehumidifier(t *testing.T) {
	t.Parallel()
	env := setupLoadSheddingEnv(t)

	ls := NewManager(context.Background(), env.MockHA, env.StateMgr, env.Logger, false, nil, nil, testEVCharger)
	err := ls.Start()
	assert.NoError(t, err)
	defer ls.Stop()

	// Set energy state to yellow
	err = env.StateMgr.SetString("currentEnergyLevel", "yellow")
	assert.NoError(t, err)

	calls := env.MockHA.GetServiceCalls()

	// Verify the dehumidifier was turned off at yellow
	dehumOff := testutil.FindServiceCallWithEntity(calls, "switch", "turn_off", dehumidifierSwitch)
	assert.NotNil(t, dehumOff, "Dehumidifier should be shed at yellow")

	// Verify EV charger was NOT touched at yellow
	evOff := testutil.FindServiceCallWithEntity(calls, "switch", "turn_off", testEVCharger.Switch)
	assert.Nil(t, evOff, "EV charger should not be shed at yellow")

	// Verify HVAC was NOT touched (no thermostat hold changes)
	thermostatCall := testutil.FindServiceCallWithEntity(calls, "switch", "turn_on", thermostatHoldHouse)
	assert.Nil(t, thermostatCall, "HVAC should NOT be touched at yellow energy level")

	// Verify load shedding is NOT active
	assert.False(t, ls.IsLoadSheddingOn(), "Load shedding should not be active at yellow")
}

// User story: EV charging takes priority below white.
// INVARIANT: leaving white turns off only the dehumidifier, and only returning
// to white restores it.
func TestScenario_UserStory_DehumidifierRunsOnlyAtWhite(t *testing.T) {
	t.Parallel()
	env := setupLoadSheddingEnv(t)

	ls := NewManager(context.Background(), env.MockHA, env.StateMgr, env.Logger, false, nil, nil, testEVCharger)
	err := ls.Start()
	assert.NoError(t, err)
	defer ls.Stop()

	t.Log("GIVEN: Energy level is white and the dehumidifier has been restored")
	assert.NoError(t, env.StateMgr.SetString("currentEnergyLevel", "white"))
	snapshot := env.MockHA.ServiceCallCount()

	t.Log("WHEN: Energy level drops to green")
	assert.NoError(t, env.StateMgr.SetString("currentEnergyLevel", "green"))

	t.Log("THEN: The dehumidifier is turned off")
	calls := env.MockHA.GetServiceCallsSince(snapshot)
	assert.NotNil(t, testutil.FindServiceCallWithEntity(calls, "switch", "turn_off", dehumidifierSwitch))
	assert.Nil(t, testutil.FindServiceCallWithEntity(calls, "switch", "turn_off", testEVCharger.Switch),
		"Green must not shed the EV charger")

	t.Log("WHEN: Energy level climbs back to white")
	snapshot = env.MockHA.ServiceCallCount()
	assert.NoError(t, env.StateMgr.SetString("currentEnergyLevel", "white"))

	t.Log("THEN: The dehumidifier is turned on again")
	calls = env.MockHA.GetServiceCallsSince(snapshot)
	assert.NotNil(t, testutil.FindServiceCallWithEntity(calls, "switch", "turn_on", dehumidifierSwitch))

	t.Log("THEN: The EV charger was not shed while returning to white")
	whiteCalls := env.MockHA.GetServiceCallsSince(snapshot)
	assert.Nil(t, testutil.FindServiceCallWithEntity(whiteCalls, "switch", "turn_off", testEVCharger.Switch))

	t.Log("WHEN: Energy level drops to yellow and then climbs back to white")
	assert.NoError(t, env.StateMgr.SetString("currentEnergyLevel", "yellow"))
	snapshot = env.MockHA.ServiceCallCount()
	assert.NoError(t, env.StateMgr.SetString("currentEnergyLevel", "white"))

	t.Log("THEN: White restores the dehumidifier without changing the EV charger")
	calls = env.MockHA.GetServiceCallsSince(snapshot)
	assert.NotNil(t, testutil.FindServiceCallWithEntity(calls, "switch", "turn_on", dehumidifierSwitch))
	assert.Nil(t, testutil.FindServiceCallWithEntity(calls, "switch", "turn_on", testEVCharger.Switch))
	assert.Nil(t, testutil.FindServiceCallWithEntity(calls, "switch", "turn_off", testEVCharger.Switch))
}

func TestLoadShedding_WhiteToYellowOrRedShedsDehumidifier(t *testing.T) {
	t.Parallel()

	for _, level := range []string{"yellow", "red"} {
		t.Run(level, func(t *testing.T) {
			env := setupLoadSheddingEnv(t)
			ls := NewManager(context.Background(), env.MockHA, env.StateMgr, env.Logger, false, nil, nil, testEVCharger)
			assert.NoError(t, ls.Start())
			defer ls.Stop()

			assert.NoError(t, env.StateMgr.SetString("currentEnergyLevel", "white"))
			snapshot := env.MockHA.ServiceCallCount()
			assert.NoError(t, env.StateMgr.SetString("currentEnergyLevel", level))

			calls := env.MockHA.GetServiceCallsSince(snapshot)
			assert.NotNil(t, testutil.FindServiceCallWithEntity(calls, "switch", "turn_off", dehumidifierSwitch))
			assert.Nil(t, testutil.FindServiceCallWithEntity(calls, "switch", "turn_on", dehumidifierSwitch))
		})
	}
}

// White after an already-restored dehumidifier must not send a redundant turn_on.
func TestLoadShedding_WhiteDoesNotRestoreDehumidifierTwice(t *testing.T) {
	t.Parallel()
	env := setupLoadSheddingEnv(t)

	ls := NewManager(context.Background(), env.MockHA, env.StateMgr, env.Logger, false, nil, nil, testEVCharger)
	err := ls.Start()
	assert.NoError(t, err)
	defer ls.Stop()

	assert.NoError(t, env.StateMgr.SetString("currentEnergyLevel", "white"))
	snapshot := env.MockHA.ServiceCallCount()
	ls.handleEnergyChange("currentEnergyLevel", "white", "white")

	calls := env.MockHA.GetServiceCallsSince(snapshot)
	assert.Nil(t, testutil.FindServiceCallWithEntity(calls, "switch", "turn_on", dehumidifierSwitch),
		"Dehumidifier is already restored; white should not send another turn_on")
}

// After a restart the manager does not know the plug state, so the first
// white level turns the dehumidifier on.
func TestLoadShedding_RestartAtWhiteRestoresDehumidifier(t *testing.T) {
	t.Parallel()
	env := setupLoadSheddingEnv(t)
	assert.NoError(t, env.StateMgr.SetString("currentEnergyLevel", "white"))

	ls := NewManager(context.Background(), env.MockHA, env.StateMgr, env.Logger, false, nil, nil, testEVCharger)
	assert.NoError(t, ls.Start())
	defer ls.Stop()

	calls := env.MockHA.GetServiceCalls()
	assert.NotNil(t, testutil.FindServiceCallWithEntity(calls, "switch", "turn_on", dehumidifierSwitch))
}

// READ_ONLY must log the shed and send nothing.
func TestLoadShedding_YellowReadOnlySendsNoCommands(t *testing.T) {
	t.Parallel()
	env := setupLoadSheddingEnv(t)

	ls := NewManager(context.Background(), env.MockHA, env.StateMgr, env.Logger, true, nil, nil, testEVCharger)
	assert.NoError(t, ls.Start())
	defer ls.Stop()

	assert.NoError(t, env.StateMgr.SetString("currentEnergyLevel", "yellow"))
	for _, call := range env.MockHA.GetServiceCalls() {
		assert.NotEqual(t, "switch", call.Domain, "READ_ONLY must not send switch commands")
	}
}

// Yellow with previously-engaged load shedding carries the load-shed state
// (does not restore the EV charger/dehumidifier or release thermostat holds).
func TestLoadShedding_YellowCarriesPriorLoadShedState(t *testing.T) {
	t.Parallel()
	env := setupLoadSheddingEnv(t)

	ls := NewManager(context.Background(), env.MockHA, env.StateMgr, env.Logger, false, nil, nil, testEVCharger)
	err := ls.Start()
	assert.NoError(t, err)
	defer ls.Stop()

	// First drop to red — full load shed engages
	err = env.StateMgr.SetString("currentEnergyLevel", "red")
	assert.NoError(t, err)
	assert.True(t, ls.IsLoadSheddingOn(), "Load shedding should be on after red")

	// Climb back to yellow
	snapshot := env.MockHA.ServiceCallCount()
	err = env.StateMgr.SetString("currentEnergyLevel", "yellow")
	assert.NoError(t, err)

	// Verify no restore calls were made (yellow carries the shed state)
	calls := env.MockHA.GetServiceCallsSince(snapshot)
	evOn := testutil.FindServiceCallWithEntity(calls, "switch", "turn_on", testEVCharger.Switch)
	assert.Nil(t, evOn, "EV charger should not be restored at yellow")
	dehumOn := testutil.FindServiceCallWithEntity(calls, "switch", "turn_on", dehumidifierSwitch)
	assert.Nil(t, dehumOn, "Dehumidifier should not be restored at yellow")

	// Load shedding should still be considered on (no disable was called)
	assert.True(t, ls.IsLoadSheddingOn(), "Load shedding should remain on through yellow hysteresis")
}

func TestLoadShedding_RedToGreenTransition(t *testing.T) {
	t.Parallel()
	env := setupLoadSheddingEnv(t)

	ls := NewManager(context.Background(), env.MockHA, env.StateMgr, env.Logger, false, nil, nil, testEVCharger)

	// Manually set last action to past to avoid rate limiting
	ls.lastAction = time.Now().Add(-2 * time.Hour)

	err := ls.Start()
	assert.NoError(t, err)
	defer ls.Stop()

	// Set to red (handler executes synchronously)
	err = env.StateMgr.SetString("currentEnergyLevel", "red")
	assert.NoError(t, err)

	// Reset rate limit to allow next action
	ls.lastAction = time.Now().Add(-2 * time.Hour)

	// Set to green (handler executes synchronously)
	err = env.StateMgr.SetString("currentEnergyLevel", "green")
	assert.NoError(t, err)

	calls := env.MockHA.GetServiceCalls()

	// Should have both turn_on and turn_off calls
	testutil.AssertServiceCall(t, calls, "switch", "turn_on")
	testutil.AssertServiceCall(t, calls, "switch", "turn_off")
}

func TestManagerReset(t *testing.T) {
	t.Parallel()
	env := testutil.NewEnv(t)

	// Set up initial state
	env.StateMgr.SetString("currentEnergyLevel", "high")

	manager := NewManager(context.Background(), env.MockHA, env.StateMgr, env.Logger, false, nil, nil, testEVCharger)

	err := manager.Start()
	assert.NoError(t, err)
	defer manager.Stop()

	// Reset should re-evaluate thermostat control
	err = manager.Reset()
	assert.NoError(t, err)
}

// TestLoadShedding_DeferredActionAfterRateLimit tests that when an action is
// rate-limited, it gets automatically retried after the rate limit expires.
func TestLoadShedding_DeferredActionAfterRateLimit(t *testing.T) {
	t.Parallel()
	env := setupLoadSheddingEnv(t)

	ls := NewManager(context.Background(), env.MockHA, env.StateMgr, env.Logger, false, nil, nil, testEVCharger)

	// Use a short rate limit interval for testing (100ms instead of 1 hour)
	ls.SetRateLimitIntervalForTesting(100 * time.Millisecond)

	// Set up a channel to signal when the deferred action completes
	deferredDone := make(chan struct{}, 1)
	ls.SetDeferredActionDoneCallback(func() {
		deferredDone <- struct{}{}
	})

	err := ls.Start()
	assert.NoError(t, err)
	defer ls.Stop()

	// Step 1: Set energy state to red (enables load shedding synchronously)
	err = env.StateMgr.SetString("currentEnergyLevel", "red")
	assert.NoError(t, err)

	// Verify load shedding was enabled
	calls := env.MockHA.GetServiceCalls()
	testutil.AssertServiceCall(t, calls, "switch", "turn_on")

	// Simulate thermostats now being in hold mode
	env.MockHA.SetState(thermostatHoldHouse, "on", nil)
	env.MockHA.SetState(thermostatHoldSuite, "on", nil)

	// Snapshot service call count for cleaner verification
	snapshot := env.MockHA.ServiceCallCount()

	// Step 2: Immediately set energy state to white (should be rate-limited and deferred)
	err = env.StateMgr.SetString("currentEnergyLevel", "white")
	assert.NoError(t, err)

	// Step 3: Wait for the deferred action to complete via callback
	select {
	case <-deferredDone:
		// Deferred action executed
	case <-time.After(5 * time.Second):
		t.Fatal("Timed out waiting for deferred action to execute")
	}

	// Step 4: Verify the deferred disable action was executed
	calls = env.MockHA.GetServiceCallsSince(snapshot)
	foundThermostatOff := false
	for _, call := range calls {
		if call.Domain == "switch" && call.Service == "turn_off" {
			entities, ok := call.Data["entity_id"].([]string)
			if ok {
				foundThermostatOff = true
				assert.Contains(t, entities, thermostatHoldHouse)
				assert.Contains(t, entities, thermostatHoldSuite)
			}
		}
	}
	assert.True(t, foundThermostatOff,
		"Deferred action should execute switch.turn_off for thermostat holds after rate limit expires")

	// Verify EV charger was turned on in deferred action
	evCall := testutil.FindServiceCallWithEntity(calls, "switch", "turn_on", testEVCharger.Switch)
	assert.NotNil(t, evCall,
		"Deferred action should execute switch.turn_on for EV charger after rate limit expires")

	// Verify dehumidifier was turned on when the level reached white
	dehumCall := testutil.FindServiceCallWithEntity(calls, "switch", "turn_on", dehumidifierSwitch)
	assert.NotNil(t, dehumCall,
		"White should execute switch.turn_on for dehumidifier")

	// Verify load shedding state is now disabled
	assert.False(t, ls.IsLoadSheddingOn(), "Load shedding should be disabled after deferred action")
}

// TestLoadShedding_DeferredActionCancelledByNewAction tests that if a new
// action comes in that supersedes the deferred action, the deferred action
// is cancelled appropriately.
func TestLoadShedding_DeferredActionCancelledByNewAction(t *testing.T) {
	t.Parallel()
	env := setupLoadSheddingEnv(t)

	ls := NewManager(context.Background(), env.MockHA, env.StateMgr, env.Logger, false, nil, nil, testEVCharger)

	// Use a short rate limit interval for testing
	ls.SetRateLimitIntervalForTesting(200 * time.Millisecond)

	// Track if deferred action fires (it should NOT in this test)
	deferredFired := make(chan struct{}, 1)
	ls.SetDeferredActionDoneCallback(func() {
		deferredFired <- struct{}{}
	})

	err := ls.Start()
	assert.NoError(t, err)
	defer ls.Stop()

	// Step 1: Set energy state to red (enables load shedding synchronously)
	err = env.StateMgr.SetString("currentEnergyLevel", "red")
	assert.NoError(t, err)

	// Simulate thermostats now being in hold mode
	env.MockHA.SetState(thermostatHoldHouse, "on", nil)
	env.MockHA.SetState(thermostatHoldSuite, "on", nil)

	snapshot := env.MockHA.ServiceCallCount()

	// Step 2: Set energy state to white (rate-limited, deferred)
	err = env.StateMgr.SetString("currentEnergyLevel", "white")
	assert.NoError(t, err)

	// Step 3: Before deferred action fires, go back to red
	err = env.StateMgr.SetString("currentEnergyLevel", "red")
	assert.NoError(t, err)

	// Step 4: Wait for what would have been the deferred action time plus buffer.
	// The deferred action should NOT fire because it was cancelled.
	select {
	case <-deferredFired:
		t.Fatal("Deferred action should have been cancelled but it fired")
	case <-time.After(500 * time.Millisecond):
		// Good - deferred action did not fire
	}

	// Verify that the deferred disable did not release thermostat holds or restore
	// the EV charger. The new red level does turn the dehumidifier off promptly.
	calls := env.MockHA.GetServiceCallsSince(snapshot)
	// Thermostat holds are issued with entity_id as []string — FindServiceCallWithEntity
	// only matches plain string entity_id, so check the slice form directly.
	for _, call := range calls {
		if call.Domain == "switch" && call.Service == "turn_off" {
			if entities, ok := call.Data["entity_id"].([]string); ok {
				assert.NotContains(t, entities, thermostatHoldHouse,
					"deferred disable must not have released thermostat holds")
			}
		}
	}
	assert.Nil(t, testutil.FindServiceCallWithEntity(calls, "switch", "turn_on", testEVCharger.Switch))
	assert.NotNil(t, testutil.FindServiceCallWithEntity(calls, "switch", "turn_off", dehumidifierSwitch))

	// Load shedding should still be on
	assert.True(t, ls.IsLoadSheddingOn(), "Load shedding should remain enabled")
}
