package integration

import (
	"testing"
	"time"

	"homeautomation/internal/alert"
	"homeautomation/internal/clock"
	"homeautomation/internal/notify"
	"homeautomation/internal/ntfy"
	"homeautomation/internal/plugins/environmental"
	"homeautomation/internal/testlogger"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestScenario_HumidityNotifications_OnlyPush(t *testing.T) {
	server, client, stateManager, cleanup := setupTest(t)
	defer cleanup()

	t.Log("GIVEN: an indoor humidity sensor and a dry leak sensor with push and speech available")
	const humiditySensor = "sensor.example_humidity"
	const leakSensor = "binary_sensor.example_leak"
	leakAttrs := map[string]interface{}{"device_class": "moisture", "friendly_name": "Example Sink Leak Sensor"}
	server.SetState(leakSensor, "off", leakAttrs)
	push := ntfy.NewMockClient()
	speech := &notify.MockNotifier{}
	logger := testlogger.New()
	mockClock := clock.NewMockClock(time.Now())
	alerter := alert.NewManager(push, speech, logger)
	manager := environmental.NewManagerWithClock(client, stateManager, logger, false, nil, alerter, mockClock)
	require.NoError(t, manager.Start())
	defer manager.Stop()
	manager.AddSensor(&environmental.HumiditySensor{
		EntityID: humiditySensor, FriendlyName: "Example Humidity", IsIndoor: true, Valid: true, Value: 50,
	})

	t.Log("WHEN: humidity rises through sustained warning and critical levels, then returns to normal")
	manager.SimulateSensorChange(humiditySensor, 67)
	require.Empty(t, push.GetCalls(), "warning must be sustained before notifying")
	mockClock.Advance(environmental.SustainedConditionDuration)
	manager.SimulateSensorChange(humiditySensor, 68)
	require.Len(t, push.GetCalls(), 1)
	manager.SimulateSensorChange(humiditySensor, 72)
	require.Len(t, push.GetCalls(), 1, "critical humidity must be sustained before notifying")
	mockClock.Advance(environmental.SustainedConditionDuration)
	manager.SimulateSensorChange(humiditySensor, 73)
	require.Len(t, push.GetCalls(), 2)
	manager.SimulateSensorChange(humiditySensor, 55)

	t.Log("THEN: each humidity notification reaches push and none invokes speech")
	calls := push.GetCalls()
	require.Len(t, calls, 3)
	assert.Equal(t, "High Humidity Warning", calls[0].Title)
	assert.Equal(t, ntfy.PriorityDefault, calls[0].Priority)
	assert.Equal(t, "High Humidity Critical", calls[1].Title)
	assert.Equal(t, ntfy.PriorityHigh, calls[1].Priority)
	assert.Equal(t, "Humidity Resolved", calls[2].Title)
	assert.Empty(t, speech.Calls())

	spokenBeforeLeak := len(speech.Calls())
	t.Log("WHEN: the leak sensor reports water")
	server.SetState(leakSensor, "on", leakAttrs)
	t.Log("THEN: the urgent leak alert still reaches push and speech")
	waitForCondition(t, func() bool { return len(speech.Calls()) == spokenBeforeLeak+1 && len(push.GetCalls()) == 4 }, "leak alert")
	calls = push.GetCalls()
	assert.Equal(t, "Water leak", calls[3].Title)
	assert.Equal(t, ntfy.PriorityUrgent, calls[3].Priority)
	spoken := speech.Calls()
	assert.Equal(t, "Water leak at the Example Sink.", spoken[len(spoken)-1].Message)
}
