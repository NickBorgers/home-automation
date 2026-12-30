package integration

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"homeautomation/internal/ha"
	"homeautomation/internal/plugins/music"
	"homeautomation/internal/testlogger"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestScenario_ReassignedZoneLeadDoesNotTriggerMusicHold(t *testing.T) {
	server, client, stateManager, cleanup := setupTest(t)
	defer cleanup()
	playlists := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, "#EXTM3U\nhttps://example.test%s-track\n", r.URL.Path)
	}))
	defer playlists.Close()
	fixture := strings.NewReplacer(
		"Pantry", "Studio", "Primary Bed", "Den", "Kids Bathroom", "Workshop",
		"http://music.test", playlists.URL,
	).Replace(overlappingZoneUpdateMusicConfig)
	var config music.MusicConfig
	require.NoError(t, yaml.Unmarshal([]byte(fixture), &config))
	config.Zones = append(config.Zones, music.ZoneConfig{Name: "sleep", Priority: 100})
	sleepMode := config.Music["sleep-prep"]
	sleepMode.PlaybackOptions = []music.PlaybackOption{
		{URI: playlists.URL + "/sleep.m3u", MediaType: "music", VolumeMultiplier: 1},
	}
	config.Music["sleep"] = sleepMode
	soco := newFakeSoCoServer()
	socoServer := httptest.NewServer(soco)
	defer socoServer.Close()

	t.Log("GIVEN winddown is playing on its original lead and the workshop has joined")
	server.SetState("input_boolean.anyone_home", "on", nil)
	server.SetState("input_boolean.master_asleep", "off", nil)
	server.SetState("input_text.day_phase", "winddown", nil)
	logger := testlogger.New()
	manager := music.NewManager(context.Background(), client, stateManager, &config, logger, false, nil, nil)
	manager.SetSleepFunc(func(time.Duration) {})
	manager.SetSoCoClient(music.NewSoCoClient(socoServer.URL, logger, false))
	require.NoError(t, manager.Start())
	defer manager.Stop()
	waitForCondition(t, func() bool {
		return zonePlaybackStatus(manager, "winddown") == music.ZonePlaybackPlaying &&
			soco.isPlaying("Studio", playlists.URL+"/winddown.m3u") && soco.callCount("Workshop", "group") > 0
	}, "winddown should start and group its speakers")
	soco.setPlaying("Studio", "https://example.test/winddown.m3u-track", 7)

	t.Log("WHEN the schedule starts rain on the former lead, leaving winddown on the workshop")
	server.SetState("input_text.day_phase", "night", nil)
	waitForCondition(t, func() bool {
		return zonePlaybackStatus(manager, "sleep-prep") == music.ZonePlaybackPlaying &&
			soco.isPlaying("Studio", playlists.URL+"/sleep-prep.m3u")
	}, "the new zone should be playing on the former winddown lead")
	for _, zone := range manager.GetActiveZones() {
		if zone.Name == "winddown" {
			require.Len(t, zone.Participants, 1)
			require.Equal(t, "Workshop", zone.Participants[0].PlayerName)
		}
	}
	require.Equal(t, music.ZonePlaybackPlaying, zonePlaybackStatus(manager, "winddown"))
	require.False(t, manager.GetShadowState().Outputs.MusicHold)
	soco.setPlaying("Workshop", "https://example.test/winddown.m3u-track", 5)
	soco.setPlaying("Studio", "https://example.test/sleep-prep.m3u-track", 9)

	t.Log("THEN a later bedtime transition starts sleep playback without a manual hold")
	server.SetState("input_text.music_playback_type", "sleep", nil)
	waitForCondition(t, func() bool {
		return manager.GetShadowState().Outputs.MusicHold ||
			zonePlaybackStatus(manager, "sleep") == music.ZonePlaybackPlaying
	}, "bedtime should resolve")
	require.False(t, manager.GetShadowState().Outputs.MusicHold, "scheduled rain is not a manual override")
	require.True(t, soco.isPlaying("Studio", playlists.URL+"/sleep.m3u"))
}

func TestScenario_ManualMusicHoldsUntilSleepOrAudioReset(t *testing.T) {
	for _, release := range []string{
		"sleep", "audio reset", "audio reset during a ramp", "SoCo volume retry", "SoCo join retry", "SoCo unjoin retry",
	} {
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
			retryVolume := release == "SoCo volume retry"
			retryJoin := release == "SoCo join retry"
			retryUnjoin := release == "SoCo unjoin retry"
			duringRamp := release == "audio reset during a ramp" || retryVolume
			if duringRamp || retryJoin || retryUnjoin {
				config.Zones = append(config.Zones, music.ZoneConfig{
					Name:     "morning",
					Triggers: []music.TriggerCondition{{Variable: "dayPhase", Value: "morning"}},
				})
				config.Music["morning"] = music.MusicMode{
					Participants:    []music.Participant{{PlayerName: "Pantry", BaseVolume: 5}},
					PlaybackOptions: sleepMode.PlaybackOptions,
				}
				if retryJoin || retryUnjoin {
					mode := config.Music["morning"]
					mode.Participants[0].BaseVolume = 9
				}
				if retryJoin {
					prep := config.Music["sleep-prep"]
					prep.Participants = prep.Participants[:1]
					config.Music["sleep-prep"] = prep
					mode := config.Music["morning"]
					mode.Participants = append(mode.Participants, music.Participant{PlayerName: "Lounge", BaseVolume: 5})
					config.Music["morning"] = mode
				}
			}
			soco := newFakeSoCoServer()
			failed := make(chan struct{})
			var failVolume atomic.Bool
			var joinAttempts atomic.Int32
			var unjoinAttempts atomic.Int32
			var failUnjoin atomic.Bool
			socoServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.URL.Path, "/Pantry/volume/") && failVolume.Swap(false) {
					http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
					close(failed)
					return
				}
				if retryJoin && r.URL.Path == "/Lounge/group/Pantry" && joinAttempts.Add(1) == 1 {
					http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
					close(failed)
					return
				}
				if failUnjoin.Load() && r.URL.Path == "/Lounge/ungroup" && unjoinAttempts.Add(1) == 1 {
					http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
					close(failed)
					return
				}
				soco.ServeHTTP(w, r)
			}))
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
				if duringRamp && !retryVolume && delay == 250*time.Millisecond {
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
			if duringRamp || retryJoin || retryUnjoin {
				failVolume.Store(retryVolume)
				failUnjoin.Store(retryUnjoin)
				rampStarted := rampPaused
				if retryVolume || retryJoin || retryUnjoin {
					rampStarted = failed
				}
				server.SetState("input_text.day_phase", "morning", nil)
				select {
				case <-rampStarted:
				case <-time.After(5 * time.Second):
					t.Fatal("the asynchronous speaker command did not reach the expected step")
				}
				nextPhase = "night"
			}

			t.Log("WHEN T+0 the listener starts different music and the schedule changes")
			initialLoads := soco.callCount("Pantry", "clear_queue")
			const manualURI = "https://example.test/manual-stream"
			manualVolume := 20
			if retryJoin || retryUnjoin {
				manualVolume = 9 // Keep the shared speaker at its target so this case isolates grouping.
			}
			soco.setPlaying("Pantry", manualURI, manualVolume)
			server.SetState("input_text.day_phase", nextPhase, nil)

			if retryJoin || retryUnjoin {
				waitForCondition(t, func() bool {
					return manager.GetShadowState().Outputs.MusicHold
				}, "manual playback should start the hold while the grouping command retry is pending")
			}

			t.Log("THEN automatic changes leave manual playback alone and the pending grouping command does not resend")
			require.Never(t, func() bool {
				return soco.volume("Pantry") != manualVolume || joinAttempts.Load() > 1 || unjoinAttempts.Load() > 1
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

const tidalHoldTestConfig = `
zones:
  - name: "sleep-prep"
    priority: 90
    trigger:
      - variable: dayPhase
        value: night
      - variable: isAnyoneHome
        value: true
  - name: "morning"
    priority: 80
    trigger:
      - variable: dayPhase
        value: morning
      - variable: isAnyoneHome
        value: true
music:
  sleep-prep:
    participants:
      - player_name: "Pantry"
        base_volume: 9
        leave_muted_if: []
    playback_options:
      - uri: https://tidal.com/browse/playlist/scheduled-night
        media_type: tidal
        volume_multiplier: 1.0
  morning:
    participants:
      - player_name: "Pantry"
        base_volume: 5
        leave_muted_if: []
    playback_options:
      - uri: https://tidal.com/browse/playlist/scheduled-morning
        media_type: tidal
        volume_multiplier: 1.0
`

// Sonos reports the same kind of track URI for every Tidal playlist, so only the queue shows
// that the listener picked a different one.
func TestScenario_ManualTidalPlaylistSurvivesScheduleChange(t *testing.T) {
	server, client, stateManager, cleanup := setupTest(t)
	defer cleanup()

	var config music.MusicConfig
	require.NoError(t, yaml.Unmarshal([]byte(tidalHoldTestConfig), &config))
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

	t.Log("GIVEN the scheduled night Tidal playlist is playing")
	waitForCondition(t, func() bool {
		return zonePlaybackStatus(manager, "sleep-prep") == music.ZonePlaybackPlaying && soco.volume("Pantry") == 9
	}, "scheduled Tidal playback should be active")

	t.Log("WHEN T+0 the listener picks another Tidal playlist in the Sonos app")
	loads := soco.callCount("Pantry", "sharelink")
	soco.playTidalQueue("Pantry", []string{"listener-track-1", "listener-track-2", "listener-track-3"}, 20)

	t.Log("WHEN T+1min the schedule moves to morning")
	server.SetState("input_text.day_phase", "morning", nil)
	waitForStringState(t, stateManager, "dayPhase", "morning", "morning should be observed")

	t.Log("THEN the listener's playlist and volume stay in place")
	require.Never(t, func() bool {
		return soco.callCount("Pantry", "sharelink") != loads || soco.volume("Pantry") != 20 ||
			!soco.isPlaying("Pantry", "listener-track-1")
	}, time.Second, 10*time.Millisecond)
	require.True(t, manager.GetShadowState().Outputs.MusicHold)
}

func TestScenario_UnmuteRetryHonorsMusicHold(t *testing.T) {
	server, client, stateManager, cleanup := setupTest(t)
	defer cleanup()

	var config music.MusicConfig
	require.NoError(t, yaml.Unmarshal([]byte(tidalHoldTestConfig), &config))
	soco := newFakeSoCoServer()
	failed := make(chan struct{})
	var attempts atomic.Int32
	socoServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/Pantry/mute/off" && attempts.Add(1) == 1 {
			http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
			close(failed)
			return
		}
		soco.ServeHTTP(w, r)
	}))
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

	t.Log("GIVEN a scheduled Tidal fade-in receives a retryable unmute failure")
	select {
	case <-failed:
	case <-time.After(5 * time.Second):
		t.Fatal("the scheduled fade-in did not attempt to unmute")
	}
	waitForCondition(t, func() bool {
		return zonePlaybackStatus(manager, "sleep-prep") == music.ZonePlaybackPlaying
	}, "scheduled playback should be active")

	t.Log("WHEN a phase change detects a manual Tidal selection during unmute backoff")
	soco.playTidalQueue("Pantry", []string{"listener-track"}, 20)
	server.SetState("input_text.day_phase", "morning", nil)
	waitForCondition(t, func() bool {
		return manager.GetShadowState().Outputs.MusicHold
	}, "manual playback should activate the hold")

	t.Log("THEN the pending unmute does not resend")
	require.Never(t, func() bool { return attempts.Load() > 1 }, time.Second, 10*time.Millisecond)
}

// A scheduled Tidal playlist must not trip the hold, so a schedule change still loads the next playlist.
func TestScenario_ScheduledTidalPlaylistDoesNotTriggerHold(t *testing.T) {
	server, client, stateManager, cleanup := setupTest(t)
	defer cleanup()

	var config music.MusicConfig
	require.NoError(t, yaml.Unmarshal([]byte(tidalHoldTestConfig), &config))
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

	t.Log("GIVEN the scheduled night Tidal playlist is playing")
	waitForCondition(t, func() bool {
		return zonePlaybackStatus(manager, "sleep-prep") == music.ZonePlaybackPlaying
	}, "scheduled Tidal playback should be active")

	t.Log("WHEN the scheduled queue advances a track and the schedule moves to morning")
	soco.advanceQueue("Pantry")
	server.SetState("input_text.day_phase", "morning", nil)

	t.Log("THEN the morning playlist replaces the night playlist")
	waitForCondition(t, func() bool {
		return zonePlaybackStatus(manager, "morning") == music.ZonePlaybackPlaying &&
			soco.isPlaying("Pantry", "https://tidal.com/browse/playlist/scheduled-morning#track-1")
	}, "the morning playlist should load")
	require.False(t, manager.GetShadowState().Outputs.MusicHold)
}

const haHoldTestConfig = `
zones:
  - name: "sleep-prep"
    priority: 90
    trigger:
      - variable: dayPhase
        value: night
      - variable: isAnyoneHome
        value: true
  - name: "morning"
    priority: 80
    trigger:
      - variable: dayPhase
        value: morning
      - variable: isAnyoneHome
        value: true
music:
  sleep-prep:
    participants:
      - player_name: "Pantry"
        base_volume: 9
        leave_muted_if: []
    playback_options:
      - uri: PLAYLIST_URL
        media_type: music
        volume_multiplier: 1.0
  morning:
    participants:
      - player_name: "Pantry"
        base_volume: 5
        leave_muted_if: []
    playback_options:
      - uri: PLAYLIST_URL
        media_type: music
        volume_multiplier: 1.0
`

// Without SoCo-CLI, volume writes go through Home Assistant, and the client retries a write that
// failed in a network outage. A retry that lands after the hold starts must not change the volume.
func TestScenario_HAVolumeRetryHonorsMusicHold(t *testing.T) {
	t.Run("client backoff", func(t *testing.T) { testHAVolumeRetryHonorsMusicHold(t, false) })
	t.Run("speaker refresh across reset", func(t *testing.T) { testHAVolumeRetryHonorsMusicHold(t, true) })
}

type holdRefreshClient struct {
	ha.HAClient
	refreshing chan struct{}
	resume     chan struct{}
	pause      atomic.Bool
	done       chan struct{}
}

func (c *holdRefreshClient) GetAllStates() ([]*ha.State, error) {
	if c.pause.Swap(false) {
		close(c.refreshing)
		<-c.resume
		defer close(c.done)
	}
	return c.HAClient.GetAllStates()
}

func testHAVolumeRetryHonorsMusicHold(t *testing.T, acrossReset bool) {
	server, client, stateManager, cleanup := setupTest(t)
	defer cleanup()

	playlist := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintln(w, "#EXTM3U\nhttps://example.test/scheduled-track")
	}))
	defer playlist.Close()
	var config music.MusicConfig
	require.NoError(t, yaml.Unmarshal([]byte(strings.ReplaceAll(haHoldTestConfig, "PLAYLIST_URL", playlist.URL)), &config))

	refreshClient := &holdRefreshClient{
		HAClient: client, refreshing: make(chan struct{}), resume: make(chan struct{}), done: make(chan struct{}),
	}
	var resumeOnce sync.Once
	var outage atomic.Bool
	failed := make(chan struct{})
	var signalFailure sync.Once
	server.SetServiceResponder("media_player", "volume_set", func(ServiceCall) (interface{}, error) {
		if outage.Load() {
			signalFailure.Do(func() { close(failed) })
			if acrossReset {
				return nil, errors.New("speaker unavailable")
			}
			return nil, errors.New("connection reset by peer")
		}
		return nil, nil
	})
	server.SetState("media_player.pantry", "playing", map[string]interface{}{
		"media_content_id": "https://example.test/scheduled-track",
		"volume_level":     0.09,
	})
	server.SetState("input_boolean.anyone_home", "on", nil)
	server.SetState("input_text.day_phase", "night", nil)
	logger := testlogger.New()
	manager := music.NewManager(context.Background(), refreshClient, stateManager, &config, logger, false, nil, nil)
	manager.SetSleepFunc(func(time.Duration) {})
	require.NoError(t, manager.Start())
	defer manager.Stop()

	defer resumeOnce.Do(func() { close(refreshClient.resume) })

	t.Log("GIVEN scheduled music plays through Home Assistant")
	waitForCondition(t, func() bool {
		return zonePlaybackStatus(manager, "sleep-prep") == music.ZonePlaybackPlaying
	}, "scheduled playback should be active")

	t.Log("WHEN T+0 the schedule lowers the volume during a network outage")
	refreshClient.pause.Store(acrossReset)
	outage.Store(true)
	server.SetState("input_text.day_phase", "morning", nil)
	select {
	case <-failed:
	case <-time.After(5 * time.Second):
		t.Fatal("no volume write was attempted")
	}

	if acrossReset {
		select {
		case <-refreshClient.refreshing:
		case <-time.After(5 * time.Second):
			t.Fatal("speaker refresh did not start")
		}
	}

	t.Log("WHEN T+0.1s the listener starts other music and the hold begins before the retry")
	server.SetState("media_player.pantry", "playing", map[string]interface{}{
		"media_content_id": "https://example.test/manual-stream",
		"volume_level":     0.2,
	})
	server.SetState("input_text.day_phase", "night", nil)
	waitForCondition(t, func() bool {
		return manager.GetShadowState().Outputs.MusicHold
	}, "manual playback should start the hold")
	mark := server.ServiceCallCount()
	outage.Store(false)
	if acrossReset {
		t.Log("WHEN audio reset restores scheduled playback before the speaker refresh finishes")
		require.NoError(t, manager.Reset())
		waitForCondition(t, func() bool {
			return zonePlaybackStatus(manager, "sleep-prep") == music.ZonePlaybackPlaying
		}, "scheduled playback should resume")
		waitForCondition(t, func() bool {
			for _, call := range server.GetServiceCallsSince(mark) {
				if call.Domain == "media_player" && call.Service == "volume_set" && call.ServiceData["volume_level"] == 0.09 {
					return true
				}
			}
			return false
		}, "the scheduled fade-in should reach its target volume")
		mark = server.ServiceCallCount()
		resumeOnce.Do(func() { close(refreshClient.resume) })
		select {
		case <-refreshClient.done:
		case <-time.After(5 * time.Second):
			t.Fatal("speaker refresh did not finish")
		}
	}

	t.Log("THEN the pending retry does not change the listener's volume")
	require.Never(t, func() bool {
		for _, call := range server.GetServiceCallsSince(mark) {
			if call.Domain == "media_player" && call.Service == "volume_set" {
				return true
			}
		}
		return false
	}, 3*time.Second, 20*time.Millisecond)
}

func TestScenario_QueueRetryHonorsMusicHold(t *testing.T) {
	t.Run("Tidal", func(t *testing.T) {
		testQueueRetryHonorsMusicHold(t, "tidal", "https://tidal.com/browse/playlist/scheduled-morning", "sharelink")
	})
	t.Run("M3U", func(t *testing.T) {
		testQueueRetryHonorsMusicHold(t, "music", "http://music.test/morning.m3u", "add_uri_to_queue")
	})
}

func testQueueRetryHonorsMusicHold(t *testing.T, mediaType, uri, loadAction string) {
	t.Helper()
	server, client, stateManager, cleanup := setupTest(t)
	defer cleanup()

	var config music.MusicConfig
	require.NoError(t, yaml.Unmarshal([]byte(tidalHoldTestConfig), &config))
	config.Zones[0].Triggers = []music.TriggerCondition{{Variable: "isAnyoneHome", Value: true}}
	morning := config.Music["morning"]
	morning.Participants[0].PlayerName = "Lounge"
	morning.PlaybackOptions[0].MediaType = mediaType
	morning.PlaybackOptions[0].URI = uri
	config.Music["morning"] = morning

	soco := newFakeSoCoServer()
	failed := make(chan struct{})
	var clears atomic.Int32
	socoServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/Lounge/clear_queue" && clears.Add(1) == 1 {
			http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
			close(failed)
			return
		}
		soco.ServeHTTP(w, r)
	}))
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

	t.Log("GIVEN one zone is playing and a second zone receives a retryable queue-clear failure")
	waitForCondition(t, func() bool {
		return zonePlaybackStatus(manager, "sleep-prep") == music.ZonePlaybackPlaying
	}, "scheduled playback should be active")
	server.SetState("input_text.day_phase", "morning", nil)
	select {
	case <-failed:
	case <-time.After(5 * time.Second):
		t.Fatal("the second zone did not attempt to clear its queue")
	}

	t.Log("WHEN a phase change detects a manual Tidal selection while the queue clear is pending")
	soco.playTidalQueue("Pantry", []string{"listener-track"}, 20)
	server.SetState("input_text.day_phase", "night", nil)
	waitForCondition(t, func() bool {
		return manager.GetShadowState().Outputs.MusicHold
	}, "manual playback should activate the hold")

	t.Log("THEN the pending clear never resends and no playlist is loaded")
	require.Never(t, func() bool {
		return clears.Load() > 1 || soco.callCount("Lounge", loadAction) != 0 ||
			soco.callCount("Lounge", "play_from_queue") != 0
	}, time.Second, 10*time.Millisecond)
}

func TestScenario_ShuffleRetryHonorsMusicHold(t *testing.T) {
	server, client, stateManager, cleanup := setupTest(t)
	defer cleanup()

	var config music.MusicConfig
	require.NoError(t, yaml.Unmarshal([]byte(tidalHoldTestConfig), &config))
	config.Zones[0].Triggers = []music.TriggerCondition{{Variable: "isAnyoneHome", Value: true}}
	morning := config.Music["morning"]
	morning.Participants[0].PlayerName = "Lounge"
	config.Music["morning"] = morning

	soco := newFakeSoCoServer()
	failed := make(chan struct{})
	var shuffles atomic.Int32
	socoServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/Lounge/shuffle/on" && shuffles.Add(1) == 1 {
			http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
			close(failed)
			return
		}
		soco.ServeHTTP(w, r)
	}))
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

	t.Log("GIVEN one zone is playing and a second zone receives a retryable shuffle failure")
	waitForCondition(t, func() bool {
		return zonePlaybackStatus(manager, "sleep-prep") == music.ZonePlaybackPlaying
	}, "scheduled playback should be active")
	server.SetState("input_text.day_phase", "morning", nil)
	select {
	case <-failed:
	case <-time.After(5 * time.Second):
		t.Fatal("the second zone did not attempt to set shuffle")
	}

	t.Log("WHEN a phase change detects a manual Tidal selection while the shuffle write is pending")
	soco.playTidalQueue("Pantry", []string{"listener-track"}, 20)
	server.SetState("input_text.day_phase", "night", nil)
	waitForCondition(t, func() bool {
		return manager.GetShadowState().Outputs.MusicHold
	}, "manual playback should activate the hold")

	t.Log("THEN the pending shuffle write never resends")
	require.Never(t, func() bool {
		return shuffles.Load() > 1
	}, time.Second, 10*time.Millisecond)
}

func TestScenario_RecoveryRetryHonorsMusicHold(t *testing.T) {
	server, client, stateManager, cleanup := setupTest(t)
	defer cleanup()

	var config music.MusicConfig
	require.NoError(t, yaml.Unmarshal([]byte(tidalHoldTestConfig), &config))
	config.Zones[0].Triggers = []music.TriggerCondition{{Variable: "isAnyoneHome", Value: true}}
	morning := config.Music["morning"]
	morning.Participants[0].PlayerName = "Lounge"
	config.Music["morning"] = morning

	soco := newFakeSoCoServer()
	failed := make(chan struct{})
	var plays atomic.Int32
	socoServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/Lounge/play" && plays.Add(1) == 1 {
			http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
			close(failed)
			return
		}
		soco.ServeHTTP(w, r)
	}))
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

	t.Log("GIVEN two scheduled zones are playing and one lead pauses")
	waitForCondition(t, func() bool {
		return zonePlaybackStatus(manager, "sleep-prep") == music.ZonePlaybackPlaying
	}, "first zone should be active")
	server.SetState("input_text.day_phase", "morning", nil)
	waitForCondition(t, func() bool {
		return zonePlaybackStatus(manager, "morning") == music.ZonePlaybackPlaying
	}, "second zone should be active")
	soco.mu.Lock()
	soco.speakers["Lounge"].transport = "PAUSED_PLAYBACK"
	soco.mu.Unlock()
	t.Log("WHEN recovery gets a retryable failure and another zone begins a manual hold")
	select {
	case <-failed:
	case <-time.After(5 * time.Second):
		t.Fatal("the monitor did not attempt playback recovery")
	}
	soco.playTidalQueue("Pantry", []string{"listener-track"}, 20)
	server.SetState("input_text.day_phase", "night", nil)
	waitForCondition(t, func() bool {
		return manager.GetShadowState().Outputs.MusicHold
	}, "manual playback should activate the hold")

	t.Log("THEN recovery does not resend the play command")
	require.Never(t, func() bool { return plays.Load() > 1 }, time.Second, 10*time.Millisecond)
}
