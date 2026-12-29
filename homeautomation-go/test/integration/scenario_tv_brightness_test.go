package integration

import (
	"context"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"homeautomation/cmd/app"
	"homeautomation/internal/bravia"
	"homeautomation/internal/clock"
	"homeautomation/internal/ha"
	"homeautomation/internal/plugins/lighting"
	"homeautomation/internal/plugins/tv"
	"homeautomation/internal/testlogger"
	pkgha "homeautomation/pkg/ha"
	"homeautomation/pkg/plugin"
	pkgstate "homeautomation/pkg/state"

	"github.com/stretchr/testify/require"
)

// fakeBraviaTV stands in for the TV's REST API. Its brightness range is 0-50, like the A80K.
type fakeBraviaTV struct {
	mu      sync.Mutex
	current int
	writes  []int
}

func (f *fakeBraviaTV) GetBrightness(context.Context) (bravia.Setting, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return bravia.Setting{Current: f.current, Min: 0, Max: 50}, nil
}

func (f *fakeBraviaTV) SetBrightness(_ context.Context, v int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.current = v
	f.writes = append(f.writes, v)
	return nil
}

// pressRemote changes brightness the way a person with the remote does: no write is recorded.
func (f *fakeBraviaTV) pressRemote(v int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.current = v
}

func (f *fakeBraviaTV) brightness() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.current
}

func (f *fakeBraviaTV) writeCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.writes)
}

func (f *fakeBraviaTV) writtenValues() []int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]int(nil), f.writes...)
}

// TestScenario_UserStory_TVBrightnessWaitsForStartupReadiness covers issue #1613.
//
// Story: "When the TV starts and its picture settings briefly report zero, wait for startup to
// settle and apply the latest room target without treating the transient as my choice."
//
// INVARIANTS:
//   - Every automatic trigger waits for the current power session's startup gate.
//   - Concurrent startup triggers collapse into one apply using the latest target.
//   - A first zero at readiness cannot create a manual hold; later manual changes still can.
func TestScenario_UserStory_TVBrightnessWaitsForStartupReadiness(t *testing.T) {
	server, client, stateManager, cleanup := setupTest(t)
	defer cleanup()

	t.Log("GIVEN: the TV is off with an old picture value and Hue Sync inactive")
	server.SetState(tv.TVRemoteEntity, "off", nil)
	server.SetState(tv.SyncBoxLightSyncEntity, "off", nil)
	server.SetState(tv.SyncBoxBrightnessEntity, "60", nil)
	require.NoError(t, stateManager.SetNumber("tvRoomTargetLux", 100))
	require.NoError(t, stateManager.SetNumber("tvRoomBrightnessPct", 60.96))
	fake := &fakeBraviaTV{current: 35}
	mgr := tv.NewManager(context.Background(), client, stateManager, testlogger.New(), false, nil)
	mgr.SetPictureClient(fake)
	mgr.SetBrightnessPowerOnDelay(250 * time.Millisecond)
	require.NoError(t, mgr.Start())
	defer mgr.Stop()

	t.Log("WHEN: the TV turns on, then target and sync triggers arrive during startup")
	server.SetState(tv.TVRemoteEntity, "on", nil)
	client.WaitForHandlers()
	require.NoError(t, stateManager.SetNumber("tvRoomBrightnessPct", 50))
	server.SetState(tv.SyncBoxLightSyncEntity, "on", nil)
	client.WaitForHandlers()
	time.Sleep(100 * time.Millisecond) // 100ms < 250ms gate; absence is the assertion.

	t.Log("THEN: no trigger bypasses the startup gate")
	require.Empty(t, fake.writtenValues())
	require.Zero(t, syncBoxBrightnessWrites(server))

	t.Log("WHEN: the startup read becomes a transient zero before readiness")
	fake.pressRemote(0)

	t.Log("THEN: readiness applies the latest target once and does not hold the transient")
	require.Eventually(t, func() bool {
		return len(fake.writtenValues()) == 1 && fake.brightness() == 26
	}, stateWaitTimeout, statePollInterval)
	brightness := mgr.GetShadowState().Outputs.Brightness
	require.NotNil(t, brightness)
	require.Equal(t, "tv_power_on", brightness.Trigger)
	require.Equal(t, 0, brightness.TV.Current)
	require.Equal(t, 26, brightness.TV.Goal)
	require.False(t, brightness.TV.Held)
	require.Equal(t, "set 26", brightness.TV.Decision)
	require.Equal(t, 50, syncBoxBrightness(server))
	require.Equal(t, 1, syncBoxBrightnessWrites(server))

	t.Log("WHEN: a persistent zero appears after the readiness apply has settled")
	fake.pressRemote(0)
	require.NoError(t, stateManager.SetNumber("tvRoomBrightnessPct", 49))

	t.Log("THEN: the later ambiguous change is held because Bravia cannot identify its author")
	require.Eventually(t, func() bool {
		brightness := mgr.GetShadowState().Outputs.Brightness
		return brightness != nil && brightness.TV.Held
	}, stateWaitTimeout, statePollInterval)
	brightness = mgr.GetShadowState().Outputs.Brightness
	require.True(t, brightness.TV.Observed)
	require.Zero(t, brightness.TV.Current)
	require.NotZero(t, brightness.TV.Goal)
}

// TestScenario_UserStory_TVBrightnessRecoversFromAmbiguousStartupMismatch covers issue #1617.
//
// Story: "When the TV reports a different brightness shortly after automation adjusts it, keep
// following the latest room curve instead of treating an unattributed transition as permanent."
//
// INVARIANTS:
//   - An ambiguous mismatch gets a bounded grace period; it never creates a session-long hold.
//   - Reads and live target calculations continue during the grace period.
//   - A later curve target is the value applied when recovery expires.
//   - Hue Sync remains independent while the TV brightness recovers.
func TestScenario_UserStory_TVBrightnessRecoversFromAmbiguousStartupMismatch(t *testing.T) {
	server, client, stateManager, cleanup := setupTest(t)
	defer cleanup()

	t.Log("GIVEN: a verified TV session starts at 15 and the startup apply sets 33")
	server.SetState(tv.TVRemoteEntity, "off", nil)
	server.SetState(tv.SyncBoxLightSyncEntity, "on", nil)
	server.SetState(tv.SyncBoxBrightnessEntity, "70", nil)
	require.NoError(t, stateManager.SetNumber("tvRoomTargetLux", 100))
	require.NoError(t, stateManager.SetNumber("tvRoomBrightnessPct", 60.96))
	fake := &fakeBraviaTV{current: 15}
	mgr := tv.NewManager(context.Background(), client, stateManager, testlogger.New(), false, nil)
	mgr.SetPictureClient(fake)
	mgr.SetBrightnessPowerOnDelay(10 * time.Millisecond)
	mgr.SetBrightnessMismatchRecoveryDelay(150 * time.Millisecond)
	require.NoError(t, mgr.Start())
	defer mgr.Stop()
	server.SetState(tv.TVRemoteEntity, "on", nil)
	client.WaitForHandlers()
	require.Eventually(t, func() bool { return fake.brightness() == 33 }, stateWaitTimeout, statePollInterval)

	t.Log("WHEN: T+25s an unattributed transition reports 40 and accepts a same-value probe")
	fake.pressRemote(40)
	require.NoError(t, stateManager.SetNumber("tvRoomBrightnessPct", 60.5))
	require.Eventually(t, func() bool {
		brightness := mgr.GetShadowState().Outputs.Brightness
		return brightness != nil && brightness.TV.Held
	}, stateWaitTimeout, statePollInterval)
	require.Equal(t, 40, fake.brightness(), "the grace period preserves a potentially intentional change")

	t.Log("WHEN: a transient mismatch returns to the controller's last value")
	fake.pressRemote(33)
	require.NoError(t, stateManager.SetNumber("tvRoomBrightnessPct", 60.4))
	require.Eventually(t, func() bool {
		brightness := mgr.GetShadowState().Outputs.Brightness
		return brightness != nil && !brightness.TV.Held && brightness.TV.Current == 33
	}, stateWaitTimeout, statePollInterval, "a matching observation should cancel recovery")

	t.Log("WHEN: the unattributed value returns and persists")
	fake.pressRemote(40)
	require.NoError(t, stateManager.SetNumber("tvRoomBrightnessPct", 60.3))
	require.Eventually(t, func() bool {
		brightness := mgr.GetShadowState().Outputs.Brightness
		return brightness != nil && brightness.TV.Held
	}, stateWaitTimeout, statePollInterval)

	t.Log("WHEN: the room curve changes again while the mismatch persists")
	require.NoError(t, stateManager.SetNumber("tvRoomBrightnessPct", 50)) // Bravia target 26.
	require.Eventually(t, func() bool {
		brightness := mgr.GetShadowState().Outputs.Brightness
		return brightness != nil && brightness.TV.Goal == 26 && brightness.TV.Current == 40 &&
			!brightness.TV.ObservedAt.IsZero() && brightness.TV.ObservationAgeSeconds == 0
	}, stateWaitTimeout, statePollInterval, "held shadow state must keep fresh observations and goals")

	t.Log("THEN: bounded recovery converges to the latest target without affecting Hue Sync")
	// Cannot poll for recovery: heldAt is internal; wall time is the only signal. Sleep 2× the
	// configured delay so the check that fires on the next curve event sees an elapsed hold.
	time.Sleep(300 * time.Millisecond)
	require.NoError(t, stateManager.SetNumber("tvRoomBrightnessPct", 49.9))
	require.Eventually(t, func() bool { return fake.brightness() == 26 }, stateWaitTimeout, statePollInterval)
	brightness := mgr.GetShadowState().Outputs.Brightness
	require.False(t, brightness.TV.Held)
	require.Contains(t, brightness.TV.Decision, "set 26")
	require.Equal(t, 50, syncBoxBrightness(server))
}

func TestScenario_UserStory_TVBrightnessRespectsRemoteChoiceAfterRestart(t *testing.T) {
	server, client, stateManager, cleanup := setupTest(t)
	defer cleanup()

	t.Log("GIVEN: the controller starts while the TV is already on and applies the room target")
	server.SetState(tv.TVRemoteEntity, "on", nil)
	server.SetState(tv.SyncBoxLightSyncEntity, "on", nil)
	server.SetState(tv.SyncBoxBrightnessEntity, "55", nil)
	require.NoError(t, stateManager.SetNumber("tvRoomTargetLux", 100))
	require.NoError(t, stateManager.SetNumber("tvRoomBrightnessPct", 50))
	fake := &fakeBraviaTV{current: 30}
	mgr := tv.NewManager(context.Background(), client, stateManager, testlogger.New(), false, nil)
	mgr.SetPictureClient(fake)
	mgr.SetBrightnessPowerOnDelay(10 * time.Millisecond)
	mgr.SetBrightnessMismatchRecoveryDelay(time.Hour)
	require.NoError(t, mgr.Start())
	defer mgr.Stop()
	require.Eventually(t, func() bool {
		brightness := mgr.GetShadowState().Outputs.Brightness
		return brightness != nil && brightness.TV.Decision == "set 26"
	}, stateWaitTimeout, statePollInterval)
	require.False(t, mgr.GetShadowState().Outputs.Brightness.PowerSessionVerified)

	t.Log("WHEN: the viewer raises the picture brightness and the next curve update reads it")
	fake.pressRemote(48)
	require.NoError(t, stateManager.SetNumber("tvRoomBrightnessPct", 50.1))
	require.Eventually(t, func() bool {
		return mgr.GetShadowState().Outputs.Brightness.TV.Current == 48
	}, stateWaitTimeout, statePollInterval)

	t.Log("THEN: the first mismatch starts a grace period instead of overwriting the picture")
	require.True(t, mgr.GetShadowState().Outputs.Brightness.TV.Held)
	require.Equal(t, []int{26, 48}, fake.writtenValues(), "the same-value probe must not change brightness")

	t.Log("WHEN: another curve update arrives during the grace period")
	require.NoError(t, stateManager.SetNumber("tvRoomBrightnessPct", 46))
	require.Eventually(t, func() bool {
		brightness := mgr.GetShadowState().Outputs.Brightness
		return brightness.TV.Goal == 23 && syncBoxBrightness(server) == 46
	}, stateWaitTimeout, statePollInterval)
	require.True(t, mgr.GetShadowState().Outputs.Brightness.TV.Held)
	require.Equal(t, 48, fake.brightness(), "Hue Sync still follows the curve without affecting the TV hold")
	require.Equal(t, []int{26, 48}, fake.writtenValues())

	t.Log("THEN: after the grace period, the next curve update restores automatic control")
	mgr.SetBrightnessMismatchRecoveryDelay(0)
	require.NoError(t, stateManager.SetNumber("tvRoomBrightnessPct", 43))
	require.Eventually(t, func() bool {
		brightness := mgr.GetShadowState().Outputs.Brightness
		return !brightness.TV.Held && brightness.TV.Decision == "set 20"
	}, stateWaitTimeout, statePollInterval)
	require.Equal(t, []int{26, 48, 20}, fake.writtenValues(), "an unattributed mismatch cannot cause a permanent hold")
}

type delayedSyncBoxReport struct {
	*ha.Client
	stale atomic.Pointer[ha.State]
}

func (client *delayedSyncBoxReport) GetState(entityID string) (*ha.State, error) {
	if entityID == tv.SyncBoxBrightnessEntity {
		if stale := client.stale.Load(); stale != nil {
			return stale, nil
		}
	}
	return client.Client.GetState(entityID)
}

func TestScenario_UserStory_HueSyncDoesNotHoldItsOwnBrightnessWrite(t *testing.T) {
	server, client, stateManager, cleanup := setupTest(t)
	defer cleanup()

	t.Log("GIVEN: Hue Sync follows the room on an unboosted input")
	server.SetState(tv.TVRemoteEntity, "on", nil)
	server.SetState(tv.SyncBoxLightSyncEntity, "on", nil)
	server.SetState(tv.SyncBoxBrightnessEntity, "45", nil)
	server.SetState(tv.SyncBoxHDMIInputEntity, "Streaming", nil)
	require.NoError(t, stateManager.SetNumber("tvRoomTargetLux", 100))
	require.NoError(t, stateManager.SetNumber("tvRoomBrightnessPct", 45))

	delayed := &delayedSyncBoxReport{Client: client}
	mgr := tv.NewManager(context.Background(), delayed, stateManager, testlogger.New(), false, nil)
	mgr.SetBrightnessPowerOnDelay(0)
	require.NoError(t, mgr.Start())
	defer mgr.Stop()
	require.Eventually(t, func() bool {
		brightness := mgr.GetShadowState().Outputs.Brightness
		return brightness != nil && brightness.SyncBox.Current == 45 && brightness.SyncBox.Goal == 45
	}, stateWaitTimeout, statePollInterval)
	stale, err := client.GetState(tv.SyncBoxBrightnessEntity)
	require.NoError(t, err)
	delayed.stale.Store(stale)

	t.Log("WHEN: an input boost writes a new value but the next room update still sees the old report")
	server.SetState(tv.SyncBoxHDMIInputEntity, "Blu-ray", nil)
	require.Eventually(t, func() bool { return syncBoxBrightness(server) == 75 }, stateWaitTimeout, statePollInterval)
	require.NoError(t, stateManager.SetNumber("tvRoomBrightnessPct", 20))
	require.Eventually(t, func() bool {
		brightness := mgr.GetShadowState().Outputs.Brightness
		return brightness != nil && brightness.SyncBox.Current == 45 && brightness.SyncBox.Goal == 50
	}, stateWaitTimeout, statePollInterval)
	t.Log("THEN: a repeat of the old report must not start a manual hold or cause another write")
	require.False(t, mgr.GetShadowState().Outputs.Brightness.SyncBox.Held)
	require.Equal(t, 1, syncBoxBrightnessWrites(server))

	t.Log("WHEN: the write is reported and the input switches back, THEN the backlight follows the room")
	delayed.stale.Store(nil)
	server.SetState(tv.SyncBoxHDMIInputEntity, "Streaming", nil)
	require.Eventually(t, func() bool { return syncBoxBrightness(server) == 20 }, stateWaitTimeout, statePollInterval)

	t.Log("WHEN: a person sets the brightness, THEN a room update must preserve that choice")
	server.SetState(tv.SyncBoxBrightnessEntity, "75", nil)
	client.WaitForHandlers()
	require.NoError(t, stateManager.SetNumber("tvRoomBrightnessPct", 25))
	require.Eventually(t, func() bool {
		brightness := mgr.GetShadowState().Outputs.Brightness
		return brightness != nil && brightness.SyncBox.Held && brightness.SyncBox.Goal == 25
	}, stateWaitTimeout, statePollInterval)
	require.Equal(t, 75, syncBoxBrightness(server))
	require.Equal(t, 2, syncBoxBrightnessWrites(server))
}

func syncBoxBrightness(server *MockHAServer) int {
	st := server.GetState(tv.SyncBoxBrightnessEntity)
	if st == nil {
		return -1
	}
	v, err := strconv.ParseFloat(st.State, 64)
	if err != nil {
		return -1
	}
	return int(v)
}

func syncBoxBrightnessWrites(server *MockHAServer) int {
	count := 0
	for _, call := range server.GetServiceCalls() {
		if call.Domain == "number" && call.Service == "set_value" &&
			call.ServiceData["entity_id"] == tv.SyncBoxBrightnessEntity {
			count++
		}
	}
	return count
}

// TestScenario_UserStory_ActiveHueSyncUsesTheTVRoomBrightnessCurve:
// "While Hue Sync owns the TV backlight, I want it to use the same calculated percentage as
// the Living room brightness curve, without repeated writes or overriding a manual adjustment."
//
// INVARIANTS:
//   - The TV room's post-ambient, calibrated curve percentage maps directly to Hue Sync percent.
//   - Inactive Hue Sync is left alone; becoming active applies the current curve value once.
//   - An unchanged calculation causes no identical write.
func TestScenario_UserStory_ActiveHueSyncUsesTheTVRoomBrightnessCurve(t *testing.T) {
	server, client, stateManager, cleanup := setupTest(t)
	defer cleanup()

	t0 := time.Date(2026, 11, 16, 20, 0, 0, 0, time.UTC)
	mockClock := clock.NewMockClock(t0)
	config := &lighting.HueConfig{
		LuxCurve: &lighting.LuxCurveConfig{
			Points:        []lighting.LuxCurvePoint{{Anchor: "test.now", Lux: 20, Kelvin: 3000}},
			OutdoorSensor: "sensor.outdoor_lux",
			TickSeconds:   60,
		},
		Rooms: []lighting.RoomConfig{{
			HueGroup: "Living",
			Conditions: []lighting.LightingCondition{
				{Action: "skip", Variable: "isTVPlaying", Value: true},
			},
			LuxControl: &lighting.LuxControlConfig{
				Mode:       lighting.LuxModeActive,
				Cans:       "light.living_cans",
				TVRoom:     true,
				Calibrated: true,
				Calibration: []lighting.CalibrationPoint{
					{BrightnessPct: 1, Lux: 1},
					{BrightnessPct: 35, Lux: 20},
					{BrightnessPct: 100, Lux: 100},
				},
			},
		}},
	}

	// GIVEN: the TV is playing but Hue light sync is inactive, with a current curve output of 35%.
	t.Log("GIVEN: TV playing, Hue Sync inactive, and the calibrated curve currently produces 35%")
	require.NoError(t, stateManager.SetBool("isTVPlaying", true))
	server.SetState("sensor.outdoor_lux", "0", nil)
	server.SetState("light.living_cans", "off", nil)
	server.SetState(tv.TVRemoteEntity, "on", nil)
	server.SetState(tv.SyncBoxSoftwarePowerEntity, "on", nil)
	server.SetState(tv.SyncBoxLightSyncEntity, "off", nil)
	server.SetState(tv.SyncBoxBrightnessEntity, "60", map[string]interface{}{"min": 1.0, "max": 100.0})

	tvMgr := tv.NewManager(context.Background(), client, stateManager, testlogger.New(), false, nil)
	tvMgr.SetBrightnessPowerOnDelay(0)
	require.NoError(t, tvMgr.Start())
	defer tvMgr.Stop()

	lightMgr := lighting.NewManager(context.Background(), client, stateManager, config, testlogger.New(), false, nil)
	lightMgr.SetClock(mockClock)
	lightMgr.SetAnchorResolver(func(string, time.Time) (time.Time, bool) { return t0, true })
	require.NoError(t, lightMgr.Start())
	defer lightMgr.Stop()

	// THEN: inactive sync is not changed.
	t.Log("THEN: inactive Hue Sync remains at 60%")
	time.Sleep(100 * time.Millisecond) // Cannot poll for absence of writes; sleep gives any wrongful goroutine time to misbehave.
	require.Equal(t, 60, syncBoxBrightness(server))
	require.Zero(t, syncBoxBrightnessWrites(server))

	// WHEN: Hue Sync becomes active.
	t.Log("WHEN: Hue light sync becomes active")
	server.SetState(tv.SyncBoxLightSyncEntity, "on", nil)
	client.WaitForHandlers()

	// THEN: the curve percentage is copied directly, once.
	t.Log("THEN: Hue Sync brightness becomes 35% with one write")
	require.Eventually(t, func() bool { return syncBoxBrightness(server) == 35 },
		2*time.Second, 10*time.Millisecond)
	require.Equal(t, 1, syncBoxBrightnessWrites(server))

	// WHEN: the same curve point is evaluated again.
	t.Log("WHEN: T+1m evaluates the unchanged curve again")
	mockClock.AdvanceAndProcess(time.Minute)
	time.Sleep(100 * time.Millisecond) // Cannot poll for absence of writes; sleep gives any wrongful goroutine time to misbehave.

	// THEN: no identical command is sent.
	t.Log("THEN: Hue Sync remains 35% and no duplicate write is sent")
	require.Equal(t, 35, syncBoxBrightness(server))
	require.Equal(t, 1, syncBoxBrightnessWrites(server))
}

// TestScenario_UserStory_BraviaDarkEndMatchesHueBacklight:
// "As the Hue backlight reaches its low wind-down setting, I want the TV panel at its
// darkest setting instead of treating the two devices' percentages as equivalent."
//
// INVARIANTS:
//   - Hue Sync 24% or below maps to Bravia 0.
//   - Intermediate brightness uses the calibrated non-linear mapping.
//   - Repeating the same calculated output does not write the Bravia again.
func TestScenario_UserStory_BraviaDarkEndMatchesHueBacklight(t *testing.T) {
	server, client, stateManager, cleanup := setupTest(t)
	defer cleanup()

	// GIVEN: a verified TV session starts at the bright endpoint.
	t.Log("GIVEN: TV and Hue Sync are active at the bright endpoint")
	server.SetState(tv.TVRemoteEntity, "off", nil)
	server.SetState(tv.SyncBoxLightSyncEntity, "on", nil)
	server.SetState(tv.SyncBoxBrightnessEntity, "100", map[string]interface{}{"min": 1.0, "max": 100.0})
	require.NoError(t, stateManager.SetNumber("tvRoomTargetLux", 150))
	require.NoError(t, stateManager.SetNumber("tvRoomBrightnessPct", 100))
	fake := &fakeBraviaTV{current: 25}
	tvMgr := tv.NewManager(context.Background(), client, stateManager, testlogger.New(), false, nil)
	tvMgr.SetPictureClient(fake)
	tvMgr.SetBrightnessPowerOnDelay(0)
	require.NoError(t, tvMgr.Start())
	defer tvMgr.Stop()
	server.SetState(tv.TVRemoteEntity, "on", nil)
	client.WaitForHandlers()
	require.Eventually(t, func() bool { return fake.brightness() == 50 }, 2*time.Second, 10*time.Millisecond)

	// WHEN: wind-down reaches an intermediate Hue output.
	t.Log("WHEN: T+1m Hue Sync reaches a 50% intermediate output")
	require.NoError(t, stateManager.SetNumber("tvRoomBrightnessPct", 50))
	require.Eventually(t, func() bool { return fake.brightness() == 26 }, 2*time.Second, 10*time.Millisecond)

	// WHEN: the logged sequence reaches the low Hue Sync range.
	t.Log("WHEN: T+2m Hue Sync reaches 24%, then T+3m reaches 20%")
	require.NoError(t, stateManager.SetNumber("tvRoomBrightnessPct", 24))
	require.Eventually(t, func() bool { return fake.brightness() == 0 }, 2*time.Second, 10*time.Millisecond)
	writesAtDarkEnd := fake.writeCount()
	require.NoError(t, stateManager.SetNumber("tvRoomBrightnessPct", 20))
	time.Sleep(100 * time.Millisecond) // Polling cannot prove that an identical write did not happen.

	// THEN: the panel stays at 0 without another identical command.
	t.Log("THEN: Bravia remains at 0 and receives no repeated write")
	require.Zero(t, fake.brightness())
	require.Equal(t, writesAtDarkEnd, fake.writeCount())
}

// TestScenario_UserStory_TVAndHueBacklightFollowRoomCurve:
// "As the evening gets darker, I want the TV and its Hue backlight to dim with the room,
// so the screen never glares in a dark room. When I pick a brightness with the remote or the
// Hue app, it should stay until I turn the TV off."
//
// INVARIANTS:
//   - TV and sync box brightness follow the Living room's calibrated curve while the TV is on,
//     even while the room is in `skip` because Hue Sync owns the lights.
//   - A manual sync box change holds until the TV turns off and on again (session-long).
//   - A manual TV change holds for a bounded grace period, then calculated control resumes.
func TestScenario_UserStory_TVAndHueBacklightFollowRoomCurve(t *testing.T) {
	server, client, stateManager, baseCleanup := setupTest(t)
	defer baseCleanup()

	t0 := time.Date(2026, 11, 15, 22, 0, 0, 0, time.UTC)
	mockClock := clock.NewMockClock(t0)
	anchors := map[string]time.Time{
		"test.day":     t0,
		"test.evening": t0.Add(time.Hour),
		"test.night":   t0.Add(2 * time.Hour),
	}
	config := &lighting.HueConfig{
		LuxCurve: &lighting.LuxCurveConfig{
			// Room targets after lux_scale: bright day, mid evening, dark night.
			Points: []lighting.LuxCurvePoint{
				{Anchor: "test.day", Lux: 150, Kelvin: 4000},
				{Anchor: "test.evening", Lux: 20, Kelvin: 3000},
				{Anchor: "test.night", Lux: 2.5, Kelvin: 3000},
			},
			OutdoorSensor: "sensor.outdoor_lux",
			TickSeconds:   60,
		},
		Rooms: []lighting.RoomConfig{{
			HueGroup: "Living",
			Conditions: []lighting.LightingCondition{
				{Action: "skip", Variable: "isTVPlaying", Value: true},
				{Action: "on", Variable: "isAnyoneHome", Value: true},
			},
			LuxControl: &lighting.LuxControlConfig{
				Mode:        lighting.LuxModeActive,
				Cans:        "light.living_cans",
				Calibrated:  true,
				TVRoom:      true,
				Calibration: []lighting.CalibrationPoint{{BrightnessPct: 100, Lux: 100}},
			},
		}},
	}

	// GIVEN: the TV is on and playing, so Hue Sync owns the Living lights.
	t.Log("GIVEN: TV on and playing; Living room in skip; target lux 150 (day)")
	require.NoError(t, stateManager.SetBool("isAnyoneHome", true))
	server.SetState("sensor.outdoor_lux", "0", nil)
	server.SetState("light.living_cans", "off", nil)
	server.SetState(tv.TVRemoteEntity, "standby", nil)
	server.SetState(tv.SyncBoxLightSyncEntity, "on", nil)
	server.SetState(tv.SyncBoxBrightnessEntity, "46", map[string]interface{}{"min": 1.0, "max": 100.0})

	fake := &fakeBraviaTV{current: 25}
	tvMgr := tv.NewManager(context.Background(), client, stateManager, testlogger.New(), false, nil)
	tvMgr.SetPictureClient(fake)
	tvMgr.SetBrightnessPowerOnDelay(0)
	require.NoError(t, tvMgr.Start())
	defer tvMgr.Stop()
	server.SetState(tv.TVRemoteEntity, "off", nil)
	client.WaitForHandlers()
	server.SetState(tv.TVRemoteEntity, "on", nil)
	client.WaitForHandlers()

	lightMgr := lighting.NewManager(context.Background(), client, stateManager, config, testlogger.New(), false, nil)
	lightMgr.SetClock(mockClock)
	lightMgr.SetAnchorResolver(func(a string, _ time.Time) (time.Time, bool) { at, ok := anchors[a]; return at, ok })
	require.NoError(t, lightMgr.Start())
	defer lightMgr.Stop()

	// THEN: day target -> both at their brightest.
	t.Log("THEN: TV at its maximum (50) and sync box at 100%")
	require.Eventually(t, func() bool { return fake.brightness() == 50 && syncBoxBrightness(server) == 100 },
		2*time.Second, 10*time.Millisecond, "day: TV=%d sync=%d", fake.brightness(), syncBoxBrightness(server))

	// WHEN: the curve reaches the evening point.
	t.Log("WHEN: T+1h, target lux falls to 20")
	mockClock.AdvanceAndProcess(time.Hour)

	// THEN: the low Hue output maps to the separately calibrated Bravia dark endpoint.
	t.Log("THEN: TV reaches 0 while sync box follows the curve at 20%")
	require.Eventually(t, func() bool { return fake.brightness() == 0 && syncBoxBrightness(server) == 20 },
		2*time.Second, 10*time.Millisecond, "evening: TV=%d sync=%d", fake.brightness(), syncBoxBrightness(server))

	// WHEN: someone picks brighter settings by hand.
	t.Log("WHEN: someone sets TV brightness 40 with the remote and sync box 70 in the Hue app")
	fake.pressRemote(40)
	server.SetState(tv.SyncBoxBrightnessEntity, "70", map[string]interface{}{"min": 1.0, "max": 100.0})
	client.WaitForHandlers()
	writesBefore := fake.writeCount()

	mockClock.AdvanceAndProcess(time.Hour)
	// Cannot poll for absence of writes; sleep gives any wrongful goroutine time to misbehave.
	time.Sleep(200 * time.Millisecond)

	// THEN: the night target does not undo the manual choices.
	t.Log("THEN: at T+2h (night target) both manual values are kept")
	require.Equal(t, 40, fake.brightness(), "TV manual brightness must hold")
	require.Equal(t, writesBefore+1, fake.writeCount(), "only the same-value confirmation write is allowed")
	require.Equal(t, 70, syncBoxBrightness(server), "sync box manual brightness must hold")

	// WHEN: the TV is turned off and on again.
	t.Log("WHEN: TV turns off, then on")
	server.SetState(tv.TVRemoteEntity, "standby", nil)
	client.WaitForHandlers()
	server.SetState(tv.TVRemoteEntity, "on", nil)
	client.WaitForHandlers()

	// THEN: the hold is gone and both follow the night target.
	t.Log("THEN: TV at night brightness 0 (its minimum) and sync box follows the curve at 3%")
	require.Eventually(t, func() bool { return fake.brightness() == 0 && syncBoxBrightness(server) == 3 },
		2*time.Second, 10*time.Millisecond, "night: TV=%d sync=%d", fake.brightness(), syncBoxBrightness(server))
}

// TestScenario_UserStory_MoviesAndGamesBrightenPictureAndBacklight covers issues #1712 and #1715.
//
// Story: "When I pick a movie player or the Switch, make the picture as bright as it goes and the light
// behind the TV clearly brighter. When I switch away, go back to the room's levels."
//
// INVARIANTS:
//   - A boosted input sets the picture to the TV's maximum, however dim the room is.
//   - The backlight boost stops short of full brightness, but never dims a brighter room target.
//   - A boost never turns light sync on, and never writes the backlight while sync is off.
func TestScenario_UserStory_MoviesAndGamesBrightenPictureAndBacklight(t *testing.T) {
	server, client, stateManager, cleanup := setupTest(t)
	defer cleanup()

	t.Log("GIVEN: the TV and Hue Sync follow a dim room curve on another input")
	server.SetState(tv.TVRemoteEntity, "off", nil)
	server.SetState(tv.SyncBoxSoftwarePowerEntity, "on", nil)
	server.SetState(tv.SyncBoxLightSyncEntity, "on", nil)
	server.SetState(tv.SyncBoxBrightnessEntity, "24", nil)
	server.SetState(tv.SyncBoxHDMIInputEntity, "AppleTV", nil)
	require.NoError(t, stateManager.SetNumber("tvRoomTargetLux", 10))
	require.NoError(t, stateManager.SetNumber("tvRoomBrightnessPct", 24))

	fake := &fakeBraviaTV{current: 25}
	tvMgr := tv.NewManager(context.Background(), client, stateManager, testlogger.New(), false, nil)
	tvMgr.SetPictureClient(fake)
	tvMgr.SetBrightnessPowerOnDelay(0)
	require.NoError(t, tvMgr.Start())
	defer tvMgr.Stop()

	assertBrightness := func(picture, backlight int) {
		t.Helper()
		require.Eventually(t, func() bool {
			return fake.brightness() == picture && syncBoxBrightness(server) == backlight
		}, stateWaitTimeout, statePollInterval, "want TV=%d Hue Sync=%d", picture, backlight)
	}
	server.SetState(tv.TVRemoteEntity, "on", nil)
	assertBrightness(0, 24)

	for _, input := range []string{"Nintendoswitch", "Nintendo Switch", "Kaleidascape", "Blu-ray", "Blu Ray"} {
		t.Logf("WHEN: the input changes to %s, THEN the picture and the backlight both brighten", input)
		server.SetState(tv.SyncBoxHDMIInputEntity, input, nil)
		assertBrightness(50, 54)

		t.Log("WHEN: the input switches away, THEN both return to the room target")
		server.SetState(tv.SyncBoxHDMIInputEntity, "AppleTV", nil)
		assertBrightness(0, 24)
	}

	t.Log("WHEN: the room gets brighter during a movie, THEN the backlight boost stops at its ceiling")
	server.SetState(tv.SyncBoxHDMIInputEntity, "Blu Ray", nil)
	assertBrightness(50, 54)
	require.NoError(t, stateManager.SetNumber("tvRoomBrightnessPct", 60))
	assertBrightness(50, 80)

	t.Log("WHEN: the room target is above that ceiling, THEN the backlight follows the room")
	require.NoError(t, stateManager.SetNumber("tvRoomBrightnessPct", 95))
	assertBrightness(50, 95)

	t.Log("WHEN: light sync is off and the room dims, THEN the boost does not write or start sync")
	server.SetState(tv.SyncBoxLightSyncEntity, "off", nil)
	client.WaitForHandlers()
	writes := syncBoxBrightnessWrites(server)
	require.NoError(t, stateManager.SetNumber("tvRoomBrightnessPct", 40))
	require.Eventually(t, func() bool {
		b := tvMgr.GetShadowState().Outputs.Brightness
		return b != nil && b.SyncBox.Goal == 70 && b.SyncBox.Decision == "sync inactive"
	}, stateWaitTimeout, statePollInterval)
	require.Equal(t, writes, syncBoxBrightnessWrites(server))
	require.Equal(t, "off", server.GetState(tv.SyncBoxLightSyncEntity).State)

	t.Log("WHEN: light sync turns on, THEN the backlight gets the boosted target")
	server.SetState(tv.SyncBoxLightSyncEntity, "on", nil)
	assertBrightness(50, 70)
}

// TestScenario_UserStory_InputChangeIsNotAManualBrightnessChoice covers the TV loading a different picture
// preset when its source changes.
//
// Story: "When I start a movie, brighten it right away. Do not wait two minutes because the TV loaded a dim
// preset for the new source."
//
// INVARIANTS:
//   - A preset loaded around an input change never leaves the recovery hold in charge of the new input.
//   - A remote change made after the input has settled still gets the recovery hold.
func TestScenario_UserStory_InputChangeIsNotAManualBrightnessChoice(t *testing.T) {
	const settle = 300 * time.Millisecond
	for _, tc := range []struct {
		name string
		// presetFirst loads the preset, and lets a room update see it, before Home Assistant reports the input.
		presetFirst bool
	}{
		{"preset loads before the input is reported", true},
		{"preset loads just after the input is reported", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, client, stateManager, cleanup := setupTest(t)
			defer cleanup()

			t.Log("GIVEN: the TV follows the room on an unboosted input")
			server.SetState(tv.TVRemoteEntity, "on", nil)
			server.SetState(tv.SyncBoxHDMIInputEntity, "unknown", nil)
			server.SetState(tv.SyncBoxLightSyncEntity, "off", nil)
			server.SetState(tv.SyncBoxBrightnessEntity, "50", nil)
			require.NoError(t, stateManager.SetNumber("tvRoomTargetLux", 100))
			require.NoError(t, stateManager.SetNumber("tvRoomBrightnessPct", 50))
			fake := &fakeBraviaTV{current: 30}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			mgr := tv.NewManager(ctx, client, stateManager, testlogger.New(), false, nil)
			mgr.SetPictureClient(fake)
			mgr.SetBrightnessPowerOnDelay(0)
			mgr.SetBrightnessMismatchRecoveryDelay(time.Hour)
			settling, settled := make(chan struct{}), make(chan struct{})
			mgr.SetSleepFunc(func(delay time.Duration) {
				if delay != settle {
					return
				}
				close(settling)
				select {
				case <-settled:
				case <-ctx.Done():
				}
			})
			require.NoError(t, mgr.Start())
			defer mgr.Stop()
			require.Eventually(t, func() bool { return fake.brightness() == 26 }, stateWaitTimeout, statePollInterval)
			mgr.SetBrightnessPowerOnDelay(settle)

			held := func() bool {
				b := mgr.GetShadowState().Outputs.Brightness
				return b != nil && b.TV.Held
			}
			if tc.presetFirst {
				t.Log("WHEN: the TV loads a dim preset, a room update sees it, and then the input is reported")
				fake.pressRemote(6)
				require.NoError(t, stateManager.SetNumber("tvRoomBrightnessPct", 49))
				require.Eventually(t, held, stateWaitTimeout, statePollInterval)
			}
			server.SetState(tv.SyncBoxHDMIInputEntity, "Kaleidascape", nil)
			select {
			case <-settling:
			case <-time.After(stateWaitTimeout):
				t.Fatal("input change did not reach the settle gate")
			}
			t.Log("THEN: the movie gets the bright picture before the delayed apply")
			require.Equal(t, 50, fake.brightness())
			require.False(t, held())

			observedBeforeSet := 50
			if !tc.presetFirst {
				t.Log("WHEN: after the input report, light sync turns on and detects the dim preset")
				fake.pressRemote(6)
				server.SetState(tv.SyncBoxLightSyncEntity, "on", nil)
				require.Eventually(t, func() bool {
					brightness := mgr.GetShadowState().Outputs.Brightness
					return brightness != nil && brightness.Trigger == "sync_active" && brightness.TV.Held &&
						brightness.TV.Current == 6 && syncBoxBrightness(server) == 80
				}, stateWaitTimeout, statePollInterval)
				observedBeforeSet = 6
			}

			t.Log("THEN: the delayed apply restores the bright picture without retaining the hold")
			close(settled)
			require.Eventually(t, func() bool {
				brightness := mgr.GetShadowState().Outputs.Brightness
				return brightness != nil && brightness.Trigger == "hdmi_input" &&
					brightness.TV.Current == observedBeforeSet && !brightness.TV.Held && fake.brightness() == 50
			}, stateWaitTimeout, statePollInterval)

			t.Log("WHEN: the viewer then dims the picture, THEN the recovery hold keeps that choice")
			fake.pressRemote(35)
			require.NoError(t, stateManager.SetNumber("tvRoomBrightnessPct", 45))
			require.Eventually(t, held, stateWaitTimeout, statePollInterval)
			require.Equal(t, 35, fake.brightness())
		})
	}
}

// TestScenario_UserStory_SwitchBrightnessRecoversAfterReconnect covers missed input and power events.
func TestScenario_UserStory_SwitchBrightnessRecoversAfterReconnect(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		initiallyOn             bool
		beforeInput, afterInput string
		afterPower              string
		want                    int
	}{
		{"switch away while TV stays on", true, "Nintendoswitch", "AppleTV", "on", 0},
		{"turn TV on and select Switch", false, "AppleTV", "Nintendoswitch", "on", 50},
		{"turn TV off and switch away", true, "Nintendoswitch", "AppleTV", "off", 50},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, client, stateManager, cleanup := setupTest(t)
			defer cleanup()

			t.Log("GIVEN: the room brightness target is steady before the outage")
			server.SetState(tv.TVRemoteEntity, "off", nil)
			server.SetState(tv.SyncBoxHDMIInputEntity, tc.beforeInput, nil)
			require.NoError(t, stateManager.SetNumber("tvRoomTargetLux", 10))
			require.NoError(t, stateManager.SetNumber("tvRoomBrightnessPct", 24))

			t.Setenv("BRAVIA_IP", "")
			t.Setenv("BRAVIA_PSK", "")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			tvPlugin, err := plugin.Get("tv").Factory(&plugin.Context{
				ShutdownCtx: ctx, HAClient: pkgha.WrapClient(client),
				StateManager: pkgstate.WrapManager(stateManager), Logger: testlogger.New(),
			})
			require.NoError(t, err)
			tvMgr := tvPlugin.(interface{ GetManager() *tv.Manager }).GetManager()
			fake := &fakeBraviaTV{current: 25}
			tvMgr.SetPictureClient(fake)
			tvMgr.SetBrightnessPowerOnDelay(0)
			require.NoError(t, tvPlugin.Start())
			defer tvPlugin.Stop()
			app.RegisterPluginReconnect(client, ctx, func() bool {
				return stateManager.SyncFromHA() == nil
			}, []plugin.Plugin{tvPlugin})

			if tc.initiallyOn {
				server.SetState(tv.TVRemoteEntity, "on", nil)
				require.Eventually(t, func() bool { return fake.brightness() == 50 }, 2*time.Second, 10*time.Millisecond)
			}

			t.Log("WHEN: the HDMI selector or TV power changes during the outage")
			addr := server.Addr()
			server.Stop()
			require.Eventually(t, func() bool { return !client.IsConnected() }, 2*time.Second, 10*time.Millisecond)

			restarted := NewMockHAServer(addr, testToken)
			restarted.InitializeStates()
			restarted.SetState(tv.TVRemoteEntity, tc.afterPower, nil)
			restarted.SetState(tv.SyncBoxHDMIInputEntity, tc.afterInput, nil)
			require.NoError(t, restarted.Start())
			defer restarted.Stop()

			if tc.afterPower == "off" {
				t.Log("THEN: reconnect clears the old brightness session and room changes leave the TV alone")
				require.Eventually(t, func() bool {
					brightness := tvMgr.GetShadowState().Outputs.Brightness
					return brightness != nil && brightness.Trigger == "tv_power_off"
				}, 5*time.Second, 10*time.Millisecond)
				require.NoError(t, stateManager.SetNumber("tvRoomBrightnessPct", 50))
				require.Eventually(t, func() bool {
					brightness := tvMgr.GetShadowState().Outputs.Brightness
					return brightness != nil && brightness.Trigger == "target_lux" && brightness.Decision == "TV off"
				}, 2*time.Second, 10*time.Millisecond)
				require.Equal(t, tc.want, fake.brightness())
				return
			}
			t.Log("THEN: reconnect applies the picture target for the current input")
			require.Eventually(t, func() bool { return fake.brightness() == tc.want }, 5*time.Second, 10*time.Millisecond)
		})
	}
}
