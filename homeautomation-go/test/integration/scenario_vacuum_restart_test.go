package integration

import (
	"context"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"homeautomation/internal/housemap"
	"homeautomation/internal/plugins/vacuum"
	"homeautomation/internal/shadowstate"
	"homeautomation/internal/valetudo"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// ============================================================================
// Vacuum Restart Scenario Tests
//
// User story:
//   "The scheduler is the only thing that drives the robot. When the app
//    restarts in the middle of a run, the run goes on. The rooms the robot
//    cleans after the restart must be marked clean, the same as before it."
//
// Same example house as scenario_vacuum_test.go.
//
// INVARIANTS:
//   - A run found in progress is the scheduler's own run. Its targets come
//     from the segments the robot's map marks active for the current job.
//   - The room the robot is cleaning when the run is found counts as the
//     room being cleaned at once, and is marked clean when the run completes.
//   - A battery drop seen only in part is not learned: not for the room the
//     robot was already in, and not for the trip.
// ============================================================================

// restartScheduler stops the scheduler and starts a new one on the same Home Assistant, robot and occupancy
// hub, as a deploy does.
func (v *vacuumScenario) restartScheduler(extraConfig ...string) {
	v.t.Helper()
	v.sched.Stop()
	m, err := housemap.Load(filepath.Join("..", "..", "internal", "housemap", "testdata", "example_house_map.yaml"))
	require.NoError(v.t, err)
	m.Valetudo = &housemap.Valetudo{PixelSizeM: 0.05, AnchorPx: []float64{0, 400}, AnchorM: []float64{0, 0},
		DockM: []float64{1, 1}}
	extra := ""
	if len(extraConfig) > 0 {
		extra = extraConfig[0]
	}
	cfg := loadVacuumSchedulerConfig(v.t, v.robot.URL, extra)
	v.shadow = shadowstate.NewVacuumTracker()
	logCore, logs := observer.New(zap.InfoLevel)
	v.logs = logs
	v.sched = vacuum.NewScheduler(context.Background(), v.client, v.sm, cfg, m,
		valetudo.NewClient(v.robot.URL, nil), v.hub, v.shadow, nil, zap.New(logCore), false, v.clk)
	v.sched.SetManualTicksForTest()
	require.NoError(v.t, v.sched.Start())
	v.t.Cleanup(v.sched.Stop)
}

// GIVEN a run of the kitchen and the hall, with kitchen cleaning inferred and the robot cleaning the hall
// WHEN the app restarts, and the robot cleans the hall for 30 more seconds and docks
// THEN the found run is tracked as the scheduler's own, and the hall is marked clean
func TestScenario_Vacuum_RestartMidRunCreditsRemainingRoom(t *testing.T) {
	v := setupVacuumScenario(t, nil, nil)

	t.Log("GIVEN: the kitchen and the hall are dirty, and the run starts")
	v.markDirty("kitchen", "hall")
	v.startRun()
	require.Equal(t, []string{"kitchen", "hall"}, v.out().Run.Targets)

	t.Log("AND: the robot cleans the kitchen, then moves on to the hall")
	v.step("kitchen", 99)
	v.step("kitchen", 98)
	v.step("hall", 97)
	v.step("hall", 97)
	v.step("hall", 96)
	assert.Equal(t, "on", v.server.GetState("input_boolean.vacuum_dirty_kitchen").State)
	assert.Equal(t, []string{"kitchen"}, v.out().Run.Inferred)
	require.Equal(t, "hall", v.out().Run.Current)
	v.step("hall", 95)

	t.Log("WHEN: the app restarts in the middle of the run")
	v.restartScheduler()
	v.robot.ClearCommands()
	v.tick()

	t.Log("THEN: the run in progress is tracked as the scheduler's own, with the hall as its target")
	run := v.out().Run
	require.NotNil(t, run, "the run in progress is tracked")
	assert.Equal(t, "scheduler", run.Origin)
	assert.Equal(t, "full", run.Treatment)
	assert.Equal(t, []string{"hall", "kitchen"}, run.Targets,
		"the job's active segments are rebuilt from the robot map")
	assert.Equal(t, "hall", run.Current, "the room the robot is cleaning counts at once")

	t.Log("WHEN: the robot cleans the hall for 30 more seconds, then goes home and docks")
	v.step("hall", 94)
	v.robot.SetStatus("returning", "resumable")
	v.step("kitchen", 94)
	v.step("lounge", 94)
	v.robot.SetStatus("docked", "none")
	v.step("lounge", 94)
	v.step("lounge", 94)

	t.Log("THEN: the run completed and the hall is marked clean")
	waitForServerState(t, v.server, "input_boolean.vacuum_dirty_hall", "off")
	last := v.out().LastRun
	require.NotNil(t, last)
	assert.Equal(t, "completed", last.Outcome)
	assert.Equal(t, []string{"hall"}, last.Done)
	assert.Equal(t, "on", v.server.GetState("input_boolean.vacuum_dirty_kitchen").State,
		"pre-restart inference is not promoted after the process loses that evidence")

	t.Log("AND: no battery cost is learned from a drop seen only in part")
	assert.Equal(t, "0.0", v.server.GetState("input_number.vacuum_cost_hall").State)
	assert.Equal(t, "0.0", v.server.GetState("input_number.vacuum_cost_trip").State)

	t.Log("AND: the new scheduler sent the robot no new job")
	assert.Empty(t, v.segmentCleans())
}

// misfitConfig names a room the example house does not have, so the config does not fit the house map.
const misfitConfig = `    household:
      asleep: {off_limits: [attic]}
`

// GIVEN the robot is cleaning with temporary walls installed
// WHEN the app restarts with a config that does not fit the house map
// THEN the scheduler does not run and says why, and the robot is sent home: nothing would watch it
// AND the owner's restrictions are restored after docking
func TestScenario_Vacuum_RestartWithMisfitConfigSendsRobotHome(t *testing.T) {
	v := setupVacuumScenario(t, map[string]time.Duration{"study": 30 * time.Hour}, nil)
	v.server.SetState("input_text.vacuum_fence_saved", "", map[string]interface{}{"max": float64(255)})
	v.waitClient("input_text.vacuum_fence_saved", "")
	v.robot.SetRestrictions(vacuumOwnerZone)
	v.setHomeBool("input_boolean.master_asleep", "isMasterAsleep", true)
	v.startRun()
	require.Equal(t, []string{"hall_bedroom"}, v.out().Run.FencedDoors)
	fenced := v.robot.Restrictions()
	const saved = `{"w":[],"z":[["r",3005,4150,3085,4205]]}`
	v.waitClient("input_text.vacuum_fence_saved", saved)

	t.Log("GIVEN: the robot is in the middle of a fenced job")
	v.setRobotCleaning("study", 90, "3")
	v.robot.ClearCommands()

	t.Log("WHEN: the app restarts with an off_limits room that is not in the house map")
	v.restartScheduler(misfitConfig + "    track_interval: 10ms\n")

	t.Log("THEN: the scheduler does not run, and says which key is wrong")
	assert.False(t, v.out().Configured)
	assert.Contains(t, v.out().Reason, `scheduler.household.asleep.off_limits: "attic" is not a room in the house map`)
	assert.Equal(t, 1, v.logs.FilterLevelExact(zap.ErrorLevel).FilterMessage("Vacuum scheduler not running").Len())

	t.Log("AND: the robot is sent home, once")
	assert.Equal(t, []string{"home"}, v.basicActions())
	v.robot.SetStatus("returning", "none")
	require.Never(t, func() bool { return v.robot.Restrictions() != fenced }, 100*time.Millisecond, 10*time.Millisecond)
	assert.Equal(t, saved, v.server.GetState("input_text.vacuum_fence_saved").State)

	t.Log("WHEN: the robot docks but the first attempt to read its restrictions fails")
	v.robot.Fail(vacuumRestrictionsPath, http.StatusServiceUnavailable)
	v.robot.SetStatus("docked", "none")
	const restoreFailed = "Vacuum could not restore the owner's virtual restrictions; will try again"
	require.Eventually(t, func() bool {
		return v.logs.FilterMessage(restoreFailed).Len() > 0
	}, 2*time.Second, 10*time.Millisecond, "the first docked restore attempt fails")
	assert.Equal(t, fenced, v.robot.Restrictions())
	assert.Equal(t, saved, v.server.GetState("input_text.vacuum_fence_saved").State)

	t.Log("THEN: a later poll restores the owner's exact restrictions and no new job starts")
	v.robot.Fail(vacuumRestrictionsPath, 0)
	assert.Eventually(t, func() bool {
		return v.server.GetState("input_text.vacuum_fence_saved").State == ""
	}, 2*time.Second, 10*time.Millisecond, "the saved fence is cleared after restoration")
	assert.JSONEq(t, vacuumOwnerZone, v.robot.Restrictions())
	assert.Equal(t, []string{"home"}, v.basicActions())
	assert.Empty(t, v.segmentCleans())
}

// GIVEN the robot is on the dock
// WHEN the app restarts with a config that does not fit the house map
// THEN the robot gets no command
func TestScenario_Vacuum_RestartWithMisfitConfigLeavesDockedRobotAlone(t *testing.T) {
	v := setupVacuumScenario(t, nil, nil)
	v.robot.ClearCommands()

	v.restartScheduler(misfitConfig)

	assert.False(t, v.out().Configured)
	assert.Empty(t, v.robot.Commands())
}

func TestScenario_Vacuum_RestartWithMisfitConfigRestoresFenceWhenAlreadyDocked(t *testing.T) {
	v := setupVacuumScenario(t, map[string]time.Duration{"study": 30 * time.Hour}, nil)
	v.server.SetState("input_text.vacuum_fence_saved", "", map[string]interface{}{"max": float64(255)})
	v.waitClient("input_text.vacuum_fence_saved", "")
	v.robot.SetRestrictions(vacuumOwnerZone)
	v.setHomeBool("input_boolean.master_asleep", "isMasterAsleep", true)
	v.startRun()
	require.Equal(t, []string{"hall_bedroom"}, v.out().Run.FencedDoors)
	v.waitClient("input_text.vacuum_fence_saved", `{"w":[],"z":[["r",3005,4150,3085,4205]]}`)
	v.robot.SetStatus("docked", "none")
	v.robot.ClearCommands()

	v.restartScheduler(misfitConfig)

	assert.False(t, v.out().Configured)
	waitForServerState(t, v.server, "input_text.vacuum_fence_saved", "")
	assert.JSONEq(t, vacuumOwnerZone, v.robot.Restrictions())
	assert.Empty(t, v.basicActions())
	assert.Empty(t, v.segmentCleans())
}
