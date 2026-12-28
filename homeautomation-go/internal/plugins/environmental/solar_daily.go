package environmental

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"homeautomation/internal/alert"
	"homeautomation/internal/ha"
	"homeautomation/internal/notify"
	"homeautomation/internal/shadowstate"

	"go.uber.org/zap"
)

const solarDailyMaxGap = 2 * solarSamplePeriod

type dailyYield struct {
	Day   time.Time
	Yield float64
}

type dailySolarState struct {
	LastDay                  time.Time
	History                  []dailyYield
	SideRun, LowSide         string
	SideDays                 int
	SideNotice, SystemNotice time.Time
	FrozenBaseline           float64
	Output                   shadowstate.DailySolarStatus
}

type dailySolarWatch struct {
	leftEntity, rightEntity, lightEntity, path         string
	minKWh, minLight, expected                         float64
	leftLow, rightLow, recoverLow, recoverHigh         float64
	systemLow, systemRecover                           float64
	state                                              dailySolarState
	sunrise, last                                      time.Time
	sideValid, lightValid                              bool
	leftW, rightW, lightW, leftKWh, rightKWh, lightKWh float64
}

func (m *Manager) startDailySolarWatch() {
	watch := &dailySolarWatch{
		leftEntity:  strings.TrimSpace(os.Getenv("SOLAR_DAILY_LEFT_ENTITY")),
		rightEntity: strings.TrimSpace(os.Getenv("SOLAR_DAILY_RIGHT_ENTITY")),
		lightEntity: strings.TrimSpace(os.Getenv("SOLAR_WATCH_IRRADIANCE_ENTITY")),
		path:        strings.TrimSpace(os.Getenv("SOLAR_DAILY_STATE_FILE")),
		minKWh:      5, minLight: 2, expected: 0.925,
		leftLow: 0.80, rightLow: 1.10, recoverLow: 0.85, recoverHigh: 1.05,
		systemLow: 0.88, systemRecover: 0.93,
	}
	if watch.leftEntity == "" && watch.rightEntity == "" && watch.path == "" {
		return
	}
	if watch.leftEntity == "" || watch.rightEntity == "" || watch.leftEntity == watch.rightEntity || watch.path == "" {
		m.logger.Warn("Daily solar watch disabled: requires two distinct power entities and a state file")
		return
	}
	for name, target := range map[string]*float64{
		"SOLAR_DAILY_MIN_SIDE_KWH": &watch.minKWh, "SOLAR_DAILY_MIN_IRRADIATION": &watch.minLight,
		"SOLAR_DAILY_EXPECTED_SIDE_RATIO": &watch.expected,
		"SOLAR_DAILY_LEFT_ALERT_RATIO":    &watch.leftLow, "SOLAR_DAILY_RIGHT_ALERT_RATIO": &watch.rightLow,
		"SOLAR_DAILY_SIDE_RECOVERY_LOW": &watch.recoverLow, "SOLAR_DAILY_SIDE_RECOVERY_HIGH": &watch.recoverHigh,
		"SOLAR_DAILY_SYSTEM_ALERT_RATIO": &watch.systemLow, "SOLAR_DAILY_SYSTEM_RECOVERY_RATIO": &watch.systemRecover,
	} {
		if raw := os.Getenv(name); raw != "" {
			value, err := strconv.ParseFloat(raw, 64)
			if err != nil || !(value > 0) || math.IsInf(value, 0) {
				m.logger.Warn("Daily solar watch disabled: invalid positive setting", zap.String("setting", name))
				return
			}
			*target = value
		}
	}
	if !(watch.leftLow < watch.recoverLow && watch.recoverLow <= watch.expected &&
		watch.expected <= watch.recoverHigh && watch.recoverHigh < watch.rightLow &&
		watch.systemLow < watch.systemRecover && watch.systemRecover <= 1) {
		m.logger.Warn("Daily solar watch disabled: invalid order of alert, recovery or expected ratios")
		return
	}
	if data, err := os.ReadFile(watch.path); err == nil {
		if err := json.Unmarshal(data, &watch.state); err != nil {
			m.logger.Warn("Daily solar watch disabled: invalid state file", zap.Error(err))
			return
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		m.logger.Warn("Daily solar watch disabled: cannot read state file", zap.Error(err))
		return
	}
	m.checkDailySolarWatch(watch)
}

func (m *Manager) checkDailySolarWatch(watch *dailySolarWatch) {
	inputs := make(map[string]interface{})
	read := func(key, entity string) *ha.State {
		inputs[key], inputs[key+"Updated"] = nil, nil
		if entity == "" {
			return nil
		}
		reading, err := m.haClient.GetState(entity)
		if err != nil || reading == nil {
			return nil
		}
		inputs[key], inputs[key+"Updated"] = reading.State, reading.LastUpdated
		return reading
	}
	sun := read("dailySolarSun", solarSunEntity)
	left := read("dailySolarLeftPower", watch.leftEntity)
	right := read("dailySolarRightPower", watch.rightEntity)
	light := read("dailySolarIrradiance", watch.lightEntity)
	total := read("dailySolarCurtailmentSource", solarPowerEntity)
	inputs["dailySolarCurtailment"] = nil
	if total != nil {
		inputs["dailySolarCurtailment"] = total.Attributes["solar_curtailment"]
	}
	now := m.clock.Now()

	m.mu.Lock()
	if m.alertRepeatStopped {
		m.mu.Unlock()
		return
	}
	var messages []alert.Alert
	switch {
	case sun != nil && sun.State == "above_horizon" && !sun.LastChanged.IsZero():
		if !watch.sunrise.Equal(sun.LastChanged) {
			watch.sunrise, watch.last = sun.LastChanged, time.Time{}
			watch.leftKWh, watch.rightKWh, watch.lightKWh = 0, 0, 0
			watch.sideValid = !watch.sunrise.After(now) && now.Sub(watch.sunrise) <= solarDailyMaxGap
			watch.lightValid = watch.sideValid
		} else {
			watch.integrateSolar(now)
		}
		leftW, leftOK := dailySolarPower(left, now)
		rightW, rightOK := dailySolarPower(right, now)
		_, gridOK := dailySolarPower(total, now)
		lightW, lightOK := solarValue(light, now, 10*time.Minute)
		watch.sideValid = watch.sideValid && leftOK && rightOK && gridOK && inputs["dailySolarCurtailment"] == "clear"
		watch.lightValid = watch.lightValid && lightOK && !light.LastUpdated.After(now)
		watch.leftW, watch.rightW, watch.lightW, watch.last = leftW, rightW, lightW, now
	case sun != nil && sun.State == "below_horizon" && !watch.sunrise.IsZero():
		if sun.LastChanged.After(watch.sunrise) && !sun.LastChanged.After(now) {
			watch.integrateSolar(sun.LastChanged)
			zone := m.solarTimezone
			if zone == nil {
				zone = now.Location()
			}
			year, month, date := sun.LastChanged.In(zone).Date()
			day := time.Date(year, month, date, 0, 0, 0, 0, time.UTC)
			if day.After(watch.state.LastDay) {
				messages = watch.evaluate(day, m.solarWatch != nil && m.solarWatch.active)
				if err := watch.save(); err != nil {
					m.logger.Error("Failed to save daily solar watch state", zap.Error(err))
				}
			}
		}
		watch.sunrise = time.Time{}
	default:
		watch.sideValid, watch.lightValid = false, false
	}
	output := watch.state.Output
	m.shadowTracker.UpdateCurrentInputs(inputs)
	m.shadowTracker.Lock()
	m.shadowTracker.State().Outputs.DailySolar = &output
	m.shadowTracker.Unlock()
	m.dailySolarTimer = m.clock.AfterFunc(solarSamplePeriod, func() { m.checkDailySolarWatch(watch) })
	m.mu.Unlock()

	for _, message := range messages {
		m.logger.Info(message.Title)
		if m.readOnly || m.alerter == nil {
			continue
		}
		message.Urgency, message.Tags = notify.UrgencyDeferable, []string{"sunny"}
		if err := m.alerter.Send(context.Background(), message); err != nil && !errors.Is(err, notify.ErrSuppressedAsleep) {
			m.logger.Error("Failed to send daily solar watch notification", zap.Error(err))
		}
	}
}

func dailySolarPower(reading *ha.State, now time.Time) (float64, bool) {
	value, ok := solarValue(reading, now, 30*time.Minute)
	if !ok || reading.LastUpdated.After(now) {
		return 0, false
	}
	if raw, exists := reading.Attributes["last_reading"]; exists {
		stamp, err := time.Parse(time.RFC3339Nano, fmt.Sprint(raw))
		if err != nil || stamp.After(now) || now.Sub(stamp) > 30*time.Minute {
			return 0, false
		}
	}
	return value, true
}

func (w *dailySolarWatch) integrateSolar(end time.Time) {
	gap := end.Sub(w.last)
	if gap < 0 || gap > solarDailyMaxGap {
		w.sideValid, w.lightValid = false, false
		return
	}
	factor := gap.Hours() / 1000
	w.leftKWh += w.leftW * factor
	w.rightKWh += w.rightW * factor
	w.lightKWh += w.lightW * factor
}

func (w *dailySolarWatch) evaluate(day time.Time, suppressed bool) []alert.Alert {
	state := &w.state
	state.LastDay = day
	output := shadowstate.DailySolarStatus{
		Day: day.Format(time.DateOnly), SideStatus: "missing_stale_or_curtailed", SystemStatus: "missing_stale_or_curtailed",
		Suppressed: suppressed, Baseline: state.FrozenBaseline,
	}
	var messages []alert.Alert
	if w.sideValid {
		output.LeftKWh, output.RightKWh = w.leftKWh, w.rightKWh
		output.SideStatus = "low_energy"
		if max(w.leftKWh, w.rightKWh) >= w.minKWh {
			output.SideStatus = "evaluated"
			var condition string
			switch {
			case w.leftKWh < w.leftLow*w.rightKWh:
				condition = "Left"
			case w.leftKWh > w.rightLow*w.rightKWh:
				condition = "Right"
			case w.leftKWh >= w.recoverLow*w.rightKWh && w.leftKWh <= w.recoverHigh*w.rightKWh:
				condition = "normal"
			}
			if condition != state.SideRun {
				state.SideRun, state.SideDays = condition, 0
			}
			state.SideDays = min(state.SideDays+1, 2)
			if state.SideDays == 2 {
				switch condition {
				case "normal":
					if state.LowSide != "" && !suppressed && !state.SideNotice.IsZero() {
						messages = append(messages, alert.Alert{
							Title: "Solar array balance recovered", Body: "The arrays are producing in their normal range again.",
						})
					}
					state.LowSide, state.SideNotice = "", time.Time{}
				case "Left", "Right":
					state.LowSide = condition
					if !suppressed && day.Sub(state.SideNotice) >= 7*24*time.Hour {
						actual, expected := w.leftKWh, w.rightKWh*w.expected
						if condition == "Right" {
							actual, expected = w.rightKWh, w.leftKWh/w.expected
						}
						messages = append(messages, alert.Alert{
							Title: "Solar array production is unbalanced",
							Body: fmt.Sprintf("%s array was %.0f%% below normal (%.1f kWh estimated lost today). "+
								"Check for a string or connection fault.", condition, 100*(1-actual/expected), expected-actual),
						})
						state.SideNotice = day
					}
				}
			}
		}
		output.SystemStatus = "missing_or_stale_irradiance"
		if w.lightValid {
			output.Irradiation = w.lightKWh
			output.SystemStatus = "low_irradiation"
			if w.lightKWh >= w.minLight {
				if message := w.evaluateYield(day, suppressed, &output); message.Title != "" {
					messages = append(messages, message)
				}
			}
		}
	}
	output.LowSide, output.SystemActive = state.LowSide, state.FrozenBaseline > 0
	output.SideNotice, output.SystemNotice = state.SideNotice, state.SystemNotice
	state.Output = output
	return messages
}

func (w *dailySolarWatch) evaluateYield(
	day time.Time, suppressed bool, output *shadowstate.DailySolarStatus,
) alert.Alert {
	state := &w.state
	state.History = append(state.History, dailyYield{day, (w.leftKWh + w.rightKWh) / w.lightKWh})
	output.SystemStatus = "learning_baseline"
	if len(state.History) < 3 {
		return alert.Alert{}
	}
	recentStart := len(state.History) - 3
	cutoff := state.History[recentStart].Day.AddDate(0, 0, -60)
	first := 0
	for state.History[first].Day.Before(cutoff) {
		first++
	}
	state.History = state.History[first:]
	recentStart -= first
	output.BaselineDays = recentStart
	output.RecentYield = medianYield(state.History[recentStart:])
	if state.FrozenBaseline > 0 {
		output.Baseline = state.FrozenBaseline
	} else if recentStart >= 15 {
		output.Baseline = medianYield(state.History[:recentStart])
	}
	if output.Baseline <= 0 {
		return alert.Alert{}
	}
	output.SystemStatus = "evaluated"
	fraction := output.RecentYield / output.Baseline
	if fraction < w.systemLow {
		state.FrozenBaseline = output.Baseline
		if !suppressed && day.Sub(state.SystemNotice) >= 7*24*time.Hour {
			state.SystemNotice = day
			return alert.Alert{
				Title: "Solar yield is unusually low",
				Body: fmt.Sprintf("Solar energy per unit of sunlight was %.0f%% below normal. Check for soiling, snow or a fault.",
					100*(1-fraction)),
			}
		}
	} else if fraction > w.systemRecover && state.FrozenBaseline > 0 {
		notifyRecovery := !suppressed && !state.SystemNotice.IsZero()
		state.FrozenBaseline, state.SystemNotice = 0, time.Time{}
		if notifyRecovery {
			return alert.Alert{
				Title: "Solar yield recovered", Body: "Solar energy per unit of sunlight is back near its normal baseline.",
			}
		}
	}
	return alert.Alert{}
}

func medianYield(days []dailyYield) float64 {
	values := make([]float64, len(days))
	for index, day := range days {
		values[index] = day.Yield
	}
	slices.Sort(values)
	middle := len(values) / 2
	return (values[middle] + values[(len(values)-1)/2]) / 2
}

func (w *dailySolarWatch) save() error {
	temp, err := os.CreateTemp(filepath.Dir(w.path), ".daily-solar-*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	encodeErr := json.NewEncoder(temp).Encode(w.state)
	if err := errors.Join(encodeErr, temp.Close()); err != nil {
		return err
	}
	return os.Rename(temp.Name(), w.path)
}
