package integration

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestScenario_Vacuum_RoomWaterGrade(t *testing.T) {
	const config = `    treatments:
      full: {water_grade: low}
    run_cooldown: 0s
`
	for _, tc := range []struct {
		name, override, firstGrade string
		firstTargets               []string
		firstCleans                []string
	}{
		{"different grades", ", water_grade: high", "high", []string{"porch"}, []string{"[6]"}},
		{"no override", "", "low", []string{"hall", "porch"}, []string{"[4 6]"}},
		{"matching override", ", water_grade: low", "low", []string{"hall", "porch"}, []string{"[4 6]"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Log("GIVEN: two adjacent rooms are due for mopping at the same time")
			rooms := strings.Replace(vacuumRoomsConfig, `segment_id: "6", full: 24h}`,
				`segment_id: "6", full: 24h`+tc.override+`}`, 1)
			v := setupVacuumScenarioWith(t, map[string]time.Duration{
				"hall": 24 * time.Hour, "porch": 24 * time.Hour,
			}, vacuumEvenCosts, rooms+config, nil)

			t.Log("WHEN: the scheduler starts the first run")
			v.startRun()

			t.Log("THEN: the run includes only rooms that use the same water grade")
			require.Equal(t, tc.firstCleans, v.segmentCleans())
			require.NotNil(t, v.out().Run)
			assert.Equal(t, tc.firstTargets, v.out().Run.Targets)
			v.finishRunAt(tc.firstTargets...)
			assert.ElementsMatch(t, tc.firstTargets, v.out().LastRun.Done)

			wantCommands := []string{tc.firstGrade, tc.firstCleans[0]}
			if len(tc.firstTargets) == 1 {
				t.Log("AND: the deferred room gets its own run at the treatment grade")
				v.startRun()
				require.Equal(t, []string{"[6]", "[4]"}, v.segmentCleans())
				v.finishRunAt("hall")
				assert.Equal(t, []string{"hall"}, v.out().LastRun.Done)
				wantCommands = append(wantCommands, "low", "[4]")
			}
			v.tick()
			var commands []string
			for _, command := range v.robot.Commands() {
				switch command.Path {
				case "/api/v2/robot/capabilities/WaterUsageControlCapability/preset":
					commands = append(commands, fmt.Sprint(command.Body["name"]))
				case "/api/v2/robot/capabilities/MapSegmentationCapability":
					commands = append(commands, fmt.Sprint(command.Body["segment_ids"]))
				}
			}
			assert.Equal(t, wantCommands, commands, "set each batch's water grade before sending its segments")
			assert.Nil(t, v.out().Run)
			assert.Equal(t, "nothing is dirty", v.out().Plan.Reason)
		})
	}
}
