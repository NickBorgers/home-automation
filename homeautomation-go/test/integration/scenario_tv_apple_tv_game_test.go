package integration

import (
	"context"
	"testing"
	"time"

	"homeautomation/internal/clock"
	"homeautomation/internal/plugins/tv"
	"homeautomation/internal/testlogger"

	"github.com/stretchr/testify/require"
)

// TestScenario_UserStory_AppleTVGameStreamBrightensPictureAndBacklight covers issue #1716.
//
// Story: "When I stream a game to the Apple TV, give me the bright picture and backlight. The Apple TV
// does not report playback then, but the soundbar gets PCM audio."
//
// INVARIANTS:
//   - PCM audio without reported playback boosts only after it lasts a minute.
//   - A short silence in a session keeps the boost.
//   - Pausing a show never boosts, although the soundbar reports PCM for a while afterwards.
//   - Reported playback, another audio format, or the end of the session removes the boost.
func TestScenario_UserStory_AppleTVGameStreamBrightensPictureAndBacklight(t *testing.T) {
	const (
		player = "media_player.big_beautiful_oled"
		format = "sensor.soundbar_audio_input_format"
	)
	server, client, stateManager, cleanup := setupTest(t)
	defer cleanup()

	t.Log("GIVEN: the Apple TV input follows a dim room, and the player reports paused")
	server.SetState(tv.TVRemoteEntity, "off", nil)
	server.SetState(tv.SyncBoxSoftwarePowerEntity, "on", nil)
	server.SetState(tv.SyncBoxLightSyncEntity, "on", nil)
	server.SetState(tv.SyncBoxBrightnessEntity, "24", nil)
	server.SetState(tv.SyncBoxHDMIInputEntity, "AppleTV", nil)
	server.SetState(player, "paused", nil)
	server.SetState(format, "No audio", nil)
	require.NoError(t, stateManager.SetNumber("tvRoomTargetLux", 10))
	require.NoError(t, stateManager.SetNumber("tvRoomBrightnessPct", 24))

	mockClock := clock.NewMockClock(time.Now())
	fake := &fakeBraviaTV{current: 25}
	tvMgr := tv.NewManager(context.Background(), client, stateManager, testlogger.New(), false, nil)
	tvMgr.SetClock(mockClock)
	tvMgr.SetPictureClient(fake)
	tvMgr.SetBrightnessPowerOnDelay(0)
	require.NoError(t, tvMgr.Start())
	defer tvMgr.Stop()
	server.SetState(tv.TVRemoteEntity, "on", nil)

	set := func(entity, value string) {
		t.Helper()
		server.SetState(entity, value, nil)
		client.WaitForHandlers()
	}
	assertBrightness := func(picture, backlight int) {
		t.Helper()
		require.Eventually(t, func() bool {
			return fake.brightness() == picture && syncBoxBrightness(server) == backlight
		}, stateWaitTimeout, statePollInterval, "want TV=%d Hue Sync=%d", picture, backlight)
	}
	assertStaysAtRoomLevel := func() {
		t.Helper()
		require.Never(t, func() bool {
			return fake.brightness() != 0 || syncBoxBrightness(server) != 24
		}, 200*time.Millisecond, statePollInterval)
	}
	assertBrightness(0, 24)

	t.Log("WHEN: the game stream starts, THEN nothing changes before a minute of PCM")
	set(format, "PCM 2.0")
	mockClock.Advance(30 * time.Second)
	assertStaysAtRoomLevel()

	t.Log("THEN: after a minute the picture and backlight brighten")
	mockClock.Advance(31 * time.Second)
	assertBrightness(50, 54)

	t.Log("WHEN: the game is briefly silent, THEN the boost stays")
	set(format, "PCM 2.0 no audio")
	mockClock.Advance(30 * time.Second)
	set(format, "PCM 2.0")
	assertBrightness(50, 54)

	t.Log("WHEN: the player reports playback, THEN the room levels return")
	set(player, "playing")
	assertBrightness(0, 24)

	t.Log("WHEN: the viewer pauses a show and the soundbar goes quiet 30 seconds later, THEN no boost")
	set(player, "paused")
	mockClock.Advance(30 * time.Second)
	set(format, "PCM 2.0 no audio")
	mockClock.Advance(2 * time.Minute)
	assertStaysAtRoomLevel()

	t.Log("WHEN: another audio format plays without reported playback, THEN no boost")
	set(format, "Dolby Digital Plus 2.0")
	mockClock.Advance(2 * time.Minute)
	assertStaysAtRoomLevel()

	t.Log("WHEN: multichannel PCM lasts a minute, THEN it boosts")
	set(format, "Multichannel PCM 5.1")
	mockClock.Advance(61 * time.Second)
	assertBrightness(50, 54)

	t.Log("WHEN: the session ends and the quiet hold expires, THEN the picture returns to the room level")
	set(format, "No audio")
	mockClock.Advance(5 * time.Minute)
	require.Eventually(t, func() bool { return fake.brightness() == 0 }, stateWaitTimeout, statePollInterval)
}
