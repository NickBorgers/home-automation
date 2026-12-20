package integration

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"homeautomation/internal/plugins/music"
	"homeautomation/internal/testlogger"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestScenario_ManualMusicHoldsUntilSleepOrAudioReset(t *testing.T) {
	for _, release := range []string{"sleep", "audio reset", "audio reset during a ramp"} {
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
			sleepMode := config.Music["sleep"]
			sleepMode.Participants[0].PlayerName = "Lounge"
			config.Music["sleep"] = sleepMode
			duringRamp := release == "audio reset during a ramp"
			if duringRamp {
				config.Zones = append(config.Zones, music.ZoneConfig{
					Name:     "morning",
					Triggers: []music.TriggerCondition{{Variable: "dayPhase", Value: "morning"}},
				})
				config.Music["morning"] = music.MusicMode{
					Participants:    []music.Participant{{PlayerName: "Pantry", BaseVolume: 5}},
					PlaybackOptions: sleepMode.PlaybackOptions,
				}
			}
			soco := newFakeSoCoServer()
			socoServer := httptest.NewServer(soco)
			defer socoServer.Close()

			server.SetState("input_boolean.anyone_home", "on", nil)
			server.SetState("input_boolean.master_asleep", "off", nil)
			server.SetState("input_text.day_phase", "night", nil)
			logger := testlogger.New()
			manager := music.NewManager(context.Background(), client, stateManager, &config, logger, false, nil, nil)
			rampPaused := make(chan struct{})
			resumeRamp := make(chan struct{})
			var signalRamp, releaseRamp sync.Once
			manager.SetSleepFunc(func(delay time.Duration) {
				if duringRamp && delay == 250*time.Millisecond {
					signalRamp.Do(func() { close(rampPaused) })
					<-resumeRamp
				}
			})
			manager.SetSoCoClient(music.NewSoCoClient(socoServer.URL, logger, false))
			require.NoError(t, manager.Start())
			defer manager.Stop()
			defer releaseRamp.Do(func() { close(resumeRamp) })

			t.Log("GIVEN scheduled sleep-prep music is active")
			waitForCondition(t, func() bool {
				return zonePlaybackStatus(manager, "sleep-prep") == music.ZonePlaybackPlaying && soco.volume("Pantry") == 9
			}, "scheduled playback should be active")

			nextPhase := "morning"
			if duringRamp {
				server.SetState("input_text.day_phase", "morning", nil)
				select {
				case <-rampPaused:
				case <-time.After(5 * time.Second):
					t.Fatal("the seamless volume ramp did not start")
				}
				nextPhase = "night"
			}

			t.Log("WHEN T+0 the listener starts different music and the schedule changes")
			initialLoads := soco.callCount("Pantry", "clear_queue")
			const manualURI = "https://example.test/manual-stream"
			soco.setPlaying("Pantry", manualURI, 20)
			server.SetState("input_text.day_phase", nextPhase, nil)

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
				waitForCondition(t, func() bool {
					return soco.volume("Pantry") == 0
				}, "the previous lead outside the sleep zone should go quiet")
				require.Greater(t, soco.callCount("Lounge", "clear_queue"), 0)
			} else {
				server.SetState("input_boolean.audio_reset", "on", nil)
			}
			if release != "sleep" {
				waitForCondition(t, func() bool {
					return soco.callCount("Pantry", "clear_queue") > initialLoads
				}, "automation should load the scheduled playlist again")
			}
			require.False(t, manager.GetShadowState().Outputs.MusicHold)
			if duringRamp {
				waitForCondition(t, func() bool {
					return zonePlaybackStatus(manager, "sleep-prep") == music.ZonePlaybackPlaying &&
						soco.volume("Pantry") == 9
				}, "reset should restore the scheduled volume")
				releaseRamp.Do(func() { close(resumeRamp) })
				require.Never(t, func() bool {
					return soco.volume("Pantry") != 9
				}, 500*time.Millisecond, 10*time.Millisecond, "the previous ramp should stay stopped")
			}
		})
	}
}
