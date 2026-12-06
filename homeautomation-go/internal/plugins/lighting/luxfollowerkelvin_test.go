package lighting

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Tests for send_kelvin followers: lights with adjustable white that get the curve's color
// temperature with their brightness, even beside brightness-only cans.

func TestLuxFollower_SendKelvinConfigValidation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		follower LuxFollower
		ok       bool
	}{
		{"send_kelvin alone", LuxFollower{Entity: "light.s", Gain: 1, SendKelvin: true}, true},
		{"send_kelvin with cct_curve", LuxFollower{Entity: "light.s", Gain: 1, SendKelvin: true,
			CCTCurve: []StripCCTPoint{{50, 3000}, {100, 4000}}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &HueConfig{
				LuxCurve: luxTestCurve(),
				Rooms: []RoomConfig{{HueGroup: "R", LuxControl: &LuxControlConfig{
					Mode: LuxModeActive, Cans: "light.x", Calibrated: true, Calibration: luxTestCalibration,
					FollowerLights: []LuxFollower{tc.follower},
				}}},
			}
			if tc.ok {
				assert.NoError(t, cfg.validateLux())
			} else {
				assert.Error(t, cfg.validateLux())
			}
		})
	}
}

// A send_kelvin follower is re-sent when only the color temperature moves by at least the minimum
// step, and not for a smaller move.
func TestLuxFollower_SendKelvinResendsOnAColorOnlyChange(t *testing.T) {
	t.Parallel()
	f := newLuxFixture(t, LuxModeActive, false)
	noColorTemp := false
	f.room.LuxControl.ColorTemp = &noColorTemp
	f.room.LuxControl.FollowerLights = []LuxFollower{{Entity: "light.lamp", Gain: 1, SendKelvin: true}}
	m := f.manager
	m.luxMu.Lock()
	st := m.luxRoom(f.room.HueGroup)
	m.luxMu.Unlock()

	drive := func(kelvin int) {
		f.clock.Advance(2 * time.Minute)
		m.luxDriveFollowers(f.room, st, &luxCommand{at: f.clock.Now(), transition: luxTransition, on: true,
			pct: 50, followerKelvin: kelvin})
	}
	drive(3000)
	drive(3000 + minKelvinDelta)
	drive(3000 + minKelvinDelta + 1)

	calls := callsTo(f.env.MockHA, "turn_on", "light.lamp")
	require.Len(t, calls, 2, "the second move is below the minimum step")
	assert.Equal(t, 3000, calls[0].Data["color_temp_kelvin"])
	assert.Equal(t, 3000+minKelvinDelta, calls[1].Data["color_temp_kelvin"])
	assert.Equal(t, 50, calls[1].Data["brightness_pct"])
	assert.Equal(t, 3000+minKelvinDelta,
		m.followerStates(f.room)["light.lamp"].Kelvin, "shadow state shows the commanded Kelvin")
}
