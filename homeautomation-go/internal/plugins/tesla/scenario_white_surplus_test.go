package tesla

import (
	"testing"
	"time"

	teslaapi "homeautomation/internal/tesla"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sunnyHouse drives a plugged-in car at white through changing sun. The house
// meter includes the car's draw, but only from the next Powerwall reading on.
type sunnyHouse struct {
	car       *fakeCar
	clock     *scenarioClock
	cloud     *fakePowerwallCloud
	m         *Manager
	scheduled []time.Duration
}

func newSunnyHouse() *sunnyHouse {
	h := &sunnyHouse{
		car:   newFakeCar(60),
		clock: &scenarioClock{now: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)},
		cloud: &fakePowerwallCloud{},
	}
	h.car.set(func(c *fakeCar) { c.online, c.amps, c.maxAmps = true, 32, 32 })
	h.m = startApp(h.car, &fakeLevels{level: "white"}, h.clock)
	h.m.powerwall = h.cloud
	h.m.cfg.EnergySiteIDs = []int64{1}
	h.m.schedulePoll = func(d time.Duration) { h.scheduled = append(h.scheduled, d) }
	return h
}

// minute reads the Powerwall, polls the car, and runs every verification poll
// the plugin asks for. Those polls see the same Powerwall reading, which
// predates the command they verify. surplus excludes the car's own draw.
func (h *sunnyHouse) minute(surplus float64) {
	h.readPowerwall(surplus)
	h.scheduled = nil
	h.m.Poll()
	h.runScheduledPolls()
}

func (h *sunnyHouse) readPowerwall(surplus float64) {
	const otherLoad = 1000.0
	h.clock.advance(time.Minute)
	draw := 0.0
	if h.car.isCharging() {
		draw = float64(h.car.chargingAmps() * chargingSupplyVolts)
	}
	h.cloud.mu.Lock()
	h.cloud.status = teslaapi.SiteLiveStatus{
		SolarPower: surplus + otherLoad, LoadPower: otherLoad + draw, PercentageCharged: 85,
	}
	h.cloud.mu.Unlock()
	h.m.PollPowerwall()
}

func (h *sunnyHouse) runScheduledPolls() {
	for i := 0; i < 3 && len(h.scheduled) > 0; i++ {
		h.clock.advance(h.scheduled[0])
		h.scheduled = nil
		h.m.Poll()
	}
}

func TestScenario_TeslaCharging_WhiteUsesPartialSurplus(t *testing.T) {
	t.Log("GIVEN: energy is white and a 32 A car is plugged in, stopped, above its reserve")
	h := newSunnyHouse()
	h.minute(1000)
	require.True(t, h.m.charge.heldVerified, "surplus below the floor must leave a verified hold")
	require.Empty(t, h.car.sent(), "the forecast alone must not start charging")

	t.Log("WHEN: a Powerwall update reports 5 kW of surplus without a forecast change")
	h.readPowerwall(5000)
	require.Len(t, h.scheduled, 1, "partial surplus must schedule a vehicle recheck")
	h.runScheduledPolls()

	t.Log("THEN: the car charges at the highest 8 A step that the surplus covers")
	require.True(t, h.car.isCharging(), "white must not charge less than green under the same surplus")
	assert.Equal(t, 16, h.car.chargingAmps())
	assert.Equal(t, []string{"amps=16", "start"}, h.car.sent())

	t.Log("WHEN: the sun gets brighter soon after the current was set")
	for i := 0; i < 10; i++ {
		h.minute(9000)
	}
	t.Log("THEN: the current does not chase the sun")
	assert.Len(t, h.car.sent(), 2, "a raise inside the interval must not send a paid command")

	t.Log("WHEN: the brighter sun lasts")
	for i := 0; i < 10; i++ {
		h.minute(9000)
	}
	t.Log("THEN: one command raises the current to the maximum")
	assert.Equal(t, []string{"amps=16", "start", "amps=32"}, h.car.sent())

	t.Log("WHEN: the surplus falls back to 5 kW")
	h.minute(5000)
	t.Log("THEN: the current drops at once, and the older house reading does not cause a false stop")
	assert.Equal(t, []string{"amps=16", "start", "amps=32", "amps=16"}, h.car.sent())
	h.minute(5000)
	assert.Len(t, h.car.sent(), 4, "steady sun must not send another command")

	t.Log("WHEN: the surplus falls below the 8 A floor")
	h.minute(1000)
	t.Log("THEN: charging stops")
	assert.False(t, h.car.isCharging())
}

func TestScenario_TeslaCharging_WhitePassingCloudsSendFewCommands(t *testing.T) {
	t.Log("GIVEN: energy is white and the car charges from surplus")
	h := newSunnyHouse()
	h.minute(9000)
	before := len(h.car.sent())

	t.Log("WHEN: clouds move the surplus between two charging steps every minute for an hour")
	for i := 0; i < 30; i++ {
		h.minute(5000)
		h.minute(9000)
	}

	t.Log("THEN: at most one raise per interval, each followed by one drop")
	assert.True(t, h.car.isCharging())
	assert.LessOrEqual(t, len(h.car.sent())-before, 10)
}
