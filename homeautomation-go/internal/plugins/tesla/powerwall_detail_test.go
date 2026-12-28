package tesla

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"homeautomation/internal/powerwallsim"
	"homeautomation/internal/testlogger"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPowerwallVitalsFields(t *testing.T) {
	body, err := os.ReadFile("../../powerwallsim/testdata/vitals.json")
	require.NoError(t, err)
	var devices map[string]map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(body, &devices))
	values, err := decodeVitals(devices)
	require.NoError(t, err)
	for suffix, expected := range map[string]string{
		"grid_voltage_l1": "121.00", "grid_voltage_l2": "120.50", "home_voltage_l1": "121.00", "home_voltage_l2": "120.50",
		"grid_frequency": "60.010", "home_frequency": "60.010", "meter_voltage_l1": "121.02", "meter_voltage_l2": "120.51",
		"meter_current_l1": "5.26", "meter_current_l2": "4.75", "meter_real_power_l1": "600", "meter_real_power_l2": "-500",
		"meter_reactive_power_l1": "-25", "meter_reactive_power_l2": "-250", "inverter_voltage_l1": "121.20",
		"inverter_voltage_l2": "120.40", "inverter_voltage": "241.60", "inverter_frequency": "60.013",
		"grid_state": "Grid_Compliant", "grid_connection": "Connected", "inverter_state": "GridFollowing",
		"ambient_temperature": "25.50", "heatsink_temperature": "35.25", "pack_temperature_min": "22.50",
		"pack_temperature_max": "24.50", "alerts": "3", "string_b_state": "Active_Parallel", "string_e_connected": "false",
		"string_e_state": "Standby", "string_d_power": "0", "string_d_connected": "true",
	} {
		assert.Equal(t, expected, values[suffix].state, suffix)
	}
	assert.Equal(t, []string{"ExampleAlertA", "ExampleAlertB", "SystemConnectedToGrid"}, values["alerts"].alerts)
	for _, suffix := range []string{"voltage", "current", "power", "state", "connected"} {
		assert.NotContains(t, values, "string_f_"+suffix)
	}
	devices["PVAC--1707000-00-X--SIM0001"]["PVAC_PVMeasuredVoltage_A"] = json.RawMessage("null")
	devices["PVAC--1707000-00-X--SIM0001"]["PVAC_PvState_B"] = json.RawMessage("null")
	values, err = decodeVitals(devices)
	require.NoError(t, err)
	assert.NotContains(t, values, "string_a_voltage")
	assert.NotContains(t, values, "string_b_power")
	assert.Equal(t, "4.50", values["string_a_current"].state)
	for _, key := range []string{"TEMSA--SIM--SIM0009", "TESYNC--SIM--SIM0009"} {
		devices[key] = map[string]json.RawMessage{}
		_, err = decodeVitals(devices)
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "SIM0009")
		delete(devices, key)
	}
}

func TestPowerwallVitalsRejectsEmptyReplies(t *testing.T) {
	for _, body := range []string{"null", "{}", "Not Found"} {
		t.Run(body, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(body))
			}))
			defer server.Close()
			t.Setenv("POWERWALL_PROXY_URLS", server.URL)
			proxy, err := proxyPowerwallFromEnv()
			require.NoError(t, err)
			_, err = proxy.vitals(context.Background(), 1)
			require.Error(t, err)
		})
	}
}

func TestPowerwallEnergyCountersRequireGatewayDisclaimer(t *testing.T) {
	for _, fixture := range []string{"aggregates", "aggregates_no_energy"} {
		t.Run(fixture, func(t *testing.T) {
			body, err := os.ReadFile("../../powerwallsim/testdata/" + fixture + ".json")
			require.NoError(t, err)
			sim := powerwallsim.New("Example")
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == proxyAggregates {
					_, _ = w.Write(body)
					return
				}
				sim.ServeHTTP(w, r)
			}))
			defer server.Close()
			t.Setenv("POWERWALL_PROXY_URLS", server.URL)
			proxy, err := proxyPowerwallFromEnv()
			require.NoError(t, err)
			now := time.Date(2026, time.December, 21, 18, 42, 0, 0, time.UTC)
			values := make(map[string]detailValue)
			status, err := proxy.liveStatus(context.Background(), 1, values, now)
			require.NoError(t, err)
			assert.Equal(t, 2548.0, status.SolarPower)
			assert.Equal(t, "Active", values["grid_status"].state)
			if fixture == "aggregates_no_energy" {
				assert.Len(t, values, 1)
				return
			}
			for suffix, expected := range map[string]string{
				"grid_energy_imported": "14200.000", "grid_energy_exported": "6100.000", "solar_energy": "19400.000",
				"battery_energy_discharged": "7900.000", "battery_energy_charged": "8050.000", "home_energy": "27300.000",
			} {
				assert.Equal(t, expected, values[suffix].state, suffix)
			}
			total := sumLocalDetail([]localPowerwallReading{{detail: values}, {detail: map[string]detailValue{
				"grid_status": {state: "Inactive"}, "solar_energy": numericDetail("solar_energy", 23),
			}}})
			assert.Len(t, total, 2)
			assert.Equal(t, "19423.000", total["solar_energy"].state)
			assert.Equal(t, "Inactive", total["grid_status"].state)
		})
	}
}

func TestPowerwallDetailRejectsIntervalBeyondFreshnessWindow(t *testing.T) {
	t.Setenv("POWERWALL_PROXY_URLS", "http://example.invalid")
	t.Setenv("POWERWALL_DETAIL_POLL_SECONDS", "90")
	_, err := proxyPowerwallFromEnv()
	require.ErrorContains(t, err, "POWERWALL_DETAIL_POLL_SECONDS")
}

func TestPowerwallDetailExpiresOnlyMissingValuesAndKeepsSmallEnergyDrop(t *testing.T) {
	t.Setenv("POWERWALL_PROXY_URLS", "http://example.invalid")
	t.Setenv("TESLA_CLIENT_ID", "")
	ctx := context.Background()
	manager := NewManager(ctx, testlogger.New(), false, nil, nil, 0, 0)
	clock := &fakeClock{t: time.Now()}
	manager.now = clock.now
	publisher := newFakeHomeAssistant()
	manager.SetStatePublisher(publisher)
	entries := make(map[string]detailEntry)
	manager.applyDetail(ctx, entries, detailSample{1, detailFast, clock.now(), map[string]detailValue{
		"grid_voltage_l1": numericDetail("grid_voltage_l1", 121),
		"grid_voltage_l2": numericDetail("grid_voltage_l2", 120.5),
	}})
	clock.advance(50 * time.Second)
	manager.applyDetail(ctx, entries, detailSample{1, detailFast, clock.now(), map[string]detailValue{
		"grid_voltage_l2": numericDetail("grid_voltage_l2", 0),
	}})
	clock.advance(10 * time.Second)
	manager.expireDetail(ctx, entries)
	assert.Equal(t, "unavailable", publisher.states[powerwallEntityPrefix+"grid_voltage_l1"].state)
	assert.Equal(t, "0.00", publisher.states[powerwallEntityPrefix+"grid_voltage_l2"].state)
	writes := publisher.writes
	manager.expireDetail(ctx, entries)
	assert.Equal(t, writes, publisher.writes)
	for _, number := range []float64{12, 11.5, 11} {
		manager.applyDetail(ctx, entries, detailSample{0, detailSlowCore, clock.now(), map[string]detailValue{
			"home_energy": numericDetail("home_energy", number),
		}})
		reading := publisher.states[powerwallEntityPrefix+"home_energy"]
		expected := "12.000"
		if number == 11 {
			expected = "11.000"
		}
		assert.Equal(t, expected, reading.state)
		assert.Equal(t, "total_increasing", reading.attributes["state_class"])
	}
	manager.readOnly = true
	writes = publisher.writes
	manager.applyDetail(ctx, entries, detailSample{1, detailSlowCore, clock.now(), map[string]detailValue{
		"grid_status": {state: "Active"},
	}})
	assert.Equal(t, writes, publisher.writes)
}
