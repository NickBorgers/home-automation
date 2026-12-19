package integration

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ============================================================================
// Vacuum Robot-In-View Scenario Tests: a room no camera sees
//
// User story:
//   "The robot cleans a room no camera sees. A camera in the next room looks
//    at the doorway between them. While the robot works near that doorway,
//    the camera reports a 'person' there for a few seconds. Room presence
//    then puts a token in the robot's room: a person 'went in'. Nobody did.
//    That token must not pause the robot and must not end its run. A person
//    who really goes into the room must still pause it."
//
// Same example house as scenario_vacuum_test.go. Room presence and the
// scheduler share one clock.
//
//   study | hall    | bedroom      The dock is in the lounge. No camera sees
//   ------+---------+              the study. It is behind a door from the
//   lounge| kitchen |              lounge, and the lounge camera sees that
//         (porch north of hall)    doorway.
//
// INVARIANTS (while a run is tracked, and the robot is in a room no camera
// sees):
//   - A token that came into the robot's room after a camera sighting shorter
//     than interrupt.robot_view_confirm does not count. Time alone never
//     makes it count: no camera can see it again.
//   - It counts when the sighting that sent it in went on without a break
//     for robot_view_confirm.
//   - It counts when a camera saw a person in another area, outside the
//     robot's space, shortly before that sighting: a person who walks in
//     was seen on the way. It then goes on counting while the token stays.
// ============================================================================

// cleaningStudy starts a run of the study and puts the robot in the study, cleaning.
func (v *vacuumScenario) cleaningStudy() {
	v.t.Helper()
	v.markDirty("study")
	v.startInterruptRun()
	require.Equal(v.t, []string{"study"}, v.out().Run.Targets)
	v.step("study", 99)
	v.step("study", 98)
	require.Equal(v.t, "study", v.out().Run.Current, "warnings: %v", v.out().Warnings)
	require.Equal(v.t, "cleaning", v.out().Run.Phase)
	v.robot.ClearCommands()
}

// waitInStudy waits until room presence has put a token in the study, and lets the scheduler look.
func (v *vacuumScenario) waitInStudy() {
	v.t.Helper()
	require.Eventually(v.t, func() bool {
		occ, known := v.hub.Occupied("study")
		return occ && known
	}, 5*time.Second, 10*time.Millisecond, "room presence publishes the study as occupied")
	v.tick()
}

// GIVEN the robot cleans the study, which no camera sees; the lounge camera sees the doorway
// WHEN the lounge camera reports a person at that doorway for a few seconds, and room presence puts the token
// in the study
// THEN the robot is not paused and not sent home, however long the token stays
// AND the run completes, and the study does not back off
func TestScenario_Vacuum_RobotView_ShortDoorwaySightingIntoUnseenRoomDoesNotPause(t *testing.T) {
	doorway := []string{"lounge_to_study"}
	cases := []struct {
		name     string
		sighting func(v *vacuumScenario)
	}{
		{"the sighting begins at the doorway", func(v *vacuumScenario) {
			publishFrigate(v.t, v.server, "new", "b", "cam_lounge", []string{})
			publishFrigate(v.t, v.server, "update", "b", "cam_lounge", doorway, "lounge_to_study")
			v.waitSeen("lounge")
			v.sched.TickForTest(false)
			v.clk.Advance(3 * time.Second)
			publishFrigate(v.t, v.server, "end", "b", "cam_lounge", doorway, "lounge_to_study")
		}},
		{"the sighting begins in the lounge and reaches the doorway", func(v *vacuumScenario) {
			publishFrigate(v.t, v.server, "new", "b", "cam_lounge", []string{})
			publishFrigate(v.t, v.server, "update", "b", "cam_lounge", []string{"lounge"}, "lounge")
			v.clk.Advance(time.Second)
			publishFrigate(v.t, v.server, "update", "b", "cam_lounge", []string{"lounge", "lounge_to_study"},
				"lounge_to_study")
			v.waitSeen("lounge")
			v.sched.TickForTest(false)
			v.clk.Advance(time.Second)
			publishFrigate(v.t, v.server, "end", "b", "cam_lounge", []string{"lounge", "lounge_to_study"},
				"lounge_to_study")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := setupInterruptScenario(t, proximityControl)
			v.cleaningStudy()

			t.Log("WHEN: the lounge camera reports a person at the study doorway for a few seconds")
			tc.sighting(v)
			v.waitInStudy()
			require.Equal(t, "presumed", v.listener("presence:study").Confidence)

			t.Log("THEN: for 5 minutes the robot gets no command, and the token is held back")
			for i := 0; i < 10; i++ {
				v.pass(30 * time.Second)
				require.Empty(t, v.basicActions(), "after %d s: the token no camera can see again does not pause",
					30*(i+1))
				l := v.listener("presence:study")
				require.True(t, l.Held, "%+v", l)
				require.False(t, l.Counts)
				require.Contains(t, l.Note, "robot_view_confirm")
			}
			run := v.out().Run
			require.NotNil(t, run)
			assert.Equal(t, "cleaning", run.Phase)
			assert.Nil(t, run.Pause)
			assert.Zero(t, run.PauseCount)
			assert.False(t, run.Aborted)
			assert.Equal(t, 1, v.logs.FilterMessage(robotViewHoldLog).Len(), "the hold is logged once")

			t.Log("AND: the run completes; the study is clean and does not back off")
			v.robot.SetStatus("returning", "none")
			v.step("lounge", 90)
			v.robot.SetStatus("docked", "none")
			v.step("lounge", 90)
			v.step("lounge", 90)
			require.NotNil(t, v.out().LastRun)
			assert.Equal(t, "completed", v.out().LastRun.Outcome)
			assert.Equal(t, []string{"study"}, v.out().LastRun.Done)
			assert.Empty(t, v.backoffRooms())
			assert.Empty(t, v.basicActions())
		})
	}
}

// GIVEN the robot cleans the study, which no camera sees
// WHEN the lounge camera sees a person for a minute without a break, and the person then goes into the study
// THEN the robot is paused 15 seconds later, and goes home when the person stays for 3 minutes: a sighting
// that went on for robot_view_confirm is a person
func TestScenario_Vacuum_RobotView_LongSightingIntoUnseenRoomStillPauses(t *testing.T) {
	v := setupInterruptScenario(t, proximityControl)
	v.cleaningStudy()

	t.Log("WHEN: a person stands in the lounge for a minute, in view of its camera")
	zones := []string{"kitchen", "lounge"}
	publishFrigate(t, v.server, "new", "p", "cam_lounge", []string{})
	publishFrigate(t, v.server, "update", "p", "cam_lounge", []string{"kitchen"}, "kitchen")
	publishFrigate(t, v.server, "update", "p", "cam_lounge", zones, "lounge")
	v.waitSeen("lounge")
	v.tick()
	v.stay(time.Minute, "cam_lounge", zones, "lounge")
	assert.Empty(t, v.basicActions(), "a person one door away does not pause the robot")

	t.Log("AND: they go into the study")
	zones = append(zones, "lounge_to_study")
	publishFrigate(t, v.server, "update", "p", "cam_lounge", zones, "lounge_to_study")
	publishFrigate(t, v.server, "end", "p", "cam_lounge", zones, "lounge_to_study")
	v.waitInStudy()
	l := v.listener("presence:study")
	assert.Equal(t, "presumed", l.Confidence)
	assert.False(t, l.Held, "the camera saw them for a minute: %+v", l)
	assert.True(t, l.Counts)

	t.Log("THEN: the robot is paused once the token has stayed for 15 seconds")
	v.pass(10 * time.Second)
	assert.Empty(t, v.basicActions())
	v.pass(5 * time.Second)
	require.Equal(t, []string{"pause"}, v.basicActions())
	assert.Equal(t, "presence:study", v.out().Run.Pause.Listener)

	t.Log("AND: when they stay for 3 minutes, it goes home")
	v.pass(3 * time.Minute)
	assert.Equal(t, []string{"pause", "home"}, v.basicActions())
}

// GIVEN the robot cleans the study, which no camera sees
// WHEN a person crosses the kitchen, is seen by the lounge camera for a few seconds, and goes into the study
// THEN the robot is paused 15 seconds later: a camera saw the person outside the robot's space on the way
// AND the robot stays paused while the token stays, also when that sighting is no longer fresh
func TestScenario_Vacuum_RobotView_PersonSeenElsewhereThenIntoUnseenRoomStillPauses(t *testing.T) {
	v := setupInterruptScenario(t, proximityControl)
	v.cleaningStudy()

	t.Log("WHEN: a person crosses the kitchen")
	v.walkIntoKitchen()
	publishFrigate(t, v.server, "end", "p", "cam_kitchen", kitchenZones, "kitchen")
	v.waitSeen("kitchen")
	v.tick()

	t.Log("AND: 2 seconds later the lounge camera sees them walk to the study doorway, and they go in")
	v.clk.Advance(2 * time.Second)
	publishFrigate(t, v.server, "new", "q", "cam_lounge", []string{})
	publishFrigate(t, v.server, "update", "q", "cam_lounge", []string{"lounge"}, "lounge")
	v.waitSeen("lounge")
	v.sched.TickForTest(false)
	v.clk.Advance(3 * time.Second)
	zones := []string{"lounge", "lounge_to_study"}
	publishFrigate(t, v.server, "update", "q", "cam_lounge", zones, "lounge_to_study")
	publishFrigate(t, v.server, "end", "q", "cam_lounge", zones, "lounge_to_study")
	v.waitInStudy()
	l := v.listener("presence:study")
	assert.False(t, l.Held, "the person was seen in the kitchen first: %+v", l)
	assert.True(t, l.Counts)

	t.Log("THEN: the robot is paused once the token has stayed for 15 seconds")
	v.pass(10 * time.Second)
	assert.Empty(t, v.basicActions())
	v.pass(5 * time.Second)
	require.Equal(t, []string{"pause"}, v.basicActions())

	t.Log("AND: 2 minutes later it is still paused: the token still counts")
	v.pass(2 * time.Minute)
	assert.Equal(t, []string{"pause"}, v.basicActions(), "no resume while the person is still in the study")
	assert.Equal(t, "paused", v.out().Run.Phase)
	assert.False(t, v.listener("presence:study").Held)

	t.Log("AND: when 3 minutes are over, it goes home")
	v.pass(time.Minute)
	assert.Equal(t, []string{"pause", "home"}, v.basicActions())
}
