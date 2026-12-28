package integration

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ============================================================================
// Vacuum Sleeper Near Scenario Tests
//
// User story:
//   "While someone sleeps, do not clean the rooms close enough to wake them,
//    even when they are more than one door away. Driving through quietly is
//    fine, so the rooms beyond still get cleaned."
//
// Same example house as scenario_vacuum_test.go. The kitchen is two doors from
// the bedroom (kitchen - hall - bedroom). The sleeper in the bedroom lists the
// kitchen in near.
//
// INVARIANTS:
//   - While the sleeper is asleep, a near room is not cleaned.
//   - A near room may still be driven through, so rooms beyond it are cleaned.
//   - A run in progress goes home when it comes to a near room of a sleeper
//     who fell asleep. The near room stays dirty.
// ============================================================================

const sleeperNearConfig = `    sleepers:
      - {state: isMasterAsleep, rooms: [bedroom], near: [kitchen]}
`

// GIVEN the kitchen and the porch are dirty, and the bedroom's sleeper lists the kitchen in near
// WHEN master is asleep
// THEN the kitchen is not cleaned, but the robot drives through it to clean the porch
func TestScenario_Vacuum_SleeperNear_RoomSkippedButDrivenThrough(t *testing.T) {
	v := setupVacuumScenarioWith(t, nil, nil, sleeperNearConfig, nil)

	t.Log("GIVEN: the kitchen and the porch are dirty")
	v.markDirty("kitchen", "porch")

	t.Log("WHEN: master is asleep")
	v.server.SetState("input_boolean.master_asleep", "on", map[string]interface{}{})
	waitForBoolState(t, v.sm, "isMasterAsleep", true)
	v.startRun()

	t.Log("THEN: the porch is cleaned; the kitchen is skipped because it is near the sleeper")
	assert.Equal(t, []string{"porch"}, v.out().Run.Targets)
	assert.Equal(t, "within earshot of sleeper:isMasterAsleep", v.skipReason("kitchen"))
	assert.Contains(t, v.out().Plan.NoClean, "hall", "the hall is next to the sleeper")
	assert.Contains(t, v.out().Plan.NoClean, "kitchen")
	assert.NotContains(t, v.out().Plan.NoEnter, "kitchen", "the kitchen may be driven through")

	t.Log("AND: driving through the kitchen and the hall does not stop the run")
	v.step("lounge", 94)
	v.step("kitchen", 93)
	v.step("hall", 92)
	v.step("porch", 91)
	v.step("porch", 90)
	require.NotNil(t, v.out().Run)
	assert.False(t, v.out().Run.Aborted, "the kitchen may be driven through")
	assert.Equal(t, "on", v.server.GetState("input_boolean.vacuum_dirty_kitchen").State, "the kitchen stays dirty")
	for _, c := range v.robot.Commands() {
		assert.NotEqual(t, "/api/v2/robot/capabilities/BasicControlCapability", c.Path, "no pause, no return")
	}
}

// GIVEN a run of the lounge and then the kitchen, while master is awake
// WHEN master falls asleep while the robot cleans the lounge
// THEN the robot goes home as soon as it comes to the kitchen, and the kitchen stays dirty
func TestScenario_Vacuum_SleeperNear_AbortWhenSleeperFallsAsleep(t *testing.T) {
	v := setupVacuumScenarioWith(t, nil, nil, sleeperNearConfig, nil)
	v.markDirty("lounge", "kitchen")
	v.startRun()
	require.Equal(t, []string{"lounge", "kitchen"}, v.out().Run.Targets)
	v.step("lounge", 97)
	v.robot.ClearCommands()

	t.Log("WHEN: master falls asleep")
	v.server.SetState("input_boolean.master_asleep", "on", map[string]interface{}{})
	waitForBoolState(t, v.sm, "isMasterAsleep", true)
	v.tick()

	assert.Empty(t, v.robot.Commands(), "the sleeper does not hear the lounge")

	t.Log("THEN: the robot is sent home when it comes to the kitchen")
	v.step("kitchen", 96)
	cmds := v.robot.Commands()
	require.Len(t, cmds, 1)
	assert.Equal(t, "/api/v2/robot/capabilities/BasicControlCapability", cmds[0].Path)
	assert.Equal(t, "home", cmds[0].Body["action"])
	assert.Contains(t, v.out().Run.AbortReason, "sleeper:isMasterAsleep hears room kitchen")

	v.step("lounge", 95)
	v.robot.SetStatus("docked", "none")
	v.step("lounge", 95)
	v.step("lounge", 95)
	assert.Equal(t, "aborted", v.out().LastRun.Outcome)
	assert.Equal(t, "on", v.server.GetState("input_boolean.vacuum_dirty_kitchen").State,
		"unfinished rooms stay dirty")
}
