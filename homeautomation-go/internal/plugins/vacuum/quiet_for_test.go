package vacuum

import (
	"testing"

	"homeautomation/internal/housemap"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSchedulerQuietForUnknownArea(t *testing.T) {
	e := newSchedEnv(t, ModeActive, func(cfg *SchedulerConfig, _ *housemap.Map) {
		r := cfg.Rooms["pantry"]
		r.QuietFor = []string{"lounge", "attic"}
		cfg.Rooms["pantry"] = r
	})
	e.start()
	o := e.sched()
	require.NotNil(t, o)
	assert.False(t, o.Configured)
	assert.Equal(t, `scheduler.rooms.pantry.quiet_for: area "attic" is not an area in the house map`, o.Reason)
	assert.Empty(t, e.robot.Commands())
}

func TestSchedulerQuietForAreaIsNotARoomName(t *testing.T) {
	// bed and bath are rooms of area suite: the area name is valid, the room names are not.
	e := newSchedEnv(t, ModeActive, func(cfg *SchedulerConfig, _ *housemap.Map) {
		r := cfg.Rooms["office"]
		r.QuietFor = []string{"suite"}
		cfg.Rooms["office"] = r
	})
	assert.Equal(t, "", e.s.reason)

	e = newSchedEnv(t, ModeActive, func(cfg *SchedulerConfig, _ *housemap.Map) {
		r := cfg.Rooms["office"]
		r.QuietFor = []string{"bed"}
		cfg.Rooms["office"] = r
	})
	assert.Contains(t, e.s.reason, `area "bed" is not an area in the house map`)
}

func TestLoadConfigQuietFor(t *testing.T) {
	cfg := loadConfigText(t, `
vacuum:
  scheduler:
    mode: log_only
    valetudo_url: http://robot.test
    rooms:
      pantry: {segment_id: "2", full: 48h, quiet_for: [lounge, family]}
`)
	sc := cfg.Vacuum.Scheduler
	require.NoError(t, sc.Err)
	assert.Equal(t, []string{"lounge", "family"}, sc.Rooms["pantry"].QuietFor)
}
