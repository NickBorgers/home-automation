package integration

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"homeautomation/internal/alert"
	"homeautomation/internal/plugins/music"
	"homeautomation/internal/plugins/statetracking"
	"homeautomation/internal/testlogger"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ============================================================================
// Early Wake With a Guest Asleep: the Soundbar stays muted
//
// User story:
//   "A guest is sleeping in. I get up and press the kitchen Pico, so the house
//    wakes up with me and morning music plays. The Soundbar stays muted, so
//    the music stays quiet for the guest."
//
// This test runs the shipped configs/music_config.yaml.
//
// INVARIANTS:
//   - While isGuestAsleep is true, the music plugin never unmutes the Soundbar.
//   - Early wake still starts morning music on the other speakers.
//   - With the hosts up and only the guest asleep, the house is awake: morning
//     music plays and the Soundbar stays muted.
//   - When the guest wakes (isGuestAsleep false), the Soundbar unmutes.
// ============================================================================

const soundbarEntity = "media_player.soundbar"

// muteCalls returns the volume_mute values sent to entityID since snapshot, in order.
func muteCalls(server *MockHAServer, snapshot int, entityID string) []bool {
	var out []bool
	for _, c := range server.GetServiceCallsSince(snapshot) {
		if c.Domain == "media_player" && c.Service == "volume_mute" && c.ServiceData["entity_id"] == entityID {
			muted, _ := c.ServiceData["is_volume_muted"].(bool)
			out = append(out, muted)
		}
	}
	return out
}

func TestScenario_EarlyWake_GuestAsleepKeepsSoundbarMuted(t *testing.T) {
	tests := []struct {
		name        string
		hostsAsleep bool
	}{
		{"partner still asleep", true},
		{"hosts up, only the guest asleep", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			server, client, manager, cleanup := setupTest(t)
			t.Cleanup(cleanup)
			logger := testlogger.New()
			require.NoError(t, manager.SetupComputedStateV2())
			t.Cleanup(manager.StopComputedState)

			tracking := statetracking.NewManager(context.Background(), client, manager, logger,
				false, nil, "", &alert.MockAlerter{})
			require.NoError(t, tracking.Start())
			t.Cleanup(tracking.Stop)

			config, err := music.LoadConfig(filepath.Join(repoConfigDir, "music_config.yaml"))
			require.NoError(t, err)
			for _, mode := range config.Music {
				for _, p := range mode.Participants {
					entity := "media_player." + strings.ToLower(strings.ReplaceAll(p.PlayerName, " ", "_"))
					server.SetState(entity, "idle", map[string]interface{}{"volume_level": 0.1})
				}
			}

			t.Log("GIVEN: early morning, guests staying, the guest asleep")
			server.SetState("input_boolean.nick_home", "on", nil)
			server.SetState("input_boolean.have_guests", "on", nil)
			server.SetState("input_boolean.guest_asleep", "on", nil)
			server.SetState("input_boolean.master_asleep", boolToOnOff(tt.hostsAsleep), nil)
			server.SetState("input_boolean.tv_playing", "off", nil)
			server.SetState("input_text.day_phase", "morning", nil)
			waitForBoolState(t, manager, "isGuestAsleep", true)
			waitForBoolState(t, manager, "isMasterAsleep", tt.hostsAsleep)
			// The house sleeps only when everyone is asleep.
			waitForBoolState(t, manager, "isAnyoneHomeAndAwake", !tt.hostsAsleep)

			snapshot := server.ServiceCallCount()
			musicManager := music.NewManager(context.Background(), client, manager, config, logger, false, nil, nil)
			musicManager.SetSleepFunc(func(time.Duration) {})
			musicManager.SetDebounceDelay(10 * time.Millisecond)
			require.NoError(t, musicManager.Start())
			t.Cleanup(musicManager.Stop)
			waitForProcessing(t, manager)

			if tt.hostsAsleep {
				t.Log("WHEN: someone presses the kitchen Pico and early wake starts")
				server.SetState("input_boolean.early_wake_active", "on", nil)
				waitForBoolState(t, manager, "isEarlyWakeActive", true)
				waitForBoolState(t, manager, "isAnyoneHomeAndAwake", true)
			} else {
				t.Log("WHEN: the hosts are up, so the house is already awake")
			}

			t.Log("THEN: morning music starts on the Kitchen, and the Soundbar is muted")
			require.Eventually(t, func() bool {
				return len(callsTouching(server.GetServiceCallsSince(snapshot), "media_player.kitchen")) > 0
			}, stateWaitTimeout, statePollInterval, "early wake must start morning music")
			require.Eventually(t, func() bool {
				return len(muteCalls(server, snapshot, soundbarEntity)) > 0
			}, stateWaitTimeout, statePollInterval, "the Soundbar must be muted")
			waitForProcessing(t, manager)
			waitForServiceCallQuiescenceSince(t, server, snapshot, 200*time.Millisecond)
			assert.NotContains(t, muteCalls(server, snapshot, soundbarEntity), false,
				"the Soundbar must never unmute while the guest is asleep")

			t.Log("WHEN: the guest wakes up")
			snapshot = server.ServiceCallCount()
			server.SetState("input_boolean.guest_asleep", "off", nil)

			t.Log("THEN: the Soundbar unmutes")
			require.Eventually(t, func() bool {
				return assert.ObjectsAreEqual([]bool{false}, muteCalls(server, snapshot, soundbarEntity))
			}, stateWaitTimeout, statePollInterval, "the Soundbar must unmute when the guest wakes")
		})
	}
}

func boolToOnOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}
