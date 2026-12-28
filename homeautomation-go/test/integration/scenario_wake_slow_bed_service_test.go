package integration

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"homeautomation/internal/config"
	"homeautomation/internal/plugins/lighting"
	"homeautomation/internal/plugins/sleephygiene"
	"homeautomation/internal/state"
	"homeautomation/internal/testlogger"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ============================================================================
// Wake With A Slow Bed Service
//
// User story:
//   "When I get up, the bedroom lights should respond at once. They should not
//    wait for the bed's cloud service."
//
// Sleep hygiene turns off both bed sides on a wake. State handlers run one
// after another, and sleep hygiene runs before lighting.
//
// INVARIANTS:
//   - A slow bed service never delays lighting or the wake-sequence flag.
//   - Both bed sides still get their off call after a normal wake.
//   - An off call that is not sent yet is dropped when the master is asleep
//     again, when sex mode starts (it sets the bed temperature), or on Stop.
// ============================================================================

const (
	slowBedLightingDebounce = 300 * time.Millisecond // the production value
	slowBedMargin           = 700 * time.Millisecond // slack for a loaded machine running -race
)

// setupSlowBedTest starts sleep hygiene and then lighting, which is the production order. The master is
// asleep while someone else is awake, so only isMasterAsleep can trigger the bedroom lights. Calls to
// climate.turn_off get no answer until release is called.
func setupSlowBedTest(t *testing.T) (
	server *MockHAServer, sleepMgr *sleephygiene.Manager, stateManager *state.Manager, release func(),
) {
	t.Helper()
	server, client, stateManager, baseCleanup := setupTest(t)
	t.Cleanup(baseCleanup)
	logger := testlogger.New()

	server.SetState("input_text.day_phase", "morning", nil)
	server.SetState("input_boolean.anyone_home", "on", nil)
	server.SetState("input_boolean.anyone_home_and_awake", "on", nil)
	server.SetState("input_boolean.master_asleep", "on", nil)
	waitForBoolState(t, stateManager, "isAnyoneHomeAndAwake", true)
	waitForBoolState(t, stateManager, "isMasterAsleep", true)

	sleepMgr = sleephygiene.NewManager(context.Background(), client, stateManager,
		config.NewLoader("../../configs", logger), logger, false, nil, nil)
	require.NoError(t, sleepMgr.Start())

	lightingConfig, err := lighting.LoadConfig(filepath.Join("testdata", "hue_config_test.yaml"))
	require.NoError(t, err)
	lightingMgr := lighting.NewManager(context.Background(), client, stateManager, lightingConfig, logger, false, nil)
	lightingMgr.SetDebounceDelay(slowBedLightingDebounce)
	require.NoError(t, lightingMgr.Start())
	t.Cleanup(lightingMgr.Stop)

	release = server.HoldServiceCalls("climate", "turn_off")
	t.Cleanup(release)
	return server, sleepMgr, stateManager, release
}

func bedOffEntities(server *MockHAServer, since int) []string {
	var entities []string
	for _, call := range filterServiceCalls(server.GetServiceCallsSince(since), "climate", "turn_off") {
		entity, _ := call.ServiceData["entity_id"].(string)
		entities = append(entities, entity)
	}
	return entities
}

func requireBedroomSceneWhileBedIsSlow(t *testing.T, server *MockHAServer, since int) {
	t.Helper()
	require.Eventually(t, func() bool {
		for _, call := range filterServiceCalls(server.GetServiceCallsSince(since), "scene", "turn_on") {
			if call.ServiceData["entity_id"] == "scene.master_bedroom_morning" {
				return true
			}
		}
		return false
	}, slowBedLightingDebounce+slowBedMargin, 5*time.Millisecond,
		"bedroom lights must react to the wake while the bed service is still silent")
}

// requireHandlersFree is waitForProcessing with a limit, because a handler that waits for the bed service
// would block waitForProcessing forever.
func requireHandlersFree(t *testing.T, stateManager *state.Manager) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		stateManager.WaitForProcessing()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a state handler is still waiting for the bed service")
	}
}

func requireBothBedSidesOff(t *testing.T, server *MockHAServer, since int) {
	t.Helper()
	waitForCondition(t, func() bool { return len(bedOffEntities(server, since)) >= 2 }, "both bed sides must be turned off")
	assert.ElementsMatch(t, []string{
		"climate.nick_s_eight_sleep_side_climate",
		"climate.caroline_s_eight_sleep_side_climate",
	}, bedOffEntities(server, since))
}

func TestScenario_UserStory_SlowBedServiceDoesNotDelayWakeLights(t *testing.T) {
	t.Parallel()
	t.Log("GIVEN: the master is asleep and the bed service does not answer")
	server, sleepMgr, _, release := setupSlowBedTest(t)
	defer sleepMgr.Stop()
	defer release()
	snapshot := server.ServiceCallCount()

	t.Log("WHEN: the master wakes")
	server.SetState("input_boolean.master_asleep", "off", nil)

	t.Log("THEN: the bedroom lights react before the bed service answers")
	requireBedroomSceneWhileBedIsSlow(t, server, snapshot)

	t.Log("AND: both bed sides are turned off once the service answers")
	release()
	requireBothBedSidesOff(t, server, snapshot)
}

func TestScenario_UserStory_SlowBedServiceDoesNotDelayWakeSequenceEnd(t *testing.T) {
	t.Parallel()
	t.Log("GIVEN: a wake sequence is active, so lighting skips the bedroom, and the bed service does not answer")
	server, sleepMgr, stateManager, release := setupSlowBedTest(t)
	defer sleepMgr.Stop()
	defer release()
	server.SetState("input_boolean.wake_sequence_active", "on", nil)
	waitForBoolState(t, stateManager, "isWakeSequenceActive", true)
	snapshot := server.ServiceCallCount()

	t.Log("WHEN: the master wakes")
	server.SetState("input_boolean.master_asleep", "off", nil)

	t.Log("THEN: the wake sequence ends and lighting takes the bedroom back before the bed service answers")
	require.Eventually(t, func() bool {
		active, err := stateManager.GetBool("isWakeSequenceActive")
		return err == nil && !active
	}, slowBedMargin, 5*time.Millisecond, "isWakeSequenceActive must clear while the bed service is still silent")
	requireBedroomSceneWhileBedIsSlow(t, server, snapshot)

	t.Log("AND: both bed sides are turned off once the service answers")
	release()
	requireBothBedSidesOff(t, server, snapshot)
}

func TestScenario_SlowBedService_NewerIntentDropsUnsentOff(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		newer func(t *testing.T, server *MockHAServer, stateManager *state.Manager)
	}{
		{"master is asleep again", func(t *testing.T, server *MockHAServer, stateManager *state.Manager) {
			server.SetState("input_boolean.master_asleep", "on", nil)
			waitForBoolState(t, stateManager, "isMasterAsleep", true)
		}},
		{"sex mode starts", func(t *testing.T, server *MockHAServer, stateManager *state.Manager) {
			server.SetState("input_text.music_playback_type", "sex", nil)
			waitForStringState(t, stateManager, "musicPlaybackType", "sex")
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			t.Log("GIVEN: the master woke and the first bed side's off call is still in flight")
			server, sleepMgr, stateManager, release := setupSlowBedTest(t)
			defer sleepMgr.Stop()
			defer release()
			snapshot := server.ServiceCallCount()
			server.SetState("input_boolean.master_asleep", "off", nil)
			waitForCondition(t, func() bool { return len(bedOffEntities(server, snapshot)) == 1 }, "first off call sent")

			t.Logf("WHEN: %s before the second side's call is sent", tt.name)
			tt.newer(t, server, stateManager)
			requireHandlersFree(t, stateManager)
			release()

			t.Log("THEN: the second side's stale off call is never sent")
			waitForServiceCallQuiescenceSince(t, server, snapshot, 300*time.Millisecond)
			assert.Len(t, bedOffEntities(server, snapshot), 1, "a stale off must not undo the newer intent")
		})
	}
}

func TestScenario_SlowBedService_StopEndsPendingOff(t *testing.T) {
	t.Parallel()
	t.Log("GIVEN: the master woke and the first bed side's off call is still in flight")
	server, sleepMgr, _, release := setupSlowBedTest(t)
	defer release()
	snapshot := server.ServiceCallCount()
	server.SetState("input_boolean.master_asleep", "off", nil)
	waitForCondition(t, func() bool { return len(bedOffEntities(server, snapshot)) == 1 }, "first off call sent")

	t.Log("WHEN: the plugin stops")
	stopped := make(chan struct{})
	go func() {
		sleepMgr.Stop()
		close(stopped)
	}()

	t.Log("THEN: Stop waits for the background work, and the second side's call is never sent")
	select {
	case <-stopped:
		t.Fatal("Stop returned while a bed off call was still in flight")
	case <-time.After(100 * time.Millisecond):
	}
	release()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("Stop did not return after the bed service answered")
	}
	assert.Len(t, bedOffEntities(server, snapshot), 1, "no off call may start after Stop")
}
