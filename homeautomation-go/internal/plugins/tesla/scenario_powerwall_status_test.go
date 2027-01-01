package tesla

// Scenario tests for Powerwall live status, told from the household's point of
// view.
//
// Story: "When no other source gives Home Assistant trustworthy Powerwall
// numbers, I want the numbers Tesla reports to show up there, so its history,
// and anyone who queries that history, sees them."
//
// Invariants:
//
//  1. Every successful read publishes solar, home, battery, and grid power and
//     the battery charge as sensor entities with units.
//  2. A failed read publishes no number. A wrong zero must never enter
//     history. A reading Tesla dated long ago counts as a failed read. After
//     three failed reads in a row, the sensors become unavailable, so a frozen
//     value does not enter history either.
//  3. The sites are looked up once, not on every read. Each lookup is billed.
//  4. With several Powerwall systems, the whole-house sensors show their sum,
//     and each system also gets its own sensors, named after the system. If
//     one system's read fails, nothing is published: a partial sum would be a
//     wrong number.
//  5. When the account has no Powerwall, the plugin spends nothing more on
//     live status until a daily retry.
//  6. READ_ONLY=true publishes nothing, and an unauthorized account spends
//     nothing.
//  7. Charge sensors carry no device_class "battery". These entities belong to
//     no Home Assistant device, so a device label cannot exclude them from
//     low-battery alerts, and a Powerwall running low is normal operation.

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"homeautomation/internal/shadowstate"
	teslaapi "homeautomation/internal/tesla"
	"homeautomation/internal/testlogger"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

// fakePowerwallCloud plays Tesla's cloud for an account with Powerwall sites.
type fakePowerwallCloud struct {
	mu        sync.Mutex
	sites     []teslaapi.EnergySite
	status    teslaapi.SiteLiveStatus
	statusErr error
	// bySite and errBySite answer for one site, in place of status and statusErr.
	bySite      map[int64]teslaapi.SiteLiveStatus
	errBySite   map[int64]error
	siteCalls   int
	statusCalls int
	statusSites []int64
	// clock dates each reading that has no timestamp of its own, as a live
	// Tesla reading would be dated.
	clock *fakeClock
}

func (f *fakePowerwallCloud) EnergySites(context.Context) ([]teslaapi.EnergySite, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.siteCalls++
	return f.sites, nil
}

func (f *fakePowerwallCloud) LiveStatus(_ context.Context, siteID int64) (*teslaapi.SiteLiveStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.statusCalls++
	f.statusSites = append(f.statusSites, siteID)
	if err := f.errBySite[siteID]; err != nil {
		return nil, err
	}
	if f.statusErr != nil {
		return nil, f.statusErr
	}
	status, ok := f.bySite[siteID]
	if !ok {
		status = f.status
	}
	if status.Timestamp == "" && f.clock != nil {
		status.Timestamp = f.clock.now().Format(time.RFC3339)
	}
	return &status, nil
}

// publishedState is one state Home Assistant received.
type publishedState struct {
	state      string
	attributes map[string]interface{}
}

// fakeHomeAssistant records the entity states the plugin publishes.
type fakeHomeAssistant struct {
	mu      sync.Mutex
	states  map[string]publishedState
	writes  int
	failFor string
}

func newFakeHomeAssistant() *fakeHomeAssistant {
	return &fakeHomeAssistant{states: map[string]publishedState{}}
}

func (f *fakeHomeAssistant) PublishState(_ context.Context, entityID, state string,
	attributes map[string]interface{}) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if entityID == f.failFor {
		return errors.New("home assistant unavailable")
	}
	f.writes++
	f.states[entityID] = publishedState{state: state, attributes: attributes}
	return nil
}

func (f *fakeHomeAssistant) get(entityID string) (publishedState, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.states[entityID]
	return s, ok
}

// fakeClock is a settable clock for the manager.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func newPowerwallManager(cloud *fakePowerwallCloud, ha *fakeHomeAssistant, siteID int64,
	authorized, readOnly bool) (*Manager, *fakeClock) {
	clock := &fakeClock{t: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)}
	cloud.clock = clock
	return &Manager{
		ctx:           context.Background(),
		logger:        testlogger.New(),
		cfg:           teslaapi.Config{EnergySiteIDs: siteIDs(siteID), EnergyPollInterval: teslaapi.DefaultEnergyPollInterval},
		enabled:       true,
		readOnly:      readOnly,
		authorized:    fakeAuth{authorized: authorized},
		client:        &fakeFleet{},
		powerwall:     cloud,
		publisher:     ha,
		shadowTracker: shadowstate.NewTeslaTracker(),
		now:           clock.now,
	}, clock
}

// siteIDs turns a test's configured site id into the config list. Zero means none.
func siteIDs(siteID int64) []int64 {
	if siteID == 0 {
		return nil
	}
	return []int64{siteID}
}

var middayStatus = teslaapi.SiteLiveStatus{
	SolarPower:        5210.4,
	BatteryPower:      -1800,
	LoadPower:         2100.2,
	GridPower:         -1310.2,
	PercentageCharged: 87.25,
	GridStatus:        "Active",
}

func TestScenario_PowerwallStatus_RealSolarReachesHomeAssistant(t *testing.T) {
	// GIVEN: one Powerwall system on the account, producing solar at midday
	t.Log("GIVEN: one Powerwall system, sun up, battery charging, house exporting")
	cloud := &fakePowerwallCloud{
		sites:  []teslaapi.EnergySite{{ID: 42, ResourceType: "battery"}},
		status: middayStatus,
	}
	ha := newFakeHomeAssistant()
	m, _ := newPowerwallManager(cloud, ha, 0, true, false)

	// WHEN: the first read runs
	t.Log("WHEN: T+0 the first live-status read runs")
	m.PollPowerwall()

	// THEN: every value is in Home Assistant, with units for history
	t.Log("THEN: solar, home, battery, grid power and charge are published")
	want := map[string]struct{ state, unit, class string }{
		"sensor.tesla_fleet_powerwall_solar_power":   {"5210", "W", "power"},
		"sensor.tesla_fleet_powerwall_home_power":    {"2100", "W", "power"},
		"sensor.tesla_fleet_powerwall_battery_power": {"-1800", "W", "power"},
		"sensor.tesla_fleet_powerwall_grid_power":    {"-1310", "W", "power"},
		"sensor.tesla_fleet_powerwall_charge":        {"87.3", "%", ""},
	}
	for entityID, w := range want {
		got, ok := ha.get(entityID)
		require.True(t, ok, "%s must be published", entityID)
		assert.Equal(t, w.state, got.state, entityID)
		assert.Equal(t, w.unit, got.attributes["unit_of_measurement"], entityID)
		if w.class == "" {
			assert.NotContains(t, got.attributes, "device_class", entityID)
		} else {
			assert.Equal(t, w.class, got.attributes["device_class"], entityID)
		}
		assert.Equal(t, "measurement", got.attributes["state_class"], entityID)
	}
	assert.Equal(t, []int64{42}, cloud.statusSites, "the only battery site is read")

	pw := m.GetShadowState().Outputs.Powerwall
	require.Len(t, pw.Sites, 1)
	assert.Equal(t, int64(42), pw.Sites[0].SiteID)
	assert.InDelta(t, 5210.4, pw.SolarPower, 0.01)
	assert.Equal(t, "Active", pw.GridStatus)
	assert.False(t, pw.LastUpdate.IsZero())
	assert.Empty(t, pw.LastError)

	// WHEN: the sun goes behind a cloud and the next read runs
	t.Log("WHEN: T+15min solar drops and the next read runs")
	cloud.mu.Lock()
	cloud.status.SolarPower = 800
	cloud.mu.Unlock()
	m.PollPowerwall()

	// THEN: the new value is published, and the site was not looked up again
	t.Log("THEN: solar updates; the site lookup is not repeated")
	got, _ := ha.get("sensor.tesla_fleet_powerwall_solar_power")
	assert.Equal(t, "800", got.state)
	assert.Equal(t, 1, cloud.siteCalls, "the site lookup is billed, so it happens once")
	assert.Equal(t, 2, cloud.statusCalls)
}

func TestScenario_PowerwallStatus_FailedReadPublishesNothing(t *testing.T) {
	// GIVEN: a successful read already published midday values
	t.Log("GIVEN: midday values are in Home Assistant")
	cloud := &fakePowerwallCloud{status: middayStatus}
	ha := newFakeHomeAssistant()
	m, _ := newPowerwallManager(cloud, ha, 42, true, false)
	m.PollPowerwall()
	writesBefore := ha.writes

	// WHEN: Tesla's cloud fails the next read
	t.Log("WHEN: T+15min the live-status read fails")
	cloud.mu.Lock()
	cloud.statusErr = errors.New("tesla unavailable")
	cloud.mu.Unlock()
	m.PollPowerwall()

	// THEN: Home Assistant keeps the last real values, and shadow state says why
	t.Log("THEN: nothing is published; the error is recorded")
	assert.Equal(t, writesBefore, ha.writes, "a failed read must not write zeros into history")
	got, _ := ha.get("sensor.tesla_fleet_powerwall_solar_power")
	assert.Equal(t, "5210", got.state)
	assert.Contains(t, m.GetShadowState().Outputs.Powerwall.LastError, "tesla unavailable")

	// WHEN: the cloud recovers
	t.Log("WHEN: T+30min the read succeeds again")
	cloud.mu.Lock()
	cloud.statusErr = nil
	cloud.mu.Unlock()
	m.PollPowerwall()

	// THEN: the error clears
	t.Log("THEN: the error is cleared")
	assert.Empty(t, m.GetShadowState().Outputs.Powerwall.LastError)
	assert.Equal(t, 0, cloud.siteCalls, "a configured site id needs no lookup")
}

func TestScenario_PowerwallStatus_OnePublishFailureDoesNotBlockTheRest(t *testing.T) {
	cloud := &fakePowerwallCloud{status: middayStatus}
	ha := newFakeHomeAssistant()
	ha.failFor = "sensor.tesla_fleet_powerwall_home_power"
	m, _ := newPowerwallManager(cloud, ha, 42, true, false)

	m.PollPowerwall()

	_, ok := ha.get("sensor.tesla_fleet_powerwall_solar_power")
	assert.True(t, ok, "solar is still published")
	assert.Contains(t, m.GetShadowState().Outputs.Powerwall.LastError, "sensor.tesla_fleet_powerwall_home_power")
}

func TestScenario_PowerwallStatus_TwoSystemsPublishTotalsAndEachSystem(t *testing.T) {
	// GIVEN: two Powerwall systems, each serving part of the house
	t.Log("GIVEN: two battery sites, named Left and Right, TESLA_ENERGY_SITE_ID unset")
	cloud := &fakePowerwallCloud{
		sites: []teslaapi.EnergySite{
			{ID: 1, Name: "Garage - East", ResourceType: "battery"},
			{ID: 2, Name: "Garden - West", ResourceType: "battery"},
		},
		bySite: map[int64]teslaapi.SiteLiveStatus{
			1: {SolarPower: 3000, LoadPower: 1500, BatteryPower: -1000, GridPower: -500,
				PercentageCharged: 80, EnergyLeft: 10800, HasEnergyLeft: true,
				TotalPackEnergy: 13500, GridStatus: "Active", Timestamp: "2026-06-01T11:55:00Z"},
			2: {SolarPower: 2000, LoadPower: 700, BatteryPower: -800, GridPower: -500,
				PercentageCharged: 40, EnergyLeft: 10800, HasEnergyLeft: true,
				TotalPackEnergy: 27000, GridStatus: "Active", Timestamp: "2026-06-01T11:59:00Z"},
		},
	}
	ha := newFakeHomeAssistant()
	m, _ := newPowerwallManager(cloud, ha, 0, true, false)

	// WHEN: two reads run
	t.Log("WHEN: T+0 and T+15min reads run")
	m.PollPowerwall()
	m.PollPowerwall()

	// THEN: the whole-house sensors show the sum of both systems
	t.Log("THEN: whole-house sensors show the sum; charge is weighted by battery size")
	totals := map[string]string{
		"sensor.tesla_fleet_powerwall_solar_power":   "5000",
		"sensor.tesla_fleet_powerwall_home_power":    "2200",
		"sensor.tesla_fleet_powerwall_battery_power": "-1800",
		"sensor.tesla_fleet_powerwall_grid_power":    "-1000",
		"sensor.tesla_fleet_powerwall_charge":        "53.3",
	}
	for entityID, want := range totals {
		got, ok := ha.get(entityID)
		require.True(t, ok, entityID)
		assert.Equal(t, want, got.state, entityID)
		assert.Equal(t, cloud.bySite[1].Timestamp, got.attributes["last_reading"], entityID)
	}

	// THEN: each system has its own sensors, named after the system
	t.Log("THEN: each system's sensors carry the system's name")
	left, ok := ha.get("sensor.tesla_fleet_powerwall_garage_east_solar_power")
	require.True(t, ok)
	assert.Equal(t, "3000", left.state)
	assert.Equal(t, "Powerwall Garage - East Solar Power (Fleet API)", left.attributes["friendly_name"])
	right, ok := ha.get("sensor.tesla_fleet_powerwall_garden_west_charge")
	require.True(t, ok)
	assert.NotContains(t, right.attributes, "device_class",
		"a site's charge must not trigger low-battery alerts meant for device batteries")
	assert.Equal(t, "40.0", right.state)
	assert.Equal(t, cloud.bySite[1].Timestamp, left.attributes["last_reading"])
	assert.Equal(t, cloud.bySite[2].Timestamp, right.attributes["last_reading"])

	// THEN: the sites were looked up once, and each read covers both
	assert.Equal(t, 1, cloud.siteCalls, "the site lookup is billed, so it happens once")
	assert.Equal(t, []int64{1, 2, 1, 2}, cloud.statusSites)
	pw := m.GetShadowState().Outputs.Powerwall
	require.Len(t, pw.Sites, 2)
	assert.Equal(t, "Garden - West", pw.Sites[1].Name)
	assert.InDelta(t, 2000, pw.Sites[1].SolarPower, 0.01)
	assert.Empty(t, pw.LastError)
}

// Story: the solar watch must stay quiet when a full battery holds solar back off grid, and must still work in an
// outage while the batteries have room.
func TestScenario_PowerwallStatus_SaysWhenSolarMayBeCurtailed(t *testing.T) {
	const solar = "sensor.tesla_fleet_powerwall_solar_power"
	cases := map[string]struct {
		grid   string
		charge float64
		want   bool
	}{
		"on grid and full":              {"Active", 100, false},
		"off grid with room":            {"Inactive", 60, false},
		"off grid and full":             {"Inactive", 100, true},
		"unknown grid state and full":   {"Transition", 95, true},
		"unknown grid state, with room": {"", 60, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			// The other site is low and on grid, so the whole-house charge hides a full site.
			cloud := &fakePowerwallCloud{
				sites: []teslaapi.EnergySite{{ID: 1, ResourceType: "battery"}, {ID: 2, ResourceType: "battery"}},
				bySite: map[int64]teslaapi.SiteLiveStatus{
					1: {GridStatus: "Active", PercentageCharged: 20},
					2: {GridStatus: tc.grid, PercentageCharged: tc.charge},
				},
			}
			ha := newFakeHomeAssistant()
			m, clock := newPowerwallManager(cloud, ha, 0, true, false)
			m.PollPowerwall()
			first, ok := ha.get(solar)
			require.True(t, ok)
			assert.Equal(t, tc.want, first.attributes["solar_may_be_curtailed"])

			clock.advance(time.Minute)
			m.PollPowerwall()
			second, _ := ha.get(solar)
			assert.NotEqual(t, first.attributes["last_poll"], second.attributes["last_poll"],
				"an unchanged 0 W reading must still look fresh")
		})
	}
}

func TestScenario_PowerwallStatus_OneSystemFailingPublishesNothing(t *testing.T) {
	// GIVEN: two systems, and good values from an earlier read
	cloud := &fakePowerwallCloud{
		sites: []teslaapi.EnergySite{
			{ID: 1, Name: "Left", ResourceType: "battery"},
			{ID: 2, Name: "Right", ResourceType: "battery"},
		},
		status: middayStatus,
	}
	ha := newFakeHomeAssistant()
	m, _ := newPowerwallManager(cloud, ha, 0, true, false)
	m.PollPowerwall()
	writes := ha.writes

	// WHEN: the second system's read fails
	t.Log("WHEN: the Right system's read fails")
	cloud.mu.Lock()
	cloud.errBySite = map[int64]error{2: errors.New("site offline")}
	cloud.mu.Unlock()
	m.PollPowerwall()

	// THEN: no sum of one system is published as the whole house
	t.Log("THEN: nothing is published; the error names the system")
	assert.Equal(t, writes, ha.writes, "a partial sum must not enter history")
	lastError := m.GetShadowState().Outputs.Powerwall.LastError
	assert.Contains(t, lastError, "Right")
	assert.Contains(t, lastError, "site offline")
}

func TestScenario_PowerwallStatus_StaleSystemsAllBecomeUnavailable(t *testing.T) {
	cloud := &fakePowerwallCloud{
		sites: []teslaapi.EnergySite{
			{ID: 1, Name: "Left", ResourceType: "battery"},
			{ID: 2, Name: "Right", ResourceType: "battery"},
		},
		status: middayStatus,
	}
	ha := newFakeHomeAssistant()
	m, _ := newPowerwallManager(cloud, ha, 0, true, false)
	m.PollPowerwall()

	cloud.mu.Lock()
	cloud.statusErr = errors.New("tesla unavailable")
	cloud.mu.Unlock()
	for range powerwallStaleAfterReads {
		m.PollPowerwall()
	}

	for _, entityID := range []string{
		"sensor.tesla_fleet_powerwall_solar_power",
		"sensor.tesla_fleet_powerwall_left_solar_power",
		"sensor.tesla_fleet_powerwall_right_charge",
	} {
		got, ok := ha.get(entityID)
		require.True(t, ok, entityID)
		assert.Equal(t, "unavailable", got.state, entityID)
	}
}

func TestPowerwallEntitySlug(t *testing.T) {
	assert.Equal(t, "garage_east", entitySlug("Garage - East", 1))
	assert.Equal(t, "garden_west", entitySlug("Garden - West", 2))
	assert.Equal(t, "site_42", entitySlug("", 42), "a site without a name is named by its id")
	assert.Equal(t, "site_42", entitySlug(" - ", 42))
}

func TestScenario_PowerwallStatus_NoBatterySiteStopsSpending(t *testing.T) {
	// The client already drops sites without a battery, so the plugin sees none.
	cloud := &fakePowerwallCloud{}
	m, _ := newPowerwallManager(cloud, newFakeHomeAssistant(), 0, true, false)

	m.PollPowerwall()
	m.PollPowerwall()

	assert.Zero(t, cloud.statusCalls)
	assert.Equal(t, 1, cloud.siteCalls)
	assert.Contains(t, m.GetShadowState().Outputs.Powerwall.LastError, "no Powerwall")
}

func TestScenario_PowerwallStatus_ReadOnlyPublishesNothing(t *testing.T) {
	// GIVEN: READ_ONLY=true
	cloud := &fakePowerwallCloud{status: middayStatus}
	ha := newFakeHomeAssistant()
	m, _ := newPowerwallManager(cloud, ha, 42, true, true)

	// WHEN: a read runs
	m.PollPowerwall()

	// THEN: shadow state shows the values, but Home Assistant gets nothing
	assert.Zero(t, ha.writes)
	assert.InDelta(t, 5210.4, m.GetShadowState().Outputs.Powerwall.SolarPower, 0.01)
}

func TestScenario_PowerwallStatus_UnauthorizedSpendsNothing(t *testing.T) {
	cloud := &fakePowerwallCloud{status: middayStatus}
	ha := newFakeHomeAssistant()
	m, _ := newPowerwallManager(cloud, ha, 42, false, false)

	m.PollPowerwall()

	assert.Zero(t, cloud.statusCalls)
	assert.Zero(t, cloud.siteCalls)
	assert.Zero(t, ha.writes)
	assert.Contains(t, m.GetShadowState().Outputs.Powerwall.LastError, "not authorized",
		"shadow state must not look healthy while nothing is read")
}

func TestScenario_PowerwallStatus_SiteLookupRecoversWithoutRestart(t *testing.T) {
	// GIVEN: the account lists no Powerwall, as with a token issued without energy access
	t.Log("GIVEN: the site lookup finds no Powerwall")
	cloud := &fakePowerwallCloud{status: middayStatus}
	ha := newFakeHomeAssistant()
	m, clock := newPowerwallManager(cloud, ha, 0, true, false)
	m.PollPowerwall()
	require.Equal(t, 1, cloud.siteCalls)

	// WHEN: someone fixes the account, and reads continue through the day
	t.Log("WHEN: the account is fixed; reads continue for most of a day")
	cloud.mu.Lock()
	cloud.sites = []teslaapi.EnergySite{{ID: 42, ResourceType: "battery"}}
	cloud.mu.Unlock()
	clock.advance(12 * time.Hour)
	m.PollPowerwall()

	// THEN: the lookup is not repeated within the day
	t.Log("THEN: no second lookup within 24 hours")
	assert.Equal(t, 1, cloud.siteCalls)
	assert.Zero(t, cloud.statusCalls)

	// WHEN: a day has passed since the failed lookup
	t.Log("WHEN: T+25h the next read runs")
	clock.advance(13 * time.Hour)
	m.PollPowerwall()

	// THEN: the lookup runs again, finds the site, and values flow without a restart
	t.Log("THEN: the site is found and values are published")
	assert.Equal(t, 2, cloud.siteCalls)
	assert.Equal(t, []int64{42}, cloud.statusSites)
	got, ok := ha.get("sensor.tesla_fleet_powerwall_solar_power")
	require.True(t, ok)
	assert.Equal(t, "5210", got.state)
	assert.Empty(t, m.GetShadowState().Outputs.Powerwall.LastError)
}

func TestScenario_PowerwallStatus_StaleValuesBecomeUnavailable(t *testing.T) {
	// GIVEN: midday values are in Home Assistant
	t.Log("GIVEN: a good reading at T+0")
	cloud := &fakePowerwallCloud{status: middayStatus}
	ha := newFakeHomeAssistant()
	m, clock := newPowerwallManager(cloud, ha, 42, true, false)
	m.PollPowerwall()

	// WHEN: reads fail for two intervals
	t.Log("WHEN: reads fail at T+15min and T+30min")
	cloud.mu.Lock()
	cloud.statusErr = errors.New("tesla unavailable")
	cloud.mu.Unlock()
	for range 2 {
		clock.advance(15 * time.Minute)
		m.PollPowerwall()
	}

	// THEN: the last real value stays; a short outage is not a gap
	t.Log("THEN: the last value stays while the outage is short")
	got, _ := ha.get("sensor.tesla_fleet_powerwall_solar_power")
	assert.Equal(t, "5210", got.state)

	// WHEN: the third interval passes without a good reading
	t.Log("WHEN: T+45min the read fails again")
	clock.advance(15 * time.Minute)
	m.PollPowerwall()

	// THEN: every sensor becomes unavailable, never a number
	t.Log("THEN: all sensors are unavailable")
	for _, sensor := range powerwallSensors {
		got, ok := ha.get(powerwallEntityPrefix + sensor.suffix)
		require.True(t, ok)
		assert.Equal(t, "unavailable", got.state, powerwallEntityPrefix+sensor.suffix)
	}
	writes := ha.writes

	// WHEN: the outage continues
	clock.advance(15 * time.Minute)
	m.PollPowerwall()

	// THEN: unavailable is written once, not on every failed read
	assert.Equal(t, writes, ha.writes)

	// WHEN: the cloud recovers
	t.Log("WHEN: T+75min the read succeeds")
	cloud.mu.Lock()
	cloud.statusErr = nil
	cloud.mu.Unlock()
	clock.advance(15 * time.Minute)
	m.PollPowerwall()

	// THEN: real values return
	t.Log("THEN: real values are published again")
	got, _ = ha.get("sensor.tesla_fleet_powerwall_solar_power")
	assert.Equal(t, "5210", got.state)
}

func TestScenario_PowerwallStatus_LostLoginMarksValuesUnavailable(t *testing.T) {
	// GIVEN: midday values are in Home Assistant
	cloud := &fakePowerwallCloud{status: middayStatus}
	ha := newFakeHomeAssistant()
	m, clock := newPowerwallManager(cloud, ha, 42, true, false)
	m.PollPowerwall()

	// WHEN: the login is lost and an hour passes
	t.Log("WHEN: the token is lost at midday and reads stop")
	m.authorized = fakeAuth{authorized: false}
	for range powerwallStaleAfterReads {
		clock.advance(15 * time.Minute)
		m.PollPowerwall()
	}

	// THEN: the midday value does not stay in history overnight
	t.Log("THEN: the sensors become unavailable and shadow state names the cause")
	got, _ := ha.get("sensor.tesla_fleet_powerwall_solar_power")
	assert.Equal(t, "unavailable", got.state)
	assert.Contains(t, m.GetShadowState().Outputs.Powerwall.LastError, "not authorized")
	assert.Equal(t, 1, cloud.statusCalls, "nothing is spent without a login")
}

func TestPowerwallPublishCarriesTeslaTimestamp(t *testing.T) {
	status := middayStatus
	status.Timestamp = "2026-06-01T06:58:00-05:00" // two minutes before the manager's clock
	cloud := &fakePowerwallCloud{status: status}
	ha := newFakeHomeAssistant()
	m, _ := newPowerwallManager(cloud, ha, 42, true, false)

	m.PollPowerwall()

	got, _ := ha.get("sensor.tesla_fleet_powerwall_grid_power")
	assert.Equal(t, "2026-06-01T06:58:00-05:00", got.attributes["last_reading"])
	assert.Equal(t, "2026-06-01T06:58:00-05:00", m.GetShadowState().Outputs.Powerwall.LastReading)
}

func TestScenario_PowerwallStatus_FrozenCloudReadingIsNotPublished(t *testing.T) {
	// GIVEN: a fresh reading is in Home Assistant
	t.Log("GIVEN: a good reading at T+0")
	cloud := &fakePowerwallCloud{status: middayStatus}
	ha := newFakeHomeAssistant()
	m, clock := newPowerwallManager(cloud, ha, 42, true, false)
	m.PollPowerwall()
	writes := ha.writes

	// WHEN: Tesla's cloud keeps answering with the same reading, dated T+0
	t.Log("WHEN: from T+15min Tesla keeps returning the T+0 reading")
	cloud.mu.Lock()
	cloud.status.Timestamp = clock.now().Format(time.RFC3339)
	cloud.mu.Unlock()
	clock.advance(15 * time.Minute)
	m.PollPowerwall()

	// THEN: a reading still within its age limit is published
	t.Log("THEN: a reading 15 minutes old still counts")
	assert.Greater(t, ha.writes, writes)
	writes = ha.writes

	// WHEN: the reading grows older than the age limit
	t.Log("WHEN: the same reading is 45 minutes old")
	clock.advance(30 * time.Minute)
	m.PollPowerwall()

	// THEN: it is not published as new, and shadow state says why
	t.Log("THEN: the old reading is rejected")
	assert.Equal(t, writes, ha.writes, "an old reading must not enter history as a new one")
	assert.Contains(t, m.GetShadowState().Outputs.Powerwall.LastError, "too old")

	// WHEN: the cloud stays frozen
	for range powerwallStaleAfterReads - 1 {
		clock.advance(15 * time.Minute)
		m.PollPowerwall()
	}

	// THEN: the sensors become unavailable, as for any other failed read
	t.Log("THEN: after three rejected reads the sensors are unavailable")
	got, _ := ha.get("sensor.tesla_fleet_powerwall_solar_power")
	assert.Equal(t, "unavailable", got.state)
}

func TestScenario_PowerwallStatus_StalenessCountsReadsNotClockDrift(t *testing.T) {
	// GIVEN: a good reading, then reads that fail slightly less than an interval apart
	cloud := &fakePowerwallCloud{status: middayStatus}
	ha := newFakeHomeAssistant()
	m, clock := newPowerwallManager(cloud, ha, 42, true, false)
	m.PollPowerwall()
	cloud.mu.Lock()
	cloud.statusErr = errors.New("tesla unavailable")
	cloud.mu.Unlock()

	// WHEN: three reads in a row fail, each a little early, as a ticker may fire
	t.Log("WHEN: three failed reads at T+14m59s, T+29m58s, T+44m57s")
	for range powerwallStaleAfterReads {
		clock.advance(15*time.Minute - time.Second)
		m.PollPowerwall()
	}

	// THEN: the sensors are unavailable after the third failed read, not a fourth
	got, _ := ha.get("sensor.tesla_fleet_powerwall_solar_power")
	assert.Equal(t, "unavailable", got.state)
}

func TestScenario_PowerwallStatus_ReadOnlyDoesNotClaimUnavailable(t *testing.T) {
	// GIVEN: READ_ONLY=true and an account whose reads all fail
	cloud := &fakePowerwallCloud{statusErr: errors.New("tesla unavailable")}
	ha := newFakeHomeAssistant()
	m, clock := newPowerwallManager(cloud, ha, 42, true, true)
	core, logs := observer.New(zapcore.DebugLevel)
	m.logger = zap.New(core)

	// WHEN: enough reads fail to make the values stale
	for range powerwallStaleAfterReads + 1 {
		m.PollPowerwall()
		clock.advance(15 * time.Minute)
	}

	// THEN: nothing is written, and no log line says the sensors were marked unavailable
	assert.Zero(t, ha.writes)
	assert.Zero(t, logs.FilterMessageSnippet("marked unavailable").Len(),
		"the log must not claim a write that read-only mode skipped")
}

func TestFormatReading(t *testing.T) {
	cases := []struct {
		value    float64
		decimals int
		want     string
	}{
		{5210.4, 0, "5210"},
		{-0.4, 0, "0"},
		{-1310.6, 0, "-1311"},
		{87.25, 1, "87.3"},
		{100, 1, "100.0"},
	}
	for _, tc := range cases {
		assert.Equal(t, tc.want, formatReading(tc.value, tc.decimals), "%v", tc.value)
	}
}

func TestScenario_PowerwallStatus_DelayedAuthorizationMarksDiscoveredSitesUnavailable(t *testing.T) {
	cloud := &fakePowerwallCloud{
		sites: []teslaapi.EnergySite{
			{ID: 1, Name: "Garden - East"},
			{ID: 2, Name: "Garden East"},
			{ID: 3},
			{ID: 4, Name: "Site 3"},
		},
		status: middayStatus,
	}
	ha := newFakeHomeAssistant()
	previous, _ := newPowerwallManager(cloud, ha, 0, true, false)
	cloud.bySite = make(map[int64]teslaapi.SiteLiveStatus)
	for _, site := range cloud.sites {
		status := middayStatus
		status.SolarPower = float64(site.ID) * 100
		cloud.bySite[site.ID] = status
	}
	previous.PollPowerwall()
	siteSlugs := []string{"garden_east_1", "garden_east_2", "site_3", "site_3_4"}
	for i, slug := range siteSlugs {
		entity := powerwallEntityPrefix + slug + "_solar_power"
		got, ok := ha.get(entity)
		assert.True(t, ok, entity)
		assert.Equal(t, formatReading(float64(i+1)*100, 0), got.state, entity)
	}

	// Restart without authorization while Home Assistant retains its last values.
	cloud.statusErr = errors.New("live status unavailable")
	restarted, _ := newPowerwallManager(cloud, ha, 0, false, false)
	for range powerwallStaleAfterReads {
		restarted.PollPowerwall()
	}

	// Discovery succeeds after authorization, but live status still fails.
	restarted.authorized = fakeAuth{authorized: true}
	restarted.PollPowerwall()
	for _, slug := range siteSlugs {
		for _, sensor := range powerwallSensors {
			entity := powerwallEntityPrefix + slug + "_" + sensor.suffix
			got, ok := ha.get(entity)
			assert.True(t, ok, entity)
			assert.Equal(t, "unavailable", got.state, entity)
		}
	}
}

func TestPowerwallCombinedChargeUsesReportedEnergy(t *testing.T) {
	first := teslaapi.SiteLiveStatus{PercentageCharged: 80, HasEnergyLeft: true, EnergyLeft: 80, TotalPackEnergy: 100}
	second := teslaapi.SiteLiveStatus{PercentageCharged: 0, TotalPackEnergy: 300}
	assert.Equal(t, 40.0, combineReadings([]teslaapi.SiteLiveStatus{first, second}, time.Time{}).PercentageCharged)
	second.HasEnergyLeft = true
	assert.Equal(t, 20.0, combineReadings([]teslaapi.SiteLiveStatus{first, second}, time.Time{}).PercentageCharged)
}

func TestScenario_PowerwallStatus_DuplicateOverrideDisablesPolling(t *testing.T) {
	t.Setenv("TESLA_CLIENT_ID", "example-client")
	t.Setenv("TESLA_CLIENT_SECRET", "example-secret")
	t.Setenv("TESLA_DOMAIN", "example.invalid")
	t.Setenv("TESLA_REDIRECT_URI", "https://example.invalid/api/tesla/callback")
	t.Setenv("TESLA_ENERGY_POLL_MINUTES", "15")
	t.Setenv("TESLA_ENERGY_SITE_ID", "42,042")

	m := NewManager(context.Background(), testlogger.New(), false, nil, nil, 0, 0)
	cloud := &fakePowerwallCloud{status: middayStatus}
	m.powerwall = cloud
	m.authorized = fakeAuth{authorized: true}
	m.PollPowerwall()

	assert.Contains(t, m.GetShadowState().Outputs.LastError, "repeats site ID")
	assert.Zero(t, cloud.siteCalls)
	assert.Zero(t, cloud.statusCalls)
}
