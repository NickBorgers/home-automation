package roompresence

import (
	"context"
	"testing"
	"time"

	"homeautomation/internal/ha"
	"homeautomation/internal/state"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func TestOffDelay_OnIsImmediate(t *testing.T) {
	d := newOffDelay(30*time.Second, nil)
	assert.Equal(t, map[string]bool{"isAOccupied": false}, d.apply(at(0), map[string]bool{"isAOccupied": false}, nil))
	assert.Equal(t, map[string]bool{"isAOccupied": true}, d.apply(at(1), map[string]bool{"isAOccupied": true}, nil))
	assert.Nil(t, d.pending())
}

func TestOffDelay_ShortOffIsSuppressed(t *testing.T) {
	d := newOffDelay(30*time.Second, nil)
	d.apply(at(0), map[string]bool{"isAOccupied": true}, nil)

	assert.True(t, d.apply(at(1), map[string]bool{"isAOccupied": false}, nil)["isAOccupied"])
	assert.Equal(t, map[string]time.Time{"isAOccupied": at(31)}, d.pending())
	assert.True(t, d.apply(at(20), map[string]bool{"isAOccupied": false}, nil)["isAOccupied"])
	assert.Equal(t, map[string]time.Time{"isAOccupied": at(31)}, d.pending(), "the deadline counts from the first off")

	// On again during the pending off cancels it.
	assert.True(t, d.apply(at(25), map[string]bool{"isAOccupied": true}, nil)["isAOccupied"])
	assert.Nil(t, d.pending())

	// The next off waits the whole delay again.
	assert.True(t, d.apply(at(40), map[string]bool{"isAOccupied": false}, nil)["isAOccupied"])
	assert.True(t, d.apply(at(69), map[string]bool{"isAOccupied": false}, nil)["isAOccupied"])
	assert.False(t, d.apply(at(70), map[string]bool{"isAOccupied": false}, nil)["isAOccupied"])
	assert.Nil(t, d.pending())
}

func TestOffDelay_ZeroPassesEveryValue(t *testing.T) {
	d := newOffDelay(0, nil)
	for i, v := range []bool{true, false, true, false} {
		assert.Equal(t, v, d.apply(at(float64(i)), map[string]bool{"isAOccupied": v}, nil)["isAOccupied"])
		assert.Nil(t, d.pending())
	}
	d.hold(at(5), "isAOccupied")
	assert.False(t, d.apply(at(5), map[string]bool{"isAOccupied": false}, nil)["isAOccupied"], "hold does nothing at 0")
}

func TestOffDelay_OutputsAreIndependent(t *testing.T) {
	d := newOffDelay(30*time.Second, nil)
	d.apply(at(0), map[string]bool{"isAOccupied": true, "isBOccupied": false}, nil)
	got := d.apply(at(1), map[string]bool{"isAOccupied": false, "isBOccupied": true}, nil)
	assert.Equal(t, map[string]bool{"isAOccupied": true, "isBOccupied": true}, got)
	got = d.apply(at(31), map[string]bool{"isAOccupied": false, "isBOccupied": true}, nil)
	assert.Equal(t, map[string]bool{"isAOccupied": false, "isBOccupied": true}, got)
}

func TestOffDelay_HoldStartsAPendingOff(t *testing.T) {
	d := newOffDelay(30*time.Second, nil)
	d.hold(at(0), "isAOccupied")
	assert.True(t, d.apply(at(1), map[string]bool{"isAOccupied": false}, nil)["isAOccupied"])
	assert.Equal(t, map[string]time.Time{"isAOccupied": at(30)}, d.pending())
	assert.False(t, d.apply(at(30), map[string]bool{"isAOccupied": false}, nil)["isAOccupied"])
}

func TestConfig_OutputOffDelay(t *testing.T) {
	cfg, err := ParseConfig([]byte("room_presence:\n  areas: {a: {}}\n"))
	require.NoError(t, err)
	assert.Zero(t, cfg.OutputOffDelay, "off by default")

	cfg, err = ParseConfig([]byte("room_presence:\n  output_off_delay: 30s\n  areas: {a: {}}\n"))
	require.NoError(t, err)
	assert.Equal(t, 30*time.Second, cfg.OutputOffDelay)

	_, err = ParseConfig([]byte("room_presence:\n  output_off_delay: -1s\n  areas: {a: {}}\n"))
	assert.ErrorContains(t, err, "output_off_delay must not be negative")
}

const offDelayConfig = `room_presence:
  output_off_delay: 30s
  areas:
    a: {seen: true, neighbors: [b]}
    b: {seen: true}
  outputs:
    isAOccupied: [a]
`

// offDelayManager is a log_only manager for two neighbor areas a and b, with a clock the test sets.
type offDelayManager struct {
	t     *testing.T
	m     *Manager
	clock time.Time
	logs  *observer.ObservedLogs
	// entered lists the zones each track has entered, in order, for walk and end.
	entered map[string][]string
}

func newOffDelayManager(t *testing.T, delay time.Duration) *offDelayManager {
	t.Helper()
	cfg, err := ParseConfig([]byte(offDelayConfig))
	require.NoError(t, err)
	cfg.OutputOffDelay = delay
	mockHA := ha.NewMockClient()
	sm := state.NewManager(mockHA, zap.NewNop(), false)
	core, logs := observer.New(zap.InfoLevel)
	m := NewManager(context.Background(), mockHA, sm, cfg, "", zap.New(core), false, nil)
	o := &offDelayManager{t: t, m: m, clock: t0, logs: logs, entered: map[string][]string{}}
	m.now = func() time.Time { return o.clock }
	return o
}

// at sets the clock to sec seconds after t0.
func (o *offDelayManager) at(sec float64) *offDelayManager {
	o.clock = at(sec)
	return o
}

// in sends an update for one track that has entered both areas and is now in area.
func (o *offDelayManager) in(area string) {
	o.m.handleMQTT(frigateEvent(o.t, "update", "p", "cam", []string{"a", "b"}, area))
}

func (o *offDelayManager) tick() { o.m.apply(func(t *Tracker, now time.Time) { t.Tick(now) }) }

func (o *offDelayManager) output() bool {
	return o.m.GetShadowState().Outputs.Outputs["isAOccupied"]
}

func (o *offDelayManager) changes() []bool {
	var out []bool
	for _, e := range o.logs.FilterMessage("Room presence output changed").All() {
		out = append(out, e.ContextMap()["value"].(bool))
	}
	return out
}

func TestManager_OffDelayEndsOnTickWithoutEvents(t *testing.T) {
	o := newOffDelayManager(t, 30*time.Second)
	o.at(0).in("a")
	require.True(t, o.m.Occupied("a"))
	assert.True(t, o.output(), "on is immediate")

	o.at(1).in("b")
	require.False(t, o.m.Occupied("a"), "area occupancy is not delayed")
	assert.True(t, o.output())
	assert.Equal(t, map[string]time.Time{"isAOccupied": at(31)}, o.m.GetShadowState().Outputs.PendingOff)

	// No Frigate event from here on: only ticks.
	o.at(30.9).tick()
	assert.True(t, o.output())
	o.at(31.4).tick()
	assert.False(t, o.output(), "the first tick after the deadline ends the pending off")
	assert.Nil(t, o.m.GetShadowState().Outputs.PendingOff)
	assert.Equal(t, []bool{true, false}, o.changes())
}

func TestManager_OffDelayShortGapIsSuppressed(t *testing.T) {
	o := newOffDelayManager(t, 30*time.Second)
	o.at(0).in("a")
	for sec := 1.0; sec < 60; sec += 2 { // back and forth across the border, a second in each area
		o.at(sec).in("b")
		o.at(sec + 0.5).tick()
		assert.True(t, o.output())
		o.at(sec + 1).in("a")
		assert.Nil(t, o.m.GetShadowState().Outputs.PendingOff, "on cancels the pending off")
	}
	assert.Equal(t, []bool{true}, o.changes())
}

func TestManager_OffDelayZeroKeepsOldBehaviour(t *testing.T) {
	o := newOffDelayManager(t, 0)
	o.at(0).in("a")
	o.at(1).in("b")
	assert.False(t, o.output())
	assert.Nil(t, o.m.GetShadowState().Outputs.PendingOff)
	o.at(2).in("a")
	assert.Equal(t, []bool{true, false, true}, o.changes())
}

func TestManager_OffDelayActiveWritesOffAfterDelay(t *testing.T) {
	cfg := exampleConfig(t)
	cfg.Mode = ModeActive
	cfg.OutputOffDelay = 30 * time.Second
	m, _, sm := newTestManager(t, cfg, false)
	clock := t0
	m.now = func() time.Time { return clock }
	value := func() bool {
		v, err := sm.GetBool("isKitchenOccupied")
		require.NoError(t, err)
		return v
	}

	m.handleMQTT(frigateEvent(t, "update", "p", "cam_kitchen", []string{"kitchen_to_hall", "kitchen"}, "kitchen"))
	require.True(t, m.Occupied("kitchen"))
	assert.True(t, value(), "on is written at once")

	clock = at(1)
	m.handleMQTT(frigateEvent(t, "update", "p", "cam_kitchen", []string{"kitchen_to_hall", "kitchen", "lounge"}, "lounge"))
	require.False(t, m.Occupied("kitchen"))
	assert.True(t, value())

	clock = at(29)
	m.apply(func(t *Tracker, now time.Time) { t.Tick(now) })
	assert.True(t, value())
	clock = at(31)
	m.apply(func(t *Tracker, now time.Time) { t.Tick(now) })
	assert.False(t, value(), "off is written after the delay")
}

func TestManager_OffDelayHoldsAnOutputThatWasOnAtStartup(t *testing.T) {
	cfg := exampleConfig(t)
	cfg.Mode = ModeActive
	cfg.OutputOffDelay = 30 * time.Second
	m, mockHA, sm := newTestManager(t, cfg, false)
	mockHA.SetState("input_boolean.kitchen_occupied", "on", nil)
	require.NoError(t, sm.SyncFromHA())
	clock := t0
	m.now = func() time.Time { return clock }

	require.NoError(t, m.Start())
	defer m.Stop()
	assert.True(t, m.GetShadowState().Outputs.Outputs["isKitchenOccupied"])
	assert.Equal(t, map[string]time.Time{"isKitchenOccupied": at(30)}, m.GetShadowState().Outputs.PendingOff)

	// The person is found again within the delay: the output never turns off.
	clock = at(5)
	m.handleMQTT(frigateEvent(t, "update", "p", "cam_kitchen", []string{"kitchen_to_hall", "kitchen"}, "kitchen"))
	require.True(t, m.Occupied("kitchen"))
	clock = at(40)
	m.apply(func(t *Tracker, now time.Time) { t.Tick(now) })
	v, err := sm.GetBool("isKitchenOccupied")
	require.NoError(t, err)
	assert.True(t, v)
	assert.Nil(t, m.GetShadowState().Outputs.PendingOff)
}

func TestManager_OffDelayLogOnlyIgnoresHelperAtStartup(t *testing.T) {
	cfg := exampleConfig(t)
	cfg.OutputOffDelay = 30 * time.Second
	m, mockHA, sm := newTestManager(t, cfg, false)
	mockHA.SetState("input_boolean.kitchen_occupied", "on", nil)
	require.NoError(t, sm.SyncFromHA())

	require.NoError(t, m.Start())
	defer m.Stop()
	assert.False(t, m.GetShadowState().Outputs.Outputs["isKitchenOccupied"])
	assert.Nil(t, m.GetShadowState().Outputs.PendingOff)
}

func TestConfig_OutputClearAfter(t *testing.T) {
	cfg, err := ParseConfig([]byte(clearAfterConfig))
	require.NoError(t, err)
	assert.Equal(t, map[string]time.Duration{"isAOccupied": 10 * time.Second}, cfg.OutputClearAfter)

	cases := map[string]struct{ yml, msg string }{
		"not an output": {
			"room_presence:\n  areas: {a: {seen: true}}\n  output_clear_after: {isAOccupied: 1m}\n",
			"not an output"},
		"zero": {
			"room_presence:\n  areas: {a: {seen: true}}\n  outputs: {isAOccupied: [a]}\n" +
				"  output_clear_after: {isAOccupied: 0s}\n",
			"must be positive"},
		"unseen area": {
			"room_presence:\n  areas: {a: {seen: false}}\n  outputs: {isAOccupied: [a]}\n" +
				"  output_clear_after: {isAOccupied: 1m}\n",
			"must be seen"},
		"bed sensor": {
			"room_presence:\n  areas: {a: {seen: true, bed_sensors: [b.bed]}}\n  outputs: {isAOccupied: [a]}\n" +
				"  output_clear_after: {isAOccupied: 1m}\n",
			"no bed_sensors or presence_sensors"},
		"presence sensor": {
			"room_presence:\n  areas: {a: {seen: true, presence_sensors: [i.dnd]}}\n  outputs: {isAOccupied: [a]}\n" +
				"  output_clear_after: {isAOccupied: 1m}\n",
			"no bed_sensors or presence_sensors"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := ParseConfig([]byte(c.yml))
			assert.ErrorContains(t, err, c.msg)
		})
	}
}

// clearAfterConfig gives isAOccupied, over areas a and b, a 10 s clear. isCOccupied keeps the 30 s off delay.
const clearAfterConfig = `room_presence:
  output_off_delay: 30s
  camera_heartbeat_timeout: 5s
  output_clear_after: {isAOccupied: 10s}
  areas:
    a: {seen: true, idle_limit: 5m, neighbors: [b, c]}
    b: {seen: true, idle_limit: 5m, neighbors: [c]}
    c: {seen: true, idle_limit: 5m}
  outputs:
    isAOccupied: [a, b]
    isCOccupied: [c]
`

func newClearAfterManager(t *testing.T) *offDelayManager {
	t.Helper()
	o := newOffDelayManager(t, 30*time.Second)
	cfg, err := ParseConfig([]byte(clearAfterConfig))
	require.NoError(t, err)
	o.m.cfg = cfg
	o.m.tracker = NewTracker(cfg)
	o.m.offDelay = newOffDelay(cfg.OutputOffDelay, cfg.OutputClearAfter)
	// Two people are home, so a track is a person from its first message.
	o.m.apply(func(t *Tracker, now time.Time) { t.SetPeople(now, 2, false, true) })
	return o
}

// walk sends an update for track id, which is now in area.
func (o *offDelayManager) walk(id, area string) { o.send("update", id, area) }

// end sends Frigate's end for track id in area.
func (o *offDelayManager) end(id, area string) { o.send("end", id, area) }

func (o *offDelayManager) send(typ, id, area string) {
	entered := o.entered[id]
	if len(entered) == 0 || entered[len(entered)-1] != area {
		entered = append(entered, area)
		o.entered[id] = entered
	}
	o.m.handleMQTT(frigateEvent(o.t, typ, id, "cam", entered, area))
}

func (o *offDelayManager) value(key string) bool { return o.m.GetShadowState().Outputs.Outputs[key] }

func TestManager_ClearAfterEndsOutputButKeepsToken(t *testing.T) {
	o := newClearAfterManager(t)
	o.at(0).walk("p", "a")
	assert.True(t, o.value("isAOccupied"), "on is immediate")
	o.at(1).end("p", "a")
	require.True(t, o.m.Occupied("a"), "Frigate lost a person who stands still: the token stays")

	o.at(10.9).tick()
	assert.True(t, o.value("isAOccupied"))
	assert.Equal(t, map[string]time.Time{"isAOccupied": at(11)}, o.m.GetShadowState().Outputs.PendingOff)
	assert.Equal(t, map[string]time.Time{"isAOccupied": at(1)}, o.m.GetShadowState().Outputs.OutputLastEvidence)
	o.at(11.4).tick()
	assert.False(t, o.value("isAOccupied"), "off at the clear, without the off delay after it")
	assert.True(t, o.m.Occupied("a"), "the token stays until its idle limit")
	assert.Nil(t, o.m.GetShadowState().Outputs.PendingOff)
}

func TestManager_ClearAfterCountsFromLastEvidenceInAnyArea(t *testing.T) {
	o := newClearAfterManager(t)
	o.at(0).walk("p", "a")
	o.at(5).walk("p", "b")
	o.at(8).end("p", "b")

	o.at(10.5).tick()
	assert.True(t, o.value("isAOccupied"), "the person was seen in b after a")
	o.at(17.9).tick()
	assert.True(t, o.value("isAOccupied"))
	o.at(18.4).tick()
	assert.False(t, o.value("isAOccupied"))
}

func TestManager_ClearAfterStillPersonWithUpdatesStaysOn(t *testing.T) {
	o := newClearAfterManager(t)
	o.at(0).walk("p", "a")
	// Frigate updates a person who sits still now and then. Each update is a new sighting.
	for sec := 8.0; sec <= 40; sec += 8 {
		o.at(sec).walk("p", "a")
		o.at(sec + 7.9).tick()
		assert.True(t, o.value("isAOccupied"))
	}
	assert.Equal(t, []bool{true}, o.changes())
}

func TestManager_ClearAfterCountsFromLastUpdateOfHeldTrack(t *testing.T) {
	o := newClearAfterManager(t)
	o.at(0).walk("p", "a")
	o.at(3).walk("p", "a")
	// No more updates and no end. The track stays open until track_silence_timeout, but that is not a sighting.
	o.at(12.9).tick()
	assert.True(t, o.value("isAOccupied"))
	assert.Equal(t, map[string]time.Time{"isAOccupied": at(13)}, o.m.GetShadowState().Outputs.PendingOff)
	o.at(13.4).tick()
	assert.False(t, o.value("isAOccupied"), "off 10 s after the last update")
	assert.Len(t, o.m.GetShadowState().Outputs.ActiveTracks, 1, "the track is still open")
}

func TestManager_ClearAfterSeenAgainCancelsTheClear(t *testing.T) {
	o := newClearAfterManager(t)
	o.at(0).walk("p", "a")
	o.at(1).end("p", "a")
	o.at(8).walk("q", "a")
	assert.Equal(t, map[string]time.Time{"isAOccupied": at(18)}, o.m.GetShadowState().Outputs.PendingOff)
	o.at(9).end("q", "a")
	o.at(18.9).tick()
	assert.True(t, o.value("isAOccupied"), "the clear counts from the new sighting")
	o.at(19.4).tick()
	assert.False(t, o.value("isAOccupied"))
	assert.Equal(t, []bool{true, false}, o.changes())
}

func TestManager_ClearAfterHoldsAfterPersonWalksOut(t *testing.T) {
	o := newClearAfterManager(t)
	o.at(0).walk("p", "a")
	o.at(2).walk("p", "c")
	require.False(t, o.m.Occupied("a"))
	assert.True(t, o.value("isAOccupied"))
	assert.Equal(t, map[string]time.Time{"isAOccupied": at(10)}, o.m.GetShadowState().Outputs.PendingOff,
		"the clear counts from the last sighting in a")
	o.at(10.4).tick()
	assert.False(t, o.value("isAOccupied"))
}

func TestManager_ClearAfterLeavesOtherOutputsOnOffDelay(t *testing.T) {
	o := newClearAfterManager(t)
	o.at(0).walk("p", "c")
	o.at(1).walk("p", "a")
	require.False(t, o.m.Occupied("c"))
	o.at(30).walk("p", "a") // still seen in a
	o.at(30.9).tick()
	assert.True(t, o.value("isCOccupied"), "output_off_delay still holds an output without output_clear_after")
	o.at(31.4).tick()
	assert.False(t, o.value("isCOccupied"))
	assert.True(t, o.value("isAOccupied"), "the person is still seen in a")
}

func TestManager_ClearAfterWaitsWhileCameraIsOffline(t *testing.T) {
	o := newClearAfterManager(t)
	heartbeat := ha.MQTTMessage{Topic: "frigate/cam/status/detect", Payload: "online"}
	o.at(0).m.handleMQTT(heartbeat)
	o.walk("p", "a")
	o.at(1).end("p", "a")

	o.at(6).tick() // no heartbeat for camera_heartbeat_timeout: a, where the camera saw the person, is unknown
	o.at(20).tick()
	assert.True(t, o.value("isAOccupied"), "a token in an unknown area counts as seen")
	assert.Nil(t, o.m.GetShadowState().Outputs.PendingOff)

	for _, sec := range []float64{21, 25, 29} { // the camera is back and stays online
		o.at(sec).m.handleMQTT(heartbeat)
	}
	o.at(29.9).tick()
	assert.True(t, o.value("isAOccupied"))
	o.at(30.4).tick()
	assert.False(t, o.value("isAOccupied"), "the clear counts from the last tick that found the area unknown")
}

func TestManager_ClearAfterHoldsAnOutputThatWasOnAtStartup(t *testing.T) {
	cfg := exampleConfig(t)
	cfg.Mode = ModeActive
	cfg.OutputClearAfter = map[string]time.Duration{"isKitchenOccupied": 30 * time.Second}
	m, mockHA, sm := newTestManager(t, cfg, false)
	mockHA.SetState("input_boolean.kitchen_occupied", "on", nil)
	require.NoError(t, sm.SyncFromHA())
	clock := t0
	m.now = func() time.Time { return clock }

	require.NoError(t, m.Start())
	defer m.Stop()
	assert.True(t, m.GetShadowState().Outputs.Outputs["isKitchenOccupied"])
	assert.Equal(t, map[string]time.Time{"isKitchenOccupied": at(30)}, m.GetShadowState().Outputs.PendingOff)

	clock = at(30)
	m.apply(func(t *Tracker, now time.Time) { t.Tick(now) })
	v, err := sm.GetBool("isKitchenOccupied")
	require.NoError(t, err)
	assert.False(t, v, "nobody was found again: off once the clear is over")
}
