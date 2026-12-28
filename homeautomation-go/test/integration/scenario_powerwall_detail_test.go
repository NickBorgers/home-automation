package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"homeautomation/internal/ha"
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

	producing := func(letters string) map[string]string {
		expected := make(map[string]string)
		for _, letter := range letters {
			prefix := east + "string_" + string(letter) + "_"
			expected[prefix+"voltage"] = "334.16"
			expected[prefix+"current"] = "1.27"
			expected[prefix+"power"] = "425"
		}
		return expected
	}
	t.Log("GIVEN all six strings are producing before the fault")
	waitFor(producing("abcdef"), time.Second)

	t.Log("WHEN one string opens, THEN only that string stops producing")
	require.NoError(t, working.SetFault("string_open"))
	remaining := producing("bcdef")
	remaining[east+"string_a_voltage"] = "0"
	remaining[east+"string_a_current"] = "0"
	remaining[east+"string_a_power"] = "0"
	remaining[east+"grid_voltage_l1"] = "126.00"
	waitFor(remaining, 6*time.Second)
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

func TestScenario_PowerwallInvalidDetailIntervalKeepsCorePolling(t *testing.T) {
	t.Log("GIVEN a healthy local proxy and an invalid fast detail interval")
	server := httptest.NewServer(powerwallsim.New("Example"))
	defer server.Close()
	t.Setenv("TESLA_CLIENT_ID", "")
	t.Setenv("POWERWALL_PROXY_URLS", server.URL)
	t.Setenv("POWERWALL_DETAIL_POLL_SECONDS", "4")
	logCore, events := observer.New(zap.WarnLevel)
	manager := tesla.NewManager(context.Background(), zap.New(logCore), false, nil, nil, 0, 0)
	publisher := &powerwallDetailRecorder{states: make(map[string]string), attrs: make(map[string]map[string]any)}
	manager.SetStatePublisher(publisher)

	t.Log("WHEN Tesla starts, THEN it warns and publishes core power and charge")
	require.NoError(t, manager.Start())
	defer manager.Stop()
	require.Eventually(t, func() bool {
		publisher.mu.Lock()
		defer publisher.mu.Unlock()
		return publisher.states["sensor.tesla_fleet_powerwall_solar_power"] == "2548" &&
			publisher.states["sensor.tesla_fleet_powerwall_charge"] == "23.6"
	}, 3*time.Second, 10*time.Millisecond)
	require.Len(t, events.FilterMessageSnippet("POWERWALL_DETAIL_POLL_SECONDS").All(), 1)
}

func TestScenario_PowerwallLongDetailIntervalsKeepHealthyValuesFresh(t *testing.T) {
	t.Log("GIVEN healthy fast and slow readings and configured intervals longer than freshness")
	var omitVoltage atomic.Bool
	var coreReads atomic.Int32
	sim := powerwallsim.New("Example")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/system_status/soe" {
			coreReads.Add(1)
		}
		if r.URL.Path != "/vitals" || !omitVoltage.Load() {
			sim.ServeHTTP(w, r)
			return
		}
		response := httptest.NewRecorder()
		sim.ServeHTTP(response, r)
		var body map[string]map[string]any
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			http.Error(w, "invalid simulated vitals", http.StatusInternalServerError)
			return
		}
		delete(body["TESYNC----"], "ISLAND_VL1N_Main")
		_ = json.NewEncoder(w).Encode(body)
	}))
	defer server.Close()
	t.Setenv("TESLA_CLIENT_ID", "")
	t.Setenv("POWERWALL_PROXY_URLS", server.URL)
	t.Setenv("POWERWALL_PROXY_POLL_SECONDS", "120")
	t.Setenv("POWERWALL_DETAIL_POLL_SECONDS", "120")
	manager := tesla.NewManager(context.Background(), testlogger.New(), false, nil, nil, 0, 0)
	publisher := &powerwallDetailRecorder{states: make(map[string]string), attrs: make(map[string]map[string]any)}
	manager.SetStatePublisher(publisher)
	require.NoError(t, manager.Start())
	defer manager.Stop()
	const prefix = "sensor.tesla_fleet_powerwall_"
	const missing = prefix + "grid_voltage_l1"
	healthy := func() bool {
		return publisher.states[prefix+"grid_voltage_l2"] == "124.50" &&
			publisher.states[prefix+"ambient_temperature"] == "39.20" &&
			publisher.states[prefix+"grid_status"] == "Active" &&
			publisher.states[prefix+"solar_energy"] == "19400.000"
	}
	require.Eventually(t, func() bool {
		publisher.mu.Lock()
		defer publisher.mu.Unlock()
		return healthy() && publisher.states[missing] == "126.00" && coreReads.Load() == 1
	}, 3*time.Second, 10*time.Millisecond)

	t.Log("WHEN the original readings cross the expiry boundary, THEN healthy detail stays available")
	require.Never(t, func() bool {
		publisher.mu.Lock()
		defer publisher.mu.Unlock()
		return !healthy() || publisher.states[missing] != "126.00"
	}, 63*time.Second, 100*time.Millisecond)

	t.Log("WHEN one field goes missing, THEN that field alone expires without accelerating the core poll")
	omitVoltage.Store(true)
	require.Eventually(t, func() bool {
		publisher.mu.Lock()
		defer publisher.mu.Unlock()
		return publisher.states[missing] == "unavailable"
	}, 50*time.Second, 100*time.Millisecond)
	publisher.mu.Lock()
	defer publisher.mu.Unlock()
	require.True(t, healthy())
	for entity, value := range publisher.states {
		if entity != missing {
			require.NotEqual(t, "unavailable", value, entity)
		}
	}
	require.EqualValues(t, 1, coreReads.Load())
}

func TestScenario_PowerwallDetailDrainsTwoFullSitesAtFastCadence(t *testing.T) {
	t.Log("GIVEN two full sites at the five-second cadence and a healthy REST endpoint with latency")
	const cadence = 5 * time.Second
	const prefix = "sensor.tesla_fleet_powerwall_"
	slugs := []string{"example_east_", "example_west_"}
	urls := make([]string, 0, len(slugs))
	var mu sync.Mutex
	reads := make(map[string][]time.Time)
	for index, name := range []string{"Example East", "Example West"} {
		slug := slugs[index]
		sim := powerwallsim.New(name)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/vitals" {
				sim.ServeHTTP(w, r)
				return
			}
			mu.Lock()
			reads[slug] = append(reads[slug], time.Now())
			cycle := len(reads[slug])
			mu.Unlock()
			response := httptest.NewRecorder()
			sim.ServeHTTP(response, r)
			var body map[string]map[string]any
			if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
				http.Error(w, "invalid simulated vitals", http.StatusInternalServerError)
				return
			}
			body["TESYNC----"]["ISLAND_VL1N_Main"] = 120 + cycle
			_ = json.NewEncoder(w).Encode(body)
		}))
		defer server.Close()
		urls = append(urls, server.URL)
	}
	type publication struct {
		state string
		count int
	}
	posts := make(map[string]publication)
	rest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		entity, ok := strings.CutPrefix(r.URL.Path, "/api/states/")
		if r.Method != http.MethodPost || !ok {
			http.NotFound(w, r)
			return
		}
		var payload struct {
			State string `json:"state"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, "invalid state", http.StatusBadRequest)
			return
		}
		time.Sleep(60 * time.Millisecond)
		mu.Lock()
		posts[entity] = publication{state: payload.State, count: posts[entity].count + 1}
		mu.Unlock()
		w.WriteHeader(http.StatusCreated)
	}))
	defer rest.Close()
	t.Setenv("TESLA_CLIENT_ID", "")
	t.Setenv("POWERWALL_PROXY_URLS", strings.Join(urls, ","))
	t.Setenv("POWERWALL_PROXY_POLL_SECONDS", "120")
	t.Setenv("POWERWALL_DETAIL_POLL_SECONDS", "5")
	manager := tesla.NewManager(context.Background(), testlogger.New(), false, nil, nil, 0, 0)
	manager.SetStatePublisher(ha.NewClient(rest.URL, "test-token", testlogger.New()))
	started := time.Now()
	require.NoError(t, manager.Start())
	defer manager.Stop()

	t.Log("THEN both sites sample on cadence and complete each publication batch before the next cycle")
	for cycle := 1; cycle <= 3; cycle++ {
		expectedCount := 51
		if cycle == 1 {
			expectedCount += 17
		}
		deadline := started.Add(time.Duration(cycle) * cadence)
		require.Eventually(t, func() bool {
			mu.Lock()
			defer mu.Unlock()
			for _, slug := range slugs {
				if posts[prefix+slug+"grid_voltage_l1"].state != strconv.Itoa(120+cycle)+".00" {
					return false
				}
				count := 0
				for entity, post := range posts {
					if strings.HasPrefix(entity, prefix+slug) && post.count >= cycle {
						count++
					}
				}
				if count != expectedCount {
					return false
				}
			}
			return true
		}, time.Until(deadline), 10*time.Millisecond, "publication cycle %d", cycle)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, slug := range slugs {
		for cycle := 1; cycle < 3; cycle++ {
			require.LessOrEqual(t, reads[slug][cycle].Sub(reads[slug][cycle-1]), cadence+500*time.Millisecond)
		}
	}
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
