package integration

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"homeautomation/internal/plugins/tesla"
	"homeautomation/internal/powerwallsim"
	"homeautomation/internal/testlogger"
	"homeautomation/pkg/ha"

	"github.com/stretchr/testify/require"
)

func TestScenario_PowerwallDetailMeasuresFaultsWithoutBlockingCore(t *testing.T) {
	t.Log("GIVEN two local systems producing solar power")
	east := powerwallsim.New("Example East")
	west := powerwallsim.New("Example West")
	var blocked atomic.Bool
	waiting := make(chan context.Context, 1)
	release := make(chan struct{})
	eastServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/vitals" && blocked.Load() {
			select {
			case waiting <- r.Context():
			default:
			}
			<-release
			return
		}
		east.ServeHTTP(w, r)
	}))
	defer eastServer.Close()
	defer close(release)
	westServer := httptest.NewServer(west)
	defer westServer.Close()
	t.Setenv("TESLA_CLIENT_ID", "")
	t.Setenv("POWERWALL_PROXY_URLS", eastServer.URL+","+westServer.URL)
	t.Setenv("POWERWALL_PROXY_POLL_SECONDS", "60")
	t.Setenv("POWERWALL_DETAIL_POLL_SECONDS", "5")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	manager := tesla.NewManager(ctx, testlogger.New(), false, nil, nil, 0, 0)
	publisher := &scenarioDetailPublisher{states: make(map[string]string), attrs: make(map[string]map[string]any)}
	manager.SetStatePublisher(publisher)
	require.NoError(t, manager.Start())
	defer manager.Stop()

	const eastPrefix = "example_east_"
	const westPrefix = "example_west_"
	require.Eventually(t, func() bool {
		return publisher.state(eastPrefix+"grid_voltage_l1") == "121.00" &&
			publisher.state(westPrefix+"string_a_power") == "1350" && publisher.state("grid_status") == "Active" &&
			publisher.state("solar_energy") == "38800.000" &&
			publisher.state(westPrefix+"pack_temperature_max") == "24.50" && publisher.state(westPrefix+"alerts") == "3"
	}, 3*time.Second, 10*time.Millisecond)
	publisher.mu.Lock()
	voltageAttrs := publisher.attrs[eastPrefix+"grid_voltage_l1"]
	publisher.mu.Unlock()
	require.Equal(t, "voltage", voltageAttrs["device_class"])
	require.Equal(t, "measurement", voltageAttrs["state_class"])
	require.NotContains(t, voltageAttrs, "last_reading")
	require.Equal(t, "", publisher.state(westPrefix+"string_f_power"))

	t.Log("WHEN voltage sags, THEN both legs fall while the grid remains connected")
	require.NoError(t, west.SetFault("grid_sag"))
	require.Eventually(t, func() bool {
		return publisher.state(westPrefix+"grid_voltage_l1") == "95.00" &&
			publisher.state(westPrefix+"home_voltage_l2") == "95.00"
	}, 6*time.Second, 10*time.Millisecond)
	require.Equal(t, "Active", publisher.state(westPrefix+"grid_status"))
	require.Equal(t, "121.00", publisher.state(eastPrefix+"grid_voltage_l1"))

	t.Log("WHEN one string opens and another proxy stalls, THEN only that string loses production")
	blocked.Store(true)
	require.NoError(t, west.SetFault("string_open"))
	var requestCtx context.Context
	select {
	case requestCtx = <-waiting:
	case <-time.After(6 * time.Second):
		t.Fatal("expected a blocked detail request")
	}
	previous := manager.GetShadowState().Outputs.Powerwall.LastUpdate
	pollDone := make(chan struct{})
	go func() {
		manager.PollPowerwall()
		close(pollDone)
	}()
	select {
	case <-pollDone:
	case <-requestCtx.Done():
		t.Fatal("detail request ended before core poll finished")
	case <-time.After(2 * time.Second):
		t.Fatal("core poll did not finish while detail request was blocked")
	}
	require.True(t, manager.GetShadowState().Outputs.Powerwall.LastUpdate.After(previous))
	require.NoError(t, requestCtx.Err(), "detail request must still be active after the core update")
	require.Eventually(t, func() bool {
		return publisher.state(westPrefix+"string_a_voltage") == "0.00" &&
			publisher.state(westPrefix+"string_a_current") == "0.00" &&
			publisher.state(westPrefix+"string_a_power") == "0"
	}, time.Second, 10*time.Millisecond)
	require.Equal(t, "1200", publisher.state(westPrefix+"string_b_power"))
	require.Equal(t, "23.6", publisher.state("charge"))
}

func TestScenario_PowerwallDetailDisabledExpiresRetainedFastReading(t *testing.T) {
	t.Log("GIVEN Home Assistant retains a fast reading from before fast polling was disabled")
	sim := powerwallsim.New("Example")
	var alertsChanged atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/vitals" && alertsChanged.Load() {
			_, _ = w.Write([]byte(`{"STSTSM--example":{"alerts":["ExampleAlert"]}}`))
			return
		}
		sim.ServeHTTP(w, r)
	}))
	defer server.Close()
	t.Setenv("TESLA_CLIENT_ID", "")
	t.Setenv("POWERWALL_PROXY_URLS", server.URL)
	t.Setenv("POWERWALL_PROXY_POLL_SECONDS", "10")
	t.Setenv("POWERWALL_DETAIL_POLL_SECONDS", "0")
	publisher := &scenarioDetailPublisher{
		states: map[string]string{"grid_voltage_l1": "123.00"},
		attrs:  make(map[string]map[string]any),
		writes: make(map[string][]string),
	}
	manager := tesla.NewManager(context.Background(), testlogger.New(), false, nil, nil, 0, 0)
	manager.SetStatePublisher(publisher)
	t.Log("WHEN the plugin starts with fast polling disabled")
	require.NoError(t, manager.Start())
	defer manager.Stop()
	require.Eventually(t, func() bool {
		return publisher.state("alerts") == "3"
	}, 3*time.Second, 10*time.Millisecond)
	require.Equal(t, "123.00", publisher.state("grid_voltage_l1"))

	t.Log("THEN the retained reading expires once and slow readings keep updating")
	require.Eventually(t, func() bool {
		return publisher.state("grid_voltage_l1") == "unavailable"
	}, 63*time.Second, 50*time.Millisecond)
	alertsChanged.Store(true)
	require.Eventually(t, func() bool {
		return publisher.state("alerts") == "1"
	}, 12*time.Second, 50*time.Millisecond)
	require.Equal(t, []string{"unavailable"}, publisher.history("grid_voltage_l1"))
}

func TestScenario_PowerwallDetailStaysFreshAtMaxInterval(t *testing.T) {
	t.Log("GIVEN a healthy proxy with a fast interval that is not a multiple of the core interval")
	sim := powerwallsim.New("Example")
	server := httptest.NewServer(sim)
	defer server.Close()
	t.Setenv("TESLA_CLIENT_ID", "")
	t.Setenv("POWERWALL_PROXY_URLS", server.URL)
	t.Setenv("POWERWALL_PROXY_POLL_SECONDS", "32")
	t.Setenv("POWERWALL_DETAIL_POLL_SECONDS", "39")
	publisher := &scenarioDetailPublisher{
		states: make(map[string]string),
		attrs:  make(map[string]map[string]any),
		writes: make(map[string][]string),
	}
	manager := tesla.NewManager(context.Background(), testlogger.New(), false, nil, nil, 0, 0)
	manager.SetStatePublisher(publisher)
	require.NoError(t, manager.Start())
	defer manager.Stop()
	require.Eventually(t, func() bool {
		return publisher.state("grid_voltage_l1") == "121.00"
	}, 3*time.Second, 10*time.Millisecond)

	t.Log("WHEN voltage changes, THEN the next fast reading arrives before the first one expires")
	require.NoError(t, sim.SetFault("grid_sag"))
	require.Eventually(t, func() bool {
		return publisher.state("grid_voltage_l1") == "95.00"
	}, 61*time.Second, 50*time.Millisecond)
	require.NotContains(t, publisher.history("grid_voltage_l1"), "unavailable")
}

type scenarioDetailPublisher struct {
	mu     sync.Mutex
	states map[string]string
	attrs  map[string]map[string]any
	writes map[string][]string
}

func (p *scenarioDetailPublisher) GetAllStates() ([]*ha.State, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var states []*ha.State
	for suffix, state := range p.states {
		states = append(states, &ha.State{EntityID: "sensor.tesla_fleet_powerwall_" + suffix, State: state})
	}
	return states, nil
}

func (p *scenarioDetailPublisher) PublishState(_ context.Context, id, state string, attrs map[string]any) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	suffix := id[len("sensor.tesla_fleet_powerwall_"):]
	p.states[suffix] = state
	p.attrs[suffix] = attrs
	if p.writes != nil {
		p.writes[suffix] = append(p.writes[suffix], state)
	}
	return nil
}

func (p *scenarioDetailPublisher) history(suffix string) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.writes[suffix]...)
}

func (p *scenarioDetailPublisher) state(suffix string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.states[suffix]
}
