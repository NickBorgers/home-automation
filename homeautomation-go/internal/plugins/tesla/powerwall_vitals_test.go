package tesla

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"homeautomation/internal/powerwallsim"
	"homeautomation/internal/testlogger"
	"homeautomation/pkg/ha"

	"github.com/stretchr/testify/require"
)

func TestPowerwallVitalsSelectsLeaderAndPreservesZero(t *testing.T) {
	const body = `{
		"STSTSM--EXAMPLE--SIM0001":{"alerts":["Zulu","Alpha"]},
		"TEPINV--EXAMPLE--SIM0001":{"PINV_VSplit1":125.94,"PINV_VSplit2":null,"PCH_AmbientTemp":40},
		"TEPINV--EXAMPLE--SIM0002":{"PINV_VSplit1":999,"PINV_VSplit2":999,"alerts":["Alpha"]},
		"PVAC--EXAMPLE--SIM0001":{"PVAC_PVMeasuredPower_A":0,"PVAC_PvState_A":"Pv_Active_Parallel"},
		"PVS--EXAMPLE--SIM0001":{"PVS_StringA_Connected":false},
		"VITALS":{"timestamp":1}
	}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	defer server.Close()
	t.Setenv("POWERWALL_PROXY_URLS", server.URL)
	proxy, err := proxyPowerwallFromEnv(testlogger.New())
	require.NoError(t, err)
	values, err := proxy.vitals(context.Background(), 1, true, true)
	require.NoError(t, err)
	require.Equal(t, detailValues{
		"inverter_voltage_l1": {state: "125.94"},
		"ambient_temperature": {state: "40.00"},
		"string_a_power":      {state: "0"}, "string_a_state": {state: "Active_Parallel"},
		"string_a_connected": {state: "false"},
		"alerts":             {state: "2", alerts: []string{"Alpha", "Zulu"}},
	}, values)
}

func TestPowerwallVitalsRejectsEmptyResponses(t *testing.T) {
	for _, body := range []string{"null", "{}", "Not Found", `{"VITALS":{"timestamp":1}}`} {
		t.Run(body, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(body))
			}))
			defer server.Close()
			t.Setenv("POWERWALL_PROXY_URLS", server.URL)
			proxy, err := proxyPowerwallFromEnv(testlogger.New())
			require.NoError(t, err)
			_, err = proxy.vitals(context.Background(), 1, true, true)
			require.Error(t, err)
		})
	}
}

func TestPowerwallDetailStalenessIsPerEntityAndOnlyPublishedOnce(t *testing.T) {
	var missing atomic.Bool
	var offset atomic.Int64
	const prefix = powerwallEntityPrefix
	const voltage = prefix + "grid_voltage_l1"
	const retained = prefix + "old_site_string_a_voltage"
	const core = prefix + "old_site_solar_power"
	const otherLeg = prefix + "grid_voltage_l2"
	const good = `{"TESYNC----":{"ISLAND_VL1N_Main":126,"ISLAND_VL2N_Main":124.5}}`
	const partial = `{"TESYNC----":{"ISLAND_VL1N_Main":null,"ISLAND_VL2N_Main":124.5}}`
	sim := powerwallsim.New("Example")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/vitals" {
			sim.ServeHTTP(w, r)
			return
		}
		body := good
		if missing.Load() {
			body = partial
		}
		_, _ = w.Write([]byte(body))
	}))
	defer server.Close()
	t.Setenv("TESLA_CLIENT_ID", "")
	t.Setenv("POWERWALL_PROXY_URLS", server.URL)
	manager := NewManager(context.Background(), testlogger.New(), false, nil, nil, 0, 0)
	manager.now = func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }
	manager.proxyPowerwall.detailInterval = 25 * time.Millisecond
	publisher := detailTestPublisher{
		updates:  make(chan ha.State, 4096),
		retained: []*ha.State{{EntityID: retained, State: "5"}, {EntityID: core, State: "10"}},
	}
	manager.SetStatePublisher(publisher)
	stop := make(chan struct{})
	defer close(stop)
	go manager.powerwallDetailLoop(stop)

	await := func(id, value string) {
		t.Helper()
		timer := time.NewTimer(2500 * time.Millisecond)
		defer timer.Stop()
		for {
			select {
			case event := <-publisher.updates:
				if event.EntityID == id && event.State == value {
					return
				}
			case <-timer.C:
				t.Fatalf("did not see %s become %s", id, value)
			}
		}
	}
	await(voltage, "126.00")
	missing.Store(true)
	offset.Store(int64(time.Minute))
	unavailable := make(map[string]int)
	timer := time.NewTimer(2200 * time.Millisecond)
	defer timer.Stop()
observe:
	for {
		select {
		case event := <-publisher.updates:
			if event.State == "unavailable" {
				unavailable[event.EntityID]++
			}
		case <-timer.C:
			break observe
		}
	}
	require.Equal(t, 1, unavailable[voltage])
	require.Equal(t, 1, unavailable[retained])
	require.Zero(t, unavailable[core])
	require.Zero(t, unavailable[otherLeg])
	missing.Store(false)
	await(voltage, "126.00")
}

type detailTestPublisher struct {
	updates  chan ha.State
	retained []*ha.State
}

func (p detailTestPublisher) PublishState(ctx context.Context, id, value string, attrs map[string]any) error {
	select {
	case p.updates <- ha.State{EntityID: id, State: value, Attributes: attrs}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p detailTestPublisher) GetAllStates() ([]*ha.State, error) { return p.retained, nil }
