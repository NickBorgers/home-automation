package integration

import (
	"testing"
	"time"

	"homeautomation/internal/valetudo/valetudotest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ============================================================================
// Vacuum Proximity Start Scenario Tests
//
// User story:
//   "With scheduler.control: proximity, start a room when nobody would hear
//    the robot there. A person on the other side of the house must not stop a
//    far room. A camera that saw someone once on the robot's way must not
//    block the rooms behind it for hours. The robot may drive past a person
//    to reach a far room, unless I say it may not. At night, keep it out of
//    the rooms I list. A playing TV puts a person on the couch, and only the
//    rooms the couch hears wait for it."
//
// Same example house as scenario_vacuum_test.go. Room presence and the
// scheduler share one clock.
//
//   study | hall    | bedroom      The lounge and the kitchen are one open
//   ------+---------+              space. Every other room is behind a door.
//   lounge| kitchen |              Cameras see the lounge, the kitchen and
//         (porch north of hall)    the hall.
//
// INVARIANTS (control: proximity):
//   - A room starts only when it is not off limits, no listener who counts
//     hears it, and no such listener is in the dock room.
//   - The way from the dock may cross a room a person is in, unless
//     presence.transit_through_occupied is false. It never crosses an
//     off-limits room.
//   - A room starts once it has been eligible for settle (2 minutes). There
//     is no wait for the whole plan: stable_for is not used.
//   - A change that only time brings (a single sighting that expires, a
//     listener's off delay, settle) is acted on without an input change.
//   - A variable listener does not count while nobody is home.
//   - Virtual walls go across the doors into off-limits rooms.
//   - With control: legacy nothing of this applies. See
//     scenario_vacuum_proximity_shadow_test.go and the other vacuum scenarios.
// ============================================================================

const proximityControl = "    control: proximity\n"

// proximityStudyDock is control: proximity with the dock in the study, behind a door from the open space.
const proximityStudyDock = "    dock_room: study\n" + proximityControl

// dockInStudy puts the fake robot and its charger in the study.
func dockInStudy(robot *valetudotest.Robot) {
	c := vacuumCentres["study"]
	px, py := vacuumPixel(c[0], c[1])
	robot.SetChargerPixel(px, py)
	robot.SetRobotPixel(px, py, true)
}

// quiet lets the house be empty of listeners for five minutes, so every room has settled.
func (v *vacuumScenario) quiet() {
	v.t.Helper()
	v.tick()
	v.advance(5 * time.Minute)
	v.assertNothingStarted()
}

// personStaysInKitchen walks a person into the kitchen and lets the camera see them for 20 seconds, so they
// are a confirmed listener.
func (v *vacuumScenario) personStaysInKitchen() {
	v.t.Helper()
	v.walkIntoKitchen()
	v.tick()
	v.clk.Advance(20 * time.Second)
	publishFrigate(v.t, v.server, "update", "p", "cam_kitchen", []string{"kitchen_to_hall", "kitchen"}, "kitchen")
	v.waitSeen("kitchen")
	v.tick()
	require.Equal(v.t, "confirmed", v.listener("presence:kitchen").Confidence)
}

// GIVEN the dock is in the lounge and the porch, behind the hall, is dirty
// WHEN the hall camera sees a person once, and the token then stays in the hall
// THEN the porch waits while that sighting counts, and for settle after it
// AND the run for the porch then starts by itself, although the token is still on the robot's way
// AND the robot drives through the hall without being stopped
func TestScenario_Vacuum_ProximityStart_SingleSightingOnRouteDoesNotBlockFarRoom(t *testing.T) {
	v := setupProximityScenario(t, proximityControl, nil)
	v.quiet()

	t.Log("WHEN: the hall camera sees a person once, and the porch is dirty")
	v.seeInHall("p")
	v.markDirty("porch")
	v.tick()

	t.Log("THEN: the porch is in earshot of the hall, and nothing starts")
	v.assertNothingStarted()
	assert.Equal(t, "within earshot of presence:hall", v.skipReason("porch"))

	t.Log("AND: 60 seconds later the sighting still counts")
	v.advance(30 * time.Second)
	v.advance(30 * time.Second)
	assert.Equal(t, "within earshot of presence:hall", v.skipReason("porch"))

	t.Log("WHEN: the sighting expires, with no input change")
	v.advance(time.Second)

	t.Log("THEN: the porch is eligible, and now waits for settle")
	assert.True(t, v.verdict("porch").Eligible)
	assert.Contains(t, v.skipReason("porch"), "settle")
	v.advance(time.Minute)
	v.advance(59 * time.Second)
	v.assertNothingStarted()

	t.Log("THEN: two minutes after the sighting expired, the run starts by itself")
	v.advance(time.Second)
	require.NotNil(t, v.out().Run, "the run started: %+v", v.out().Plan)
	assert.Equal(t, []string{"porch"}, v.out().Run.Targets)
	assert.Equal(t, []string{"[6]"}, v.segmentCleans())

	t.Log("AND: the token is still in the hall, and the legacy rules would still keep the robot out")
	occ, known := v.hub.Occupied("hall")
	require.True(t, occ && known, "room presence still has the token")
	assert.NotContains(t, v.proximity().LegacyWouldAllow, "porch")

	t.Log("AND: the robot drives through the kitchen and the hall to the porch and is not stopped")
	v.step("kitchen", 99)
	v.step("hall", 98)
	v.step("porch", 97)
	assert.Empty(t, v.basicCommands(), "no pause and no home command")
	require.NotNil(t, v.out().Run)
	assert.False(t, v.out().Run.Aborted)
	assert.False(t, v.out().Run.Paused)
}

// GIVEN the dock is in the study, and the hall and the bedroom are dirty
// WHEN a person stays in the kitchen, which is one open space with the lounge
// THEN the hall, one door from that space, is not cleaned
// AND the bedroom, behind the hall, is cleaned at once: the robot drives past the person to get there
// AND the run is not stopped while the robot crosses the open space
func TestScenario_Vacuum_ProximityStart_PersonInOpenSpaceBlocksNextDoorRoomNotFarRoom(t *testing.T) {
	v := setupProximityScenario(t, proximityStudyDock, dockInStudy)
	v.quiet()

	t.Log("WHEN: a person stays in the kitchen, and the hall and the bedroom are dirty")
	v.personStaysInKitchen()
	v.markDirty("hall", "bedroom")
	v.tick()

	t.Log("THEN: the run for the bedroom starts at once; the hall is in earshot and stays dirty")
	require.NotNil(t, v.out().Run, "the run started: %+v", v.out().Plan)
	assert.Equal(t, []string{"bedroom"}, v.out().Run.Targets)
	assert.Equal(t, []string{"[5]"}, v.segmentCleans())
	assert.Equal(t, "within earshot of presence:kitchen", v.skipReason("hall"))
	assert.Equal(t, []string{"study"}, v.proximity().LegacyWouldAllow, "the legacy rules allow only the dock room")

	t.Log("AND: the robot crosses the open space where the person is, and is not stopped")
	v.step("lounge", 99)
	v.step("kitchen", 98)
	v.step("hall", 97)
	v.step("bedroom", 96)
	assert.Empty(t, v.basicCommands(), "no pause and no home command")
	require.NotNil(t, v.out().Run)
	assert.False(t, v.out().Run.Aborted)
	assert.False(t, v.out().Run.Paused)
}

// GIVEN the same house and person, but presence.transit_through_occupied is false
// WHEN the bedroom is dirty
// THEN it is not cleaned: the way from the dock crosses the open space where the person is
func TestScenario_Vacuum_ProximityStart_NoTransitThroughOccupiedWhenTurnedOff(t *testing.T) {
	v := setupProximityScenario(t, proximityStudyDock+"    presence: {transit_through_occupied: false}\n", dockInStudy)
	v.quiet()

	t.Log("WHEN: a person stays in the kitchen, and the bedroom is dirty")
	v.personStaysInKitchen()
	v.markDirty("bedroom")
	v.tick()
	v.advance(10 * time.Minute)

	t.Log("THEN: nothing starts, and the plan says the way is through an occupied room")
	v.assertNothingStarted()
	assert.Contains(t, v.skipReason("bedroom"), "way from the dock enters lounge")
	assert.Equal(t, "on", v.server.GetState("input_boolean.vacuum_dirty_bedroom").State)
}

const proximityNightConfig = proximityControl + `    household:
      asleep: {off_limits: [porch]}
`

// GIVEN everyone is asleep, and the config makes the porch off limits at night
// WHEN the porch and the kitchen are dirty
// THEN the kitchen is cleaned and the porch is not
// AND the doors into the porch and into the sleeper's bedroom get virtual walls before the run
func TestScenario_Vacuum_ProximityStart_NightOffLimitsFromConfig(t *testing.T) {
	v := setupProximityScenario(t, proximityNightConfig, nil)
	v.server.SetState("input_text.vacuum_fence_saved", "", map[string]interface{}{"max": float64(255)})
	v.waitClient("input_text.vacuum_fence_saved", "")

	t.Log("GIVEN: everyone is asleep")
	v.setHomeBool("input_boolean.master_asleep", "isMasterAsleep", true)
	v.setHomeBool("input_boolean.everyone_asleep", "isEveryoneAsleep", true)
	v.quiet()
	assert.Equal(t, []string{"bedroom", "porch"}, v.proximity().OffLimits)

	t.Log("WHEN: the porch and the kitchen are dirty")
	v.markDirty("porch", "kitchen")
	v.tick()

	t.Log("THEN: the kitchen is cleaned; the porch is off limits")
	require.NotNil(t, v.out().Run, "the run started: %+v", v.out().Plan)
	assert.Equal(t, []string{"kitchen"}, v.out().Run.Targets)
	assert.Equal(t, "off limits: the household is asleep", v.skipReason("porch"))

	t.Log("AND: the doors into the off-limits rooms were walled before the run")
	assert.ElementsMatch(t, []string{"hall_bedroom", "hall_porch"}, v.out().Run.FencedDoors)
	assert.Equal(t, vacuumRestrictionsPath, v.robot.Commands()[0].Path, "the walls go up before anything else")
}

const proximityTVConfig = proximityStudyDock + `    listeners:
      - {variable: isTVPlaying, value: true, areas: [lounge], off_delay: 2m}
`

// GIVEN a playing TV puts a person in the lounge, and the dock is in the study
// WHEN the bedroom, out of earshot of the open space, is dirty
// THEN it is cleaned while the TV plays: the TV is a listener on the couch, not a hold on every run
func TestScenario_Vacuum_ProximityStart_TVListenerDoesNotBlockFarRoom(t *testing.T) {
	v := setupProximityScenario(t, proximityTVConfig, dockInStudy)
	v.setTV(false)
	v.quiet()

	t.Log("WHEN: the TV plays and the bedroom is dirty")
	v.setTV(true)
	v.markDirty("bedroom")
	v.tick()

	t.Log("THEN: the bedroom is cleaned")
	require.NotNil(t, v.out().Run, "the run started: %+v", v.out().Plan)
	assert.Equal(t, []string{"bedroom"}, v.out().Run.Targets)
	assert.True(t, v.listener("variable:isTVPlaying").Counts)
}

// GIVEN a playing TV puts a person in the lounge, and the dock is in the study
// WHEN the study, one door from the lounge, is dirty
// THEN it is not cleaned while the TV plays
// AND WHEN the TV stops, the study still waits for the listener's off delay and then for settle, and then
// the run starts by itself
func TestScenario_Vacuum_ProximityStart_TVListenerBlocksEarshotUntilOffDelayAndSettle(t *testing.T) {
	v := setupProximityScenario(t, proximityTVConfig, dockInStudy)
	v.setTV(false)
	v.quiet()

	t.Log("WHEN: the TV plays and the study is dirty")
	v.setTV(true)
	v.markDirty("study")
	v.tick()
	v.advance(10 * time.Minute)

	t.Log("THEN: nothing starts: the study is in earshot of the couch. The far rooms stay eligible")
	v.assertNothingStarted()
	assert.Equal(t, "within earshot of variable:isTVPlaying", v.skipReason("study"))
	assert.Equal(t, []string{"bedroom", "porch"}, v.proximity().ProximityWouldAllow)

	t.Log("WHEN: the TV stops")
	v.setTV(false)
	v.tick()

	t.Log("THEN: the person still counts for the off delay of 2 minutes")
	v.advance(119 * time.Second)
	assert.Equal(t, "within earshot of variable:isTVPlaying", v.skipReason("study"))
	v.assertNothingStarted()

	t.Log("AND: after the off delay the study is eligible and waits for settle, with no input change")
	v.advance(time.Second)
	assert.True(t, v.verdict("study").Eligible)
	assert.Contains(t, v.skipReason("study"), "settle")
	v.advance(119 * time.Second)
	v.assertNothingStarted()

	t.Log("THEN: the run starts when settle is over")
	v.advance(time.Second)
	require.NotNil(t, v.out().Run, "the run started: %+v", v.out().Plan)
	assert.Equal(t, []string{"study"}, v.out().Run.Targets)
}

// GIVEN a TV left playing, which is configured as a listener in the lounge
// WHEN nobody is home and the study, one door from the lounge, is dirty
// THEN the study is cleaned: a state variable does not put a person in an empty house
func TestScenario_Vacuum_ProximityStart_VariableListenerIgnoredWhenAway(t *testing.T) {
	v := setupProximityScenario(t, proximityTVConfig, dockInStudy)
	v.setTV(true)
	v.quiet()
	require.True(t, v.listener("variable:isTVPlaying").Counts, "somebody is home: the TV counts")
	require.False(t, v.verdict("study").Eligible)

	t.Log("WHEN: everybody leaves, the TV still plays, and the study is dirty")
	v.setHomeBool("input_boolean.anyone_home", "isAnyoneHome", false)
	v.markDirty("study")
	v.tick()

	t.Log("THEN: the TV listener is listed, but it does not count")
	l := v.listener("variable:isTVPlaying")
	assert.False(t, l.Counts)
	assert.NotEmpty(t, l.Note)
	assert.Equal(t, "away", v.proximity().HouseholdState)
	assert.True(t, v.verdict("study").Eligible)

	t.Log("AND: the study is cleaned after settle")
	v.advance(2 * time.Minute)
	require.NotNil(t, v.out().Run, "the run started: %+v", v.out().Plan)
	assert.Equal(t, []string{"study"}, v.out().Run.Targets)
}

// GIVEN the scheduler has just started and the study is dirty
// WHEN nobody is near
// THEN the study starts after settle (2 minutes), not after stable_for (10 minutes)
func TestScenario_Vacuum_ProximityStart_RoomStartsAfterSettleNotStableFor(t *testing.T) {
	v := setupProximityScenario(t, proximityControl, nil)

	t.Log("GIVEN: the study is dirty at the scheduler's first look")
	v.markDirty("study")
	v.tick()
	v.assertNothingStarted()
	assert.Contains(t, v.skipReason("study"), "settle")

	t.Log("WHEN: just under two minutes pass")
	v.advance(119 * time.Second)
	v.assertNothingStarted()

	t.Log("THEN: the run starts at two minutes")
	v.advance(time.Second)
	require.NotNil(t, v.out().Run, "the run started: %+v", v.out().Plan)
	assert.Equal(t, []string{"study"}, v.out().Run.Targets)
}

// GIVEN the study and the porch are dirty and have been eligible for a long time
// WHEN the hall camera sees a person once, which makes the porch wait
// THEN the study starts at once: settle is counted for each room, and a change to one room does not make the
// others wait again
func TestScenario_Vacuum_ProximityStart_SettleIsPerRoom(t *testing.T) {
	v := setupProximityScenario(t, proximityControl, nil)
	v.quiet()

	t.Log("WHEN: the hall camera sees a person, and the study and the porch are dirty")
	v.seeInHall("p")
	v.markDirty("study", "porch")
	v.tick()

	t.Log("THEN: the study starts at once, without the porch")
	require.NotNil(t, v.out().Run, "the run started: %+v", v.out().Plan)
	assert.Equal(t, []string{"study"}, v.out().Run.Targets)
	assert.Equal(t, "within earshot of presence:hall", v.skipReason("porch"))
}
