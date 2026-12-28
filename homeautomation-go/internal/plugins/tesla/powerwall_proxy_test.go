package tesla

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"homeautomation/internal/powerwallsim"
	teslaapi "homeautomation/internal/tesla"
	"homeautomation/internal/testlogger"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPowerwallProxyContract(t *testing.T) {
	paths := map[string]string{
		proxyAggregates: "aggregates", proxyCharge: "charge", proxyCapacity: "capacity",
		proxyGrid: "grid", proxyName: "name", "/health": "health",
	}
	fixtures := make(map[string][]byte, len(paths))
	for path, file := range paths {
		body, err := os.ReadFile("../../powerwallsim/testdata/" + file + ".json")
		require.NoError(t, err)
		fixtures[path] = body
	}
	for _, fixture := range []bool{false, true} {
		t.Run(fmt.Sprintf("fixture=%t", fixture), func(t *testing.T) {
			sim := powerwallsim.New("Garage - East")
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || len(r.Header.Values("Authorization")) != 0 {
					t.Error("proxy requests must be unauthenticated GETs")
				}
				if _, ok := paths[r.URL.Path]; !ok {
					t.Errorf("unexpected proxy request %s", r.URL.Path)
				}
				if fixture {
					_, _ = w.Write(fixtures[r.URL.Path])
					return
				}
				sim.ServeHTTP(w, r)
			}))
			defer server.Close()
			t.Setenv("POWERWALL_PROXY_URLS", server.URL)
			proxy, err := proxyPowerwallFromEnv(testlogger.New())
			require.NoError(t, err)
			_, err = proxy.lookupNames(context.Background(), testlogger.New())
			require.NoError(t, err)
			require.Equal(t, "Garage - East", proxy.sites[0].Name)
			status, err := proxy.LiveStatus(context.Background(), 1)
			require.NoError(t, err)
			assert.Equal(t, 2548.0, status.SolarPower)
			assert.Equal(t, 873.25, status.LoadPower)
			battery := -1684.75
			if fixture {
				battery = -1695
			}
			assert.Equal(t, battery, status.BatteryPower)
			assert.Equal(t, 10.0, status.GridPower)
			assert.Equal(t, 23.586744639376217, status.PercentageCharged)
			assert.Equal(t, 27000.0, status.TotalPackEnergy)
			assert.True(t, status.HasEnergyLeft)
			assert.InDelta(t, 6368.421052631579, status.EnergyLeft, 0.001)
			assert.Equal(t, "Active", status.GridStatus)
			if fixture {
				assert.Equal(t, "2026-12-21T11:41:18-07:00", status.Timestamp)
			} else {
				assert.InDelta(t, status.LoadPower, status.GridPower+status.BatteryPower+status.SolarPower, 0.001)
			}
		})
	}
}

func TestPowerwallSimulatorFixtureFields(t *testing.T) {
	server := httptest.NewServer(powerwallsim.New("Garage - East"))
	defer server.Close()
	t.Setenv("POWERWALL_PROXY_URLS", server.URL)
	proxy, err := proxyPowerwallFromEnv(testlogger.New())
	require.NoError(t, err)
	for path, file := range map[string]string{
		proxyAggregates: "aggregates", proxyCharge: "charge", proxyCapacity: "capacity",
		proxyGrid: "grid", proxyName: "name", "/health": "health",
	} {
		t.Run(file, func(t *testing.T) {
			body, err := os.ReadFile("../../powerwallsim/testdata/" + file + ".json")
			require.NoError(t, err)
			var fixture, response map[string]any
			require.NoError(t, json.Unmarshal(body, &fixture))
			require.NoError(t, proxy.get(context.Background(), 1, path, &response))
			checkFixtureFields(t, fixture, response)
		})
	}
}

func checkFixtureFields(t *testing.T, fixture, response map[string]any) {
	t.Helper()
	for key, value := range fixture {
		require.Contains(t, response, key)
		require.IsType(t, value, response[key], key)
		if nested, ok := value.(map[string]any); ok {
			checkFixtureFields(t, nested, response[key].(map[string]any))
		}
	}
}

func TestPowerwallProxyGridState(t *testing.T) {
	for input, expected := range map[string]string{
		"SystemGridConnected": "Active", "SystemIslandedActive": "Inactive",
		"SystemIslandedReady": "Inactive", "SystemTransitionToGrid": "SystemTransitionToGrid",
	} {
		t.Run(input, func(t *testing.T) {
			sim := powerwallsim.New("Garage - East")
			sim.GridStatus = input
			server := httptest.NewServer(sim)
			defer server.Close()
			t.Setenv("POWERWALL_PROXY_URLS", server.URL)
			proxy, err := proxyPowerwallFromEnv(testlogger.New())
			require.NoError(t, err)
			status, err := proxy.LiveStatus(context.Background(), 1)
			require.NoError(t, err)
			assert.Equal(t, expected, status.GridStatus)
		})
	}
}

func TestPowerwallProxyFaults(t *testing.T) {
	for _, fault := range []string{"refused", "gateway_lost", "stale", "missing_value", "slow"} {
		t.Run(fault, func(t *testing.T) {
			sim := powerwallsim.New("Garage - East")
			server := httptest.NewUnstartedServer(sim)
			sim.Refuse = func() error { server.Close(); return nil }
			server.Start()
			defer server.Close()
			t.Setenv("TESLA_CLIENT_ID", "")
			t.Setenv("POWERWALL_PROXY_URLS", server.URL)
			manager := NewManager(context.Background(), testlogger.New(), false, nil, nil, 0, 0)
			ha := newFakeHomeAssistant()
			manager.SetStatePublisher(ha)
			manager.PollPowerwall()
			require.Equal(t, 5, ha.writes)
			if fault == "slow" {
				assert.Equal(t, 10*time.Second, manager.proxyPowerwall.client.Timeout)
				manager.proxyPowerwall.client.Timeout = 50 * time.Millisecond
			}
			require.NoError(t, sim.SetFault(fault))
			for range 2 {
				manager.PollPowerwall()
				assert.Equal(t, 5, ha.writes)
				assert.NotEmpty(t, manager.GetShadowState().Outputs.Powerwall.LastError)
			}
			manager.PollPowerwall()
			assert.Equal(t, 10, ha.writes)
			for _, state := range ha.states {
				assert.Equal(t, "unavailable", state.state)
			}
			if fault != "refused" {
				require.NoError(t, sim.SetFault("clear"))
				manager.PollPowerwall()
				assert.Equal(t, 15, ha.writes)
				assert.Empty(t, manager.GetShadowState().Outputs.Powerwall.LastError)
			}
		})
	}
}

func TestPowerwallProxyNameRetryAndFleetEntityIDs(t *testing.T) {
	var nameAvailable atomic.Bool
	eastSite := powerwallsim.New("Garage - East")
	east := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == proxyName && !nameAvailable.Load() {
			_, _ = fmt.Fprint(w, `{"site_name":null}`)
			return
		}
		eastSite.ServeHTTP(w, r)
	}))
	defer east.Close()
	west := httptest.NewServer(powerwallsim.New("Garage - West"))
	defer west.Close()
	t.Setenv("TESLA_CLIENT_ID", "")
	t.Setenv("POWERWALL_PROXY_URLS", east.URL+","+west.URL)
	manager := NewManager(context.Background(), testlogger.New(), false, nil, nil, 0, 0)
	ha := newFakeHomeAssistant()
	manager.SetStatePublisher(ha)
	manager.PollPowerwall()
	require.Len(t, ha.states, 10)
	for name := range ha.states {
		assert.NotContains(t, name, "site_1")
		assert.NotContains(t, name, "garage_east")
	}
	nameAvailable.Store(true)
	manager.PollPowerwall()
	fleetSites := []teslaapi.EnergySite{{ID: 101, Name: "Garage - East"}, {ID: 102, Name: "Garage - West"}}
	expected := powerwallEntities(fleetSites, teslaapi.SiteLiveStatus{}, nil, false)
	require.Len(t, ha.states, len(expected))
	for _, entity := range expected {
		assert.Contains(t, ha.states, entity.entityID)
	}
	nameAvailable.Store(false)
	manager.PollPowerwall()
	assert.Len(t, ha.states, len(expected))
}

func TestPowerwallProxyStartup(t *testing.T) {
	t.Setenv("TESLA_CLIENT_ID", "")
	first := httptest.NewServer(powerwallsim.New("Garage - East"))
	defer first.Close()
	second := httptest.NewServer(powerwallsim.New("Garage - East"))
	defer second.Close()
	t.Setenv("POWERWALL_PROXY_URLS", first.URL+","+second.URL)
	m := NewManager(context.Background(), testlogger.New(), false, nil, nil, 0, 0)
	err := m.Start()
	require.ErrorContains(t, err, first.URL)
	require.ErrorContains(t, err, second.URL)

	t.Setenv("POWERWALL_PROXY_POLL_SECONDS", "9")
	m = NewManager(context.Background(), testlogger.New(), false, nil, nil, 0, 0)
	require.ErrorContains(t, m.Start(), "POWERWALL_PROXY_POLL_SECONDS")

	t.Setenv("POWERWALL_PROXY_POLL_SECONDS", "60")
	t.Setenv("POWERWALL_PROXY_URLS", first.URL)
	t.Setenv("POWERWALL_DETAIL_POLL_SECONDS", "4")
	m = NewManager(context.Background(), testlogger.New(), false, nil, nil, 0, 0)
	require.NoError(t, m.proxyConfigErr)
	require.Equal(t, 10*time.Second, m.proxyPowerwall.detailInterval)
}

func TestPowerwallProxyKeepsFleetCapabilitiesAndReadOnly(t *testing.T) {
	sim := httptest.NewServer(powerwallsim.New("Garage - East"))
	defer sim.Close()
	t.Setenv("TESLA_CLIENT_ID", "example-client")
	t.Setenv("TESLA_CLIENT_SECRET", "example-secret")
	t.Setenv("TESLA_DOMAIN", "example.invalid")
	t.Setenv("TESLA_REDIRECT_URI", "https://example.invalid/api/tesla/callback")
	t.Setenv("POWERWALL_PROXY_URLS", sim.URL)
	t.Setenv("POWERWALL_PROXY_POLL_SECONDS", "17")
	t.Setenv("TESLA_ENERGY_POLL_MINUTES", "ignored")
	cloud := &fakePowerwallCloud{sites: []teslaapi.EnergySite{{ID: 42}}, status: middayStatus}

	manager := NewManager(context.Background(), testlogger.New(), true, nil, nil, 0, 0)
	require.NotNil(t, manager.Authenticator())
	require.NotNil(t, manager.energy)
	require.Equal(t, 17*time.Second, manager.proxyPowerwall.interval)
	manager.powerwall = cloud
	manager.authorized = fakeAuth{authorized: true}
	ha := newFakeHomeAssistant()
	manager.SetStatePublisher(ha)
	manager.PollPowerwall()
	assert.Zero(t, cloud.siteCalls)
	assert.Zero(t, cloud.statusCalls)
	assert.Zero(t, ha.writes)
	assert.Equal(t, 2548.0, manager.GetShadowState().Outputs.Powerwall.SolarPower)

	t.Setenv("POWERWALL_PROXY_URLS", "")
	t.Setenv("TESLA_ENERGY_POLL_MINUTES", "15")
	manager = NewManager(context.Background(), testlogger.New(), false, nil, nil, 0, 0)
	require.Nil(t, manager.proxyPowerwall)
	manager.powerwall = cloud
	manager.authorized = fakeAuth{authorized: true}
	manager.SetStatePublisher(ha)
	manager.PollPowerwall()
	assert.Equal(t, 1, cloud.siteCalls)
	assert.Equal(t, 1, cloud.statusCalls)
	assert.Equal(t, 5, ha.writes)
}
