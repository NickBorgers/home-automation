package integration

import (
	"testing"
	"time"

	"homeautomation/internal/alert"
	"homeautomation/internal/notify"
	"homeautomation/internal/plugins/environmental"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const windowsOpenToggle = "input_boolean.hvac_windows_open"

// setToggle sets the windows-open toggle, with last_changed taken from the mock clock.
func setToggle(t *testing.T, env *sensorMonitoringEnv, value string) {
	t.Helper()
	env.server.SetStateAt(windowsOpenToggle, value, nil, nil, env.mockClock.Now())
	waitForProcessing(t, env.manager)
}

// Story: Windows-open mode pauses heating and cooling, and it is easy to forget that it is on.
// I get a reminder every 4 hours for as long as it stays on.
//
// Invariants:
//   - No reminder before the toggle has been on for 4 hours.
//   - One reminder at 4 h, one more at 8 h.
//   - No reminder after the toggle turns off.
//   - Turning it on again starts a new 4 hour count.
func TestScenario_WindowsOpenReminder_EveryFourHoursWhileOn(t *testing.T) {
	t.Parallel()
	env, cleanup := setupSensorMonitoringTest(t)
	defer cleanup()

	t.Log("GIVEN: the windows-open toggle is off")
	setToggle(t, env, "off")
	require.NoError(t, env.environmental.Start())
	env.mockAlerter.Reset()
	count := func() int { return len(env.mockAlerter.Calls()) }
	advance := func(d time.Duration) { env.mockClock.AdvanceAndProcess(d) }

	t.Log("WHEN T+0: the toggle turns on")
	setToggle(t, env, "on")

	t.Log("THEN T+3h59m: no reminder yet")
	advance(3*time.Hour + 59*time.Minute)
	assert.Equal(t, 0, count())

	t.Log("THEN T+4h: the first reminder arrives")
	advance(time.Minute)
	require.Equal(t, 1, count())
	call := env.mockAlerter.Calls()[0]
	assert.Equal(t, "Windows Open is still on", call.Title)
	assert.Contains(t, call.Body, "Windows Open has been on for 4 hours")
	assert.Contains(t, call.Body, "Heating and cooling are paused")
	assert.Contains(t, call.Body, "Turn off Windows Open once the windows are closed")
	assert.Equal(t, notify.UrgencyDeferable, call.Urgency, "a reminder does not wake anyone")

	t.Log("THEN T+7h59m: no extra reminder")
	advance(3*time.Hour + 59*time.Minute)
	assert.Equal(t, 1, count())

	t.Log("THEN T+8h: the second reminder arrives")
	advance(time.Minute)
	require.Equal(t, 2, count())

	t.Log("WHEN: the toggle turns off")
	setToggle(t, env, "off")
	advance(9 * time.Hour)
	assert.Equal(t, 2, count(), "no reminder once the toggle is off")

	t.Log("WHEN: it turns on again")
	setToggle(t, env, "on")

	t.Log("THEN: the count starts again from zero")
	advance(3*time.Hour + 59*time.Minute)
	assert.Equal(t, 2, count())
	advance(time.Minute)
	assert.Equal(t, 3, count())
}

// Invariant: an app restart sends no duplicate and does not restart the count.
func TestScenario_WindowsOpenReminder_RestartKeepsCount(t *testing.T) {
	t.Parallel()
	env, cleanup := setupSensorMonitoringTest(t)
	defer cleanup()

	t.Log("GIVEN: the toggle has been on for 5 hours and one reminder has arrived")
	setToggle(t, env, "off")
	require.NoError(t, env.environmental.Start())
	env.mockAlerter.Reset()
	setToggle(t, env, "on")
	env.mockClock.AdvanceAndProcess(4 * time.Hour)
	require.Len(t, env.mockAlerter.Calls(), 1)
	env.mockClock.AdvanceAndProcess(time.Hour)

	t.Log("WHEN: the app restarts")
	env.environmental.Stop()
	restartedAlerter := &alert.MockAlerter{}
	restarted := environmental.NewManagerWithClock(env.client, env.manager, env.logger, false, nil,
		restartedAlerter, env.mockClock)
	require.NoError(t, restarted.Start())
	defer restarted.Stop()

	t.Log("THEN: no immediate reminder")
	env.mockClock.AdvanceAndProcess(time.Minute)
	assert.Empty(t, restartedAlerter.Calls())

	t.Log("THEN T+7h59m: still none")
	env.mockClock.AdvanceAndProcess(2*time.Hour + 58*time.Minute)
	assert.Empty(t, restartedAlerter.Calls())

	t.Log("THEN T+8h: the next reminder arrives, counted from when the toggle turned on")
	env.mockClock.AdvanceAndProcess(time.Minute)
	assert.Len(t, restartedAlerter.Calls(), 1)
	assert.Len(t, env.mockAlerter.Calls(), 1, "the stopped instance sends nothing")
}

// Invariant: a missing or unavailable toggle sends nothing and does not stop the plugin.
func TestScenario_WindowsOpenReminder_MissingOrUnavailableToggle(t *testing.T) {
	t.Parallel()
	env, cleanup := setupSensorMonitoringTest(t)
	defer cleanup()

	t.Log("GIVEN: Home Assistant has no windows-open toggle")
	require.NoError(t, env.environmental.Start())
	env.mockAlerter.Reset()

	t.Log("THEN: no reminder, however long we wait")
	env.mockClock.AdvanceAndProcess(9 * time.Hour)
	assert.Empty(t, env.mockAlerter.Calls())

	t.Log("WHEN: the toggle is unavailable, then unknown")
	for _, value := range []string{"unavailable", "unknown"} {
		setToggle(t, env, value)
		env.mockClock.AdvanceAndProcess(9 * time.Hour)
		assert.Empty(t, env.mockAlerter.Calls(), value)
	}
}

// Invariant: in read-only mode no reminder is sent.
func TestScenario_WindowsOpenReminder_ReadOnlySendsNothing(t *testing.T) {
	t.Parallel()
	env, cleanup := setupSensorMonitoringTest(t)
	defer cleanup()

	t.Log("GIVEN: a read-only instance and a toggle that is on")
	setToggle(t, env, "on")
	alerter := &alert.MockAlerter{}
	readOnly := environmental.NewManagerWithClock(env.client, env.manager, env.logger, true, nil, alerter, env.mockClock)
	require.NoError(t, readOnly.Start())
	defer readOnly.Stop()

	t.Log("THEN: a reminder falls due, is recorded, and is not sent")
	env.mockClock.AdvanceAndProcess(4 * time.Hour)
	assert.Empty(t, alerter.Calls())
	assert.NotNil(t, readOnly.GetShadowState().Outputs.LastWindowsReminder)
}
