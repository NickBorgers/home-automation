package integration

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ============================================================================
// Vacuum Robot-In-View Scenario Tests (scheduler.control: proximity)
//
// User story:
//   "In the dark, a camera that has the robot in view sometimes reports a
//    person who is not there. The sightings are short and come in bursts.
//    They must not pause the robot or shorten its run. A person who really
//    comes into the robot's room and stays must still pause it."
//
// Same example house as scenario_vacuum_test.go. Room presence and the
// scheduler share one clock.
//
//   study | hall    | bedroom      The dock is in the lounge. The lounge and
//   ------+---------+              the kitchen are one open space. Every other
//   lounge| kitchen |              room is behind a door. Cameras see the
//         (porch north of hall)    lounge, the kitchen and the hall.
//
// INVARIANTS (while a run is tracked):
//   - A camera sighting in the robot's own space counts only after it went
//     on without a break for interrupt.robot_view_confirm (default 20s).
//     Short sightings with breaks between them do not add up.
//   - It also counts when a camera saw a person in an area outside that
//     space a moment ago: a person who walks in was seen on the way.
//   - The robot's space is its room and the rooms joined to it by openings.
//     A sighting in a space the robot is not in counts as before.
//   - A sleeper and a variable listener count as before.
//   - robot_view_confirm: 0 turns the rule off. robot_view_only_when limits
//     it to the time a state variable has a value.
//   - With no run, the rule does not apply.
// ============================================================================

const robotViewHoldLog = "Vacuum holds back a camera sighting while the robot is in view"

// blipInHall is one short person sighting on the hall camera: a new Frigate track that lasts d and ends.
func (v *vacuumScenario) blipInHall(id string, d time.Duration) {
	v.t.Helper()
	v.blip(id, "cam_hall", hallZones, "hall", d)
}

// blip is one short person sighting on a camera: a new Frigate track in the area that lasts d and ends.
func (v *vacuumScenario) blip(id, cam string, zones []string, area string, d time.Duration) {
	v.t.Helper()
	publishFrigate(v.t, v.server, "new", id, cam, []string{})
	publishFrigate(v.t, v.server, "update", id, cam, zones, area)
	v.waitSeen(area)
	v.sched.TickForTest(false)
	v.clk.Advance(d)
	publishFrigate(v.t, v.server, "end", id, cam, zones, area)
	v.waitSeen(area)
	v.sched.TickForTest(false)
}

// GIVEN the robot cleans the hall, with the porch still to do
// WHEN the hall camera reports 30 person sightings of 2 seconds each, 8 seconds apart
// THEN the robot is not paused and the run is not shortened: the sightings do not add up
// AND shadow state and the logs show that the sighting is held back
func TestScenario_Vacuum_RobotView_BurstOfShortSightingsDoesNotPause(t *testing.T) {
	v := setupInterruptScenario(t, proximityControl)
	v.cleaningHall("hall", "porch")

	t.Log("WHEN: the hall camera reports 30 short sightings in 5 minutes")
	for i := 0; i < 30; i++ {
		v.blipInHall(fmt.Sprintf("blip%d", i), 2*time.Second)
		l := v.listener("presence:hall")
		require.True(t, l.Held, "sighting %d is held back: %+v", i, l)
		require.False(t, l.Counts)
		require.Contains(t, l.Note, "robot_view_confirm")
		v.advance(8 * time.Second)
	}

	t.Log("THEN: the robot got no command, and the run goes on with both rooms")
	assert.Empty(t, v.basicActions(), "short sightings in the robot's space do not pause it")
	run := v.out().Run
	require.NotNil(t, run)
	assert.Equal(t, "cleaning", run.Phase)
	assert.Nil(t, run.Pause)
	assert.Zero(t, run.PauseCount)
	assert.Empty(t, run.RestDropped)
	assert.False(t, run.Aborted)

	t.Log("AND: the hold was logged once, when it began")
	assert.Equal(t, 1, v.logs.FilterMessage(robotViewHoldLog).Len())
}

// GIVEN the robot cleans the kitchen, which is one open space with the lounge
// WHEN the lounge camera and the kitchen camera report short sightings in turn
// THEN all of them are held back: the robot's space is its room and the rooms joined to it by openings, and
// a sighting in one part of that space does not make a sighting in another part count
func TestScenario_Vacuum_RobotView_OpenSpaceIsOneSpace(t *testing.T) {
	v := setupInterruptScenario(t, proximityControl)
	v.markDirty("kitchen")
	v.startInterruptRun()
	v.step("kitchen", 98)
	require.Equal(t, "kitchen", v.out().Run.Current)
	v.pass(30 * time.Second)
	v.robot.ClearCommands()

	t.Log("WHEN: the two cameras of the open space report 10 short sightings each")
	for i := 0; i < 10; i++ {
		v.blip(fmt.Sprintf("lounge%d", i), "cam_lounge", []string{"lounge_to_study", "lounge"}, "lounge", 2*time.Second)
		v.advance(3 * time.Second)
		v.blip(fmt.Sprintf("kitchen%d", i), "cam_kitchen", kitchenZones, "kitchen", 2*time.Second)
		for _, l := range v.proximity().Listeners {
			require.True(t, l.Held, "round %d: %+v", i, l)
		}
		v.advance(3 * time.Second)
	}

	t.Log("THEN: the robot got no command")
	assert.Empty(t, v.basicActions())
	assert.Nil(t, v.out().Run.Pause)
	assert.False(t, v.out().Run.Aborted)
}

// GIVEN the robot cleans the hall
// WHEN a person comes into the hall and the camera keeps seeing them
// THEN the robot is not paused after 15 seconds, and is paused after 20 seconds
func TestScenario_Vacuum_RobotView_UnbrokenSightingPausesAfterConfirm(t *testing.T) {
	v := setupInterruptScenario(t, proximityControl)
	v.cleaningHall("hall", "porch")

	t.Log("WHEN: a person comes into the hall and is seen for 15 seconds")
	v.enterHall()
	v.stayInHall(15 * time.Second)

	t.Log("THEN: the sighting is held back, and the robot got no command")
	assert.Empty(t, v.basicActions())
	l := v.listener("presence:hall")
	assert.True(t, l.Held)
	assert.False(t, l.Counts)

	t.Log("WHEN: the camera has seen them for 20 seconds without a break")
	v.stayInHall(5 * time.Second)

	t.Log("THEN: the robot is paused")
	require.Equal(t, []string{"pause"}, v.basicActions())
	l = v.listener("presence:hall")
	assert.False(t, l.Held)
	assert.True(t, l.Counts)
	assert.Equal(t, "presence:hall", v.out().Run.Pause.Listener)
}

// GIVEN the robot cleans the hall, with the porch still to do
// WHEN a person comes into the kitchen, one door from the hall and not in the robot's space, and stays
// THEN the rest of the run is dropped after 15 seconds, as before: the rule does not touch that sighting
func TestScenario_Vacuum_RobotView_SightingInAnotherSpaceCountsAsBefore(t *testing.T) {
	v := setupInterruptScenario(t, proximityControl)
	v.cleaningHall("hall", "porch")

	t.Log("WHEN: a person comes into the kitchen and is seen for 15 seconds")
	v.enterKitchen()
	v.stayInKitchen(15 * time.Second)

	t.Log("THEN: the listener counts and is not held; the porch is dropped, and the robot is not paused")
	l := v.listener("presence:kitchen")
	assert.False(t, l.Held)
	assert.True(t, l.Counts)
	assert.Contains(t, v.out().Run.RestDropped, "presence:kitchen hears room hall")
	assert.Empty(t, v.basicActions())
}

// GIVEN the robot has cleaned the hall for a while
// WHEN a camera saw a person in the kitchen a moment ago, and the person then comes into the hall and stays
// THEN the robot is paused after 15 seconds in the hall, as before: the person was seen outside the robot's
// space on the way
func TestScenario_Vacuum_RobotView_PersonSeenElsewhereFirstCountsAtOnce(t *testing.T) {
	v := setupInterruptScenario(t, proximityControl)
	v.cleaningHall("hall")
	v.pass(30 * time.Second)

	t.Log("WHEN: a person crosses the kitchen and walks into the hall")
	publishFrigate(t, v.server, "new", "k", "cam_kitchen", []string{})
	publishFrigate(t, v.server, "update", "k", "cam_kitchen", []string{"kitchen"}, "kitchen")
	publishFrigate(t, v.server, "update", "k", "cam_kitchen", []string{"kitchen", "kitchen_to_hall"}, "kitchen_to_hall")
	publishFrigate(t, v.server, "end", "k", "cam_kitchen", []string{"kitchen", "kitchen_to_hall"}, "kitchen_to_hall")
	v.waitSeen("kitchen")
	v.tick()
	v.clk.Advance(2 * time.Second)
	v.enterHall()
	v.stayInHall(10 * time.Second)
	assert.Empty(t, v.basicActions(), "seen for 10 seconds: they may be walking through")
	assert.False(t, v.listener("presence:hall").Held, "the person was seen in the kitchen first")

	t.Log("THEN: once the hall camera has seen them for 15 seconds, the robot is paused")
	v.stayInHall(5 * time.Second)
	assert.Equal(t, []string{"pause"}, v.basicActions())
}

// GIVEN the robot cleans the hall, and the hall camera reports a short sighting that is held back
// WHEN the sleeper in the bedroom, one door from the hall, falls asleep
// THEN the robot is sent home at once: the rule does not touch a sleeper
func TestScenario_Vacuum_RobotView_SleeperIsNotHeldBack(t *testing.T) {
	v := setupInterruptScenario(t, proximityControl)
	v.cleaningHall("hall", "porch")
	v.blipInHall("blip", 2*time.Second)
	require.True(t, v.listener("presence:hall").Held)

	t.Log("WHEN: master falls asleep in the bedroom")
	v.setHomeBool("input_boolean.master_asleep", "isMasterAsleep", true)
	v.tick()

	t.Log("THEN: the robot goes home at once")
	assert.Equal(t, []string{"home"}, v.basicActions())
	sleeper := v.listener("sleeper:isMasterAsleep")
	assert.True(t, sleeper.Counts)
	assert.False(t, sleeper.Held)
	assert.Contains(t, v.out().Run.AbortReason, "sleeper:isMasterAsleep")
}

// GIVEN robot_view_confirm is 0
// WHEN a person comes into the hall the robot cleans, and stays
// THEN the robot is paused after 15 seconds, as before the rule
func TestScenario_Vacuum_RobotView_ZeroTurnsTheRuleOff(t *testing.T) {
	v := setupInterruptScenario(t, proximityControl+"    interrupt: {robot_view_confirm: 0}\n")
	v.cleaningHall("hall", "porch")

	t.Log("WHEN: a person comes into the hall and is seen for 15 seconds")
	v.enterHall()
	v.stayInHall(10 * time.Second)
	assert.Empty(t, v.basicActions())
	v.stayInHall(5 * time.Second)

	t.Log("THEN: the robot is paused")
	assert.Equal(t, []string{"pause"}, v.basicActions())
	assert.False(t, v.listener("presence:hall").Held)
}

// GIVEN robot_view_only_when names a state variable, and the variable does not have the value
// WHEN a person comes into the hall the robot cleans, and stays
// THEN the robot is paused after 15 seconds: the rule is off
func TestScenario_Vacuum_RobotView_OnlyWhenConditionDoesNotHold(t *testing.T) {
	v := setupInterruptScenario(t, proximityControl+
		"    interrupt: {robot_view_only_when: {variable: isTVPlaying, value: true}}\n")
	v.setTV(false)
	v.cleaningHall("hall", "porch")

	t.Log("WHEN: a person comes into the hall and is seen for 15 seconds")
	v.enterHall()
	v.stayInHall(15 * time.Second)

	t.Log("THEN: the robot is paused")
	assert.Equal(t, []string{"pause"}, v.basicActions())
	assert.False(t, v.listener("presence:hall").Held)
}

// GIVEN the same config, and the variable has the value
// WHEN the hall camera reports short sightings while the robot cleans the hall
// THEN they are held back
func TestScenario_Vacuum_RobotView_OnlyWhenConditionHolds(t *testing.T) {
	v := setupInterruptScenario(t, proximityControl+
		"    interrupt: {robot_view_only_when: {variable: isTVPlaying, value: true}}\n")
	v.setTV(true)
	v.cleaningHall("hall")

	t.Log("WHEN: the hall camera reports 10 short sightings")
	for i := 0; i < 10; i++ {
		v.blipInHall(fmt.Sprintf("blip%d", i), 2*time.Second)
		require.True(t, v.listener("presence:hall").Held)
		v.advance(8 * time.Second)
	}

	t.Log("THEN: the robot got no command")
	assert.Empty(t, v.basicActions())
}

// GIVEN no run is going, and the dock is in the lounge
// WHEN the kitchen camera, in the dock's open space, sees a person once and the kitchen is dirty
// THEN the kitchen waits for that sighting, as before: the rule only applies while a run is tracked
func TestScenario_Vacuum_RobotView_DoesNotApplyWithoutRun(t *testing.T) {
	v := setupInterruptScenario(t, proximityControl)
	v.quiet()

	t.Log("WHEN: the kitchen camera sees a person once, and the kitchen is dirty")
	v.walkIntoKitchen()
	v.waitSeen("kitchen")
	v.markDirty("kitchen")
	v.tick()

	t.Log("THEN: nothing starts, and the sighting counts")
	v.assertNothingStarted()
	l := v.listener("presence:kitchen")
	assert.True(t, l.Counts)
	assert.False(t, l.Held)
	assert.Equal(t, "within earshot of presence:kitchen", v.skipReason("kitchen"))
}
