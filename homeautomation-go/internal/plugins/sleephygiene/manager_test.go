package sleephygiene

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"homeautomation/internal/clock"
	"homeautomation/internal/config"
	"homeautomation/internal/ha"
	"homeautomation/internal/state"
	"homeautomation/pkg/plugin"
	"homeautomation/pkg/testutil"
)

type testSpeakerClient struct {
	client *ha.MockClient
}

func (c *testSpeakerClient) GetVolume(speakerName string) (int, error) {
	speakerState, err := c.client.GetState(testSpeakerEntityID(speakerName))
	if err != nil {
		return 0, err
	}
	volumeLevel, ok := speakerState.Attributes["volume_level"].(float64)
	if !ok {
		return 0, fmt.Errorf("speaker has no volume_level")
	}
	return int(volumeLevel * 100), nil
}

func (c *testSpeakerClient) SetVolume(speakerName string, level int) error {
	return c.client.CallService(context.Background(), "media_player", "volume_set", map[string]interface{}{
		"entity_id": testSpeakerEntityID(speakerName), "volume_level": float64(level) / 100,
	})
}

func testSpeakerEntityID(speakerName string) string {
	if speakerName == "Primary Bed" {
		return "media_player.primary_bed"
	}
	if speakerName == "Primary Bed Left" {
		return "media_player.primary_bed_left"
	}
	return speakerName
}

// setupTest creates a test environment with mock HA client, state manager, and config loader
func setupTest(t *testing.T, currentTime time.Time) (*Manager, *ha.MockClient, *state.Manager, *config.Loader) {
	env := testutil.NewEnv(t)

	// Initialize state with default values
	env.StateMgr.SetBool("isAnyoneHome", true)
	env.StateMgr.SetBool("isMasterAsleep", true)
	env.StateMgr.SetBool("isGuestAsleep", false)
	env.StateMgr.SetBool("isEveryoneAsleep", true)
	env.StateMgr.SetBool("isFadeOutInProgress", false)
	env.StateMgr.SetBool("isNickHome", true)
	env.StateMgr.SetBool("isCarolineHome", true)
	env.StateMgr.SetString("musicPlaybackType", "sleep")
	env.MockHA.SetState("media_player.primary_bed", "playing", map[string]interface{}{"volume_level": 0.6})
	env.MockHA.SetState("media_player.primary_bath", "playing", map[string]interface{}{"volume_level": 0.6})

	// Create a config loader
	configLoader := config.NewLoader("../../../configs", env.Logger)

	// Create manager with fixed time provider and nil timezone (defaults to time.Local)
	timeProvider := plugin.FixedTimeProvider{FixedTime: currentTime}
	manager := NewManager(context.Background(), env.MockHA, env.StateMgr, configLoader, env.Logger, false, timeProvider, nil)
	manager.SetSpeakerClient(&testSpeakerClient{client: env.MockHA})

	return manager, env.MockHA, env.StateMgr, configLoader
}

func TestNewManager(t *testing.T) {
	t.Parallel()
	env := testutil.NewEnv(t)
	configLoader := config.NewLoader("../../../configs", env.Logger)

	manager := NewManager(context.Background(), env.MockHA, env.StateMgr, configLoader, env.Logger, false, nil, nil)

	if manager == nil {
		t.Fatal("NewManager returned nil")
	}

	if manager.timeProvider == nil {
		t.Error("timeProvider should default to plugin.RealTimeProvider")
	}

	if manager.haClient != env.MockHA {
		t.Error("haClient not set correctly")
	}

	if manager.stateManager != env.StateMgr {
		t.Error("stateManager not set correctly")
	}
}

func TestStartStop(t *testing.T) {
	t.Parallel()
	now := time.Date(2024, 1, 15, 8, 0, 0, 0, time.UTC)
	manager, _, _, _ := setupTest(t, now)

	// Start manager
	if err := manager.Start(); err != nil {
		t.Fatalf("Failed to start manager: %v", err)
	}

	// Check that ticker is running
	if manager.ticker == nil {
		t.Error("Ticker should be initialized after Start()")
	}

	// Check that HA subscriptions exist (bedroom lights + 2 Eight Sleep sensors)
	if len(manager.haSubscriptions) != 3 {
		t.Errorf("Should have 3 HA subscriptions after Start(), got %d", len(manager.haSubscriptions))
	}

	// Stop manager
	manager.Stop()

	// Verify cleanup
	if manager.haSubscriptions != nil {
		t.Error("HA subscriptions should be nil after Stop()")
	}
}

func TestBeginWake_AllConditionsMet(t *testing.T) {
	t.Parallel(
	// Set time to 9:05 AM (5 minutes after alarm time)
	)

	now := time.Date(2024, 1, 15, 9, 5, 0, 0, time.UTC)
	manager, mockHA, stateManager, _ := setupTest(t, now)

	// Ensure all conditions are met
	stateManager.SetBool("isAnyoneHome", true)
	stateManager.SetBool("isMasterAsleep", true)
	stateManager.SetString("musicPlaybackType", "sleep")
	stateManager.SetBool("isFadeOutInProgress", false)

	// Snapshot service call count before action
	snapshot := mockHA.ServiceCallCount()

	// Trigger begin_wake
	manager.handleBeginWake()

	// Verify that isFadeOutInProgress was set to true
	fadeOut, _ := stateManager.GetBool("isFadeOutInProgress")
	if !fadeOut {
		t.Error("isFadeOutInProgress should be set to true after begin_wake")
	}

	// Verify at least one call to SetState (for isFadeOutInProgress)
	calls := mockHA.GetServiceCallsSince(snapshot)
	if len(calls) < 1 {
		t.Error("Expected at least one service call to set isFadeOutInProgress")
	}
}

func TestBeginWake_ConditionsRequired(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name           string
		isAnyoneHome   bool
		isMasterAsleep bool
		musicType      string
	}{
		{"No one home", false, true, "sleep"},
		{"Master not asleep", true, false, "sleep"},
		{"Not playing sleep music", true, true, "day"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			now := time.Date(2024, 1, 15, 9, 5, 0, 0, time.UTC)
			manager, _, stateManager, _ := setupTest(t, now)

			stateManager.SetBool("isAnyoneHome", tt.isAnyoneHome)
			stateManager.SetBool("isMasterAsleep", tt.isMasterAsleep)
			stateManager.SetString("musicPlaybackType", tt.musicType)

			manager.handleBeginWake()

			fadeOut, _ := stateManager.GetBool("isFadeOutInProgress")
			if fadeOut {
				t.Errorf("isFadeOutInProgress should not be set when %s", tt.name)
			}
		})
	}
}

func TestWake_AllConditionsMet(t *testing.T) {
	t.Parallel(
	// Set time to 9:30 AM (25 minutes after alarm time)
	)

	now := time.Date(2024, 1, 15, 9, 30, 0, 0, time.UTC)
	manager, mockHA, stateManager, _ := setupTest(t, now)

	// Skip internal sleeps so the test completes quickly
	// This makes the 25-minute wake music delay instant
	manager.SetSleepFunc(func(d time.Duration) {})

	// Ensure all conditions are met
	stateManager.SetBool("isAnyoneHome", true)
	stateManager.SetBool("isMasterAsleep", true)
	stateManager.SetBool("isFadeOutInProgress", true)
	stateManager.SetBool("isNickHome", true)
	stateManager.SetBool("isCarolineHome", true)
	// isWakeSequenceActive is set by handleBeginWake() (the first step of the wake sequence).
	// Since this test calls handleWake() directly (the second step), we need to set this state.
	stateManager.SetBool("isWakeSequenceActive", true)

	// Snapshot service call count before action
	snapshot := mockHA.ServiceCallCount()

	// Trigger wake
	manager.handleWake()

	// Wait for goroutine (scheduleWakeMusic) to complete
	time.Sleep(100 * time.Millisecond)

	// Verify service calls were made
	calls := mockHA.GetServiceCallsSince(snapshot)

	// Should have:
	// - 2 calls for master bedroom lights (initial + transition)
	// Note: TTS cuddle announcement removed to prevent Sonos volume issues
	if len(calls) < 2 {
		t.Errorf("Expected at least 2 service calls, got %d", len(calls))
	}

	// Check that light service was called for primary suite
	testutil.AssertServiceCallWithEntity(t, calls, "light", "turn_on", "light.primary_suite")

	// Verify wake music was activated after the scheduled delay
	// (sleepFunc is mocked so it's instant)
	musicType, err := stateManager.GetString("musicPlaybackType")
	if err != nil {
		t.Errorf("Failed to get musicPlaybackType: %v", err)
	}
	if musicType != "wakeup" {
		t.Errorf("Expected musicPlaybackType to be 'wakeup', got '%s'", musicType)
	}
}

func TestStopScreens_AllConditionsMet(t *testing.T) {
	t.Parallel()
	now := time.Date(2024, 1, 15, 22, 30, 0, 0, time.UTC)
	manager, mockHA, stateManager, _ := setupTest(t, now)

	// Set conditions: someone home, not everyone asleep
	stateManager.SetBool("isAnyoneHome", true)
	stateManager.SetBool("isEveryoneAsleep", false)

	// Snapshot service call count before action
	snapshot := mockHA.ServiceCallCount()

	// Trigger stop_screens
	manager.handleStopScreens()

	// Verify light flash calls were made
	calls := mockHA.GetServiceCallsSince(snapshot)

	foundFlash := false
	for _, call := range calls {
		if call.Domain == "light" && call.Service == "turn_on" {
			if flash, ok := call.Data["flash"].(string); ok && flash == "short" {
				foundFlash = true
				break
			}
		}
	}

	if !foundFlash {
		t.Error("Expected light flash calls for stop_screens")
	}
}

func TestStopScreens_EveryoneAsleep(t *testing.T) {
	t.Parallel()
	now := time.Date(2024, 1, 15, 22, 30, 0, 0, time.UTC)
	manager, mockHA, stateManager, _ := setupTest(t, now)

	// Set everyone asleep
	stateManager.SetBool("isAnyoneHome", true)
	stateManager.SetBool("isEveryoneAsleep", true)

	// Snapshot service call count before action
	snapshot := mockHA.ServiceCallCount()

	// Trigger stop_screens
	manager.handleStopScreens()

	// Verify NO calls were made
	calls := mockHA.GetServiceCallsSince(snapshot)
	if len(calls) > 0 {
		t.Error("Should not flash lights when everyone is asleep")
	}
}

func TestReadOnlyMode(t *testing.T) {
	t.Parallel()
	now := time.Date(2024, 1, 15, 9, 5, 0, 0, time.UTC)
	env := testutil.NewEnv(t)
	stateManager := state.NewManager(env.MockHA, env.Logger, true) // READ-ONLY

	configLoader := config.NewLoader("../../../configs", env.Logger)

	// Set conditions
	stateManager.SetBool("isAnyoneHome", true)
	stateManager.SetBool("isMasterAsleep", true)
	stateManager.SetString("musicPlaybackType", "sleep")

	// Create manager in READ-ONLY mode
	timeProvider := plugin.FixedTimeProvider{FixedTime: now}
	manager := NewManager(context.Background(), env.MockHA, stateManager, configLoader, env.Logger, true, timeProvider, nil)

	// Snapshot service call count before action
	snapshot := env.MockHA.ServiceCallCount()

	// Trigger begin_wake
	manager.handleBeginWake()

	// In read-only mode, no service calls should be made to Home Assistant
	assert.Empty(t, env.MockHA.GetServiceCallsSince(snapshot), "read-only mode should make no service calls")

	// Verify the manager is in read-only mode
	if !manager.readOnly {
		t.Error("Manager should be in read-only mode")
	}
}

func TestCheckTimeTriggers_StopScreens(t *testing.T) {
	t.Parallel(
	// This test verifies the stop_screens time-based trigger
	// Note: begin_wake and wake are now handled by Eight Sleep sensors, not time-based
	)

	// Test at stop_screens time (22:30)
	now := time.Date(2024, 1, 15, 22, 30, 0, 0, time.UTC)
	manager, mockHA, stateManager, configLoader := setupTest(t, now)

	// Load schedule config for today
	if err := configLoader.LoadScheduleConfig(); err != nil {
		t.Skipf("Skipping test: schedule config not available: %v", err)
	}

	// Set conditions for stop_screens (someone home and awake)
	stateManager.SetBool("isAnyoneHome", true)
	stateManager.SetBool("isEveryoneAsleep", false)

	// Snapshot service call count before action
	snapshot := mockHA.ServiceCallCount()

	// Check triggers
	manager.checkTimeTriggers()

	// Should trigger stop_screens
	if _, triggered := manager.triggeredToday["stop_screens"]; !triggered {
		t.Error("stop_screens should be triggered at 22:30")
	}

	// Verify flash light calls were made
	calls := mockHA.GetServiceCallsSince(snapshot)
	if len(calls) == 0 {
		t.Error("Expected flash light service calls for stop_screens")
	}
}

// TestHandleGoToBed_SetsSleepMusicAndFlashesLights tests the go_to_bed handler
// This matches Node-RED behavior: always set musicPlaybackType to "sleep", and
// flash lights only if someone is home and not everyone is asleep
func TestHandleGoToBed_SetsSleepMusicAndFlashesLights(t *testing.T) {
	t.Parallel()
	now := time.Date(2024, 1, 15, 23, 30, 0, 0, time.UTC)
	manager, mockHA, stateManager, _ := setupTest(t, now)

	// Set conditions: someone home, not everyone asleep
	stateManager.SetBool("isAnyoneHome", true)
	stateManager.SetBool("isEveryoneAsleep", false)
	stateManager.SetString("musicPlaybackType", "winddown") // Start with winddown

	// Snapshot service call count before action
	snapshot := mockHA.ServiceCallCount()

	// Trigger go_to_bed
	manager.handleGoToBed()

	// Verify musicPlaybackType was set to "sleep"
	musicType, err := stateManager.GetString("musicPlaybackType")
	if err != nil {
		t.Fatal("Failed to get musicPlaybackType:", err)
	}
	if musicType != "sleep" {
		t.Errorf("Expected musicPlaybackType to be 'sleep', got '%s'", musicType)
	}

	// Verify flash light calls were made
	calls := mockHA.GetServiceCallsSince(snapshot)
	foundFlash := false
	for _, call := range calls {
		if call.Domain == "light" && call.Service == "turn_on" {
			if flash, ok := call.Data["flash"].(string); ok && flash == "short" {
				foundFlash = true
				break
			}
		}
	}

	if !foundFlash {
		t.Error("Expected light flash calls for go_to_bed")
	}
}

// TestHandleGoToBed_SetsSleepMusicEvenWhenEveryoneAsleep tests that sleep music is started
// even when everyone is already asleep (lights won't flash but music should start)
func TestHandleGoToBed_SetsSleepMusicEvenWhenEveryoneAsleep(t *testing.T) {
	t.Parallel()
	now := time.Date(2024, 1, 15, 23, 30, 0, 0, time.UTC)
	manager, mockHA, stateManager, _ := setupTest(t, now)

	// Set conditions: someone home, everyone asleep
	stateManager.SetBool("isAnyoneHome", true)
	stateManager.SetBool("isEveryoneAsleep", true)
	stateManager.SetString("musicPlaybackType", "winddown")

	// Snapshot service call count before action
	snapshot := mockHA.ServiceCallCount()

	// Trigger go_to_bed
	manager.handleGoToBed()

	// Verify musicPlaybackType was still set to "sleep"
	musicType, err := stateManager.GetString("musicPlaybackType")
	if err != nil {
		t.Fatal("Failed to get musicPlaybackType:", err)
	}
	if musicType != "sleep" {
		t.Errorf("Expected musicPlaybackType to be 'sleep' even when everyone is asleep, got '%s'", musicType)
	}

	// Verify NO flash light calls were made (everyone is asleep)
	calls := mockHA.GetServiceCallsSince(snapshot)
	for _, call := range calls {
		if call.Domain == "light" && call.Service == "turn_on" {
			if flash, ok := call.Data["flash"].(string); ok && flash == "short" {
				t.Error("Should not flash lights when everyone is asleep")
			}
		}
	}

	// Verify shadow state was still recorded (bug fix: shadow state should be recorded even without lights)
	shadowState := manager.GetShadowState()
	if shadowState.Outputs.GoToBedReminder == nil {
		t.Fatal("Expected GoToBedReminder to be recorded even when everyone is asleep")
	}
	if !shadowState.Outputs.GoToBedReminder.Triggered {
		t.Error("Expected GoToBedReminder.Triggered to be true")
	}
	if shadowState.Outputs.LastActionType != "go_to_bed" {
		t.Errorf("Expected LastActionType to be 'go_to_bed', got '%s'", shadowState.Outputs.LastActionType)
	}
}

// TestHandleGoToBed_NoOneHome tests go_to_bed when no one is home
func TestHandleGoToBed_NoOneHome(t *testing.T) {
	t.Parallel()
	now := time.Date(2024, 1, 15, 23, 30, 0, 0, time.UTC)
	manager, mockHA, stateManager, _ := setupTest(t, now)

	// Set conditions: no one home
	stateManager.SetBool("isAnyoneHome", false)
	stateManager.SetBool("isEveryoneAsleep", false)
	stateManager.SetString("musicPlaybackType", "winddown")

	// Snapshot service call count before action
	snapshot := mockHA.ServiceCallCount()

	// Trigger go_to_bed
	manager.handleGoToBed()

	// Verify musicPlaybackType was still set to "sleep" (always set)
	musicType, err := stateManager.GetString("musicPlaybackType")
	if err != nil {
		t.Fatal("Failed to get musicPlaybackType:", err)
	}
	if musicType != "sleep" {
		t.Errorf("Expected musicPlaybackType to be 'sleep' even when no one home, got '%s'", musicType)
	}

	// Verify NO flash light calls were made (no one home)
	calls := mockHA.GetServiceCallsSince(snapshot)
	for _, call := range calls {
		if call.Domain == "light" && call.Service == "turn_on" {
			if flash, ok := call.Data["flash"].(string); ok && flash == "short" {
				t.Error("Should not flash lights when no one is home")
			}
		}
	}

	// Verify shadow state was still recorded (bug fix: shadow state should be recorded even without lights)
	shadowState := manager.GetShadowState()
	if shadowState.Outputs.GoToBedReminder == nil {
		t.Fatal("Expected GoToBedReminder to be recorded even when no one is home")
	}
	if !shadowState.Outputs.GoToBedReminder.Triggered {
		t.Error("Expected GoToBedReminder.Triggered to be true")
	}
	if shadowState.Outputs.LastActionType != "go_to_bed" {
		t.Errorf("Expected LastActionType to be 'go_to_bed', got '%s'", shadowState.Outputs.LastActionType)
	}
}

// TestHandleGoToBed_ReadOnly tests go_to_bed in read-only mode
func TestHandleGoToBed_ReadOnly(t *testing.T) {
	t.Parallel()
	now := time.Date(2024, 1, 15, 23, 30, 0, 0, time.UTC)
	env := testutil.NewEnv(t)
	stateManager := state.NewManager(env.MockHA, env.Logger, false)

	// Set conditions
	stateManager.SetBool("isAnyoneHome", true)
	stateManager.SetBool("isEveryoneAsleep", false)
	stateManager.SetString("musicPlaybackType", "winddown")

	configLoader := config.NewLoader("../../../configs", env.Logger)
	timeProvider := plugin.FixedTimeProvider{FixedTime: now}
	manager := NewManager(context.Background(), env.MockHA, stateManager, configLoader, env.Logger, true, timeProvider, nil) // READ-ONLY

	// Snapshot service call count before action
	snapshot := env.MockHA.ServiceCallCount()

	// Trigger go_to_bed
	manager.handleGoToBed()

	// In read-only mode, musicPlaybackType should NOT be changed
	musicType, _ := stateManager.GetString("musicPlaybackType")
	if musicType != "winddown" {
		t.Errorf("In read-only mode, musicPlaybackType should remain 'winddown', got '%s'", musicType)
	}

	// Verify NO service calls were made
	calls := env.MockHA.GetServiceCallsSince(snapshot)
	if len(calls) > 0 {
		t.Errorf("Expected no service calls in read-only mode, got %d", len(calls))
	}
}

// TestCheckTimeTriggers_GoToBed_DeferredWhenEmpty verifies that go_to_bed does
// not fire when no one is home, and that it is not marked triggered — so a
// subsequent tick (after arrival, still inside the 1-hour window) will fire it.
//
// Why: starting sleep prep with an empty house sets isSleepPrepActive=true,
// which causes the lighting plugin to skip the bedroom when the owner later
// arrives, leaving them without a welcome scene (production incident
// 2026-05-29).
func TestCheckTimeTriggers_GoToBed_DeferredWhenEmpty(t *testing.T) {
	t.Parallel()

	// Inside the go_to_bed trigger window (schedule is 22:30, window is 1h).
	now := time.Date(2024, 1, 15, 23, 0, 0, 0, time.UTC)
	manager, _, stateManager, configLoader := setupTest(t, now)
	configLoader.SetClock(clock.NewMockClock(now))
	if err := configLoader.LoadScheduleConfig(); err != nil {
		t.Skipf("Skipping test: schedule config not available: %v", err)
	}

	// No one home at scheduled bedtime.
	stateManager.SetBool("isAnyoneHome", false)

	manager.checkTimeTriggers()

	if _, triggered := manager.triggeredToday["go_to_bed"]; triggered {
		t.Error("go_to_bed must not be marked triggered when no one is home, so a later tick can fire it on arrival")
	}

	isSleepPrep, _ := stateManager.GetBool("isSleepPrepActive")
	if isSleepPrep {
		t.Error("isSleepPrepActive must remain false when no one is home")
	}

	// Now someone arrives. Next tick should fire go_to_bed.
	stateManager.SetBool("isAnyoneHome", true)
	manager.checkTimeTriggers()

	if _, triggered := manager.triggeredToday["go_to_bed"]; !triggered {
		t.Error("go_to_bed should fire on the tick after arrival, while still inside the 1-hour window")
	}
}

// TestCheckTimeTriggers_ErrorGettingSchedule tests error handling when schedule config is not available
func TestCheckTimeTriggers_ErrorGettingSchedule(t *testing.T) {
	t.Parallel()
	now := time.Date(2024, 1, 15, 9, 0, 0, 0, time.UTC)
	env := testutil.NewEnv(t)

	// Use a config loader pointing to non-existent directory
	configLoader := config.NewLoader("/nonexistent/path", env.Logger)
	timeProvider := plugin.FixedTimeProvider{FixedTime: now}
	manager := NewManager(context.Background(), env.MockHA, env.StateMgr, configLoader, env.Logger, false, timeProvider, nil)

	// Check triggers - should handle error gracefully
	manager.checkTimeTriggers()

	// No triggers should be set when schedule is unavailable
	if len(manager.triggeredToday) > 0 {
		t.Error("No triggers should be set when schedule config is missing")
	}
}

// TestHandleWake_ErrorGettingState tests error handling in handleWake
func TestHandleWake_ErrorGettingState(t *testing.T) {
	t.Parallel()
	now := time.Date(2024, 1, 15, 9, 30, 0, 0, time.UTC)
	env := testutil.NewEnv(t)

	// Don't initialize states - will cause errors
	configLoader := config.NewLoader("../../../configs", env.Logger)
	timeProvider := plugin.FixedTimeProvider{FixedTime: now}
	manager := NewManager(context.Background(), env.MockHA, env.StateMgr, configLoader, env.Logger, false, timeProvider, nil)

	// Snapshot service call count before action
	snapshot := env.MockHA.ServiceCallCount()

	// Call handleWake - should handle errors gracefully
	manager.handleWake()

	// Should not have made service calls due to errors getting state
	calls := env.MockHA.GetServiceCallsSince(snapshot)
	if len(calls) > 0 {
		t.Error("Should not make service calls when state retrieval fails")
	}
}

// TestReadOnlyModeBlocksServiceCalls tests that all handlers block service calls in read-only mode
func TestReadOnlyModeBlocksServiceCalls(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		handler string
		setup   func(*state.Manager)
	}{
		{
			name:    "begin_wake",
			handler: "beginWake",
			setup: func(sm *state.Manager) {
				sm.SetBool("isAnyoneHome", true)
				sm.SetBool("isMasterAsleep", true)
				sm.SetString("musicPlaybackType", "sleep")
			},
		},
		{
			name:    "wake",
			handler: "wake",
			setup: func(sm *state.Manager) {
				sm.SetBool("isAnyoneHome", true)
				sm.SetBool("isMasterAsleep", true)
				sm.SetBool("isFadeOutInProgress", true)
				sm.SetBool("isNickHome", true)
				sm.SetBool("isCarolineHome", true)
			},
		},
		{
			name:    "stop_screens",
			handler: "stopScreens",
			setup: func(sm *state.Manager) {
				sm.SetBool("isAnyoneHome", true)
				sm.SetBool("isEveryoneAsleep", false)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			now := time.Date(2024, 1, 15, 9, 30, 0, 0, time.UTC)
			env := testutil.NewEnv(t)
			stateManager := state.NewManager(env.MockHA, env.Logger, false)

			// Initialize default state
			stateManager.SetBool("isAnyoneHome", true)
			stateManager.SetBool("isMasterAsleep", true)
			stateManager.SetBool("isGuestAsleep", false)
			stateManager.SetBool("isEveryoneAsleep", true)
			stateManager.SetBool("isFadeOutInProgress", false)
			stateManager.SetBool("isNickHome", true)
			stateManager.SetBool("isCarolineHome", true)
			stateManager.SetString("musicPlaybackType", "sleep")

			tt.setup(stateManager)

			configLoader := config.NewLoader("../../../configs", env.Logger)
			timeProvider := plugin.FixedTimeProvider{FixedTime: now}
			manager := NewManager(context.Background(), env.MockHA, stateManager, configLoader, env.Logger, true, timeProvider, nil)

			// Snapshot service call count before action
			snapshot := env.MockHA.ServiceCallCount()

			switch tt.handler {
			case "beginWake":
				manager.handleBeginWake()
			case "wake":
				manager.handleWake()
			case "stopScreens":
				manager.handleStopScreens()
			}

			calls := env.MockHA.GetServiceCallsSince(snapshot)
			if len(calls) > 0 {
				t.Errorf("Expected no service calls in read-only mode for %s, got %d", tt.name, len(calls))
			}
		})
	}
}

func TestHandleWake_ConditionsRequired(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name                string
		isAnyoneHome        bool
		isMasterAsleep      bool
		isFadeOutInProgress bool
	}{
		{"No one home", false, true, true},
		{"Master not asleep", true, false, true},
		{"Fade out not in progress", true, true, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			now := time.Date(2024, 1, 15, 9, 30, 0, 0, time.UTC)
			manager, mockHA, stateManager, _ := setupTest(t, now)

			stateManager.SetBool("isAnyoneHome", tt.isAnyoneHome)
			stateManager.SetBool("isMasterAsleep", tt.isMasterAsleep)
			stateManager.SetBool("isFadeOutInProgress", tt.isFadeOutInProgress)
			snapshot := mockHA.ServiceCallCount()

			manager.handleWake()

			calls := mockHA.GetServiceCallsSince(snapshot)
			if len(calls) > 0 {
				t.Errorf("Should not execute wake sequence when %s", tt.name)
			}
		})
	}
}

// TestRunTimerLoop_MidnightRollover tests that triggers reset at midnight
func TestRunTimerLoop_MidnightRollover(t *testing.T) {
	t.Parallel(
	// Start just before midnight
	)

	now := time.Date(2024, 1, 15, 23, 59, 0, 0, time.UTC)
	manager, _, _, _ := setupTest(t, now)

	// Mark a trigger as fired today
	manager.triggeredToday["begin_wake"] = now

	// Start the manager to start the timer loop
	if err := manager.Start(); err != nil {
		t.Fatalf("Failed to start manager: %v", err)
	}

	// Update time provider to next day
	manager.timeProvider = plugin.FixedTimeProvider{FixedTime: time.Date(2024, 1, 16, 0, 1, 0, 0, time.UTC)}

	// Manually simulate what the timer loop does
	nextDay := manager.timeProvider.Now()
	for trigger, triggerTime := range manager.triggeredToday {
		if !isSameDay(nextDay, triggerTime) {
			delete(manager.triggeredToday, trigger)
		}
	}

	// Stop manager
	manager.Stop()

	// Verify trigger was reset
	if _, exists := manager.triggeredToday["begin_wake"]; exists {
		t.Error("Trigger should be reset after midnight")
	}
}

// TestFadeOutBedroomSpeaker_Complete tests fade out runs and makes volume calls
// Note: We test a partial fade-out since a complete fade-out from 60 to 0 would take 30+ minutes
func TestFadeOutBedroomSpeaker_Complete(t *testing.T) {
	t.Parallel()
	now := time.Date(2024, 1, 15, 9, 5, 0, 0, time.UTC)
	manager, mockHA, stateManager, _ := setupTest(t, now)

	// Set conditions for fade out (during wake sequence)
	stateManager.SetBool("isFadeOutInProgress", true)
	stateManager.SetBool("isWakeSequenceActive", true)
	stateManager.SetString("musicPlaybackType", "sleep")

	// Snapshot service call count before action
	snapshot := mockHA.ServiceCallCount()

	// Use instant sleep for fast test
	stepCount := 0
	manager.SetSleepFunc(func(d time.Duration) {
		stepCount++
		// Abort after 3 steps to keep test fast
		if stepCount >= 3 {
			stateManager.SetBool("isFadeOutInProgress", false)
		}
	})

	// Start fade out in goroutine
	done := make(chan bool)
	go func() {
		manager.fadeOutSpeaker("Primary Bed")
		done <- true
	}()

	// Abort the fade out to complete the test quickly (already done in SetSleepFunc)
	// stateManager.SetBool("isFadeOutInProgress", false)

	// Wait for goroutine to complete
	select {
	case <-done:
		// Fade out completed
	case <-time.After(1 * time.Second):
		t.Fatal("Fade out did not stop within timeout")
	}

	// Verify volume_set calls were made
	calls := mockHA.GetServiceCallsSince(snapshot)
	volumeSetCalls := testutil.CountServiceCalls(calls, "media_player", "volume_set")

	// Should have made multiple volume set calls
	if volumeSetCalls < 3 {
		t.Errorf("Expected at least 3 volume_set calls, got %d", volumeSetCalls)
	}

	// Verify entity_id and track last volume
	lastVolume := 0.0
	for _, call := range calls {
		if call.Domain == "media_player" && call.Service == "volume_set" {
			if entityID, ok := call.Data["entity_id"].(string); !ok || entityID != "media_player.primary_bed" {
				t.Errorf("Expected entity_id to be media_player.primary_bed, got %v", call.Data["entity_id"])
			}
			if volumeLevel, ok := call.Data["volume_level"].(float64); ok {
				lastVolume = volumeLevel
			}
		}
	}

	// Last volume should be less than initial (59/100)
	if lastVolume >= 0.59 {
		t.Errorf("Expected volume to decrease from initial 0.59, last volume was %.2f", lastVolume)
	}

	// Verify isFadeOutInProgress was NOT reset (we aborted externally)
	fadeOut, _ := stateManager.GetBool("isFadeOutInProgress")
	if fadeOut {
		t.Error("isFadeOutInProgress should be false (we set it to abort)")
	}
}

// TestFadeOutBedroomSpeaker_AbortedByFlag tests fade out aborted when flag is set to false
func TestFadeOutBedroomSpeaker_AbortedByFlag(t *testing.T) {
	t.Parallel()
	now := time.Date(2024, 1, 15, 9, 5, 0, 0, time.UTC)
	manager, mockHA, stateManager, _ := setupTest(t, now)

	// Set conditions for fade out (during wake sequence)
	stateManager.SetBool("isFadeOutInProgress", true)
	stateManager.SetBool("isWakeSequenceActive", true)
	stateManager.SetString("musicPlaybackType", "sleep")

	// Snapshot service call count before action
	snapshot := mockHA.ServiceCallCount()

	// Use a channel-based sleep to deterministically know when the fade loop
	// has started (first sleep = first volume step completed)
	sleepCalled := make(chan struct{}, 10)
	manager.SetSleepFunc(func(d time.Duration) {
		sleepCalled <- struct{}{}
		// Block until test signals to proceed (simulates the sleep completing)
		<-sleepCalled
	})

	// Start fade out in goroutine
	done := make(chan bool)
	go func() {
		manager.fadeOutSpeaker("media_player.primary_bed")
		done <- true
	}()

	// Wait for the first sleep call (proves fade loop started and did 1 volume step).
	// 30s timeout: the goroutine is fast (microseconds normally) but CI runners under
	// heavy load can take several seconds to schedule a new goroutine.
	select {
	case <-sleepCalled:
		// Fade out started, unblock the sleep
	case <-time.After(30 * time.Second):
		t.Fatal("Fade out did not start")
	}

	// Abort the fade out
	stateManager.SetBool("isFadeOutInProgress", false)

	// Unblock the sleep so the loop can check the abort flag
	sleepCalled <- struct{}{}

	// Wait for completion
	select {
	case <-done:
		// Fade out aborted
	case <-time.After(30 * time.Second):
		t.Fatal("Fade out did not abort within timeout")
	}

	// Verify volume_set calls were made but not all 60
	calls := mockHA.GetServiceCallsSince(snapshot)
	volumeSetCalls := testutil.CountServiceCalls(calls, "media_player", "volume_set")

	// Should have fewer than 60 calls since we aborted early
	if volumeSetCalls >= 60 {
		t.Errorf("Expected fewer than 60 volume_set calls after abort, got %d", volumeSetCalls)
	}

	// Should have at least 1 call (fade out started)
	if volumeSetCalls < 1 {
		t.Error("Expected at least 1 volume_set call before abort")
	}
}

// TestFadeOutBedroomSpeaker_CancelledByWakeSequenceEnd tests fade out cancelled when wake sequence ends
func TestFadeOutBedroomSpeaker_CancelledByWakeSequenceEnd(t *testing.T) {
	t.Parallel()
	now := time.Date(2024, 1, 15, 9, 5, 0, 0, time.UTC)
	manager, mockHA, stateManager, _ := setupTest(t, now)

	// Set conditions for fade out (during wake sequence)
	stateManager.SetBool("isFadeOutInProgress", true)
	stateManager.SetBool("isWakeSequenceActive", true)
	stateManager.SetString("musicPlaybackType", "sleep")

	// Snapshot service call count before action
	snapshot := mockHA.ServiceCallCount()

	// Use a channel-based sleep for deterministic synchronization
	sleepCalled := make(chan struct{}, 10)
	manager.SetSleepFunc(func(d time.Duration) {
		sleepCalled <- struct{}{}
		<-sleepCalled
	})

	// Start fade out in goroutine
	done := make(chan bool)
	go func() {
		manager.fadeOutSpeaker("media_player.primary_bed")
		done <- true
	}()

	// Wait for the first sleep call (proves fade loop started).
	// 30s timeout: the goroutine is fast normally but CI runners under heavy
	// load can take several seconds to schedule a new goroutine.
	select {
	case <-sleepCalled:
	case <-time.After(30 * time.Second):
		t.Fatal("Fade out did not start")
	}

	// End wake sequence to cancel fade out
	stateManager.SetBool("isWakeSequenceActive", false)

	// Unblock the sleep so the loop can check the cancellation condition
	sleepCalled <- struct{}{}

	// Wait for completion
	select {
	case <-done:
		// Fade out cancelled
	case <-time.After(30 * time.Second):
		t.Fatal("Fade out did not cancel within timeout")
	}

	// Verify volume_set calls were made but not all 60
	calls := mockHA.GetServiceCallsSince(snapshot)
	volumeSetCalls := testutil.CountServiceCalls(calls, "media_player", "volume_set")

	// Should have fewer than 60 calls since we cancelled early
	if volumeSetCalls >= 60 {
		t.Errorf("Expected fewer than 60 volume_set calls after cancel, got %d", volumeSetCalls)
	}

	// Should have at least 1 call (fade out started)
	if volumeSetCalls < 1 {
		t.Error("Expected at least 1 volume_set call before cancel")
	}
}

// TestFadeOutBedroomSpeaker_VolumeSequence tests that volume decreases correctly
func TestFadeOutBedroomSpeaker_VolumeSequence(t *testing.T) {
	t.Parallel()
	now := time.Date(2024, 1, 15, 9, 5, 0, 0, time.UTC)
	manager, mockHA, stateManager, _ := setupTest(t, now)

	// Set conditions for fade out (during wake sequence)
	stateManager.SetBool("isFadeOutInProgress", true)
	stateManager.SetBool("isWakeSequenceActive", true)
	stateManager.SetString("musicPlaybackType", "sleep")

	// Snapshot service call count before action
	snapshot := mockHA.ServiceCallCount()

	// Use a channel-gated sleep: each iteration signals it completed a step,
	// then waits for the test to allow the next one. This gives us deterministic
	// control over exactly how many volume steps occur.
	const desiredSteps = 5
	stepDone := make(chan struct{})
	stepGate := make(chan struct{})
	stepCount := 0
	manager.SetSleepFunc(func(d time.Duration) {
		stepCount++
		if stepCount <= desiredSteps {
			stepDone <- struct{}{}
			<-stepGate // Wait for test to allow next step
		} else {
			// After desired steps, signal and block until abort
			stepDone <- struct{}{}
			<-stepGate
		}
	})

	// Start fade out in goroutine
	done := make(chan bool)
	go func() {
		manager.fadeOutSpeaker("media_player.primary_bed")
		done <- true
	}()

	// Let the desired number of steps execute
	for i := 0; i < desiredSteps; i++ {
		select {
		case <-stepDone:
			stepGate <- struct{}{} // Allow next step
		case <-time.After(30 * time.Second):
			t.Fatalf("Timed out waiting for volume step %d", i+1)
		}
	}

	// Wait for one more step to start, then abort
	select {
	case <-stepDone:
	case <-time.After(30 * time.Second):
		t.Fatal("Timed out waiting for step after desired count")
	}

	// Abort to stop the test
	stateManager.SetBool("isFadeOutInProgress", false)
	stepGate <- struct{}{} // Unblock the sleep so the loop checks abort condition

	// Wait for completion
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("Fade out did not complete after abort")
	}

	// Verify volume levels are decreasing
	calls := mockHA.GetServiceCallsSince(snapshot)
	var volumeLevels []float64
	for _, call := range calls {
		if call.Domain == "media_player" && call.Service == "volume_set" {
			if volumeLevel, ok := call.Data["volume_level"].(float64); ok {
				volumeLevels = append(volumeLevels, volumeLevel)
			}
		}
	}

	// Verify volumes are decreasing
	for i := 1; i < len(volumeLevels); i++ {
		if volumeLevels[i] >= volumeLevels[i-1] {
			t.Errorf("Volume should be decreasing: volume[%d]=%.2f, volume[%d]=%.2f",
				i-1, volumeLevels[i-1], i, volumeLevels[i])
		}
	}

	// Verify first volume is 59/100 (60 - 1)
	if len(volumeLevels) > 0 {
		expectedFirst := 0.59
		if volumeLevels[0] != expectedFirst {
			t.Errorf("Expected first volume to be %.2f, got %.2f", expectedFirst, volumeLevels[0])
		}
	}
}

// TestBeginWake_LaunchesFadeOut tests that begin_wake launches fade out goroutine
func TestBeginWake_LaunchesFadeOut(t *testing.T) {
	t.Parallel()
	now := time.Date(2024, 1, 15, 9, 5, 0, 0, time.UTC)
	manager, mockHA, stateManager, _ := setupTest(t, now)
	// Stop closes stopChan so the scheduleWakeSequence goroutine (launched by
	// handleBeginWake) exits via the stopChan case instead of waiting the full
	// 5-minute real timer, preventing a goroutine leak after the test ends.
	defer manager.Stop()

	// Set conditions for begin_wake
	stateManager.SetBool("isAnyoneHome", true)
	stateManager.SetBool("isMasterAsleep", true)
	stateManager.SetString("musicPlaybackType", "sleep")
	stateManager.SetBool("isFadeOutInProgress", false)

	// Snapshot service call count before action
	snapshot := mockHA.ServiceCallCount()

	// Use a channel-based sleep to deterministically know when the fade
	// goroutine has started (first sleep = first volume step completed)
	sleepCalled := make(chan struct{}, 10)
	manager.SetSleepFunc(func(d time.Duration) {
		sleepCalled <- struct{}{}
		<-sleepCalled // Block until test unblocks
	})

	// Trigger begin_wake
	manager.handleBeginWake()

	// Wait for the first sleep call (proves fade goroutine started and did 1 step).
	// 30s timeout: the goroutine is fast normally but CI runners under heavy
	// load can take several seconds to schedule a new goroutine.
	select {
	case <-sleepCalled:
	case <-time.After(30 * time.Second):
		t.Fatal("Fade out goroutine did not start after begin_wake")
	}

	// Abort fade out to stop it
	stateManager.SetBool("isFadeOutInProgress", false)

	// Unblock the sleep so the loop can check the abort flag
	sleepCalled <- struct{}{}

	// Verify volume_set calls were made
	calls := mockHA.GetServiceCallsSince(snapshot)
	volumeSetCalls := testutil.CountServiceCalls(calls, "media_player", "volume_set")

	// Should have at least 1 volume set call (fade out started)
	if volumeSetCalls < 1 {
		t.Error("Expected at least 1 volume_set call after begin_wake")
	}
}

// TestGetSpeakerVolume tests querying volume from Home Assistant
func TestGetSpeakerVolume(t *testing.T) {
	t.Parallel()
	now := time.Date(2024, 1, 15, 9, 5, 0, 0, time.UTC)
	manager, mockHA, _, _ := setupTest(t, now)

	// Set up mock to return a state with volume_level attribute
	mockHA.SetMockState("media_player.primary_bed", &ha.State{
		EntityID: "media_player.primary_bed",
		State:    "playing",
		Attributes: map[string]interface{}{
			"volume_level": 0.75, // 75%
		},
	})

	volume := manager.getSpeakerVolume("media_player.primary_bed")

	// Should return 75 (converted from 0.75)
	if volume != 75 {
		t.Errorf("Expected volume 75, got %d", volume)
	}
}

// TestGetSpeakerVolume_NoState tests the safe fallback when a volume read fails.
func TestGetSpeakerVolume_NoState(t *testing.T) {
	t.Parallel()
	now := time.Date(2024, 1, 15, 9, 5, 0, 0, time.UTC)
	manager, _, _, _ := setupTest(t, now)

	// Don't set any mock state, should fall back to default

	volume := manager.getSpeakerVolume("media_player.nonexistent")

	// A failed read must not invent a high starting volume.
	if volume != 0 {
		t.Errorf("Expected safe fallback volume 0, got %d", volume)
	}
}

// TestUpdateSpeakerVolumeInState tests currentlyPlayingMusic state updates
func TestUpdateSpeakerVolumeInState(t *testing.T) {
	t.Parallel()
	now := time.Date(2024, 1, 15, 9, 5, 0, 0, time.UTC)
	manager, _, stateManager, _ := setupTest(t, now)

	// Set up currentlyPlayingMusic with bedroom speaker
	currentMusic := map[string]interface{}{
		"participants": []interface{}{
			map[string]interface{}{
				"player_name": "Primary Bed",
				"volume":      80,
			},
			map[string]interface{}{
				"player_name": "media_player.living_room",
				"volume":      50,
			},
		},
	}
	stateManager.SetJSON("currentlyPlayingMusic", currentMusic)

	// Update bedroom volume to 45
	manager.updateSpeakerVolumeInState("Primary Bed", 45)

	// Verify it was updated
	var updatedMusic map[string]interface{}
	if err := stateManager.GetJSON("currentlyPlayingMusic", &updatedMusic); err != nil {
		t.Fatal("Failed to get updated currentlyPlayingMusic:", err)
	}

	participants := updatedMusic["participants"].([]interface{})
	bedroom := participants[0].(map[string]interface{})
	livingRoom := participants[1].(map[string]interface{})

	// volume might be int or float64 depending on JSON marshaling
	bedroomVolume := int(bedroom["volume"].(float64))
	if bedroomVolume != 45 {
		t.Errorf("Expected bedroom volume 45, got %d", bedroomVolume)
	}

	// Living room should be unchanged
	livingRoomVolume := int(livingRoom["volume"].(float64))
	if livingRoomVolume != 50 {
		t.Errorf("Expected living room volume unchanged at 50, got %d", livingRoomVolume)
	}
}

// TestGetBedroomSpeakers tests dynamic bedroom speaker discovery
func TestGetBedroomSpeakers(t *testing.T) {
	t.Parallel()
	now := time.Date(2024, 1, 15, 9, 5, 0, 0, time.UTC)
	manager, _, stateManager, _ := setupTest(t, now)

	// Set up currentlyPlayingMusic with multiple speakers
	currentMusic := map[string]interface{}{
		"participants": []map[string]interface{}{
			{
				"player_name": "Primary Bed",
				"volume":      60,
			},
			{
				"player_name": "Primary Bed Left",
				"volume":      55,
			},
			{
				"player_name": "media_player.living_room",
				"volume":      50,
			},
			{
				"player_name": "media_player.kitchen",
				"volume":      40,
			},
		},
	}
	stateManager.SetJSON("currentlyPlayingMusic", currentMusic)

	bedroomSpeakers := manager.getBedroomSpeakers()

	// Should find both bedroom speakers
	if len(bedroomSpeakers) != 2 {
		// Debug: let's see what we actually got
		var debugMusic map[string]interface{}
		if err := stateManager.GetJSON("currentlyPlayingMusic", &debugMusic); err == nil {
			t.Logf("currentlyPlayingMusic: %+v", debugMusic)
			if participants, ok := debugMusic["participants"]; ok {
				t.Logf("participants type: %T, value: %+v", participants, participants)
			}
		}
		t.Errorf("Expected 2 bedroom speakers, got %d: %v", len(bedroomSpeakers), bedroomSpeakers)
	}

	// Check that we got the right ones
	hasBedroomMain := false
	hasBedroomLeft := false
	for _, speaker := range bedroomSpeakers {
		if speaker == "Primary Bed" {
			hasBedroomMain = true
		}
		if speaker == "Primary Bed Left" {
			hasBedroomLeft = true
		}
	}

	if !hasBedroomMain {
		t.Error("Expected to find Primary Bed")
	}
	if !hasBedroomLeft {
		t.Error("Expected to find Primary Bed Left")
	}
}

// TestGetBedroomSpeakers_EmptyState tests fallback when currentlyPlayingMusic is not set
func TestGetBedroomSpeakers_EmptyState(t *testing.T) {
	t.Parallel()
	now := time.Date(2024, 1, 15, 9, 5, 0, 0, time.UTC)
	manager, _, _, _ := setupTest(t, now)

	// Don't set currentlyPlayingMusic

	bedroomSpeakers := manager.getBedroomSpeakers()

	// Should fall back to every sleep-zone speaker
	assert.Equal(t, []string{"Primary Bed", "Primary Bath"}, bedroomSpeakers)
}

// TestFadeOutSpeaker_WithVolumeQuery tests fade out with actual volume query
func TestFadeOutSpeaker_WithVolumeQuery(t *testing.T) {
	t.Parallel()
	now := time.Date(2024, 1, 15, 9, 5, 0, 0, time.UTC)
	manager, mockHA, stateManager, _ := setupTest(t, now)

	// Set conditions for fade out (during wake sequence)
	stateManager.SetBool("isFadeOutInProgress", true)
	stateManager.SetBool("isWakeSequenceActive", true)
	stateManager.SetString("musicPlaybackType", "sleep")

	// Set up mock to return initial volume of 58
	mockHA.SetMockState("media_player.primary_bed", &ha.State{
		EntityID: "media_player.primary_bed",
		State:    "playing",
		Attributes: map[string]interface{}{
			"volume_level": 0.58, // 58%
		},
	})

	// Set up currentlyPlayingMusic
	currentMusic := map[string]interface{}{
		"participants": []interface{}{
			map[string]interface{}{
				"player_name": "Primary Bed",
				"volume":      58,
			},
		},
	}
	stateManager.SetJSON("currentlyPlayingMusic", currentMusic)

	// Snapshot service call count before action
	snapshot := mockHA.ServiceCallCount()

	// Use instant sleep and abort after 2 steps for fast test
	stepCount := 0
	manager.SetSleepFunc(func(d time.Duration) {
		stepCount++
		if stepCount >= 2 {
			stateManager.SetBool("isFadeOutInProgress", false)
		}
	})

	// Start fade out in goroutine
	done := make(chan bool)
	go func() {
		manager.fadeOutSpeaker("Primary Bed")
		done <- true
	}()

	// Abort the fade out (already done in SetSleepFunc)
	// stateManager.SetBool("isFadeOutInProgress", false)

	// Wait for completion
	select {
	case <-done:
		// Fade out completed
	case <-time.After(1 * time.Second):
		t.Fatal("Fade out did not stop within timeout")
	}

	// Verify GetState was called to query initial volume
	if !mockHA.WasGetStateCalled("media_player.primary_bed") {
		t.Error("Expected GetState to be called for media_player.primary_bed")
	}

	// Verify volume_set calls were made
	calls := mockHA.GetServiceCallsSince(snapshot)
	volumeSetCalls := testutil.CountServiceCalls(calls, "media_player", "volume_set")

	// Should have made multiple volume set calls
	if volumeSetCalls < 2 {
		t.Errorf("Expected at least 2 volume_set calls, got %d", volumeSetCalls)
	}

	// Verify currentlyPlayingMusic was updated
	var updatedMusic map[string]interface{}
	if err := stateManager.GetJSON("currentlyPlayingMusic", &updatedMusic); err != nil {
		t.Fatal("Failed to get updated currentlyPlayingMusic:", err)
	}

	participants := updatedMusic["participants"].([]interface{})
	bedroom := participants[0].(map[string]interface{})

	// Volume should be less than initial 58
	// Type assertion - handle both int and float64
	var bedroomVolume int
	switch v := bedroom["volume"].(type) {
	case int:
		bedroomVolume = v
	case float64:
		bedroomVolume = int(v)
	default:
		t.Fatalf("Unexpected volume type: %T", bedroom["volume"])
	}

	if bedroomVolume >= 58 {
		t.Errorf("Expected volume to be reduced from 58, got %d", bedroomVolume)
	}
}

// TestFadeOutSpeaker_HumanOverrideDetection tests that fadeOutSpeaker detects
// when a human manually raises the speaker volume and aborts gracefully.
func TestFadeOutSpeaker_HumanOverrideDetection(t *testing.T) {
	t.Parallel()
	now := time.Date(2024, 1, 15, 22, 0, 0, 0, time.UTC)
	manager, mockHA, stateManager, _ := setupTest(t, now)

	// Set conditions for fade out (during wake sequence)
	stateManager.SetBool("isFadeOutInProgress", true)
	stateManager.SetBool("isWakeSequenceActive", true)
	stateManager.SetString("musicPlaybackType", "sleep")

	// Set up mock to return initial volume of 10 (low volume for quick test)
	mockHA.SetMockState("media_player.primary_bed", &ha.State{
		EntityID: "media_player.primary_bed",
		State:    "playing",
		Attributes: map[string]interface{}{
			"volume_level": 0.10, // 10%
		},
	})

	// Set up currentlyPlayingMusic
	currentMusic := map[string]interface{}{
		"participants": []interface{}{
			map[string]interface{}{
				"player_name": "Primary Bed",
				"volume":      10,
			},
		},
	}
	stateManager.SetJSON("currentlyPlayingMusic", currentMusic)

	// Track step count and inject human override
	volumeStep := 0
	manager.SetSleepFunc(func(d time.Duration) {
		volumeStep++
		if volumeStep == 3 {
			// Simulate human turning volume up to 50% during fade-out
			mockHA.SetMockState("media_player.primary_bed", &ha.State{
				EntityID: "media_player.primary_bed",
				State:    "playing",
				Attributes: map[string]interface{}{
					"volume_level": 0.50, // Human turned volume UP
				},
			})
		}
	})

	// Run fade out
	manager.fadeOutSpeaker("media_player.primary_bed")

	// Verify shadow state shows human override was detected
	shadowState := manager.GetShadowState()
	fadeOut, exists := shadowState.Outputs.FadeOutProgress["media_player.primary_bed"]
	if !exists {
		t.Fatal("Expected fade-out progress to be recorded for media_player.primary_bed")
	}

	if !fadeOut.HumanOverrideDetected {
		t.Error("Expected HumanOverrideDetected to be true")
	}

	// Should not have faded to 0 since it was aborted
	if fadeOut.CurrentVolume == 0 && !fadeOut.HumanOverrideDetected {
		t.Error("Expected fade-out to abort before reaching volume 0")
	}

	// isFadeOutInProgress should be cleared
	isFadeOut, _ := stateManager.GetBool("isFadeOutInProgress")
	if isFadeOut {
		t.Error("Expected isFadeOutInProgress to be false after human override")
	}
}

// TestFadeOutSpeaker_NoHumanOverrideWithMatchingVolume tests that fadeOutSpeaker
// completes normally when the actual volume matches or is lower than expected.
func TestFadeOutSpeaker_NoHumanOverrideWithMatchingVolume(t *testing.T) {
	t.Parallel()
	now := time.Date(2024, 1, 15, 22, 0, 0, 0, time.UTC)
	manager, mockHA, stateManager, _ := setupTest(t, now)

	// Set conditions for fade out (during wake sequence)
	stateManager.SetBool("isFadeOutInProgress", true)
	stateManager.SetBool("isWakeSequenceActive", true)
	stateManager.SetString("musicPlaybackType", "sleep")

	// Start with volume 3 for quick fade to 0
	startVolume := 3
	mockHA.SetMockState("media_player.primary_bed", &ha.State{
		EntityID: "media_player.primary_bed",
		State:    "playing",
		Attributes: map[string]interface{}{
			"volume_level": float64(startVolume) / 100.0,
		},
	})

	currentMusic := map[string]interface{}{
		"participants": []interface{}{
			map[string]interface{}{
				"player_name": "media_player.primary_bed",
				"volume":      startVolume,
			},
		},
	}
	stateManager.SetJSON("currentlyPlayingMusic", currentMusic)

	// Track current volume and always return what automation expects
	currentVolume := startVolume
	manager.SetSleepFunc(func(d time.Duration) {
		currentVolume--
		if currentVolume < 0 {
			currentVolume = 0
		}
		// Simulate normal behavior - volume matches what automation set
		mockHA.SetMockState("media_player.primary_bed", &ha.State{
			EntityID: "media_player.primary_bed",
			State:    "playing",
			Attributes: map[string]interface{}{
				"volume_level": float64(currentVolume) / 100.0,
			},
		})
	})

	// Run fade out
	manager.fadeOutSpeaker("media_player.primary_bed")

	// Verify shadow state does NOT show human override
	shadowState := manager.GetShadowState()
	fadeOut, exists := shadowState.Outputs.FadeOutProgress["media_player.primary_bed"]
	if !exists {
		t.Fatal("Expected fade-out progress to be recorded for media_player.primary_bed")
	}

	if fadeOut.HumanOverrideDetected {
		t.Error("Expected HumanOverrideDetected to be false when volume matches")
	}

	// Should have faded to 0
	if fadeOut.CurrentVolume != 0 {
		t.Errorf("Expected CurrentVolume to be 0, got %d", fadeOut.CurrentVolume)
	}

	// isFadeOutInProgress should be cleared on completion
	isFadeOut, _ := stateManager.GetBool("isFadeOutInProgress")
	if isFadeOut {
		t.Error("Expected isFadeOutInProgress to be false after fade out completes")
	}
}

// TestBeginWake_MultipleSpeakers tests that begin_wake launches fade-out for all bedroom speakers
func TestBeginWake_MultipleSpeakers(t *testing.T) {
	t.Parallel()
	now := time.Date(2024, 1, 15, 9, 5, 0, 0, time.UTC)
	manager, mockHA, stateManager, _ := setupTest(t, now)

	// Set conditions for begin_wake
	stateManager.SetBool("isAnyoneHome", true)
	stateManager.SetBool("isMasterAsleep", true)
	stateManager.SetString("musicPlaybackType", "sleep")
	stateManager.SetBool("isFadeOutInProgress", false)

	// Set up currentlyPlayingMusic with multiple bedroom speakers
	currentMusic := map[string]interface{}{
		"participants": []interface{}{
			map[string]interface{}{
				"player_name": "Primary Bed",
				"volume":      60,
			},
			map[string]interface{}{
				"player_name": "Primary Bed Left",
				"volume":      55,
			},
		},
	}
	stateManager.SetJSON("currentlyPlayingMusic", currentMusic)

	// Set up mock states for both speakers
	mockHA.SetMockState("media_player.primary_bed", &ha.State{
		EntityID: "media_player.primary_bed",
		State:    "playing",
		Attributes: map[string]interface{}{
			"volume_level": 0.60,
		},
	})
	mockHA.SetMockState("media_player.primary_bed_left", &ha.State{
		EntityID: "media_player.primary_bed_left",
		State:    "playing",
		Attributes: map[string]interface{}{
			"volume_level": 0.55,
		},
	})

	// Snapshot service call count before action
	snapshot := mockHA.ServiceCallCount()

	// Trigger begin_wake
	manager.handleBeginWake()

	// Give goroutines time to start
	time.Sleep(300 * time.Millisecond)

	// Abort fade out to stop it quickly
	stateManager.SetBool("isFadeOutInProgress", false)

	// Wait a bit more for goroutines to exit
	time.Sleep(300 * time.Millisecond)

	// Verify both speakers were queried
	if !mockHA.WasGetStateCalled("media_player.primary_bed") {
		t.Error("Expected GetState to be called for media_player.primary_bed")
	}
	if !mockHA.WasGetStateCalled("media_player.primary_bed_left") {
		t.Error("Expected GetState to be called for media_player.primary_bed_left")
	}

	// Verify volume_set calls were made for both speakers
	calls := mockHA.GetServiceCallsSince(snapshot)
	bedroomCalls := 0
	bedroomLeftCalls := 0
	for _, call := range calls {
		if call.Domain == "media_player" && call.Service == "volume_set" {
			if entityID, ok := call.Data["entity_id"].(string); ok {
				if entityID == "media_player.primary_bed" {
					bedroomCalls++
				} else if entityID == "media_player.primary_bed_left" {
					bedroomLeftCalls++
				}
			}
		}
	}

	// Should have at least 1 call for each speaker
	if bedroomCalls < 1 {
		t.Error("Expected at least 1 volume_set call for media_player.primary_bed")
	}
	if bedroomLeftCalls < 1 {
		t.Error("Expected at least 1 volume_set call for media_player.primary_bed_left")
	}
}

func TestManagerReset(t *testing.T) {
	t.Parallel()
	env := testutil.NewEnv(t)
	configLoader := config.NewLoader("../../../configs", env.Logger)
	timeProvider := plugin.RealTimeProvider{}

	manager := NewManager(context.Background(), env.MockHA, env.StateMgr, configLoader, env.Logger, false, timeProvider, nil)

	err := manager.Start()
	if err != nil {
		t.Fatalf("Failed to start manager: %v", err)
	}
	defer manager.Stop()

	// Reset should not error (currently just logs a message)
	err = manager.Reset()
	if err != nil {
		t.Fatalf("Reset() failed: %v", err)
	}
}

// ========================================
// Eight Sleep Alarm Tests
// ========================================

func TestEightSleepAlarm_TriggersBeginWake(t *testing.T) {
	t.Parallel()
	now := time.Date(2024, 1, 15, 6, 30, 0, 0, time.UTC)
	manager, _, stateManager, _ := setupTest(t, now)

	// Ensure all conditions for begin_wake are met
	stateManager.SetBool("isAnyoneHome", true)
	stateManager.SetBool("isMasterAsleep", true)
	stateManager.SetString("musicPlaybackType", "sleep")
	stateManager.SetBool("isFadeOutInProgress", false)

	// Simulate Eight Sleep alarm state change
	oldState := &ha.State{State: "off"}
	newState := &ha.State{State: "alarm"}

	manager.handleEightSleepAlarm("sensor.nick_s_eight_sleep_side_bed_state_type", oldState, newState)

	// Verify that isFadeOutInProgress was set (begin_wake was triggered)
	fadeOut, _ := stateManager.GetBool("isFadeOutInProgress")
	if !fadeOut {
		t.Error("isFadeOutInProgress should be set to true after Eight Sleep alarm triggers begin_wake")
	}

	// Verify begin_wake was marked as triggered
	if _, triggered := manager.triggeredToday["begin_wake"]; !triggered {
		t.Error("begin_wake should be marked as triggered after Eight Sleep alarm")
	}
}

func TestEightSleepAlarm_IgnoresNonAlarmState(t *testing.T) {
	t.Parallel()
	now := time.Date(2024, 1, 15, 6, 30, 0, 0, time.UTC)
	manager, _, stateManager, _ := setupTest(t, now)

	// Ensure conditions are met
	stateManager.SetBool("isAnyoneHome", true)
	stateManager.SetBool("isMasterAsleep", true)
	stateManager.SetString("musicPlaybackType", "sleep")
	stateManager.SetBool("isFadeOutInProgress", false)

	// Simulate Eight Sleep state change to non-alarm state
	oldState := &ha.State{State: "off"}
	newState := &ha.State{State: "awake"}

	manager.handleEightSleepAlarm("sensor.nick_s_eight_sleep_side_bed_state_type", oldState, newState)

	// Verify that isFadeOutInProgress was NOT set
	fadeOut, _ := stateManager.GetBool("isFadeOutInProgress")
	if fadeOut {
		t.Error("isFadeOutInProgress should not be set for non-alarm state")
	}

	// Verify begin_wake was NOT marked as triggered
	if _, triggered := manager.triggeredToday["begin_wake"]; triggered {
		t.Error("begin_wake should not be marked as triggered for non-alarm state")
	}
}

func TestEightSleepAlarm_DeduplicatesToday(t *testing.T) {
	t.Parallel()
	now := time.Date(2024, 1, 15, 6, 30, 0, 0, time.UTC)
	manager, _, stateManager, _ := setupTest(t, now)

	// Ensure conditions are met
	stateManager.SetBool("isAnyoneHome", true)
	stateManager.SetBool("isMasterAsleep", true)
	stateManager.SetString("musicPlaybackType", "sleep")
	stateManager.SetBool("isFadeOutInProgress", false)

	// First alarm trigger
	oldState := &ha.State{State: "off"}
	newState := &ha.State{State: "alarm"}
	manager.handleEightSleepAlarm("sensor.nick_s_eight_sleep_side_bed_state_type", oldState, newState)

	// Reset isFadeOutInProgress to detect if second trigger runs
	stateManager.SetBool("isFadeOutInProgress", false)

	// Second alarm trigger (e.g., from Caroline's side) - should be deduplicated
	manager.handleEightSleepAlarm("sensor.caroline_s_eight_sleep_side_bed_state_type", oldState, newState)

	// Verify that isFadeOutInProgress was NOT set again (deduplicated)
	fadeOut, _ := stateManager.GetBool("isFadeOutInProgress")
	if fadeOut {
		t.Error("Second Eight Sleep alarm should be deduplicated and not trigger begin_wake again")
	}
}

func TestEightSleepAlarm_BothSensorsWork(t *testing.T) {
	t.Parallel(
	// Test that both Nick's and Caroline's sensors can trigger the alarm
	)

	testCases := []struct {
		name     string
		entityID string
	}{
		{"Nick's sensor", "sensor.nick_s_eight_sleep_side_bed_state_type"},
		{"Caroline's sensor", "sensor.caroline_s_eight_sleep_side_bed_state_type"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {

			now := time.Date(2024, 1, 15, 6, 30, 0, 0, time.UTC)
			manager, _, stateManager, _ := setupTest(t, now)

			// Ensure conditions are met
			stateManager.SetBool("isAnyoneHome", true)
			stateManager.SetBool("isMasterAsleep", true)
			stateManager.SetString("musicPlaybackType", "sleep")
			stateManager.SetBool("isFadeOutInProgress", false)

			// Simulate alarm state change
			oldState := &ha.State{State: "off"}
			newState := &ha.State{State: "alarm"}
			manager.handleEightSleepAlarm(tc.entityID, oldState, newState)

			// Verify that begin_wake was triggered
			fadeOut, _ := stateManager.GetBool("isFadeOutInProgress")
			if !fadeOut {
				t.Errorf("%s should trigger begin_wake", tc.name)
			}
		})
	}
}

func TestEightSleepAlarm_IgnoresNilNewState(t *testing.T) {
	t.Parallel()
	now := time.Date(2024, 1, 15, 6, 30, 0, 0, time.UTC)
	manager, _, stateManager, _ := setupTest(t, now)

	// Ensure conditions are met
	stateManager.SetBool("isAnyoneHome", true)
	stateManager.SetBool("isMasterAsleep", true)
	stateManager.SetString("musicPlaybackType", "sleep")
	stateManager.SetBool("isFadeOutInProgress", false)

	// Call with nil newState - should be a no-op
	oldState := &ha.State{State: "off"}
	manager.handleEightSleepAlarm("sensor.nick_s_eight_sleep_side_bed_state_type", oldState, nil)

	// Verify that nothing was triggered
	fadeOut, _ := stateManager.GetBool("isFadeOutInProgress")
	if fadeOut {
		t.Error("Nil newState should be ignored and not trigger begin_wake")
	}
}

func TestEightSleepAlarm_RespectsConditions(t *testing.T) {
	t.Parallel(
	// Test that the Eight Sleep alarm respects begin_wake conditions
	)

	testCases := []struct {
		name           string
		isAnyoneHome   bool
		isMasterAsleep bool
		musicType      string
		shouldTrigger  bool
	}{
		{"all conditions met", true, true, "sleep", true},
		{"no one home", false, true, "sleep", false},
		{"master not asleep", true, false, "sleep", false},
		{"not playing sleep music", true, true, "day", false},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {

			now := time.Date(2024, 1, 15, 6, 30, 0, 0, time.UTC)
			manager, _, stateManager, _ := setupTest(t, now)

			// Set conditions
			stateManager.SetBool("isAnyoneHome", tc.isAnyoneHome)
			stateManager.SetBool("isMasterAsleep", tc.isMasterAsleep)
			stateManager.SetString("musicPlaybackType", tc.musicType)
			stateManager.SetBool("isFadeOutInProgress", false)

			// Simulate alarm
			oldState := &ha.State{State: "off"}
			newState := &ha.State{State: "alarm"}
			manager.handleEightSleepAlarm("sensor.nick_s_eight_sleep_side_bed_state_type", oldState, newState)

			// Verify result
			fadeOut, _ := stateManager.GetBool("isFadeOutInProgress")
			if fadeOut != tc.shouldTrigger {
				if tc.shouldTrigger {
					t.Errorf("Expected begin_wake to trigger for %s", tc.name)
				} else {
					t.Errorf("Expected begin_wake NOT to trigger for %s", tc.name)
				}
			}
		})
	}
}

func TestEightSleepAlarm_NewDayResetsDeduplication(t *testing.T) {
	t.Parallel(
	// Test that deduplication is reset on a new day
	)

	yesterday := time.Date(2024, 1, 14, 22, 0, 0, 0, time.UTC)
	today := time.Date(2024, 1, 15, 6, 30, 0, 0, time.UTC)

	manager, _, stateManager, _ := setupTest(t, yesterday)

	// Ensure conditions are met
	stateManager.SetBool("isAnyoneHome", true)
	stateManager.SetBool("isMasterAsleep", true)
	stateManager.SetString("musicPlaybackType", "sleep")
	stateManager.SetBool("isFadeOutInProgress", false)

	// Trigger alarm yesterday
	oldState := &ha.State{State: "off"}
	newState := &ha.State{State: "alarm"}
	manager.handleEightSleepAlarm("sensor.nick_s_eight_sleep_side_bed_state_type", oldState, newState)

	// Verify it was marked as triggered
	if _, triggered := manager.triggeredToday["begin_wake"]; !triggered {
		t.Fatal("begin_wake should be marked as triggered")
	}

	// Reset isFadeOutInProgress and update time provider to today
	stateManager.SetBool("isFadeOutInProgress", false)
	manager.timeProvider = plugin.FixedTimeProvider{FixedTime: today}

	// Trigger alarm today - should work because it's a new day
	manager.handleEightSleepAlarm("sensor.nick_s_eight_sleep_side_bed_state_type", oldState, newState)

	// Verify that isFadeOutInProgress was set (new day, not deduplicated)
	fadeOut, _ := stateManager.GetBool("isFadeOutInProgress")
	if !fadeOut {
		t.Error("Alarm on a new day should trigger begin_wake (not deduplicated from yesterday)")
	}
}

func TestStart_SubscribesToEightSleepSensors(t *testing.T) {
	t.Parallel()
	now := time.Date(2024, 1, 15, 8, 0, 0, 0, time.UTC)
	manager, mockHA, _, _ := setupTest(t, now)

	// Start manager
	if err := manager.Start(); err != nil {
		t.Fatalf("Failed to start manager: %v", err)
	}
	defer manager.Stop()

	// Check that HA subscriptions include Eight Sleep sensors
	// The manager should have 3 HA subscriptions:
	// 1. light.primary_suite
	// 2. sensor.nick_s_eight_sleep_side_bed_state_type
	// 3. sensor.caroline_s_eight_sleep_side_bed_state_type
	if len(manager.haSubscriptions) != 3 {
		t.Errorf("Expected 3 HA subscriptions, got %d", len(manager.haSubscriptions))
	}

	// Verify subscriptions were made through the mock client
	subscriptions := mockHA.GetSubscribedEntities()
	foundNick := false
	foundCaroline := false
	for _, entity := range subscriptions {
		if entity == "sensor.nick_s_eight_sleep_side_bed_state_type" {
			foundNick = true
		}
		if entity == "sensor.caroline_s_eight_sleep_side_bed_state_type" {
			foundCaroline = true
		}
	}

	if !foundNick {
		t.Error("Expected subscription to Nick's Eight Sleep sensor")
	}
	if !foundCaroline {
		t.Error("Expected subscription to Caroline's Eight Sleep sensor")
	}
}

// Eight Sleep Availability Tests

func TestIsEightSleepUnavailable_SensorCombinations(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name              string
		nickState         string // empty = sensor not set (error)
		carolineState     string // empty = sensor not set (error)
		expectUnavailable bool
	}{
		{"Both available", "awake", "light", false},
		{"Only Nick available", "deep", "unavailable", false},
		{"Only Caroline available", "unavailable", "rem", false},
		{"Both unavailable", "unavailable", "unavailable", true},
		{"Both not found", "", "", true},
		{"Nick error, Caroline available", "", "awake", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			now := time.Date(2024, 1, 15, 8, 0, 0, 0, time.UTC)
			manager, mockHA, _, _ := setupTest(t, now)

			if tt.nickState != "" {
				mockHA.SetState("sensor.nick_s_eight_sleep_side_sleep_stage", tt.nickState, nil)
			}
			if tt.carolineState != "" {
				mockHA.SetState("sensor.caroline_s_eight_sleep_side_sleep_stage", tt.carolineState, nil)
			}

			result := manager.isEightSleepUnavailable()
			if result != tt.expectUnavailable {
				t.Errorf("isEightSleepUnavailable() = %v, want %v", result, tt.expectUnavailable)
			}
		})
	}
}

// Backup Wake Trigger Tests

func TestBackupWake_TriggersWhenEightSleepUnavailable(t *testing.T) {
	t.Parallel(
	// Set time to 9:00 AM on a Monday (begin_backup_wake is 08:50 for Monday)
	// Jan 15, 2024 is a Monday
	)

	now := time.Date(2024, 1, 15, 9, 0, 0, 0, time.UTC)
	manager, mockHA, stateManager, configLoader := setupTest(t, now)

	// Load schedule config
	if err := configLoader.LoadScheduleConfig(); err != nil {
		t.Skipf("Skipping test: schedule config not available: %v", err)
	}

	// Set both Eight Sleep sensors to unavailable
	mockHA.SetState("sensor.nick_s_eight_sleep_side_sleep_stage", "unavailable", nil)
	mockHA.SetState("sensor.caroline_s_eight_sleep_side_sleep_stage", "unavailable", nil)

	// Ensure all begin_wake conditions are met
	stateManager.SetBool("isAnyoneHome", true)
	stateManager.SetBool("isMasterAsleep", true)
	stateManager.SetString("musicPlaybackType", "sleep")
	stateManager.SetBool("isFadeOutInProgress", false)

	// Trigger time-based checks
	manager.checkTimeTriggers()

	// Verify begin_wake was triggered
	if _, triggered := manager.triggeredToday["begin_wake"]; !triggered {
		t.Error("begin_wake should be triggered when Eight Sleep is unavailable and time is in backup wake window")
	}

	// Verify fade out started
	fadeOut, _ := stateManager.GetBool("isFadeOutInProgress")
	if !fadeOut {
		t.Error("isFadeOutInProgress should be set to true after backup wake triggers")
	}
}

func TestBackupWake_DoesNotTriggerWhenEightSleepAvailable(t *testing.T) {
	t.Parallel(
	// Set time to 9:00 AM on a Monday (begin_backup_wake is 08:50 for Monday)
	)

	now := time.Date(2024, 1, 15, 9, 0, 0, 0, time.UTC)
	manager, mockHA, stateManager, configLoader := setupTest(t, now)

	// Load schedule config
	if err := configLoader.LoadScheduleConfig(); err != nil {
		t.Skipf("Skipping test: schedule config not available: %v", err)
	}

	// Set Eight Sleep sensors to available
	mockHA.SetState("sensor.nick_s_eight_sleep_side_sleep_stage", "awake", nil)
	mockHA.SetState("sensor.caroline_s_eight_sleep_side_sleep_stage", "light", nil)

	// Ensure all begin_wake conditions are met
	stateManager.SetBool("isAnyoneHome", true)
	stateManager.SetBool("isMasterAsleep", true)
	stateManager.SetString("musicPlaybackType", "sleep")
	stateManager.SetBool("isFadeOutInProgress", false)

	// Trigger time-based checks
	manager.checkTimeTriggers()

	// Verify begin_wake was NOT triggered (Eight Sleep should handle it via alarm)
	if _, triggered := manager.triggeredToday["begin_wake"]; triggered {
		t.Error("begin_wake should NOT be triggered via backup when Eight Sleep is available")
	}
}

func TestBackupWake_DoesNotTriggerOutsideWindow(t *testing.T) {
	t.Parallel(
	// Set time to 7:00 AM - well before the backup wake window (08:50)
	)

	now := time.Date(2024, 1, 15, 7, 0, 0, 0, time.UTC)
	manager, mockHA, stateManager, configLoader := setupTest(t, now)

	// Load schedule config
	if err := configLoader.LoadScheduleConfig(); err != nil {
		t.Skipf("Skipping test: schedule config not available: %v", err)
	}

	// Set both Eight Sleep sensors to unavailable
	mockHA.SetState("sensor.nick_s_eight_sleep_side_sleep_stage", "unavailable", nil)
	mockHA.SetState("sensor.caroline_s_eight_sleep_side_sleep_stage", "unavailable", nil)

	// Ensure all begin_wake conditions are met
	stateManager.SetBool("isAnyoneHome", true)
	stateManager.SetBool("isMasterAsleep", true)
	stateManager.SetString("musicPlaybackType", "sleep")
	stateManager.SetBool("isFadeOutInProgress", false)

	// Trigger time-based checks
	manager.checkTimeTriggers()

	// Verify begin_wake was NOT triggered (too early)
	if _, triggered := manager.triggeredToday["begin_wake"]; triggered {
		t.Error("begin_wake should NOT be triggered before the backup wake window")
	}
}

func TestBackupWake_UpdatesShadowState(t *testing.T) {
	t.Parallel()
	now := time.Date(2024, 1, 15, 9, 0, 0, 0, time.UTC)
	manager, mockHA, _, configLoader := setupTest(t, now)

	// Load schedule config
	if err := configLoader.LoadScheduleConfig(); err != nil {
		t.Skipf("Skipping test: schedule config not available: %v", err)
	}

	// Set both Eight Sleep sensors to unavailable
	mockHA.SetState("sensor.nick_s_eight_sleep_side_sleep_stage", "unavailable", nil)
	mockHA.SetState("sensor.caroline_s_eight_sleep_side_sleep_stage", "unavailable", nil)

	// Trigger time-based checks to update shadow state
	manager.checkTimeTriggers()

	// Get shadow state and verify availability fields
	shadowState := manager.GetShadowState()

	if shadowState.Outputs.EightSleepAvailable {
		t.Error("EightSleepAvailable should be false when sensors are unavailable")
	}

	if !shadowState.Outputs.BackupWakeEnabled {
		t.Error("BackupWakeEnabled should be true when Eight Sleep is unavailable")
	}

	if shadowState.Outputs.LastAvailabilityCheck.IsZero() {
		t.Error("LastAvailabilityCheck should be set after checkTimeTriggers")
	}
}

func TestBackupWake_ShadowStateShowsAvailableWhenSensorsWork(t *testing.T) {
	t.Parallel()
	now := time.Date(2024, 1, 15, 9, 0, 0, 0, time.UTC)
	manager, mockHA, _, configLoader := setupTest(t, now)

	// Load schedule config
	if err := configLoader.LoadScheduleConfig(); err != nil {
		t.Skipf("Skipping test: schedule config not available: %v", err)
	}

	// Set Eight Sleep sensors to available
	mockHA.SetState("sensor.nick_s_eight_sleep_side_sleep_stage", "deep", nil)
	mockHA.SetState("sensor.caroline_s_eight_sleep_side_sleep_stage", "awake", nil)

	// Trigger time-based checks to update shadow state
	manager.checkTimeTriggers()

	// Get shadow state and verify availability fields
	shadowState := manager.GetShadowState()

	if !shadowState.Outputs.EightSleepAvailable {
		t.Error("EightSleepAvailable should be true when sensors are available")
	}

	if shadowState.Outputs.BackupWakeEnabled {
		t.Error("BackupWakeEnabled should be false when Eight Sleep is available")
	}
}

// TestCancelWake_ForcesMusicRestartWhenAlreadySleep tests the bug fix where
// cancelling a wake sequence when musicPlaybackType is already "sleep" should
// still force a music restart. This scenario happens when:
//  1. Sleep music is playing (musicPlaybackType = "sleep")
//  2. Wake sequence starts (fade-out begins, lights turn on)
//  3. User turns off lights to cancel wake BEFORE wake music starts
//  4. At this point musicPlaybackType is still "sleep", so setting it to "sleep"
//     again would normally be a no-op. The fix clears it first to force a restart.
//
// TestCancelWake_IgnoresTransientLightOffDuringGracePeriod is a regression test for
// the 2026-02-25 wake sequence failure where light.primary_suite (a group entity)
// emitted a transient "off" event ~243ms after a turn_on command was sent, causing
// the wake sequence to be incorrectly cancelled and sleep music to restart.
func TestCancelWake_IgnoresTransientLightOffDuringGracePeriod(t *testing.T) {
	t.Parallel()
	now := time.Date(2024, 1, 15, 7, 30, 0, 0, time.UTC)
	manager, _, stateManager, _ := setupTest(t, now)

	// GIVEN: Wake sequence is active (lights about to turn on)
	stateManager.SetBool("isWakeSequenceActive", true)
	stateManager.SetString("musicPlaybackType", "morning")

	// Simulate turnOnMasterBedroomLights() recording its timestamp
	manager.lightTurnOnNano.Store(time.Now().UnixNano())

	// WHEN: A transient "off" event arrives within the grace period (~243ms in production)
	manager.handleBedroomLightsOff("off")

	// THEN: Wake sequence should NOT be cancelled
	isActive, _ := stateManager.GetBool("isWakeSequenceActive")
	if !isActive {
		t.Error("Expected isWakeSequenceActive to still be true - transient off event should be ignored during grace period")
	}

	musicType, _ := stateManager.GetString("musicPlaybackType")
	if musicType != "morning" {
		t.Errorf("Expected musicPlaybackType to still be 'morning', got %s - transient off event should not revert to sleep", musicType)
	}
}

// TestCancelWake_AllowsGenuineLightOffAfterGracePeriod verifies that a genuine
// user light-off event after the grace period still correctly cancels the wake.
func TestCancelWake_AllowsGenuineLightOffAfterGracePeriod(t *testing.T) {
	t.Parallel()
	now := time.Date(2024, 1, 15, 7, 30, 0, 0, time.UTC)
	manager, _, stateManager, _ := setupTest(t, now)

	// GIVEN: Wake sequence is active and lights were turned on a while ago
	stateManager.SetBool("isWakeSequenceActive", true)
	stateManager.SetString("musicPlaybackType", "morning")

	// Simulate turnOnMasterBedroomLights() but 30 seconds ago (well past grace period)
	manager.lightTurnOnNano.Store(time.Now().Add(-30 * time.Second).UnixNano())

	// WHEN: User turns off bedroom lights (genuine cancellation)
	manager.handleBedroomLightsOff("off")

	// THEN: Wake sequence should be cancelled
	isActive, _ := stateManager.GetBool("isWakeSequenceActive")
	if isActive {
		t.Error("Expected isWakeSequenceActive to be false - genuine light off after grace period should cancel wake")
	}

	musicType, _ := stateManager.GetString("musicPlaybackType")
	if musicType != "" {
		t.Errorf("Expected musicPlaybackType to be '' (cleared) after cancel, got %s", musicType)
	}
}

// TestCancelWake_AllowsCancelWhenNoTurnOnCommandSent verifies that cancel-wake
// still works when no turn_on command was ever sent (lightTurnOnNano is zero).
func TestCancelWake_AllowsCancelWhenNoTurnOnCommandSent(t *testing.T) {
	t.Parallel()
	now := time.Date(2024, 1, 15, 7, 30, 0, 0, time.UTC)
	manager, _, stateManager, _ := setupTest(t, now)

	// GIVEN: Wake sequence is active but no light turn-on was sent (e.g., wakeup music phase)
	stateManager.SetBool("isWakeSequenceActive", true)
	stateManager.SetString("musicPlaybackType", "wakeup")
	// lightTurnOnNano is zero (never stored)

	// WHEN: User turns off bedroom lights
	manager.handleBedroomLightsOff("off")

	// THEN: Wake should be cancelled (zero timestamp means no grace period)
	isActive, _ := stateManager.GetBool("isWakeSequenceActive")
	if isActive {
		t.Error("Expected isWakeSequenceActive to be false - cancel should work when no turn-on was sent")
	}
}

func TestCancelWake_ClearsMusicPlaybackTypeWhenAlreadySleep(t *testing.T) {
	t.Parallel()
	now := time.Date(2024, 1, 15, 7, 30, 0, 0, time.UTC)
	manager, _, stateManager, _ := setupTest(t, now)

	// Track state changes to verify the clear behavior
	var stateChanges []string
	stateManager.Subscribe("musicPlaybackType", func(key string, oldValue, newValue interface{}) {
		stateChanges = append(stateChanges, newValue.(string))
	})

	// Scenario: Wake sequence is active but musicPlaybackType is still "sleep"
	// This happens when user cancels wake before the 25-minute light fade completes
	stateManager.SetString("musicPlaybackType", "sleep")
	stateManager.SetBool("isWakeSequenceActive", true)

	// Simulate lights were turned on well past the grace period
	manager.lightTurnOnNano.Store(time.Now().Add(-30 * time.Second).UnixNano())

	// Clear the state changes from setup
	stateChanges = nil

	// User turns off bedroom lights to cancel wake
	manager.handleBedroomLightsOff("off")

	// Verify the cancel_wake action was recorded
	shadowState := manager.GetShadowState()
	if shadowState.Outputs.LastActionType != "cancel_wake" {
		t.Errorf("Expected LastActionType to be 'cancel_wake', got %s", shadowState.Outputs.LastActionType)
	}

	// Verify isWakeSequenceActive was cleared
	isActive, _ := stateManager.GetBool("isWakeSequenceActive")
	if isActive {
		t.Error("Expected isWakeSequenceActive to be false after cancel")
	}

	// KEY TEST: musicPlaybackType should be cleared to "" (not set to "sleep")
	// Zone-based resolution takes over: sleep zone for bedroom, morning zone
	// for common areas via wake latch.
	if len(stateChanges) < 1 {
		t.Errorf("Expected at least 1 musicPlaybackType state change (clear to ''), got %d: %v",
			len(stateChanges), stateChanges)
	}

	// Verify the final state is "" (cleared)
	musicType, _ := stateManager.GetString("musicPlaybackType")
	if musicType != "" {
		t.Errorf("Expected musicPlaybackType to be '' (cleared), got %s", musicType)
	}
}

func TestHandleMasterAsleepChange_TurnsOffEightSleepOnWake(t *testing.T) {
	t.Parallel()
	now := time.Date(2024, 1, 15, 7, 30, 0, 0, time.UTC)
	manager, mockHA, stateManager, _ := setupTest(t, now)

	stateManager.SetBool("isMasterAsleep", true)
	snapshot := mockHA.ServiceCallCount()

	manager.handleMasterAsleepChange("isMasterAsleep", true, false)
	manager.bedOffWG.Wait()

	calls := mockHA.GetServiceCallsSince(snapshot)

	// Find climate turn_off calls
	var climateCalls []ha.ServiceCall
	for _, c := range calls {
		if c.Domain == "climate" && c.Service == "turn_off" {
			climateCalls = append(climateCalls, c)
		}
	}

	if len(climateCalls) != 2 {
		t.Fatalf("Expected 2 climate.turn_off calls, got %d", len(climateCalls))
	}

	entities := map[string]bool{}
	for _, c := range climateCalls {
		if id, ok := c.Data["entity_id"].(string); ok {
			entities[id] = true
		}
	}
	if !entities["climate.nick_s_eight_sleep_side_climate"] {
		t.Error("Expected climate.turn_off for nick_s_eight_sleep_side_climate")
	}
	if !entities["climate.caroline_s_eight_sleep_side_climate"] {
		t.Error("Expected climate.turn_off for caroline_s_eight_sleep_side_climate")
	}
}

func TestHandleMasterAsleepChange_NoEightSleepTurnOffInReadOnly(t *testing.T) {
	t.Parallel()
	now := time.Date(2024, 1, 15, 7, 30, 0, 0, time.UTC)
	env := testutil.NewEnv(t)
	configLoader := config.NewLoader("../../../configs", env.Logger)
	timeProvider := plugin.FixedTimeProvider{FixedTime: now}
	manager := NewManager(context.Background(), env.MockHA, env.StateMgr, configLoader, env.Logger, true, timeProvider, nil)

	env.StateMgr.SetBool("isMasterAsleep", true)
	snapshot := env.MockHA.ServiceCallCount()

	manager.handleMasterAsleepChange("isMasterAsleep", true, false)
	manager.bedOffWG.Wait()

	calls := env.MockHA.GetServiceCallsSince(snapshot)
	for _, c := range calls {
		if c.Domain == "climate" {
			t.Errorf("Unexpected climate service call in read-only mode: %s.%s", c.Domain, c.Service)
		}
	}
}

func TestHandleMasterAsleepChange_NoEightSleepTurnOffWhenFallingAsleep(t *testing.T) {
	t.Parallel()
	now := time.Date(2024, 1, 15, 22, 0, 0, 0, time.UTC)
	manager, mockHA, stateManager, _ := setupTest(t, now)

	stateManager.SetBool("isMasterAsleep", false)
	snapshot := mockHA.ServiceCallCount()

	// isMasterAsleep becomes true (person going to sleep) — no climate turn_off expected
	manager.handleMasterAsleepChange("isMasterAsleep", false, true)
	manager.bedOffWG.Wait()

	calls := mockHA.GetServiceCallsSince(snapshot)
	for _, c := range calls {
		if c.Domain == "climate" {
			t.Errorf("Unexpected climate service call when going to sleep: %s.%s", c.Domain, c.Service)
		}
	}
}

// A failed call for one bed side must not stop the call for the other side.
func TestHandleMasterAsleepChange_EightSleepTurnOffContinuesAfterError(t *testing.T) {
	t.Parallel()
	now := time.Date(2024, 1, 15, 7, 30, 0, 0, time.UTC)
	manager, mockHA, _, _ := setupTest(t, now)
	mockHA.SetServiceFailCount("climate", "turn_off", 1, errors.New("bed service unavailable"))
	snapshot := mockHA.ServiceCallCount()

	manager.handleMasterAsleepChange("isMasterAsleep", true, false)
	manager.bedOffWG.Wait()

	var entities []interface{}
	for _, c := range mockHA.GetServiceCallsSince(snapshot) {
		if c.Domain == "climate" && c.Service == "turn_off" {
			entities = append(entities, c.Data["entity_id"])
		}
	}
	// The mock records only successful calls, so only the second side appears.
	if len(entities) != 1 || entities[0] != bedClimateEntities[1] {
		t.Errorf("Expected a turn-off for %s after the first side failed, got %v", bedClimateEntities[1], entities)
	}
}
