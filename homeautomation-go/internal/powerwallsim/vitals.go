package powerwallsim

import (
	_ "embed"
	"encoding/json"
	"math"
	"time"
)

//go:embed testdata/vitals.json
var vitalsFixture []byte

func (s *Site) vitals(now time.Time, fault string) (map[string]map[string]any, error) {
	var devices map[string]map[string]any
	if err := json.Unmarshal(vitalsFixture, &devices); err != nil {
		return nil, err
	}
	devices["VITALS"]["timestamp"] = float64(now.UnixMilli()) / 1000
	strings := devices["PVAC--1707000-00-X--SIM0001"]
	for _, tag := range []string{"A", "B", "C"} {
		if s.Curve {
			current := strings["PVAC_PVCurrent_"+tag].(float64) * sunlight(now)
			voltage := strings["PVAC_PVMeasuredVoltage_"+tag].(float64)
			if current == 0 {
				voltage = 0
			}
			strings["PVAC_PVCurrent_"+tag] = current
			strings["PVAC_PVMeasuredVoltage_"+tag] = voltage
			strings["PVAC_PVMeasuredPower_"+tag] = current * voltage
		}
	}
	switch fault {
	case "grid_sag":
		switchDevice := devices["TESYNC----"]
		for _, key := range []string{"ISLAND_VL1N_Main", "ISLAND_VL2N_Main", "ISLAND_VL1N_Load", "ISLAND_VL2N_Load"} {
			switchDevice[key] = 95
		}
		meter := devices["TEMSA--1841000-00-X--SIM0002"]
		meter["METER_Z_VL1N"], meter["METER_Z_VL2N"] = 95, 95
		inverter := devices["TEPINV--1707000-00-X--SIM0001"]
		inverter["PINV_VSplit1"], inverter["PINV_VSplit2"], inverter["PINV_Vout"] = 95, 95, 190
	case "string_open":
		strings["PVAC_PVMeasuredVoltage_A"], strings["PVAC_PVCurrent_A"], strings["PVAC_PVMeasuredPower_A"] = 0, 0, 0
	}
	return devices, nil
}

func sunlight(now time.Time) float64 {
	hour := float64(now.Hour()) + float64(now.Minute())/60 + float64(now.Second())/3600
	return math.Max(0, math.Sin((hour-6)*math.Pi/12))
}
