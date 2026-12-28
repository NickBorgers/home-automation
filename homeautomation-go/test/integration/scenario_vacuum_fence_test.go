package integration

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ============================================================================
// Vacuum Fencing and Stranded Robot Scenario Tests
//
// User story:
//   "The robot never drives through a sleeper's room. When it plans its own
//    way around something, it must still stay out. If it ends up there, it
//    goes home at once. It is never left standing in the house."
//
// Same example house as scenario_vacuum_test.go. The dock is in the lounge.
// The way from the bedroom home is bedroom, hall, kitchen, lounge.
//
// INVARIANTS:
//   - Before the run starts, the doors from reachable rooms into no-enter
//     rooms get Valetudo virtual walls. The owner's own restrictions stay.
//   - A robot found in a no-enter room makes the scheduler react at once.
//   - A robot left standing with no run is sent home as soon as its way home
//     enters no room it must keep out of.
//   - When the run ends, the owner's restrictions are back exactly.
// ============================================================================

const vacuumRestrictionsPath = "/api/v2/robot/capabilities/CombinedVirtualRestrictionsCapability"

// vacuumOwnerZone is the owner's own restriction: one no-go zone, no walls.
const vacuumOwnerZone = `{"virtualWalls":[],"restrictedZones":[{"type":"regular","points":{"pA":{"x":3005,"y":4150},` +
	`"pB":{"x":3085,"y":4150},"pC":{"x":3085,"y":4205},"pD":{"x":3005,"y":4205}}}]}`

// walkFromHallOntoPorch sends the Frigate events of the person in the hall walking out onto the porch.
func (v *vacuumScenario) walkFromHallOntoPorch() {
	publishFrigate(v.t, v.server, "update", "p", "cam_hall", []string{"hall_to_kitchen", "hall", "hall_to_porch"},
		"hall_to_porch")
	publishFrigate(v.t, v.server, "end", "p", "cam_hall", []string{"hall_to_kitchen", "hall", "hall_to_porch"},
		"hall_to_porch")
	require.Eventually(v.t, func() bool {
		occ, known := v.hub.Occupied("hall")
		return !occ && known
	}, 5*time.Second, 10*time.Millisecond, "room presence publishes the hall as clear")
}

// GIVEN the study is dirty and master is asleep in the bedroom
// WHEN the run starts, and the robot's own path planner takes it into the bedroom
// THEN the bedroom door was walled before the run, and the robot is sent home at once; when it docks, the
// owner's zone is all that is left
func TestScenario_Vacuum_OffRouteIntoNoEnterRoomGoesHome(t *testing.T) {
	v := setupVacuumScenario(t, map[string]time.Duration{"study": 30 * time.Hour}, nil)
	v.server.SetState("input_text.vacuum_fence_saved", "", map[string]interface{}{"max": float64(255)})
	v.waitClient("input_text.vacuum_fence_saved", "")
	v.robot.SetRestrictions(vacuumOwnerZone)

	t.Log("GIVEN: master is asleep")
	v.server.SetState("input_boolean.master_asleep", "on", map[string]interface{}{})
	waitForBoolState(t, v.sm, "isMasterAsleep", true)

	t.Log("WHEN: the run for the study starts")
	v.startRun()
	assert.Equal(t, []string{"study"}, v.out().Run.Targets)
	assert.Equal(t, []string{"[3]"}, v.segmentCleans())

	t.Log("THEN: the bedroom door was walled first, and the owner's zone stayed")
	var puts []string
	for _, c := range v.robot.Commands() {
		puts = append(puts, c.Path)
	}
	require.GreaterOrEqual(t, len(puts), 2)
	assert.Equal(t, vacuumRestrictionsPath, puts[0], "the walls go up before anything else")
	// hall_bedroom spans [10,6]-[10,7]; 0.25 m past each jamb is [10,5.75]-[10,7.25], or x 1000 cm, y 1425..1275 cm.
	assert.JSONEq(t, `{"virtualWalls":[{"points":{"pA":{"x":1000,"y":1425},"pB":{"x":1000,"y":1275}}}],`+
		`"restrictedZones":[{"type":"regular","points":{"pA":{"x":3005,"y":4150},"pB":{"x":3085,"y":4150},`+
		`"pC":{"x":3085,"y":4205},"pD":{"x":3005,"y":4205}}}]}`, v.robot.Restrictions())
	assert.Equal(t, `{"w":[],"z":[["r",3005,4150,3085,4205]]}`,
		v.server.GetState("input_text.vacuum_fence_saved").State, "the owner's set is saved before the walls go up")
	assert.Equal(t, []string{"hall_bedroom"}, v.out().Run.FencedDoors)

	t.Log("WHEN: the robot leaves the dock and its own path planner takes it into the bedroom")
	v.step("lounge", 99)
	v.step("bedroom", 98)

	t.Log("THEN: it is sent home at once")
	assert.Equal(t, []string{"home"}, v.basicActions())
	run := v.out().Run
	require.NotNil(t, run)
	assert.Contains(t, run.AbortReason, "robot is in bedroom, which is off limits")

	t.Log("WHEN: it drives home and docks")
	v.robot.SetStatus("returning", "none")
	v.step("hall", 97)
	v.step("kitchen", 96)
	v.robot.SetStatus("docked", "none")
	v.step("lounge", 96)
	v.step("lounge", 96)

	t.Log("THEN: the run ended as aborted, the study stays dirty, and only the owner's zone is left")
	last := v.out().LastRun
	require.NotNil(t, last)
	assert.Equal(t, "aborted", last.Outcome)
	assert.Equal(t, "on", v.server.GetState("input_boolean.vacuum_dirty_study").State)
	var got, want map[string]any
	require.NoError(t, json.Unmarshal([]byte(v.robot.Restrictions()), &got))
	require.NoError(t, json.Unmarshal([]byte(vacuumOwnerZone), &want))
	assert.Equal(t, want, got)
	waitForServerState(t, v.server, "input_text.vacuum_fence_saved", "")
}

// GIVEN the study is dirty and the fence helper reads "unknown" at startup (a helper just created and never set)
// WHEN time passes through and then past the grace period
// THEN no run starts while the helper reads unknown within the grace,
//
//	and a run starts once the grace has elapsed
func TestScenario_Vacuum_FenceHelperUnknownBlocksUntilGrace(t *testing.T) {
	const cfg = `    fence_helper_grace: 2s
    settle: 1s
`
	v := setupVacuumScenarioWith(t, map[string]time.Duration{"study": 30 * time.Hour}, nil, cfg, nil)
	v.server.SetState("input_text.vacuum_fence_saved", "unknown", map[string]interface{}{"max": float64(255)})
	v.waitClient("input_text.vacuum_fence_saved", "unknown")

	t.Log("GIVEN: the study is dirty and the fence helper reads unknown")
	v.markDirty("study")
	v.tick()

	t.Log("WHEN: 1 second passes: the study has settled, but the 2-second grace is not over")
	v.advance(time.Second)
	plan := v.out().Plan
	require.NotNil(t, plan)
	assert.Contains(t, plan.Reason, "is unknown; waiting", "plan says why the run is held")
	assert.Nil(t, v.out().Run, "no run while helper reads unknown within the grace")

	t.Log("WHEN: 3 more seconds pass (past the 2-second grace)")
	v.advance(3 * time.Second)

	t.Log("THEN: a run starts")
	require.NotNil(t, v.out().Run, "plan: %+v", v.out().Plan)
	assert.Equal(t, []string{"study"}, v.out().Run.Targets)
}

// GIVEN no run is tracked and the robot stands idle in the bedroom, away from the dock, with the flag
// resumable
// WHEN ten minutes pass while someone sleeps in the hall, on its way home, and then the sleeper wakes up
// THEN it stays put while the way is blocked and is sent home as soon as the way is clear
func TestScenario_Vacuum_StrandedRobotIsSentHome(t *testing.T) {
	v := setupVacuumScenarioWith(t, nil, nil, "    sleepers:\n      - {state: isMasterAsleep, rooms: [hall]}\n", nil)
	v.setHomeBool("input_boolean.master_asleep", "isMasterAsleep", true)
	v.tick()

	t.Log("GIVEN: the robot stands idle in the bedroom with no run")
	v.moveTo("bedroom", 60)
	v.robot.SetStatus("idle", "resumable")
	v.tick()
	require.Nil(t, v.out().Run)

	t.Log("WHEN: ten minutes pass with a sleeper in the hall")
	for i := 0; i < 20; i++ {
		v.advance(30 * time.Second)
	}

	t.Log("THEN: it stays put")
	assert.Empty(t, v.basicActions())

	t.Log("WHEN: the sleeper wakes up")
	v.setHomeBool("input_boolean.master_asleep", "isMasterAsleep", false)
	v.tick()

	t.Log("THEN: it is sent home")
	assert.Equal(t, []string{"home"}, v.basicActions())
}

func TestScenario_Vacuum_StrandedRobotWaitsForOccupiedDock(t *testing.T) {
	v := setupVacuumScenario(t, nil, nil)

	t.Log("GIVEN: someone stops a manual run away from the dock and stays in the dock room")
	v.startManualRun("hall", 80, "4")
	v.occupy("lounge")
	v.robot.SetStatus("idle", "none")
	v.tick()
	v.tick()
	require.Nil(t, v.out().Run)
	v.tick()

	t.Log("WHEN: ten minutes pass with the dock room still occupied")
	v.advance(10 * time.Minute)

	t.Log("THEN: it stays put even though transit through occupied rooms is allowed by default")
	assert.Empty(t, v.basicActions())

	t.Log("WHEN: the occupant moves to the kitchen on the way home")
	v.occupy("kitchen")
	v.tick()

	t.Log("THEN: it is sent home; the occupied intermediate room does not block transit")
	assert.Equal(t, []string{"home"}, v.basicActions())
}
