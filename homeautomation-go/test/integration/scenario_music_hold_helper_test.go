package integration

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"homeautomation/internal/ha"
	"homeautomation/internal/plugins/music"
	"homeautomation/internal/state"
	"homeautomation/internal/testlogger"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

const musicHoldHelper = "input_boolean.music_hold"

// startHoldMusic starts a music manager on the Tidal test config, as one run of the app does.
func startHoldMusic(t *testing.T, client ha.HAClient, stateManager *state.Manager, socoURL string) *music.Manager {
	t.Helper()
	return startHoldMusicWithConfig(t, client, stateManager, socoURL, tidalHoldTestConfig)
}

func startHoldMusicWithConfig(
	t *testing.T, client ha.HAClient, stateManager *state.Manager, socoURL, fixture string,
) *music.Manager {
	t.Helper()
	var config music.MusicConfig
	require.NoError(t, yaml.Unmarshal([]byte(fixture), &config))
	require.NoError(t, stateManager.SyncFromHA())
	logger := testlogger.New()
	manager := music.NewManager(context.Background(), client, stateManager, &config, logger, false, nil, nil)
	manager.SetSleepFunc(func(time.Duration) {})
	manager.SetSoCoClient(music.NewSoCoClient(socoURL, logger, false))
	require.NoError(t, manager.Start())
	return manager
}

func waitForHoldHelper(t *testing.T, server *MockHAServer, want string) {
	t.Helper()
	waitForCondition(t, func() bool {
		st := server.GetState(musicHoldHelper)
		return st != nil && st.State == want
	}, "the hold helper should be "+want)
}

func setHoldHome(server *MockHAServer, dayPhase string) {
	server.SetState("input_boolean.anyone_home", "on", nil)
	server.SetState("input_boolean.master_asleep", "off", nil)
	server.SetState("input_text.day_phase", dayPhase, nil)
	server.SetState(musicHoldHelper, "off", nil)
}

func TestScenario_MusicHoldQuietsExcludedSpeaker(t *testing.T) {
	for _, scenario := range []struct {
		name, release string
		restart       bool
		scheduleShift bool
		withholdClear bool
	}{
		{name: "sleep after restart", release: "input_boolean.master_asleep", restart: true},
		{name: "reset after changed schedule", release: "input_boolean.audio_reset", restart: true, scheduleShift: true},
		{name: "sleep with an unanswered helper write", release: "input_boolean.master_asleep", withholdClear: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			server, client, stateManager, cleanup := setupTest(t)
			defer cleanup()
			soco := newFakeSoCoServer()
			socoServer := httptest.NewServer(soco)
			defer socoServer.Close()

			const presenceTrigger = "      - variable: isAnyoneHome\n        value: true\n"
			fixture := strings.ReplaceAll(tidalHoldTestConfig, presenceTrigger, presenceTrigger+`      - variable: isMasterAsleep
        value: false
`)
			fixture = strings.Replace(fixture, "music:\n", `  - name: "sleep"
    priority: 100
    trigger:
      - variable: isMasterAsleep
        value: true
music:
  sleep:
    participants:
      - player_name: "Lounge"
        base_volume: 5
    playback_options:
      - uri: https://tidal.com/browse/playlist/scheduled-sleep
        media_type: tidal
        volume_multiplier: 1.0
`, 1)
			t.Log("GIVEN a stored Tidal hold on a speaker managed before the hold")
			setHoldHome(server, "night")
			first := startHoldMusicWithConfig(t, client, stateManager, socoServer.URL, fixture)
			defer first.Stop()
			waitForCondition(t, func() bool {
				return zonePlaybackStatus(first, "sleep-prep") == music.ZonePlaybackPlaying && soco.volume("Pantry") == 9
			}, "scheduled playback should be active")
			soco.playTidalQueue("Pantry", []string{"listener-track"}, 20)
			soco.playTidalQueue("Den", []string{"unrelated-track"}, 17)
			server.SetState("input_text.day_phase", "morning", nil)
			waitForHoldHelper(t, server, "on")

			if scenario.restart {
				t.Log("WHEN the app restarts, the listener's music is still held")
				first.Stop()
				if scenario.scheduleShift {
					server.SetState("input_text.day_phase", "evening", nil)
				}
				second := startHoldMusicWithConfig(t, client, stateManager, socoServer.URL, fixture)
				defer second.Stop()
				require.True(t, second.GetShadowState().Outputs.MusicHold)
				require.Equal(t, 20, soco.volume("Pantry"))
			}

			if scenario.withholdClear {
				attempted := make(chan struct{})
				unblock := make(chan struct{})
				var once, signalAttempt sync.Once
				respond := func() { once.Do(func() { close(unblock) }) }
				defer respond()
				server.SetServiceResponder("input_boolean", "turn_off", func(call ServiceCall) (interface{}, error) {
					if call.ServiceData["entity_id"] == musicHoldHelper {
						signalAttempt.Do(func() { close(attempted) })
						<-unblock
						return nil, errors.New("helper write did not apply")
					}
					return nil, nil
				})
				server.SetState(scenario.release, "on", nil)
				select {
				case <-attempted:
				case <-time.After(5 * time.Second):
					t.Fatal("sleep release did not attempt the helper clear")
				}
				t.Log("THEN direct control quiets the speaker before Home Assistant answers")
				require.Eventually(t, func() bool { return soco.volume("Pantry") == 0 }, 2*time.Second, 10*time.Millisecond)
				require.Equal(t, "on", server.GetState(musicHoldHelper).State)
				server.SetServiceResponder("input_boolean", "turn_off", nil)
				respond()
				t.Log("WHEN a later schedule change resolves, it retries the failed clear")
				server.SetState("input_text.day_phase", "night", nil)
			} else {
				t.Log("WHEN sleep or reset releases the hold into a schedule that excludes the held speaker")
				server.SetState(scenario.release, "on", nil)
			}

			t.Log("THEN the helper clears and only the managed speaker goes quiet")
			waitForHoldHelper(t, server, "off")
			waitForCondition(t, func() bool { return soco.volume("Pantry") == 0 }, "the excluded speaker should fade out")
			require.Equal(t, 17, soco.volume("Den"))
		})
	}
}

// User story: "I picked my own Tidal playlist, and the automation left it alone. The app restarts for
// a deploy. My playlist still plays, and it stays paused if I paused it."
//
// INVARIANT: A hold lasts until primary sleep or audio reset. A restart does not end it, even when the
// speaker reports nothing that tells the listener's music from scheduled music.
func TestScenario_UserStory_MusicHoldSurvivesRestart(t *testing.T) {
	for _, tc := range []struct {
		name, release string
		paused        bool
	}{
		{name: "playing, released by audio reset", release: "input_boolean.audio_reset"},
		{name: "paused, released by sleep", release: "input_boolean.master_asleep", paused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, client, stateManager, cleanup := setupTest(t)
			defer cleanup()
			soco := newFakeSoCoServer()
			socoServer := httptest.NewServer(soco)
			defer socoServer.Close()

			t.Log("GIVEN a listener's Tidal playlist replaced scheduled music and the hold is active")
			setHoldHome(server, "night")
			first := startHoldMusic(t, client, stateManager, socoServer.URL)
			waitForCondition(t, func() bool {
				return zonePlaybackStatus(first, "sleep-prep") == music.ZonePlaybackPlaying && soco.volume("Pantry") == 9
			}, "scheduled playback should be active")
			soco.playTidalQueue("Pantry", []string{"listener-track"}, 20)
			server.SetState("input_text.day_phase", "morning", nil)
			waitForCondition(t, func() bool { return first.GetShadowState().Outputs.MusicHold }, "the hold should start")
			waitForHoldHelper(t, server, "on")
			if tc.paused {
				soco.setPaused("Pantry")
			}

			t.Log("WHEN T+0 the app restarts, and T+1min the schedule changes")
			first.Stop()
			loads := soco.callCount("Pantry", "sharelink")
			transport := soco.transport("Pantry")
			second := startHoldMusic(t, client, stateManager, socoServer.URL)
			defer second.Stop()
			require.True(t, second.GetShadowState().Outputs.MusicHold)
			server.SetState("input_text.day_phase", "night", nil)
			waitForStringState(t, stateManager, "dayPhase", "night", "night should be observed")

			t.Log("THEN automation leaves the listener's music alone")
			require.Never(t, func() bool {
				return soco.callCount("Pantry", "sharelink") != loads || soco.volume("Pantry") != 20 ||
					soco.transport("Pantry") != transport
			}, 500*time.Millisecond, 10*time.Millisecond)

			t.Log("WHEN T+5min the hold is released")
			server.SetState(tc.release, "on", nil)
			t.Log("THEN the schedule resumes and the helper turns off, so the next restart does not hold")
			waitForCondition(t, func() bool {
				return !second.GetShadowState().Outputs.MusicHold && soco.callCount("Pantry", "sharelink") > loads
			}, "the schedule should resume")
			waitForHoldHelper(t, server, "off")

			t.Log("WHEN T+8h everyone is awake and the app restarts again")
			if tc.release == "input_boolean.master_asleep" {
				server.SetState(tc.release, "off", nil)
				waitForCondition(t, func() bool {
					asleep, _ := stateManager.GetBool("isMasterAsleep")
					return !asleep
				}, "wake should be observed")
			} else {
				waitForCondition(t, func() bool {
					return server.GetState(tc.release).State == "off"
				}, "the reset should be acknowledged")
			}
			second.Stop()
			third := startHoldMusic(t, client, stateManager, socoServer.URL)
			defer third.Stop()
			t.Log("THEN the released hold stays released")
			require.False(t, third.GetShadowState().Outputs.MusicHold)
			require.Equal(t, "off", server.GetState(musicHoldHelper).State)
		})
	}
}

// INVARIANT: Primary sleep ends a hold, even when it began while the app was down.
func TestScenario_StoredMusicHoldEndsWhenSleepBeganWhileAppWasDown(t *testing.T) {
	server, client, stateManager, cleanup := setupTest(t)
	defer cleanup()
	soco := newFakeSoCoServer()
	socoServer := httptest.NewServer(soco)
	defer socoServer.Close()

	t.Log("GIVEN a stored hold, and someone fell asleep while the app was down")
	setHoldHome(server, "night")
	server.SetState(musicHoldHelper, "on", nil)
	server.SetState("input_boolean.master_asleep", "on", nil)
	soco.playTidalQueue("Pantry", []string{"listener-track"}, 20)

	t.Log("WHEN the app starts")
	manager := startHoldMusic(t, client, stateManager, socoServer.URL)
	defer manager.Stop()

	t.Log("THEN the hold is gone and the schedule applies")
	require.False(t, manager.GetShadowState().Outputs.MusicHold)
	waitForHoldHelper(t, server, "off")
	waitForCondition(t, func() bool {
		return zonePlaybackStatus(manager, "sleep-prep") == music.ZonePlaybackPlaying
	}, "the scheduled zone should be active")
}

// INVARIANT: Primary sleep ends a hold, even when both sleep and wake happened while the app was down.
func TestScenario_StoredMusicHoldEndsWhenSleepAndWakeHappenedWhileAppWasDown(t *testing.T) {
	for _, tc := range []struct {
		name     string
		wokeAt   time.Duration // time from the start of the hold to the last primary sleep change
		wantHold bool
	}{
		{name: "slept and woke after the hold began", wokeAt: 8 * time.Hour},
		{name: "woke before the hold began", wokeAt: -8 * time.Hour, wantHold: true},
		{name: "Home Assistant restored both helpers at its own restart", wokeAt: time.Second, wantHold: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, client, stateManager, cleanup := setupTest(t)
			defer cleanup()
			soco := newFakeSoCoServer()
			socoServer := httptest.NewServer(soco)
			defer socoServer.Close()

			t.Log("GIVEN a stored hold and a primary sleep state that is off")
			setHoldHome(server, "morning")
			heldAt := time.Now().Add(-10 * time.Hour)
			server.SetStateAt(musicHoldHelper, "on", nil, nil, heldAt)
			server.SetStateAt("input_boolean.master_asleep", "off", nil, nil, heldAt.Add(tc.wokeAt))

			t.Log("WHEN the app starts")
			manager := startHoldMusic(t, client, stateManager, socoServer.URL)
			defer manager.Stop()

			t.Log("THEN the hold continues only if nobody slept since it began")
			require.Equal(t, tc.wantHold, manager.GetShadowState().Outputs.MusicHold)
			if tc.wantHold {
				require.Equal(t, "on", server.GetState(musicHoldHelper).State)
				return
			}
			waitForHoldHelper(t, server, "off")
			waitForCondition(t, func() bool {
				return zonePlaybackStatus(manager, "morning") == music.ZonePlaybackPlaying
			}, "the scheduled zone should be active")
		})
	}
}

// INVARIANT: Once audio reset turns itself off, a restart must not bring the hold back. The helper is
// already off, even while the reset waits for a slow speaker.
func TestScenario_AudioResetClearsStoredHoldBeforeSpeakerCommands(t *testing.T) {
	t.Run("audio reset", func(t *testing.T) {
		checkResetClearsStoredHoldBeforeSpeakerCommands(t, false)
	})
	t.Run("system-wide reset", func(t *testing.T) {
		checkResetClearsStoredHoldBeforeSpeakerCommands(t, true)
	})
}

func checkResetClearsStoredHoldBeforeSpeakerCommands(t *testing.T, systemReset bool) {
	t.Helper()
	server, client, stateManager, cleanup := setupTest(t)
	defer cleanup()
	soco := newFakeSoCoServer()
	var armed atomic.Bool
	blocked := make(chan struct{})
	release := make(chan struct{})
	var once, releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	socoServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if armed.Load() && strings.HasPrefix(r.URL.Path, "/Pantry/") {
			once.Do(func() { close(blocked) })
			<-release
		}
		soco.ServeHTTP(w, r)
	}))
	defer socoServer.Close()
	defer unblock()

	t.Log("GIVEN a listener's playlist replaced scheduled music and the hold is stored")
	setHoldHome(server, "night")
	manager := startHoldMusic(t, client, stateManager, socoServer.URL)
	defer manager.Stop()
	waitForCondition(t, func() bool {
		return zonePlaybackStatus(manager, "sleep-prep") == music.ZonePlaybackPlaying && soco.volume("Pantry") == 9
	}, "scheduled playback should be active")
	soco.playTidalQueue("Pantry", []string{"listener-track"}, 20)
	server.SetState("input_text.day_phase", "morning", nil)
	waitForCondition(t, func() bool { return manager.GetShadowState().Outputs.MusicHold }, "the hold should start")
	waitForHoldHelper(t, server, "on")

	t.Log("WHEN someone runs reset and the speaker is slow to answer")
	armed.Store(true)
	if systemReset {
		resetDone := make(chan error, 1)
		go func() { resetDone <- manager.Reset() }()
		defer func() {
			unblock()
			select {
			case err := <-resetDone:
				require.NoError(t, err)
			case <-time.After(5 * time.Second):
				t.Error("the system-wide reset should finish")
			}
		}()
	} else {
		server.SetState("input_boolean.audio_reset", "on", nil)
	}
	select {
	case <-blocked:
	case <-time.After(5 * time.Second):
		t.Fatal("the reset should reach the speaker")
	}

	t.Log("THEN the stored hold is already cleared")
	require.Equal(t, "off", server.GetState(musicHoldHelper).State)
	if !systemReset {
		require.Equal(t, "off", server.GetState("input_boolean.audio_reset").State)
	}
	unblock()
	waitForCondition(t, func() bool {
		return zonePlaybackStatus(manager, "morning") == music.ZonePlaybackPlaying
	}, "the schedule should resume")
}
