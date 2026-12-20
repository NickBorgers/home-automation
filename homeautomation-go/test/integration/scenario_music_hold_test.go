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

func TestScenario_ManualMusicHoldsUntilSleepOrAudioReset(t *testing.T) {
	for _, release := range []string{"sleep", "audio reset"} {
		t.Run(release, func(t *testing.T) {
			server, client, stateManager, cleanup := setupTest(t)
			defer cleanup()

			playlist := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = fmt.Fprintln(w, "#EXTM3U\nhttps://example.test/scheduled-track")
			}))
			defer playlist.Close()
			var config music.MusicConfig
			fixture := strings.ReplaceAll(seamlessGuardTestConfig, startRetryRainURI, playlist.URL)
			require.NoError(t, yaml.Unmarshal([]byte(fixture), &config))
			soco := newFakeSoCoServer()
			socoServer := httptest.NewServer(soco)
			defer socoServer.Close()

			server.SetState("input_boolean.anyone_home", "on", nil)
			server.SetState("input_boolean.master_asleep", "off", nil)
			server.SetState("input_text.day_phase", "night", nil)
			logger := testlogger.New()
			manager := music.NewManager(context.Background(), client, stateManager, &config, logger, false, nil, nil)
			manager.SetSleepFunc(func(time.Duration) {})
			manager.SetSoCoClient(music.NewSoCoClient(socoServer.URL, logger, false))
			require.NoError(t, manager.Start())
			defer manager.Stop()

			t.Log("GIVEN scheduled sleep-prep music is active")
			waitForCondition(t, func() bool {
				return zonePlaybackStatus(manager, "sleep-prep") == music.ZonePlaybackPlaying && soco.volume("Pantry") == 9
			}, "scheduled playback should be active")

			t.Log("WHEN T+0 the listener starts different music and the schedule changes")
			initialLoads := soco.callCount("Pantry", "clear_queue")
			const manualURI = "https://example.test/manual-stream"
			soco.setPlaying("Pantry", manualURI, 20)
			server.SetState("input_text.day_phase", "morning", nil)

			t.Log("THEN automatic changes leave manual playback alone")
			require.Never(t, func() bool {
				return soco.volume("Pantry") != 20
			}, time.Second, 10*time.Millisecond)
			require.True(t, manager.GetShadowState().Outputs.MusicHold)

			t.Log("WHEN T+2min the schedule returns to sleep-prep")
			server.SetState("input_text.day_phase", "night", nil)
			waitForStringState(t, stateManager, "dayPhase", "night", "night should be observed")
			require.Never(t, func() bool {
				return soco.callCount("Pantry", "clear_queue") != initialLoads
			}, 250*time.Millisecond, 10*time.Millisecond)

			t.Log("WHEN T+5min the hold is released")
			if release == "sleep" {
				server.SetState("input_boolean.master_asleep", "on", nil)
				waitForCondition(t, func() bool {
					return zonePlaybackStatus(manager, "sleep") == music.ZonePlaybackPlaying
				}, "sleep playback should take over")
			} else {
				server.SetState("input_boolean.audio_reset", "on", nil)
			}
			waitForCondition(t, func() bool {
				return soco.callCount("Pantry", "clear_queue") > initialLoads
			}, "automation should load the scheduled playlist again")
			require.False(t, manager.GetShadowState().Outputs.MusicHold)
		})
	}
}
