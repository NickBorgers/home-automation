package integration

import (
	"testing"
	"time"

	"homeautomation/internal/notify"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// freezeWatchSensor sets up one temperature sensor on a device. The device carries the given labels.
func freezeWatchSensor(env *sensorMonitoringEnv, entityID, deviceID, deviceName, value string, labels []string) {
	env.server.SetRegistries(
		[]map[string]interface{}{{"entity_id": entityID, "device_id": deviceID, "labels": []string{}}},
		[]map[string]interface{}{{"id": deviceID, "name": deviceName, "labels": labels}},
	)
	env.server.SetState(entityID, value, map[string]interface{}{
		"device_class":        "temperature",
		"unit_of_measurement": "°F",
		"friendly_name":       deviceName + " Air temperature",
	})
}

// Story: A space with water pipes has a temperature sensor. When it reads below 33°F, I get an urgent
// alert at once, so I can act before the pipes freeze.
//
// Invariants:
//   - The first reading below 33°F sends one urgent alert that names the place.
//   - While it stays cold, one more alert arrives every hour.
//   - A reading of 33°F to 35.9°F neither re-arms nor ends the episode (no flapping at the line).
//   - A reading of 36°F or more sends one recovery notice and stops the repeats.
//   - A later cold reading alerts at once again.
func TestScenario_FreezeWatch_AlertsBelow33UntilWarm(t *testing.T) {
	t.Parallel()
	env, cleanup := setupSensorMonitoringTest(t)
	defer cleanup()

	t.Log("GIVEN: a temperature sensor on a device labelled freeze_watch, reading 40°F")
	entityID := "sensor.example_pump_room_air_temperature"
	freezeWatchSensor(env, entityID, "dev_pump_room", "Example Pump Room Temperature", "40", []string{"freeze_watch"})
	waitForProcessing(t, env.manager)
	require.NoError(t, env.environmental.Start())
	env.mockAlerter.Reset()

	count := func() int { return len(env.mockAlerter.Calls()) }
	set := func(v string) {
		env.server.SetState(entityID, v, map[string]interface{}{
			"device_class": "temperature", "unit_of_measurement": "°F",
			"friendly_name": "Example Pump Room Temperature Air temperature",
		})
		waitForProcessing(t, env.manager)
	}

	t.Log("WHEN: it reads 33°F (not below the line)")
	set("33")
	assert.Equal(t, 0, count(), "33°F is not below 33°F")

	t.Log("WHEN T+0: it reads 32.5°F")
	set("32.5")
	waitForCondition(t, func() bool { return count() == 1 }, "first freeze alert")
	first := env.mockAlerter.Calls()[0]
	assert.Equal(t, notify.UrgencyUrgent, first.Urgency)
	assert.Contains(t, first.Speech, "Example Pump Room")
	assert.Contains(t, first.Body, "32.5")

	t.Log("THEN: a further drop does not send another alert at once")
	set("31")
	assert.Equal(t, 1, count())

	t.Log("THEN T+59m: still only the first alert")
	env.mockClock.AdvanceAndProcess(59 * time.Minute)
	assert.Equal(t, 1, count())

	t.Log("THEN T+60m: the first repeat arrives, with the latest reading")
	env.mockClock.AdvanceAndProcess(1 * time.Minute)
	require.Equal(t, 2, count())
	assert.Contains(t, env.mockAlerter.Calls()[1].Body, "31")
	assert.Equal(t, notify.UrgencyUrgent, env.mockAlerter.Calls()[1].Urgency)

	t.Log("WHEN: it warms to 34°F, inside the hysteresis band")
	set("34")
	t.Log("THEN T+120m: the repeat still arrives; the episode has not ended")
	env.mockClock.AdvanceAndProcess(60 * time.Minute)
	require.Equal(t, 3, count())

	t.Log("WHEN: it warms to 36°F")
	set("36")
	waitForCondition(t, func() bool { return count() == 4 }, "recovery notice")
	recovery := env.mockAlerter.Calls()[3]
	assert.NotEqual(t, notify.UrgencyUrgent, recovery.Urgency, "recovery is not urgent")
	assert.Contains(t, recovery.Body, "Example Pump Room")

	t.Log("THEN: no more alerts, however long we wait")
	env.mockClock.AdvanceAndProcess(3 * time.Hour)
	assert.Equal(t, 4, count())

	t.Log("WHEN: it reads 32°F again")
	set("32")
	t.Log("THEN: it alerts at once")
	waitForCondition(t, func() bool { return count() == 5 }, "alert for new cold episode")
}

// Invariant: a sensor that is already below 33°F when the plugin starts alerts at once.
func TestScenario_FreezeWatch_ColdAtStartupAlerts(t *testing.T) {
	t.Parallel()
	env, cleanup := setupSensorMonitoringTest(t)
	defer cleanup()

	t.Log("GIVEN: a freeze_watch sensor that already reads 30°F")
	freezeWatchSensor(env, "sensor.example_shed_air_temperature", "dev_shed", "Example Shed Temperature", "30",
		[]string{"freeze_watch"})
	waitForProcessing(t, env.manager)
	env.mockAlerter.Reset()

	t.Log("WHEN: the plugin starts")
	require.NoError(t, env.environmental.Start())

	t.Log("THEN: one urgent alert arrives")
	waitForCondition(t, func() bool { return len(env.mockAlerter.Calls()) == 1 }, "startup freeze alert")
	assert.Equal(t, notify.UrgencyUrgent, env.mockAlerter.Calls()[0].Urgency)
}

// Invariant: only devices labelled freeze_watch alert. Another cold temperature sensor stays quiet.
func TestScenario_FreezeWatch_UnlabelledSensorStaysQuiet(t *testing.T) {
	t.Parallel()
	env, cleanup := setupSensorMonitoringTest(t)
	defer cleanup()

	t.Log("GIVEN: an outdoor temperature sensor without the freeze_watch label")
	entityID := "sensor.example_porch_air_temperature"
	freezeWatchSensor(env, entityID, "dev_porch", "Example Porch Temperature", "40", []string{})
	waitForProcessing(t, env.manager)
	require.NoError(t, env.environmental.Start())
	env.mockAlerter.Reset()

	t.Log("WHEN: it reads 10°F")
	env.server.SetState(entityID, "10", map[string]interface{}{"device_class": "temperature", "unit_of_measurement": "°F"})
	waitForProcessing(t, env.manager)

	t.Log("THEN: no alert")
	env.mockClock.AdvanceAndProcess(2 * time.Hour)
	assert.Empty(t, env.mockAlerter.Calls())
}

// Invariant: a sensor that reports in °C uses the same 33°F line (about 0.56°C).
func TestScenario_FreezeWatch_CelsiusSensor(t *testing.T) {
	t.Parallel()
	env, cleanup := setupSensorMonitoringTest(t)
	defer cleanup()

	t.Log("GIVEN: a freeze_watch sensor that reports 2°C")
	entityID := "sensor.example_cellar_air_temperature"
	attrs := map[string]interface{}{"device_class": "temperature", "unit_of_measurement": "°C"}
	env.server.SetRegistries(
		[]map[string]interface{}{{"entity_id": entityID, "device_id": "dev_cellar", "labels": []string{}}},
		[]map[string]interface{}{{"id": "dev_cellar", "name": "Example Cellar Temperature", "labels": []string{"freeze_watch"}}},
	)
	env.server.SetState(entityID, "2", attrs)
	waitForProcessing(t, env.manager)
	require.NoError(t, env.environmental.Start())
	env.mockAlerter.Reset()

	t.Log("WHEN: it reads 1°C (33.8°F)")
	env.server.SetState(entityID, "1", attrs)
	waitForProcessing(t, env.manager)
	t.Log("THEN: no alert")
	assert.Empty(t, env.mockAlerter.Calls())

	t.Log("WHEN: it reads 0.5°C (32.9°F)")
	env.server.SetState(entityID, "0.5", attrs)
	t.Log("THEN: an alert arrives")
	waitForCondition(t, func() bool { return len(env.mockAlerter.Calls()) == 1 }, "celsius freeze alert")
}
