package loadshedding

import (
	"context"
	"testing"
	"time"

	"homeautomation/internal/shadowstate"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPacedHeatTarget(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		goal       float64
		written    float64
		hasWritten bool
		room       float64
		force      bool
		want       float64
	}{
		{name: "first step is one step above a cold room", goal: 70, room: 64, want: 65},
		{name: "first step rounds toward the room", goal: 70, room: 64.6, want: 65},
		{name: "first step is the goal when the room is near it", goal: 70, room: 69.5, want: 70},
		{name: "first step is the goal when the room is above it", goal: 70, room: 73, want: 70},
		{name: "waits while the room is below the target", goal: 70, written: 66, hasWritten: true, room: 65.4, want: 66},
		{name: "rounds the room-relative cap toward the room", goal: 70, written: 66, hasWritten: true, room: 65.5, want: 66},
		{name: "steps from the room when the room is ahead", goal: 70, written: 66, hasWritten: true, room: 68, want: 69},
		{name: "never passes the goal", goal: 70, written: 69, hasWritten: true, room: 72, want: 70},
		{name: "a lower goal still respects the cap", goal: 65, written: 68, hasWritten: true, room: 60, want: 61},
		{name: "timeout cannot advance past the cap", goal: 70, written: 66, hasWritten: true, room: 65.25, force: true, want: 66},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, pacedHeatTarget(tt.goal, tt.written, tt.hasWritten, tt.room, tt.force))
		})
	}
}

func TestPacedCoolTarget(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		goal       float64
		written    float64
		hasWritten bool
		room       float64
		force      bool
		want       float64
	}{
		{name: "first step is one step below a warm room", goal: 74, room: 80, want: 79},
		{name: "first step rounds toward the room", goal: 74, room: 79.4, want: 79},
		{name: "first step is the goal when the room is below it", goal: 74, room: 70, want: 74},
		{name: "waits while the room is above the target", goal: 74, written: 78, hasWritten: true, room: 78.6, want: 78},
		{name: "rounds the room-relative cap toward the room", goal: 74, written: 78, hasWritten: true, room: 78.5, want: 78},
		{name: "steps from the room when the room is ahead", goal: 74, written: 78, hasWritten: true, room: 76, want: 75},
		{name: "a higher goal still respects the cap", goal: 80, written: 76, hasWritten: true, room: 85, want: 84},
		{name: "timeout cannot advance past the cap", goal: 74, written: 78, hasWritten: true, room: 78.75, force: true, want: 78},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, pacedCoolTarget(tt.goal, tt.written, tt.hasWritten, tt.room, tt.force))
		})
	}
}

func TestPacedSetpoint(t *testing.T) {
	t.Parallel()
	band := shadowstate.SavedSetpoint{EntityID: climateHouse, HVACMode: "heat_cool", TargetLow: 70, TargetHigh: 74}

	t.Run("a band keeps its far side at the goal", func(t *testing.T) {
		got := pacedSetpoint(band, nil, 64, true, false)
		assert.Equal(t, 65.0, got.TargetLow)
		assert.Equal(t, 74.0, got.TargetHigh)
	})
	t.Run("a room inside the band gets the goal at once", func(t *testing.T) {
		assert.Equal(t, band, pacedSetpoint(band, nil, 72, true, false))
	})
	t.Run("without a room temperature the goal applies", func(t *testing.T) {
		assert.Equal(t, band, pacedSetpoint(band, nil, 0, false, false))
	})
	t.Run("auto is paced like heat_cool", func(t *testing.T) {
		auto := band
		auto.HVACMode = "auto"
		got := pacedSetpoint(auto, nil, 80, true, false)
		assert.Equal(t, 70.0, got.TargetLow)
		assert.Equal(t, 79.0, got.TargetHigh)
	})
}

func TestRecoveryGoal(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		comfort  shadowstate.SavedSetpoint
		shedding bool
		want     shadowstate.SavedSetpoint
		wantOK   bool
	}{
		{name: "comfort band", comfort: shadowstate.SavedSetpoint{HVACMode: "heat_cool", TargetLow: 70, TargetHigh: 74},
			want: shadowstate.SavedSetpoint{HVACMode: "heat_cool", TargetLow: 70, TargetHigh: 74}, wantOK: true},
		{name: "restricted band while shedding", shedding: true,
			comfort: shadowstate.SavedSetpoint{HVACMode: "auto", TargetLow: 70, TargetHigh: 74},
			want:    shadowstate.SavedSetpoint{HVACMode: "auto", TargetLow: tempLowRestricted, TargetHigh: tempHighRestricted}, wantOK: true},
		{name: "heat while shedding uses the low limit", shedding: true,
			comfort: shadowstate.SavedSetpoint{HVACMode: "heat", TargetTemp: 70},
			want:    shadowstate.SavedSetpoint{HVACMode: "heat", TargetTemp: tempLowRestricted}, wantOK: true},
		{name: "cool while shedding uses the high limit", shedding: true,
			comfort: shadowstate.SavedSetpoint{HVACMode: "cool", TargetTemp: 74},
			want:    shadowstate.SavedSetpoint{HVACMode: "cool", TargetTemp: tempHighRestricted}, wantOK: true},
		{name: "unknown comfort targets", comfort: shadowstate.SavedSetpoint{HVACMode: "heat_cool"},
			want: shadowstate.SavedSetpoint{HVACMode: "heat_cool"}},
		{name: "a mode without targets", comfort: shadowstate.SavedSetpoint{HVACMode: "fan_only"},
			want: shadowstate.SavedSetpoint{HVACMode: "fan_only"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := &Manager{loadSheddingOn: tt.shedding}
			got, ok := m.recoveryGoal(tt.comfort)
			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.wantOK, ok)
		})
	}
}

// Windows-open mode needs both helpers. With the on/off helper alone it must not pause a
// zone, because it could not save the target to return to.
func TestWindowsOpen_OffWithoutStorageHelper(t *testing.T) {
	t.Parallel()
	env := setupThermalBatteryEnv(t)
	env.MockHA.SetState(windowsOpenHelper, "on", nil)

	ls := NewManager(context.Background(), env.MockHA, env.StateMgr, env.Logger, false, nil, nil, testEVCharger)
	ls.SetThermalBatteryPollIntervalForTesting(10 * time.Millisecond)
	require.NoError(t, ls.Start())
	defer ls.Stop()

	require.NoError(t, env.StateMgr.SetString("currentEnergyLevel", "white"))
	assert.True(t, ls.IsThermalBatteryActive(), "the unusable windows helper must not block preconditioning")
	assert.Never(t, func() bool {
		for _, call := range env.MockHA.GetServiceCalls() {
			if call.Domain == "climate" && call.Service == "set_hvac_mode" {
				return true
			}
		}
		return false
	}, 100*time.Millisecond, 10*time.Millisecond, "no zone may be paused without the storage helper")
}

// In read-only mode windows-open mode sends nothing.
func TestWindowsOpen_ReadOnlySendsNothing(t *testing.T) {
	t.Parallel()
	env := setupThermalBatteryEnv(t)
	env.MockHA.SetState(windowsOpenHelper, "on", nil)
	env.MockHA.SetState(windowsComfortHelper, "", nil)

	snapshot := env.MockHA.ServiceCallCount()
	ls := NewManager(context.Background(), env.MockHA, env.StateMgr, env.Logger, true, nil, nil, testEVCharger)
	ls.SetThermalBatteryPollIntervalForTesting(10 * time.Millisecond)
	require.NoError(t, ls.Start())
	defer ls.Stop()

	assert.Never(t, func() bool { return len(env.MockHA.GetServiceCallsSince(snapshot)) > 0 },
		100*time.Millisecond, 10*time.Millisecond, "read-only mode must not call a service")
}
