package integration

import (
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"homeautomation/internal/alert"
	"homeautomation/internal/clock"
	"homeautomation/internal/ha"
	"homeautomation/internal/notify"
	"homeautomation/internal/ntfy"
	"homeautomation/internal/plugins/environmental"
	"homeautomation/internal/state"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func TestScenario_Environmental_DailySolarLoss(t *testing.T) {
	for _, scenario := range []string{"sustained fault", "whole-system loss", "irradiance outage", "near-zero alert"} {
		t.Run(scenario, func(t *testing.T) {
			const left, right, light = "sensor.example_left_watts", "sensor.example_right_watts", "sensor.example_sunlight"
			t.Setenv("SOLAR_DAILY_LEFT_ENTITY", left)
			t.Setenv("SOLAR_DAILY_RIGHT_ENTITY", right)
			t.Setenv("SOLAR_DAILY_STATE_FILE", filepath.Join(t.TempDir(), "solar.json"))
			t.Setenv("SOLAR_WATCH_IRRADIANCE_ENTITY", light)
			client := solarScenarioClient{ha.NewMockClient()}
			timer := clock.NewMockClock(time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC))
			logger := zap.NewNop()
			push := ntfy.NewMockClient()
			alerter := alert.NewManager(push, &notify.MockNotifier{}, logger)
			start := func() *environmental.Manager {
				manager := environmental.NewManagerWithClock(
					client, state.NewManager(client, logger, false), logger, false, nil, alerter, timer,
				)
				require.NoError(t, manager.Start())
				t.Cleanup(manager.Stop)
				return manager
			}
			day := func(leftWatts, rightWatts int, irradiance, grid string) {
				timer.Advance(16*time.Hour - time.Minute)
				sunrise := timer.Now().Add(time.Minute)
				client.SetState("sun.sun", "above_horizon", map[string]interface{}{"test_timestamp": sunrise})
				for sample := 0; sample < 480; sample++ {
					at := timer.Now().Add(time.Minute)
					attrs := map[string]interface{}{"test_timestamp": at}
					client.SetState(left, strconv.Itoa(leftWatts), attrs)
					client.SetState(right, strconv.Itoa(rightWatts), attrs)
					client.SetState(light, irradiance, attrs)
					client.SetState("sensor.tesla_fleet_powerwall_solar_power", strconv.Itoa(leftWatts+rightWatts),
						map[string]interface{}{"test_timestamp": at, "solar_curtailment": grid,
							"last_reading": at.Format(time.RFC3339Nano)})
					timer.Advance(time.Minute)
				}
				client.SetState("sun.sun", "below_horizon", map[string]interface{}{"test_timestamp": timer.Now().Add(time.Minute)})
				timer.Advance(time.Minute)
			}
			manager := start()
			if scenario == "near-zero alert" {
				t.Log("GIVEN an ongoing near-zero incident, THEN the daily watch adds no duplicate alert")
				day(0, 800, "400", "clear")
				day(0, 800, "400", "clear")
				require.Len(t, push.GetCalls(), 2)
				require.Equal(t, push.GetCalls()[0].Title, push.GetCalls()[1].Title)
				require.True(t, manager.GetShadowState().Outputs.DailySolar.Suppressed)
				return
			}
			if scenario == "irradiance outage" {
				t.Log("GIVEN missing irradiance, THEN the side check still alerts and skips curtailment")
				day(2200, 3000, "unavailable", "clear")
				day(2200, 3000, "unavailable", "possible")
				require.Empty(t, push.GetCalls())
				day(2200, 3000, "unavailable", "clear")
				require.Len(t, push.GetCalls(), 1)
				require.Contains(t, push.GetCalls()[0].Body, "Left")
				require.Equal(t, "missing_or_stale_irradiance", manager.GetShadowState().Outputs.DailySolar.SystemStatus)
				return
			}
			t.Log("GIVEN ordinary seasonal movement in yield with balanced sides")
			for index := 0; index < 28; index++ {
				day(2960-index*10, 3200-index*11, "400", "clear")
			}
			require.Empty(t, push.GetCalls())
			if scenario == "whole-system loss" {
				t.Log("WHEN both sides drop together, THEN only the sunlight comparison alerts")
				day(2035, 2200, "400", "clear")
				require.Empty(t, push.GetCalls())
				day(2035, 2200, "400", "clear")
				require.Len(t, push.GetCalls(), 1)
				require.Contains(t, push.GetCalls()[0].Body, "soiling")
				require.Empty(t, manager.GetShadowState().Outputs.DailySolar.LowSide)
				return
			}
			t.Log("WHEN one side loses production for consecutive qualifying days, THEN neither check alerts early")
			day(1910, 2900, "400", "clear")
			require.Empty(t, push.GetCalls())
			day(1910, 2900, "400", "clear")
			require.Len(t, push.GetCalls(), 2)
			require.Contains(t, push.GetCalls()[0].Body, "Left")
			require.Contains(t, push.GetCalls()[0].Body, "kWh")
			require.Contains(t, push.GetCalls()[1].Body, "% below normal")
			baseline := manager.GetShadowState().Outputs.DailySolar.Baseline
			t.Log("THEN incidents survive restart, remind weekly and do not learn the fault")
			manager.Stop()
			manager = start()
			for index := 0; index < 6; index++ {
				day(1910, 2900, "400", "clear")
			}
			require.Len(t, push.GetCalls(), 2)
			for index := 0; index < 20; index++ {
				day(1910, 2900, "400", "clear")
			}
			require.Len(t, push.GetCalls(), 8)
			require.Equal(t, baseline, manager.GetShadowState().Outputs.DailySolar.Baseline)
			day(2720, 2940, "400", "clear")
			require.Len(t, push.GetCalls(), 8)
			day(2720, 2940, "400", "clear")
			require.Len(t, push.GetCalls(), 10)
			for _, notice := range push.GetCalls()[8:] {
				require.Contains(t, notice.Title, "recovered")
			}
			day(2720, 2940, "400", "clear")
			require.Len(t, push.GetCalls(), 10)
		})
	}
}
