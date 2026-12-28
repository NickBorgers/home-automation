package tesla

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

const proxyVitals = "/vitals"

type detailSensor struct {
	unit, class string
	decimals    int
}

type vitalsField struct {
	suffix, device, key, trim string
	slow                      bool
}

var detailSensors, vitalsFields = powerwallDetailFields()

func powerwallDetailFields() (map[string]detailSensor, []vitalsField) {
	voltage := detailSensor{"V", "voltage", 2}
	frequency := detailSensor{"Hz", "frequency", 3}
	current := detailSensor{"A", "current", 2}
	power := detailSensor{"W", "power", 0}
	reactive := detailSensor{"var", "reactive_power", 0}
	temperature := detailSensor{"°C", "temperature", 2}
	energy := detailSensor{"kWh", "energy", 3}
	text := detailSensor{}
	sensors := map[string]detailSensor{"grid_status": text, "alerts": text}
	for _, suffix := range energySuffixes {
		sensors[suffix] = energy
	}
	var fields []vitalsField
	add := func(suffix, device, key string, sensor detailSensor, trim string) {
		sensors[suffix] = sensor
		fields = append(fields, vitalsField{suffix, device, key, trim, sensor.class == "temperature"})
	}
	add("grid_voltage_l1", "TESYNC", "ISLAND_VL1N_Main", voltage, "")
	add("grid_voltage_l2", "TESYNC", "ISLAND_VL2N_Main", voltage, "")
	add("home_voltage_l1", "TESYNC", "ISLAND_VL1N_Load", voltage, "")
	add("home_voltage_l2", "TESYNC", "ISLAND_VL2N_Load", voltage, "")
	add("grid_frequency", "TESYNC", "ISLAND_FreqL1_Main", frequency, "")
	add("home_frequency", "TESYNC", "ISLAND_FreqL1_Load", frequency, "")
	add("grid_state", "TESYNC", "ISLAND_GridState", text, "ISLAND_GridState_")
	add("grid_connection", "TESYNC", "ISLAND_GridConnected", text, "ISLAND_GridConnected_")
	add("meter_voltage_l1", "TEMSA", "METER_Z_VL1N", voltage, "")
	add("meter_voltage_l2", "TEMSA", "METER_Z_VL2N", voltage, "")
	add("meter_current_l1", "TEMSA", "METER_Z_CTA_I", current, "")
	add("meter_current_l2", "TEMSA", "METER_Z_CTB_I", current, "")
	add("meter_real_power_l1", "TEMSA", "METER_Z_CTA_InstRealPower", power, "")
	add("meter_real_power_l2", "TEMSA", "METER_Z_CTB_InstRealPower", power, "")
	add("meter_reactive_power_l1", "TEMSA", "METER_Z_CTA_InstReactivePower", reactive, "")
	add("meter_reactive_power_l2", "TEMSA", "METER_Z_CTB_InstReactivePower", reactive, "")
	add("inverter_voltage_l1", "TEPINV", "PINV_VSplit1", voltage, "")
	add("inverter_voltage_l2", "TEPINV", "PINV_VSplit2", voltage, "")
	add("inverter_voltage", "TEPINV", "PINV_Vout", voltage, "")
	add("inverter_frequency", "TEPINV", "PINV_Fout", frequency, "")
	add("inverter_state", "TEPINV", "PINV_State", text, "AcMode_")
	add("ambient_temperature", "TEPINV", "PCH_AmbientTemp", temperature, "")
	add("heatsink_temperature", "TEPINV", "PCH_heatsinkTemp", temperature, "")
	add("pack_temperature_min", "TEPOD", "HVP_PackTempMin", temperature, "")
	add("pack_temperature_max", "TEPOD", "HVP_PackTempMax", temperature, "")
	for _, letter := range "ABCDEF" {
		key := string(letter)
		prefix := "string_" + strings.ToLower(key) + "_"
		add(prefix+"voltage", "PVAC", "PVAC_PVMeasuredVoltage_"+key, voltage, "")
		add(prefix+"current", "PVAC", "PVAC_PVCurrent_"+key, current, "")
		add(prefix+"power", "PVAC", "PVAC_PVMeasuredPower_"+key, power, "")
		add(prefix+"state", "PVAC", "PVAC_PvState_"+key, text, "Pv_")
		add(prefix+"connected", "PVS", "PVS_String"+key+"_Connected", text, "")
	}
	return sensors, fields
}

type detailValue struct {
	state  string
	alerts []string
}

type detailValues map[string]detailValue

func (p *proxyPowerwall) vitals(ctx context.Context, id int64, fast, slow bool) (detailValues, error) {
	var body map[string]json.RawMessage
	if err := p.get(ctx, id, proxyVitals, &body); err != nil || len(body) == 0 {
		return nil, fmt.Errorf("no usable /vitals response")
	}
	devices := make(map[string]map[string]map[string]json.RawMessage)
	for key, raw := range body {
		device, identity, found := strings.Cut(key, "--")
		if !found {
			continue
		}
		if devices[device] == nil {
			devices[device] = make(map[string]map[string]json.RawMessage)
		}
		var fields map[string]json.RawMessage
		_ = json.Unmarshal(raw, &fields)
		devices[device][identity] = fields
	}
	var leader string
	if len(devices["STSTSM"]) == 1 {
		for identity := range devices["STSTSM"] {
			leader = identity
		}
	}
	selected := make(map[string]map[string]json.RawMessage)
	alerts := make(map[string]bool)
	validDevice := false
	for device, entries := range devices {
		for identity, fields := range entries {
			if len(entries) == 1 || (leader != "" && identity == leader) {
				selected[device] = fields
			}
			if len(fields) > 0 {
				validDevice = true
			}
			if slow {
				var names []string
				if json.Unmarshal(fields["alerts"], &names) == nil {
					for _, name := range names {
						if name != "" {
							alerts[name] = true
						}
					}
				}
			}
		}
	}
	if !validDevice {
		return nil, fmt.Errorf("no usable /vitals devices")
	}
	values := make(detailValues)
	for _, field := range vitalsFields {
		raw := selected[field.device][field.key]
		wanted := (field.slow && slow) || (!field.slow && fast) || (slow && isPowerwallVoltageContext(field.suffix))
		if len(raw) == 0 || !wanted {
			continue
		}
		sensor := detailSensors[field.suffix]
		if sensor.class != "" {
			var number *float64
			if json.Unmarshal(raw, &number) == nil && number != nil {
				state := formatReading(*number, sensor.decimals)
				if *number == 0 && field.device == "PVAC" {
					state = "0"
				}
				values[field.suffix] = detailValue{state: state}
			}
		} else if strings.HasSuffix(field.suffix, "_connected") {
			var connected *bool
			if json.Unmarshal(raw, &connected) == nil && connected != nil {
				values[field.suffix] = detailValue{state: strconv.FormatBool(*connected)}
			}
		} else {
			var text string
			if json.Unmarshal(raw, &text) == nil {
				if state := strings.TrimPrefix(text, field.trim); state != "" {
					values[field.suffix] = detailValue{state: state}
				}
			}
		}
	}
	if slow {
		names := make([]string, 0, len(alerts))
		for name := range alerts {
			names = append(names, name)
		}
		slices.Sort(names)
		values["alerts"] = detailValue{state: strconv.Itoa(len(names)), alerts: names}
	}
	return values, nil
}

func isPowerwallVoltageContext(suffix string) bool {
	switch suffix {
	case "grid_voltage_l1", "grid_voltage_l2", "home_voltage_l1", "home_voltage_l2":
		return true
	default:
		return false
	}
}
