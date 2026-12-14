package vacuum

import (
	"fmt"
	"strings"
	"time"
)

// The proximity model asks one question about a room: would a person hear the robot there? With control:
// legacy it only reports what it would decide, in shadow state. With control: proximity it decides which rooms
// a run may start for; see proximity_start.go.

// Control values: which rules decide when a room may be cleaned.
const (
	ControlLegacy    = "legacy"
	ControlProximity = "proximity"
)

// Camera trust levels: how much a token from room presence counts.
const (
	// TrustNone ignores room presence.
	TrustNone = "none"
	// TrustStrict counts a person a camera sees only after a long, recent track.
	TrustStrict = "strict"
	// TrustNormal counts every token, and an area that is not known.
	TrustNormal = "normal"
)

// Household states, in the order they are checked.
const (
	HouseholdAway   = "away"
	HouseholdAsleep = "asleep"
	HouseholdAwake  = "awake"
)

// Proximity defaults.
const (
	defaultConfirmSpan       = 15 * time.Second
	defaultSingleSightingTTL = 60 * time.Second
	defaultFreshFor          = 45 * time.Second
	defaultStrictSpan        = 30 * time.Second
	defaultStrictFreshFor    = 90 * time.Second
	defaultSettle            = 2 * time.Minute
	defaultNearSleeperDelay  = 30 * time.Minute
	defaultAwayVariable      = "isAnyoneHome"
	defaultAsleepVariable    = "isEveryoneAsleep"
)

// ProximityConfig holds the proximity model's keys. They sit next to the other keys of scheduler:.
type ProximityConfig struct {
	// Control is legacy or proximity. Empty means legacy.
	Control string `yaml:"control"`
	// SettleRaw is how long a room must stay eligible before a run may start for it, with control: proximity.
	// It takes the place of stable_for there. Default 2m.
	SettleRaw string `yaml:"settle"`
	// Listeners are state variables that put a person in known areas, such as a playing TV.
	Listeners []ListenerConfig `yaml:"listeners"`
	// Presence says how a token from room presence is graded.
	Presence PresenceConfig `yaml:"presence"`
	// Household holds the policy of each household state.
	Household HouseholdConfig `yaml:"household"`

	Settle time.Duration `yaml:"-"`
}

// ListenerConfig is a boolean state variable that means a person is in some areas while it has a value.
type ListenerConfig struct {
	// Variable is a boolean state variable, such as isTVPlaying.
	Variable string `yaml:"variable"`
	// Value is the value that means a person is there.
	Value bool `yaml:"value"`
	// Areas are the house-map areas the person is in.
	Areas []string `yaml:"areas"`
	// OffDelayRaw is how long the person still counts after the variable changes away from Value. Empty
	// means not at all.
	OffDelayRaw string `yaml:"off_delay"`

	OffDelay time.Duration `yaml:"-"`
}

// PresenceConfig grades a token in an area a camera sees by how long, and how lately, a camera saw a person.
type PresenceConfig struct {
	// ConfirmSpanRaw is how long sightings must go on before the person is confirmed. Default 15s.
	ConfirmSpanRaw string `yaml:"confirm_span"`
	// SingleSightingTTLRaw is how long a person who is not confirmed counts after the last sighting.
	// Default 60s.
	SingleSightingTTLRaw string `yaml:"single_sighting_ttl"`
	// FreshForRaw is how long after the last sighting a confirmed person is fresh. Default 45s.
	FreshForRaw string `yaml:"fresh_for"`
	// StrictSpanRaw and StrictFreshForRaw are what strict camera trust needs: sightings that went on this
	// long, the last one no longer ago than this. Defaults 30s and 90s.
	StrictSpanRaw     string `yaml:"strict_span"`
	StrictFreshForRaw string `yaml:"strict_fresh_for"`
	// TransitThroughOccupied lets the robot drive through a room a person is in, on its way to another room.
	// Default true. Off-limits rooms are never driven through.
	TransitThroughOccupied *bool `yaml:"transit_through_occupied"`

	ConfirmSpan       time.Duration `yaml:"-"`
	SingleSightingTTL time.Duration `yaml:"-"`
	FreshFor          time.Duration `yaml:"-"`
	StrictSpan        time.Duration `yaml:"-"`
	StrictFreshFor    time.Duration `yaml:"-"`
}

// Transit is transit_through_occupied after defaults.
func (p PresenceConfig) Transit() bool {
	return p.TransitThroughOccupied == nil || *p.TransitThroughOccupied
}

// HouseholdConfig holds one policy per household state.
type HouseholdConfig struct {
	Away   HouseholdStateConfig `yaml:"away"`
	Asleep HouseholdStateConfig `yaml:"asleep"`
	Awake  HouseholdStateConfig `yaml:"awake"`
}

// HouseholdStateConfig is the policy of one household state.
type HouseholdStateConfig struct {
	// Variable is the boolean state variable that decides the state. The household is away while the away
	// variable is false (default isAnyoneHome) and asleep while the asleep variable is true (default
	// isEveryoneAsleep). Awake is every other time and takes no variable.
	Variable string `yaml:"variable"`
	// CameraTrust is none, strict or normal. Defaults: away none, asleep strict, awake normal.
	CameraTrust string `yaml:"camera_trust"`
	// OffLimits are rooms the robot must not clean or drive through in this state.
	OffLimits []string `yaml:"off_limits"`
	// NearSleeperDelayRaw is how long after the household state became asleep a room's ignore_for takes
	// nothing away from a sleeper: a person who is falling asleep hears more than one who sleeps. Only asleep
	// takes it. Default 30m; 0 turns it off.
	NearSleeperDelayRaw string `yaml:"near_sleeper_delay"`

	NearSleeperDelay time.Duration `yaml:"-"`
}

// validateProximity fills the proximity defaults and checks what can be checked without the house map.
// checkProximity checks room and area names against the map.
func (c *SchedulerConfig) validateProximity() error {
	if c.Control == "" {
		c.Control = ControlLegacy
	}
	if c.Control != ControlLegacy && c.Control != ControlProximity {
		return fmt.Errorf("scheduler.control %q must be legacy or proximity", c.Control)
	}

	var err error
	if c.Settle, err = parseDuration("scheduler.settle", c.SettleRaw, defaultSettle, false); err != nil {
		return err
	}
	p := &c.Presence
	for _, d := range []struct {
		name string
		raw  string
		def  time.Duration
		out  *time.Duration
	}{
		{"confirm_span", p.ConfirmSpanRaw, defaultConfirmSpan, &p.ConfirmSpan},
		{"single_sighting_ttl", p.SingleSightingTTLRaw, defaultSingleSightingTTL, &p.SingleSightingTTL},
		{"fresh_for", p.FreshForRaw, defaultFreshFor, &p.FreshFor},
		{"strict_span", p.StrictSpanRaw, defaultStrictSpan, &p.StrictSpan},
		{"strict_fresh_for", p.StrictFreshForRaw, defaultStrictFreshFor, &p.StrictFreshFor},
	} {
		if *d.out, err = parseDuration("scheduler.presence."+d.name, d.raw, d.def, false); err != nil {
			return err
		}
	}

	for i := range c.Listeners {
		l := &c.Listeners[i]
		if strings.TrimSpace(l.Variable) == "" {
			return fmt.Errorf("scheduler.listeners[%d]: variable is required", i)
		}
		if len(l.Areas) == 0 {
			return fmt.Errorf("scheduler.listeners[%d] (%s): areas are required", i, l.Variable)
		}
		name := fmt.Sprintf("scheduler.listeners[%d].off_delay", i)
		if l.OffDelay, err = parseDuration(name, l.OffDelayRaw, 0, true); err != nil {
			return err
		}
	}

	h := &c.Household
	if h.Awake.Variable != "" {
		return fmt.Errorf("scheduler.household.awake.variable must be empty: awake is every time that is " +
			"not away or asleep")
	}
	if h.Away.NearSleeperDelayRaw != "" || h.Awake.NearSleeperDelayRaw != "" {
		return fmt.Errorf("near_sleeper_delay belongs to scheduler.household.asleep only")
	}
	h.Asleep.NearSleeperDelay = defaultNearSleeperDelay
	if raw := h.Asleep.NearSleeperDelayRaw; raw != "" {
		// Unlike the other durations, 0 is allowed: it turns the delay off.
		d, err := time.ParseDuration(raw)
		if err != nil {
			return fmt.Errorf("parse scheduler.household.asleep.near_sleeper_delay %q: %w", raw, err)
		}
		if d < 0 {
			return fmt.Errorf("scheduler.household.asleep.near_sleeper_delay must not be negative, got %s", d)
		}
		h.Asleep.NearSleeperDelay = d
	}
	for _, st := range []struct {
		name     string
		cfg      *HouseholdStateConfig
		variable string
		trust    string
	}{
		{HouseholdAway, &h.Away, defaultAwayVariable, TrustNone},
		{HouseholdAsleep, &h.Asleep, defaultAsleepVariable, TrustStrict},
		{HouseholdAwake, &h.Awake, "", TrustNormal},
	} {
		if st.cfg.Variable == "" {
			st.cfg.Variable = st.variable
		}
		if st.cfg.CameraTrust == "" {
			st.cfg.CameraTrust = st.trust
		}
		switch st.cfg.CameraTrust {
		case TrustNone, TrustStrict, TrustNormal:
		default:
			return fmt.Errorf("scheduler.household.%s.camera_trust %q must be none, strict or normal", st.name,
				st.cfg.CameraTrust)
		}
	}

	for _, room := range c.RoomNames() {
		r := c.Rooms[room]
		for _, a := range r.IgnoreFor {
			for _, q := range r.QuietFor {
				if a == q {
					return fmt.Errorf("scheduler.rooms.%s: area %q is in both quiet_for and ignore_for", room, a)
				}
			}
		}
	}
	return nil
}

// checkProximity checks the proximity keys against the house map. It returns "" when they fit.
func (c *SchedulerConfig) checkProximity(g RoomGraph) string {
	areas := map[string]bool{}
	for _, r := range g.Rooms() {
		areas[g.Area(r)] = true
	}
	for i, l := range c.Listeners {
		for _, a := range l.Areas {
			if !areas[a] {
				return fmt.Sprintf("scheduler.listeners[%d] (%s): area %q is not an area in the house map", i,
					l.Variable, a)
			}
		}
	}
	for _, st := range []struct {
		name string
		cfg  HouseholdStateConfig
	}{
		{HouseholdAway, c.Household.Away}, {HouseholdAsleep, c.Household.Asleep}, {HouseholdAwake, c.Household.Awake},
	} {
		for _, r := range st.cfg.OffLimits {
			if !g.Has(r) {
				return fmt.Sprintf("scheduler.household.%s.off_limits: %q is not a room in the house map", st.name, r)
			}
		}
	}
	for _, room := range c.RoomNames() {
		for _, a := range c.Rooms[room].IgnoreFor {
			if !areas[a] {
				return fmt.Sprintf("scheduler.rooms.%s.ignore_for: area %q is not an area in the house map", room, a)
			}
			if g.Has(room) && g.Area(room) == a {
				return fmt.Sprintf("scheduler.rooms.%s.ignore_for: %q is the room's own area", room, a)
			}
		}
	}
	return ""
}

// ignoreFor maps each configured room to the areas whose listeners do not hear it.
func (c *SchedulerConfig) ignoreFor() map[string][]string {
	out := map[string][]string{}
	for name, r := range c.Rooms {
		if len(r.IgnoreFor) > 0 {
			out[name] = r.IgnoreFor
		}
	}
	return out
}
