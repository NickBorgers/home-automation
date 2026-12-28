package vacuum

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func loadSchedulerYAML(t *testing.T, scheduler string) *SchedulerConfig {
	t.Helper()
	path := filepath.Join(t.TempDir(), "vacuum_config.yaml")
	require.NoError(t, os.WriteFile(path, []byte("vacuum:\n  scheduler:\n"+scheduler), 0o600))
	cfg, err := LoadConfig(path)
	require.NoError(t, err)
	return &cfg.Vacuum.Scheduler
}

func TestProximityConfigDefaults(t *testing.T) {
	c := loadSchedulerYAML(t, "    mode: \"off\"\n")
	require.NoError(t, c.Err)

	assert.Equal(t, 2*time.Minute, c.Settle)
	assert.Equal(t, 15*time.Second, c.Presence.ConfirmSpan)
	assert.Equal(t, 60*time.Second, c.Presence.SingleSightingTTL)
	assert.Equal(t, 45*time.Second, c.Presence.FreshFor)
	assert.Equal(t, 30*time.Second, c.Presence.StrictSpan)
	assert.Equal(t, 90*time.Second, c.Presence.StrictFreshFor)
	assert.True(t, c.Presence.Transit())
	assert.Equal(t, HouseholdStateConfig{Variable: "isAnyoneHome", CameraTrust: TrustNone}, c.Household.Away)
	assert.Equal(t, HouseholdStateConfig{Variable: "isEveryoneAsleep", CameraTrust: TrustStrict,
		NearSleeperDelay: 30 * time.Minute}, c.Household.Asleep)
	assert.Equal(t, HouseholdStateConfig{CameraTrust: TrustNormal}, c.Household.Awake)
	assert.Empty(t, c.Listeners)
}

func TestProximityConfigParses(t *testing.T) {
	c := loadSchedulerYAML(t, `    control: proximity
    settle: 90s
    listeners:
      - {variable: isTVPlaying, value: true, areas: [lounge], off_delay: 2m}
      - {variable: isSomeoneCooking, value: true, areas: [kitchen, pantry]}
    presence:
      confirm_span: 10s
      single_sighting_ttl: 30s
      fresh_for: 20s
      strict_span: 40s
      strict_fresh_for: 2m
      transit_through_occupied: false
    household:
      away:   {camera_trust: strict, variable: isSomeoneHome}
      asleep: {camera_trust: normal, off_limits: [bed, bath], near_sleeper_delay: 45m}
      awake:  {camera_trust: strict, off_limits: [office]}
    rooms:
      office: {segment_id: "4", full: 24h, quiet_for: [lounge], ignore_for: [suite]}
`)
	require.NoError(t, c.Err)

	assert.Equal(t, 90*time.Second, c.Settle)
	require.Len(t, c.Listeners, 2)
	assert.Equal(t, 2*time.Minute, c.Listeners[0].OffDelay)
	assert.Equal(t, []string{"lounge"}, c.Listeners[0].Areas)
	assert.Zero(t, c.Listeners[1].OffDelay)
	assert.Equal(t, 10*time.Second, c.Presence.ConfirmSpan)
	assert.Equal(t, 30*time.Second, c.Presence.SingleSightingTTL)
	assert.Equal(t, 20*time.Second, c.Presence.FreshFor)
	assert.Equal(t, 40*time.Second, c.Presence.StrictSpan)
	assert.Equal(t, 2*time.Minute, c.Presence.StrictFreshFor)
	assert.False(t, c.Presence.Transit())
	assert.Equal(t, "isSomeoneHome", c.Household.Away.Variable)
	assert.Equal(t, TrustStrict, c.Household.Away.CameraTrust)
	assert.Equal(t, []string{"bed", "bath"}, c.Household.Asleep.OffLimits)
	assert.Equal(t, 45*time.Minute, c.Household.Asleep.NearSleeperDelay)
	assert.Equal(t, []string{"office"}, c.Household.Awake.OffLimits)
	assert.Equal(t, map[string][]string{"office": {"suite"}}, c.ignoreFor())
	assert.Empty(t, c.checkProximity(loadTestMap(t).Graph()))
}

func TestNearSleeperDelayZeroTurnsItOff(t *testing.T) {
	for _, raw := range []string{"0", `"0s"`} {
		c := loadSchedulerYAML(t, "    household: {asleep: {near_sleeper_delay: "+raw+"}}\n")
		require.NoError(t, c.Err, raw)
		assert.Zero(t, c.Household.Asleep.NearSleeperDelay, raw)
	}
}

func TestProximityConfigErrors(t *testing.T) {
	tests := []struct {
		name string
		yaml string
		want string
	}{
		{"retired control", "    control: legacy\n", `scheduler.control "legacy" is not supported: the proximity ` +
			`rules replaced the legacy rules; remove the key`},
		{"unknown control", "    control: loud\n", `scheduler.control "loud" is not supported`},
		{"settle", "    settle: later\n", "parse scheduler.settle"},
		{"duration", "    presence: {confirm_span: soon}\n", "parse scheduler.presence.confirm_span"},
		{"negative duration", "    presence: {fresh_for: -1s}\n", "scheduler.presence.fresh_for must be positive"},
		{"listener variable", "    listeners: [{areas: [lounge]}]\n", "scheduler.listeners[0]: variable is required"},
		{"listener areas", "    listeners: [{variable: isTVPlaying, value: true}]\n",
			"scheduler.listeners[0] (isTVPlaying): areas are required"},
		{"listener off delay", "    listeners: [{variable: isTVPlaying, areas: [lounge], off_delay: x}]\n",
			"parse scheduler.listeners[0].off_delay"},
		{"camera trust", "    household: {asleep: {camera_trust: blind}}\n",
			`scheduler.household.asleep.camera_trust "blind" must be none, strict or normal`},
		{"awake variable", "    household: {awake: {variable: isAwake}}\n",
			"scheduler.household.awake.variable must be empty"},
		{"near sleeper delay", "    household: {asleep: {near_sleeper_delay: soon}}\n",
			"parse scheduler.household.asleep.near_sleeper_delay"},
		{"negative near sleeper delay", "    household: {asleep: {near_sleeper_delay: -1m}}\n",
			"scheduler.household.asleep.near_sleeper_delay must not be negative"},
		{"near sleeper delay of another state", "    household: {awake: {near_sleeper_delay: 5m}}\n",
			"near_sleeper_delay belongs to scheduler.household.asleep only"},
		{"quiet and ignore",
			"    rooms: {office: {segment_id: \"4\", full: 24h, quiet_for: [suite], ignore_for: [suite]}}\n",
			`scheduler.rooms.office: area "suite" is in both quiet_for and ignore_for`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := loadSchedulerYAML(t, tt.yaml)
			require.Error(t, c.Err)
			assert.Contains(t, c.Err.Error(), tt.want)
		})
	}
}

func TestProximityConfigAgainstHouseMap(t *testing.T) {
	g := loadTestMap(t).Graph()
	tests := []struct {
		name string
		yaml string
		want string
	}{
		{"listener area", "    listeners: [{variable: isTVPlaying, value: true, areas: [attic]}]\n",
			`scheduler.listeners[0] (isTVPlaying): area "attic" is not an area in the house map`},
		{"off limits room", "    household: {asleep: {off_limits: [suite]}}\n",
			`scheduler.household.asleep.off_limits: "suite" is not a room in the house map`},
		{"ignore_for area", "    rooms: {pantry: {segment_id: \"2\", full: 24h, ignore_for: [bed]}}\n",
			`scheduler.rooms.pantry.ignore_for: area "bed" is not an area in the house map`},
		{"ignore_for own area", "    rooms: {bed: {segment_id: \"5\", full: 24h, ignore_for: [suite]}}\n",
			`scheduler.rooms.bed.ignore_for: "suite" is the room's own area`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := loadSchedulerYAML(t, tt.yaml)
			require.NoError(t, c.Err)
			assert.Equal(t, tt.want, c.checkProximity(g))
		})
	}
}
