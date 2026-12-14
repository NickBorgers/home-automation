package integration

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ============================================================================
// Vacuum Near-Sleeper Delay Scenario Tests (scheduler.control: proximity)
//
// User story:
//   "Some rooms are next to a bedroom, but a sleeper does not hear the robot
//    there, so I listed the bedroom in the room's ignore_for. That is true
//    for a person who sleeps, not for a person who is falling asleep. When
//    the household goes to sleep, keep the robot out of those rooms for the
//    first half hour. Rooms no sleeper could hear may start at once."
//
// Same example house as scenario_vacuum_test.go. The sleeper is in the
// bedroom, one door from the hall. The hall has ignore_for: [bedroom].
//
//   study | hall    | bedroom      The dock is in the lounge. The lounge and
//   ------+---------+              the kitchen are one open space. Every other
//   lounge| kitchen |              room is behind a door.
//         (porch north of hall)
//
// INVARIANTS:
//   - For household.asleep.near_sleeper_delay (default 30m) after the
//     household state became asleep, ignore_for takes nothing away from a
//     sleeper: the sleeper hears every room the house map puts in earshot.
//   - A room no sleeper hears by the house map is not held back.
//   - When the delay is over, the room is eligible again with no input
//     change, and starts after settle.
//   - near_sleeper_delay: 0 turns the rule off.
//   - The time the household fell asleep is kept in memory. After a restart
//     the delay starts again.
// ============================================================================

// nearSleeperConfig is control: proximity with a hall the sleeper in the bedroom does not hear.
const nearSleeperConfig = `    rooms:
      lounge:  {segment_id: "1", full: 24h}
      kitchen: {segment_id: "2", full: 24h}
      study:   {segment_id: "3", full: 24h}
      hall:    {segment_id: "4", full: 24h, ignore_for: [bedroom]}
      bedroom: {segment_id: "5", full: 24h}
      porch:   {segment_id: "6", full: 24h}
` + proximityControl

const nearSleeperReason = "within earshot of sleeper:isMasterAsleep: ignore_for waits for near_sleeper_delay"

// setupNearSleeperScenario has one person asleep in the bedroom for a while, with the household still awake.
// The hall is eligible: its ignore_for names the bedroom.
func setupNearSleeperScenario(t *testing.T, extraConfig string) *vacuumScenario {
	t.Helper()
	v := setupProximityScenario(t, nearSleeperConfig+extraConfig, nil)
	v.server.SetState("input_text.vacuum_fence_saved", "", map[string]interface{}{"max": float64(255)})
	v.waitClient("input_text.vacuum_fence_saved", "")
	v.setHomeBool("input_boolean.master_asleep", "isMasterAsleep", true)
	v.quiet()
	require.True(t, v.verdict("hall").Eligible, "ignore_for takes the hall out of the sleeper's earshot")
	require.Nil(t, v.proximity().NearSleeperDelayUntil)
	return v
}

func (v *vacuumScenario) everyoneFallsAsleep() {
	v.t.Helper()
	v.setHomeBool("input_boolean.everyone_asleep", "isEveryoneAsleep", true)
}

// GIVEN the hall is next to the sleeper's bedroom, and its ignore_for names the bedroom
// WHEN the household falls asleep and the hall is dirty
// THEN the hall does not start for 30 minutes: the sleeper counts as a listener for it
// AND when the delay is over, the hall is eligible with no input change, and starts after settle
func TestScenario_Vacuum_NearSleeperDelay_RoomNearSleeperWaitsThenStarts(t *testing.T) {
	v := setupNearSleeperScenario(t, "")

	t.Log("WHEN: the household falls asleep, and the hall is dirty")
	v.everyoneFallsAsleep()
	v.markDirty("hall")
	v.tick()

	t.Log("THEN: nothing starts, and the skip reason and the shadow name the delay")
	v.assertNothingStarted()
	assert.Equal(t, nearSleeperReason, v.skipReason("hall"))
	hall := v.verdict("hall")
	assert.False(t, hall.Eligible)
	assert.Equal(t, nearSleeperReason, hall.Reason)
	assert.Equal(t, []string{"sleeper:isMasterAsleep"}, hall.HeardBy)
	assert.Contains(t, v.listener("sleeper:isMasterAsleep").Hears, "hall")
	until := v.proximity().NearSleeperDelayUntil
	require.NotNil(t, until, "the shadow says when the delay ends")
	assert.Equal(t, v.clk.Now().Add(30*time.Minute), *until)

	t.Log("AND: just under 30 minutes later the hall still waits")
	v.advance(29 * time.Minute)
	v.advance(59 * time.Second)
	v.assertNothingStarted()
	assert.Equal(t, nearSleeperReason, v.skipReason("hall"))

	t.Log("WHEN: the delay is over, with no input change")
	v.advance(time.Second)

	t.Log("THEN: the hall is eligible, and waits for settle")
	assert.True(t, v.verdict("hall").Eligible)
	assert.Contains(t, v.skipReason("hall"), "settle")
	assert.Nil(t, v.proximity().NearSleeperDelayUntil)
	v.advance(119 * time.Second)
	v.assertNothingStarted()

	t.Log("THEN: the run starts by itself when settle is over")
	v.advance(time.Second)
	require.NotNil(t, v.out().Run, "the run started: %+v", v.out().Plan)
	assert.Equal(t, []string{"hall"}, v.out().Run.Targets)
}

// GIVEN the same house
// WHEN the household falls asleep, and the kitchen and the hall are dirty
// THEN the kitchen, which no sleeper hears, starts at once, without the hall
func TestScenario_Vacuum_NearSleeperDelay_FarRoomStartsAtOnce(t *testing.T) {
	v := setupNearSleeperScenario(t, "")

	t.Log("WHEN: the household falls asleep, and the kitchen and the hall are dirty")
	v.everyoneFallsAsleep()
	v.markDirty("kitchen", "hall")
	v.tick()

	t.Log("THEN: the run for the kitchen starts on that tick; the hall waits for the delay")
	require.NotNil(t, v.out().Run, "the run started: %+v", v.out().Plan)
	assert.Equal(t, []string{"kitchen"}, v.out().Run.Targets)
	assert.Equal(t, nearSleeperReason, v.skipReason("hall"))
}

// GIVEN near_sleeper_delay is 0
// WHEN the household falls asleep and the hall is dirty
// THEN the hall starts at once, as before the rule
func TestScenario_Vacuum_NearSleeperDelay_ZeroTurnsTheRuleOff(t *testing.T) {
	v := setupNearSleeperScenario(t, "    household:\n      asleep: {near_sleeper_delay: 0}\n")

	t.Log("WHEN: the household falls asleep, and the hall is dirty")
	v.everyoneFallsAsleep()
	v.markDirty("hall")
	v.tick()

	t.Log("THEN: the run for the hall starts on that tick")
	require.NotNil(t, v.out().Run, "the run started: %+v", v.out().Plan)
	assert.Equal(t, []string{"hall"}, v.out().Run.Targets)
	assert.Nil(t, v.proximity().NearSleeperDelayUntil)
}

// GIVEN the household has been asleep for longer than the delay
// WHEN the app restarts
// THEN the delay starts again: the time the household fell asleep was only in memory
func TestScenario_Vacuum_NearSleeperDelay_RestartStartsTheDelayAgain(t *testing.T) {
	v := setupNearSleeperScenario(t, "")
	v.everyoneFallsAsleep()
	v.tick()
	v.advance(31 * time.Minute)
	require.True(t, v.verdict("hall").Eligible, "the delay is over")

	t.Log("WHEN: the app restarts, and the hall is dirty")
	v.restartScheduler(nearSleeperConfig)
	v.markDirty("hall")
	v.tick()

	t.Log("THEN: the hall waits for the delay again")
	v.assertNothingStarted()
	assert.Equal(t, nearSleeperReason, v.skipReason("hall"))
	v.advance(29 * time.Minute)
	v.assertNothingStarted()

	t.Log("AND: it starts after the delay and settle")
	v.advance(time.Minute)
	v.advance(2 * time.Minute)
	require.NotNil(t, v.out().Run, "the run started: %+v", v.out().Plan)
	assert.Equal(t, []string{"hall"}, v.out().Run.Targets)
}

// GIVEN the robot cleans the hall while one person sleeps in the bedroom and the household is awake
// WHEN the household falls asleep
// THEN the robot goes home at once: during the delay the sleeper hears the hall, and a sleeper who hears the
// room in progress never waits
func TestScenario_Vacuum_NearSleeperDelay_RunInNearRoomGoesHomeWhenHouseholdFallsAsleep(t *testing.T) {
	v := setupNearSleeperScenario(t, "")
	v.markDirty("hall")
	v.tick()
	require.NotNil(t, v.out().Run, "the run started: %+v", v.out().Plan)
	v.step("kitchen", 98)
	v.step("hall", 97)
	require.Equal(t, "hall", v.out().Run.Current)
	v.robot.ClearCommands()

	t.Log("WHEN: the household falls asleep")
	v.everyoneFallsAsleep()
	v.tick()

	t.Log("THEN: the robot is sent home, and the reason names the sleeper")
	assert.Equal(t, []string{"home"}, v.basicCommands())
	require.NotNil(t, v.out().Run)
	assert.True(t, v.out().Run.Aborted)
	assert.Contains(t, v.out().Run.AbortReason, "sleeper:isMasterAsleep hears room hall")
}
