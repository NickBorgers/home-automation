package integration

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"homeautomation/internal/plugins/music"
	"homeautomation/internal/testlogger"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// manualSpotifyURI has the form Sonos reports for a Spotify Connect stream.
const manualSpotifyURI = "x-sonos-vli:RINCON_EXAMPLE:2,spotify:example-session"

// TestScenario_UserStory_ManualMusicSurvivesRestart covers music that a listener started before the
// app restarted.
//
// User story: "I put on my own playlist from my phone. The app restarts for a deploy. My playlist
// keeps playing until I go to sleep or run audio reset."
//
// INVARIANT: Playing music that no configured mode could have started is a manual override, even when
// the app has no memory of the zone it replaced.
func TestScenario_UserStory_ManualMusicSurvivesRestart(t *testing.T) {
	for _, useSoCo := range []bool{true, false} {
		for _, release := range []string{"sleep", "audio reset"} {
			t.Run(fmt.Sprintf("soco=%t/%s", useSoCo, release), func(t *testing.T) {
				testManualMusicSurvivesRestart(t, useSoCo, release)
			})
		}
	}
}

func testManualMusicSurvivesRestart(t *testing.T, useSoCo bool, release string) {
	server, client, stateManager, cleanup := setupTest(t)
	defer cleanup()

	playlist := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintln(w, "#EXTM3U\nhttps://example.test/scheduled-track")
	}))
	defer playlist.Close()
	var config music.MusicConfig
	fixture := strings.ReplaceAll(seamlessGuardTestConfig, startRetryRainURI, playlist.URL)
	require.NoError(t, yaml.Unmarshal([]byte(fixture), &config))

	t.Log("GIVEN a listener's Spotify stream is playing on the lead speaker of the scheduled zone")
	soco := newFakeSoCoServer()
	socoServer := httptest.NewServer(soco)
	defer socoServer.Close()
	soco.setPlaying("Pantry", manualSpotifyURI, 20)
	soco.setPlaying("Lounge", manualSpotifyURI, 25)
	server.SetState("media_player.pantry", "playing", map[string]interface{}{
		"media_content_id": manualSpotifyURI,
		"group_members":    []interface{}{"media_player.pantry"},
		"volume_level":     0.2,
	})
	server.SetState("input_boolean.anyone_home", "on", nil)
	server.SetState("input_boolean.master_asleep", "off", nil)
	server.SetState("input_text.day_phase", "night", nil)
	require.NoError(t, stateManager.SyncFromHA())

	t.Log("WHEN T+0 the app restarts")
	snapshot := server.ServiceCallCount()
	logger := testlogger.New()
	manager := music.NewManager(context.Background(), client, stateManager, &config, logger, false, nil, nil)
	manager.SetSleepFunc(func(time.Duration) {})
	if useSoCo {
		manager.SetSoCoClient(music.NewSoCoClient(socoServer.URL, logger, false))
	}
	require.NoError(t, manager.Start())
	defer manager.Stop()

	undisturbed := func() bool {
		return soco.volume("Pantry") == 20 && soco.callCount("Pantry", "clear_queue") == 0 &&
			soco.callCount("Pantry", "ungroup") == 0 && len(speakerCommandsSince(server, snapshot)) == 0
	}
	t.Log("THEN the listener's music is held and no speaker command is sent")
	require.True(t, manager.GetShadowState().Outputs.MusicHold)
	require.Never(t, func() bool { return !undisturbed() }, 500*time.Millisecond, 10*time.Millisecond)

	t.Log("WHEN T+2min the schedule changes")
	server.SetState("input_text.day_phase", "morning", nil)
	waitForStringState(t, stateManager, "dayPhase", "morning", "morning should be observed")
	server.SetState("input_text.day_phase", "night", nil)
	waitForStringState(t, stateManager, "dayPhase", "night", "night should be observed")
	t.Log("THEN the listener's music still plays untouched")
	require.Never(t, func() bool { return !undisturbed() }, 500*time.Millisecond, 10*time.Millisecond)

	t.Log("WHEN T+5min the hold is released")
	zone := "sleep-prep"
	if release == "sleep" {
		zone = "sleep"
		server.SetState("input_boolean.master_asleep", "on", nil)
	} else {
		server.SetState("input_boolean.audio_reset", "on", nil)
	}
	t.Log("THEN the schedule takes over again")
	waitForCondition(t, func() bool {
		return !manager.GetShadowState().Outputs.MusicHold &&
			zonePlaybackStatus(manager, zone) == music.ZonePlaybackPlaying
	}, "automation should resume after the release")
	if useSoCo && release == "sleep" {
		require.Equal(t, 25, soco.volume("Lounge"), "release should leave an unmanaged speaker alone")
	}
}

// TestScenario_RestartDoesNotHoldAutomationMusic checks playback that a restart must not mistake for
// a manual override: music from another configured mode, and any playback during primary sleep.
func TestScenario_RestartDoesNotHoldAutomationMusic(t *testing.T) {
	const otherModeTrack = "https://example.test/other-mode-track"
	for _, tc := range []struct {
		name, uri, asleep string
		playlistDown      bool
	}{
		{name: "track from another mode", uri: otherModeTrack, asleep: "off"},
		{name: "playlist server is down", uri: otherModeTrack, asleep: "off", playlistDown: true},
		{name: "television audio", uri: "x-sonos-htastream:RINCON_EXAMPLE:spdif", asleep: "off"},
		{name: "primary sleep is active", uri: manualSpotifyURI, asleep: "on"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, client, stateManager, cleanup := setupTest(t)
			defer cleanup()

			playlist := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.playlistDown {
					http.Error(w, "unavailable", http.StatusServiceUnavailable)
					return
				}
				if r.URL.Path == "/other" {
					_, _ = fmt.Fprintln(w, otherModeTrack)
					return
				}
				_, _ = fmt.Fprintln(w, "https://example.test/scheduled-track")
			}))
			defer playlist.Close()
			var config music.MusicConfig
			fixture := strings.ReplaceAll(seamlessGuardTestConfig, startRetryRainURI, playlist.URL)
			require.NoError(t, yaml.Unmarshal([]byte(fixture), &config))
			config.Music["other"] = music.MusicMode{
				Participants:    []music.Participant{{PlayerName: "Pantry", BaseVolume: 5}},
				PlaybackOptions: []music.PlaybackOption{{URI: playlist.URL + "/other", MediaType: "music", VolumeMultiplier: 1}},
			}

			soco := newFakeSoCoServer()
			socoServer := httptest.NewServer(soco)
			defer socoServer.Close()
			for name := range config.Music {
				for _, p := range config.Music[name].Participants {
					soco.setPlaying(p.PlayerName, tc.uri, 20)
				}
			}
			server.SetState("input_boolean.anyone_home", "on", nil)
			server.SetState("input_boolean.master_asleep", tc.asleep, nil)
			server.SetState("input_text.day_phase", "night", nil)
			require.NoError(t, stateManager.SyncFromHA())

			logger := testlogger.New()
			manager := music.NewManager(context.Background(), client, stateManager, &config, logger, false, nil, nil)
			manager.SetSleepFunc(func(time.Duration) {})
			manager.SetSoCoClient(music.NewSoCoClient(socoServer.URL, logger, false))
			require.NoError(t, manager.Start())
			defer manager.Stop()

			require.False(t, manager.GetShadowState().Outputs.MusicHold)
			zone := "sleep-prep"
			if tc.asleep == "on" {
				zone = "sleep"
			}
			waitForCondition(t, func() bool {
				return zonePlaybackStatus(manager, zone) == music.ZonePlaybackPlaying
			}, "the scheduled zone should start")
		})
	}
}
