package loadshedding

import (
	"context"
	"testing"
	"time"

	"homeautomation/internal/shadowstate"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPacedTargets(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		paced func(goal, room float64) float64
		goal  float64
		room  float64
		want  float64
	}{
		{name: "heat: two degrees above a cold room", paced: pacedHeatTarget, goal: 70, room: 64, want: 66},
		{name: "heat: rounds toward the room", paced: pacedHeatTarget, goal: 70, room: 64.6, want: 66},
		{name: "heat: the goal when the room is near it", paced: pacedHeatTarget, goal: 70, room: 68, want: 70},
		{name: "heat: the goal when the room is above it", paced: pacedHeatTarget, goal: 70, room: 73, want: 70},
		{name: "cool: two degrees below a warm room", paced: pacedCoolTarget, goal: 74, room: 80, want: 78},
		{name: "cool: rounds toward the room", paced: pacedCoolTarget, goal: 74, room: 79.4, want: 78},
		{name: "cool: the goal when the room is near it", paced: pacedCoolTarget, goal: 74, room: 76, want: 74},
		{name: "cool: the goal when the room is below it", paced: pacedCoolTarget, goal: 74, room: 70, want: 74},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.paced(tt.goal, tt.room))
		})
	}
}

func TestPacedSetpoint(t *testing.T) {
	t.Parallel()
	band := shadowstate.SavedSetpoint{EntityID: climateHouse, HVACMode: "heat_cool", TargetLow: 70, TargetHigh: 74}

	t.Run("a band keeps its far side at the goal", func(t *testing.T) {
		got := pacedSetpoint(band, 64, true)
		assert.Equal(t, 66.0, got.TargetLow)
		assert.Equal(t, 74.0, got.TargetHigh)
	})
	t.Run("a room inside the band gets the goal at once", func(t *testing.T) {
		assert.Equal(t, band, pacedSetpoint(band, 72, true))
	})
	t.Run("without a room temperature the goal applies", func(t *testing.T) {
		assert.Equal(t, band, pacedSetpoint(band, 0, false))
	})
	t.Run("auto is paced like heat_cool", func(t *testing.T) {
		auto := band
		auto.HVACMode = "auto"
		got := pacedSetpoint(auto, 80, true)
		assert.Equal(t, 70.0, got.TargetLow)
		assert.Equal(t, 78.0, got.TargetHigh)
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
			m := &Manager{loadSheddingOn: tt.shedding, shedLow: tempLowRestricted}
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
