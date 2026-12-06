package integration

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Manual-run user story:
// "When a run is started outside the scheduler, keep its ownership and uncertain accounting visible across
// a restart. Robot status and room visits alone must never become proof that a room was cleaned."
//
// INVARIANTS:
//   - Active map segments identify targets, but do not make an external run scheduler-owned.
//   - Missing or conflicting ownership evidence stays uncertain.
//   - Restart retains the evidence already observed for the same run.
//   - Occupancy policy still sends the robot home and awards no credit without completion evidence.

func manualRunJSON(t *testing.T, v *vacuumScenario) string {
	t.Helper()
	b, err := json.Marshal(v.out().Run)
	require.NoError(t, err)
	return string(b)
}

func TestScenario_Vacuum_ExternalRunWithActiveSegments(t *testing.T) {
	v := setupVacuumScenario(t, nil, nil)
	v.tick()

	t.Log("GIVEN: an external zone run reports active segments")
	v.robot.SetPreset("operation_mode", "vacuum_and_mop")
	v.robot.SetActiveSegments("2", "4")
	v.robot.SetStatus("cleaning", "segment")
	v.moveTo("kitchen", 90)

	t.Log("WHEN: the scheduler observes the run")
	v.tick()

	t.Log("THEN: it is external, with targets from active-segment evidence")
	require.NotNil(t, v.out().Run)
	assert.Equal(t, "external", v.out().Run.Origin)
	assert.ElementsMatch(t, []string{"kitchen", "hall"}, v.out().Run.Targets)
	assert.Contains(t, manualRunJSON(t, v), `"accounting":"segment_evidence"`)
}

func TestScenario_Vacuum_ExternalZoneRunWithoutSegmentEvidenceIsUncertain(t *testing.T) {
	v := setupVacuumScenario(t, nil, nil)
	v.tick()

	t.Log("GIVEN: an external zone run has no active-segment evidence")
	v.robot.SetPreset("operation_mode", "vacuum_and_mop")
	v.robot.SetStatus("cleaning", "zone")
	v.moveTo("kitchen", 90)

	t.Log("WHEN: the scheduler adopts it")
	v.tick()

	t.Log("THEN: targets and accounting remain explicitly uncertain")
	require.NotNil(t, v.out().Run)
	assert.Equal(t, "external", v.out().Run.Origin)
	assert.Empty(t, v.out().Run.Targets)
	assert.Contains(t, manualRunJSON(t, v), `"accounting":"uncertain"`)
}

func TestScenario_Vacuum_RestartRetainsExternalRunEvidence(t *testing.T) {
	v := setupVacuumScenario(t, nil, nil)
	v.tick()

	t.Log("GIVEN: an external run is observed cleaning a target")
	v.robot.SetPreset("operation_mode", "vacuum_and_mop")
	v.robot.SetActiveSegments("2")
	v.robot.SetStatus("cleaning", "segment")
	v.moveTo("kitchen", 90)
	v.tick()
	require.Contains(t, v.out().Run.Visited, "kitchen")

	t.Log("WHEN: the service restarts during the run")
	v.restartScheduler()
	v.tick()

	t.Log("THEN: ownership and prior evidence survive the restart")
	require.NotNil(t, v.out().Run)
	assert.Equal(t, "external", v.out().Run.Origin)
	assert.Contains(t, v.out().Run.Visited, "kitchen")
}

func TestScenario_Vacuum_AmbiguousSavedOwnershipStaysUncertain(t *testing.T) {
	v := setupVacuumScenario(t, nil, nil)
	v.tick()

	t.Log("GIVEN: durable scheduler ownership conflicts with the robot's active segments")
	v.server.SetState("input_text.vacuum_run_state",
		`{"o":"scheduler","t":"full","g":["hall"],"v":["hall"]}`, map[string]interface{}{"max": float64(255)})
	v.waitClient("input_text.vacuum_run_state", `{"o":"scheduler","t":"full","g":["hall"],"v":["hall"]}`)
	v.robot.SetPreset("operation_mode", "vacuum_and_mop")
	v.robot.SetActiveSegments("2")
	v.robot.SetStatus("cleaning", "segment")
	v.moveTo("kitchen", 90)

	t.Log("WHEN: the service starts against that ambiguous evidence")
	v.restartScheduler()
	v.tick()

	t.Log("THEN: it adopts the observed targets without claiming scheduler ownership")
	require.NotNil(t, v.out().Run)
	assert.Equal(t, "adopted", v.out().Run.Origin)
	assert.Equal(t, []string{"kitchen"}, v.out().Run.Targets)
	assert.Contains(t, manualRunJSON(t, v), `"accounting":"uncertain"`)
}

func TestScenario_Vacuum_ExternalRunOccupancyAbortAwardsNoCredit(t *testing.T) {
	v := setupVacuumScenarioWith(t, nil, nil,
		"    route_blocked_wait: 1m\n    blocked_return_after: 2m\n", nil)
	v.tick()

	t.Log("GIVEN: a targetless external run is cleaning")
	v.markDirty("kitchen")
	v.robot.SetPreset("operation_mode", "vacuum_and_mop")
	v.robot.SetStatus("cleaning", "zone")
	v.moveTo("lounge", 90)
	v.tick()

	t.Log("WHEN: it enters an occupied room")
	v.walkIntoKitchen()
	v.step("kitchen", 89)
	v.robot.SetStatus("paused", "resumable")
	v.advance(3 * time.Minute)
	assert.Contains(t, v.basicActions(), "home")
	v.robot.SetStatus("docked", "none")
	v.step("lounge", 89)
	v.step("lounge", 89)

	t.Log("THEN: the abort reason and visit evidence remain, but no room is credited")
	last := v.out().LastRun
	require.NotNil(t, last)
	assert.Equal(t, "external", last.Origin)
	assert.Equal(t, "aborted", last.Outcome)
	assert.NotEmpty(t, last.AbortReason)
	assert.Contains(t, last.Visited, "kitchen")
	assert.Empty(t, last.Done)
	assert.Equal(t, "on", v.server.GetState("input_boolean.vacuum_dirty_kitchen").State)
}
