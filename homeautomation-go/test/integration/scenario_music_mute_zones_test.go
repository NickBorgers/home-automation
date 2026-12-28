package integration

import (
	"context"
	"testing"
	"time"

	"homeautomation/internal/plugins/music"
	"homeautomation/internal/testlogger"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// Two zones that play at the same time. Each has one speaker that must be muted while the TV plays.
// The speaker names are made-up examples.
const twoZoneMuteMusicConfig = `
zones:
  - name: "sleep"
    priority: 100
    trigger:
      - variable: isMasterAsleep
        value: true
  - name: "morning"
    priority: 40
    trigger:
      - variable: dayPhase
        value: morning

music:
  sleep:
    participants:
      - player_name: "Sleep Lead"
        base_volume: 9
        leave_muted_if: []
      - player_name: "Sleep Follower"
        base_volume: 9
        leave_muted_if:
          - variable: isTVPlaying
            value: true
    playback_options:
      - uri: "http://example.com/sleep.mp3"
        media_type: music
        volume_multiplier: 1.0
  morning:
    participants:
      - player_name: "Morning Lead"
        base_volume: 9
        leave_muted_if: []
      - player_name: "Morning Follower"
        base_volume: 9
        leave_muted_if:
          - variable: isTVPlaying
            value: true
    playback_options:
      - uri: "http://example.com/morning.mp3"
        media_type: music
        volume_multiplier: 1.0
`

// TestScenario_MuteChangeReachesEveryActiveZone covers the story "When the TV starts or stops, every
// speaker that must be quiet during TV reacts, whichever zone it plays in."
//
// INVARIANT: a mute condition change applies to every active zone, not only the zone that started last.
func TestScenario_MuteChangeReachesEveryActiveZone(t *testing.T) {
	t.Parallel()
	server, client, stateManager, cleanup := setupTest(t)
	defer cleanup()

	var config music.MusicConfig
	require.NoError(t, yaml.Unmarshal([]byte(twoZoneMuteMusicConfig), &config))
	for _, name := range []string{"sleep_lead", "sleep_follower", "morning_lead", "morning_follower"} {
		server.SetState("media_player."+name, "idle", map[string]interface{}{"volume_level": 0.09})
	}

	t.Log("GIVEN: the TV plays, and two zones play music with one muted speaker each")
	server.SetState("input_boolean.tv_playing", "on", nil)
	server.SetState("input_text.day_phase", "morning", nil)
	server.SetState("input_boolean.master_asleep", "on", nil)
	waitForBoolState(t, stateManager, "isTVPlaying", true)
	waitForStringState(t, stateManager, "dayPhase", "morning")
	waitForBoolState(t, stateManager, "isMasterAsleep", true)
	start := server.ServiceCallCount()

	musicManager := music.NewManager(
		context.Background(), client, stateManager, &config, testlogger.New(), false, nil, nil)
	musicManager.SetSleepFunc(func(time.Duration) {})
	require.NoError(t, musicManager.Start())
	defer musicManager.Stop()

	mutedSince := func(since int, entityID string, muted bool) bool {
		for _, call := range server.GetServiceCallsSince(since) {
			if call.Service == "volume_mute" && call.ServiceData["entity_id"] == entityID &&
				call.ServiceData["is_volume_muted"] == muted {
				return true
			}
		}
		return false
	}
	joinedSince := func(since int, entityID string) bool {
		for _, call := range callsTouching(server.GetServiceCallsSince(since), entityID) {
			if call.Service == "join" {
				return true
			}
		}
		return false
	}
	followers := []string{"media_player.sleep_follower", "media_player.morning_follower"}

	waitForCondition(t, func() bool { return len(musicManager.GetActiveZones()) == 2 }, "both zones should be active")
	for _, follower := range followers {
		waitForCondition(t, func() bool {
			return joinedSince(start, follower) && mutedSince(start, follower, true)
		}, "%s should join its zone muted", follower)
	}
	waitForServiceCallQuiescenceSince(t, server, start, 200*time.Millisecond)

	for _, step := range []struct {
		tv    string
		muted bool
	}{{"off", false}, {"on", true}} {
		t.Logf("WHEN: the TV turns %s", step.tv)
		snapshot := server.ServiceCallCount()
		server.SetState("input_boolean.tv_playing", step.tv, nil)
		waitForBoolState(t, stateManager, "isTVPlaying", step.muted)

		t.Logf("THEN: the speaker in each active zone gets muted=%v", step.muted)
		for _, follower := range followers {
			waitForCondition(t, func() bool { return mutedSince(snapshot, follower, step.muted) },
				"%s should get muted=%v", follower, step.muted)
		}
	}
}
