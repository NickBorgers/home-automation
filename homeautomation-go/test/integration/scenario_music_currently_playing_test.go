package integration

import (
	"context"
	"testing"
	"time"

	"homeautomation/internal/ha"
	"homeautomation/internal/plugins/music"
	"homeautomation/internal/state"
	"homeautomation/internal/testlogger"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// ============================================================================
// What plays, in Home Assistant history
//
// Story: "I look back in Home Assistant history and see which music played when."
//
// INVARIANTS:
// - The helper names every zone that plays, with its playlist, in a fixed order.
// - The helper says "none" when no zone plays, so that history shows when music stopped.
// - The helper changes only when what plays changes.
// - A restart that keeps the music playing does not change the helper.
// ============================================================================

const currentlyPlayingEntity = "input_text.currently_playing_music_uri"

// The zone, speaker and playlist names are made-up examples.
const currentlyPlayingMusicConfig = `
zones:
  - name: "sleep"
    priority: 100
    trigger:
      - variable: isMasterAsleep
        value: true
  - name: "evening"
    priority: 40
    trigger:
      - variable: dayPhase
        value: evening

music:
  sleep:
    participants:
      - player_name: "Sleep Lead"
        base_volume: 9
    playback_options:
      - uri: "http://example.com/playlists/example-rain.m3u"
        media_type: playlist
        volume_multiplier: 1.0
  evening:
    participants:
      - player_name: "Evening Lead"
        base_volume: 9
    playback_options:
      - uri: "https://tidal.com/browse/playlist/example-first"
        media_type: tidal
        volume_multiplier: 1.0
      - uri: "https://tidal.com/browse/playlist/example-second"
        media_type: tidal
        volume_multiplier: 1.0
`

func startCurrentlyPlayingMusic(t *testing.T, client ha.HAClient, stateManager *state.Manager) *music.Manager {
	t.Helper()
	var config music.MusicConfig
	require.NoError(t, yaml.Unmarshal([]byte(currentlyPlayingMusicConfig), &config))
	manager := music.NewManager(context.Background(), client, stateManager, &config, testlogger.New(), false, nil, nil)
	manager.SetSleepFunc(func(time.Duration) {})
	require.NoError(t, manager.Start())
	t.Cleanup(manager.Stop)
	return manager
}

// currentlyPlayingWrites returns the values written to the helper since snapshot.
func currentlyPlayingWrites(server *MockHAServer, snapshot int) []string {
	values := []string{}
	for _, call := range server.GetServiceCallsSince(snapshot) {
		if call.Domain == "input_text" && call.ServiceData["entity_id"] == currentlyPlayingEntity {
			values = append(values, call.ServiceData["value"].(string))
		}
	}
	return values
}

func TestScenario_CurrentlyPlayingHelperShowsEveryZone(t *testing.T) {
	t.Parallel()
	server, client, stateManager, cleanup := setupTest(t)
	defer cleanup()
	server.SetState(currentlyPlayingEntity, "", map[string]interface{}{"max": 200.0})

	const (
		evening = "evening: tidal:example-first"
		sleep   = "sleep: example-rain"
		none    = "none"
	)

	t.Log("GIVEN: no music plays")
	server.SetState("input_text.day_phase", "day", nil)
	server.SetState("input_boolean.master_asleep", "off", nil)
	waitForStringState(t, stateManager, "dayPhase", "day")
	snapshot := server.ServiceCallCount()
	manager := startCurrentlyPlayingMusic(t, client, stateManager)
	t.Log("THEN: the empty helper settles to none")
	waitForServerState(t, server, currentlyPlayingEntity, none)

	t.Log("WHEN: zones are checked again and still none plays")
	server.SetState("input_text.day_phase", "morning", nil)
	waitForStringState(t, stateManager, "dayPhase", "morning")
	waitForProcessing(t, stateManager)

	t.Log("WHEN: the sleep zone starts its playlist")
	server.SetState("input_boolean.master_asleep", "on", nil)
	t.Log("THEN: the helper shows it")
	waitForServerState(t, server, currentlyPlayingEntity, sleep)

	t.Log("WHEN: the evening zone starts too")
	server.SetState("input_text.day_phase", "evening", nil)
	t.Log("THEN: the helper shows both zones in a fixed order, not in start order")
	waitForServerState(t, server, currentlyPlayingEntity, evening+"; "+sleep)
	assert.Equal(t, evening+"; "+sleep, manager.GetShadowState().Outputs.CurrentlyPlaying)

	t.Log("WHEN: the sleep zone stops")
	server.SetState("input_boolean.master_asleep", "off", nil)
	t.Log("THEN: only the evening zone remains")
	waitForServerState(t, server, currentlyPlayingEntity, evening)

	t.Log("WHEN: the last zone stops")
	server.SetState("input_text.day_phase", "day", nil)
	t.Log("THEN: the helper says none")
	waitForServerState(t, server, currentlyPlayingEntity, none)

	waitForServiceCallQuiescenceSince(t, server, snapshot, 200*time.Millisecond)
	assert.Equal(t, []string{none, sleep, evening + "; " + sleep, evening, none}, currentlyPlayingWrites(server, snapshot),
		"the helper must change only when what plays changes")
}

func TestScenario_RestartKeepsCurrentlyPlayingHelper(t *testing.T) {
	t.Parallel()
	server, client, stateManager, cleanup := setupTest(t)
	defer cleanup()

	t.Log("GIVEN: the evening zone plays its second Tidal playlist, and Sonos reports only a Tidal track")
	const playing = "evening: tidal:example-second"
	server.SetState(currentlyPlayingEntity, playing, map[string]interface{}{"max": 200.0})
	server.SetState("input_text.day_phase", "evening", nil)
	server.SetState("input_boolean.master_asleep", "off", nil)
	setLeadSpeaker(server, "media_player.evening_lead", "playing")
	require.NoError(t, stateManager.SyncFromHA())
	snapshot := server.ServiceCallCount()

	t.Log("WHEN: the app restarts and adopts the music that plays")
	manager := startCurrentlyPlayingMusic(t, client, stateManager)
	require.Len(t, manager.GetActiveZones(), 1)
	waitForServiceCallQuiescenceSince(t, server, snapshot, 200*time.Millisecond)

	t.Log("THEN: the helper still names the second playlist, with no write")
	assert.Empty(t, currentlyPlayingWrites(server, snapshot))
	assert.Equal(t, "https://tidal.com/browse/playlist/example-second", manager.GetActiveZones()[0].PlaylistURI)
}
