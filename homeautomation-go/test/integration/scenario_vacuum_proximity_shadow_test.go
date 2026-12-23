package integration

import (
	"testing"
	"time"

	"homeautomation/internal/shadowstate"
	"homeautomation/internal/valetudo/valetudotest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ============================================================================
// Vacuum Proximity Shadow Scenario Tests
//
// User story:
//   "Ask one question about a room: would a person hear the robot there? A
//    person on the other side of the house should not stop a far room from
//    being cleaned, a single camera blip should not block rooms for long, and
//    at night a doorway blip should not count at all. Before the scheduler
//    acts on these rules, show me in shadow state what they would decide,
//    next to what the rules of today decide."
//
// Same example house as scenario_vacuum_test.go. Room presence and the
// scheduler share one clock, so sighting times are on the scenario's time
// line.
//
//   study | hall    | bedroom      The lounge and the kitchen are one open
//   ------+---------+              space. Every other room is behind a door.
//   lounge| kitchen |              Cameras see the lounge, the kitchen and
//         (porch north of hall)    the hall.
//
// INVARIANTS:
//   - A person hears their own open space and the rooms one door from it.
//   - A person a camera saw only briefly counts for single_sighting_ttl.
//   - While everyone is asleep, a short camera track does not count; a long,
//     recent one does.
//   - With scheduler.control: legacy (the default) the proximity model is
//     shadow only: the scheduler plans, starts and stops runs by the legacy
//     rules. scenario_vacuum_proximity_start_test.go has control: proximity.
// ============================================================================

func setupProximityScenario(t *testing.T, extraConfig string, prepare func(*valetudotest.Robot)) *vacuumScenario {
	t.Helper()
	v := setupVacuumScenarioOnClock(t, nil, nil, extraConfig, prepare, true)
	v.setHomeBool("input_boolean.anyone_home", "isAnyoneHome", true)
	v.setHomeBool("input_boolean.everyone_asleep", "isEveryoneAsleep", false)
	return v
}

func (v *vacuumScenario) setHomeBool(entity, key string, on bool) {
	v.t.Helper()
	state := "off"
	if on {
		state = "on"
	}
	v.server.SetState(entity, state, map[string]interface{}{})
	waitForBoolState(v.t, v.sm, key, on)
}

func (v *vacuumScenario) proximity() *shadowstate.VacuumProximity {
	v.t.Helper()
	p := v.out().Proximity
	require.NotNil(v.t, p, "shadow state has the proximity model's view")
	require.Empty(v.t, p.Problem)
	return p
}

func (v *vacuumScenario) listener(source string) shadowstate.VacuumListener {
	v.t.Helper()
	for _, l := range v.proximity().Listeners {
		if l.Source == source {
			return l
		}
	}
	require.Failf(v.t, "no listener", "%s is not in %+v", source, v.proximity().Listeners)
	return shadowstate.VacuumListener{}
}

func (v *vacuumScenario) verdict(room string) shadowstate.VacuumRoomVerdict {
	v.t.Helper()
	for _, r := range v.proximity().Rooms {
		if r.Room == room {
			return r
		}
	}
	require.Failf(v.t, "no verdict", "%s is not in %+v", room, v.proximity().Rooms)
	return shadowstate.VacuumRoomVerdict{}
}

// seeInHall sends one Frigate track of a person who comes out of the kitchen doorway into the hall and is
// then lost, and waits until the hub has the sighting.
func (v *vacuumScenario) seeInHall(id string) {
	v.t.Helper()
	publishFrigate(v.t, v.server, "new", id, "cam_hall", []string{})
	publishFrigate(v.t, v.server, "update", id, "cam_hall", []string{"hall_to_kitchen"}, "hall_to_kitchen")
	publishFrigate(v.t, v.server, "update", id, "cam_hall", []string{"hall_to_kitchen", "hall"}, "hall")
	publishFrigate(v.t, v.server, "end", id, "cam_hall", []string{"hall_to_kitchen", "hall"}, "hall")
	v.waitSeen("hall")
}

// waitSeen waits until the hub says a camera saw a person in the area at the scenario's present time.
func (v *vacuumScenario) waitSeen(area string) {
	v.t.Helper()
	require.Eventually(v.t, func() bool {
		st, ok := v.hub.Status(area)
		return ok && st.Occupied && st.LastSeen.Equal(v.clk.Now())
	}, 5*time.Second, 10*time.Millisecond, "the hub has a sighting in the "+area+" at the present time")
}

func (v *vacuumScenario) assertNothingStarted() {
	v.t.Helper()
	assert.Nil(v.t, v.out().Run, "no run")
	assert.Empty(v.t, v.segmentCleans(), "no clean command")
}

// The dock is in the study for this scenario: behind a door from the open space. Control is legacy.
const proximityDockInStudy = `    dock_room: study
`

// GIVEN the dock is in the study, behind a door from the lounge, and the bedroom is dirty
// WHEN a person stands in the kitchen, which is one open space with the lounge
// THEN the proximity model would still let the bedroom and the porch be cleaned: they are behind the hall,
// out of earshot, and the robot may drive past the person to reach them
// AND the scheduler itself still follows the legacy rules and starts nothing
func TestScenario_Vacuum_ProximityShadow_FarRoomEligibleWhileOpenPlanOccupied(t *testing.T) {
	v := setupProximityScenario(t, proximityDockInStudy, func(robot *valetudotest.Robot) {
		c := vacuumCentres["study"]
		px, py := vacuumPixel(c[0], c[1])
		robot.SetChargerPixel(px, py)
		robot.SetRobotPixel(px, py, true)
	})

	t.Log("GIVEN: the bedroom is dirty, and nobody is in a room a camera sees")
	v.markDirty("bedroom")
	v.tick()
	p := v.proximity()
	assert.Equal(t, "legacy", p.Control)
	assert.Equal(t, "awake", p.HouseholdState)
	assert.Equal(t, "normal", p.CameraTrust)
	assert.Empty(t, p.Listeners)
	assert.Equal(t, vacuumRoomsSorted(), p.ProximityWouldAllow)
	assert.Equal(t, vacuumRoomsSorted(), p.LegacyWouldAllow)

	t.Log("WHEN: a person walks into the kitchen and the camera sees them there for 20 seconds")
	v.walkIntoKitchen()
	v.tick()
	assert.Equal(t, "sighted", v.listener("presence:kitchen").Confidence, "one sighting is not yet a person who stays")
	v.clk.Advance(20 * time.Second)
	publishFrigate(t, v.server, "update", "p", "cam_kitchen", []string{"kitchen_to_hall", "kitchen"}, "kitchen")
	v.waitSeen("kitchen")
	v.tick()

	t.Log("THEN: the person is a confirmed listener in the whole open space, and hears the rooms one door from it")
	l := v.listener("presence:kitchen")
	assert.Equal(t, "confirmed", l.Confidence)
	assert.True(t, l.Counts)
	assert.True(t, l.Fresh)
	assert.Equal(t, []string{"kitchen", "lounge"}, l.Rooms, "the kitchen and the lounge are one room to a person")
	assert.Equal(t, []string{"hall", "kitchen", "lounge", "study"}, l.Hears)

	t.Log("AND: the far rooms stay eligible; the rooms in earshot do not")
	p = v.proximity()
	assert.Equal(t, []string{"bedroom", "porch"}, p.ProximityWouldAllow)
	assert.True(t, v.verdict("bedroom").Eligible)
	assert.NotNil(t, v.verdict("bedroom").EligibleSince)
	for _, room := range []string{"kitchen", "lounge", "hall", "study"} {
		assert.Equal(t, "within earshot of presence:kitchen", v.verdict(room).Reason, room)
		assert.Equal(t, []string{"presence:kitchen"}, v.verdict(room).HeardBy, room)
	}

	t.Log("AND: the legacy rules allow only the dock room: every other way crosses the occupied open space")
	assert.Equal(t, []string{"study"}, p.LegacyWouldAllow)

	t.Log("AND: with control: legacy the scheduler follows the legacy rules: the bedroom is not cleaned")
	require.NotNil(t, v.out().Plan)
	assert.Empty(t, v.out().Plan.Rooms)
	assert.Contains(t, v.skipReason("bedroom"), "way from the dock enters lounge")
	v.advance(10 * time.Minute)
	v.advance(30 * time.Second)
	v.assertNothingStarted()
	assert.Equal(t, "on", v.server.GetState("input_boolean.vacuum_dirty_bedroom").State)
}

// GIVEN nobody is in a room a camera sees
// WHEN the hall camera sees a person once, and then never again
// THEN the rooms that person would hear are blocked for 60 seconds in the proximity model, and are eligible
// again after that, although the token is still in the hall
// AND WHEN the camera sees a person in the hall again, they count again
func TestScenario_Vacuum_ProximityShadow_SingleSightingExpiresIn60s(t *testing.T) {
	v := setupProximityScenario(t, "", nil)
	v.tick()
	require.Equal(t, vacuumRoomsSorted(), v.proximity().ProximityWouldAllow)

	t.Log("WHEN: the hall camera sees a person once")
	v.seeInHall("p")
	v.tick()

	t.Log("THEN: a sighted listener in the hall blocks the hall, the rooms one door from it, and the lounge,")
	t.Log("      which is one open space with the kitchen")
	l := v.listener("presence:hall")
	assert.Equal(t, "sighted", l.Confidence)
	assert.True(t, l.Counts)
	assert.False(t, l.Fresh, "a single sighting never interrupts a run")
	assert.Equal(t, []string{"bedroom", "hall", "kitchen", "lounge", "porch"}, l.Hears)
	assert.Equal(t, []string{"study"}, v.proximity().ProximityWouldAllow)
	assert.Equal(t, "within earshot of presence:hall", v.verdict("kitchen").Reason)

	t.Log("AND: 60 seconds later it still counts")
	v.advance(30 * time.Second)
	v.advance(30 * time.Second)
	assert.True(t, v.listener("presence:hall").Counts)
	assert.Equal(t, []string{"study"}, v.proximity().ProximityWouldAllow)

	t.Log("WHEN: one more second passes with no new sighting")
	v.advance(time.Second)

	t.Log("THEN: the token is still in the hall, but it no longer counts, and every room is eligible")
	occ, known := v.hub.Occupied("hall")
	require.True(t, occ && known, "room presence still has the token")
	l = v.listener("presence:hall")
	assert.False(t, l.Counts)
	assert.NotEmpty(t, l.Note)
	assert.Equal(t, vacuumRoomsSorted(), v.proximity().ProximityWouldAllow)
	since := v.verdict("kitchen").EligibleSince
	require.NotNil(t, since)
	assert.Equal(t, v.clk.Now(), *since, "the kitchen became eligible when the sighting expired")

	t.Log("AND: the legacy rules still block the hall and the rooms behind it")
	assert.Equal(t, []string{"kitchen", "lounge", "study"}, v.proximity().LegacyWouldAllow)

	t.Log("WHEN: the camera sees a person in the hall again")
	v.clk.Advance(30 * time.Second)
	publishFrigate(t, v.server, "new", "q", "cam_hall", []string{"hall"}, "hall")
	publishFrigate(t, v.server, "end", "q", "cam_hall", []string{"hall"}, "hall")
	v.waitSeen("hall")
	v.tick()

	t.Log("THEN: the listener counts again: the sightings now span more than 15 seconds, so it is confirmed")
	l = v.listener("presence:hall")
	assert.Equal(t, "confirmed", l.Confidence)
	assert.True(t, l.Counts)
	assert.Equal(t, []string{"study"}, v.proximity().ProximityWouldAllow)

	t.Log("AND: a confirmed listener does not expire after 60 seconds")
	v.advance(5 * time.Minute)
	assert.True(t, v.listener("presence:hall").Counts)
	v.assertNothingStarted()
}

const proximityAsleepConfig = `    household:
      asleep: {off_limits: [bedroom]}
`

// GIVEN everyone is asleep, and the bedroom is off limits at night
// WHEN the hall camera reports a person for a moment
// THEN the proximity model ignores the blip: the kitchen and the porch stay eligible
// AND WHEN the camera keeps seeing a person in the hall for more than 30 seconds, that person counts
func TestScenario_Vacuum_ProximityShadow_AsleepIgnoresDoorwayBlip(t *testing.T) {
	v := setupProximityScenario(t, proximityAsleepConfig, nil)

	t.Log("GIVEN: everyone is asleep")
	v.setHomeBool("input_boolean.master_asleep", "isMasterAsleep", true)
	v.setHomeBool("input_boolean.everyone_asleep", "isEveryoneAsleep", true)
	v.tick()
	p := v.proximity()
	assert.Equal(t, "asleep", p.HouseholdState)
	assert.Equal(t, "strict", p.CameraTrust)
	assert.Equal(t, []string{"bedroom"}, p.OffLimits)
	sleeper := v.listener("sleeper:isMasterAsleep")
	assert.Equal(t, "trusted", sleeper.Confidence)
	assert.Equal(t, []string{"bedroom", "hall"}, sleeper.Hears)
	assert.Equal(t, []string{"kitchen", "lounge", "porch", "study"}, p.ProximityWouldAllow)
	assert.Equal(t, "off limits: the household is asleep", v.verdict("bedroom").Reason)
	assert.Equal(t, "within earshot of sleeper:isMasterAsleep", v.verdict("hall").Reason)

	t.Log("WHEN: the hall camera reports a person for a moment")
	v.seeInHall("p")
	v.tick()

	t.Log("THEN: the blip is listed, but it does not count, and the same rooms stay eligible")
	l := v.listener("presence:hall")
	assert.Equal(t, "sighted", l.Confidence)
	assert.False(t, l.Counts)
	assert.Equal(t, "seen for less than 30s", l.Note)
	assert.Equal(t, []string{"kitchen", "lounge", "porch", "study"}, v.proximity().ProximityWouldAllow)
	assert.NotContains(t, v.verdict("kitchen").HeardBy, "presence:hall")

	t.Log("AND: the legacy rules take the blip for a person and block the hall and the porch behind it")
	assert.Equal(t, []string{"kitchen", "lounge", "study"}, v.proximity().LegacyWouldAllow)

	t.Log("WHEN: someone is really up: the camera sees a person in the hall again 35 seconds later")
	v.clk.Advance(35 * time.Second)
	publishFrigate(t, v.server, "new", "q", "cam_hall", []string{"hall"}, "hall")
	publishFrigate(t, v.server, "end", "q", "cam_hall", []string{"hall"}, "hall")
	v.waitSeen("hall")
	v.tick()

	t.Log("THEN: the person counts, and the rooms in earshot of the hall are not eligible")
	l = v.listener("presence:hall")
	assert.True(t, l.Counts)
	assert.Equal(t, []string{"study"}, v.proximity().ProximityWouldAllow)
	assert.Equal(t, []string{"presence:hall"}, v.verdict("kitchen").HeardBy)

	t.Log("AND: 90 seconds after the last sighting, the person no longer counts at night")
	v.advance(91 * time.Second)
	assert.False(t, v.listener("presence:hall").Counts)
	assert.Equal(t, []string{"kitchen", "lounge", "porch", "study"}, v.proximity().ProximityWouldAllow)
	v.assertNothingStarted()
}

func vacuumRoomsSorted() []string {
	return []string{"bedroom", "hall", "kitchen", "lounge", "porch", "study"}
}
