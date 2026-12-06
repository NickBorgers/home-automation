package vacuum

import (
	"testing"
	"time"

	"homeautomation/internal/housemap"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// In the test house the office is two doors from the bath: bath - bed - office.

func TestComputeRestrictionsSleeperNear(t *testing.T) {
	g := loadTestMap(t).Graph()

	t.Run("a near room is not cleaned but may be driven through", func(t *testing.T) {
		r := ComputeRestrictions(g, nil, []string{"bath"}, map[string]string{"office": "bath"}, nil)
		assert.Equal(t, "near sleeper room bath", r.NoClean["office"])
		assert.NotContains(t, r.NoEnter, "office")
		assert.Equal(t, "next to sleeper room bath", r.NoClean["bed"])
		assert.NotContains(t, r.NoClean, "mud", "rooms beyond the near room are not affected")
	})

	t.Run("a stronger reason wins", func(t *testing.T) {
		r := ComputeRestrictions(g, map[string]bool{"office": true}, []string{"bath"},
			map[string]string{"office": "bath", "bed": "bath"}, nil)
		assert.Equal(t, "area office is occupied or unknown", r.NoClean["office"])
		assert.Equal(t, "next to sleeper room bath", r.NoClean["bed"])
	})
}

func guestNearOffice(cfg *SchedulerConfig, _ *housemap.Map) {
	cfg.Sleepers[1].Near = []string{"office"}
}

func TestSchedulerSleeperNear(t *testing.T) {
	e := newSchedEnv(t, ModeLogOnly, guestNearOffice)
	e.start()
	e.markDirty("office", "kitchen")

	e.s.TickForTest(true)
	assert.Contains(t, e.sched().Plan.Rooms, "office", "with the guest awake the office is cleaned")

	require.NoError(t, e.sm.SetBool("isGuestAsleep", true))
	e.s.TickForTest(true)
	assert.Contains(t, e.sched().Plan.Rooms, "office", "a guest asleep without guests over protects nothing")

	require.NoError(t, e.sm.SetBool("isHaveGuests", true))
	e.s.TickForTest(true)
	p := e.sched().Plan
	assert.Equal(t, []string{"kitchen"}, p.Rooms)
	assert.Contains(t, p.NoClean, "office")
	assert.NotContains(t, p.NoEnter, "office")
	var reasons []string
	for _, sk := range p.Skipped {
		if sk.Room == "office" {
			reasons = append(reasons, sk.Reason)
		}
	}
	assert.Contains(t, reasons, "near sleeper room bath")
}

func TestSchedulerSleeperNearAbortsMidRun(t *testing.T) {
	e := newSchedEnv(t, ModeActive, guestNearOffice)
	require.NoError(t, e.sm.SetBool("isHaveGuests", true))
	e.start()
	e.startRun("office", "kitchen")
	e.moveTo("office", 97)
	e.advance(30 * time.Second)
	e.robot.ClearCommands()

	require.NoError(t, e.sm.SetBool("isGuestAsleep", true))
	e.s.TickForTest(true)
	assert.Equal(t, []string{"/api/v2/robot/capabilities/BasicControlCapability map[action:home]"},
		e.commandPaths())
	assert.Contains(t, e.sched().Run.AbortReason, "near sleeper room bath")
}

func TestSchedulerSleeperNearUnknownRoom(t *testing.T) {
	e := newSchedEnv(t, ModeActive, func(cfg *SchedulerConfig, _ *housemap.Map) {
		cfg.Sleepers[1].Near = []string{"attic"}
	})
	e.start()
	o := e.sched()
	require.NotNil(t, o)
	assert.False(t, o.Configured)
	assert.Equal(t, `sleeper near room "attic" (isGuestAsleep) is not a room in the house map`, o.Reason)
	assert.Empty(t, e.robot.Commands())
}

func TestLoadConfigSleeperNear(t *testing.T) {
	cfg := loadConfigText(t, `
vacuum:
  scheduler:
    mode: log_only
    valetudo_url: http://robot.test
    sleepers:
      - state: isGuestAsleep
        rooms: [guest_room]
        near: [study]
    rooms:
      study: {segment_id: "2", full: 48h}
`)
	sc := cfg.Vacuum.Scheduler
	require.NoError(t, sc.Err)
	require.Len(t, sc.Sleepers, 1)
	assert.Equal(t, []string{"study"}, sc.Sleepers[0].Near)
}
