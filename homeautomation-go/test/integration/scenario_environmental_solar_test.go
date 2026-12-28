package integration

import (
	"strconv"
	"testing"
	"time"

	"homeautomation/internal/alert"
	"homeautomation/internal/clock"
	"homeautomation/internal/ha"
	"homeautomation/internal/plugins/environmental"
	"homeautomation/internal/state"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

type solarScenarioClient struct{ *ha.MockClient }

func (c solarScenarioClient) GetState(entityID string) (*ha.State, error) {
	reading, err := c.MockClient.GetState(entityID)
	if err != nil {
		return nil, err
	}
	if simulated, ok := reading.Attributes["test_timestamp"].(time.Time); ok {
		copy := *reading
		copy.LastUpdated, copy.LastChanged = simulated, simulated
		return &copy, nil
	}
	return reading, nil
}

func TestScenario_Environmental_SolarUnderproduction(t *testing.T) {
	const solar = "sensor.tesla_fleet_powerwall_solar_power"
	const irradiance = "sensor.example_irradiance"
	const temperature = "sensor.example_outdoor_temperature"
	t.Setenv("SOLAR_WATCH_IRRADIANCE_ENTITY", irradiance)
	t.Setenv("SOLAR_WATCH_TEMPERATURE_ENTITY", temperature)
	t.Setenv("SOLAR_WATCH_EXPECTED_RATIO", "12")

	client := solarScenarioClient{ha.NewMockClient()}
	timer := clock.NewMockClock(time.Now().UTC())
	notifier := &alert.MockAlerter{}
	logger := zap.NewNop()
	manager := environmental.NewManagerWithClock(
		client, state.NewManager(client, logger, false), logger, false, nil, notifier, timer,
	)
	setSun := func(value string) {
		client.SetState("sun.sun", value, map[string]interface{}{"test_timestamp": timer.Now()})
	}
	advance := func(minutes, light int, watts, curtailment, temp string) {
		for step := 0; step < minutes; step++ {
			at := timer.Now().Add(time.Minute)
			client.SetState(irradiance, strconv.Itoa(light), map[string]interface{}{"test_timestamp": at})
			client.SetState(solar, watts, map[string]interface{}{
				"test_timestamp": at, "last_reading": at.Format(time.RFC3339Nano), "solar_curtailment": curtailment,
			})
			client.SetState(temperature, temp, map[string]interface{}{"test_timestamp": at, "unit_of_measurement": "°C"})
			timer.Advance(time.Minute)
		}
	}

	t.Log("GIVEN: an irradiance sensor reporting strong sun in the dark")
	setSun("below_horizon")
	require.NoError(t, manager.Start())
	t.Cleanup(manager.Stop)
	advance(250, 306, "0", "clear", "-2")
	require.Empty(t, notifier.Calls(), "a stuck bright reading after sunset is not evidence of low solar")

	t.Log("WHEN: the sun rises but a full off-grid battery can curtail production")
	setSun("above_horizon")
	advance(250, 300, "0", "possible", "-2")
	require.Empty(t, notifier.Calls(), "intentional curtailment does not count toward a window")

	t.Log("WHEN: daylight continues, but one input is unknown")
	advance(250, 300, "unknown", "clear", "-2")
	require.Empty(t, notifier.Calls())

	t.Log("THEN: fresh zero production must alert only after a full daylight window")
	advance(240, 300, "0", "clear", "-2")
	require.Empty(t, notifier.Calls(), "the first eligible sample just starts the window")
	advance(1, 300, "0", "clear", "-2")
	require.Len(t, notifier.Calls(), 1)
	for _, detail := range []string{"300 W/m²", "0 W solar output", "3600 W expected", "Snow or ice", "from the ground"} {
		require.Contains(t, notifier.Calls()[0].Body, detail)
	}
	shadow := manager.GetShadowState()
	require.NotNil(t, shadow.Outputs.SolarWatch)
	require.True(t, shadow.Outputs.SolarWatch.Active)
	require.Equal(t, "0", shadow.Inputs.Current["solarWatchPower"])
	advance(240, 300, "0", "clear", "-2")
	require.Len(t, notifier.Calls(), 1, "a continuing daytime shortfall must not repeat early")

	t.Log("THEN: night, stale data, and low light neither repeat nor clear an active incident")
	setSun("below_horizon")
	advance(900, 306, "0", "clear", "-2")
	setSun("above_horizon")
	for step := 0; step < 650; step++ {
		timer.Advance(time.Minute)
	}
	require.Len(t, notifier.Calls(), 1, "old zero-watt readings cannot trigger a repeat")
	advance(250, 100, "1000", "clear", "10")
	require.Len(t, notifier.Calls(), 1)

	t.Log("THEN: a sustained daytime shortfall repeats at most daily, and strong output recovers once")
	advance(250, 300, "0", "clear", "10")
	require.Len(t, notifier.Calls(), 2)
	require.Contains(t, notifier.Calls()[1].Body, "fault")
	advance(250, 300, "1800", "clear", "10")
	require.Len(t, notifier.Calls(), 2, "the hysteresis band holds the incident")
	advance(250, 300, "3000", "clear", "10")
	require.Len(t, notifier.Calls(), 3)
	require.Contains(t, notifier.Calls()[2].Title, "recovered")
	advance(250, 300, "3000", "clear", "10")
	require.Len(t, notifier.Calls(), 3)
}
