package tesla

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
)

const proxyVitals = "/vitals"

type detailPhase uint8

const (
	detailFast detailPhase = iota
	detailSlowVitals
	detailSlowCore
)

type detailField struct {
	suffix, key, class, trim string
}

type detailSpec struct {
	phase detailPhase
	class string
}

type detailNumberFormat struct {
	unit     string
	decimals int
}

var detailFormats = map[string]detailNumberFormat{
	"voltage": {"V", 2}, "frequency": {"Hz", 3}, "current": {"A", 2}, "power": {"W", 0},
	"reactive_power": {"var", 0}, "temperature": {"°C", 2}, "energy": {"kWh", 3},
}

var vitalsFields = map[string][]detailField{
	"TESYNC": {
		{"grid_voltage_l1", "ISLAND_VL1N_Main", "voltage", ""},
		{"grid_voltage_l2", "ISLAND_VL2N_Main", "voltage", ""},
		{"home_voltage_l1", "ISLAND_VL1N_Load", "voltage", ""},
		{"home_voltage_l2", "ISLAND_VL2N_Load", "voltage", ""},
		{"grid_frequency", "ISLAND_FreqL1_Main", "frequency", ""},
		{"home_frequency", "ISLAND_FreqL1_Load", "frequency", ""},
		{"grid_state", "ISLAND_GridState", "", "ISLAND_GridState_"},
		{"grid_connection", "ISLAND_GridConnected", "", "ISLAND_GridConnected_"},
	},
	"TEMSA": {
		{"meter_voltage_l1", "METER_Z_VL1N", "voltage", ""},
		{"meter_voltage_l2", "METER_Z_VL2N", "voltage", ""},
		{"meter_current_l1", "METER_Z_CTA_I", "current", ""},
		{"meter_current_l2", "METER_Z_CTB_I", "current", ""},
		{"meter_real_power_l1", "METER_Z_CTA_InstRealPower", "power", ""},
		{"meter_real_power_l2", "METER_Z_CTB_InstRealPower", "power", ""},
		{"meter_reactive_power_l1", "METER_Z_CTA_InstReactivePower", "reactive_power", ""},
		{"meter_reactive_power_l2", "METER_Z_CTB_InstReactivePower", "reactive_power", ""},
	},
	"TEPINV": {
		{"inverter_voltage_l1", "PINV_VSplit1", "voltage", ""},
		{"inverter_voltage_l2", "PINV_VSplit2", "voltage", ""},
		{"inverter_voltage", "PINV_Vout", "voltage", ""},
		{"inverter_frequency", "PINV_Fout", "frequency", ""},
		{"inverter_state", "PINV_State", "", "AcMode_"},
		{"ambient_temperature", "PCH_AmbientTemp", "temperature", ""},
		{"heatsink_temperature", "PCH_heatsinkTemp", "temperature", ""},
	},
	"TEPOD": {
		{"pack_temperature_min", "HVP_PackTempMin", "temperature", ""},
		{"pack_temperature_max", "HVP_PackTempMax", "temperature", ""},
	},
}

var powerwallEnergySuffixes = []string{
	"grid_energy_imported", "grid_energy_exported", "solar_energy",
	"battery_energy_discharged", "battery_energy_charged", "home_energy",
}

var stringFields = map[string][]detailField{
	"PVAC": {
		{"voltage", "PVAC_PVMeasuredVoltage_", "voltage", ""},
		{"current", "PVAC_PVCurrent_", "current", ""},
		{"power", "PVAC_PVMeasuredPower_", "power", ""},
		{"state", "PVAC_PvState_", "", "Pv_"},
	},
	"PVS": {{"connected", "PVS_String", "", ""}},
}

var detailSpecs = func() map[string]detailSpec {
	specs := map[string]detailSpec{"grid_status": {detailSlowCore, ""}, "alerts": {detailSlowVitals, ""}}
	for _, suffix := range powerwallEnergySuffixes {
		specs[suffix] = detailSpec{detailSlowCore, "energy"}
	}
	for _, fields := range vitalsFields {
		for _, field := range fields {
			phase := detailFast
			if field.class == "temperature" {
				phase = detailSlowVitals
			}
			specs[field.suffix] = detailSpec{phase, field.class}
		}
	}
	for letter := 'a'; letter <= 'f'; letter++ {
		for _, fields := range stringFields {
			for _, field := range fields {
				specs["string_"+string(letter)+"_"+field.suffix] = detailSpec{detailFast, field.class}
			}
		}
	}
	return specs
}()

type detailValue struct {
	state  string
	number float64
	alerts []string
}

func numericDetail(suffix string, number float64) detailValue {
	return detailValue{state: formatReading(number, detailFormats[detailSpecs[suffix].class].decimals), number: number}
}

func jsonField[Value any](raw json.RawMessage) *Value {
	var value *Value
	if json.Unmarshal(raw, &value) != nil {
		return nil
	}
	return value
}

func (p *proxyPowerwall) vitals(ctx context.Context, siteID int64) (map[string]detailValue, error) {
	var devices map[string]map[string]json.RawMessage
	if err := p.get(ctx, siteID, proxyVitals, &devices); err != nil {
		return nil, err
	}
	return decodeVitals(devices)
}

func decodeVitals(devices map[string]map[string]json.RawMessage) (map[string]detailValue, error) {
	selected := make(map[string]map[string]json.RawMessage)
	seen := make(map[string]bool)
	var leader string
	var alerts []string
	var hasAlerts bool
	for key, fields := range devices {
		kind, identity, ok := strings.Cut(key, "--")
		if !ok {
			continue
		}
		switch kind {
		case "STSTSM", "TEMSA", "TESYNC":
			if seen[kind] {
				return nil, fmt.Errorf("read proxy /vitals: ambiguous device type %s", kind)
			}
			seen[kind] = true
			selected[kind] = fields
			if kind == "STSTSM" {
				leader = identity
			}
		}
		if names := jsonField[[]string](fields["alerts"]); names != nil {
			hasAlerts = true
			alerts = append(alerts, (*names)...)
		}
	}
	if len(selected) == 0 && !hasAlerts {
		return nil, fmt.Errorf("read proxy /vitals: missing devices")
	}
	if leader != "" {
		for _, kind := range []string{"PVAC", "PVS", "TEPINV", "TEPOD"} {
			selected[kind] = devices[kind+"--"+leader]
		}
	}
	values := make(map[string]detailValue)
	for kind, fields := range vitalsFields {
		for _, field := range fields {
			decodeDetailField(values, field, selected[kind][field.key])
		}
	}
	for letter := 'A'; letter <= 'F'; letter++ {
		tag := string(letter)
		state := jsonField[string](selected["PVAC"]["PVAC_PvState_"+tag])
		if state == nil || *state == "" || *state == "Unknown" {
			continue
		}
		for kind, fields := range stringFields {
			for _, field := range fields {
				key := field.key + tag
				if kind == "PVS" {
					key += "_Connected"
				}
				field.suffix = "string_" + strings.ToLower(tag) + "_" + field.suffix
				decodeDetailField(values, field, selected[kind][key])
			}
		}
	}
	if hasAlerts {
		slices.Sort(alerts)
		alerts = slices.Compact(alerts)
		values["alerts"] = detailValue{state: strconv.Itoa(len(alerts)), alerts: append([]string{}, alerts...)}
	}
	return values, nil
}

func decodeDetailField(values map[string]detailValue, field detailField, raw json.RawMessage) {
	switch {
	case field.class != "":
		if number := jsonField[float64](raw); number != nil {
			if field.class == "current" && strings.HasPrefix(field.suffix, "meter_") {
				*number = math.Abs(*number)
			}
			values[field.suffix] = numericDetail(field.suffix, *number)
		}
	case field.trim != "":
		if text := jsonField[string](raw); text != nil && *text != "" {
			values[field.suffix] = detailValue{state: strings.TrimPrefix(*text, field.trim)}
		}
	default:
		if connected := jsonField[bool](raw); connected != nil {
			values[field.suffix] = detailValue{state: strconv.FormatBool(*connected)}
		}
	}
}
