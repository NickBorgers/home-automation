package integration

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ============================================================================
// Vacuum Earshot Open-Region Scenario Tests (scheduler.control: proximity)
//
// User story:
//   "Sound travels. Two rooms with no door between them are one room for
//    noise. When a person one door from one of them would hear the robot
//    there, they hear it in the other one too. So do not clean the far end of
//    an open space while somebody is one door from its near end."
//
// Same example house as scenario_vacuum_test.go. Room presence and the
// scheduler share one clock.
//
//   study | hall    | bedroom      The dock is in the lounge. The lounge and
//   ------+---------+              the kitchen are one open space. Every other
//   lounge| kitchen |              room is behind a door. The hall is one door
//         (porch north of hall)    from the kitchen. The study is one door
//                                  from the lounge.
//
// INVARIANTS:
//   - A room is heard wherever the house map says a room of its open space is
//     heard: in that space, and one door from any room of it.
//   - quiet_for and ignore_for stay the room's own. A room of the open space
//     that must be cleaned near a sleeper needs its own ignore_for, and then
//     waits for near_sleeper_delay like the room next to it.
//   - A room behind a door is not widened: one door still ends earshot.
//   - A run that is going follows the same earshot: a person one door from
//     the open space lets the robot finish the room and drops the rest.
//   - With control: legacy the scheduler decides as before.
// ============================================================================

// personStaysInHall walks a person into the hall and lets the camera see them for 20 seconds, so they are a
// confirmed listener.
func (v *vacuumScenario) personStaysInHall() {
	v.t.Helper()
	v.enterHall()
	v.stayInHall(20 * time.Second)
	require.Equal(v.t, "confirmed", v.listener("presence:hall").Confidence)
}

// GIVEN the lounge and the kitchen are one open space, and the hall is one door from the kitchen
// WHEN a person stays in the hall, and the lounge and the study are dirty
// THEN the lounge does not start: the person hears the kitchen, so they hear the lounge
// AND the study, behind a door from the lounge, starts: a door still ends earshot
func TestScenario_Vacuum_EarshotOpenRegion_ListenerOneDoorFromOpenSpaceBlocksAllOfIt(t *testing.T) {
	v := setupProximityScenario(t, proximityControl, nil)
	v.quiet()

	t.Log("WHEN: a person stays in the hall, and the lounge is dirty")
	v.personStaysInHall()
	v.markDirty("lounge")
	v.tick()

	t.Log("THEN: the lounge is in earshot of the hall, like the kitchen, and nothing starts")
	assert.Equal(t, "within earshot of presence:hall", v.skipReason("lounge"))
	lounge := v.verdict("lounge")
	assert.False(t, lounge.Eligible)
	assert.Equal(t, []string{"presence:hall"}, lounge.HeardBy)
	hears := v.listener("presence:hall").Hears
	assert.Contains(t, hears, "kitchen")
	assert.Contains(t, hears, "lounge")
	assert.NotContains(t, hears, "study", "the study is behind a door from the open space")
	v.stayInHall(3 * time.Minute)
	v.assertNothingStarted()

	t.Log("WHEN: the study is dirty too")
	v.markDirty("study")
	v.tick()

	t.Log("THEN: the run for the study starts, without the lounge")
	require.NotNil(t, v.out().Run, "the run started: %+v", v.out().Plan)
	assert.Equal(t, []string{"study"}, v.out().Run.Targets)
	assert.Equal(t, "within earshot of presence:hall", v.skipReason("lounge"))
}

// earshotSleeperConfig has a sleeper in the study, one door from the lounge. The lounge and the kitchen both
// say that the sleeper does not hear them.
const earshotSleeperConfig = `    rooms:
      lounge:  {segment_id: "1", full: 24h, ignore_for: [study]}
      kitchen: {segment_id: "2", full: 24h, ignore_for: [study]}
      study:   {segment_id: "3", full: 24h}
      hall:    {segment_id: "4", full: 24h}
      bedroom: {segment_id: "5", full: 24h}
      porch:   {segment_id: "6", full: 24h}
    sleepers:
      - {state: isMasterAsleep, rooms: [study]}
` + proximityControl

const earshotSleeperReason = "within earshot of sleeper:isMasterAsleep: ignore_for waits for near_sleeper_delay"

// GIVEN a sleeper in the study, one door from the lounge; the lounge and the kitchen have ignore_for: [study]
// WHEN the household falls asleep and the kitchen is dirty
// THEN the kitchen waits for near_sleeper_delay, as the lounge does: it is one open space with the lounge
// AND when the delay is over, the kitchen is eligible with no input change, and starts after settle
func TestScenario_Vacuum_EarshotOpenRegion_RoomOfOpenSpaceWaitsForNearSleeperDelay(t *testing.T) {
	v := setupProximityScenario(t, earshotSleeperConfig, nil)
	v.server.SetState("input_text.vacuum_fence_saved", "", map[string]interface{}{"max": float64(255)})
	v.waitClient("input_text.vacuum_fence_saved", "")
	v.setHomeBool("input_boolean.master_asleep", "isMasterAsleep", true)
	v.quiet()
	require.True(t, v.verdict("lounge").Eligible, "ignore_for takes the lounge out of the sleeper's earshot")
	require.True(t, v.verdict("kitchen").Eligible, "and the kitchen, by its own ignore_for")

	t.Log("WHEN: the household falls asleep, and the kitchen is dirty")
	v.everyoneFallsAsleep()
	v.markDirty("kitchen")
	v.tick()

	t.Log("THEN: nothing starts: during the delay the sleeper hears the kitchen like the lounge")
	v.assertNothingStarted()
	assert.Equal(t, earshotSleeperReason, v.skipReason("kitchen"))
	assert.Equal(t, earshotSleeperReason, v.verdict("lounge").Reason)
	assert.Contains(t, v.listener("sleeper:isMasterAsleep").Hears, "kitchen")

	t.Log("AND: just under 30 minutes later the kitchen still waits")
	v.advance(29 * time.Minute)
	v.advance(59 * time.Second)
	v.assertNothingStarted()
	assert.Equal(t, earshotSleeperReason, v.skipReason("kitchen"))

	t.Log("WHEN: the delay is over, with no input change")
	v.advance(time.Second)

	t.Log("THEN: the kitchen is eligible, and starts by itself when settle is over")
	assert.True(t, v.verdict("kitchen").Eligible)
	assert.Contains(t, v.skipReason("kitchen"), "settle")
	v.advance(119 * time.Second)
	v.assertNothingStarted()
	v.advance(time.Second)
	require.NotNil(t, v.out().Run, "the run started: %+v", v.out().Plan)
	assert.Equal(t, []string{"kitchen"}, v.out().Run.Targets)
}

// GIVEN the robot cleans the lounge, with the study still to do
// WHEN a person comes into the hall, one door from the kitchen, and stays
// THEN the robot is not stopped: the person is not in the open space. It finishes the lounge
// AND the rest of the run is dropped, because the person hears the lounge through the kitchen
func TestScenario_Vacuum_EarshotOpenRegion_ListenerOneDoorFromOpenSpaceDropsRestOfRun(t *testing.T) {
	v := setupInterruptScenario(t, proximityControl)
	v.markDirty("lounge", "study")
	v.startInterruptRun()
	require.Equal(t, []string{"lounge", "study"}, v.out().Run.Targets)
	v.step("lounge", 98)
	require.Equal(t, "lounge", v.out().Run.Current)
	v.robot.ClearCommands()

	t.Log("WHEN: a person comes into the hall and stays")
	v.enterHall()
	v.stayInHall(30 * time.Second)
	l := v.listener("presence:hall")
	require.True(t, l.Fresh)

	t.Log("THEN: the robot is not stopped, but the run will end after the lounge")
	assert.Contains(t, l.Hears, "lounge")
	assert.Empty(t, v.basicActions(), "a person one door from the open space does not stop the robot")
	assert.Equal(t, "cleaning", v.out().Run.Phase)
	assert.Contains(t, v.out().Run.RestDropped, "presence:hall hears room lounge")

	t.Log("WHEN: the robot finishes the lounge and is seen cleaning in the study for next_room_dwell")
	v.step("study", 95)
	v.step("study", 94)
	v.step("study", 93)

	t.Log("THEN: the robot is sent home; the lounge is credited and the study stays dirty")
	assert.Equal(t, []string{"home"}, v.basicActions())
	v.dockAndEnd()
	assert.Equal(t, "shortened", v.out().LastRun.Outcome)
	assert.Equal(t, []string{"lounge"}, v.out().LastRun.Done)
	assert.Empty(t, v.backoffRooms(), "dropping the rest of a batch is not a failed attempt")
}

// GIVEN scheduler.control is legacy, the default
// WHEN a person stays in the hall, and the lounge is dirty
// THEN the legacy rules decide, as before: the lounge starts after stable_for
// AND shadow state shows that the model would not allow the lounge
func TestScenario_Vacuum_EarshotOpenRegion_LegacyControlUnchanged(t *testing.T) {
	v := setupProximityScenario(t, "", nil)
	v.quiet()

	t.Log("WHEN: a person stays in the hall, and the lounge is dirty")
	v.personStaysInHall()
	v.markDirty("lounge")
	v.tick()

	t.Log("THEN: the model would not allow the lounge, and the legacy rules do")
	assert.NotContains(t, v.proximity().ProximityWouldAllow, "lounge")
	assert.Contains(t, v.proximity().LegacyWouldAllow, "lounge")
	assert.Empty(t, v.skipReason("lounge"))

	t.Log("AND: the run for the lounge starts by the legacy start gate")
	v.stayInHall(10 * time.Minute)
	require.NotNil(t, v.out().Run, "the run started: %+v", v.out().Plan)
	assert.Equal(t, []string{"lounge"}, v.out().Run.Targets)
}
