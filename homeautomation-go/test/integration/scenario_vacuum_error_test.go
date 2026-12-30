package integration

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"homeautomation/internal/alert"
	"homeautomation/internal/clock"
	"homeautomation/internal/ha"
	"homeautomation/internal/housemap"
	"homeautomation/internal/notify"
	"homeautomation/internal/ntfy"
	"homeautomation/internal/plugins/vacuum"
	"homeautomation/internal/state"
	"homeautomation/internal/testlogger"
	"homeautomation/internal/tts"
	"homeautomation/internal/valetudo/valetudotest"
	pkgha "homeautomation/pkg/ha"
	"homeautomation/pkg/occupancy"
	"homeautomation/pkg/plugin"
	pkgstate "homeautomation/pkg/state"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// ============================================================================
// Vacuum Error Announcement Tests
//
// User story:
//   "When Casper reports an actionable error (e.g. 'Mop Dock Clean
//    Water Tank empty'), I want a spoken TTS announcement on common-area
//    speakers so I can address it. While I'm asleep, suppress the
//    announcement. Re-announce every 2 hours until the error clears."
//
// INVARIANTS:
//   - "No error" must NEVER trigger a TTS call.
//   - When master is asleep (vacuum uses UrgencyDeferable), the
//     error must be tracked but NOT spoken.
//   - The same error string re-emitted by HA must NOT cause an immediate
//     duplicate announcement (the repeat timer governs cadence).
//   - After the error clears, no further announcements occur.
// ============================================================================

const vacuumErrorEntity = "sensor.valetudo_test_error"

func TestScenario_VacuumError_ReachabilityUsesScheduledTarget(t *testing.T) {
	t.Parallel()
	const generic = "Casper needs attention: Cannot reach target"
	for _, test := range []struct {
		name    string
		targets int
		message string
	}{
		{"single room", 1, generic + ". Scheduled room: pantry."},
		{"multiple rooms", 2, generic},
		{"no run", 0, generic},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			server, client, states, cleanup := setupTest(t)
			t.Cleanup(cleanup)
			clk := clock.NewMockClock(vacuumT0)
			server.SetState(vacuumErrorEntity, "No error", nil)
			for index, room := range []string{"pantry", "kitchen"} {
				dirty := "off"
				if index < test.targets {
					dirty = "on"
				}
				entity := "input_boolean.vacuum_dirty_" + room
				server.SetState(entity, dirty, nil)
				server.SetState("input_datetime.vacuum_cleaned_"+room, "", map[string]interface{}{
					"timestamp": float64(vacuumT0.Add(-time.Hour).Unix()),
				})
			}
			require.NoError(t, states.SetBool("isMasterAsleep", false))
			robot := valetudotest.New()
			t.Cleanup(robot.Close)
			x, y := vacuumPixel(1, 1)
			robot.SetChargerPixel(x, y)
			robot.SetRobotPixel(x, y, true)
			robot.AddSegment("1", "Pantry")
			robot.AddSegment("2", "Kitchen")
			hub := occupancy.NewHub()
			hub.Publish(map[string]occupancy.Status{"mud": {Seen: true}, "pantry": {Seen: true}, "kitchen": {Seen: true}})
			configDir := t.TempDir()
			mapPath := filepath.Join("..", "..", "internal", "plugins", "vacuum", "testdata", housemap.FileName)
			mapData, err := os.ReadFile(mapPath)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(configDir, housemap.FileName), mapData, 0o600))
			config := fmt.Sprintf(`vacuum:
  error_sensor_id: %s
  announcement: {repeat_interval: 2m}
  scheduler:
    mode: active
    valetudo_url: %q
    track_interval: 10ms
    batch: {max_cost: 100}
    rooms:
      pantry: {segment_id: "1", full: 24h}
      kitchen: {segment_id: "2", full: 24h}
`, vacuumErrorEntity, robot.URL)
			require.NoError(t, os.WriteFile(filepath.Join(configDir, "vacuum_config.yaml"), []byte(config), 0o600))
			logger := testlogger.New()
			synth := &tts.MockSynthesizer{URL: "http://test/audio/vacuum.mp3"}
			notifier := notify.NewManager(client, states, synth, notify.DefaultConfig(), logger, false)
			push := ntfy.NewMockClient()
			vacuumPlugin, err := plugin.Get("vacuum").Factory(&plugin.Context{
				ShutdownCtx: context.Background(), HAClient: pkgha.WrapClient(client), StateManager: pkgstate.WrapManager(states),
				Logger: logger, ConfigDir: configDir, TimeProvider: clk, Occupancy: hub,
				Notifier: notifier, AlertNotifier: alert.NewManager(push, notifier, logger),
			})
			require.NoError(t, err)
			manager := vacuumPlugin.(interface{ GetManager() *vacuum.Manager }).GetManager()
			manager.SetRepeatCheckIntervalForTest(time.Hour)

			t.Log("GIVEN: The scheduler has the expected target set before the robot reports an error")
			require.NoError(t, vacuumPlugin.Start())
			t.Cleanup(vacuumPlugin.Stop)
			require.Eventually(t, func() bool {
				scheduler := manager.GetShadowState().Outputs.Scheduler
				return scheduler != nil && scheduler.Plan != nil
			}, stateWaitTimeout, statePollInterval)
			clk.Advance(2 * time.Minute)
			require.Eventually(t, func() bool {
				scheduler := manager.GetShadowState().Outputs.Scheduler
				if test.targets == 0 {
					return scheduler.Run == nil
				}
				return scheduler.Run != nil && len(scheduler.Run.Targets) == test.targets
			}, stateWaitTimeout, statePollInterval)

			t.Log("WHEN: The robot reports Cannot reach target two minutes later")
			clk.Advance(2 * time.Minute)
			robot.SetStatus("error", "none")
			server.SetState(vacuumErrorEntity, "Cannot reach target", nil)
			require.Eventually(t, func() bool {
				return manager.GetShadowState().Outputs.AnnouncementsSinceErrorBegan == 1
			}, stateWaitTimeout, statePollInterval)

			t.Log("THEN: Speech and push name only a single known target, including on the next reminder")
			if test.targets > 0 {
				robot.SetStatus("idle", "none")
				require.Eventually(t, func() bool {
					return manager.GetShadowState().Outputs.Scheduler.Run == nil
				}, stateWaitTimeout, statePollInterval)
			}
			clk.Advance(3 * time.Minute)
			manager.TickRepeatForTest()
			assert.Equal(t, []string{test.message, test.message}, synth.Messages())
			calls := push.GetCalls()
			require.Len(t, calls, 2)
			assert.Equal(t, test.message, calls[0].Body)
			assert.Equal(t, test.message, calls[1].Body)
		})
	}
}

type vacuumEnv struct {
	server   *MockHAServer
	client   *ha.Client
	manager  *state.Manager
	logger   *zap.Logger
	vacuum   *vacuum.Manager
	synth    *tts.MockSynthesizer
	notifier *notify.Manager
	ntfy     *ntfy.MockClient
}

type sleepPlaybackState struct{ active atomic.Bool }

func (s *sleepPlaybackState) IsBedroomSleepPlaybackActive() bool { return s.active.Load() }

func setupVacuumTest(t *testing.T, fixedTime time.Time) (*vacuumEnv, func()) {
	env, _, cleanup := setupVacuumTestWithDebounce(t, fixedTime, 0)
	return env, cleanup
}

// setupVacuumTestWithDebounce wires the vacuum plugin with an UnavailableDebouncer
// driven by a MockClock. The returned clock is only meaningful when
// unavailableDebounce > 0; callers that don't use a debounce can discard it.
func setupVacuumTestWithDebounce(t *testing.T, fixedTime time.Time, unavailableDebounce time.Duration) (*vacuumEnv, *clock.MockClock, func()) {
	t.Helper()
	server, client, manager, baseCleanup := setupTest(t)
	logger := testlogger.New()

	// Pre-seed the sensor with the healthy "No error" state so the plugin's
	// initial GetState call sees it.
	server.SetState(vacuumErrorEntity, "No error", nil)
	server.SetState("input_boolean.vacuum_water_empty", "off", nil)

	cfg := &vacuum.Config{}
	cfg.Vacuum.ErrorSensorID = vacuumErrorEntity
	cfg.Vacuum.NoErrorValue = "No error"
	cfg.Vacuum.Announcement.MessagePrefix = "Casper needs attention"
	cfg.Vacuum.Announcement.RepeatInterval = 2 * time.Hour
	cfg.Vacuum.Announcement.Speakers = []string{
		"media_player.kitchen",
		"media_player.sitting_room",
		"media_player.front_room",
		"media_player.kids_bathroom",
	}
	cfg.Vacuum.ClearAnnouncement.Message = "You have satisfied Casper"
	cfg.Vacuum.ClearAnnouncement.ResolutionConditions = []vacuum.ResolutionCondition{
		{EntityID: "input_boolean.vacuum_water_empty", ResolvedValue: "off"},
	}

	cfg.Vacuum.ClearAnnouncement.SelfClearingErrors = []string{"Cannot reach target"}

	tp := plugin.FixedTimeProvider{FixedTime: fixedTime}
	// Use a real notifier with a fake TTS synthesizer so the resulting
	// media_player.play_media service call flows through the mock HA server
	// (where the test asserts it). The synth records the spoken text so the
	// test can verify the message content without parsing the HA call.
	notifyCfg := notify.DefaultConfig()
	synth := &tts.MockSynthesizer{URL: "http://test/audio/vacuum.mp3"}
	notifier := notify.NewManager(client, manager, synth, notifyCfg, logger, false)
	ntfyMock := ntfy.NewMockClient()
	alerter := alert.NewManager(ntfyMock, notifier, logger)
	mgr := vacuum.NewManager(context.Background(), client, manager, alerter, notifier, cfg, logger, false, tp, nil)
	mgr.SetRepeatCheckIntervalForTest(time.Hour) // park the background ticker; tests drive ticks explicitly
	clk := clock.NewMockClock(fixedTime)
	if unavailableDebounce > 0 {
		mgr.SetUnavailableDebounceForTest(unavailableDebounce, clk)
	}
	require.NoError(t, mgr.Start(), "vacuum plugin should start")

	env := &vacuumEnv{
		server: server, client: client, manager: manager, logger: logger, vacuum: mgr, synth: synth,
		notifier: notifier, ntfy: ntfyMock,
	}

	cleanup := func() {
		mgr.Stop()
		baseCleanup()
	}
	return env, clk, cleanup
}

// TestScenario_VacuumError_TransientClearWhileConditionUnresolved replays the
// production ordering where a run reports no water, the error sensor briefly
// clears as the robot starts again, and the scheduler's durable condition is
// still active.
func TestScenario_VacuumError_TransientClearWhileConditionUnresolved(t *testing.T) {
	t.Parallel()
	fixedTime := time.Date(2026, 12, 1, 2, 42, 0, 0, time.UTC)
	env, clk, cleanup := setupVacuumTestWithDebounce(t, fixedTime, 0)
	defer cleanup()
	env.vacuum.SetClearConfirmationForTest(30*time.Second, clk)

	t.Log("GIVEN: the water error was announced and the scheduler condition remains unresolved")
	require.NoError(t, env.manager.SetBool("isAnyoneHome", true))
	require.NoError(t, env.manager.SetBool("isMasterAsleep", false))
	env.server.SetState(vacuumErrorEntity, "Mop Dock Clean Water Tank empty", nil)
	env.server.SetState("input_boolean.vacuum_water_empty", "on", nil)
	require.Eventually(t, func() bool { return len(env.ntfy.GetCalls()) == 1 },
		stateWaitTimeout, statePollInterval)

	t.Log("WHEN: a run produces a transient nominal sensor update")
	env.server.SetState(vacuumErrorEntity, "No error", nil)
	waitForCondition(t, func() bool {
		return env.vacuum.GetShadowState().Outputs.RecoveryPending
	}, "the nominal edge should begin recovery verification")
	env.client.WaitForHandlers()
	clk.Advance(10 * time.Second)
	env.server.SetState(vacuumErrorEntity, "Mop Dock Clean Water Tank empty", nil)
	waitForCondition(t, func() bool { return !env.vacuum.GetShadowState().Outputs.RecoveryPending },
		"a renewed error should cancel pending recovery")
	env.client.WaitForHandlers()
	clk.Advance(30 * time.Second)

	t.Log("THEN: no all-clear is emitted and the active error remains visible")
	assert.Len(t, env.ntfy.GetCalls(), 1, "the real error should not be pushed twice inside the repeat interval")
	assert.Len(t, env.synth.Messages(), 1)
	shadow := env.vacuum.GetShadowState().Outputs
	assert.Equal(t, "Mop Dock Clean Water Tank empty", shadow.CurrentError)
	assert.False(t, shadow.RecoveryPending)

	t.Log("WHEN: the sensor clears again but the scheduler condition is still unresolved")
	env.server.SetState(vacuumErrorEntity, "No error", nil)
	waitForCondition(t, func() bool { return env.vacuum.GetShadowState().Outputs.RecoveryPending },
		"the second clear should also require verification")
	env.client.WaitForHandlers()
	clk.Advance(30 * time.Second)
	// verifyClear fires: condition is unresolved, so it clears recoveryPending.
	// Wait for that to propagate before asserting and before resolving the condition.
	waitForCondition(t, func() bool { return !env.vacuum.GetShadowState().Outputs.RecoveryPending },
		"timer firing with unresolved condition should clear recovery pending")

	t.Log("THEN: the blocker suppresses the misleading all-clear and preserves unresolved state")
	assert.Len(t, env.synth.Messages(), 1)
	shadow = env.vacuum.GetShadowState().Outputs
	assert.Equal(t, "Mop Dock Clean Water Tank empty", shadow.CurrentError)
	assert.False(t, shadow.RecoveryPending)

	t.Log("WHEN: the durable condition resolves after the sensor was nominal for the whole confirmation delay")
	env.server.SetState("input_boolean.vacuum_water_empty", "off", nil)

	t.Log("THEN: with no further wait, exactly one verified recovery is announced and shadow state clears")
	require.Eventually(t, func() bool {
		return len(env.synth.Messages()) == 2
	}, stateWaitTimeout, statePollInterval)
	assert.Equal(t, "You have satisfied Casper", env.synth.Messages()[1])
	shadow = env.vacuum.GetShadowState().Outputs
	assert.Empty(t, shadow.CurrentError)
	assert.False(t, shadow.RecoveryPending)
}

// Story: "When Casper gives up on a room and drives home, do not thank me. Nobody fixed anything."
//
// The robot drops "Cannot reach target" by itself when it starts back to the dock. The blocked route is still
// blocked, so the nominal sensor proves nothing about a fix.
//
// INVARIANT: an error the robot clears by itself NEVER produces the recovery confirmation.
func TestScenario_VacuumError_GivingUpOnATargetIsNotARecovery(t *testing.T) {
	t.Parallel()
	env, clk, cleanup := setupVacuumTestWithDebounce(t, time.Date(2026, 1, 5, 12, 0, 0, 0, time.UTC), 0)
	defer cleanup()
	env.vacuum.SetClearConfirmationForTest(30*time.Second, clk)

	t.Log("GIVEN: someone is home and awake, and the robot announced that it cannot reach its target")
	require.NoError(t, env.manager.SetBool("isAnyoneHome", true))
	require.NoError(t, env.manager.SetBool("isMasterAsleep", false))
	env.server.SetState(vacuumErrorEntity, "Cannot reach target", nil)
	require.Eventually(t, func() bool { return len(env.synth.Messages()) == 1 }, stateWaitTimeout, statePollInterval)

	t.Log("WHEN: the robot gives up, clears its own error and stays nominal past the confirmation delay")
	clk.Advance(80 * time.Second)
	env.server.SetState(vacuumErrorEntity, "No error", nil)
	waitForCondition(t, func() bool { return env.vacuum.GetShadowState().Outputs.RecoveryPending },
		"the nominal edge should begin recovery verification")
	env.client.WaitForHandlers()
	clk.Advance(30 * time.Second)
	waitForCondition(t, func() bool { return env.vacuum.GetShadowState().Outputs.CurrentError == "" },
		"the error should clear, so that it does not repeat")

	t.Log("AND: the next run fails the same way")
	env.server.SetState(vacuumErrorEntity, "Cannot reach target", nil)

	t.Log("THEN: the new failure is announced, and no confirmation was spoken before it")
	require.Eventually(t, func() bool { return len(env.synth.Messages()) >= 2 }, stateWaitTimeout, statePollInterval)
	assert.Equal(t, []string{
		"Casper needs attention: Cannot reach target",
		"Casper needs attention: Cannot reach target",
	}, env.synth.Messages())
}

// Story: "When I refill the tank, I still want to hear it, even if Casper got stuck on a route in between."
//
// GIVEN the tank ran empty, and a later vacuum-only run failed to reach its target and gave up
// WHEN someone refills the tank
// THEN the confirmation plays, because a person resolved a condition
func TestScenario_VacuumError_RefillAfterGivingUpIsStillConfirmed(t *testing.T) {
	t.Parallel()
	env, clk, cleanup := setupVacuumTestWithDebounce(t, time.Date(2026, 1, 5, 12, 0, 0, 0, time.UTC), 0)
	defer cleanup()
	env.vacuum.SetClearConfirmationForTest(30*time.Second, clk)
	require.NoError(t, env.manager.SetBool("isAnyoneHome", true))
	require.NoError(t, env.manager.SetBool("isMasterAsleep", false))

	t.Log("GIVEN: the empty tank was announced, then a run could not reach its target")
	env.server.SetState("input_boolean.vacuum_water_empty", "on", nil)
	env.server.SetState(vacuumErrorEntity, "Mop Dock Clean Water Tank empty", nil)
	require.Eventually(t, func() bool { return len(env.synth.Messages()) == 1 }, stateWaitTimeout, statePollInterval)
	env.server.SetState(vacuumErrorEntity, "Cannot reach target", nil)
	require.Eventually(t, func() bool { return len(env.synth.Messages()) == 2 }, stateWaitTimeout, statePollInterval)

	t.Log("AND: the robot gave up while the tank was still empty")
	env.server.SetState(vacuumErrorEntity, "No error", nil)
	waitForCondition(t, func() bool { return env.vacuum.GetShadowState().Outputs.RecoveryPending },
		"the nominal edge should begin recovery verification")
	env.client.WaitForHandlers()
	clk.Advance(30 * time.Second)
	waitForCondition(t, func() bool { return !env.vacuum.GetShadowState().Outputs.RecoveryPending },
		"the empty tank should block the recovery")
	assert.Len(t, env.synth.Messages(), 2)

	t.Log("WHEN: someone refills the tank")
	env.server.SetState("input_boolean.vacuum_water_empty", "off", nil)

	t.Log("THEN: the confirmation plays")
	require.Eventually(t, func() bool { return len(env.synth.Messages()) == 3 }, stateWaitTimeout, statePollInterval)
	assert.Equal(t, "You have satisfied Casper", env.synth.Messages()[2])
}

func vacuumTTSCalls(server *MockHAServer) []ServiceCall {
	return FilterServiceCalls(server.GetServiceCalls(), "media_player", "play_media")
}

// TestScenario_VacuumError_AnnouncesWhenErrorAppears verifies that a transition
// from "No error" to a real error produces a TTS announcement on the configured
// speakers with a message that includes the error description.
func TestScenario_VacuumError_AnnouncesWhenErrorAppears(t *testing.T) {
	t.Parallel()
	env, cleanup := setupVacuumTest(t, time.Date(2026, 4, 27, 10, 0, 0, 0, time.UTC))
	defer cleanup()

	t.Log("GIVEN: Vacuum sensor reports 'No error', master is awake")
	require.NoError(t, env.manager.SetBool("isMasterAsleep", false))

	t.Log("WHEN: Sensor flips to 'Mop Dock Clean Water Tank empty'")
	env.server.SetState(vacuumErrorEntity, "Mop Dock Clean Water Tank empty", nil)

	t.Log("THEN: A TTS announcement is sent within stateWaitTimeout")
	require.Eventually(t, func() bool {
		return len(vacuumTTSCalls(env.server)) >= 1
	}, stateWaitTimeout, statePollInterval, "expected at least one media_player.play_media call")

	calls := vacuumTTSCalls(env.server)
	require.NotEmpty(t, calls)
	assert.Equal(t, "music", calls[0].ServiceData["media_content_type"])
	assert.Equal(t, true, calls[0].ServiceData["announce"])
	assert.Equal(t, "http://test/audio/vacuum.mp3", calls[0].ServiceData["media_content_id"])

	msgs := env.synth.Messages()
	require.NotEmpty(t, msgs, "synthesizer should have been called")
	assert.Contains(t, msgs[0], "Mop Dock Clean Water Tank empty",
		"synthesized text must include the error description")
}

// TestScenario_VacuumError_CasperRebootDoesNotAlert verifies the Casper reboot
// timeline: transient HA unavailable states must not be treated as actionable
// robot errors when the sensor recovers inside the debounce window.
//
// The debounce uses a MockClock so the timer cannot fire until the test
// explicitly advances time. This eliminates the real-clock race that would
// otherwise let CI scheduler jitter forward the "unavailable" state before the
// recovery cancels it.
func TestScenario_VacuumError_CasperRebootDoesNotAlert(t *testing.T) {
	t.Parallel()
	env, clk, cleanup := setupVacuumTestWithDebounce(
		t,
		time.Date(2026, 5, 22, 10, 0, 0, 0, time.UTC),
		time.Minute,
	)
	defer cleanup()

	t.Log("GIVEN: Casper is healthy and master is awake")
	require.NoError(t, env.manager.SetBool("isMasterAsleep", false))
	snapshot := env.server.ServiceCallCount()

	t.Log("WHEN: Casper reboots and the error sensor briefly reports unavailable, then recovers")
	env.server.SetState(vacuumErrorEntity, "unavailable", nil)
	waitForCondition(t, env.vacuum.DebouncerHasPendingForTest,
		"debouncer should hold the unavailable state before recovery")
	env.server.SetState(vacuumErrorEntity, "No error", nil)
	waitForCondition(t, func() bool { return !env.vacuum.DebouncerHasPendingForTest() },
		"recovery should cancel the pending unavailable state")

	t.Log("THEN: Advancing past the debounce window does not fire the cancelled timer")
	clk.Advance(2 * time.Minute)
	waitForProcessing(t, env.manager)

	calls := FilterServiceCalls(env.server.GetServiceCallsSince(snapshot), "media_player", "play_media")
	assert.Empty(t, calls, "transient unavailable must not produce TTS")
	assert.Empty(t, env.synth.Messages(), "transient unavailable must not synthesize speech")
	assert.Empty(t, env.vacuum.GetShadowState().Outputs.CurrentError)
}

// TestScenario_VacuumError_ProlongedUnavailableForwards verifies that the
// debouncer only suppresses transient unavailable states. A state held past the
// debounce window reaches the existing vacuum error handling path.
func TestScenario_VacuumError_ProlongedUnavailableForwards(t *testing.T) {
	t.Parallel()
	env, clk, cleanup := setupVacuumTestWithDebounce(
		t,
		time.Date(2026, 5, 22, 10, 0, 0, 0, time.UTC),
		time.Minute,
	)
	defer cleanup()

	t.Log("GIVEN: Casper is healthy and master is awake")
	require.NoError(t, env.manager.SetBool("isMasterAsleep", false))
	snapshot := env.server.ServiceCallCount()

	t.Log("WHEN: The error sensor remains unavailable beyond the debounce window")
	env.server.SetState(vacuumErrorEntity, "unavailable", nil)
	waitForCondition(t, env.vacuum.DebouncerHasPendingForTest,
		"debouncer should arm a timer for the unavailable state")
	clk.Advance(time.Minute) // timer fires synchronously and forwards "unavailable"

	// Advance fires forwardPending synchronously on the calling goroutine, which
	// runs the full handleErrorChange → maybeAnnounce → alerter.Send chain before
	// returning — no waitForProcessing needed here.
	t.Log("THEN: The unavailable state forwards through the production alert path")
	assert.Equal(t, "unavailable", env.vacuum.GetShadowState().Outputs.CurrentError)
	calls := FilterServiceCalls(env.server.GetServiceCallsSince(snapshot), "media_player", "play_media")
	require.NotEmpty(t, calls, "prolonged unavailable should produce TTS")
	msgs := env.synth.Messages()
	require.NotEmpty(t, msgs)
	assert.Contains(t, msgs[len(msgs)-1], "unavailable")
}

// TestScenario_VacuumError_SuppressedWhileMasterAsleep verifies that an error
// fired while master is asleep does NOT speak, but is recorded in shadow state
// so dashboards and morning announcements can pick it up.
func TestScenario_VacuumError_SuppressedWhileMasterAsleep(t *testing.T) {
	t.Parallel()
	env, cleanup := setupVacuumTest(t, time.Date(2026, 4, 27, 3, 0, 0, 0, time.UTC))
	defer cleanup()

	t.Log("GIVEN: Master is asleep, sensor at 'No error'")
	require.NoError(t, env.manager.SetBool("isMasterAsleep", true))
	waitForBoolState(t, env.manager, "isMasterAsleep", true,
		"isMasterAsleep should be true before sensor change")

	snapshot := env.server.ServiceCallCount()

	t.Log("WHEN: Sensor flips to a real error")
	env.server.SetState(vacuumErrorEntity, "Dustbin missing", nil)

	t.Log("THEN: Plugin recognizes the error in shadow state...")
	require.Eventually(t, func() bool {
		return env.vacuum.GetShadowState().Outputs.CurrentError == "Dustbin missing"
	}, stateWaitTimeout, statePollInterval,
		"shadow state should reflect the active error")

	t.Log("...but no media_player.play_media service call is sent.")
	waitForServiceCallQuiescenceSince(t, env.server, snapshot, 200*time.Millisecond)
	calls := FilterServiceCalls(env.server.GetServiceCallsSince(snapshot), "media_player", "play_media")
	assert.Empty(t, calls, "TTS must not fire while master is asleep")

	st := env.vacuum.GetShadowState()
	assert.GreaterOrEqual(t, st.Outputs.SuppressedForSleepCount, 1,
		"shadow state should record the suppression")
}

// TestScenario_VacuumError_SleepPlaybackProtection follows the pre-sleep to
// asleep transition. Deferable speech must stay suppressed without queuing a
// duplicate, push must still arrive, and urgent speech must remain audible.
func TestScenario_VacuumError_SleepPlaybackProtection(t *testing.T) {
	t.Parallel()
	env, cleanup := setupVacuumTest(t, time.Date(2026, 11, 9, 22, 0, 0, 0, time.UTC))
	defer cleanup()

	playback := &sleepPlaybackState{}
	playback.active.Store(true)
	env.notifier.SetSleepPlaybackProvider(playback)
	require.NoError(t, env.manager.SetBool("isMasterAsleep", false))
	snapshot := env.server.ServiceCallCount()

	t.Log("GIVEN: sleep-prep playback includes the bedroom while master is still marked awake")
	t.Log("WHEN: a deferable vacuum error is delivered")
	env.server.SetState(vacuumErrorEntity, "Dustbin missing", nil)
	require.Eventually(t, func() bool { return len(env.ntfy.GetCalls()) == 1 }, stateWaitTimeout, statePollInterval)
	waitForServiceCallQuiescenceSince(t, env.server, snapshot, 200*time.Millisecond)
	assert.Empty(t, FilterServiceCalls(env.server.GetServiceCallsSince(snapshot), "media_player", "play_media"),
		"deferable TTS must be suppressed during bedroom sleep playback")
	assert.Len(t, env.ntfy.GetCalls(), 1, "push delivery must be unaffected by TTS suppression")

	t.Log("THEN: an urgent announcement in the same state still plays")
	require.NoError(t, env.notifier.Announce(context.Background(), "Water leak",
		notify.WithUrgency(notify.UrgencyUrgent)))
	assert.Len(t, FilterServiceCalls(env.server.GetServiceCallsSince(snapshot), "media_player", "play_media"), 1)

	t.Log("WHEN: playback transitions from sleep-prep to sleep and master becomes asleep")
	require.NoError(t, env.manager.SetBool("isMasterAsleep", true))
	env.server.SetState(vacuumErrorEntity, "Dustbin missing", nil)
	playback.active.Store(false)
	require.NoError(t, env.manager.SetBool("isMasterAsleep", false))
	env.vacuum.TickRepeatForTest()

	t.Log("THEN: the original deferable alert is neither duplicated nor unexpectedly replayed")
	assert.Len(t, env.ntfy.GetCalls(), 1)
	assert.Len(t, FilterServiceCalls(env.server.GetServiceCallsSince(snapshot), "media_player", "play_media"), 1,
		"only the urgent announcement should have played")
}

// TestScenario_VacuumError_StopsRepeatingAfterClear verifies the repeat timer
// stops once the error clears: ticking the repeat-check after the error has
// returned to "No error" must not produce additional announcements.
func TestScenario_VacuumError_StopsRepeatingAfterClear(t *testing.T) {
	t.Parallel()
	env, cleanup := setupVacuumTest(t, time.Date(2026, 4, 27, 10, 0, 0, 0, time.UTC))
	defer cleanup()

	require.NoError(t, env.manager.SetBool("isMasterAsleep", false))

	t.Log("GIVEN: An active error was announced")
	env.server.SetState(vacuumErrorEntity, "Dustbin missing", nil)
	require.Eventually(t, func() bool {
		return len(vacuumTTSCalls(env.server)) >= 1
	}, stateWaitTimeout, statePollInterval)

	snapshot := env.server.ServiceCallCount()

	t.Log("WHEN: The error clears")
	env.server.SetState(vacuumErrorEntity, "No error", nil)
	require.Eventually(t, func() bool {
		return env.vacuum.GetShadowState().Outputs.CurrentError == ""
	}, stateWaitTimeout, statePollInterval, "shadow state should clear the error")

	t.Log("THEN: Subsequent repeat ticks must not produce a new announcement")
	env.vacuum.TickRepeatForTest()
	newCalls := FilterServiceCalls(env.server.GetServiceCallsSince(snapshot), "media_player", "play_media")
	assert.Empty(t, newCalls, "no announcements should fire after the error has cleared")
}

// TestScenario_VacuumError_ClearAnnouncesWhenSomeoneHome verifies the recovery
// user story: when the robot transitions from an error to healthy and someone
// is home, the shared announcement speakers confirm that the vacuum is happy again.
func TestScenario_VacuumError_ClearAnnouncesWhenSomeoneHome(t *testing.T) {
	t.Parallel()
	env, cleanup := setupVacuumTest(t, time.Date(2026, 4, 27, 10, 0, 0, 0, time.UTC))
	defer cleanup()

	t.Log("GIVEN: Someone is home, master is awake, and the vacuum has an active error")
	require.NoError(t, env.manager.SetBool("isAnyoneHome", true))
	require.NoError(t, env.manager.SetBool("isMasterAsleep", false)) // redundant with InitializeStates default; explicit for test readability
	env.server.SetState(vacuumErrorEntity, "Dustbin missing", nil)
	require.Eventually(t, func() bool {
		return len(vacuumTTSCalls(env.server)) >= 1
	}, stateWaitTimeout, statePollInterval)
	snapshot := env.server.ServiceCallCount()

	t.Log("WHEN: The error clears")
	env.server.SetState(vacuumErrorEntity, "No error", nil)

	t.Log("THEN: A deferable TTS confirmation is sent to the shared announcement speakers")
	require.Eventually(t, func() bool {
		return len(FilterServiceCalls(env.server.GetServiceCallsSince(snapshot), "media_player", "play_media")) >= 1
	}, stateWaitTimeout, statePollInterval)
	calls := FilterServiceCalls(env.server.GetServiceCallsSince(snapshot), "media_player", "play_media")
	require.NotEmpty(t, calls)
	assert.ElementsMatch(t, notify.DefaultConfig().DefaultSpeakers, toStringSlice(calls[0].ServiceData["entity_id"]))

	msgs := env.synth.Messages()
	require.Len(t, msgs, 2, "expected the error and verified confirmation")
	assert.Equal(t, "You have satisfied Casper", msgs[1])
}

// TestScenario_VacuumError_ClearSkipsWhenNobodyHome verifies the invariant that
// the robot never speaks the feel-good recovery message to an empty house.
func TestScenario_VacuumError_ClearSkipsWhenNobodyHome(t *testing.T) {
	t.Parallel()
	env, cleanup := setupVacuumTest(t, time.Date(2026, 4, 27, 10, 0, 0, 0, time.UTC))
	defer cleanup()

	t.Log("GIVEN: Nobody is home and the vacuum has an active error")
	require.NoError(t, env.manager.SetBool("isAnyoneHome", false))
	require.NoError(t, env.manager.SetBool("isMasterAsleep", false))
	env.server.SetState(vacuumErrorEntity, "Dustbin missing", nil)
	require.Eventually(t, func() bool {
		return len(vacuumTTSCalls(env.server)) >= 1
	}, stateWaitTimeout, statePollInterval)
	snapshot := env.server.ServiceCallCount()

	t.Log("WHEN: The error clears")
	env.server.SetState(vacuumErrorEntity, "No error", nil)

	t.Log("THEN: No clear confirmation TTS is sent")
	waitForServiceCallQuiescenceSince(t, env.server, snapshot, 200*time.Millisecond)
	calls := FilterServiceCalls(env.server.GetServiceCallsSince(snapshot), "media_player", "play_media")
	assert.Empty(t, calls, "clear confirmation should not fire when nobody is home")
}

// TestScenario_VacuumError_ClearSuppressedWhileMasterAsleep verifies the clear
// confirmation uses UrgencyDeferable, so the shared notifier suppresses it
// while master is asleep.
func TestScenario_VacuumError_ClearSuppressedWhileMasterAsleep(t *testing.T) {
	t.Parallel()
	env, cleanup := setupVacuumTest(t, time.Date(2026, 4, 27, 3, 0, 0, 0, time.UTC))
	defer cleanup()

	t.Log("GIVEN: Someone is home, the vacuum has an active error, and master falls asleep")
	require.NoError(t, env.manager.SetBool("isAnyoneHome", true))
	require.NoError(t, env.manager.SetBool("isMasterAsleep", false))
	env.server.SetState(vacuumErrorEntity, "Dustbin missing", nil)
	require.Eventually(t, func() bool {
		return len(vacuumTTSCalls(env.server)) >= 1
	}, stateWaitTimeout, statePollInterval)
	require.NoError(t, env.manager.SetBool("isMasterAsleep", true))
	waitForBoolState(t, env.manager, "isMasterAsleep", true,
		"isMasterAsleep should be true before the clear confirmation")
	snapshot := env.server.ServiceCallCount()

	t.Log("WHEN: The error clears")
	env.server.SetState(vacuumErrorEntity, "No error", nil)

	t.Log("THEN: The deferable clear confirmation is suppressed")
	waitForServiceCallQuiescenceSince(t, env.server, snapshot, 200*time.Millisecond)
	calls := FilterServiceCalls(env.server.GetServiceCallsSince(snapshot), "media_player", "play_media")
	assert.Empty(t, calls, "clear confirmation should not speak while master is asleep")
	assert.Len(t, env.synth.Messages(), 1, "synthesis should not run for the suppressed clear confirmation")
}
