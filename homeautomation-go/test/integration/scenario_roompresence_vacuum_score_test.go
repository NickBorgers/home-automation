package integration

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"homeautomation/internal/plugins/roompresence"
	"homeautomation/internal/testlogger"
	"homeautomation/pkg/occupancy"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// GIVEN a person is asleep in the bedroom, and the robot vacuum cleans the hall outside it
// WHEN Frigate calls the robot a person in the bedroom doorway, with a middling score
// THEN the sleeper's token stays in the bedroom and the hall stays empty
// AND a person who then comes out of the bedroom, with a high score, still counts
//
// INVARIANT: near the robot, a new track needs a high score before it moves or makes a token.
func TestScenario_RoomPresence_VacuumWithMiddlingScoreIsNotAPerson(t *testing.T) {
	server, client, stateMgr, baseCleanup := setupTest(t)
	defer baseCleanup()
	cfg, err := roompresence.LoadConfig(filepath.Join("..", "..", "internal", "plugins", "roompresence",
		"testdata", "example_config.yaml"))
	require.NoError(t, err)
	cfg.VacuumMinScore = 0.9
	hub := occupancy.NewHub()
	mgr := roompresence.NewManager(t.Context(), client, stateMgr, cfg, "", testlogger.New(), false, nil)
	mgr.SetOccupancy(hub)
	require.NoError(t, mgr.Start())
	defer mgr.Stop()
	require.Eventually(t, func() bool { return server.MQTTSubscriptionCount() == 2 }, 5*time.Second, 10*time.Millisecond)

	publish := func(typ, id string, score float64) {
		t.Helper()
		zones := []string{"hall_to_bedroom", "hall"}
		payload, err := json.Marshal(map[string]interface{}{"type": typ, "after": map[string]interface{}{
			"id": id, "camera": "cam_hall", "label": "person", "top_score": score,
			"entered_zones": zones, "current_zones": []string{"hall"}, "false_positive": false,
		}})
		require.NoError(t, err)
		require.Equal(t, 1, server.PublishMQTT("frigate/events", string(payload)))
	}

	t.Log("GIVEN: a person is asleep in the bedroom, and the robot is in the hall")
	server.SetState("binary_sensor.example_bed_presence", "on", nil)
	require.Eventually(t, func() bool { return mgr.Occupied("bedroom") }, 5*time.Second, 10*time.Millisecond)
	hub.SetVacuum("hall")

	t.Log("WHEN: Frigate calls the robot a person")
	publish("update", "robot", 0.85)
	publish("end", "robot", 0.85)

	t.Log("THEN: the sleeper stays in the bedroom, and the hall is empty")
	require.Eventually(t, func() bool { return len(mgr.GetShadowState().Outputs.RecentTracks) == 1 },
		5*time.Second, 10*time.Millisecond, "the robot's track has ended")
	assert.True(t, mgr.Occupied("bedroom"))
	assert.False(t, mgr.Occupied("hall"))

	t.Log("AND: a real person who comes out counts")
	publish("update", "person", 0.95)
	require.Eventually(t, func() bool { return mgr.Occupied("hall") }, 5*time.Second, 10*time.Millisecond)
}
