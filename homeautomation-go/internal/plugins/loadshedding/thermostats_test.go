package loadshedding

import (
	"context"
	"testing"
	"time"

	"homeautomation/internal/shadowstate"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStillShed(t *testing.T) {
	t.Parallel()
	band := shadowstate.SavedSetpoint{TargetLow: tempLowOutage, TargetHigh: tempHighRestricted}
	tests := []struct {
		name     string
		reported shadowstate.SavedSetpoint
		age      time.Duration
		want     bool
	}{
		{name: "band", reported: shadowstate.SavedSetpoint{HVACMode: "heat_cool", TargetLow: 55, TargetHigh: 80}, want: true},
		{name: "schedule", reported: shadowstate.SavedSetpoint{HVACMode: "heat_cool", TargetLow: 70, TargetHigh: 74}},
		{name: "heat at the low target", reported: shadowstate.SavedSetpoint{HVACMode: "heat", TargetTemp: 55}, want: true},
		{name: "cool at the high target", reported: shadowstate.SavedSetpoint{HVACMode: "cool", TargetTemp: 80}, want: true},
		{name: "heat schedule", reported: shadowstate.SavedSetpoint{HVACMode: "heat", TargetTemp: 70}},
		{name: "off", reported: shadowstate.SavedSetpoint{HVACMode: "off"}},
		{name: "a schedule equal to the band, after the wait", age: releaseWatch + time.Second,
			reported: shadowstate.SavedSetpoint{HVACMode: "heat_cool", TargetLow: 55, TargetHigh: 80}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.reported.EntityID = climateHouse
			a := &thermostatArbiter{
				shedTargets: map[string]shadowstate.SavedSetpoint{climateHouse: band},
				releasedAt:  map[string]time.Time{climateHouse: time.Now().Add(-tt.age)},
			}
			assert.Equal(t, tt.want, a.stillShed(tt.reported))
		})
	}
}

// A schedule can equal the load shedding band. Then no new report arrives after the release,
// and the wait must still end.
func TestPreconditioningAfterShedding_EqualScheduleDoesNotWaitForever(t *testing.T) {
	t.Parallel()
	env := setupHeatCoolEnv(t, "20.0")
	for _, climate := range []string{climateHouse, climateSuite} {
		env.MockHA.SetState(climate, "heat_cool", map[string]interface{}{
			"target_temp_low": tempLowRestricted, "target_temp_high": tempHighRestricted, "current_temperature": 70.0,
		})
	}
	ls := NewManager(context.Background(), env.MockHA, env.StateMgr, env.Logger, false, nil, nil, testEVCharger)
	ls.SetRateLimitIntervalForTesting(0)
	ls.SetThermalBatteryHoldRevertDelayForTesting(0)
	require.NoError(t, ls.Start())
	defer ls.Stop()

	require.NoError(t, env.StateMgr.SetString("currentEnergyLevel", "red"))
	require.True(t, ls.IsLoadSheddingOn())
	require.NoError(t, env.StateMgr.SetString("currentEnergyLevel", "white"))
	require.False(t, ls.IsLoadSheddingOn())
	require.False(t, ls.IsThermalBatteryActive(), "the shedding targets may not be the schedule")

	ls.mu.Lock()
	for climate := range ls.thermostats.releasedAt {
		ls.thermostats.releasedAt[climate] = time.Now().Add(-releaseWatch - time.Second)
	}
	ls.reconcileWindows()
	ls.mu.Unlock()
	assert.True(t, ls.IsThermalBatteryActive(), "the next pass after the wait must start preconditioning")
}
