package lighting

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// User story: "The room dimmed itself after everyone left, and nobody touched the lights. The
// system must not hold the room because the bridge reported an earlier step of the dimming late."
//
// Invariant: a reading that any of the plugin's own fades could have produced is not evidence of a
// person while that fade's late-report window is open. This holds for every fade of a
// slew-limited ramp, not only the latest one and the one before it.
//
// Regression: a room's presence boost ended, and the slew limit took the cans down in three
// 60 s fades, one per tick: to 75%, to 50%, then to 26%. The third command went out 1 ms after
// the second fade ended. So the hold check no longer counted the second fade as running. It
// compared readings only with the 50% to 26% fade. Two member bulbs then reported levels from
// the earlier steps, above 55%, and the room held. Nobody had touched the lights.

// rampFades installs the three fades of the regression on the 7-member test group, as the lux loop
// records them. Each fade is sent when the one before it ends. Every member reports 50% when the
// second fade ends. It returns the time the third fade starts.
func rampFades(t *testing.T) (*luxFixture, time.Time) {
	t.Helper()
	f := newLuxFixture(t, LuxModeActive, false)
	t0 := f.clock.Now()
	steps := []struct{ from, to float64 }{{100, 75}, {75, 50}, {50, 26}}
	for i, s := range steps {
		f.advanceTo(t0, time.Duration(i)*luxTransition)
		if i == 2 {
			for _, id := range groupMembers {
				f.setMember(id, 50, f.clock.Now())
			}
			f.setGroup(groupMembers)
		}
		f.manager.luxMu.Lock()
		f.manager.luxRoom(f.room.HueGroup).pushLuxCommand(&luxCommand{at: f.clock.Now(), transition: luxTransition,
			on: true, pct: s.to, kelvin: 5000, fromOn: true, fromPct: s.from, fromKelvin: 5000}, f.clock.Now())
		f.manager.luxMu.Unlock()
	}
	f.env.MockHA.ClearServiceCalls()
	return f, t0.Add(2 * luxTransition)
}

func TestScenario_UserStory_LateReportOfAnEarlierRampStepDoesNotHold(t *testing.T) {
	t.Parallel()
	// GIVEN: the plugin dims the group in three fades, 100% to 75% to 50% to 26%
	t.Log("GIVEN: the plugin dims a 7-member group in three back-to-back fades")
	f, t2 := rampFades(t)

	// WHEN: during the last fade, two members report levels from the first two fades
	t.Log("WHEN: two members report levels from the earlier fades, late")
	f.memberReport(t2, 18*time.Second, groupMembers[6], 70, groupMembers)
	require.True(t, f.checking(), "the group's average is off the path, so a check starts")
	f.memberReport(t2, 28*time.Second, groupMembers[5], 90, groupMembers)
	f.waitOutLateReports(t)

	// THEN: the room is not held. The plugin sends its command once more instead.
	t.Log("THEN: the room is not held, and the plugin sends its command again")
	assert.False(t, f.manager.luxHeld(f.room), "the levels lie on the plugin's own earlier fades")
	assert.False(t, f.holdHelperTurnedOn(), "the hold helper stays off")
	calls := f.lightCalls()
	require.Len(t, calls, 1, "one re-sent command")
	assert.Equal(t, 26, calls[0].Data["brightness_pct"], "the latest target")
}

func TestLux_ReadingOutsideEveryRampStepStillHolds(t *testing.T) {
	t.Parallel()
	// GIVEN: the same three-fade ramp
	f, t2 := rampFades(t)

	// WHEN: during the last fade, members report 3%, below every fade of the ramp
	for i := 2; i < len(groupMembers); i++ {
		f.memberReport(t2, time.Duration(16+i)*time.Second, groupMembers[i], 3, groupMembers)
	}
	f.advanceTo(t2, 30*time.Second)

	// THEN: no fade explains it, so the room holds without waiting
	assert.False(t, f.checking())
	assert.True(t, f.manager.luxHeld(f.room), "no fade of the ramp went below 26%")
	assert.Empty(t, f.lightCalls(), "nothing is re-sent")
}

func TestLux_EarlierFadeStopsExplainingAfterItsLateReportWindow(t *testing.T) {
	t.Parallel()
	// GIVEN: the same three-fade ramp
	f, t2 := rampFades(t)

	// WHEN: the late-report window of the first fade has ended, then a member reports 90%
	f.manager.luxMu.Lock()
	earlier := f.manager.luxRoom(f.room.HueGroup).earlier
	require.Len(t, earlier, 2, "three-fade ramp should leave two entries in earlier")
	first := earlier[1]
	f.manager.luxMu.Unlock()
	f.advanceTo(t2, luxLateReportEnd(first).Sub(t2)+time.Second)
	f.memberReport(t2, luxLateReportEnd(first).Sub(t2)+time.Second, groupMembers[6], 90, groupMembers)
	f.memberReport(t2, luxLateReportEnd(first).Sub(t2)+2*time.Second, groupMembers[5], 90, groupMembers)
	f.advanceTo(t2, luxLateReportEnd(first).Sub(t2)+2*time.Second+2*luxHoldConfirmDelay)

	// THEN: only the first fade passed through 90%, and its reports can no longer arrive, so the
	// room holds
	assert.True(t, f.manager.luxHeld(f.room), "a fade explains a reading only during its own late-report window")
}

func TestLux_PushLuxCommandKeepsFadesUntilTheirLateReportWindowEnds(t *testing.T) {
	t.Parallel()
	st := &luxRoomState{}
	t0 := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	a := &luxCommand{at: t0, transition: luxTransition}
	b := &luxCommand{at: t0.Add(luxTransition), transition: luxTransition}
	c := &luxCommand{at: t0.Add(2 * luxTransition), transition: luxTransition}
	st.pushLuxCommand(a, a.at)
	st.pushLuxCommand(b, b.at)
	st.pushLuxCommand(c, c.at)
	assert.Same(t, c, st.cmd)
	assert.Same(t, b, st.previous)
	assert.Equal(t, []*luxCommand{b, a}, st.earlier, "newest first")

	d := &luxCommand{at: luxLateReportEnd(a), transition: luxTransition}
	st.pushLuxCommand(d, d.at)
	assert.Equal(t, []*luxCommand{c, b}, st.earlier, "a's late-report window has ended")
}
