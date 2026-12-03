package christmas

import (
	"context"
	"testing"

	"homeautomation/internal/ha"

	"go.uber.org/zap"
)

// isHolidayLabelTurnOff reports whether call is light.turn_off targeting the holiday_light label.
func isHolidayLabelTurnOff(call ha.ServiceCall) bool {
	return call.Domain == "light" && call.Service == "turn_off" && call.Target != nil &&
		len(call.Target.LabelID) == 1 && call.Target.LabelID[0] == HolidayLightLabelID
}

func startManager(t *testing.T, initial string, readOnly bool) (*ha.MockClient, *Manager) {
	t.Helper()
	mockHA := ha.NewMockClient()
	mockHA.SetState("input_boolean.christmas", initial, nil)
	mockHA.Connect()
	manager := NewManager(context.Background(), mockHA, zap.NewNop(), readOnly, nil)
	if err := manager.Start(); err != nil {
		t.Fatalf("Failed to start christmas manager: %v", err)
	}
	t.Cleanup(manager.Stop)
	return mockHA, manager
}

// TestChristmasManager_ModeChanges checks the plugin's only action: turning every holiday light
// off when the mode turns off. Turning the mode on is the lighting plugin's job, and the plugin
// never writes input_boolean.christmas.
func TestChristmasManager_ModeChanges(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name         string
		from, to     string
		readOnly     bool
		wantTurnOffs int
	}{
		{name: "mode on makes no call", from: "off", to: "on"},
		{name: "mode off turns holiday lights off", from: "on", to: "off", wantTurnOffs: 1},
		{name: "read-only mode off makes no call", from: "on", to: "off", readOnly: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			mockHA, _ := startManager(t, tt.from, tt.readOnly)
			snapshot := mockHA.ServiceCallCount()

			mockHA.SimulateStateChange("input_boolean.christmas", tt.to)

			calls := mockHA.GetServiceCallsSince(snapshot)
			turnOffs := 0
			for _, call := range calls {
				if isHolidayLabelTurnOff(call) {
					turnOffs++
				}
			}
			if turnOffs != tt.wantTurnOffs || len(calls) != tt.wantTurnOffs {
				t.Errorf("want %d holiday label turn-off(s) and no other calls, got %+v", tt.wantTurnOffs, calls)
			}
		})
	}
}

// TestChristmasManager_ShadowState checks that the turn-off is recorded in shadow state.
func TestChristmasManager_ShadowState(t *testing.T) {
	t.Parallel()
	mockHA, manager := startManager(t, "on", false)
	if got := manager.GetShadowState().Outputs.LastActionType; got != "" {
		t.Errorf("Expected no action before the mode changes, got %q", got)
	}

	mockHA.SimulateStateChange("input_boolean.christmas", "off")

	out := manager.GetShadowState().Outputs
	if out.LastActionType != "turn_off_holiday_lights" {
		t.Errorf("Expected LastActionType turn_off_holiday_lights, got %q", out.LastActionType)
	}
	if out.LastActionTime.IsZero() || out.LastActionReason == "" {
		t.Errorf("Expected LastActionTime and LastActionReason to be set, got %+v", out)
	}
}

// TestChristmasManager_Reset checks that a reset turns holiday lights off only while the mode is off.
func TestChristmasManager_Reset(t *testing.T) {
	t.Parallel()
	tests := []struct {
		mode         string
		wantTurnOffs int
	}{
		{mode: "on", wantTurnOffs: 0},
		{mode: "off", wantTurnOffs: 1},
	}
	for _, tt := range tests {
		t.Run("mode "+tt.mode, func(t *testing.T) {
			t.Parallel()
			mockHA, manager := startManager(t, tt.mode, false)
			snapshot := mockHA.ServiceCallCount()

			if err := manager.Reset(); err != nil {
				t.Fatalf("Reset failed: %v", err)
			}

			calls := mockHA.GetServiceCallsSince(snapshot)
			if len(calls) != tt.wantTurnOffs || (tt.wantTurnOffs == 1 && !isHolidayLabelTurnOff(calls[0])) {
				t.Errorf("want %d holiday label turn-off(s) and no other calls, got %+v", tt.wantTurnOffs, calls)
			}
		})
	}
}
