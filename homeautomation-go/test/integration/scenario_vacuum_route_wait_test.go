package integration

import (
	"testing"
	"time"

	"homeautomation/pkg/occupancy"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ============================================================================
// Vacuum Route Blocked Wait Scenario Tests
//
// User story:
//   "When someone crosses the robot's way for a few seconds, the robot should wait for them, then carry on.
//    It should not go home and start again from the dock, so we do not hear start, stop, start all evening."
//
// Same example house as scenario_vacuum_test.go. The dock is in the lounge.
//
// INVARIANTS:
//   - A run whose route is blocked by an occupied area, with the way home blocked too, pauses the robot.
//   - If the area clears within route_blocked_wait (default 5m), the robot resumes and the run is not aborted.
//   - If it stays blocked longer, the run aborts and eventually tries home despite stale occupancy.
// ============================================================================

const vacuumBasicControl = "/api/v2/robot/capabilities/BasicControlCapability"

// basicActions lists the basic control actions (pause, start, home) the robot received, in order.
func (v *vacuumScenario) basicActions() []string {
	var out []string
	for _, c := range v.robot.Commands() {
		if c.Path == vacuumBasicControl {
			out = append(out, c.Body["action"].(string))
		}
	}
	return out
}

// clearOccupancy publishes every area as empty.
func (v *vacuumScenario) clearOccupancy() {
	areas := map[string]occupancy.Status{}
	for _, a := range v.hub.Areas() {
		areas[a] = occupancy.Status{}
	}
	v.hub.Publish(areas)
}

// GIVEN a run of the lounge and then the study, the robot cleaning the study
// WHEN a person crosses the kitchen and leaves again within seconds
// THEN the robot pauses, then resumes by itself; the run is not aborted and still completes both rooms
func TestScenario_Vacuum_BriefBlockResumesRun(t *testing.T) {
	v := setupVacuumScenario(t, nil, nil)
	v.markDirty("lounge", "study")
	v.startRun()
	require.Equal(t, []string{"lounge", "study"}, v.out().Run.Targets)
	v.step("lounge", 99)
	v.step("lounge", 98)
	v.step("study", 97)
	v.robot.ClearCommands()

	t.Log("WHEN: a person walks into the kitchen, so the way home is blocked")
	v.walkIntoKitchen()
	v.tick()
	require.Equal(t, []string{"pause"}, v.basicActions())
	v.robot.SetStatus("paused", "resumable")
	assert.True(t, v.out().Run.Paused)

	t.Log("AND: they leave 3 seconds later; the next poll sees the way clear")
	v.clearOccupancy()
	v.advance(3 * time.Second)

	t.Log("THEN: the robot resumes cleaning; it does not go home and the run is not aborted")
	assert.Equal(t, []string{"pause", "start"}, v.basicActions())
	assert.False(t, v.out().Run.Paused)
	assert.False(t, v.out().Run.Aborted)
	assert.Equal(t, "cleared", v.out().Run.BlockedReturnOutcome)
	v.robot.SetStatus("cleaning", "segment")

	t.Log("AND: the run carries on and completes both rooms")
	v.step("study", 93)
	v.step("study", 91)
	v.step("study", 88)
	v.robot.SetStatus("returning", "none")
	v.step("study", 84)
	v.robot.SetStatus("docked", "none")
	v.step("lounge", 83)
	v.step("lounge", 83)
	waitForServerState(t, v.server, "input_boolean.vacuum_dirty_lounge", "off")
	waitForServerState(t, v.server, "input_boolean.vacuum_dirty_study", "off")
	assert.Equal(t, "completed", v.out().LastRun.Outcome)
	assert.NotContains(t, v.basicActions(), "home", "never sent home mid-run")
}

// GIVEN a run of the hall and then the porch, where the porch is quiet for the kitchen
// WHEN a person crosses the kitchen while the robot cleans the hall, and leaves again within seconds
// THEN the porch being within earshot counts as a block by an occupied area: the robot waits, not aborts,
// and resumes once the kitchen is clear
func TestScenario_Vacuum_BriefQuietForBlockResumesRun(t *testing.T) {
	rooms := `    rooms:
      lounge:  {segment_id: "1", full: 24h}
      kitchen: {segment_id: "2", full: 24h}
      study:   {segment_id: "3", full: 24h}
      hall:    {segment_id: "4", full: 24h}
      bedroom: {segment_id: "5", full: 24h}
      porch:   {segment_id: "6", full: 24h, quiet_for: [kitchen]}
`
	v := setupVacuumScenarioWith(t, nil, nil, rooms, nil)
	v.markDirty("hall", "porch")
	v.startRun()
	require.Equal(t, []string{"hall", "porch"}, v.out().Run.Targets)
	v.step("hall", 97)
	v.robot.ClearCommands()

	t.Log("WHEN: a person walks into the kitchen: the porch must not be cleaned, and the way home is blocked")
	v.walkIntoKitchen()
	v.tick()
	require.Equal(t, []string{"pause"}, v.basicActions())
	v.robot.SetStatus("paused", "resumable")
	assert.Contains(t, v.out().Run.AbortReason, "within earshot of area kitchen")
	assert.True(t, v.out().Run.Paused)
	assert.False(t, v.out().Run.Aborted, "an earshot block comes from an occupied area: wait, do not abort")

	t.Log("AND: they leave 3 seconds later")
	v.clearOccupancy()
	v.advance(3 * time.Second)

	t.Log("THEN: the robot resumes the run")
	assert.Equal(t, []string{"pause", "start"}, v.basicActions())
	assert.False(t, v.out().Run.Paused)
	assert.False(t, v.out().Run.Aborted)
}

// GIVEN a run of the study, paused because a person stands in the kitchen, on the way home
// WHEN they stay longer than route_blocked_wait (5m), and then leave
// THEN the run aborts as before: the robot goes home once the way is clear, and the room stays dirty
func TestScenario_Vacuum_LongBlockStillAborts(t *testing.T) {
	v := setupVacuumScenario(t, nil, nil)
	v.markDirty("study")
	v.startRun()
	require.Equal(t, []string{"study"}, v.out().Run.Targets)
	v.step("study", 97)
	v.robot.ClearCommands()

	t.Log("GIVEN: a person walks into the kitchen and the robot pauses")
	v.walkIntoKitchen()
	v.tick()
	require.Equal(t, []string{"pause"}, v.basicActions())
	v.robot.SetStatus("paused", "resumable")

	t.Log("WHEN: they stay for 4 minutes: the robot keeps waiting")
	v.advance(4 * time.Minute)
	assert.Equal(t, []string{"pause"}, v.basicActions())
	assert.False(t, v.out().Run.Aborted)

	t.Log("AND: past 5 minutes the run gives up, and then the person leaves")
	v.advance(2 * time.Minute)
	assert.True(t, v.out().Run.Aborted)
	assert.Equal(t, []string{"pause"}, v.basicActions(), "still blocked: no way home yet")
	v.clearOccupancy()
	v.advance(3 * time.Second)

	t.Log("THEN: the robot goes home, and the run ends aborted with its rooms dirty")
	assert.Equal(t, []string{"pause", "home"}, v.basicActions())
	v.robot.SetStatus("docked", "none")
	v.step("lounge", 90)
	v.step("lounge", 90)
	assert.Equal(t, "aborted", v.out().LastRun.Outcome)
	assert.Equal(t, "on", v.server.GetState("input_boolean.vacuum_dirty_study").State)
}

// GIVEN a run paused because occupied space blocks both its work and return routes
// WHEN occupancy remains blocked past the normal wait and the configured eventual-return bound
// THEN the run aborts and makes one best-effort home attempt despite occupancy; it does not repeat the command
func TestScenario_Vacuum_PersistentBlockEventuallyReturnsHome(t *testing.T) {
	v := setupVacuumScenarioWith(t, nil, nil, "    route_blocked_wait: 2m\n    blocked_return_after: 4m\n", nil)
	v.markDirty("study")
	v.startRun()
	require.Equal(t, []string{"study"}, v.out().Run.Targets)
	v.step("study", 97)
	v.robot.ClearCommands()

	t.Log("GIVEN: occupied space blocks the remaining route and the way home")
	v.walkIntoKitchen()
	v.tick()
	require.Equal(t, []string{"pause"}, v.basicActions())
	v.robot.SetStatus("paused", "resumable")
	require.NotNil(t, v.out().Run.BlockedReturnAt)
	assert.Equal(t, "waiting", v.out().Run.BlockedReturnOutcome)
	assert.Contains(t, v.out().Run.BlockedReturnReason, "occupied or unknown")

	t.Log("WHEN: the normal two-minute grace expires, but the four-minute return bound has not")
	v.advance(3 * time.Minute)
	assert.True(t, v.out().Run.Aborted)
	assert.Equal(t, []string{"pause"}, v.basicActions())
	assert.Equal(t, "waiting", v.out().Run.BlockedReturnOutcome)

	t.Log("THEN: at the bound the robot gets one home command even though occupancy remains blocked")
	v.advance(2 * time.Minute)
	assert.Equal(t, []string{"pause", "home"}, v.basicActions())
	assert.Equal(t, "sent", v.out().Run.BlockedReturnOutcome)
	v.advance(time.Minute)
	assert.Equal(t, []string{"pause", "home"}, v.basicActions(), "home is not repeatedly issued")
}

// GIVEN an owned run aborts while its way home is clear, but the acknowledged home command has no observed effect
// WHEN the still-cleaning robot later reaches a room whose return route is blocked by occupancy
// THEN it is paused and the bounded-return policy starts from that late block
func TestScenario_Vacuum_AcknowledgedHomeStillCleaningThenReturnBlocked(t *testing.T) {
	v := setupVacuumScenarioWith(t, nil, nil, "    route_blocked_wait: 2m\n    blocked_return_after: 4m\n", nil)
	v.markDirty("hall", "bedroom")
	v.startRun()
	require.Equal(t, []string{"hall", "bedroom"}, v.out().Run.Targets)
	v.step("hall", 97)
	v.robot.ClearCommands()

	t.Log("GIVEN: occupancy blocks the remaining work, but the way home is initially clear")
	areas := map[string]occupancy.Status{}
	for _, area := range v.hub.Areas() {
		areas[area] = occupancy.Status{}
	}
	areas["bedroom"] = occupancy.Status{Occupied: true}
	v.hub.Publish(areas)
	v.tick()
	require.Equal(t, []string{"home"}, v.basicActions())
	assert.True(t, v.out().Run.Aborted)
	v.robot.SetStatus("cleaning", "segment") // HTTP acknowledgement did not result in a return transition

	t.Log("AND: the HTTP-successful home command is not reflected in robot state; it keeps cleaning into the blocked area")
	areas["bedroom"] = occupancy.Status{}
	areas["kitchen"] = occupancy.Status{Occupied: true}
	v.hub.Publish(areas)
	v.step("bedroom", 96)

	t.Log("THEN: the robot is paused and the late return block gets its own bounded-return deadline")
	require.Equal(t, []string{"home", "pause"}, v.basicActions())
	require.NotNil(t, v.out().Run.BlockedReturnAt)
	assert.Equal(t, "waiting", v.out().Run.BlockedReturnOutcome)
	assert.Contains(t, v.out().Run.BlockedReturnReason, "occupied or unknown")

	t.Log("AND: once the route clears before the deadline, another home command is allowed")
	v.robot.SetStatus("paused", "resumable")
	v.clearOccupancy()
	v.advance(time.Minute)
	assert.Equal(t, []string{"home", "pause", "home"}, v.basicActions())
	assert.Equal(t, "sent", v.out().Run.BlockedReturnOutcome)
}

// GIVEN an occupancy block outlasts the wait and the robot returns home with the study unfinished
// WHEN the blocked area becomes available after the aborted run has ended
// THEN no run starts at once: the lounge it finished is credited, the study waits for its backoff, and then
// starts through the normal start gate
func TestScenario_Vacuum_AbortedOccupancyRunBacksOffItsRoom(t *testing.T) {
	v := setupVacuumScenarioWith(t, nil, nil, "    route_blocked_wait: 1m\n"+
		"    blocked_return_after: 2m\n", nil)
	v.markDirty("study", "lounge")
	v.startRun()
	require.Equal(t, []string{"lounge", "study"}, v.out().Run.Targets)
	v.step("lounge", 97)
	v.step("lounge", 95)
	v.step("study", 94)
	v.step("study", 93)
	v.step("study", 92)
	require.Equal(t, "study", v.out().Run.Current)
	v.robot.ClearCommands()

	t.Log("GIVEN: occupancy stays blocked until the run aborts and makes its bounded return attempt")
	v.walkIntoKitchen()
	v.tick()
	v.robot.SetStatus("paused", "resumable")
	v.advance(3 * time.Minute)
	require.Equal(t, []string{"pause", "home"}, v.basicActions())
	v.robot.SetStatus("docked", "none")
	v.moveTo("lounge", 90)
	v.tick()
	v.tick()
	require.Nil(t, v.out().Run)
	require.Equal(t, "aborted", v.out().LastRun.Outcome)
	require.Equal(t, []string{"lounge"}, v.out().LastRun.Done)
	endedAt := v.clk.Now()
	v.robot.ClearCommands()

	t.Log("WHEN: the occupied route clears after the run has ended")
	v.clearOccupancy()
	v.tick()

	t.Log("THEN: the study waits for its backoff; nothing starts, however the occupancy flaps")
	require.Len(t, v.out().Backoff, 1)
	assert.Equal(t, "study", v.out().Backoff[0].Room)
	assert.Equal(t, endedAt.Add(15*time.Minute), v.out().Backoff[0].BackoffUntil)
	assert.Contains(t, v.out().Backoff[0].Reason, "occupied or unknown")
	v.advance(30 * time.Second)
	v.walkIntoKitchen()
	v.tick()
	v.clearOccupancy()
	v.tick()
	v.advance(14 * time.Minute)
	assert.Empty(t, v.segmentCleans(), "no run starts during the study's backoff")
	assert.Nil(t, v.out().Plan.PendingSince)

	t.Log("AND: after the backoff the study goes through the normal start gate")
	v.advance(30 * time.Second)
	require.Equal(t, []string{"study"}, v.out().Plan.Rooms)
	require.NotNil(t, v.out().Plan.PendingSince)
	v.advance(9 * time.Minute)
	assert.Empty(t, v.segmentCleans(), "the plan has not held for stable_for yet")
	v.advance(time.Minute)
	require.NotNil(t, v.out().Run)
	assert.Equal(t, []string{"study"}, v.out().Run.Targets)
	assert.Len(t, v.segmentCleans(), 1)
}
