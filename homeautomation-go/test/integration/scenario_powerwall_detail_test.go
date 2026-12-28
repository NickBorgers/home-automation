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

	"github.com/stretchr/testify/require"
)

func TestScenario_PowerwallDetailMeasuresFaultsWithoutBlockingCore(t *testing.T) {
	t.Log("GIVEN two local systems producing solar power")
	east := powerwallsim.New("Example East")
	west := powerwallsim.New("Example West")
	var blocked atomic.Bool
	waiting := make(chan struct{}, 1)
	eastServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/vitals" && blocked.Load() {
			select {
			case waiting <- struct{}{}:
			default:
			}
			<-r.Context().Done()
			return
		}
		east.ServeHTTP(w, r)
	}))
	defer eastServer.Close()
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
	select {
	case <-waiting:
	case <-time.After(6 * time.Second):
		t.Fatal("expected a blocked detail request")
	}
	previous := manager.GetShadowState().Outputs.Powerwall.LastUpdate
	manager.PollPowerwall()
	require.True(t, manager.GetShadowState().Outputs.Powerwall.LastUpdate.After(previous))
	require.Eventually(t, func() bool {
		return publisher.state(westPrefix+"string_a_voltage") == "0.00" &&
			publisher.state(westPrefix+"string_a_current") == "0.00" &&
			publisher.state(westPrefix+"string_a_power") == "0"
	}, time.Second, 10*time.Millisecond)
	require.Equal(t, "1200", publisher.state(westPrefix+"string_b_power"))
	require.Equal(t, "23.6", publisher.state("charge"))
}

type scenarioDetailPublisher struct {
	mu     sync.Mutex
	states map[string]string
	attrs  map[string]map[string]any
}

func (p *scenarioDetailPublisher) PublishState(_ context.Context, id, state string, attrs map[string]any) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	suffix := id[len("sensor.tesla_fleet_powerwall_"):]
	p.states[suffix] = state
	p.attrs[suffix] = attrs
	return nil
}

func (p *scenarioDetailPublisher) state(suffix string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.states[suffix]
}
