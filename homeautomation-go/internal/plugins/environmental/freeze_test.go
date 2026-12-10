package environmental

import (
	"math"
	"testing"

	"homeautomation/internal/ha"
)

func TestParseTemperatureF(t *testing.T) {
	tests := []struct {
		state, unit string
		want        float64
		wantErr     bool
	}{
		{"32.5", "°F", 32.5, false},
		{"0", "°C", 32, false},
		{"1", "°C", 33.8, false},
		{"40", "", 40, false},
		{"unavailable", "°F", 0, true},
		{"", "°F", 0, true},
	}
	for _, tt := range tests {
		s := &ha.State{State: tt.state, Attributes: map[string]interface{}{"unit_of_measurement": tt.unit}}
		got, err := parseTemperatureF(s)
		if tt.wantErr {
			if err == nil {
				t.Errorf("parseTemperatureF(%q) = %v, want error", tt.state, got)
			}
			continue
		}
		if err != nil || math.Abs(got-tt.want) > 0.001 {
			t.Errorf("parseTemperatureF(%q %s) = %v, %v; want %v", tt.state, tt.unit, got, err, tt.want)
		}
	}
}

func TestFreezeLocation(t *testing.T) {
	tests := []struct{ device, friendly, entity, want string }{
		{"Pump Room Temperature", "Pump Room Temperature Air temperature", "sensor.x", "Pump Room"},
		{"Shed Temperature and Humidity", "", "sensor.x", "Shed"},
		{"Crawlspace Sensor", "", "sensor.x", "Crawlspace"},
		{"", "Cellar Temperature Air temperature", "sensor.x", "Cellar"},
		{"", "", "sensor.x", "sensor.x"},
		{"Temperature", "", "sensor.x", "Temperature"},
	}
	for _, tt := range tests {
		if got := freezeLocation(tt.device, tt.friendly, tt.entity); got != tt.want {
			t.Errorf("freezeLocation(%q, %q) = %q, want %q", tt.device, tt.friendly, got, tt.want)
		}
	}
}

func TestFreezeTransition(t *testing.T) {
	m := &Manager{}
	s := &FreezeWatchSensor{}
	steps := []struct {
		value float64
		want  freezeAction
	}{
		{40, freezeActionNone},
		{33, freezeActionNone},
		{32.9, freezeActionAlert},
		{30, freezeActionNone},
		{35.9, freezeActionNone},
		{36, freezeActionRecover},
		{34, freezeActionNone},
		{32, freezeActionAlert},
	}
	for i, step := range steps {
		s.ValueF = step.value
		if got := m.freezeTransitionLocked(s); got != step.want {
			t.Errorf("step %d (%.1f°F): got action %d, want %d", i, step.value, got, step.want)
		}
	}
}
