package integration

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ============================================================================
// Vacuum In-Run Interrupt Scenario Tests (scheduler.control: proximity)
//
// User story:
//   "Only people close to the robot should stop it. If someone comes into the
//    room it is cleaning, it should go quiet and wait a few minutes: they may
//    just be passing, or the robot may be in their way. If they stay, it gives
//    up and goes home. If they leave, it carries on. A person far away must
//    never stop it, and nothing must ever keep it from going home."
//
// Same example house as scenario_vacuum_test.go. Room presence and the
// scheduler share one clock.
//
//   study | hall    | bedroom      The dock is in the lounge. The lounge and
//   ------+---------+              the kitchen are one open space. Every other
//   lounge| kitchen |              room is behind a door. Cameras see the
//         (porch north of hall)    lounge, the kitchen and the hall.
//
// INVARIANTS:
//   - Only a person a camera kept seeing (confirmed and fresh) in the open
//     space of the room being cleaned pauses the robot. A person who walks
//     through does not. The camera there has the robot in view, so the
//     sighting must also be unbroken for interrupt.robot_view_confirm: see
//     scenario_vacuum_robot_view_test.go.
//   - A paused robot resumes the same job once the space has been clear for
//     interrupt.clear_after. It goes home after interrupt.pause_wait, or at
//     once when the run already paused interrupt.max_pauses times.
//   - A person one door away lets the robot finish the room. The rest of the
//     batch is dropped and no room backs off for it.
//   - A sleeper who starts to hear the room sends the robot home at once.
//   - A person far from the robot changes nothing, and going home is never
//     held back for a person.
//   - Rooms the robot finished keep their credit. Only the room in progress
//     backs off.
//   - With scheduler.control legacy, nothing of this applies.
// ============================================================================

// The zones a person standing in the hall, or in the kitchen, has entered.
var (
	hallZones    = []string{"hall_to_kitchen", "hall"}
	kitchenZones = []string{"kitchen_to_hall", "kitchen"}
)

func setupInterruptScenario(t *testing.T, extraConfig string) *vacuumScenario {
	t.Helper()
	return setupProximityScenario(t, extraConfig, nil)
}

// startInterruptRun lets a run start for the dirty rooms: after settle with control proximity, after
// stable_for with control legacy.
func (v *vacuumScenario) startInterruptRun() {
	v.t.Helper()
	v.tick()
	v.advance(2 * time.Minute)
	if v.out().Run == nil {
		v.advance(8 * time.Minute)
	}
	require.NotNil(v.t, v.out().Run, "the run started: %+v", v.out().Plan)
}

// pass lets time pass in 5 second polls, with nobody seen by a camera.
func (v *vacuumScenario) pass(d time.Duration) {
	for ; d > 0; d -= 5 * time.Second {
		v.advance(5 * time.Second)
	}
}

// stayInHall lets time pass in 5 second polls while the hall camera keeps seeing the person.
func (v *vacuumScenario) stayInHall(d time.Duration) {
	v.t.Helper()
	v.stay(d, "cam_hall", hallZones, "hall")
}

// stayInKitchen lets time pass in 5 second polls while the kitchen camera keeps seeing the person.
func (v *vacuumScenario) stayInKitchen(d time.Duration) {
	v.t.Helper()
	v.stay(d, "cam_kitchen", kitchenZones, "kitchen")
}

func (v *vacuumScenario) stay(d time.Duration, cam string, zones []string, area string) {
	v.t.Helper()
	for ; d > 0; d -= 5 * time.Second {
		v.clk.Advance(5 * time.Second)
		publishFrigate(v.t, v.server, "update", "p", cam, zones, area)
		v.waitSeen(area)
		v.sched.TickForTest(false)
	}
}

// enterHall is a person who walks from the kitchen into the hall now.
func (v *vacuumScenario) enterHall() {
	v.t.Helper()
	v.walkIntoHall()
	v.waitSeen("hall")
	v.tick()
}

// enterKitchen is a person who walks from the hall into the kitchen now.
func (v *vacuumScenario) enterKitchen() {
	v.t.Helper()
	v.walkIntoKitchen()
	v.waitSeen("kitchen")
	v.tick()
}

// cleaningHall starts a run of the given rooms, the hall first, and puts the robot in the hall, cleaning.
func (v *vacuumScenario) cleaningHall(rooms ...string) {
	v.t.Helper()
	v.markDirty(rooms...)
	v.startInterruptRun()
	require.Equal(v.t, rooms, v.out().Run.Targets)
	v.step("kitchen", 98)
	v.step("hall", 97)
	require.Equal(v.t, "hall", v.out().Run.Current)
	v.robot.ClearCommands()
}

// dockAndEnd puts the robot on the dock and lets the run end.
func (v *vacuumScenario) dockAndEnd() {
	v.t.Helper()
	v.robot.SetStatus("docked", "none")
	v.moveTo("lounge", 90)
	v.tick()
	v.tick()
	// The next run may start on the same tick: with control proximity a settled room is not waited for.
	require.NotNil(v.t, v.out().LastRun, "the run ended")
	require.NotEmpty(v.t, v.out().LastRun.Outcome)
}

func (v *vacuumScenario) backoffRooms() []string {
	out := []string{}
	for _, b := range v.out().Backoff {
		out = append(out, b.Room)
	}
	return out
}

// GIVEN the robot cleans the hall, with the porch still to do
// WHEN a person walks through the hall in 10 seconds and goes on into the kitchen
// THEN the robot is not paused and not sent home; the run cleans both rooms
func TestScenario_Vacuum_Interrupt_PasserByDoesNotPause(t *testing.T) {
	v := setupInterruptScenario(t, proximityControl)
	v.cleaningHall("hall", "porch")
	assert.Equal(t, "cleaning", v.out().Run.Phase)

	t.Log("WHEN: a person comes into the hall and the camera sees them for 10 seconds")
	v.enterHall()
	assert.Equal(t, "sighted", v.listener("presence:hall").Confidence)
	v.stayInHall(10 * time.Second)

	t.Log("AND: they walk on into the kitchen")
	publishFrigate(t, v.server, "update", "p", "cam_hall", hallZones, "hall_to_kitchen")
	publishFrigate(t, v.server, "end", "p", "cam_hall", hallZones, "hall_to_kitchen")
	publishFrigate(t, v.server, "new", "k", "cam_kitchen", []string{})
	publishFrigate(t, v.server, "update", "k", "cam_kitchen", []string{"kitchen_to_hall"}, "kitchen_to_hall")
	publishFrigate(t, v.server, "update", "k", "cam_kitchen", kitchenZones, "kitchen")
	publishFrigate(t, v.server, "end", "k", "cam_kitchen", kitchenZones, "kitchen")
	v.waitSeen("kitchen")
	v.tick()
	v.pass(30 * time.Second)

	t.Log("THEN: the robot got no command, and the run goes on")
	assert.Empty(t, v.basicActions(), "a person who walks through does not pause the robot")
	require.NotNil(t, v.out().Run)
	assert.Equal(t, "cleaning", v.out().Run.Phase)
	assert.Nil(t, v.out().Run.Pause)
	assert.Zero(t, v.out().Run.PauseCount)
	assert.Empty(t, v.out().Run.RestDropped, "a person seen only briefly does not shorten the run")

	t.Log("AND: the run cleans the hall and the porch")
	v.step("hall", 93)
	v.step("porch", 91)
	v.step("porch", 88)
	v.step("porch", 85)
	v.robot.SetStatus("returning", "none")
	v.step("hall", 84)
	v.robot.SetStatus("docked", "none")
	v.step("lounge", 83)
	v.step("lounge", 83)
	require.NotNil(t, v.out().LastRun)
	assert.Equal(t, "completed", v.out().LastRun.Outcome)
	assert.Equal(t, []string{"hall", "porch"}, v.out().LastRun.Done)
	assert.Empty(t, v.basicActions())
}

// GIVEN a run of the kitchen and the hall; the robot finished the kitchen and cleans the hall
// WHEN a person comes into the hall and stays
// THEN the robot is paused once the camera has seen them without a break for 20 seconds (the robot is in
// view of that camera: interrupt.robot_view_confirm), waits 3 minutes, and then goes home; the kitchen keeps
// its credit and only the hall backs off
func TestScenario_Vacuum_Interrupt_PersonStaysPausesThenHome(t *testing.T) {
	v := setupInterruptScenario(t, proximityControl)
	v.markDirty("kitchen", "hall")
	v.startInterruptRun()
	require.Equal(t, []string{"kitchen", "hall"}, v.out().Run.Targets)
	v.step("kitchen", 97)
	v.step("kitchen", 93)
	v.step("hall", 92)
	v.step("hall", 91)
	v.step("hall", 90)
	require.Equal(t, "hall", v.out().Run.Current)
	v.robot.ClearCommands()

	t.Log("WHEN: a person comes into the hall")
	v.enterHall()
	v.stayInHall(15 * time.Second)
	assert.Empty(t, v.basicActions(), "seen for 15 seconds: they may be walking through")

	t.Log("THEN: once the camera has seen them for 20 seconds without a break, the robot is paused, quietly")
	v.stayInHall(5 * time.Second)
	require.Equal(t, []string{"pause"}, v.basicActions())
	pausedAt := v.clk.Now()
	run := v.out().Run
	assert.Equal(t, "paused", run.Phase)
	assert.True(t, run.Paused)
	assert.False(t, run.Aborted)
	require.NotNil(t, run.Pause)
	assert.Equal(t, "presence:hall", run.Pause.Listener)
	assert.Equal(t, "hall", run.Pause.Room)
	assert.Equal(t, 1, run.Pause.Count)
	assert.Equal(t, pausedAt, run.Pause.Since)
	assert.Equal(t, pausedAt.Add(3*time.Minute), run.Pause.Deadline)

	t.Log("AND: while they stay, the robot waits: nothing more for 2 minutes 55 seconds")
	v.stayInHall(2*time.Minute + 55*time.Second)
	assert.Equal(t, []string{"pause"}, v.basicActions())
	assert.Equal(t, "paused", v.out().Run.Phase)

	t.Log("WHEN: 3 minutes are over and they are still there")
	v.stayInHall(5 * time.Second)

	t.Log("THEN: the robot gives up and goes home, although the person is in its room")
	assert.Equal(t, []string{"pause", "home"}, v.basicActions())
	run = v.out().Run
	assert.Equal(t, "returning", run.Phase)
	assert.Nil(t, run.Pause)
	assert.Contains(t, run.AbortReason, "presence:hall")

	t.Log("AND: the kitchen it finished keeps its credit; the hall stays dirty and is the only room that backs off")
	v.dockAndEnd()
	assert.Equal(t, "aborted", v.out().LastRun.Outcome)
	assert.Equal(t, []string{"kitchen"}, v.out().LastRun.Done)
	waitForServerState(t, v.server, "input_boolean.vacuum_dirty_kitchen", "off")
	assert.Equal(t, "on", v.server.GetState("input_boolean.vacuum_dirty_hall").State)
	assert.Equal(t, []string{"hall"}, v.backoffRooms())
}

// GIVEN the robot is paused for a person in the hall
// WHEN the person leaves, and no camera sees a person in the hall any more
// THEN the robot resumes the same job, and the run completes
func TestScenario_Vacuum_Interrupt_PersonLeavesResumes(t *testing.T) {
	v := setupInterruptScenario(t, proximityControl)
	v.cleaningHall("hall", "porch")

	t.Log("GIVEN: a person came into the hall, stayed, and the robot is paused")
	v.enterHall()
	v.stayInHall(20 * time.Second)
	require.Equal(t, []string{"pause"}, v.basicActions())
	require.Equal(t, "paused", v.out().Run.Phase)

	t.Log("WHEN: they leave; the last sighting is now")
	v.pass(60 * time.Second)

	t.Log("THEN: 60 seconds later the robot still waits: the sighting was fresh for 45 seconds, and the hall has " +
		"not been clear for 20 seconds yet")
	assert.Equal(t, []string{"pause"}, v.basicActions())
	require.NotNil(t, v.out().Run.Pause)
	assert.NotNil(t, v.out().Run.Pause.ClearSince)

	t.Log("AND: 75 seconds after the last sighting it has resumed the same job")
	v.pass(15 * time.Second)
	assert.Equal(t, []string{"pause", "start"}, v.basicActions())
	run := v.out().Run
	assert.Equal(t, "cleaning", run.Phase)
	assert.Nil(t, run.Pause)
	assert.False(t, run.Paused)
	assert.False(t, run.Aborted)
	assert.Equal(t, 1, run.PauseCount)
	assert.Len(t, v.segmentCleans(), 0, "no new job: the paused one goes on")

	t.Log("AND: the run completes both rooms")
	v.step("hall", 93)
	v.step("porch", 91)
	v.step("porch", 88)
	v.step("porch", 85)
	v.robot.SetStatus("returning", "none")
	v.step("hall", 84)
	v.robot.SetStatus("docked", "none")
	v.step("lounge", 83)
	v.step("lounge", 83)
	require.NotNil(t, v.out().LastRun)
	assert.Equal(t, "completed", v.out().LastRun.Outcome)
	assert.Equal(t, []string{"hall", "porch"}, v.out().LastRun.Done)
	assert.NotContains(t, v.basicActions(), "home")
	assert.Empty(t, v.backoffRooms())
}

// GIVEN the robot cleans the bedroom, two doors from the open space
// WHEN a person comes into the kitchen and stays there
// THEN nothing happens to the run: it completes, and the robot drives home past the person
func TestScenario_Vacuum_Interrupt_FarPersonIgnored(t *testing.T) {
	v := setupInterruptScenario(t, proximityControl)
	v.markDirty("bedroom")
	v.startInterruptRun()
	require.Equal(t, []string{"bedroom"}, v.out().Run.Targets)
	v.step("kitchen", 98)
	assert.Equal(t, "travelling", v.out().Run.Phase)
	v.step("hall", 97)
	v.step("bedroom", 96)
	require.Equal(t, "bedroom", v.out().Run.Current)
	assert.Equal(t, "cleaning", v.out().Run.Phase)
	v.robot.ClearCommands()

	t.Log("WHEN: a person comes into the kitchen and stays for a minute")
	v.enterKitchen()
	v.stayInKitchen(time.Minute)
	l := v.listener("presence:kitchen")
	require.Equal(t, "confirmed", l.Confidence)
	require.True(t, l.Fresh)
	require.NotContains(t, l.Hears, "bedroom")

	t.Log("THEN: the robot got no command")
	assert.Empty(t, v.basicActions(), "a person far from the robot does not stop it")
	assert.Equal(t, "cleaning", v.out().Run.Phase)
	assert.Empty(t, v.out().Run.RestDropped)

	t.Log("AND: the run completes; the way home goes through the kitchen, past the person")
	v.moveTo("bedroom", 92)
	v.stayInKitchen(30 * time.Second)
	v.robot.SetStatus("returning", "none")
	v.moveTo("hall", 91)
	v.stayInKitchen(10 * time.Second)
	assert.Equal(t, "returning", v.out().Run.Phase)
	v.moveTo("kitchen", 91)
	v.stayInKitchen(10 * time.Second)
	v.robot.SetStatus("docked", "none")
	v.moveTo("lounge", 90)
	v.stayInKitchen(10 * time.Second)
	require.NotNil(t, v.out().LastRun)
	assert.Equal(t, "completed", v.out().LastRun.Outcome)
	assert.Equal(t, []string{"bedroom"}, v.out().LastRun.Done)
	assert.Empty(t, v.basicActions())
}

// GIVEN the robot cleans the hall, with the porch still to do
// WHEN the sleeper in the bedroom, one door from the hall, falls asleep
// THEN the robot is sent home at once, without a pause; only the hall backs off
func TestScenario_Vacuum_Interrupt_SleeperOnSendsHomeAtOnce(t *testing.T) {
	v := setupInterruptScenario(t, proximityControl)
	v.cleaningHall("hall", "porch")

	t.Log("WHEN: master falls asleep in the bedroom")
	v.setHomeBool("input_boolean.master_asleep", "isMasterAsleep", true)
	v.tick()

	t.Log("THEN: the robot goes home at once")
	assert.Equal(t, []string{"home"}, v.basicActions())
	run := v.out().Run
	assert.Equal(t, "returning", run.Phase)
	assert.True(t, run.Aborted)
	assert.Nil(t, run.Pause)
	assert.Contains(t, run.AbortReason, "sleeper:isMasterAsleep")

	t.Log("AND: the hall, the room in progress, backs off; the porch it did not reach does not")
	v.dockAndEnd()
	assert.Equal(t, "aborted", v.out().LastRun.Outcome)
	assert.Equal(t, []string{"hall"}, v.backoffRooms())
	assert.NotContains(t, v.basicActions(), "pause")
}

// GIVEN the robot cleans the bedroom and a person stays in the kitchen, on the only way home
// WHEN the battery reaches its floor
// THEN the robot is sent home at once: it is not paused to wait for the person
// AND WHEN the robot does not react, the home command is sent again
func TestScenario_Vacuum_Interrupt_HomeNeverBlocked(t *testing.T) {
	v := setupInterruptScenario(t, proximityControl)
	v.markDirty("bedroom")
	v.startInterruptRun()
	v.step("kitchen", 60)
	v.step("hall", 55)
	v.step("bedroom", 50)
	require.Equal(t, "bedroom", v.out().Run.Current)
	v.enterKitchen()
	v.stayInKitchen(30 * time.Second)
	require.True(t, v.listener("presence:kitchen").Fresh)
	v.robot.ClearCommands()

	t.Log("WHEN: the battery reaches the floor")
	v.moveTo("bedroom", 30)
	v.stayInKitchen(5 * time.Second)

	t.Log("THEN: the robot is sent home, past the person")
	require.Equal(t, []string{"home"}, v.basicActions())
	assert.Equal(t, "returning", v.out().Run.Phase)
	assert.Contains(t, v.out().Run.AbortReason, "battery")
	assert.Equal(t, "acknowledged", v.out().Run.HomeCommandOutcome)

	t.Log("AND: when the robot keeps cleaning, home is sent again after 30 seconds")
	v.robot.SetStatus("cleaning", "segment")
	v.stayInKitchen(30 * time.Second)
	assert.Equal(t, []string{"home", "home"}, v.basicActions())
	assert.Equal(t, 2, v.out().Run.HomeCommandAttempts)

	t.Log("AND: it drives home through the kitchen and the run ends")
	v.moveTo("kitchen", 29)
	v.stayInKitchen(10 * time.Second)
	assert.Equal(t, "observed", v.out().Run.HomeCommandOutcome)
	v.robot.SetStatus("docked", "none")
	v.moveTo("lounge", 29)
	v.stayInKitchen(10 * time.Second)
	require.NotNil(t, v.out().LastRun)
	assert.Equal(t, "aborted", v.out().LastRun.Outcome)
	assert.NotContains(t, v.basicActions(), "pause", "going home is never held back for a person")
}

// GIVEN the robot cleans the hall, with the porch still to do
// WHEN a person comes into the kitchen, one door from the hall, and stays
// THEN the robot is not stopped: it finishes the hall
// AND when it has left the hall for the porch, it is sent home: the hall is credited, the porch stays dirty,
// and no room backs off
func TestScenario_Vacuum_Interrupt_ListenerOneDoorAwayFinishesRoomAndDropsBatch(t *testing.T) {
	v := setupInterruptScenario(t, proximityControl)
	v.cleaningHall("hall", "porch")

	t.Log("WHEN: a person comes into the kitchen and stays")
	v.enterKitchen()
	v.stayInKitchen(30 * time.Second)
	l := v.listener("presence:kitchen")
	require.True(t, l.Fresh)
	require.Contains(t, l.Hears, "hall")

	t.Log("THEN: the robot is not stopped, but the run will end after the hall")
	assert.Empty(t, v.basicActions(), "a person one door away does not stop the robot")
	assert.Equal(t, "cleaning", v.out().Run.Phase)
	assert.Contains(t, v.out().Run.RestDropped, "presence:kitchen")

	t.Log("WHEN: the robot finishes the hall and is seen cleaning in the porch for next_room_dwell")
	v.step("hall", 93)
	v.step("porch", 91)
	v.step("porch", 90)
	assert.Empty(t, v.basicActions(), "the hall is not known to be finished yet")
	v.step("porch", 89)

	t.Log("THEN: the robot is sent home")
	assert.Equal(t, []string{"home"}, v.basicActions())
	assert.Equal(t, "returning", v.out().Run.Phase)

	t.Log("AND: the hall is credited, the porch stays dirty, and neither room backs off")
	v.dockAndEnd()
	assert.Equal(t, "shortened", v.out().LastRun.Outcome)
	assert.Equal(t, []string{"hall"}, v.out().LastRun.Done)
	waitForServerState(t, v.server, "input_boolean.vacuum_dirty_hall", "off")
	assert.Equal(t, "on", v.server.GetState("input_boolean.vacuum_dirty_porch").State)
	assert.Empty(t, v.backoffRooms(), "dropping the rest of a batch is not a failed attempt")
}

// GIVEN a run that was paused for a person twice, and resumed twice
// WHEN the person comes into the room a third time
// THEN the robot is not paused again: it goes home at once
func TestScenario_Vacuum_Interrupt_ThirdPauseGoesHome(t *testing.T) {
	v := setupInterruptScenario(t, proximityControl)
	v.cleaningHall("hall")

	v.enterHall()
	for n := 1; n <= 2; n++ {
		t.Logf("GIVEN: the person is in the hall for 20 seconds (visit %d): the robot is paused", n)
		v.stayInHall(20 * time.Second)
		require.Equal(t, "paused", v.out().Run.Phase)
		assert.Equal(t, n, v.out().Run.Pause.Count)

		t.Log("AND: they leave, and the robot resumes")
		v.pass(75 * time.Second)
		require.Equal(t, "cleaning", v.out().Run.Phase)
	}
	require.Equal(t, []string{"pause", "start", "pause", "start"}, v.basicActions())

	t.Log("WHEN: the person comes into the hall a third time")
	v.stayInHall(5 * time.Second)

	t.Log("THEN: the robot goes home at once, and the hall backs off")
	assert.Equal(t, []string{"pause", "start", "pause", "start", "home"}, v.basicActions())
	run := v.out().Run
	assert.Equal(t, "returning", run.Phase)
	assert.Equal(t, 2, run.PauseCount)
	assert.Contains(t, run.AbortReason, "paused 2 times")
	v.dockAndEnd()
	assert.Equal(t, "aborted", v.out().LastRun.Outcome)
	assert.Equal(t, []string{"hall"}, v.backoffRooms())
}

// GIVEN scheduler.control is legacy, the default
// WHEN a person comes into the hall while the robot cleans it, and stays
// THEN the legacy rules decide, as before: the robot is sent home as soon as the hall is occupied, with no
// pause, and shadow state has no phase
func TestScenario_Vacuum_Interrupt_LegacyControlUnchanged(t *testing.T) {
	v := setupInterruptScenario(t, "")
	v.cleaningHall("hall", "porch")
	assert.Empty(t, v.out().Run.Phase)

	t.Log("WHEN: a person comes into the hall")
	v.enterHall()

	t.Log("THEN: the robot is sent home at once by the legacy route check")
	assert.Equal(t, []string{"home"}, v.basicActions())
	run := v.out().Run
	assert.True(t, run.Aborted)
	assert.Contains(t, run.AbortReason, "robot is in hall, which it must not enter")
	assert.Empty(t, run.Phase)
	assert.Nil(t, run.Pause)

	t.Log("AND: the run ends aborted, and both rooms back off, as the legacy rules do for a run that finished nothing")
	v.stayInHall(20 * time.Second)
	v.dockAndEnd()
	assert.Equal(t, "aborted", v.out().LastRun.Outcome)
	assert.Equal(t, []string{"hall", "porch"}, v.backoffRooms())
	assert.Equal(t, []string{"home"}, v.basicActions())
}
