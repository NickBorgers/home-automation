package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"homeautomation/internal/ha"
	"homeautomation/internal/plugins/tesla"
	"homeautomation/internal/powerwallsim"
	"homeautomation/internal/testlogger"
	pkgha "homeautomation/pkg/ha"

	"github.com/stretchr/testify/require"
)

func TestScenario_PowerwallProxyPublishesOnlyCompleteReadings(t *testing.T) {
	// GIVEN two local Powerwall systems and no Fleet credentials.
	east := powerwallsim.New("Garage - East")
	west := powerwallsim.New("Garage - West")
	west.Capacity, west.Charge = 13500, 60
	eastServer := httptest.NewServer(east)
	defer eastServer.Close()
	var collision atomic.Bool
	westServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if collision.Load() && r.URL.Path == "/api/site_info/site_name" {
			_, _ = w.Write([]byte(`{"site_name":"Garage - East"}`))
			return
		}
		west.ServeHTTP(w, r)
	}))
	defer westServer.Close()
	t.Setenv("TESLA_CLIENT_ID", "")
	t.Setenv("POWERWALL_PROXY_URLS", eastServer.URL+","+westServer.URL)
	t.Setenv("TESLA_ENERGY_POLL_MINUTES", "0")
	t.Setenv("POWERWALL_DETAIL_POLL_SECONDS", "0")

	var mu sync.Mutex
	states := map[string]string{}
	writes := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		entity, found := strings.CutPrefix(r.URL.Path, "/api/states/")
		var body struct {
			State string `json:"state"`
		}
		if !found || r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&body) != nil {
			http.Error(w, "invalid state write", http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusCreated)
		for _, suffix := range []string{"solar_power", "home_power", "battery_power", "grid_power", "charge"} {
			if strings.HasSuffix(entity, "_"+suffix) {
				mu.Lock()
				states[entity] = body.State
				writes++
				mu.Unlock()
				return
			}
		}
	}))
	defer server.Close()
	logger := testlogger.New()
	manager := tesla.NewManager(context.Background(), logger, false, nil, nil, 0, 0)
	publisher := retainedPowerwallPublisher{
		StatePublisher: pkgha.WrapClient(ha.NewClient("ws"+strings.TrimPrefix(server.URL, "http")+"/api/websocket",
			testToken, logger)).(pkgha.StatePublisher),
		states: func() []*pkgha.State {
			mu.Lock()
			defer mu.Unlock()
			var result []*pkgha.State
			for id, state := range states {
				result = append(result, &pkgha.State{EntityID: id, State: state})
			}
			return result
		},
	}
	manager.SetStatePublisher(publisher)

	// WHEN the first poll finishes, THEN Home Assistant has both sites and the complete total.
	require.NoError(t, manager.Start())
	defer manager.Stop()
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return writes == 15
	}, 3*time.Second, 10*time.Millisecond)
	const prefix = "sensor.tesla_fleet_powerwall_"
	mu.Lock()
	gotStates := make(map[string]string, len(states))
	for name, state := range states {
		gotStates[name] = state
	}
	mu.Unlock()
	require.Equal(t, map[string]string{
		prefix + "solar_power": "5096", prefix + "home_power": "1747",
		prefix + "battery_power": "-3370", prefix + "grid_power": "20", prefix + "charge": "35.7",
		prefix + "garage_east_solar_power": "2548", prefix + "garage_east_home_power": "873",
		prefix + "garage_east_battery_power": "-1685", prefix + "garage_east_grid_power": "10",
		prefix + "garage_east_charge":      "23.6",
		prefix + "garage_west_solar_power": "2548", prefix + "garage_west_home_power": "873",
		prefix + "garage_west_battery_power": "-1685", prefix + "garage_west_grid_power": "10",
		prefix + "garage_west_charge": "60.0",
	}, gotStates)

	// WHEN one gateway disappears, THEN the next poll writes nothing.
	// A total must always include both systems.
	require.NoError(t, west.SetFault("gateway_lost"))
	manager.PollPowerwall()
	mu.Lock()
	require.Equal(t, 15, writes)
	mu.Unlock()

	// WHEN the app restarts during the outage, THEN even the unnamed site's retained sensors go stale.
	manager.Stop()
	restarted := tesla.NewManager(context.Background(), logger, false, nil, nil, 0, 0)
	restarted.SetStatePublisher(publisher)
	// Poll directly to advance the restarted manager without a wall-clock timer.
	for i := 0; i < 3; i++ {
		restarted.PollPowerwall()
	}
	mu.Lock()
	require.Equal(t, "unavailable", states[prefix+"garage_west_charge"])
	mu.Unlock()

	// WHEN the gateway recovers with a colliding name, THEN no readings are published.
	require.NoError(t, west.SetFault("clear"))
	collision.Store(true)
	restarted.PollPowerwall()
	mu.Lock()
	require.Equal(t, "unavailable", states[prefix+"charge"])
	mu.Unlock()

	// THEN distinct names allow the readings to recover.
	collision.Store(false)
	restarted.PollPowerwall()
	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, "60.0", states[prefix+"garage_west_charge"])
}

type retainedPowerwallPublisher struct {
	pkgha.StatePublisher
	states func() []*pkgha.State
}

func (p retainedPowerwallPublisher) GetAllStates() ([]*pkgha.State, error) {
	return p.states(), nil
}
