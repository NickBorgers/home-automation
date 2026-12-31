// Package roompresence decides which areas of the house have people in them, from Frigate person events.
//
// It keeps anonymous person tokens on a map of areas and moves them as Frigate tracks people through
// zones. See docs/architecture/ROOM_PRESENCE.md for the rules. The map of a real house is private
// deployment data. This package holds only the mechanism.
package roompresence

import (
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// ConfigFileName is the config file the plugin reads from the config directory.
const ConfigFileName = "room_presence_config.yaml"

// Modes.
const (
	ModeLogOnly = "log_only"
	ModeActive  = "active"
)

// ignoreZone is the zone_overrides value that tells the plugin to skip a zone.
const ignoreZone = "ignore"

// Defaults.
const (
	defaultHandoffWindow          = 5 * time.Second
	defaultCameraHeartbeatTimeout = 30 * time.Second
	defaultTrackSilenceTimeout    = 60 * time.Second
	defaultNobodyHomeDelay        = 5 * time.Minute
	defaultExitWindow             = 30 * time.Second
	defaultArrivalWindow          = 60 * time.Second
	defaultApproachLead           = 3 * time.Second
	defaultTokenStoreMaxAge       = 15 * time.Minute
)

// fileConfig is the YAML file.
type fileConfig struct {
	RoomPresence *Config `yaml:"room_presence"`
}

// Config is the room presence configuration.
type Config struct {
	// Mode is log_only (compute and report only) or active (also write outputs).
	Mode string `yaml:"mode"`

	// HandoffWindow is how long after one track ends a new track can still be the same person.
	HandoffWindow time.Duration `yaml:"handoff_window"`

	// CameraHeartbeatTimeout is how long a camera may stay silent before its areas become unknown.
	CameraHeartbeatTimeout time.Duration `yaml:"camera_heartbeat_timeout"`

	// TrackSilenceTimeout is how long a track may go without a Frigate message before the plugin ends it as
	// if Frigate had sent end. Frigate sometimes stops sending messages for a track and never ends it. It
	// keeps sending updates for a person who stands still, every few seconds. Must be longer than
	// handoff_window.
	TrackSilenceTimeout time.Duration `yaml:"track_silence_timeout"`

	// NobodyHomeDelay is how long isAnyoneHome must stay false before every token is removed. While it stays
	// false and no guests are flagged, a token is also removed once it is this old, so a token made in the
	// empty house lives at most this long.
	NobodyHomeDelay time.Duration `yaml:"nobody_home_delay"`

	// ExitWindow is how long before or after a token arrives in an area with exit sensors one of them may
	// turn on and still mean that person went outside. The sensor may fire before the token arrives because
	// Frigate ends a track a few seconds after the person leaves view.
	ExitWindow time.Duration `yaml:"exit_window"`

	// ArrivalWindow is how long an arrival may take at each step: from an approach sensor turning on to an
	// exit sensor turning on, and from that to an entry sensor turning on.
	ArrivalWindow time.Duration `yaml:"arrival_window"`

	// ApproachLead is how long before an exit sensor an approach sensor must turn on for the two to mean a
	// person walking up to the door. A person leaving is seen by both at the door, within a second or so.
	ApproachLead time.Duration `yaml:"approach_lead"`

	// DepartureWindow turns on the departure rule. When a person's home flag (isNickHome, isCarolineHome or
	// isAssistantHere) turns from on to off, one person left, so one token goes: the token that reached an area
	// with leads_outside first, within this long before the flag turned off. The token must be unheld, and in
	// an area with outside_doors one of them must have moved after the token arrived, or at most exit_window
	// before. Phone geofences report a departure minutes late, so this is minutes long. 0 (the default) turns
	// the rule off.
	DepartureWindow time.Duration `yaml:"departure_window"`

	// Areas are the units of state, by name.
	Areas map[string]*AreaConfig `yaml:"areas"`

	// Cameras optionally lists the areas each camera sees. The plugin also learns this from the zones
	// each camera reports. It decides which areas become unknown when a camera stops.
	Cameras map[string][]string `yaml:"cameras"`

	// MinPersonSize sets, by camera, the smallest box an adult fills, as a curve over how low the feet are in the
	// view. Frigate can call a pet a person. A pet near the camera and a person far away can fill boxes of the
	// same size, so one minimum size cannot tell them apart. See PersonSize.
	MinPersonSize map[string][]PersonSize `yaml:"min_person_size"`

	// VacuumMinScore is the score, from 0 to 1, that a new track needs while the robot vacuum is in or next to its
	// area. Frigate can call the robot a person, mostly with a lower score than a real person gets. 0 (the
	// default) turns the rule off.
	VacuumMinScore float64 `yaml:"vacuum_min_score"`

	// Outputs maps a boolean state variable to the areas that make it true. Written only in active mode.
	Outputs map[string][]string `yaml:"outputs"`

	// OutputOffDelay is how long an output must stay false before it changes from true to false. If it
	// becomes true again within this time, it stays true. True is reported at once. One person on the
	// border of two areas can move a token back and forth many times a minute, and this keeps an output
	// that covers only one of those areas from following each move. It changes only the outputs: area
	// occupancy, entry signals and tokens are not delayed. 0 (the default) turns it off.
	OutputOffDelay time.Duration `yaml:"output_off_delay"`

	// OutputClearAfter gives some outputs a shorter clear: such an output turns false once no camera has seen a
	// person in any of its areas for this long, even while a token stays in one of them. A token that a track
	// holds counts from that track's last update. A token in an area whose cameras are all offline counts as
	// seen now. The time counts from the last sighting, also when the person walked out. These outputs use
	// only output_clear_after. Tokens, area occupancy and entry signals do not change. Every area of such an
	// output must be seen and have no bed or presence sensors, because those keep a person without a camera.
	OutputClearAfter map[string]time.Duration `yaml:"output_clear_after"`

	// ZoneOverrides maps a Frigate zone name to an area, to a boundary written as <area>_to_<area>, or to
	// "ignore". Use it for zone names that break the naming convention.
	ZoneOverrides map[string]string `yaml:"zone_overrides"`

	// TokenStore is an input_text helper that keeps the tokens in unseen areas across a restart. Cameras
	// find people in seen areas again, so only unseen areas are kept. It is written in every mode, because
	// nothing but this plugin reads it. Empty: tokens are not kept.
	TokenStore string `yaml:"token_store"`

	// TokenStoreMaxAge is how old a saved copy may be and still be loaded at startup. The plugin saves
	// when a kept token changes, when it stops, and every third of this while any token is kept. So any
	// restart, even a killed process, leaves a fresh copy. A long outage leaves an old one, and the plugin
	// then starts with no tokens, as it would without a store.
	TokenStoreMaxAge time.Duration `yaml:"token_store_max_age"`

	// OutsideDoorsComplete says that every door to the outside is listed under some area's outside_doors, so
	// nobody can come in without one of them moving. Then, while nobody is home and no guests are flagged, a
	// camera cannot make a token in an empty house unless an outside door is open or moved within
	// arrival_window.
	OutsideDoorsComplete bool `yaml:"outside_doors_complete"`
}

// PersonSize is one point of a camera's size curve: a box whose bottom edge, where the feet are, is at Y must
// cover at least MinArea. Between points the minimum is interpolated. Outside them the nearest point holds. A
// smaller box is ignored. Once a track has had a box as large as the curve's largest MinArea, every later box
// counts, because furniture or the edge of the view can hide most of a real person.
type PersonSize struct {
	// Y is in pixels of Frigate's detect frame. 0 is the top.
	Y float64 `yaml:"y"`
	// MinArea is width times height, in the same pixels.
	MinArea float64 `yaml:"min_area"`
}

// minPersonArea is the smallest area that counts at y on a curve, and the area that proves a person anywhere.
func minPersonArea(curve []PersonSize, y float64) (at, proof float64) {
	at = curve[0].MinArea
	for i, p := range curve {
		proof = max(proof, p.MinArea)
		if y < p.Y {
			continue
		}
		at = p.MinArea
		if i+1 < len(curve) && y < curve[i+1].Y {
			next := curve[i+1]
			at += (next.MinArea - p.MinArea) * (y - p.Y) / (next.Y - p.Y)
		}
	}
	return at, proof
}

// AreaConfig is one area.
type AreaConfig struct {
	// Seen is true when a camera looks at the area's floor.
	Seen bool `yaml:"seen"`

	// IdleLimit is how long a token may stay without evidence. A seen area counts from the last time a
	// camera saw the token's own person there. An unseen area counts from when the token arrived. Absent:
	// never expires.
	IdleLimit *time.Duration `yaml:"idle_limit"`

	// LeadsOutside marks an area with a door to the outside. It is reported in shadow state.
	LeadsOutside bool `yaml:"leads_outside"`

	// Neighbors are areas a person can walk to directly without a boundary zone, such as the parts of
	// one open space. A hand-off between neighbors keeps the token.
	Neighbors []string `yaml:"neighbors"`

	// BedSensors are binary sensors that, when on, mean someone is in a bed in this area.
	BedSensors []string `yaml:"bed_sensors"`

	// PresenceSensors are binary sensors or helpers that, when on, mean someone is in this area, such as a
	// do-not-disturb helper that people turn on from inside. Like a bed sensor, one that turns on, or is on at
	// startup, makes sure the area holds a token. Turning off removes nothing.
	PresenceSensors []string `yaml:"presence_sensors"`

	// DoorSensors are contact sensors on the area's doors. A door that opens or closes means someone is in the
	// area, so the area gets a token if it has none. The one exception is a door that moves within
	// exit_window after a token left the area: that is the person who left, closing the door behind them.
	DoorSensors []string `yaml:"door_sensors"`

	// ExitSensors are binary sensors outside the area's outside door, such as an outdoor camera's person
	// sensor. One that turns on just after a token arrives means that person went outside. Only an unseen
	// area that leads outside may have them.
	ExitSensors []string `yaml:"exit_sensors"`

	// ApproachSensors are binary sensors that see the way up to the outside door, farther out than the exit
	// sensors. An approach sensor, then an exit sensor at least approach_lead later, then an entry sensor
	// means a person came in: the area gets a token. An approach sensor that turns on with an exit sensor is
	// a person at the door, so a person leaving is still matched by the exit sensor alone.
	ApproachSensors []string `yaml:"approach_sensors"`

	// EntrySensors are binary sensors or helpers on the door itself, such as a lock's unlock helper or a
	// contact sensor. One must turn on to finish an arrival, so a visitor who walks to the door and stays
	// outside does not get a token. Needed with approach_sensors.
	EntrySensors []string `yaml:"entry_sensors"`

	// OutsideDoors are contact sensors (on = open) on the area's doors to the outside. A door that moves
	// while the area holds no token lets a person in: the area gets a token. A door that moves while the area
	// holds a token is that person at the door. Exit sensors then match only when one of these doors moved
	// around the same time. Needs leads_outside.
	OutsideDoors []string `yaml:"outside_doors"`
}

// LoadConfig reads the config file. A missing file returns (nil, nil): the plugin is unconfigured.
func LoadConfig(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return ParseConfig(data)
}

// ParseConfig parses and validates config YAML, and fills defaults.
func ParseConfig(data []byte) (*Config, error) {
	var f fileConfig
	if err := yaml.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("parse room presence config: %w", err)
	}
	if f.RoomPresence == nil {
		return nil, fmt.Errorf("room presence config has no room_presence section")
	}
	cfg := f.RoomPresence
	cfg.applyDefaults()
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func (c *Config) applyDefaults() {
	if c.Mode == "" {
		c.Mode = ModeLogOnly
	}
	if c.HandoffWindow == 0 {
		c.HandoffWindow = defaultHandoffWindow
	}
	if c.CameraHeartbeatTimeout == 0 {
		c.CameraHeartbeatTimeout = defaultCameraHeartbeatTimeout
	}
	if c.TrackSilenceTimeout == 0 {
		c.TrackSilenceTimeout = defaultTrackSilenceTimeout
	}
	if c.NobodyHomeDelay == 0 {
		c.NobodyHomeDelay = defaultNobodyHomeDelay
	}
	if c.ExitWindow == 0 {
		c.ExitWindow = defaultExitWindow
	}
	if c.ArrivalWindow == 0 {
		c.ArrivalWindow = defaultArrivalWindow
	}
	if c.ApproachLead == 0 {
		c.ApproachLead = defaultApproachLead
	}
	if c.TokenStoreMaxAge == 0 {
		c.TokenStoreMaxAge = defaultTokenStoreMaxAge
	}
}

func (c *Config) validate() error {
	var errs []string
	if c.Mode != ModeLogOnly && c.Mode != ModeActive {
		errs = append(errs, fmt.Sprintf("mode %q must be %s or %s", c.Mode, ModeLogOnly, ModeActive))
	}
	if len(c.Areas) == 0 {
		errs = append(errs, "no areas")
	}
	for _, name := range sortedKeys(c.Areas) {
		a := c.Areas[name]
		if a == nil {
			c.Areas[name] = &AreaConfig{}
			a = c.Areas[name]
		}
		if strings.Contains(name, "_to_") {
			errs = append(errs, fmt.Sprintf("area %q: a name with _to_ would read as a boundary zone", name))
		}
		if a.IdleLimit != nil && *a.IdleLimit <= 0 {
			errs = append(errs, fmt.Sprintf("area %q: idle_limit must be positive", name))
		}
		for _, n := range a.Neighbors {
			if _, ok := c.Areas[n]; !ok {
				errs = append(errs, fmt.Sprintf("area %q: unknown neighbor %q", name, n))
			}
		}
		if len(a.ExitSensors) > 0 && (a.Seen || !a.LeadsOutside) {
			// In a seen area a person who stands still has an unheld token too, so an exit sensor could
			// remove the token of someone still inside.
			errs = append(errs, fmt.Sprintf("area %q: exit_sensors needs an unseen area with leads_outside", name))
		}
		if (len(a.ApproachSensors) > 0 || len(a.EntrySensors) > 0) &&
			(len(a.ExitSensors) == 0 || len(a.ApproachSensors) == 0 || len(a.EntrySensors) == 0) {
			errs = append(errs, fmt.Sprintf("area %q: approach_sensors and entry_sensors go together, with exit_sensors", name))
		}
		for _, e := range a.ApproachSensors {
			for _, x := range append(append([]string{}, a.ExitSensors...), a.EntrySensors...) {
				if e == x {
					errs = append(errs, fmt.Sprintf("area %q: %s is an approach sensor and an exit or entry sensor", name, e))
				}
			}
		}
		errs = append(errs, c.validateOutsideDoors(name, a)...)
	}
	if c.OutsideDoorsComplete && len(c.outsideDoorEntities()) == 0 {
		errs = append(errs, "outside_doors_complete needs at least one area with outside_doors")
	}
	if c.TrackSilenceTimeout <= c.HandoffWindow {
		// A track that went quiet within the hand-off window may still be followed by the doorway twin
		// rule, so it must not be ended before the window is over.
		errs = append(errs, "track_silence_timeout must be longer than handoff_window")
	}
	if c.ExitWindow < 0 {
		errs = append(errs, "exit_window must be positive")
	}
	if c.ArrivalWindow < 0 {
		errs = append(errs, "arrival_window must be positive")
	}
	if c.ApproachLead < 0 {
		errs = append(errs, "approach_lead must be positive")
	}
	if c.ApproachLead >= c.ArrivalWindow {
		errs = append(errs, "approach_lead must be shorter than arrival_window")
	}
	if c.TokenStore != "" && !strings.HasPrefix(c.TokenStore, "input_text.") {
		errs = append(errs, fmt.Sprintf("token_store %q must be an input_text entity", c.TokenStore))
	}
	if c.TokenStoreMaxAge < 0 {
		errs = append(errs, "token_store_max_age must be positive")
	}
	if c.OutputOffDelay < 0 {
		errs = append(errs, "output_off_delay must not be negative")
	}
	if !(c.VacuumMinScore >= 0 && c.VacuumMinScore < 1) {
		errs = append(errs, "vacuum_min_score must be at least 0 and below 1")
	}
	if c.DepartureWindow < 0 {
		errs = append(errs, "departure_window must not be negative")
	}
	for cam, areas := range c.Cameras {
		for _, a := range areas {
			if _, ok := c.Areas[a]; !ok {
				errs = append(errs, fmt.Sprintf("camera %q: unknown area %q", cam, a))
			}
		}
	}
	for cam, curve := range c.MinPersonSize {
		if len(curve) == 0 {
			errs = append(errs, fmt.Sprintf("min_person_size %q: no points", cam))
		}
		for i, p := range curve {
			if p.Y < 0 || p.MinArea <= 0 {
				errs = append(errs, fmt.Sprintf("min_person_size %q: y must not be negative and min_area must be positive", cam))
			}
			if i > 0 && p.Y <= curve[i-1].Y {
				errs = append(errs, fmt.Sprintf("min_person_size %q: y must increase from point to point", cam))
			}
		}
	}
	for v, areas := range c.Outputs {
		if inputVar(v) {
			errs = append(errs, fmt.Sprintf("output %q: the plugin reads this variable, so it cannot write it", v))
		}
		if len(areas) == 0 {
			errs = append(errs, fmt.Sprintf("output %q: no areas", v))
		}
		for _, a := range areas {
			if _, ok := c.Areas[a]; !ok {
				errs = append(errs, fmt.Sprintf("output %q: unknown area %q", v, a))
			}
		}
	}
	for _, v := range sortedKeys(c.OutputClearAfter) {
		areas, ok := c.Outputs[v]
		if !ok {
			errs = append(errs, fmt.Sprintf("output_clear_after %q: not an output", v))
			continue
		}
		if c.OutputClearAfter[v] <= 0 {
			errs = append(errs, fmt.Sprintf("output_clear_after %q: must be positive", v))
		}
		for _, name := range areas {
			// A bed or presence sensor, or an unseen area, keeps a person no camera sees. Clearing the output
			// for want of a sighting would override them.
			if a := c.Areas[name]; a != nil && (!a.Seen || len(a.BedSensors) > 0 || len(a.PresenceSensors) > 0) {
				errs = append(errs, fmt.Sprintf(
					"output_clear_after %q: area %q must be seen and have no bed_sensors or presence_sensors", v, name))
			}
		}
	}
	for zone, target := range c.ZoneOverrides {
		if target == ignoreZone {
			continue
		}
		if _, ok := c.Areas[target]; ok {
			continue
		}
		if from, to, ok := strings.Cut(target, "_to_"); ok {
			_, okFrom := c.Areas[from]
			_, okTo := c.Areas[to]
			if okFrom && okTo {
				continue
			}
		}
		errs = append(errs, fmt.Sprintf("zone override %q: %q is not an area, a boundary or %q", zone, target, ignoreZone))
	}
	if len(errs) > 0 {
		sort.Strings(errs)
		return fmt.Errorf("invalid room presence config: %s", strings.Join(errs, "; "))
	}
	return nil
}

// zoneKind is what a Frigate zone means.
type zoneKind int

const (
	zoneUnknown zoneKind = iota
	zoneIgnored
	zoneRoom
	zoneBoundary
)

// zoneInfo is a resolved Frigate zone. For a room zone, Area is the area. For a boundary zone, Area is the
// area the camera stands in and Beyond is the area past the doorway.
type zoneInfo struct {
	Kind   zoneKind
	Area   string
	Beyond string
}

// resolveZone reads a zone name by the naming convention and the overrides.
func (c *Config) resolveZone(zone string) zoneInfo {
	name := zone
	if target, ok := c.ZoneOverrides[zone]; ok {
		if target == ignoreZone {
			return zoneInfo{Kind: zoneIgnored}
		}
		name = target
	}
	if _, ok := c.Areas[name]; ok {
		return zoneInfo{Kind: zoneRoom, Area: name}
	}
	if from, to, ok := strings.Cut(name, "_to_"); ok {
		_, okFrom := c.Areas[from]
		_, okTo := c.Areas[to]
		if okFrom && okTo {
			return zoneInfo{Kind: zoneBoundary, Area: from, Beyond: to}
		}
	}
	return zoneInfo{Kind: zoneUnknown}
}

// BoundaryAreas reads a Frigate zone name as a boundary zone, by the naming convention and the overrides. It
// returns the area the camera stands in and the area beyond the doorway. ok is false for any other zone.
func (c *Config) BoundaryAreas(zone string) (area, beyond string, ok bool) {
	z := c.resolveZone(zone)
	return z.Area, z.Beyond, z.Kind == zoneBoundary
}

// neighbors reports whether a person can walk from area a to area b without a boundary zone. An area that is not
// in the config, such as a room that only the robot vacuum knows, has no neighbors.
func (c *Config) neighbors(a, b string) bool {
	if a == b {
		return true
	}
	if c.Areas[a] == nil || c.Areas[b] == nil {
		return false
	}
	for _, n := range c.Areas[a].Neighbors {
		if n == b {
			return true
		}
	}
	for _, n := range c.Areas[b].Neighbors {
		if n == a {
			return true
		}
	}
	return false
}

// sensorAreas lists the areas that use an entity as each kind of sensor.
func (c *Config) sensorAreas(entity string) sensorRoles {
	var r sensorRoles
	has := func(list []string) bool {
		for _, e := range list {
			if e == entity {
				return true
			}
		}
		return false
	}
	for _, name := range sortedKeys(c.Areas) {
		a := c.Areas[name]
		if has(a.BedSensors) {
			r.beds = append(r.beds, name)
		}
		if has(a.PresenceSensors) {
			r.presence = append(r.presence, name)
		}
		if has(a.DoorSensors) {
			r.doors = append(r.doors, name)
		}
		if has(a.ExitSensors) {
			r.exits = append(r.exits, name)
		}
		if has(a.ApproachSensors) {
			r.approaches = append(r.approaches, name)
		}
		if has(a.EntrySensors) {
			r.entries = append(r.entries, name)
		}
		if has(a.OutsideDoors) {
			r.outsideDoors = append(r.outsideDoors, name)
		}
	}
	return r
}

// sensorRoles lists, for one entity, the areas where it is each kind of sensor.
type sensorRoles struct {
	beds, presence, doors, exits, approaches, entries, outsideDoors []string
}

// sensorEntities lists every bed, presence, door, exit, approach, entry and outside door sensor, once each.
func (c *Config) sensorEntities() []string {
	set := map[string]bool{}
	for _, a := range c.Areas {
		for _, list := range [][]string{
			a.BedSensors, a.PresenceSensors, a.DoorSensors, a.ExitSensors, a.ApproachSensors, a.EntrySensors,
			a.OutsideDoors,
		} {
			for _, e := range list {
				set[e] = true
			}
		}
	}
	return sortedKeys(set)
}

// inputVar reports whether the plugin reads a state variable.
func inputVar(key string) bool {
	if key == "isAnyoneHome" || key == "isHaveGuests" {
		return true
	}
	for _, v := range peopleVars {
		if v == key {
			return true
		}
	}
	return false
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
