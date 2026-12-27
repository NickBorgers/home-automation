package integration

import (
	"context"
	"testing"

	"homeautomation/internal/plugins/tv"
	"homeautomation/internal/testlogger"

	"github.com/stretchr/testify/require"
)

func TestScenario_UserStory_SteamLinkBoostsTVAndActiveHueSync(t *testing.T) {
	server, client, stateManager, cleanup := setupTest(t)
	defer cleanup()

	t.Log("GIVEN: another Apple TV app is playing while Hue Sync follows the dim room")
	otherApp := map[string]interface{}{
		"app_name": "Example Video", "source_list": []string{"Example Video", "Steam Link"},
	}
	steamLink := map[string]interface{}{"app_name": "Steam Link"}
	server.SetState(tv.AppleTVEntity, "playing", otherApp)
	server.SetState(tv.SyncBoxHDMIInputEntity, "AppleTV", nil)
	server.SetState(tv.SyncBoxSoftwarePowerEntity, "on", nil)
	server.SetState(tv.SyncBoxLightSyncEntity, "on", nil)
	server.SetState(tv.SyncBoxBrightnessEntity, "24", nil)
	server.SetState(tv.TVRemoteEntity, "on", nil)
	require.NoError(t, stateManager.SetNumber("tvRoomTargetLux", 10))
	require.NoError(t, stateManager.SetNumber("tvRoomBrightnessPct", 24))
	fake := &fakeBraviaTV{current: 25}
	mgr := tv.NewManager(context.Background(), client, stateManager, testlogger.New(), false, nil)
	mgr.SetPictureClient(fake)
	mgr.SetBrightnessPowerOnDelay(0)
	require.NoError(t, mgr.Start())
	defer mgr.Stop()

	assertBrightness := func(picture, backlight int) {
		t.Helper()
		require.Eventually(t, func() bool {
			return fake.brightness() == picture && syncBoxBrightness(server) == backlight
		}, stateWaitTimeout, statePollInterval, "TV=%d and Hue Sync=%d expected", picture, backlight)
	}
	assertBrightness(0, 24)

	t.Log("WHEN: Steam Link opens without changing playback state, THEN both devices brighten")
	server.SetState(tv.AppleTVEntity, "playing", steamLink)
	assertBrightness(30, 54)

	t.Log("WHEN: the room target rises during play, THEN neither boost exceeds its device maximum")
	require.NoError(t, stateManager.SetNumber("tvRoomBrightnessPct", 85))
	assertBrightness(50, 100)

	t.Log("WHEN: another Apple TV app opens, THEN the latest room targets return")
	server.SetState(tv.AppleTVEntity, "playing", otherApp)
	assertBrightness(44, 85)

	t.Log("WHEN: Steam Link is open but HDMI switches away, THEN the boost follows the selected source")
	server.SetState(tv.AppleTVEntity, "playing", steamLink)
	assertBrightness(50, 100)
	server.SetState(tv.SyncBoxHDMIInputEntity, "ExampleHDMI", nil)
	assertBrightness(44, 85)
	server.SetState(tv.SyncBoxHDMIInputEntity, "AppleTV", nil)
	assertBrightness(50, 100)
	server.SetState(tv.AppleTVEntity, "playing", otherApp)
	assertBrightness(44, 85)

	t.Log("WHEN: Steam Link opens with Hue Sync off, THEN only the picture is boosted")
	server.SetState(tv.SyncBoxLightSyncEntity, "off", nil)
	require.Eventually(t, func() bool {
		state, err := client.GetState(tv.SyncBoxLightSyncEntity)
		return err == nil && state != nil && state.State == "off"
	}, stateWaitTimeout, statePollInterval)
	writes := syncBoxBrightnessWrites(server)
	server.SetState(tv.AppleTVEntity, "playing", steamLink)
	assertBrightness(50, 85)
	require.Equal(t, writes, syncBoxBrightnessWrites(server))
	sync, err := client.GetState(tv.SyncBoxLightSyncEntity)
	require.NoError(t, err)
	require.Equal(t, "off", sync.State)
}
