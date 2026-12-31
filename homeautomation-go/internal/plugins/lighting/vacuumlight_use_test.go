package lighting

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"homeautomation/internal/ha"
	"homeautomation/internal/state"
	"homeautomation/pkg/lighthold"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// vacuumLightClient records light commands. before can delay a command or make it fail.
type vacuumLightClient struct {
	ha.HAClient
	mu     sync.Mutex
	calls  []string
	before func(service string) error
	hang   chan error // when set, turn_on waits for its context to end and sends the reason here
}

func (c *vacuumLightClient) CallService(ctx context.Context, _, service string, _ map[string]interface{}) error {
	c.mu.Lock()
	before, hang := c.before, c.hang
	c.mu.Unlock()
	if hang != nil && service == "turn_on" {
		<-ctx.Done()
		hang <- ctx.Err()
		return ctx.Err()
	}
	if before != nil {
		if err := before(service); err != nil {
			return err
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, service)
	return nil
}

func (c *vacuumLightClient) setBefore(f func(string) error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.before = f
}

func (c *vacuumLightClient) count(service string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, s := range c.calls {
		if s == service {
			n++
		}
	}
	return n
}

// newVacuumLightRoom starts a manager with one room, which is off, in the dark. light.can has the given state.
func newVacuumLightRoom(t *testing.T, can string) (*vacuumLightClient, *state.Manager, *Manager) {
	t.Helper()
	mock := ha.NewMockClient()
	mock.SetState("light.can", can, map[string]interface{}{})
	c := &vacuumLightClient{HAClient: mock}
	sm := state.NewManager(mock, zap.NewNop(), false)
	cfg := &HueConfig{Rooms: []RoomConfig{{HueGroup: "Den", HASSAreaID: "den",
		Conditions: []LightingCondition{{Action: "off", Variable: "isAnyoneHomeAndAwake", Value: false},
			{Action: "on", Variable: "isAnyoneHomeAndAwake", Value: true}},
		VacuumLight: &VacuumLightConfig{Areas: []string{"den"}, Lights: []string{"light.can"}, BrightnessPct: 25}}}}
	m := NewManager(context.Background(), c, sm, cfg, zap.NewNop(), false, nil)
	m.areaCacheUpdated = time.Now()
	m.areaEntities = map[string][]string{"den": {"light.can", "light.lamp"}}
	require.NoError(t, sm.SetBool("isAnyoneHome", true))
	require.NoError(t, sm.SetBool("isDarkOutside", true))
	require.NoError(t, sm.SetString("dayPhase", "night"))
	require.NoError(t, m.Start())
	t.Cleanup(m.Stop)
	return c, sm, m
}

const vacuumLightQuiet = 200 * time.Millisecond

func (c *vacuumLightClient) stays(t *testing.T, service string, n int, why string) {
	t.Helper()
	assert.Never(t, func() bool { return c.count(service) != n }, vacuumLightQuiet, 10*time.Millisecond, why)
}

func (c *vacuumLightClient) reaches(t *testing.T, service string, n int) {
	t.Helper()
	require.Eventually(t, func() bool { return c.count(service) == n }, 5*time.Second, 5*time.Millisecond,
		"%s should be called %d times", service, n)
}

// INVARIANT: a light that a person turned on, or that another feature holds, is never dimmed or turned off.
func TestVacuumLight_LeavesUsedLightsAlone(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		state string
		held  bool
	}{"on by hand": {"on", false}, "held": {"off", true}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c, sm, m := newVacuumLightRoom(t, tt.state)
			if tt.held {
				h := lighthold.NewHub()
				h.Hold("light.can", "path", time.Now().Add(time.Hour))
				m.SetLightHolds(h)
			}
			on, off := c.count("turn_on"), c.count("turn_off")
			require.NoError(t, sm.SetString("robotVacuumArea", "den"))
			c.stays(t, "turn_on", on, "the light is in use")
			require.NoError(t, sm.SetString("robotVacuumArea", ""))
			c.stays(t, "turn_off", off, "the light is in use")
		})
	}
}

// INVARIANT: when people get up while the vacuum light is on, the robot leaving does not turn the room off.
func TestVacuumLight_RobotLeavesARoomThatCameOn(t *testing.T) {
	t.Parallel()
	c, sm, m := newVacuumLightRoom(t, "off")
	require.NoError(t, sm.SetString("robotVacuumArea", "den"))
	c.reaches(t, "turn_on", 1)
	require.NoError(t, sm.SetBool("isAnyoneHomeAndAwake", true))
	require.Eventually(t, func() bool {
		action, _ := m.evaluateConditions(&m.config.Rooms[0])
		return action == "on"
	}, 5*time.Second, 5*time.Millisecond)
	off := c.count("turn_off")
	require.NoError(t, sm.SetString("robotVacuumArea", ""))
	c.stays(t, "turn_off", off, "people use the room")
}

// INVARIANT: a light that the room's turn-off kept for the robot turns off when the robot is gone, also when the
// robot leaves during that turn-off or the vacuum light command fails.
func TestVacuumLight_NeverLeftOn(t *testing.T) {
	t.Parallel()
	t.Run("robot leaves during the turn-off", func(t *testing.T) {
		t.Parallel()
		c, sm, _ := newVacuumLightRoom(t, "on")
		require.NoError(t, sm.SetBool("isAnyoneHomeAndAwake", true))
		require.NoError(t, sm.SetString("robotVacuumArea", "den"))
		c.stays(t, "turn_off", c.count("turn_off"), "the room is on")
		off := c.count("turn_off")
		var once sync.Once
		c.setBefore(func(service string) error {
			if service == "turn_off" {
				once.Do(func() { assert.NoError(t, sm.SetString("robotVacuumArea", "")) })
			}
			return nil
		})
		require.NoError(t, sm.SetBool("isAnyoneHomeAndAwake", false))
		c.reaches(t, "turn_off", off+2) // the room's other lights, then the kept light
	})
	t.Run("the vacuum light command fails", func(t *testing.T) {
		t.Parallel()
		c, sm, _ := newVacuumLightRoom(t, "off")
		failed := make(chan struct{}, 10)
		c.setBefore(func(service string) error {
			if service == "turn_on" {
				failed <- struct{}{}
				return errors.New("timeout")
			}
			return nil
		})
		off := c.count("turn_off")
		require.NoError(t, sm.SetString("robotVacuumArea", "den"))
		<-failed
		require.NoError(t, sm.SetString("robotVacuumArea", ""))
		c.reaches(t, "turn_off", off+1)
	})
}

// INVARIANT: a vacuum light command that still retries is dropped when the room leaves "off".
func TestVacuumLight_StuckCommandIsCancelled(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"on", "skip"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			c, sm, m := newVacuumLightRoom(t, "off")
			m.config.Rooms[0].Conditions[1].Action = action
			hang := make(chan error, 10)
			c.mu.Lock()
			c.hang = hang
			c.mu.Unlock()
			require.NoError(t, sm.SetString("robotVacuumArea", "den"))
			require.Eventually(t, func() bool {
				m.vacuumCancelsMu.Lock()
				defer m.vacuumCancelsMu.Unlock()
				return m.vacuumCancels["Den"] != nil
			}, 5*time.Second, 5*time.Millisecond)
			assert.Never(t, func() bool { return len(hang) > 0 }, 100*time.Millisecond, 10*time.Millisecond)
			require.NoError(t, sm.SetBool("isAnyoneHomeAndAwake", true))
			select {
			case err := <-hang:
				require.ErrorIs(t, err, context.Canceled)
			case <-time.After(5 * time.Second):
				t.Fatal("the stuck command was not cancelled")
			}
		})
	}
}
