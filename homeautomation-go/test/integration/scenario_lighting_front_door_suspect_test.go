package integration

import (
	"context"
	"testing"

	"homeautomation/internal/plugins/lighting"
	"homeautomation/internal/testlogger"

	"github.com/stretchr/testify/require"
)

func TestScenario_FrontDoorSuspectLighting(t *testing.T) {
	server, client, stateManager, cleanup := setupTest(t)
	defer cleanup()

	// GIVEN: a fixture room follows the local front-door signal.
	suspect, err := stateManager.GetBool("isFrontDoorSuspect")
	require.NoError(t, err)
	require.False(t, suspect)
	require.NoError(t, stateManager.SetString("dayPhase", "evening"))
	server.SetState("scene.example_entry_evening", "unknown", nil)
	config := &lighting.HueConfig{Rooms: []lighting.RoomConfig{{
		HueGroup: "Example Entry", HASSAreaID: "example_entry",
		Conditions: []lighting.LightingCondition{
			{Action: "on", Variable: "isFrontDoorSuspect", Value: true},
			{Action: "off", Variable: "isFrontDoorSuspect", Value: false},
		},
	}}}
	manager := lighting.NewManager(context.Background(), client, stateManager, config, testlogger.New(), false, nil)
	require.NoError(t, manager.Start())
	defer manager.Stop()
	waitForProcessing(t, stateManager)

	// WHEN: a downstream writer raises the signal, THEN lighting recalls the scene.
	snapshot := server.ServiceCallCount()
	require.NoError(t, stateManager.SetBool("isFrontDoorSuspect", true))
	waitForServiceCallSince(t, server, snapshot, "scene", "turn_on", "the entry scene should turn on")

	// WHEN: the writer clears the signal, THEN lighting turns the room off.
	snapshot = server.ServiceCallCount()
	require.NoError(t, stateManager.SetBool("isFrontDoorSuspect", false))
	waitForServiceCallSince(t, server, snapshot, "light", "turn_off", "the entry lights should turn off")
}
