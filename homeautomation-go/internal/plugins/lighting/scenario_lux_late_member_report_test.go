package lighting

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// User story: "The room turned on by itself and I did not touch the lights. The system must not
// hold the room, even when the bridge tells Home Assistant about the fade in the wrong order."
//
// Invariant: a reading that the plugin's own fade could have produced is not evidence of a
// person, however late it arrives, until luxLateReportWindow after the fade ends. That is: the
// light is on, within the range the fade passed through, and the report arrived before the window
// ended. Report times cannot tell such a late report from a person's change. So when the reading
// is still off the path at the end of the window, the plugin sends its command once more instead
// of holding. The bridge then reports the lights again. A level that stays off the path after
// that re-send holds the room.
//
// Regression: a 7-member light group turned on from off to 69% with a 5 s fade. Every member
// reported 69% 6 s after the command, just after the fade ended. Then the members reported 8%, a
// level from the very start of the fade, one at a time, from 20 s to 2 min after the command, and
// Home Assistant kept that 8%. The first of those reports came after the fade ended, so it
// counted as fresh, and the room held. The lights had reached 69%, and nobody touched them.

// lateMemberTurnOn turns the 7-member test group on from off to 69% with a 5 s fade, sent at t0.
// Every member reports 69% 6 s in, and the group's report follows a second later.
func lateMemberTurnOn(t *testing.T) (*luxFixture, time.Time) {
	t.Helper()
	f, t0 := groupFade(t, &luxCommand{transition: 5 * time.Second, on: true, pct: 69, kelvin: 5000},
		groupMembers, 0, -time.Hour)
	f.advanceTo(t0, 6140*time.Millisecond)
	for _, id := range groupMembers {
		f.setMember(id, 69, f.clock.Now())
	}
	f.advanceTo(t0, 7200*time.Millisecond)
	f.manager.handleCansChange(f.room, f.setGroup(groupMembers))
	require.False(t, f.checking(), "the turn-on report is on the fade path")
	f.env.MockHA.ClearServiceCalls()
	return f, t0
}

// lateMemberReports are the offsets from the command at which each member reports 8%, as in the
// regression: the first at 20 s, the last more than 2 min in.
var lateMemberReports = []time.Duration{
	20180 * time.Millisecond, 29130 * time.Millisecond, 33730 * time.Millisecond, 38330 * time.Millisecond,
	45190 * time.Millisecond, 99330 * time.Millisecond, 123520 * time.Millisecond,
}

// membersReportEarlyFadeLevel plays the late reports: one member after another reports 8%.
// Lux ticks fall between them and are skipped while the check waits.
func membersReportEarlyFadeLevel(t *testing.T, f *luxFixture, t0 time.Time) {
	t.Helper()
	for i, at := range lateMemberReports {
		f.memberReport(t0, at, groupMembers[len(groupMembers)-1-i], 8, groupMembers)
		if i == 0 {
			require.True(t, f.checking(), "the group's average is off the path, so a check starts")
		}
		f.manager.luxTick()
		assert.False(t, f.manager.luxHeld(f.room), "a level the fade passed through is not enough to hold (at %s)", at)
		assert.Empty(t, f.lightCalls(), "no command while the check waits (at %s)", at)
	}
}

// lateReportWindowEnd is when the regression's late-report window ends: the 5 s fade plus
// luxLateReportWindow, plus the read interval.
func lateReportWindowEnd() time.Duration {
	return 5*time.Second + luxLateReportWindow + luxHoldConfirmDelay
}

func TestScenario_UserStory_MembersReportingAnEarlyFadeLevelLateDoNotHold(t *testing.T) {
	t.Parallel()
	// GIVEN: the plugin turned the group on to 69%, and every member reported 69%
	t.Log("GIVEN: the plugin turned a 7-member group on to 69% with a 5 s fade")
	f, t0 := lateMemberTurnOn(t)

	// WHEN: the members report 8% one at a time, from 20 s to 2 min after the command, and Home
	// Assistant keeps that level
	t.Log("WHEN: the members report a level from the start of the fade, one at a time, minutes late")
	membersReportEarlyFadeLevel(t, f, t0)
	f.advanceTo(t0, lateReportWindowEnd()-2*luxHoldConfirmDelay)
	assert.True(t, f.checking(), "the check waits out the late-report window")
	assert.Empty(t, f.lightCalls(), "no command while the check waits")
	f.advanceTo(t0, lateReportWindowEnd())

	// THEN: the room is not held. The plugin sends its command once more instead.
	t.Log("THEN: the plugin sends its command again, and the room is not held")
	assert.False(t, f.manager.luxHeld(f.room), "nobody touched the lights")
	assert.False(t, f.holdHelperTurnedOn(), "the hold helper stays off")
	calls := f.lightCalls()
	require.Len(t, calls, 1, "one re-sent command")
	assert.Equal(t, "turn_on", calls[0].Service)
	assert.Equal(t, 69, calls[0].Data["brightness_pct"], "the original target")
	assert.Equal(t, float64(maxReturnHomeTransition), calls[0].Data["transition"], "a short transition")

	// The bridge takes the re-sent command and reports every member at the target.
	f.advanceTo(t0, lateReportWindowEnd()+time.Second)
	for _, id := range groupMembers {
		f.setMember(id, 69, f.clock.Now())
	}
	f.manager.handleCansChange(f.room, f.setGroup(groupMembers))
	f.advanceTo(t0, lateReportWindowEnd()+time.Minute)
	assert.False(t, f.manager.luxHeld(f.room), "the lights are where the plugin put them")
	assert.False(t, f.checking())
	assert.NotContains(t, f.decision(), "held")
}

func TestScenario_UserStory_LevelThatStaysAfterTheResendHolds(t *testing.T) {
	t.Parallel()
	// GIVEN: the same turn-on and late member reports, and the plugin re-sent its command
	t.Log("GIVEN: the members reported 8% after a turn-on to 69%, and the plugin re-sent its command")
	f, t0 := lateMemberTurnOn(t)
	membersReportEarlyFadeLevel(t, f, t0)
	f.advanceTo(t0, lateReportWindowEnd())
	require.Len(t, f.lightCalls(), 1, "one re-sent command")
	require.False(t, f.manager.luxHeld(f.room))
	f.env.MockHA.ClearServiceCalls()

	// WHEN: the lights really are at 8%: after the re-send, every member reports 8% again
	t.Log("WHEN: after the re-send, the members report 8% again")
	f.advanceTo(t0, lateReportWindowEnd()+8*time.Second)
	for _, id := range groupMembers {
		f.setMember(id, 8, f.clock.Now())
	}
	f.manager.handleCansChange(f.room, f.setGroup(groupMembers))
	f.advanceTo(t0, lateReportWindowEnd()+8*time.Second+maxReturnHomeTransition*time.Second+luxLateReportWindow+2*luxHoldConfirmDelay)

	// THEN: the room is held, and the plugin sends nothing more
	t.Log("THEN: the room is held")
	assert.True(t, f.manager.luxHeld(f.room), "a level that stays off the path after the re-send must hold the room")
	assert.True(t, f.holdHelperTurnedOn())
	f.manager.luxTick()
	assert.Empty(t, f.lightCalls(), "no command after the hold")
}

func TestScenario_UserStory_TargetChangeDuringLateReportCheckUsesCurrentTarget(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name         string
		occupied     bool
		changeTarget func(*testing.T, *luxFixture)
		initialScale float64
		oldTarget    float64
		fromTarget   float64
		reportTarget float64
		wantTarget   float64
	}{
		{
			name:     "room becomes unoccupied",
			occupied: true,
			changeTarget: func(t *testing.T, f *luxFixture) {
				require.NoError(t, f.env.StateMgr.SetBool("isKitchenOccupied", false))
				f.manager.handleLuxPresenceChange(f.room, "isKitchenOccupied", true, false)
			},
			initialScale: 0.25,
			oldTarget:    100,
			fromTarget:   31,
			reportTarget: 31,
			wantTarget:   75,
		},
		{
			name:     "room becomes occupied",
			occupied: false,
			changeTarget: func(t *testing.T, f *luxFixture) {
				require.NoError(t, f.env.StateMgr.SetBool("isKitchenOccupied", true))
				f.manager.handleLuxPresenceChange(f.room, "isKitchenOccupied", false, true)
			},
			initialScale: 0.25,
			oldTarget:    36,
			fromTarget:   100,
			reportTarget: 80,
			wantTarget:   72,
		},
		{
			name:     "lux target changes",
			occupied: false,
			changeTarget: func(_ *testing.T, f *luxFixture) {
				f.room.LuxControl.LuxScale = 0.25
				f.manager.luxEvaluate(f.room, "outdoor_lux")
			},
			initialScale: 0.5,
			oldTarget:    75,
			fromTarget:   31,
			reportTarget: 31,
			wantTarget:   50,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// GIVEN: an ambiguous off-path report is waiting out the late-report window.
			t.Log("GIVEN: an ambiguous off-path report is being checked")
			f := newLuxFixture(t, LuxModeActive, false)
			f.room.LuxControl.LuxScale = tt.initialScale
			f.setOutdoor("0")
			f.room.LuxControl.PresenceOverride = &LuxPresenceOverride{
				Variable: "isKitchenOccupied", Phases: []string{"day"}, BrightnessMultiplierPct: 200,
			}
			require.NoError(t, f.env.StateMgr.SetString("dayPhase", "day"))
			require.NoError(t, f.env.StateMgr.SetBool("isKitchenOccupied", tt.occupied))
			t0 := f.clock.Now()
			cmd := &luxCommand{at: t0, transition: luxTransition, on: true, pct: tt.oldTarget, kelvin: 5000,
				fromOn: true, fromPct: tt.fromTarget, fromKelvin: 5000}
			f.manager.luxMu.Lock()
			f.manager.luxRoom(f.room.HueGroup).cmd = cmd
			f.manager.luxMu.Unlock()
			f.clock.Advance(luxTransition + time.Second)
			f.deliver(canReport("on", pct255(tt.reportTarget), 5000))
			require.True(t, f.checking())
			f.env.MockHA.ClearServiceCalls()

			// WHEN: a target-affecting input changes while confirmation is pending.
			t.Log("WHEN: the current target changes before the late-report window expires")
			tt.changeTarget(t, f)
			assert.Empty(t, f.lightCalls(), "the check defers the target change")
			f.advanceTo(t0, luxTransition+luxLateReportWindow+luxHoldConfirmDelay)

			// THEN: the first command resolves toward the current target, never the obsolete target.
			t.Log("THEN: the obsolete target is not re-sent and control converges toward the current target")
			calls := f.lightCalls()
			require.Len(t, calls, 1)
			assert.Equal(t, int(tt.wantTarget), calls[0].Data["brightness_pct"])
			assert.NotEqual(t, int(tt.oldTarget), calls[0].Data["brightness_pct"])
			assert.False(t, f.manager.luxHeld(f.room))
		})
	}
}

func TestScenario_UserStory_LateReportOfTheColorBeforeATurnOnDoesNotHold(t *testing.T) {
	t.Parallel()
	// GIVEN: the plugin turned the cans on from off to 69% at 5000 K with a 5 s fade. The color
	// the lights start the fade from is unknown.
	t.Log("GIVEN: the plugin turned the cans on from off with a 5 s fade")
	f := newLuxFixture(t, LuxModeActive, false)
	t0 := f.clock.Now()
	f.manager.luxMu.Lock()
	f.manager.luxRoom(f.room.HueGroup).cmd = &luxCommand{at: t0, transition: 5 * time.Second, on: true, pct: 69, kelvin: 5000}
	f.manager.luxMu.Unlock()
	f.env.MockHA.ClearServiceCalls()

	// WHEN: 30 s in, a late report shows the target brightness at the color the lights had before
	// they turned on, and nothing newer arrives
	t.Log("WHEN: a late report shows the color from before the turn-on")
	f.advanceTo(t0, 30*time.Second)
	f.deliver(canReport("on", pct255(69), 3000))
	require.True(t, f.checking(), "the color is off the commanded one")
	f.waitOutLateReports(t)

	// THEN: the room is not held. The plugin sends its command once more instead.
	t.Log("THEN: the room is not held and the command is sent again")
	assert.False(t, f.manager.luxHeld(f.room), "the fade started from an unknown color, so it could explain this one")
	calls := f.lightCalls()
	require.Len(t, calls, 1, "one re-sent command")
	assert.Equal(t, 5000, calls[0].Data["color_temp_kelvin"], "the original target")
}

func TestLux_AmbiguousReadingDoesNotHoldWhenThePluginCannotResend(t *testing.T) {
	t.Parallel()
	// GIVEN: a check waits on a reading the fade could explain
	f, t0 := staleReportFade(t)
	f.report(t0, 22*time.Second, 78)
	require.True(t, f.checking())
	f.env.MockHA.ClearServiceCalls()

	// WHEN: the room leaves active mode before the late-report window ends
	f.manager.luxMu.Lock()
	f.room.LuxControl.Mode = LuxModeLogOnly
	f.manager.luxMu.Unlock()
	f.advanceTo(t0, luxTransition+luxLateReportWindow+10*time.Second)

	// THEN: the check clears without holding, and nothing is sent
	assert.False(t, f.checking())
	assert.False(t, f.manager.luxHeld(f.room), "an ambiguous reading never holds on its own")
	assert.Empty(t, f.lightCalls())
	assert.False(t, f.holdHelperTurnedOn())
}
