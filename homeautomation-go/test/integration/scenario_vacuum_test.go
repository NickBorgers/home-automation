package integration

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"homeautomation/internal/clock"
	"homeautomation/internal/ha"
	"homeautomation/internal/housemap"
	"homeautomation/internal/plugins/roompresence"
	"homeautomation/internal/plugins/vacuum"
	"homeautomation/internal/shadowstate"
	"homeautomation/internal/state"
	"homeautomation/internal/testlogger"
	"homeautomation/internal/valetudo"
	"homeautomation/internal/valetudo/valetudotest"
	"homeautomation/pkg/occupancy"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// ============================================================================
// Vacuum Scheduler Scenario Tests
//
// User story:
//   "Clean the rooms that are dirty, when nobody is in the way and nobody is
//    asleep next door, and only as much as the battery allows."
//
// The house is the made-up example from docs/architecture/HOUSE_MAP.md, with
// room presence running on its example config. Frigate events reach room
// presence through the mock Home Assistant, room presence publishes into the
// occupancy hub, and the vacuum scheduler reads the hub. The robot is a fake
// Valetudo server.
//
//   study | hall    | bedroom      The dock is in the lounge.
//   ------+---------+              The only way from the lounge to the hall,
//   lounge| kitchen |              the bedroom and the porch is through the
//         (porch north of hall)    kitchen. The lounge and the kitchen are
//                                  joined by an opening, so they are one room.
//
// INVARIANTS:
//   - Rule 1: the robot never drives through a room where a person is. Rooms
//     joined by openings count as one room.
//   - Rule 2: a sleeper's room and its door neighbours are not cleaned, but
//     may be driven through.
//   - Rule 3: a run starts at 70 % or more, and only when battery minus 30 % is
//     at least the cost margin times trip plus rooms.
//   - A run is a seed room and the dirty rooms next to it, not every dirty
//     room. See scenario_vacuum_batch_test.go.
//   - Leaving a room and dwelling in the next target infers progress. The room is credited when the run ends,
//     whether it completed or was interrupted.
//   - When someone walks into the next room, the robot goes home and the
//     unfinished rooms stay dirty.
// ============================================================================

var vacuumT0 = time.Date(2026, 11, 10, 14, 0, 0, 0, time.UTC)

var vacuumRooms = []string{"lounge", "kitchen", "study", "hall", "bedroom", "porch"}

// Room centres of the example house, in metres.
var vacuumCentres = map[string][2]float64{
	"lounge": {3, 2.5}, "kitchen": {8, 2.5}, "study": {2, 7}, "hall": {7, 6.5}, "bedroom": {12, 5.5},
	"porch": {6.5, 9},
}

type vacuumScenario struct {
	t      *testing.T
	server *MockHAServer
	client *ha.Client
	sm     *state.Manager
	robot  *valetudotest.Robot
	hub    *occupancy.Hub
	rp     *roompresence.Manager
	clk    *clock.MockClock
	sched  *vacuum.Scheduler
	shadow *shadowstate.VacuumTracker
	logs   *observer.ObservedLogs
}

// vacuumPixel turns a house point into a Valetudo map pixel for the frame set below.
func vacuumPixel(x, y float64) (float64, float64) {
	return x / 0.05, 400 - y/0.05
}

func setupVacuumScenario(t *testing.T, cleanedAgo map[string]time.Duration, costs map[string]float64) *vacuumScenario {
	t.Helper()
	return setupVacuumScenarioWith(t, cleanedAgo, costs, "", nil)
}

// setupVacuumScenarioWith is setupVacuumScenario with extra scheduler config lines, indented as keys of
// scheduler:, and an optional hook that prepares the fake robot before the scheduler starts.
func setupVacuumScenarioWith(t *testing.T, cleanedAgo map[string]time.Duration, costs map[string]float64,
	extraConfig string, prepare func(robot *valetudotest.Robot)) *vacuumScenario {
	t.Helper()
	return setupVacuumScenarioOnClock(t, cleanedAgo, costs, extraConfig, prepare, false)
}

// setupVacuumScenarioOnClock is setupVacuumScenarioWith. With sharedClock, room presence runs on the
// scenario's mock clock too, so sighting times and the scheduler's time are on one time line.
func setupVacuumScenarioOnClock(t *testing.T, cleanedAgo map[string]time.Duration, costs map[string]float64,
	extraConfig string, prepare func(robot *valetudotest.Robot), sharedClock bool) *vacuumScenario {
	t.Helper()
	server, client, sm, baseCleanup := setupTest(t)
	t.Cleanup(baseCleanup)

	// Every room has its helpers. Rooms were cleaned an hour ago unless the test says otherwise.
	for _, room := range vacuumRooms {
		ago := time.Hour
		if d, ok := cleanedAgo[room]; ok {
			ago = d
		}
		server.SetState("input_boolean.vacuum_dirty_"+room, "off", map[string]interface{}{})
		server.SetState("input_datetime.vacuum_cleaned_"+room, "", map[string]interface{}{
			"timestamp": float64(vacuumT0.Add(-ago).Unix())})
		server.SetState("input_number.vacuum_cost_"+room, fmt.Sprintf("%.1f", costs[room]), map[string]interface{}{})
	}
	server.SetState("input_number.vacuum_cost_trip", fmt.Sprintf("%.1f", costs["trip"]), map[string]interface{}{})
	server.SetState("input_boolean.master_asleep", "off", map[string]interface{}{})
	server.SetState("input_boolean.vacuum_water_empty", "off", map[string]interface{}{})
	server.SetState("input_text.vacuum_run_state", "", map[string]interface{}{"max": float64(255)})
	server.SetState("sensor.valetudo_mellowslimyloris_error", "No error", map[string]interface{}{})
	server.SetState("sensor.valetudo_mellowslimyloris_freshwater_dock_component", "empty", map[string]interface{}{})
	require.Eventually(t, func() bool {
		st, err := client.GetState("input_number.vacuum_cost_trip")
		return err == nil && st != nil
	}, 5*time.Second, 10*time.Millisecond)

	// Room presence on the example config, publishing into the hub.
	hub := occupancy.NewHub()
	rpCfg, err := roompresence.LoadConfig(filepath.Join("..", "..", "internal", "plugins", "roompresence",
		"testdata", "example_config.yaml"))
	require.NoError(t, err)
	clk := clock.NewMockClock(vacuumT0)
	rp := roompresence.NewManager(context.Background(), client, sm, rpCfg, "", testlogger.New(), false, nil)
	if sharedClock {
		rp.SetNowForTest(clk.Now)
	}
	rp.SetOccupancy(hub)
	require.NoError(t, rp.Start())
	t.Cleanup(rp.Stop)
	require.Eventually(t, func() bool { return server.MQTTSubscriptionCount() == 2 }, 5*time.Second,
		10*time.Millisecond)
	require.Eventually(t, func() bool { return len(hub.Areas()) == 6 }, 5*time.Second, 10*time.Millisecond)

	// The example house map, with a Valetudo frame: 5 cm pixels, no rotation, the dock in the lounge.
	m, err := housemap.Load(filepath.Join("..", "..", "internal", "housemap", "testdata", "example_house_map.yaml"))
	require.NoError(t, err)
	m.Valetudo = &housemap.Valetudo{PixelSizeM: 0.05, AnchorPx: []float64{0, 400}, AnchorM: []float64{0, 0},
		DockM: []float64{1, 1}}

	robot := valetudotest.New()
	t.Cleanup(robot.Close)
	robot.SetChargerPixel(vacuumPixel(1, 1))
	px, py := vacuumPixel(1, 1)
	robot.SetRobotPixel(px, py, true)
	if prepare != nil {
		prepare(robot)
	}

	cfg := loadVacuumSchedulerConfig(t, robot.URL, extraConfig)
	tracker := shadowstate.NewVacuumTracker()
	logCore, logs := observer.New(zap.InfoLevel)
	s := vacuum.NewScheduler(context.Background(), client, sm, cfg, m, valetudo.NewClient(robot.URL, nil), hub,
		tracker, nil, zap.New(logCore), false, clk)
	s.SetManualTicksForTest()
	require.NoError(t, s.Start())
	t.Cleanup(s.Stop)

	return &vacuumScenario{t: t, server: server, client: client, sm: sm, robot: robot, hub: hub, rp: rp, clk: clk,
		sched: s, shadow: tracker, logs: logs}
}

// vacuumRoomsConfig is the scenario's rooms: section, unless the extra config starts with its own.
const vacuumRoomsConfig = `    rooms:
      lounge:  {segment_id: "1", full: 24h}
      kitchen: {segment_id: "2", full: 24h}
      study:   {segment_id: "3", full: 24h}
      hall:    {segment_id: "4", full: 24h}
      bedroom: {segment_id: "5", full: 24h}
      porch:   {segment_id: "6", full: 24h}
`

// vacuumSleepersConfig is the scenario's sleepers: section, unless the extra config starts with its own.
const vacuumSleepersConfig = `    sleepers:
      - {state: isMasterAsleep, rooms: [bedroom]}
`

// loadVacuumSchedulerConfig loads the scenario config. Extra config that starts with "    rooms:" replaces
// the default rooms; extra config with a "    sleepers:" key replaces the default sleepers; extra config
// with a "    batch:" key replaces the scenario's batch caps.
func loadVacuumSchedulerConfig(t *testing.T, url, extra string) *vacuum.SchedulerConfig {
	t.Helper()
	rooms := vacuumRoomsConfig
	if strings.HasPrefix(extra, "    rooms:") {
		rooms = ""
	}
	sleepers := vacuumSleepersConfig
	if strings.HasPrefix(extra, "    sleepers:") || strings.Contains(extra, "\n    sleepers:") {
		sleepers = ""
	}
	// A room of the example house costs 4 % to 18 % by the first guess, so the default cost cap of 10 % would
	// make most runs one room. Tests about the caps set batch: themselves.
	batch := "    batch: {max_cost: 100}\n"
	if strings.Contains(extra, "    batch:") {
		batch = ""
	}
	text := `vacuum:
  scheduler:
    mode: active
    valetudo_url: "` + url + `"
` + sleepers + rooms + batch + extra
	path := filepath.Join(t.TempDir(), "vacuum_config.yaml")
	require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
	cfg, err := vacuum.LoadConfig(path)
	require.NoError(t, err)
	require.NoError(t, cfg.Vacuum.Scheduler.Err)
	return &cfg.Vacuum.Scheduler
}

func (v *vacuumScenario) tick() {
	v.sched.TickForTest(true)
}

func (v *vacuumScenario) advance(d time.Duration) {
	v.clk.Advance(d)
	v.sched.TickForTest(false)
}

func (v *vacuumScenario) out() *shadowstate.VacuumSchedulerOutputs {
	return v.shadow.GetState().Outputs.Scheduler
}

// markDirty turns taints on by hand and waits until the app sees them.
func (v *vacuumScenario) markDirty(rooms ...string) {
	for _, r := range rooms {
		v.server.SetState("input_boolean.vacuum_dirty_"+r, "on", map[string]interface{}{})
	}
	for _, r := range rooms {
		v.waitClient("input_boolean.vacuum_dirty_"+r, "on")
	}
}

func (v *vacuumScenario) waitClient(entity, want string) {
	require.Eventually(v.t, func() bool {
		st, err := v.client.GetState(entity)
		return err == nil && st != nil && st.State == want
	}, 5*time.Second, 10*time.Millisecond, entity)
}

func (v *vacuumScenario) moveTo(room string, battery int) {
	c := vacuumCentres[room]
	px, py := vacuumPixel(c[0], c[1])
	v.robot.SetRobotPixel(px, py, true)
	v.robot.SetBattery(battery)
}

// step moves the robot and lets 30 seconds pass.
func (v *vacuumScenario) step(room string, battery int) {
	v.moveTo(room, battery)
	v.advance(30 * time.Second)
}

// walkIntoKitchen sends the Frigate events of a person walking from the hall into the kitchen.
func (v *vacuumScenario) walkIntoKitchen() {
	publishFrigate(v.t, v.server, "new", "p", "cam_kitchen", []string{})
	publishFrigate(v.t, v.server, "update", "p", "cam_kitchen", []string{"kitchen_to_hall"}, "kitchen_to_hall")
	publishFrigate(v.t, v.server, "update", "p", "cam_kitchen", []string{"kitchen_to_hall", "kitchen"}, "kitchen")
	require.Eventually(v.t, func() bool {
		occ, known := v.hub.Occupied("kitchen")
		return occ && known
	}, 5*time.Second, 10*time.Millisecond, "room presence publishes the kitchen as occupied")
}

// walkIntoHall sends the Frigate events of a person walking from the kitchen into the hall.
func (v *vacuumScenario) walkIntoHall() {
	publishFrigate(v.t, v.server, "new", "p", "cam_hall", []string{})
	publishFrigate(v.t, v.server, "update", "p", "cam_hall", []string{"hall_to_kitchen"}, "hall_to_kitchen")
	publishFrigate(v.t, v.server, "update", "p", "cam_hall", []string{"hall_to_kitchen", "hall"}, "hall")
	require.Eventually(v.t, func() bool {
		occ, known := v.hub.Occupied("hall")
		return occ && known
	}, 5*time.Second, 10*time.Millisecond, "room presence publishes the hall as occupied")
}

// startRun lets the start gate pass for the current plan.
func (v *vacuumScenario) startRun() {
	v.t.Helper()
	v.tick()
	require.NotNil(v.t, v.out().Plan.PendingSince, "a plan is pending: %+v", v.out().Plan)
	v.advance(10 * time.Minute)
	require.NotNil(v.t, v.out().Run, "the run started")
}

func (v *vacuumScenario) skipReason(room string) string {
	for _, s := range v.out().Plan.Skipped {
		if s.Room == room {
			return s.Reason
		}
	}
	return ""
}

func (v *vacuumScenario) segmentCleans() []string {
	var out []string
	for _, c := range v.robot.Commands() {
		if c.Path == "/api/v2/robot/capabilities/MapSegmentationCapability" {
			out = append(out, fmt.Sprint(c.Body["segment_ids"]))
		}
	}
	return out
}

// GIVEN the kitchen, the lounge and the porch are dirty
// WHEN someone walks into the hall
// THEN the lounge and the kitchen are cleaned: the porch is behind the hall
func TestScenario_Vacuum_PersonBlocksPath(t *testing.T) {
	v := setupVacuumScenario(t, nil, nil)

	t.Log("GIVEN: the kitchen, the lounge and the porch are dirty")
	v.markDirty("kitchen", "lounge", "porch")

	t.Log("WHEN: a person walks into the hall")
	v.walkIntoHall()
	v.startRun()

	t.Log("THEN: the run cleans the lounge and the kitchen, not the porch")
	assert.ElementsMatch(t, []string{"lounge", "kitchen"}, v.out().Run.Targets)
	assert.Contains(t, v.skipReason("porch"), "way from the dock enters hall")
	assert.Equal(t, []string{"hall"}, v.out().Plan.NoEnter, "the hall's doors do not spread the block")
}

// GIVEN the hall, the study and the porch are dirty
// WHEN someone walks into the kitchen, which is open to the lounge where the dock is
// THEN nothing is cleaned: the lounge and the kitchen are one room, and the robot would start next to them
func TestScenario_Vacuum_OpenPlanCountsAsOneRoom(t *testing.T) {
	v := setupVacuumScenario(t, nil, nil)

	t.Log("GIVEN: the hall, the study and the porch are dirty")
	v.markDirty("hall", "study", "porch")

	t.Log("WHEN: a person walks into the kitchen")
	v.walkIntoKitchen()
	v.tick()

	t.Log("THEN: no run; the lounge is blocked because it is open to the kitchen")
	plan := v.out().Plan
	assert.Nil(t, plan.PendingSince, "no plan is pending: %+v", plan)
	assert.Equal(t, "dock room lounge: open to kitchen: area kitchen is occupied or unknown", plan.Reason)
	assert.Equal(t, []string{"kitchen", "lounge"}, plan.NoEnter)
	assert.Equal(t, []string{"kitchen", "lounge"}, plan.NoClean)
	v.advance(10 * time.Minute)
	assert.Nil(t, v.out().Run)
	assert.Empty(t, v.segmentCleans())
}

// GIVEN the hall and the porch are dirty
// WHEN master is asleep in the bedroom
// THEN the hall, next to the bedroom, is not cleaned, but the robot drives through it to clean the porch
func TestScenario_Vacuum_SleeperNeighbourSkippedButDrivenThrough(t *testing.T) {
	v := setupVacuumScenario(t, nil, nil)

	t.Log("GIVEN: the hall and the porch are dirty")
	v.markDirty("hall", "porch")

	t.Log("WHEN: master is asleep")
	v.server.SetState("input_boolean.master_asleep", "on", map[string]interface{}{})
	waitForBoolState(t, v.sm, "isMasterAsleep", true)
	v.startRun()

	t.Log("THEN: the porch is cleaned, the hall is skipped")
	assert.Equal(t, []string{"[6]"}, v.segmentCleans())
	assert.Equal(t, "next to sleeper room bedroom", v.skipReason("hall"))

	t.Log("AND: driving through the hall does not stop the run")
	v.step("kitchen", 95)
	v.step("hall", 94)
	v.step("porch", 93)
	v.step("porch", 92)
	v.step("porch", 91) // a minute in the porch confirms it
	assert.False(t, v.out().Run.Aborted, "the hall may be driven through")
	assert.Equal(t, "porch", v.out().Run.Current)
	assert.Equal(t, "on", v.server.GetState("input_boolean.vacuum_dirty_hall").State, "the hall stays dirty")
	for _, c := range v.robot.Commands() {
		assert.NotEqual(t, "/api/v2/robot/capabilities/BasicControlCapability", c.Path, "no pause, no return")
	}
}

// GIVEN the study (20 %) and the lounge (5 %) are overdue, the trip costs 5 %, and the cost margin is 2
// WHEN the robot charges from 69 % to 80 % and then to 90 %
// THEN nothing starts below 70 %; at 80 % only the study fits, because 2 x (5 + 20) = 50 = 80 - 30; at 90 %
// the lounge fits too, because 2 x (5 + 20 + 5) = 60 = 90 - 30
func TestScenario_Vacuum_BatteryMargin(t *testing.T) {
	v := setupVacuumScenario(t,
		map[string]time.Duration{"study": 72 * time.Hour, "lounge": 48 * time.Hour},
		map[string]float64{"study": 20, "lounge": 5, "trip": 5})

	t.Log("GIVEN: the robot is docked at 69 %")
	v.robot.SetBattery(69)
	v.tick()
	assert.Contains(t, v.out().Plan.Reason, "below start minimum 70%")

	t.Log("WHEN: it charges to 80 %")
	v.robot.SetBattery(80)
	v.tick()

	t.Log("THEN: the study is planned alone; the lounge would take the run past the margin")
	assert.Equal(t, []string{"study"}, v.out().Plan.Rooms)
	assert.Contains(t, v.skipReason("lounge"), "does not fit battery: needs 60.0%")
	require.NotNil(t, v.out().Plan.Batch)
	assert.InDelta(t, 2.0, v.out().Plan.Batch.Margin, 0.001)
	assert.InDelta(t, 50.0, v.out().Plan.Batch.Needed, 0.01)
	assert.InDelta(t, 50.0, v.out().Plan.Budget, 0.01)

	t.Log("WHEN: it charges to 90 %")
	v.robot.SetBattery(90)
	v.startRun()

	t.Log("THEN: both rooms are in the run")
	assert.Equal(t, []string{"lounge", "study"}, v.out().Run.Targets)
	assert.Equal(t, []string{"[1 3]"}, v.segmentCleans())
}

// GIVEN a run of the hall and the porch
// WHEN the robot leaves the hall for the porch
// THEN the hall is inferred after a minute, but both rooms stay dirty until the segment run completes
func TestScenario_Vacuum_RoomCleaningInferredUntilRunCompletes(t *testing.T) {
	v := setupVacuumScenario(t, nil, nil)
	v.markDirty("hall", "porch")
	v.startRun()
	require.Equal(t, []string{"hall", "porch"}, v.out().Run.Targets)

	t.Log("WHEN: the robot drives through the kitchen, cleans the hall and goes on to the porch")
	v.step("kitchen", 98)
	v.step("hall", 97)
	v.step("hall", 93)
	assert.Equal(t, "on", v.server.GetState("input_boolean.vacuum_dirty_hall").State,
		"the hall is not done while the robot is in it")
	v.step("porch", 91)
	v.step("porch", 88)
	assert.Equal(t, "on", v.server.GetState("input_boolean.vacuum_dirty_hall").State,
		"30 seconds on the porch do not yet confirm it")
	v.step("porch", 85)

	t.Log("THEN: hall cleaning is inferred, but neither room is confirmed yet")
	assert.Equal(t, []string{"hall"}, v.out().Run.Inferred)
	assert.Empty(t, v.out().Run.Done)
	assert.Equal(t, "on", v.server.GetState("input_boolean.vacuum_dirty_hall").State)
	assert.Equal(t, "on", v.server.GetState("input_boolean.vacuum_dirty_porch").State)

	t.Log("AND: both inferred rooms are confirmed once the robot is back on the dock for good")
	v.robot.SetStatus("returning", "none")
	v.step("hall", 84)
	v.robot.SetStatus("docked", "none")
	v.step("lounge", 83)
	v.step("lounge", 83)
	waitForServerState(t, v.server, "input_boolean.vacuum_dirty_hall", "off")
	waitForServerState(t, v.server, "input_boolean.vacuum_dirty_porch", "off")
	assert.Equal(t, "completed", v.out().LastRun.Outcome)
	assert.Equal(t, []string{"hall", "porch"}, v.out().LastRun.Done)
}

// GIVEN a run of the kitchen and then the hall
// WHEN someone walks into the hall while the robot cleans the kitchen
// THEN the robot goes home at once, and the hall stays dirty
func TestScenario_Vacuum_AbortWhenSomeoneWalksIntoNextRoom(t *testing.T) {
	v := setupVacuumScenario(t, nil, nil)
	v.markDirty("kitchen", "hall")
	v.startRun()
	require.Equal(t, []string{"kitchen", "hall"}, v.out().Run.Targets)
	v.step("kitchen", 97)
	v.robot.ClearCommands()

	t.Log("WHEN: a person walks into the hall")
	v.walkIntoHall()
	v.tick()

	t.Log("THEN: the robot is sent home; the way from the kitchen into the lounge is clear")
	cmds := v.robot.Commands()
	require.Len(t, cmds, 1)
	assert.Equal(t, "/api/v2/robot/capabilities/BasicControlCapability", cmds[0].Path)
	assert.Equal(t, "home", cmds[0].Body["action"])
	assert.Contains(t, v.out().Run.AbortReason, "hall")

	v.step("lounge", 95)
	v.robot.SetStatus("docked", "none")
	v.step("lounge", 95)
	v.step("lounge", 95)
	assert.Equal(t, "aborted", v.out().LastRun.Outcome)
	assert.Equal(t, "on", v.server.GetState("input_boolean.vacuum_dirty_hall").State, "unfinished rooms stay dirty")
	assert.Equal(t, "on", v.server.GetState("input_boolean.vacuum_dirty_kitchen").State,
		"the kitchen was not finished either")
}

// GIVEN a run has spent long enough in one target for the position heuristic to advance to the next target
// WHEN the later target becomes blocked and the run aborts
// THEN the target the robot left is credited, and the target it was cleaning stays dirty
func TestScenario_Vacuum_AbortCreditsOnlyRoomsTheRobotLeft(t *testing.T) {
	v := setupVacuumScenario(t, nil, nil)
	v.markDirty("kitchen", "hall")
	v.startRun()
	require.Equal(t, []string{"kitchen", "hall"}, v.out().Run.Targets)

	t.Log("GIVEN: the robot dwells in kitchen, then the position heuristic advances to hall")
	v.step("kitchen", 97)
	v.step("kitchen", 93)
	v.step("hall", 92)
	v.step("hall", 91)
	v.step("hall", 90)
	require.Equal(t, "hall", v.out().Run.Current)

	t.Log("WHEN: hall becomes occupied and the run aborts")
	areas := map[string]occupancy.Status{}
	for _, room := range vacuumRooms {
		areas[room] = occupancy.Status{}
	}
	areas["hall"] = occupancy.Status{Occupied: true}
	v.hub.Publish(areas)
	v.tick()
	v.robot.SetStatus("docked", "none")
	v.step("lounge", 89)
	v.step("lounge", 89)

	t.Log("THEN: the kitchen, which the robot left for the hall, is credited; the hall in progress stays dirty")
	require.Equal(t, "aborted", v.out().LastRun.Outcome)
	assert.Equal(t, []string{"kitchen"}, v.out().LastRun.Done)
	waitForServerState(t, v.server, "input_boolean.vacuum_dirty_kitchen", "off")
	assert.Equal(t, "on", v.server.GetState("input_boolean.vacuum_dirty_hall").State)
}

// GIVEN a run of the study alone
// WHEN someone walks into the kitchen while the robot cleans the study
// THEN the robot stops in the study: its way home is through the lounge, which is open to the kitchen
func TestScenario_Vacuum_PauseWhenWayHomeIsOpenToAPerson(t *testing.T) {
	v := setupVacuumScenario(t, nil, nil)
	v.markDirty("study")
	v.startRun()
	require.Equal(t, []string{"study"}, v.out().Run.Targets)
	v.step("study", 97)
	v.robot.ClearCommands()

	t.Log("WHEN: a person walks into the kitchen")
	v.walkIntoKitchen()
	v.tick()

	t.Log("THEN: the robot pauses rather than drive into the lounge next to them")
	cmds := v.robot.Commands()
	require.Len(t, cmds, 1)
	assert.Equal(t, "/api/v2/robot/capabilities/BasicControlCapability", cmds[0].Path)
	assert.Equal(t, "pause", cmds[0].Body["action"])
	assert.True(t, v.out().Run.Paused)
	assert.Contains(t, v.out().Run.AbortReason, "kitchen")
	entries := v.logs.FilterMessage("Vacuum route is no longer available").All()
	require.Len(t, entries, 1)
	assert.Contains(t, entries[0].ContextMap()["reason"], "area kitchen is occupied or unknown")
	assert.Equal(t, "on", v.server.GetState("input_boolean.vacuum_dirty_study").State, "unfinished rooms stay dirty")
}
