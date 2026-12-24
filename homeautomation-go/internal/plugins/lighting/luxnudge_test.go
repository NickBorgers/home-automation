package lighting

import (
	"bytes"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"homeautomation/internal/ha"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

func captureLuxNudges(f *luxFixture) *observer.ObservedLogs {
	core, logs := observer.New(zap.InfoLevel)
	f.manager.logger = zap.New(core)
	return logs
}

func TestLuxNudge_CansDetectionAndSettledLevel(t *testing.T) {
	f := newLuxFixture(t, LuxModeActive, false)
	logs := captureLuxNudges(f)
	m := f.manager
	m.luxTick()
	f.clock.Advance(time.Minute)

	// A failed confirmation and a report attributed to an automation both leave the room unheld.
	m.handleCansChange(f.room, canReport("on", 240, 5000))
	f.env.MockHA.SetState(luxTestCans, "on", canReport("on", 112, 5000).Attributes)
	f.clock.Advance(luxHoldConfirmDelay)
	automation := canReport("off", 0, 0)
	automation.Context = &ha.Context{ParentID: "automation"}
	m.handleCansChange(f.room, automation)
	require.False(t, m.luxHeld(f.room))
	require.Empty(t, logs.FilterMessage("nudge").All())

	first := canReport("on", 230, 4000)
	first.Attributes["color_mode"] = "color_temp"
	f.changeByHand(first)
	require.True(t, m.luxHeld(f.room))
	events := logs.FilterMessage("nudge").All()
	require.Len(t, events, 1)
	started := events[0].ContextMap()
	assert.Equal(t, "cans", started["trigger_kind"])
	assert.Equal(t, 44.0, started["commanded_pct"])
	assert.InDelta(t, 90.2, started["actual_pct"], 0.1)
	assert.EqualValues(t, 4000, started["actual_kelvin"])
	state := started["state"].(map[string]interface{})
	assert.Contains(t, state, "isHaveGuests")
	assert.Contains(t, state, "dayPhase")
	assert.NotContains(t, state, "currentlyPlayingMusic")

	m.handleCansChange(f.room, canReport("on", 128, 0))
	m.handleCansChange(f.room, first)
	colorOnly := canReport("on", 230, 3500)
	colorOnly.Attributes["color_mode"] = "color_temp"
	m.handleCansChange(f.room, colorOnly)
	m.handleCansChange(f.room, canReport("off", 0, 0))
	m.clearLuxHold(f.room, "reset")
	events = logs.FilterMessage("nudge").All()
	require.Len(t, events, 2)
	ended := events[1].ContextMap()
	assert.Equal(t, started["nudge_id"], ended["nudge_id"])
	assert.EqualValues(t, 2, ended["changes_while_held"])
	assert.Equal(t, started["actual_pct"], ended["settled_pct"])
	assert.EqualValues(t, 3500, ended["settled_kelvin"])
}

func TestLuxNudge_ImmediateCansHold(t *testing.T) {
	for _, on := range []bool{true, false} {
		t.Run(map[bool]string{true: "off report", false: "contrary turn-on"}[on], func(t *testing.T) {
			f := newLuxFixture(t, LuxModeActive, false)
			logs := captureLuxNudges(f)
			f.manager.luxRoom(f.room.HueGroup).cmd = &luxCommand{on: on, pct: 55, at: f.clock.Now()}
			f.clock.Advance(time.Minute)
			report := canReport("off", 0, 0)
			if !on {
				report = canReport("on", 200, 0)
			}
			f.manager.handleCansChange(f.room, report)
			f.manager.clearLuxHold(f.room, "reset")
			events := logs.FilterMessage("nudge").All()
			require.Len(t, events, 2)
			assert.Equal(t, on, events[0].ContextMap()["commanded_on"])
			if on {
				assert.NotContains(t, events[1].ContextMap(), "settled_pct")
				assert.NotContains(t, events[1].ContextMap(), "settled_lux")
				assert.NotContains(t, events[1].ContextMap(), "settled_at")
			}
		})
	}
}

func TestLuxNudge_Restore(t *testing.T) {
	for _, tc := range []struct {
		name     string
		roomOn   bool
		cans     string
		readOnly bool
	}{
		{name: "steady cans", roomOn: true, cans: "on"},
		{name: "cans off", roomOn: true, cans: "off"},
		{name: "room off at startup", cans: "off"},
		{name: "read only", roomOn: true, cans: "on", readOnly: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newLuxFixture(t, LuxModeActive, tc.readOnly)
			var out bytes.Buffer
			encoder := zap.NewProductionEncoderConfig()
			encoder.EncodeTime = zapcore.ISO8601TimeEncoder
			// The observer synchronizes the async read with decoding the JSON output.
			core, logs := observer.New(zap.InfoLevel)
			f.manager.logger = zap.New(zapcore.NewTee(
				zapcore.NewCore(zapcore.NewJSONEncoder(encoder), zapcore.Lock(zapcore.AddSync(&out)), zap.InfoLevel), core))
			require.NoError(t, f.env.StateMgr.SetBool("isAnyoneHome", tc.roomOn))
			since := f.clock.Now().Add(-time.Hour)
			f.env.MockHA.SetState(luxHoldHelper(f.room), "on", nil)
			helper, err := f.env.MockHA.GetState(luxHoldHelper(f.room))
			require.NoError(t, err)
			helper.LastChanged = since // The fixture has no running HA subscriptions.
			f.env.MockHA.SetState(luxTestCans, tc.cans, canReport(tc.cans, 102, 0).Attributes)
			f.manager.restoreLuxHold(f.room)
			f.manager.dropRestoredLuxHoldIfOff(f.room)
			if tc.readOnly {
				f.manager.clearLuxHold(f.room, "reset")
				assert.Empty(t, logs.FilterMessage("nudge").All())
				return
			}
			require.Eventually(t, func() bool {
				return logs.FilterMessage("nudge").Len() == 1
			}, time.Second, time.Millisecond)
			var first map[string]interface{}
			for _, line := range bytes.Split(bytes.TrimSpace(out.Bytes()), []byte("\n")) {
				var entry map[string]interface{}
				require.NoError(t, json.Unmarshal(line, &entry))
				if entry["msg"] == "nudge" {
					first = entry
				}
			}
			require.NotNil(t, first)
			assert.Equal(t, "info", first["level"])
			assert.Equal(t, 1.0, first["nudge_schema"])
			assert.Equal(t, 0.0, first["seq"])
			assert.Equal(t, true, first["partial"])
			timestamp, err := time.Parse(time.RFC3339, first["started_at"].(string))
			require.NoError(t, err)
			assert.True(t, since.Equal(timestamp))
			if !tc.roomOn {
				assert.Equal(t, "ended", first["nudge_phase"])
				assert.Equal(t, true, first["ended_while_down"])
				assert.Equal(t, "room not on at startup", first["end_reason"])
				assert.Equal(t, 3600.0, first["duration_seconds"])
				assert.NotContains(t, first, "changes_while_held")
				return
			}
			assert.Equal(t, "started", first["nudge_phase"])
			assert.Equal(t, "restored", first["trigger_kind"])
			assert.NotContains(t, first, "commanded_on")
			assert.Equal(t, tc.cans, first["actual_state"])
			if tc.cans == "on" {
				assert.Equal(t, 40.0, first["actual_pct"])
			} else {
				assert.NotContains(t, first, "actual_pct")
			}
			f.manager.clearLuxHold(f.room, "reset")
			ended := logs.FilterMessage("nudge").All()[1].ContextMap()
			assert.Equal(t, first["nudge_id"], ended["nudge_id"])
			assert.EqualValues(t, 1, ended["seq"])
		})
	}
}

type blockedNudgeCans struct {
	*ha.MockClient
	once    sync.Once
	reading chan struct{}
	unblock chan struct{}
}

func (c *blockedNudgeCans) GetState(entity string) (*ha.State, error) {
	report, err := c.MockClient.GetState(entity)
	if entity == luxTestCans {
		c.once.Do(func() {
			close(c.reading)
			<-c.unblock
		})
	}
	return report, err
}

func TestLuxNudge_FollowerReadDoesNotDelayRelease(t *testing.T) {
	f := newLuxFixture(t, LuxModeActive, false)
	logs := captureLuxNudges(f)
	m := f.manager
	st := m.luxRoom(f.room.HueGroup)
	st.cmd = &luxCommand{on: true, pct: 40, at: f.clock.Now()}
	st.followers["light.strip"] = &luxCommand{on: true, pct: 60, at: f.clock.Now()}
	f.env.MockHA.SetState(luxTestCans, "on", canReport("on", 102, 0).Attributes)
	client := &blockedNudgeCans{MockClient: f.env.MockHA, reading: make(chan struct{}), unblock: make(chan struct{})}
	m.haClient = client
	f.clock.Advance(time.Minute)
	unblock := sync.OnceFunc(func() { close(client.unblock) })
	t.Cleanup(unblock)
	m.handleFollowerChange(f.room, &ha.State{
		EntityID: "light.strip", State: "on", Attributes: map[string]interface{}{"brightness": 51.0},
	}, false)
	select {
	case <-client.reading:
	case <-time.After(time.Second):
		t.Fatal("follower did not read cans")
	}
	require.True(t, m.luxHeld(f.room))
	require.Empty(t, logs.FilterMessage("nudge").All())
	m.handleCansChange(f.room, canReport("on", 153, 0))
	m.clearLuxHold(f.room, "reset")
	require.Len(t, logs.FilterMessage("nudge").All(), 1)
	ended := logs.FilterMessage("nudge").All()[0].ContextMap()
	assert.Equal(t, "ended", ended["nudge_phase"])
	assert.Equal(t, 60.0, ended["settled_pct"])

	// The old read returns while the next hold is active.
	f.env.MockHA.SetState(luxTestCans, "on", canReport("on", 204, 0).Attributes)
	m.handleLuxHoldHelperChange(f.room, &ha.State{State: "on"})
	unblock()
	require.Eventually(t, func() bool { return logs.FilterMessage("nudge").Len() == 3 }, time.Second, time.Millisecond)
	started := logs.FilterMessage("nudge").FilterField(zap.String("trigger_kind", "follower")).All()[0].ContextMap()
	assert.Equal(t, ended["nudge_id"], started["nudge_id"])
	assert.EqualValues(t, 0, started["seq"])
	assert.Greater(t, ended["seq"], started["seq"])
	assert.Equal(t, "light.strip", started["trigger_entity"])
	assert.Equal(t, luxTestCans, started["measurement_entity"])
	assert.Equal(t, 40.0, started["actual_pct"])
	assert.Equal(t, 20.0, started["trigger_actual_pct"])
	assert.NotContains(t, started, "trigger_actual_lux")
	helper := logs.FilterMessage("nudge").FilterField(zap.String("trigger_kind", "helper")).All()[0].ContextMap()
	assert.NotEqual(t, started["nudge_id"], helper["nudge_id"])
	assert.Equal(t, 80.0, helper["actual_pct"])
	m.clearLuxHold(f.room, "reset")
	assert.Equal(t, 80.0, logs.FilterMessage("nudge").All()[3].ContextMap()["settled_pct"])
}

type blockedSampleCore struct {
	zapcore.Core
	reserved, unblock chan struct{}
}

func (c blockedSampleCore) Check(e zapcore.Entry, ce *zapcore.CheckedEntry) *zapcore.CheckedEntry {
	if c.Enabled(e.Level) {
		return ce.AddCore(e, c)
	}
	return ce
}

func (c blockedSampleCore) Write(e zapcore.Entry, fields []zap.Field) error {
	for _, field := range fields {
		if field.Key == "nudge_phase" && field.String == "sample" {
			close(c.reserved)
			<-c.unblock
			break
		}
	}
	return c.Core.Write(e, fields)
}

func TestLuxNudge_SampleReservedBeforeEnd(t *testing.T) {
	f := newLuxFixture(t, LuxModeActive, false)
	require.NoError(t, f.env.MockHA.Connect())
	core, logs := observer.New(zap.InfoLevel)
	blocked := blockedSampleCore{Core: core, reserved: make(chan struct{}), unblock: make(chan struct{})}
	m := f.manager
	m.logger = zap.New(blocked)
	unblock := sync.OnceFunc(func() { close(blocked.unblock) })
	t.Cleanup(unblock)
	m.luxRoom(f.room.HueGroup).cmd = &luxCommand{at: f.clock.Now()}
	m.handleCansChange(f.room, canReport("on", 150, 0))
	f.clock.Advance(luxNudgeSampleInterval)
	done := make(chan struct{})
	go func() {
		defer close(done)
		m.luxTick()
	}()
	select {
	case <-blocked.reserved:
	case <-time.After(time.Second):
		t.Fatal("no sample was reserved")
	}
	m.clearLuxHold(f.room, "reset")
	unblock()
	<-done
	events := logs.FilterMessage("nudge").All()
	require.Len(t, events, 3)
	for i, phase := range []string{"started", "ended", "sample"} {
		assert.Equal(t, phase, events[i].ContextMap()["nudge_phase"])
		assert.EqualValues(t, []int{0, 2, 1}[i], events[i].ContextMap()["seq"])
	}
}

func TestLuxNudge_TargetSnapshot(t *testing.T) {
	f := newLuxFixture(t, LuxModeActive, false)
	st := f.manager.luxRoom(f.room.HueGroup)
	f.setOutdoor("unavailable")
	require.NoError(t, f.env.StateMgr.SetString("dayPhase", "day"))
	f.room.LuxControl.PresenceOverride = &LuxPresenceOverride{
		Variable: "isAnyoneHome", Phases: []string{"day"}, BrightnessMultiplierPct: 120,
	}
	f.manager.luxTick()
	require.NotEmpty(t, st.nudgeTarget)
	fields := zapcore.NewMapObjectEncoder()
	for _, field := range st.nudgeTarget {
		field.AddTo(fields)
	}
	assert.Equal(t, false, fields.Fields["outdoor_valid"])
	assert.Equal(t, false, fields.Fields["daylight_applied"])
	assert.Equal(t, "presence_override", fields.Fields["target_source"])
}

func TestLuxNudge_OldEvaluationCannotOverwriteNewerSnapshot(t *testing.T) {
	for _, oldSucceeds := range []bool{false, true} {
		t.Run(map[bool]string{true: "old success", false: "old failure"}[oldSucceeds], func(t *testing.T) {
			f := newLuxFixture(t, LuxModeActive, false)
			m := f.manager
			st := m.luxRoom(f.room.HueGroup)
			// Hold the room to keep the test focused on snapshots rather than control writes.
			st.held = true
			oldTime := f.clock.Now()
			resolving, resume := make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(resume) })
			t.Cleanup(unblock)
			var first sync.Once
			m.SetAnchorResolver(func(anchor string, now time.Time) (time.Time, bool) {
				if now.Equal(oldTime) {
					first.Do(func() { close(resolving); <-resume })
					if !oldSucceeds {
						return time.Time{}, false
					}
				} else if oldSucceeds {
					return time.Time{}, false
				}
				return luxTestAnchors(anchor, now)
			})
			done := make(chan struct{})
			go func() {
				defer close(done)
				m.luxTick()
			}()
			select {
			case <-resolving:
			case <-time.After(time.Second):
				t.Fatal("first evaluation did not reach the resolver")
			}
			f.clock.Advance(time.Minute)
			m.luxTick()
			newer := st.nudgeTarget
			if oldSucceeds {
				require.Nil(t, newer)
			} else {
				require.NotEmpty(t, newer)
			}
			unblock()
			<-done
			assert.Equal(t, newer, st.nudgeTarget)
			assert.EqualValues(t, 2, st.targetOrdinal)
		})
	}
}
