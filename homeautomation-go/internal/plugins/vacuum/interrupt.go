package vacuum

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"homeautomation/internal/shadowstate"
	"homeautomation/internal/valetudo"
	"homeautomation/pkg/occupancy"

	"go.uber.org/zap"
)

// Interrupt defaults.
const (
	defaultPauseWait  = 3 * time.Minute
	defaultClearAfter = 20 * time.Second
	defaultMaxPauses  = 2
	// defaultRobotViewConfirm is longer than the false person sightings a camera can report while the robot
	// moves in its view in the dark.
	defaultRobotViewConfirm = 20 * time.Second
)

// InterruptConfig says how a run waits for a person who came into the space the robot cleans. Only
// scheduler.control proximity reads it.
type InterruptConfig struct {
	// PauseWaitRaw is how long the robot stays paused for a person before it gives up and goes home.
	// Default 3m.
	PauseWaitRaw string `yaml:"pause_wait"`
	// ClearAfterRaw is how long the space must have been without a listener before a paused robot goes on.
	// Default 20s.
	ClearAfterRaw string `yaml:"clear_after"`
	// MaxPauses is how many times one run may pause. The next time, the robot goes home at once. Default 2;
	// 0 means the robot never pauses and goes home at once.
	MaxPauses *int `yaml:"max_pauses"`
	// RobotViewConfirmRaw is how long a camera sighting in the robot's own space must go on without a break
	// before it counts, while a run is going. A camera that has the robot in view can report short false
	// person sightings. Default 20s; 0 turns the rule off. See robotViewHold.
	RobotViewConfirmRaw string `yaml:"robot_view_confirm"`
	// RobotViewOnlyWhen limits robot_view_confirm to the time a boolean state variable has a value, such as
	// a variable that is true while it is dark. Without it the rule always applies.
	RobotViewOnlyWhen *HoldCondition `yaml:"robot_view_only_when"`

	PauseWait        time.Duration `yaml:"-"`
	ClearAfter       time.Duration `yaml:"-"`
	RobotViewConfirm time.Duration `yaml:"-"`
}

// Pauses is max_pauses after defaults.
func (c InterruptConfig) Pauses() int {
	if c.MaxPauses == nil {
		return defaultMaxPauses
	}
	return *c.MaxPauses
}

// validate fills the defaults and checks the values.
func (c *InterruptConfig) validate() error {
	var err error
	if c.PauseWait, err = parseDuration("scheduler.interrupt.pause_wait", c.PauseWaitRaw, defaultPauseWait,
		false); err != nil {
		return err
	}
	if c.ClearAfter, err = parseDuration("scheduler.interrupt.clear_after", c.ClearAfterRaw, defaultClearAfter,
		false); err != nil {
		return err
	}
	if c.ClearAfter >= c.PauseWait {
		return fmt.Errorf("scheduler.interrupt.clear_after %s must be shorter than pause_wait %s", c.ClearAfter,
			c.PauseWait)
	}
	if n := c.Pauses(); n < 0 {
		return fmt.Errorf("scheduler.interrupt.max_pauses %d must not be negative", n)
	}
	c.RobotViewConfirm = defaultRobotViewConfirm
	if raw := c.RobotViewConfirmRaw; raw != "" {
		// Unlike the other durations, 0 is allowed: it turns the rule off.
		if c.RobotViewConfirm, err = time.ParseDuration(raw); err != nil {
			return fmt.Errorf("parse scheduler.interrupt.robot_view_confirm %q: %w", raw, err)
		}
		if c.RobotViewConfirm < 0 {
			return fmt.Errorf("scheduler.interrupt.robot_view_confirm must not be negative, got %s",
				c.RobotViewConfirm)
		}
	}
	if w := c.RobotViewOnlyWhen; w != nil && strings.TrimSpace(w.Variable) == "" {
		return fmt.Errorf("scheduler.interrupt.robot_view_only_when: variable is required")
	}
	return nil
}

// ---------------------------------------------------------------------------
// The robot-in-view rule
// ---------------------------------------------------------------------------
//
// A camera that has the robot in view can report a person who is not there: in the dark, the robot's lights
// make motion in a still scene. Such sightings are short and come in bursts. While a run is tracked, a
// camera sighting in the robot's own space therefore counts only when one of these is true:
//
//   - it has gone on without a break for robot_view_confirm (Listener.SeenFor; short sightings do not add up);
//   - a camera also saw a person in an area outside that space, since the robot came into the space and no
//     longer than fresh_for ago. A person who walks in from elsewhere was seen on the way. The occupancy hub
//     does not say which person a sighting belongs to, so any such sighting counts.
//
// The robot's space is the room it was last seen in and the rooms joined to it by openings. A door ends it:
// the rule is kept narrow, so that a person one door from the robot counts as before. Sleepers, variable
// listeners and sightings in other spaces are not changed. With no run tracked, and with control: legacy,
// the rule does not apply.
//
// A camera in the next room can have the robot in view too, through the doorway of a room no camera sees.
// Room presence then reads the short false sighting as a person who went in, and puts a token in the robot's
// room. No camera can see that token again, so time must not make it count. A token in the robot's space that
// no camera sees (a presumed listener) therefore counts only when one of these is true:
//
//   - the sighting that sent it in went on without a break for robot_view_confirm;
//   - a camera saw a person in an area outside the robot's space, since the robot came into the space,
//     before that sighting ended and no longer than fresh_for before. The area of the sighting itself does
//     not pass: its last sighting is not older. The listener then goes on counting while the token stays;
//   - something other than a camera sighting stands behind the token, such as a door or presence sensor.

// robotSpace returns the room the robot of the tracked run was last seen in, and since when the robot has
// been in that room's open space. room is "" with no run, and while the run has no position yet. It is
// called on every look at the model, so that the time is right when a sighting comes.
func (s *Scheduler) robotSpace(now time.Time) (room string, since time.Time) {
	if s.run == nil || s.run.lastKnownRoom == "" {
		return "", time.Time{}
	}
	ir := &s.run.ir
	room = s.run.lastKnownRoom
	if key := strings.Join(s.prox.earshot.Space([]string{room}), "+"); key != ir.viewSpace {
		ir.viewSpace, ir.viewSince = key, now
	}
	return room, ir.viewSince
}

// robotViewHold says why the robot-in-view rule holds a graded listener back now, or "" when it does not.
// room and since are what robotSpace returned, and areas are the hub's areas of this tick. The caller holds
// tickMu.
func (s *Scheduler) robotViewHold(now time.Time, l Listener, room string, since time.Time,
	areas map[string]occupancy.Status) string {
	c := s.cfg.Interrupt
	if s.cfg.Control != ControlProximity || room == "" || c.RobotViewConfirm == 0 || !l.Counts {
		return ""
	}
	presumed := l.Confidence == ConfPresumed
	switch {
	case l.Confidence != ConfSighted && l.Confidence != ConfConfirmed && !presumed:
		return ""
	case !l.In(room) || l.SeenFor >= c.RobotViewConfirm:
		return ""
	case presumed && l.LastSeen.IsZero():
		return "" // no camera sighting stands behind the token
	}
	ir := &s.run.ir
	if presumed && !l.Since.IsZero() && ir.viewPassed[l.Source].Equal(l.Since) {
		return ""
	}
	if w := c.RobotViewOnlyWhen; w != nil {
		v, err := s.stateManager.GetBool(w.Variable)
		if err != nil {
			s.warn("robot_view:"+w.Variable, "cannot read robot_view_only_when variable "+w.Variable+" ("+
				err.Error()+"); robot_view_confirm does not apply")
			return ""
		}
		if v != w.Value {
			return ""
		}
	}
	// A sighting elsewhere from before the robot came into this space may be of the robot too.
	for a, st := range areas {
		if !st.Seen || st.Unknown || !st.LastSeen.After(since) ||
			slices.Contains(s.prox.presence.RoomsOf([]string{a}), room) {
			continue
		}
		if !presumed {
			if now.Sub(st.LastSeen) <= s.cfg.Presence.FreshFor {
				return ""
			}
			continue
		}
		// The token cannot be seen again, so the sighting elsewhere is measured from the one that sent the
		// token in, and must be older than it: the camera of that one is outside the robot's space too.
		if st.LastSeen.Before(l.LastSeen) && l.LastSeen.Sub(st.LastSeen) <= s.cfg.Presence.FreshFor {
			if ir.viewPassed == nil {
				ir.viewPassed = map[string]time.Time{}
			}
			ir.viewPassed[l.Source] = l.Since
			return ""
		}
	}
	if presumed {
		return fmt.Sprintf("the robot is in the space of %s: a token no camera sees there counts only when the "+
			"sighting that sent it in went on for robot_view_confirm %s without a break", room,
			shortDuration(c.RobotViewConfirm))
	}
	return fmt.Sprintf("the robot is in view in the space of %s: a sighting there counts after "+
		"robot_view_confirm %s without a break", room, shortDuration(c.RobotViewConfirm))
}

// ---------------------------------------------------------------------------
// The in-run rules of scheduler.control proximity
// ---------------------------------------------------------------------------
//
// A run is in one of five phases: at the dock, travelling, cleaning, paused, or returning. Only people close
// to the robot change what it does, and only while it cleans:
//
//   - A person in the open space of the room being cleaned pauses the robot, once a camera kept seeing them
//     (a confirmed and fresh listener), or once a token has been for confirm_span in a space no camera sees
//     and came there after the robot began the room. Both must pass the robot-in-view rule above. The robot
//     waits pause_wait. When the space has been without such a listener for clear_after, it resumes the same
//     job. If not, or when the run already paused max_pauses times, it goes home, and the room in progress
//     backs off.
//   - A person who hears the room but is not in its space, and a variable listener such as a TV, do not stop
//     the robot. It finishes the room in progress. The rooms after it are dropped: the robot goes home, and
//     no room backs off.
//   - A sleeper who hears the room, or a room that became off limits, sends the robot home at once.
//   - A robot that travels is never paused, and nothing keeps a robot from going home.

// Run phases, for shadow state.
const (
	phaseDock       = "dock"
	phaseTravelling = "travelling"
	phaseCleaning   = "cleaning"
	phasePaused     = "paused"
	phaseReturning  = "returning"
)

// outcomeShortened ends a run the scheduler sent home after the room in progress, without the rooms still to
// do, because a person came within earshot. It is not a failed attempt: no room backs off for it.
const outcomeShortened = "shortened"

// runPause is one pause of a run for a person.
type runPause struct {
	since, deadline time.Time
	room, listener  string
	count           int
	// clearSince is since when no listener has been in the room's space; zero while one is.
	clearSince time.Time
}

// interruptRun is what the in-run rules keep about one run.
type interruptRun struct {
	phase      string
	pause      *runPause
	pauseCount int
	// restDropped says why the run ends after dropAfter, the room that was in progress. "" when it does not.
	restDropped string
	dropAfter   string
	// shortened is set once the robot was sent home because the rest was dropped.
	shortened bool
	// currentOnly is set when the robot was sent home for a person or a sleeper close to the room in
	// progress: that room backs off, the rooms not reached do not.
	currentOnly bool
	// watch asks for fast polls: a person may be about to count, or to have left.
	watch bool
	// began is when the robot was first seen cleaning each room.
	began map[string]time.Time
	// viewSpace is the open space the robot was last seen in, and viewSince is since when. See robotSpace.
	viewSpace string
	viewSince time.Time
	// viewPassed maps a presumed listener that passed the robot-in-view rule, because a camera saw a person
	// elsewhere shortly before, to its Since. The sighting elsewhere ages, but the token cannot be seen
	// again, so the listener goes on counting while the token stays. See robotViewHold.
	viewPassed map[string]time.Time
}

// backoffRooms narrows what a run that ended leaves to back off. todo is run.todo: the room in progress, then
// the rooms not reached.
func (ir *interruptRun) backoffRooms(todo []string) []string {
	switch {
	case ir.shortened:
		return nil
	case ir.currentOnly && len(todo) > 0:
		return todo[:1]
	}
	return todo
}

// hearsRoom reports whether the listener hears room.
func (s *Scheduler) hearsRoom(l Listener, room string) bool {
	return s.prox.earshot.heardBy(l, room)
}

// workRoom is the room the robot is cleaning now, or "" while it travels, waits or is at the dock. A robot
// in the next room of the tour is cleaning that room, also before next_room_dwell has confirmed it. Without
// a position, it is the room it was last known to clean.
func workRoom(r *run, st *valetudo.State, room string, posOK bool) string {
	switch {
	case st.Status != valetudo.StatusCleaning || st.Flag == valetudo.FlagResumable:
		return ""
	case !posOK || room == "":
		return r.current
	case room == r.current || room == r.nextTarget():
		return room
	}
	return ""
}

// checkInterrupt applies the in-run rules of control proximity to the tracked run. It returns false when the
// proximity keys do not fit the house map. The model is then off and no run starts, but a run that is going
// all the same (one found at startup) is left to the legacy route check, so that it is not without any rule.
// A run started by hand never comes here: see run.occupancyExempt. The caller holds tickMu.
func (s *Scheduler) checkInterrupt(now time.Time, st *valetudo.State, room string, posOK bool) bool {
	in := s.proximityNow(now)
	if in == nil {
		return false
	}
	r := s.run
	ir := &r.ir
	ir.watch = false
	work := workRoom(r, st, room, posOK)
	defer func() { ir.phase = runPhase(r, st, work) }()

	atDockOrOnTheWay := st.Status == valetudo.StatusReturning || st.Status == valetudo.StatusDocked
	if r.homeAttempts > 0 && atDockOrOnTheWay {
		r.homeOutcome = "observed"
	}
	if r.aborted {
		s.driveHome(now, st)
		return true
	}
	if ir.pause != nil && atDockOrOnTheWay {
		// Someone else sent the paused robot home. The room it was cleaning is not finished.
		ir.currentOnly = true
		r.aborted, r.abortReason, r.paused, r.homeSent = true, "the robot went home while it was paused for "+
			ir.pause.listener, false, true
		ir.pause = nil
		return true
	}
	if ir.pause != nil {
		work = ir.pause.room
	}
	if work != "" {
		if ir.began == nil {
			ir.began = map[string]time.Time{}
		}
		if _, seen := ir.began[work]; !seen {
			ir.began[work] = now
		}
	}

	// What must not wait: the battery floor, an off-limits room, a sleeper. The room looked at is the one
	// being cleaned, or the one the robot is on its way to.
	todo := r.todo()
	target := work
	if target == "" && len(todo) > 0 {
		target = todo[0]
	}
	// A robot on its way home, or home with its job over, is left alone: its last room may be finished.
	jobOver := st.Status == valetudo.StatusDocked && r.leftDock && st.Flag != valetudo.FlagResumable &&
		st.DockStatus != valetudo.DockStatusCleaning
	if st.Status != valetudo.StatusReturning && !jobOver {
		if why := s.stopAtOnce(in, st, target, room, posOK); why != "" {
			s.sendHome(now, st, why)
			return true
		}
	}

	if ir.pause != nil {
		s.checkPause(now, st, in)
		return true
	}
	if ir.restDropped != "" && r.inferredSet[ir.dropAfter] {
		ir.shortened = true
		s.sendHome(now, st, "room "+ir.dropAfter+" is finished and the rest of the run was dropped: "+ir.restDropped)
		return true
	}
	if work == "" {
		return true // travelling, washing the mop or at the dock: a person does not matter
	}

	stay, hear := s.closeListeners(now, in, work)
	switch {
	case stay != "" && ir.restDropped != "" && work != ir.dropAfter:
		// The run was to end after the room before this one, and a person is here too. There is nothing to
		// wait for.
		ir.shortened = true
		s.sendHome(now, st, ir.restDropped+"; "+stay+" is in the space of room "+work)
	case stay != "" && ir.pauseCount >= s.cfg.Interrupt.Pauses():
		ir.currentOnly = true
		s.sendHome(now, st, fmt.Sprintf("%s is in the space of room %s, and the run already paused %d times",
			stay, work, ir.pauseCount))
	case stay != "":
		why := stay + " is in the space of room " + work
		if s.command(valetudo.ActionPause, why) == nil {
			ir.pauseCount++
			ir.pause = &runPause{since: now, deadline: now.Add(s.cfg.Interrupt.PauseWait), room: work,
				listener: stay, count: ir.pauseCount}
			r.paused, ir.watch = true, true
			s.logger.Info("Vacuum paused for a person in the space it cleans", zap.String("room", work),
				zap.String("listener", stay), zap.Int("pause", ir.pauseCount),
				zap.Time("deadline", ir.pause.deadline))
		}
	case hear != "" && ir.restDropped == "" && len(todo) > 1:
		ir.restDropped, ir.dropAfter = hear+" hears room "+work, work
		s.logger.Info("Vacuum will go home after the room in progress; the rest of the run is dropped",
			zap.String("room", work), zap.String("listener", hear), zap.Strings("dropped", todo[1:]))
	}
	return true
}

// runPhase names where the run is.
func runPhase(r *run, st *valetudo.State, work string) string {
	switch {
	case st.Status == valetudo.StatusDocked:
		return phaseDock
	case r.aborted || st.Status == valetudo.StatusReturning:
		return phaseReturning
	case r.ir.pause != nil:
		return phasePaused
	case work != "":
		return phaseCleaning
	}
	return phaseTravelling
}

// stopAtOnce says why the robot must go home now, without a wait, or "". target is the room being cleaned or
// the next one to clean.
func (s *Scheduler) stopAtOnce(in *proximityView, st *valetudo.State, target, room string, posOK bool) string {
	docked := st.Status == valetudo.StatusDocked
	if st.HasBattery && float64(st.Battery) <= s.cfg.Battery.FloorPercent() && !docked {
		return fmt.Sprintf("battery %d%% reached the floor %g%%", st.Battery, s.cfg.Battery.FloorPercent())
	}
	if why, bad := in.offLimits[room]; bad && posOK && !docked {
		s.run.ir.currentOnly = true
		return "robot is in " + room + ", which is off limits (" + why + ")"
	}
	if target == "" {
		return ""
	}
	if why, bad := in.offLimits[target]; bad {
		s.run.ir.currentOnly = true
		return "room " + target + " is off limits (" + why + ")"
	}
	for _, l := range in.listeners {
		if l.NoEntry && l.Counts && s.hearsRoom(l, target) {
			s.run.ir.currentOnly = true
			return l.Source + " hears room " + target
		}
	}
	return ""
}

// closeListeners looks at the people around the room the robot cleans. stay is the source of a listener who
// is in the room's space and sure enough to pause the robot. hear is the source of one who hears the room
// and lets the robot finish it, but no more. Both are "" when there is none. It also asks for fast polls
// while a person in the space is not sure enough yet.
//
//   - A sleeper is handled by stopAtOnce.
//   - A variable listener, such as a TV, places a person only roughly. It never pauses the robot. While the
//     household is away it does not count.
//   - A listener a camera sees must be confirmed and fresh. A person seen only briefly is watched. So is
//     one the robot-in-view rule holds back (robotViewHold); it does not count.
//   - A token where no camera sees pauses the robot only in the room's own space, when it came after the
//     robot began the room and has stayed for confirm_span. One that was there before is not new information.
//     One the robot-in-view rule holds back does not count, and is not watched: time does not change it.
//   - An area that is not known never counts.
func (s *Scheduler) closeListeners(now time.Time, in *proximityView, work string) (stay, hear string) {
	for _, l := range in.listeners {
		if l.Held && l.In(work) && l.Confidence != ConfPresumed {
			s.run.ir.watch = true // the sighting may soon have gone on for long enough
		}
		if !l.Counts || l.NoEntry {
			continue
		}
		inSpace := l.In(work)
		switch l.Confidence {
		case ConfTrusted:
			if hear == "" && (inSpace || s.hearsRoom(l, work)) {
				hear = l.Source
			}
		case ConfConfirmed, ConfSighted:
			switch {
			case l.Fresh && inSpace && stay == "":
				stay = l.Source
			case l.Fresh && hear == "" && s.hearsRoom(l, work):
				hear = l.Source
			case !l.Fresh && inSpace && l.Confidence == ConfSighted:
				s.run.ir.watch = true
			}
		case ConfPresumed:
			if !inSpace || l.Since.IsZero() || l.Since.Before(s.run.ir.began[work]) {
				continue
			}
			if now.Sub(l.Since) < s.cfg.Presence.ConfirmSpan {
				s.run.ir.watch = true
			} else if stay == "" {
				stay = l.Source
			}
		}
	}
	return stay, hear
}

// checkPause handles a robot paused for a person. It resumes the job once the space has been without a
// listener for clear_after, and sends the robot home when pause_wait is over.
func (s *Scheduler) checkPause(now time.Time, st *valetudo.State, in *proximityView) {
	r := s.run
	p := r.ir.pause
	r.ir.watch = true
	if stay, _ := s.closeListeners(now, in, p.room); stay != "" {
		p.clearSince = time.Time{}
	} else if p.clearSince.IsZero() {
		p.clearSince = now
	}
	if !p.clearSince.IsZero() && now.Sub(p.clearSince) >= s.cfg.Interrupt.ClearAfter {
		// Start resumes the job the pause left; Valetudo keeps the rooms still to clean. A start that fails
		// is tried again on the next poll, until the wait is over.
		if s.command(valetudo.ActionStart, "the space of room "+p.room+" is clear again") == nil {
			s.logger.Info("Vacuum resumes after a pause for a person", zap.String("room", p.room),
				zap.String("listener", p.listener), zap.Duration("paused", now.Sub(p.since)),
				zap.Strings("unfinished", r.todo()))
			r.paused, r.ir.pause = false, nil
			return
		}
	}
	if !now.Before(p.deadline) {
		r.ir.currentOnly = true
		s.sendHome(now, st, fmt.Sprintf("%s stayed in the space of room %s for %s", p.listener, p.room,
			shortDuration(now.Sub(p.since))))
	}
}

// sendHome gives up the run and sends the robot home. Nothing holds it back: not a person on the way, and
// not a person in the dock room.
func (s *Scheduler) sendHome(now time.Time, st *valetudo.State, why string) {
	r := s.run
	r.aborted, r.abortReason, r.ir.pause, r.paused = true, why, nil, false
	s.logger.Warn("Vacuum run is given up; the robot goes home", zap.String("reason", why),
		zap.String("robot_room", r.lastKnownRoom), zap.Strings("unfinished", r.todo()))
	s.driveHome(now, st)
}

// driveHome sends home, and checks that the robot obeys. A command that failed is sent again on every poll.
// A command the robot acknowledged without starting to return is sent once more after homeObserveAfter.
// When that does not help either, the robot is paused, so that it is at least quiet; the run then ends by
// the end or the stall rule, and the stranded-robot rule sends it home again later.
func (s *Scheduler) driveHome(now time.Time, st *valetudo.State) {
	r := s.run
	if !r.homeSent {
		if s.commandHome(r.abortReason) == nil {
			r.homeSent, r.paused = true, false
		}
		return
	}
	if r.homeOutcome != "acknowledged" || st.Status == valetudo.StatusError ||
		now.Before(r.homeSentAt.Add(homeObserveAfter)) {
		return
	}
	if r.homeAttempts < homeMaxAttempts {
		s.logger.Warn("Vacuum home command was acknowledged but return was not observed; retrying",
			zap.Int("attempt", r.homeAttempts+1), zap.String("status", st.Status))
		_ = s.commandHome("return not observed after acknowledged home command")
		return
	}
	r.homeOutcome = "failed"
	s.logger.Error("Vacuum home command was acknowledged but return was not observed; pausing",
		zap.Int("attempts", r.homeAttempts), zap.String("status", st.Status))
	_ = s.command(valetudo.ActionPause, "home command acknowledged but return not observed")
}

// view puts the in-run state into the run's shadow view.
func (ir *interruptRun) view(v *shadowstate.VacuumRun) {
	v.Phase, v.PauseCount, v.RestDropped = ir.phase, ir.pauseCount, ir.restDropped
	if p := ir.pause; p != nil {
		v.Pause = &shadowstate.VacuumRunPause{Since: p.since, Room: p.room, Listener: p.listener, Count: p.count,
			Deadline: p.deadline}
		if !p.clearSince.IsZero() {
			clearSince := p.clearSince
			v.Pause.ClearSince = &clearSince
		}
	}
}
