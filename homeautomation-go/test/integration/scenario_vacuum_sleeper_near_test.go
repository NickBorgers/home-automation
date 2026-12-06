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
//   - A run in progress goes home when the sleeper falls asleep and a near
//     room is still to be cleaned. The near room stays dirty.
// ============================================================================

const sleeperNearConfig = `    sleepers:
      - {state: isMasterAsleep, rooms: [bedroom], near: [kitchen]}
`

// GIVEN the study, the kitchen and the porch are dirty, and the bedroom's sleeper lists the kitchen in near
// WHEN master is asleep
// THEN the kitchen is not cleaned, but the robot drives through it to clean the porch
func TestScenario_Vacuum_SleeperNear_RoomSkippedButDrivenThrough(t *testing.T) {
	v := setupVacuumScenarioWith(t, nil, nil, sleeperNearConfig, nil)

	t.Log("GIVEN: the study, the kitchen and the porch are dirty")
	v.markDirty("study", "kitchen", "porch")

	t.Log("WHEN: master is asleep")
	v.server.SetState("input_boolean.master_asleep", "on", map[string]interface{}{})
	waitForBoolState(t, v.sm, "isMasterAsleep", true)
	v.startRun()

	t.Log("THEN: the study and the porch are cleaned; the kitchen is skipped because it is near the sleeper")
	assert.ElementsMatch(t, []string{"study", "porch"}, v.out().Run.Targets)
	assert.Equal(t, "near sleeper room bedroom", v.skipReason("kitchen"))
	assert.Contains(t, v.out().Plan.NoClean, "hall", "the hall is next to the sleeper")
	assert.Contains(t, v.out().Plan.NoClean, "kitchen")
	assert.NotContains(t, v.out().Plan.NoEnter, "kitchen", "the kitchen may be driven through")

	t.Log("AND: driving through the kitchen and the hall does not stop the run")
	v.step("study", 97)
	v.step("study", 95)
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

// GIVEN a run of the study and then the kitchen, while master is awake
// WHEN master falls asleep while the robot cleans the study
// THEN the robot goes home at once, and the kitchen stays dirty
func TestScenario_Vacuum_SleeperNear_AbortWhenSleeperFallsAsleep(t *testing.T) {
	v := setupVacuumScenarioWith(t, nil, nil, sleeperNearConfig, nil)
	v.markDirty("study", "kitchen")
	v.startRun()
	require.Equal(t, []string{"study", "kitchen"}, v.out().Run.Targets)
	v.step("study", 97)
	v.robot.ClearCommands()

	t.Log("WHEN: master falls asleep")
	v.server.SetState("input_boolean.master_asleep", "on", map[string]interface{}{})
	waitForBoolState(t, v.sm, "isMasterAsleep", true)
	v.tick()

	t.Log("THEN: the robot is sent home; the way from the study through the lounge is clear")
	cmds := v.robot.Commands()
	require.Len(t, cmds, 1)
	assert.Equal(t, "/api/v2/robot/capabilities/BasicControlCapability", cmds[0].Path)
	assert.Equal(t, "home", cmds[0].Body["action"])
	assert.Contains(t, v.out().Run.AbortReason, "near sleeper room bedroom")

	v.step("lounge", 95)
	v.robot.SetStatus("docked", "none")
	v.step("lounge", 95)
	v.step("lounge", 95)
	assert.Equal(t, "aborted", v.out().LastRun.Outcome)
	assert.Equal(t, "on", v.server.GetState("input_boolean.vacuum_dirty_kitchen").State,
		"unfinished rooms stay dirty")
}
