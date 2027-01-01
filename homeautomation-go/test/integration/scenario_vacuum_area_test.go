package integration

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// GIVEN the robot cleans the hall
// WHEN its position is outside every area for a moment, and later it docks
// THEN robotVacuumArea keeps the hall for that moment, and is empty once the robot is docked
//
// INVARIANT: lights that follow the robot do not blink between two rooms, and do not stay on after the run.
func TestScenario_Vacuum_SharesTheAreaItDrivesIn(t *testing.T) {
	v := setupInterruptScenario(t, "")
	area := func() string {
		t.Helper()
		a, err := v.sm.GetString("robotVacuumArea")
		require.NoError(t, err)
		return a
	}
	assert.Empty(t, area(), "docked")

	v.cleaningHall("hall")
	assert.Equal(t, "hall", area())

	t.Log("WHEN: the position is outside every area")
	v.moveToPoint(-5, -5, 95)
	v.tick()
	assert.NotEqual(t, "hall", v.out().Robot.Room, "the robot is out of the hall")
	assert.Empty(t, v.hub.Vacuum(), "and in no known area")
	assert.Equal(t, "hall", area(), "the last area stays")

	t.Log("WHEN: the robot stands still for a moment, THEN: the area stays. After a minute it is empty")
	v.robot.SetStatus("paused", "none")
	v.advance(30 * time.Second)
	assert.Equal(t, "hall", area())
	v.advance(40 * time.Second)
	assert.Empty(t, area())
	v.robot.SetStatus("cleaning", "segment")
	v.step("hall", 95)
	require.Equal(t, "hall", area())

	t.Log("WHEN: the robot docks")
	v.dockAndEnd()
	assert.Empty(t, area())
}
