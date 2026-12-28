// Package powerwallsim serves a local pypowerwall API for development and tests.
package powerwallsim

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"sync"
	"time"
)

//go:embed testdata/vitals.json
var vitalsFixture []byte

// Site serves one simulated Powerwall system. Set its configuration before serving.
type Site struct {
	Name       string
	Capacity   float64
	Charge     float64
	GridStatus string
	Curve      bool
	// Refuse closes the HTTP server so new connections are refused.
	Refuse func() error

	mu         sync.RWMutex
	fault      string
	faultSince time.Time
}

// New returns a simulated site with fixed readings.
func New(name string) *Site {
	return &Site{Name: name, Capacity: 27000, Charge: 23.586744639376217, GridStatus: "SystemGridConnected"}
}

// SetFault selects a failure mode, or restores normal responses with "clear".
func (s *Site) SetFault(fault string) error {
	switch fault {
	case "clear", "gateway_lost", "stale", "missing_value", "slow", "grid_sag", "string_open":
		s.mu.Lock()
		s.fault = fault
		s.faultSince = time.Now()
		s.mu.Unlock()
		return nil
	case "refused":
		if s.Refuse == nil {
			return fmt.Errorf("refused requires a server close function")
		}
		return s.Refuse()
	default:
		return fmt.Errorf("unknown fault %q", fault)
	}
}

// ServeHTTP serves the proxy API and the simulator's fault control.
func (s *Site) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/_sim/fault" && r.Method == http.MethodPost {
		var input struct {
			Fault string `json:"fault"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1024)
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			http.Error(w, "expected a JSON object with a fault field", http.StatusBadRequest)
			return
		}
		if input.Fault == "refused" && s.Refuse != nil {
			w.WriteHeader(http.StatusNoContent)
			_ = http.NewResponseController(w).Flush()
			_ = s.SetFault(input.Fault)
			return
		}
		if err := s.SetFault(input.Fault); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}

	s.mu.RLock()
	fault, since := s.fault, s.faultSince
	s.mu.RUnlock()
	if fault == "slow" {
		timer := time.NewTimer(15 * time.Second)
		defer timer.Stop()
		select {
		case <-r.Context().Done():
			return
		case <-timer.C:
		}
	}
	now := time.Now().In(time.FixedZone("MST", -7*60*60))
	if fault == "stale" {
		now = now.Add(-45 * time.Minute)
	}
	solar := 2548.0
	if s.Curve {
		hour := float64(now.Hour()) + float64(now.Minute())/60 + float64(now.Second())/3600
		solar = 3700 * math.Max(0, math.Sin((hour-6)*math.Pi/12))
	}

	var value any
	if r.Method == http.MethodGet {
		switch r.URL.Path {
		case "/aggregates":
			grid, load := 10.0, 873.25
			if fault == "string_open" {
				solar *= 5.0 / 6
			}
			battery := load - grid - solar
			stamp := now.Format(time.RFC3339)
			value = map[string]meter{
				"site":    {stamp, grid, 6100000, 14200000, 250.5, 1, 60, "Simulated data"},
				"battery": {stamp, battery, 7900000, 8050000, 250.8, 1, 60, "Simulated data"},
				"load":    {stamp, load, 0, 27300000, 250.5, 1, 60, "Simulated data"},
				"solar":   {stamp, solar, 19400000, 0, 250.5, 1, 60, "Simulated data"},
			}
		case "/vitals":
			value = simulatedVitals(solar, fault, s.GridStatus)
		case "/api/system_status/soe":
			charge := s.Charge
			if s.Curve {
				hour := float64(now.Hour()) + float64(now.Minute())/60
				charge = 52.5 - 47.5*math.Cos((hour-6)*math.Pi/12)
			}
			value = map[string]any{"percentage": charge}
			if fault == "missing_value" {
				value = map[string]any{"percentage": nil}
			}
		case "/soe":
			value = 7400.0 / 27000 * 100
		case "/api/system_status":
			value = map[string]any{
				"nominal_full_pack_energy": s.Capacity, "nominal_energy_remaining": 7400,
				"system_island_state": s.GridStatus, "available_blocks": 2,
				"battery_blocks": []map[string]string{{"serial_number": "SIMULATED"}},
			}
		case "/api/system_status/grid_status":
			value = map[string]any{"grid_status": s.GridStatus, "grid_services_active": nil}
		case "/api/site_info/site_name":
			value = map[string]any{"site_name": s.Name, "timezone": "America/Denver"}
		case "/health":
			age := 0.0
			if fault == "gateway_lost" {
				age = time.Since(since).Seconds()
			}
			value = map[string]any{
				"pypowerwall": "0.28.4 Proxy t122", "mode": "Local (v1r)",
				"transports": map[string]any{
					"v1r_lan": map[string]any{
						"active": true, "status": "ok", "failed_over": false, "last_success_age_seconds": age,
					},
				},
				"connection_health": map[string]any{"is_degraded": false, "consecutive_failures": 0},
			}
		}
	}
	if value == nil {
		_, _ = fmt.Fprint(w, "Not Found")
		return
	}
	if fault == "gateway_lost" {
		switch r.URL.Path {
		case "/api/site_info/site_name":
			value = map[string]any{"site_name": nil, "timezone": nil}
		case "/health":
		default:
			value = nil
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}

func simulatedVitals(solar float64, fault, grid string) map[string]map[string]any {
	var vitals map[string]map[string]any
	if err := json.Unmarshal(vitalsFixture, &vitals); err != nil {
		return nil
	}
	stringsDevice := vitals["PVAC--1707000-11-L--SIM0001"]
	for _, letter := range "ABCDEF" {
		key := string(letter)
		power, voltage, current := solar/6, 0.0, 0.0
		if fault == "string_open" && letter == 'A' {
			power = 0
		}
		if power > 0 {
			voltage = 320 + power/30
			current = power / voltage
		}
		stringsDevice["PVAC_PVMeasuredVoltage_"+key] = voltage
		stringsDevice["PVAC_PVCurrent_"+key] = current
		stringsDevice["PVAC_PVMeasuredPower_"+key] = power
	}
	syncDevice := vitals["TESYNC----"]
	if grid != "SystemGridConnected" {
		syncDevice["ISLAND_GridConnected"] = "ISLAND_GridConnected_Disconnected"
		syncDevice["ISLAND_GridState"] = "ISLAND_GridState_Grid_Not_Compliant"
		vitals["STSTSM--1707000-11-L--SIM0001"]["alerts"] = []string{}
	}
	if fault == "grid_sag" {
		syncDevice["ISLAND_VL1N_Main"], syncDevice["ISLAND_VL2N_Main"] = 95, 94
		syncDevice["ISLAND_VL1N_Load"], syncDevice["ISLAND_VL2N_Load"] = 95, 94
		meter := vitals["TEMSA--1841000-01-C--SIM0002"]
		meter["METER_Z_VL1N"], meter["METER_Z_VL2N"] = 95, 94
		inverter := vitals["TEPINV--1707000-11-L--SIM0001"]
		inverter["PINV_VSplit1"], inverter["PINV_VSplit2"], inverter["PINV_Vout"] = 95, 94, 189
	}
	return vitals
}

type meter struct {
	Timestamp  string  `json:"last_communication_time"`
	Power      float64 `json:"instant_power"`
	Exported   float64 `json:"energy_exported"`
	Imported   float64 `json:"energy_imported"`
	Voltage    float64 `json:"instant_average_voltage"`
	Meters     int     `json:"num_meters_aggregated"`
	Frequency  float64 `json:"frequency"`
	Disclaimer string  `json:"disclaimer"`
}
