package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"homeautomation/internal/plugins/tesla"
	"homeautomation/internal/powerwallsim"
	"homeautomation/internal/testlogger"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func TestScenario_PowerwallDetailShowsSagAndOpenString(t *testing.T) {
	t.Log("GIVEN two sites, one with a blocked detail endpoint")
	working := powerwallsim.New("Example East")
	workingServer := httptest.NewServer(working)
	defer workingServer.Close()
	var blocked atomic.Bool
	blocked.Store(true)
	other := powerwallsim.New("Example West")
	otherServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/aggregates" {
			response := httptest.NewRecorder()
			other.ServeHTTP(response, r)
			var body map[string]map[string]any
			if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
				http.Error(w, "invalid simulated aggregates", http.StatusInternalServerError)
				return
			}
			body["solar"]["energy_exported"] = nil
			_ = json.NewEncoder(w).Encode(body)
			return
		}
		if r.URL.Path == "/vitals" {
			if blocked.Load() {
				<-r.Context().Done()
				return
			}
			_, _ = w.Write([]byte(`{"TESYNC----":{"ISLAND_VL1N_Main":null,"ISLAND_VL2N_Main":124.5}}`))
			return
		}
		other.ServeHTTP(w, r)
	}))
	defer otherServer.Close()
	t.Setenv("TESLA_CLIENT_ID", "")
	t.Setenv("POWERWALL_PROXY_URLS", otherServer.URL+","+workingServer.URL)
	t.Setenv("POWERWALL_DETAIL_POLL_SECONDS", "5")
	publisher := &powerwallDetailRecorder{states: make(map[string]string), attrs: make(map[string]map[string]any)}
	manager := tesla.NewManager(context.Background(), testlogger.New(), false, nil, nil, 0, 0)
	manager.SetStatePublisher(publisher)
	require.NoError(t, manager.Start())
	defer manager.Stop()

	const base = "sensor.tesla_fleet_powerwall_"
	const east = base + "example_east_"
	const west = base + "example_west_"
	waitFor := func(expected map[string]string, timeout time.Duration) {
		t.Helper()
		require.Eventually(t, func() bool {
			publisher.mu.Lock()
			defer publisher.mu.Unlock()
			for entity, state := range expected {
				if publisher.states[entity] != state {
					return false
				}
			}
			return true
		}, timeout, 10*time.Millisecond)
	}
	waitFor(map[string]string{base + "charge": "23.6", base + "solar_power": "5096",
		east + "grid_voltage_l1": "126.00", east + "solar_energy": "19400.000",
		base + "grid_status": "Active", base + "home_energy": "54600.000"}, 3*time.Second)
	require.Eventually(t, func() bool {
		return manager.GetShadowState().Outputs.Powerwall.GridStatus == "Active"
	}, time.Second, 10*time.Millisecond)

	t.Log("WHEN grid voltage sags, THEN voltage drops without a grid disconnect")
	require.NoError(t, working.SetFault("grid_sag"))
	blocked.Store(false)
	waitFor(map[string]string{east + "grid_voltage_l1": "95.00", east + "home_voltage_l2": "94.00",
		east + "grid_status": "Active", east + "grid_connection": "Connected",
		west + "grid_voltage_l2": "124.50"}, 6*time.Second)

	t.Log("WHEN one string opens, THEN only that string stops producing")
	require.NoError(t, working.SetFault("string_open"))
	waitFor(map[string]string{east + "string_a_voltage": "0", east + "string_a_current": "0",
		east + "string_a_power": "0", east + "string_b_power": "425", east + "grid_voltage_l1": "126.00"}, 6*time.Second)
	publisher.mu.Lock()
	defer publisher.mu.Unlock()
	require.NotContains(t, publisher.states, west+"grid_voltage_l1")
	require.NotContains(t, publisher.states, west+"solar_energy")
	require.NotContains(t, publisher.states, base+"grid_voltage_l1")
	require.NotContains(t, publisher.states, base+"solar_energy")
	require.Equal(t, map[string]any{"friendly_name": "Powerwall Example East Grid Voltage L1",
		"device_class": "voltage", "state_class": "measurement", "unit_of_measurement": "V"},
		publisher.attrs[east+"grid_voltage_l1"])
	require.NotContains(t, publisher.attrs[east+"grid_connection"], "state_class")
	require.Equal(t, "total_increasing", publisher.attrs[base+"home_energy"]["state_class"])
}

type powerwallDetailRecorder struct {
	mu     sync.Mutex
	states map[string]string
	attrs  map[string]map[string]any
}

func TestScenario_PowerwallReadOnlyObservesWithoutPublishing(t *testing.T) {
	t.Log("GIVEN a local site and READ_ONLY=true")
	server := httptest.NewServer(powerwallsim.New("Example"))
	defer server.Close()
	t.Setenv("TESLA_CLIENT_ID", "")
	t.Setenv("POWERWALL_PROXY_URLS", server.URL)
	logCore, events := observer.New(zap.InfoLevel)
	manager := tesla.NewManager(context.Background(), zap.New(logCore), true, nil, nil, 0, 0)
	publisher := &powerwallDetailRecorder{states: make(map[string]string), attrs: make(map[string]map[string]any)}
	manager.SetStatePublisher(publisher)
	require.NoError(t, manager.Start())
	defer manager.Stop()
	t.Log("WHEN the plugin reads power and detects alerts, THEN nothing is sent to Home Assistant")
	require.Eventually(t, func() bool {
		return manager.GetShadowState().Outputs.Powerwall.GridStatus == "Active" &&
			events.FilterMessage("Powerwall electrical state changed").Len() > 0
	}, 3*time.Second, 10*time.Millisecond)
	entry := events.FilterMessage("Powerwall electrical state changed").All()[0].ContextMap()
	require.Equal(t, "126.00", entry["grid_voltage_l1"])
	require.Equal(t, "124.50", entry["home_voltage_l2"])
	encoded, err := json.Marshal(entry)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "SIM000")
	publisher.mu.Lock()
	defer publisher.mu.Unlock()
	require.Empty(t, publisher.states)
}

func (p *powerwallDetailRecorder) PublishState(_ context.Context, entity, state string, attrs map[string]any) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.states[entity] = state
	p.attrs[entity] = attrs
	return nil
}
