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
	var config music.MusicConfig
	require.NoError(t, yaml.Unmarshal([]byte(tidalHoldTestConfig), &config))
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

// User story: "I turn on Music Hold to keep what is playing. I turn it off to give control back."
func TestScenario_UserStory_MusicHoldHelperControlsHold(t *testing.T) {
	server, client, stateManager, cleanup := setupTest(t)
	defer cleanup()
	soco := newFakeSoCoServer()
	socoServer := httptest.NewServer(soco)
	defer socoServer.Close()

	t.Log("GIVEN scheduled night music is playing")
	setHoldHome(server, "night")
	manager := startHoldMusic(t, client, stateManager, socoServer.URL)
	defer manager.Stop()
	waitForCondition(t, func() bool {
		return zonePlaybackStatus(manager, "sleep-prep") == music.ZonePlaybackPlaying && soco.volume("Pantry") == 9
	}, "scheduled playback should be active")

	t.Log("WHEN T+0 someone turns the helper on, and T+1min the schedule changes")
	server.SetState(musicHoldHelper, "on", nil)
	waitForCondition(t, func() bool { return manager.GetShadowState().Outputs.MusicHold }, "the helper should start the hold")
	loads := soco.callCount("Pantry", "sharelink")
	server.SetState("input_text.day_phase", "morning", nil)
	waitForStringState(t, stateManager, "dayPhase", "morning", "morning should be observed")
	t.Log("THEN the music does not change")
	require.Never(t, func() bool {
		return soco.callCount("Pantry", "sharelink") != loads
	}, 500*time.Millisecond, 10*time.Millisecond)

	t.Log("WHEN T+5min someone turns the helper off")
	server.SetState(musicHoldHelper, "off", nil)
	t.Log("THEN the current schedule applies without waiting for another change")
	waitForCondition(t, func() bool {
		return !manager.GetShadowState().Outputs.MusicHold &&
			zonePlaybackStatus(manager, "morning") == music.ZonePlaybackPlaying
	}, "the schedule should resume")
	require.Equal(t, "off", server.GetState(musicHoldHelper).State)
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

// INVARIANT: No hold starts during primary sleep.
func TestScenario_MusicHoldHelperTurnsBackOffDuringSleep(t *testing.T) {
	server, client, stateManager, cleanup := setupTest(t)
	defer cleanup()
	soco := newFakeSoCoServer()
	socoServer := httptest.NewServer(soco)
	defer socoServer.Close()

	t.Log("GIVEN primary sleep is active and scheduled music plays")
	setHoldHome(server, "night")
	server.SetState("input_boolean.master_asleep", "on", nil)
	manager := startHoldMusic(t, client, stateManager, socoServer.URL)
	defer manager.Stop()
	waitForCondition(t, func() bool {
		return zonePlaybackStatus(manager, "sleep-prep") == music.ZonePlaybackPlaying
	}, "scheduled playback should be active")

	t.Log("WHEN someone turns on the hold helper")
	server.SetState(musicHoldHelper, "on", nil)

	t.Log("THEN the helper turns back off and automation keeps control")
	waitForHoldHelper(t, server, "off")
	require.False(t, manager.GetShadowState().Outputs.MusicHold)
	require.Equal(t, music.ZonePlaybackPlaying, zonePlaybackStatus(manager, "sleep-prep"))
}

// failingHoldClient loses the connection during one write to the hold helper: a resync starts while the
// write is pending, and then the write fails.
type failingHoldClient struct {
	*ha.Client
	armed    atomic.Bool
	failing  atomic.Bool
	resync   func()
	resynced chan struct{} // closed when the resync has finished
	reading  chan struct{} // closed when the resync has read the pending write
	readOnce sync.Once
}

func (c *failingHoldClient) SetInputBoolean(name string, value bool) error {
	if name != "music_hold" || !c.armed.CompareAndSwap(true, false) {
		return c.Client.SetInputBoolean(name, value)
	}
	c.failing.Store(true)
	go func() {
		defer close(c.resynced)
		c.resync()
	}()
	<-c.reading
	return errors.New("connection lost")
}

func (c *failingHoldClient) GetAllStates() ([]*ha.State, error) {
	if c.failing.Load() {
		c.readOnce.Do(func() { close(c.reading) })
	}
	return c.Client.GetAllStates()
}

// INVARIANT: A write to the helper that failed is not a person's choice. A resync that finds the old
// value neither releases an active hold nor starts one that audio reset released.
func TestScenario_FailedMusicHoldWriteSurvivesReconnect(t *testing.T) {
	for _, held := range []bool{true, false} {
		name := "failed off write"
		if held {
			name = "failed on write"
		}
		t.Run(name, func(t *testing.T) {
			server, client, _, cleanup := setupTest(t)
			defer cleanup()
			soco := newFakeSoCoServer()
			socoServer := httptest.NewServer(soco)
			defer socoServer.Close()
			flaky := &failingHoldClient{Client: client, reading: make(chan struct{}), resynced: make(chan struct{})}
			stateManager := state.NewManager(flaky, testlogger.New(), false)
			flaky.resync = func() { _ = stateManager.SyncFromHA() }

			setHoldHome(server, "night")
			if !held {
				server.SetState(musicHoldHelper, "on", nil)
			}
			manager := startHoldMusic(t, flaky, stateManager, socoServer.URL)
			defer manager.Stop()

			if held {
				t.Log("GIVEN a listener replaces scheduled music")
				waitForCondition(t, func() bool {
					return zonePlaybackStatus(manager, "sleep-prep") == music.ZonePlaybackPlaying && soco.volume("Pantry") == 9
				}, "scheduled playback should be active")
				soco.playTidalQueue("Pantry", []string{"listener-track"}, 20)
			} else {
				t.Log("GIVEN a hold is active")
				require.True(t, manager.GetShadowState().Outputs.MusicHold)
			}

			t.Log("WHEN the connection drops while the plugin stores the new hold state")
			flaky.armed.Store(true)
			if held {
				server.SetState("input_text.day_phase", "morning", nil)
			} else {
				server.SetState("input_boolean.audio_reset", "on", nil)
			}
			select {
			case <-flaky.resynced:
			case <-time.After(5 * time.Second):
				t.Fatal("the write should fail once and the resync should finish")
			}

			t.Log("THEN the plugin keeps its decision and stores it again")
			want := "off"
			if held {
				want = "on"
			}
			waitForHoldHelper(t, server, want)
			waitForCondition(t, func() bool {
				return manager.GetShadowState().Outputs.MusicHold == held
			}, "the decision should stand")
			require.Never(t, func() bool {
				return manager.GetShadowState().Outputs.MusicHold != held || server.GetState(musicHoldHelper).State != want ||
					(held && soco.volume("Pantry") != 20)
			}, 500*time.Millisecond, 10*time.Millisecond)
			if !held {
				waitForCondition(t, func() bool {
					return server.GetState("input_boolean.audio_reset").State == "off"
				}, "the reset should be acknowledged after the hold is cleared")
			}
		})
	}
}

// INVARIANT: Once audio reset turns itself off, a restart must not bring the hold back. The helper is
// already off, even while the reset waits for a slow speaker.
func TestScenario_AudioResetClearsStoredHoldBeforeSpeakerCommands(t *testing.T) {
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

	t.Log("GIVEN a stored hold is active")
	setHoldHome(server, "night")
	server.SetState(musicHoldHelper, "on", nil)
	soco.playTidalQueue("Pantry", []string{"listener-track"}, 20)
	manager := startHoldMusic(t, client, stateManager, socoServer.URL)
	defer manager.Stop()
	require.True(t, manager.GetShadowState().Outputs.MusicHold)

	t.Log("WHEN someone runs audio reset and the speaker is slow to answer")
	armed.Store(true)
	server.SetState("input_boolean.audio_reset", "on", nil)
	select {
	case <-blocked:
	case <-time.After(5 * time.Second):
		t.Fatal("the reset should reach the speaker")
	}

	t.Log("THEN the stored hold is already cleared")
	require.Equal(t, "off", server.GetState(musicHoldHelper).State)
	require.Equal(t, "off", server.GetState("input_boolean.audio_reset").State)
	unblock()
	waitForCondition(t, func() bool {
		return zonePlaybackStatus(manager, "sleep-prep") == music.ZonePlaybackPlaying
	}, "the schedule should resume")
}
