package vacuum

import (
	"testing"
	"time"

	"homeautomation/internal/housemap"
	"homeautomation/internal/shadowstate"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The test house: the dock is in the mud room. mud - pantry - kitchen - family are joined by doors; the
// lounge is behind a door from the pantry; bed is behind doors from the pantry and the office.

func (e *schedEnv) proximity() *shadowstate.VacuumProximity {
	e.t.Helper()
	p := e.sched().Proximity
	require.NotNil(e.t, p)
	return p
}

func (e *schedEnv) listener(source string) *shadowstate.VacuumListener {
	for _, l := range e.proximity().Listeners {
		if l.Source == source {
			return &l
		}
	}
	return nil
}

func (e *schedEnv) verdict(room string) shadowstate.VacuumRoomVerdict {
	e.t.Helper()
	for _, v := range e.proximity().Rooms {
		if v.Room == room {
			return v
		}
	}
	require.Failf(e.t, "no verdict", "%s", room)
	return shadowstate.VacuumRoomVerdict{}
}

// home makes the household awake: someone is home and not everyone is asleep.
func (e *schedEnv) home() {
	require.NoError(e.t, e.sm.SetBool("isAnyoneHome", true))
}

var allTestRooms = []string{"bath", "bed", "kitchen", "lounge", "mud", "office", "pantry"}

func TestProximityShadowVariableListenerWithOffDelay(t *testing.T) {
	e := newSchedEnv(t, ModeActive, func(cfg *SchedulerConfig, _ *housemap.Map) {
		cfg.Listeners = []ListenerConfig{{Variable: "isTVPlaying", Value: true, Areas: []string{"lounge"},
			OffDelay: 2 * time.Minute}}
	})
	e.start()
	e.home()
	e.tick()
	assert.Equal(t, ControlLegacy, e.proximity().Control)
	assert.Equal(t, HouseholdAwake, e.proximity().HouseholdState)
	assert.Empty(t, e.proximity().Listeners)
	assert.Equal(t, allTestRooms, e.proximity().ProximityWouldAllow)
	assert.Equal(t, allTestRooms, e.proximity().LegacyWouldAllow)
	assert.Equal(t, []string{"lounge", "pantry"}, e.proximity().Earshot["lounge"])

	t.Log("the TV plays in the lounge: a trusted listener there hears the lounge and the pantry next door")
	require.NoError(t, e.sm.SetBool("isTVPlaying", true))
	e.markDirty("lounge")
	e.s.TickForTest(true)
	l := e.listener("variable:isTVPlaying")
	require.NotNil(t, l)
	assert.Equal(t, "trusted", l.Confidence)
	assert.True(t, l.Counts)
	assert.Equal(t, []string{"lounge"}, l.Rooms)
	assert.Equal(t, []string{"lounge", "pantry"}, l.Hears)
	assert.Equal(t, []string{"bath", "bed", "kitchen", "mud", "office"}, e.proximity().ProximityWouldAllow)
	assert.Equal(t, "within earshot of variable:isTVPlaying", e.verdict("pantry").Reason)
	assert.Equal(t, allTestRooms, e.proximity().LegacyWouldAllow, "the legacy rules do not know the listener")

	t.Log("the model is shadow only: the legacy plan still holds the lounge")
	assert.Equal(t, []string{"lounge"}, e.sched().Plan.Rooms)

	t.Log("the TV goes off: the listener stays for the off delay")
	require.NoError(t, e.sm.SetBool("isTVPlaying", false))
	e.s.TickForTest(true)
	require.NotNil(t, e.listener("variable:isTVPlaying"))
	e.advance(119 * time.Second)
	require.NotNil(t, e.listener("variable:isTVPlaying"))
	e.advance(time.Second)
	assert.Nil(t, e.listener("variable:isTVPlaying"))
	assert.Equal(t, allTestRooms, e.proximity().ProximityWouldAllow)
	require.NotNil(t, e.verdict("pantry").EligibleSince)
	assert.Equal(t, e.clk.Now(), *e.verdict("pantry").EligibleSince)
}

func TestProximityShadowAwayIgnoresRoomPresence(t *testing.T) {
	e := newSchedEnv(t, ModeActive)
	e.start()
	clearAreas(e.hub, "kitchen")

	t.Log("nobody is home: a token in the kitchen does not count")
	e.tick()
	p := e.proximity()
	assert.Equal(t, HouseholdAway, p.HouseholdState)
	assert.Equal(t, TrustNone, p.CameraTrust)
	l := e.listener("presence:kitchen")
	require.NotNil(t, l)
	assert.Equal(t, "presumed", l.Confidence)
	assert.False(t, l.Counts)
	assert.NotEmpty(t, l.Note)
	assert.Equal(t, allTestRooms, p.ProximityWouldAllow)
	assert.Equal(t, []string{"bath", "bed", "lounge", "mud", "office", "pantry"}, p.LegacyWouldAllow)

	t.Log("someone comes home: the token counts, and blocks the kitchen and the pantry next door")
	e.home()
	e.tick()
	assert.Equal(t, HouseholdAwake, e.proximity().HouseholdState)
	assert.True(t, e.listener("presence:kitchen").Counts)
	assert.Equal(t, []string{"bath", "bed", "lounge", "mud", "office"}, e.proximity().ProximityWouldAllow)

	t.Log("everyone goes to sleep: a presumed token still counts, and the night's rooms are off limits")
	e.cfg.Household.Asleep.OffLimits = []string{"office"}
	require.NoError(t, e.sm.SetBool("isEveryoneAsleep", true))
	e.tick()
	p = e.proximity()
	assert.Equal(t, HouseholdAsleep, p.HouseholdState)
	assert.Equal(t, []string{"office"}, p.OffLimits)
	assert.True(t, e.listener("presence:kitchen").Counts)
	assert.Equal(t, "off limits: the household is asleep", e.verdict("office").Reason)
	assert.Equal(t, []string{"bath", "bed", "lounge", "mud"}, p.ProximityWouldAllow)
}

func TestProximityShadowSleeperIsOffLimitsAndHeard(t *testing.T) {
	e := newSchedEnv(t, ModeActive, func(cfg *SchedulerConfig, _ *housemap.Map) {
		cfg.Sleepers[0].Near = []string{"lounge"}
		r := cfg.Rooms["office"]
		r.IgnoreFor = []string{"suite"}
		cfg.Rooms["office"] = r
	})
	e.start()
	e.home()
	require.NoError(t, e.sm.SetBool("isMasterAsleep", true))
	e.tick()

	p := e.proximity()
	assert.Equal(t, HouseholdAwake, p.HouseholdState, "one sleeper is not the asleep state")
	l := e.listener("sleeper:isMasterAsleep")
	require.NotNil(t, l)
	assert.Equal(t, []string{"bed"}, l.Rooms)
	assert.Equal(t, []string{"bath", "bed", "lounge", "pantry"}, l.Hears,
		"the rooms one door away and the near room, but not the office: ignore_for")
	assert.Equal(t, []string{"bed"}, p.OffLimits, "a sleeper's room is not driven through")
	assert.Equal(t, "off limits: sleeper:isMasterAsleep is asleep there", e.verdict("bed").Reason)
	assert.Equal(t, "within earshot of sleeper:isMasterAsleep", e.verdict("lounge").Reason)
	assert.Equal(t, []string{"kitchen", "mud", "office"}, p.ProximityWouldAllow)
	assert.Equal(t, []string{"kitchen", "mud"}, p.LegacyWouldAllow)
}

func TestProximityShadowTransitThroughOccupied(t *testing.T) {
	for _, transit := range []bool{true, false} {
		e := newSchedEnv(t, ModeActive, func(cfg *SchedulerConfig, _ *housemap.Map) {
			cfg.Presence.TransitThroughOccupied = &transit
			r := cfg.Rooms["kitchen"]
			r.IgnoreFor = []string{"pantry"}
			cfg.Rooms["kitchen"] = r
		})
		e.start()
		e.home()
		clearAreas(e.hub, "pantry")
		e.tick()

		// The kitchen is behind the occupied pantry, and by ignore_for out of its earshot.
		v := e.verdict("kitchen")
		if transit {
			assert.True(t, v.Eligible, "the robot may drive through the occupied pantry")
		} else {
			assert.Equal(t, "way from the dock enters pantry (presence:pantry is there)", v.Reason)
		}
		assert.NotContains(t, e.proximity().LegacyWouldAllow, "kitchen")
	}
}

func TestProximityShadowConfigProblem(t *testing.T) {
	e := newSchedEnv(t, ModeActive, func(cfg *SchedulerConfig, _ *housemap.Map) {
		cfg.Household.Asleep.OffLimits = []string{"attic"}
	})
	e.start()
	e.tick()

	o := e.sched()
	assert.True(t, o.Configured, "a proximity problem does not stop the scheduler")
	p := e.proximity()
	assert.Equal(t, `scheduler.household.asleep.off_limits: "attic" is not a room in the house map`, p.Problem)
	assert.Empty(t, p.Rooms)
	assert.Empty(t, p.ProximityWouldAllow)
	assert.Equal(t, allTestRooms, p.LegacyWouldAllow)
	assert.Contains(t, o.Warnings, "the proximity model is off: "+p.Problem)
}

func TestProximityShadowAwayIgnoresVariableListener(t *testing.T) {
	e := newSchedEnv(t, ModeActive, func(cfg *SchedulerConfig, _ *housemap.Map) {
		cfg.Listeners = []ListenerConfig{{Variable: "isTVPlaying", Value: true, Areas: []string{"lounge"}}}
	})
	e.start()
	require.NoError(t, e.sm.SetBool("isTVPlaying", true))

	t.Log("nobody is home: the playing TV does not put a person in the lounge")
	e.tick()
	assert.Equal(t, HouseholdAway, e.proximity().HouseholdState)
	l := e.listener("variable:isTVPlaying")
	require.NotNil(t, l)
	assert.False(t, l.Counts)
	assert.Equal(t, "nobody is home: a state variable does not put a person there", l.Note)
	assert.Equal(t, allTestRooms, e.proximity().ProximityWouldAllow)

	t.Log("a sleeper still counts while the household is away: it protects its own room")
	require.NoError(t, e.sm.SetBool("isMasterAsleep", true))
	e.tick()
	assert.True(t, e.listener("sleeper:isMasterAsleep").Counts)

	t.Log("someone comes home: the TV counts")
	e.home()
	e.tick()
	assert.True(t, e.listener("variable:isTVPlaying").Counts)
	assert.Equal(t, "within earshot of variable:isTVPlaying", e.verdict("lounge").Reason)
}
