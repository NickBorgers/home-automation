package integration

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"homeautomation/internal/clock"
	"homeautomation/internal/config"
	"homeautomation/internal/ha"
	"homeautomation/internal/plugins/music"
	"homeautomation/internal/plugins/sleephygiene"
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
      - variable: isWakeSequenceActive
        value: false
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
        media_type: music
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

func startCurrentlyPlayingMusic(
	t *testing.T, client ha.HAClient, stateManager *state.Manager, soco *fakeSoCoServer,
) *music.Manager {
	t.Helper()
	var config music.MusicConfig
	require.NoError(t, yaml.Unmarshal([]byte(currentlyPlayingMusicConfig), &config))
	logger := testlogger.New()
	manager := music.NewManager(context.Background(), client, stateManager, &config, logger, false, nil, nil)
	if soco != nil {
		server := httptest.NewServer(soco)
		t.Cleanup(server.Close)
		manager.SetSoCoClient(music.NewSoCoClient(server.URL, logger, false))
	}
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
	t.Cleanup(cleanup)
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
	soco := newFakeSoCoServer()
	manager := startCurrentlyPlayingMusic(t, client, stateManager, soco)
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
	waitForCondition(t, func() bool {
		return soco.isPlaying("Evening Lead", "https://tidal.com/browse/playlist/example-first#track-1")
	}, "the expected Tidal sharelink must load and its queue must play")
	require.Equal(t, 1, soco.callCount("Evening Lead", "sharelink"))
	require.Equal(t, 1, soco.callCount("Evening Lead", "play_from_queue"))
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

func TestScenario_CurrentlyPlayingKeepsSleepThroughWakeFade(t *testing.T) {
	t.Parallel()
	server, client, stateManager, cleanup := setupTest(t)
	t.Cleanup(cleanup)

	t.Log("GIVEN: the sleep playlist is already recorded")
	const (
		playing = "sleep: example-rain"
		alarm   = "sensor.nick_s_eight_sleep_side_bed_state_type"
	)
	server.SetState(currentlyPlayingEntity, "", map[string]interface{}{"max": 200.0})
	server.SetState("input_text.day_phase", "day", nil)
	server.SetState("input_boolean.anyone_home", "on", nil)
	server.SetState("input_boolean.master_asleep", "on", nil)
	server.SetState("input_boolean.wake_sequence_active", "off", nil)
	server.SetState("input_boolean.fade_out_in_progress", "off", nil)
	server.SetState(alarm, "none", nil)
	require.NoError(t, stateManager.SyncFromHA())
	manager := startCurrentlyPlayingMusic(t, client, stateManager, nil)
	manager.SetDebounceDelay(250 * time.Millisecond)
	waitForServerState(t, server, currentlyPlayingEntity, playing)

	ctx, cancel := context.WithCancel(context.Background())
	logger := testlogger.New()
	wakeClock := clock.NewMockClock(time.Date(2026, 1, 1, 8, 0, 0, 0, time.UTC))
	sleep := sleephygiene.NewManager(ctx, client, stateManager, config.NewLoader(t.TempDir(), logger),
		logger, false, wakeClock, time.UTC)
	speakers := newPerSpeakerVolumeClient(map[string]int{"Primary Bed": 2, "Primary Bath": 3})
	sleep.SetSpeakerClient(speakers)
	sleep.SetSleepFadeSilentCallback(manager.SleepFadeSilent)
	waiting := make(chan time.Duration, 5)
	sleep.SetSleepFunc(func(delay time.Duration) {
		timer := wakeClock.After(delay)
		waiting <- delay
		select {
		case <-timer:
		case <-ctx.Done():
		}
	})
	t.Cleanup(cancel)
	require.NoError(t, sleep.Start())
	t.Cleanup(sleep.Stop)
	awaitWait := func() time.Duration {
		t.Helper()
		select {
		case delay := <-waiting:
			return delay
		case <-time.After(stateWaitTimeout):
			t.Fatal("speaker did not enter its next fade wait")
			return 0
		}
	}
	snapshot := server.ServiceCallCount()

	t.Log("WHEN: scheduled wake begins and Sleep Hygiene takes over the fade")
	server.SetState(alarm, "alarm", nil)
	require.ElementsMatch(t, []time.Duration{58 * time.Second, 59 * time.Second},
		[]time.Duration{awaitWait(), awaitWait()})
	waitForCondition(t, func() bool {
		return len(manager.GetActiveZones()) == 0
	}, "Music must release the sleep zone during the fade")
	waitForServiceCallQuiescenceSince(t, server, snapshot, 200*time.Millisecond)

	t.Log("THEN: the helper keeps the sleep entry after handoff")
	assert.Equal(t, playing, server.GetState(currentlyPlayingEntity).State)
	wakeClock.Advance(58 * time.Second)
	require.Equal(t, 59*time.Second, awaitWait())
	wakeClock.Advance(time.Second)
	require.Equal(t, time.Minute, awaitWait())
	require.Equal(t, []int{1, 0}, speakers.Levels("Primary Bed"))
	require.Equal(t, []int{2, 1}, speakers.Levels("Primary Bath"))
	t.Log("THEN: the helper keeps the entry while one speaker is still audible")
	assert.Equal(t, playing, server.GetState(currentlyPlayingEntity).State)
	assert.Empty(t, currentlyPlayingWrites(server, snapshot))

	wakeClock.Advance(58 * time.Second)
	require.Equal(t, time.Minute, awaitWait())
	require.Equal(t, []int{2, 1, 0}, speakers.Levels("Primary Bath"))
	t.Log("THEN: the last speaker reaching zero clears history before the final wait ends")
	waitForServerState(t, server, currentlyPlayingEntity, "none", "history must clear before the final fade wait")
	waitForServerState(t, server, "input_boolean.fade_out_in_progress", "on")
	wakeClock.Advance(time.Minute)
	waitForServerState(t, server, "input_boolean.fade_out_in_progress", "off")
	assert.Equal(t, []string{"none"}, currentlyPlayingWrites(server, snapshot))
}

func TestScenario_RestartKeepsCurrentlyPlayingHelper(t *testing.T) {
	t.Parallel()
	const (
		playing = "evening: tidal:example-second"
		second  = "https://tidal.com/browse/playlist/example-second"
	)
	for _, test := range []struct {
		name, stored, playlist string
		writes                 []string
	}{
		{name: "known playlist", stored: playing, playlist: second, writes: []string{}},
		{name: "empty helper", writes: []string{"evening: unknown"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			server, client, stateManager, cleanup := setupTest(t)
			t.Cleanup(cleanup)

			t.Log("GIVEN: the evening zone plays its second Tidal playlist, and Sonos reports only a Tidal track")
			server.SetState(currentlyPlayingEntity, test.stored, map[string]interface{}{"max": 200.0})
			server.SetState("input_text.day_phase", "evening", nil)
			server.SetState("input_boolean.master_asleep", "off", nil)
			soco := newFakeSoCoServer()
			soco.playTidalQueue("Evening Lead", []string{second + "#track-1", second + "#track-2"}, 9)
			require.NoError(t, stateManager.SyncFromHA())
			snapshot := server.ServiceCallCount()

			t.Log("WHEN: the app restarts and adopts the music that plays")
			manager := startCurrentlyPlayingMusic(t, client, stateManager, soco)
			require.Len(t, manager.GetActiveZones(), 1)
			waitForServiceCallQuiescenceSince(t, server, snapshot, 200*time.Millisecond)

			t.Log("THEN: the queue keeps playing and the helper does not assert an unverified identity")
			assert.True(t, soco.isPlaying("Evening Lead", second+"#track-1"))
			for _, action := range []string{"clear_queue", "sharelink", "play_from_queue", "play"} {
				assert.Zero(t, soco.callCount("Evening Lead", action), action)
			}
			assert.Equal(t, test.writes, currentlyPlayingWrites(server, snapshot))
			assert.Equal(t, test.playlist, manager.GetActiveZones()[0].PlaylistURI)
		})
	}
}
