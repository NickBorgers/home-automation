package integration

import (
	"context"
	"testing"

	"homeautomation/internal/plugins/tv"
	"homeautomation/internal/testlogger"

	"github.com/stretchr/testify/require"
)

// TestScenario_UserStory_ConsoleDetectedWhenTVScreenWakesAfterSyncBox covers a console session.
//
// Story: "When I start the game console, the house knows the TV is in use, so music leaves the
// soundbar alone. The sync box can report power on before the TV screen does."
//
// INVARIANT: with the sync box on, a console input selected and the TV screen on, isTVPlaying=true,
// whatever order those three arrive in.
func TestScenario_UserStory_ConsoleDetectedWhenTVScreenWakesAfterSyncBox(t *testing.T) {
	server, client, stateManager, cleanup := setupTest(t)
	defer cleanup()

	t.Log("GIVEN: TV and sync box are off, and the sync box remembers the console input")
	server.SetState(tv.TVRemoteEntity, "off", nil)
	server.SetState(tv.SyncBoxSoftwarePowerEntity, "off", nil)
	server.SetState(tv.SyncBoxHDMIInputEntity, "Nintendoswitch", nil)

	tvMgr := tv.NewManager(context.Background(), client, stateManager, testlogger.New(), false, nil)
	tvMgr.SetBrightnessPowerOnDelay(0)
	require.NoError(t, tvMgr.Start())
	defer tvMgr.Stop()

	t.Log("WHEN: the sync box reports on before the TV screen")
	server.SetState(tv.SyncBoxSoftwarePowerEntity, "on", nil)
	client.WaitForHandlers()
	waitForBoolState(t, stateManager, "isTVon", true)
	waitForBoolState(t, stateManager, "isTVPlaying", false)

	t.Log("AND: the TV screen turns on a few seconds later, with no input change")
	server.SetState(tv.TVRemoteEntity, "on", nil)
	client.WaitForHandlers()

	t.Log("THEN: the console counts as TV playback")
	waitForBoolState(t, stateManager, "isTVPlaying", true)
}
