package integration

import (
	"strconv"
	"testing"
	"time"

	"homeautomation/internal/alert"
	"homeautomation/internal/clock"
	"homeautomation/internal/ha"
	"homeautomation/internal/notify"
	"homeautomation/internal/plugins/environmental"
	"homeautomation/internal/state"
	"homeautomation/internal/testlogger"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	solarTestPower      = "sensor.tesla_fleet_powerwall_solar_power"
	solarTestIrradiance = "sensor.example_irradiance"
	solarTestOutdoor    = "sensor.weather_station_temperature"
)

// solarTestHA serves states whose timestamps follow the mock clock and Home Assistant's rules: last_changed
// moves when the value changes, and last_updated moves when the value or an attribute changes.
type solarTestHA struct {
	*ha.MockClient
	clock  *clock.MockClock
	states map[string]*ha.State
}

func (c *solarTestHA) GetState(entityID string) (*ha.State, error) {
	if s, ok := c.states[entityID]; ok {
		return s, nil
	}
	return c.MockClient.GetState(entityID)
}

func (c *solarTestHA) report(entityID, value string, attributes map[string]interface{}) {
	now := c.clock.Now()
	next := &ha.State{EntityID: entityID, State: value, Attributes: attributes, LastChanged: now, LastUpdated: now}
	if old := c.states[entityID]; old != nil && old.State == value {
		next.LastChanged = old.LastChanged
		if assert.ObjectsAreEqual(old.Attributes, attributes) {
			next.LastUpdated = old.LastUpdated
		}
	}
	c.states[entityID] = next
}

// solarTestWorld is what the sensors report each minute. A nil report func leaves that sensor silent.
type solarTestWorld struct {
	ha       *solarTestHA
	clock    *clock.MockClock
	alerter  *alert.MockAlerter
	manager  *environmental.Manager
	minute   int
	light    float64 // W/m²; moves by 1 each minute, as a live sensor does
	watts    string
	curtail  interface{} // solar_may_be_curtailed; nil leaves the attribute out
	stuck    bool        // the irradiance sensor repeats its last value
	pollMins int         // minutes between Powerwall polls; 0 stops them
}

func newSolarTestWorld(t *testing.T) *solarTestWorld {
	t.Helper()
	t.Setenv("SOLAR_WATCH_IRRADIANCE_ENTITY", solarTestIrradiance)
	c := clock.NewMockClock(time.Date(2026, 2, 1, 15, 0, 0, 0, time.UTC))
	client := &solarTestHA{MockClient: ha.NewMockClient(), clock: c, states: map[string]*ha.State{}}
	w := &solarTestWorld{
		ha: client, clock: c, alerter: &alert.MockAlerter{},
		light: 500, watts: "0", curtail: false, pollMins: 1,
	}
	logger := testlogger.New()
	w.manager = environmental.NewManagerWithClock(
		client, state.NewManager(client, logger, false), logger, false, nil, w.alerter, c)
	t.Cleanup(w.manager.Stop)
	w.sun("above_horizon")
	w.outdoor("20")
	w.report()
	return w
}

func (w *solarTestWorld) sun(value string) { w.ha.report("sun.sun", value, nil) }

func (w *solarTestWorld) outdoor(fahrenheit string) {
	w.ha.report(solarTestOutdoor, fahrenheit, map[string]interface{}{"unit_of_measurement": "°F"})
}

func (w *solarTestWorld) report() {
	if !w.stuck {
		w.ha.report(solarTestIrradiance, strconv.FormatFloat(w.light+float64(w.minute%2), 'f', 0, 64), nil)
	}
	if w.pollMins > 0 && w.minute%w.pollMins == 0 {
		attributes := map[string]interface{}{"last_poll": w.clock.Now().Format(time.RFC3339)}
		if w.curtail != nil {
			attributes["solar_may_be_curtailed"] = w.curtail
		}
		w.ha.report(solarTestPower, w.watts, attributes)
	}
}

// pass lets time go by, one minute at a time. Sensors report just before the watch looks at them.
func (w *solarTestWorld) pass(d time.Duration) {
	for end := w.clock.Now().Add(d); w.clock.Now().Before(end); {
		w.minute++
		w.clock.Advance(30 * time.Second)
		w.report()
		w.clock.Advance(30 * time.Second)
	}
}

func (w *solarTestWorld) alerts() int { return len(w.alerter.Calls()) }

// startWithAlert runs the watch until it has sent its first alert.
func (w *solarTestWorld) startWithAlert(t *testing.T) {
	t.Helper()
	require.NoError(t, w.manager.Start())
	w.pass(4 * time.Hour)
	require.Equal(t, 1, w.alerts())
}

// Story: Snow covers the panels. The sun is out, but the batteries do not charge. I want to know the same day,
// so I can clear the panels from the ground.
//
// Invariants:
//   - No alert before the shortfall has lasted for a full window.
//   - At most one alert in 24 hours while it lasts, then one recovery message.
//   - One good reading does not end it. The average decides.
func TestScenario_SolarWatch_SnowCoveredPanels(t *testing.T) {
	t.Log("GIVEN: strong sun, and fresh solar readings that stay at 0 W")
	w := newSolarTestWorld(t)
	require.NoError(t, w.manager.Start())

	t.Log("THEN T+3h55m: no alert yet")
	w.pass(3*time.Hour + 55*time.Minute)
	require.Equal(t, 0, w.alerts())
	require.Equal(t, "collecting", w.manager.GetShadowState().Outputs.SolarWatch.Status)

	t.Log("THEN T+4h: one alert with the numbers, the likely cause and the safety note")
	w.pass(5 * time.Minute)
	require.Equal(t, 1, w.alerts())
	call := w.alerter.Calls()[0]
	assert.Equal(t, notify.UrgencyDeferable, call.Urgency)
	for _, part := range []string{"0 W", "500 W/m²", "7007 W", "Snow or ice", "only from the ground"} {
		assert.Contains(t, call.Body, part)
	}
	shadow := w.manager.GetShadowState()
	assert.True(t, shadow.Outputs.SolarWatch.Active)
	assert.Equal(t, "0", shadow.Inputs.Current[solarTestPower])

	t.Log("THEN: no repeat within 24 hours of the alert, and exactly one at 24 hours")
	sentAt := shadow.Outputs.SolarWatch.LastAlert
	w.pass(sentAt.Add(24*time.Hour - time.Minute).Sub(w.clock.Now()))
	require.Equal(t, 1, w.alerts())
	w.pass(time.Minute)
	require.Equal(t, 2, w.alerts())

	t.Log("WHEN: one healthy reading arrives")
	w.watts = "7000"
	w.pass(time.Minute)
	w.watts = "0"
	w.pass(10 * time.Minute)
	assert.Equal(t, 2, w.alerts(), "one reading does not end the incident")
	assert.True(t, w.manager.GetShadowState().Outputs.SolarWatch.Active)

	t.Log("WHEN: output stays between the alert and recovery lines")
	w.watts = "2750"
	w.pass(5 * time.Hour)
	assert.Equal(t, 2, w.alerts(), "the gap between the lines holds the incident")
	assert.True(t, w.manager.GetShadowState().Outputs.SolarWatch.Active)

	t.Log("WHEN: the panels are clear")
	w.watts = "7000"
	w.pass(10 * time.Hour)
	require.Equal(t, 3, w.alerts(), "one recovery message")
	assert.Contains(t, w.alerter.Calls()[2].Title, "recovered")
	assert.False(t, w.manager.GetShadowState().Outputs.SolarWatch.Active)
}

func TestScenario_SolarWatch_WarmWeatherSuggestsAFault(t *testing.T) {
	w := newSolarTestWorld(t)
	w.outdoor("75")
	w.startWithAlert(t)
	body := w.alerter.Calls()[0].Body
	assert.Contains(t, body, "fault")
	assert.NotContains(t, body, "Snow")
}

// Each case is a time when low readings say nothing about the panels. Each one starts from healthy inputs and
// breaks a single condition, so a missing guard fails its own case.
func TestScenario_SolarWatch_StaysQuietWithoutEvidence(t *testing.T) {
	cases := map[string]struct {
		change func(*solarTestWorld)
		status string
	}{
		"bright reading stuck after sunset": {
			func(w *solarTestWorld) { w.sun("below_horizon") }, "night"},
		"irradiance stuck in daytime": {
			func(w *solarTestWorld) { w.stuck = true }, "irradiance_unusable"},
		"irradiance unavailable": {
			func(w *solarTestWorld) { w.stuck = true; w.ha.report(solarTestIrradiance, "unavailable", nil) },
			"irradiance_unusable"},
		"solar polls stopped": {
			func(w *solarTestWorld) { w.pollMins = 0 }, "solar_unusable"},
		"solar unavailable": {
			func(w *solarTestWorld) { w.watts = "unavailable" }, "solar_unusable"},
		"solar polled too rarely": {
			func(w *solarTestWorld) { w.pollMins = 60 }, "solar_unusable"},
		"full batteries off grid": {
			func(w *solarTestWorld) { w.curtail = true }, "curtailment_possible"},
		"curtailment not reported": {
			func(w *solarTestWorld) { w.curtail = nil }, "curtailment_possible"},
		"low light": {
			func(w *solarTestWorld) { w.light = 150 }, "low_light"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Log("WHEN: the condition holds from the start, no alert comes")
			w := newSolarTestWorld(t)
			tc.change(w)
			w.report()
			require.NoError(t, w.manager.Start())
			w.pass(9*time.Hour + 55*time.Minute)
			assert.Equal(t, 0, w.alerts())
			assert.Equal(t, tc.status, w.manager.GetShadowState().Outputs.SolarWatch.Status)

			t.Log("WHEN: it starts during an incident, nothing repeats or clears")
			w = newSolarTestWorld(t)
			w.startWithAlert(t)
			w.watts = "7000"
			tc.change(w)
			w.pass(40 * time.Minute)
			w.watts = "0"
			tc.change(w)
			w.pass(30*time.Hour + 15*time.Minute)
			assert.Equal(t, 1, w.alerts())
			assert.True(t, w.manager.GetShadowState().Outputs.SolarWatch.Active)
		})
	}
}

// A sensor that misses a few minutes must not restart the four hours.
func TestScenario_SolarWatch_ShortGapDoesNotRestartTheWindow(t *testing.T) {
	w := newSolarTestWorld(t)
	require.NoError(t, w.manager.Start())
	w.pass(2 * time.Hour)
	w.watts = "unavailable"
	w.pass(10 * time.Minute)
	w.watts = "0"
	w.pass(110 * time.Minute)
	assert.Equal(t, 1, w.alerts())
}

// The default Fleet API interval is 15 minutes. That is often enough for the watch.
func TestScenario_SolarWatch_WorksWithFifteenMinutePolls(t *testing.T) {
	w := newSolarTestWorld(t)
	w.pollMins = 15
	w.startWithAlert(t)
}

func TestScenario_SolarWatch_OffWithoutValidSettings(t *testing.T) {
	for name, env := range map[string][2]string{
		"no irradiance entity":     {"SOLAR_WATCH_IRRADIANCE_ENTITY", ""},
		"not a number":             {"SOLAR_WATCH_ALERT_RATIO", "low"},
		"not finite":               {"SOLAR_WATCH_MIN_IRRADIANCE", "NaN"},
		"alert above recovery":     {"SOLAR_WATCH_ALERT_RATIO", "8"},
		"expected below recovery":  {"SOLAR_WATCH_EXPECTED_RATIO", "6"},
		"negative light threshold": {"SOLAR_WATCH_MIN_IRRADIANCE", "-1"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newSolarTestWorld(t)
			t.Setenv(env[0], env[1])
			require.NoError(t, w.manager.Start())
			w.pass(5 * time.Hour)
			assert.Equal(t, 0, w.alerts())
			assert.Nil(t, w.manager.GetShadowState().Outputs.SolarWatch)
		})
	}
}
