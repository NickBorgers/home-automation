package vacuum

import (
	"context"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"homeautomation/internal/ha"
	"homeautomation/internal/housemap"
	"homeautomation/internal/shadowstate"
	"homeautomation/internal/state"
	"homeautomation/internal/valetudo"
	"homeautomation/pkg/occupancy"
	"homeautomation/pkg/plugin"

	"go.uber.org/zap"
)

// Robot is the part of the Valetudo client the scheduler uses.
type Robot interface {
	State(ctx context.Context) (*valetudo.State, error)
	Map(ctx context.Context) (*valetudo.Map, error)
	CleanSegments(ctx context.Context, ids []string) error
	SetPreset(ctx context.Context, capability, name string) error
	Presets(ctx context.Context, capability string) ([]string, error)
	Basic(ctx context.Context, action string) error
	Restrictions(ctx context.Context) (*valetudo.Restrictions, error)
	SetRestrictions(ctx context.Context, r valetudo.Restrictions) error
}

// Run origins distinguish jobs started here from jobs observed outside the scheduler.
const (
	originScheduler = "scheduler"
	originExternal  = "external"
	originAdopted   = "adopted"
)

// Run outcomes.
const (
	outcomeCompleted = "completed"
	outcomeAborted   = "aborted"
	outcomeStopped   = "stopped"
	// outcomeStalled and outcomeError end a run that made no progress for stall_timeout. outcomeError is used
	// when the robot reported an error during the stall.
	outcomeStalled = "stalled"
	outcomeError   = "error"
)

// withCommandTimeout runs one robot command bounded by commandTimeout.
func (s *Scheduler) withCommandTimeout(fn func(ctx context.Context) error) error {
	ctx, cancel := context.WithTimeout(s.ctx, commandTimeout)
	defer cancel()
	return fn(ctx)
}

// commandTimeout bounds every robot command (presets, segment clean, pause, home), so a robot that has
// gone silent fails fast and the next tick can try again.
const commandTimeout = 5 * time.Second

// startGrace is how long a run we sent may stay docked before it counts as not started.
const startGrace = 3 * time.Minute

// endConfirmPolls is how many polls in a row must show the run ended before it counts as ended. A robot
// with a washing dock goes back to the dock in the middle of a job to wash its mop, and to recharge.
const endConfirmPolls = 2

// homeObserveAfter is how long an acknowledged home command may remain unreflected in robot state before a retry.
// homeMaxAttempts bounds retries before the scheduler pauses a robot that is still cleaning.
const (
	homeObserveAfter = 30 * time.Second
	homeMaxAttempts  = 2
)

// dockDriftM is how far the dock may seem to move before the map frame is treated as changed. It matches
// the deployment's tracing tool.
const dockDriftM = 0.5

// Scheduler is the dirty-room scheduler. One goroutine runs every tick; Home Assistant and occupancy
// callbacks only queue events and wake it.
type Scheduler struct {
	ctx          context.Context
	haClient     ha.HAClient
	stateManager *state.Manager
	logger       *zap.Logger
	readOnly     bool
	timeProvider plugin.TimeProvider
	cfg          *SchedulerConfig
	houseMap     *housemap.Map
	graph        *housemap.Graph
	robot        Robot
	occupancy    *occupancy.Hub
	shadow       *shadowstate.VacuumTracker
	subHelper    *shadowstate.SubscriptionHelper

	reason    string // why the scheduler cannot run; empty when it can
	dockRoom  string
	dirtyKeys map[string]itemKey

	// tickMu serializes ticks. Everything below it, down to eventsMu, belongs to the tick.
	tickMu          sync.Mutex
	taints          []taint
	plan            *Plan
	planAt          time.Time
	lastPlanAt      time.Time
	pendingKey      string
	pendingSince    time.Time
	loggedWould     string    // key of the plan a passive scheduler "would have started"
	wouldAt         time.Time // when it would have started
	run             *run
	lastRun         *run
	robotState      *valetudo.State
	robotErr        string
	lastPoll        time.Time
	robotRoom       string
	cleanedOverlay  map[itemKey]time.Time
	boolOverlay     map[string]bool
	numOverlay      map[string]float64
	expectOff       map[string]bool
	warnings        map[string]string
	warnedOnce      map[string]bool
	retryTarget     string
	retryReason     string
	retryAfter      time.Time
	occupancyRetry  bool
	observedIdle    bool
	runStateValue   string
	retryTrigger    string
	retryOutcome    string
	retrySkipReason string
	// interruptedRuns counts scheduler runs in a row that ended without completing and without finishing a
	// room. From the second one on, no run starts before backoffUntil; backoffReason says why. See
	// noteRunForBackoff. Kept in memory only: a restart forgets it.
	interruptedRuns int
	backoffUntil    time.Time
	backoffReason   string

	// travelFanTried is set once the first tick has asked the robot for its fan presets. It keeps an
	// unreachable robot from being asked on every poll; startRun asks again while travelFanChecked is false.
	travelFanTried bool
	// travelFanChecked is set once the robot answered and travel_fan_speed was checked against its list.
	travelFanChecked bool
	// travelFanProblem says why travel_fan_speed is not valid. "" when it is valid or not checked yet.
	travelFanProblem string

	// fence is what the scheduler knows about its virtual walls on the robot (fence.go). fenceVerifyDelay is
	// the wait between two read-backs of the restrictions.
	fence            fenceState
	fenceVerifyDelay time.Duration
	// strandSince is when the robot was first seen idle or paused away from the dock with no run tracked;
	// strandHomeAt is when it was last sent home for that. Both are zero otherwise.
	strandSince  time.Time
	strandHomeAt time.Time

	// waterErrorNow is true while the error sensor reports the water error. waterFallback holds the out-of-water
	// state when its helper is missing. dryVacuumed is when each room last got a vacuum-only pass while out of
	// water; it is kept in memory only. See water.go.
	waterErrorNow     bool
	waterFallback     bool
	freshwaterOKSince time.Time
	dryVacuumed       map[string]time.Time

	// prox is what the proximity model keeps between ticks. See proximity_shadow.go.
	prox *proximityState

	eventsMu sync.Mutex
	events   []boolEvent

	wake        chan struct{}
	stopCh      chan struct{}
	stopOnce    sync.Once
	wg          sync.WaitGroup
	manualTicks bool
	unsubOcc    func()
}

// NewScheduler builds a scheduler. houseMap, robot and occ may be nil; the scheduler then reports why it
// cannot run. timeProvider nil means real time.
func NewScheduler(
	ctx context.Context,
	haClient ha.HAClient,
	stateManager *state.Manager,
	cfg *SchedulerConfig,
	houseMap *housemap.Map,
	robot Robot,
	occ *occupancy.Hub,
	tracker *shadowstate.VacuumTracker,
	registry *shadowstate.SubscriptionRegistry,
	logger *zap.Logger,
	readOnly bool,
	timeProvider plugin.TimeProvider,
) *Scheduler {
	if timeProvider == nil {
		timeProvider = plugin.RealTimeProvider{}
	}
	log := logger.Named("vacuum.scheduler")
	s := &Scheduler{
		ctx:            ctx,
		haClient:       haClient,
		stateManager:   stateManager,
		logger:         log,
		readOnly:       readOnly,
		timeProvider:   timeProvider,
		cfg:            cfg,
		houseMap:       houseMap,
		robot:          robot,
		occupancy:      occ,
		shadow:         tracker,
		subHelper:      shadowstate.NewSubscriptionHelper(haClient, stateManager, registry, tracker, "vacuum", log),
		dirtyKeys:      map[string]itemKey{},
		cleanedOverlay: map[itemKey]time.Time{},
		boolOverlay:    map[string]bool{},
		numOverlay:     map[string]float64{},
		expectOff:      map[string]bool{},
		warnings:       map[string]string{},
		warnedOnce:     map[string]bool{},
		dryVacuumed:    map[string]time.Time{},
		wake:           make(chan struct{}, 1),
		stopCh:         make(chan struct{}),
	}
	s.fenceVerifyDelay = defaultFenceVerifyDelay
	s.reason = s.configure()
	return s
}

// configure checks the config against the house map. It returns why the scheduler cannot run.
func (s *Scheduler) configure() string {
	switch {
	case s.cfg.Err != nil:
		return s.cfg.Err.Error()
	case !s.cfg.Enabled():
		return "mode is off"
	case s.houseMap == nil:
		return "no house map (" + housemap.FileName + ")"
	case s.robot == nil:
		return "no Valetudo client"
	}
	s.graph = s.houseMap.Graph()

	s.dockRoom = s.cfg.DockRoom
	if s.dockRoom == "" && s.houseMap.Valetudo != nil && len(s.houseMap.Valetudo.DockM) == 2 {
		d := s.houseMap.Valetudo.DockM
		s.dockRoom = s.houseMap.SpaceAt(housemap.Point{d[0], d[1]})
	}
	if !s.graph.Has(s.dockRoom) {
		return fmt.Sprintf("dock room %q is not a room in the house map; set scheduler.dock_room or valetudo.dock_m",
			s.dockRoom)
	}
	for _, sl := range s.cfg.Sleepers {
		for _, r := range sl.Rooms {
			if !s.graph.Has(r) {
				return fmt.Sprintf("sleeper room %q (%s) is not a room in the house map", r, sl.State)
			}
		}
		for _, r := range sl.Near {
			if !s.graph.Has(r) {
				return fmt.Sprintf("sleeper near room %q (%s) is not a room in the house map", r, sl.State)
			}
		}
	}
	areas := map[string]bool{}
	for _, r := range s.graph.Rooms() {
		areas[s.graph.Area(r)] = true
	}
	for _, room := range s.cfg.RoomNames() {
		for _, a := range s.cfg.Rooms[room].QuietFor {
			if !areas[a] {
				return fmt.Sprintf("scheduler.rooms.%s.quiet_for: area %q is not an area in the house map", room, a)
			}
		}
	}
	for _, k := range s.cfg.itemKeys() {
		s.dirtyKeys[dirtyEntity(k)] = k
	}
	return ""
}

// Start subscribes to inputs and starts the tick loop. A scheduler that cannot run only publishes why.
func (s *Scheduler) Start() error {
	if s.reason != "" {
		if s.cfg.Mode != ModeOff || s.cfg.Err != nil {
			s.logger.Warn("Vacuum scheduler not running", zap.String("reason", s.reason))
		}
		s.publish(s.timeProvider.Now())
		return nil
	}
	for _, room := range s.cfg.RoomNames() {
		if !s.graph.Has(room) {
			s.logger.Warn("Vacuum scheduler room is not in the house map; it will be skipped", zap.String("room", room))
		}
	}
	if s.houseMap.Valetudo == nil {
		s.logger.Warn("House map has no valetudo frame; robot position is not available")
	}

	if s.occupancy != nil {
		s.unsubOcc = s.occupancy.Subscribe(s.poke)
	} else {
		s.logger.Warn("No occupancy hub; every area counts as occupied and nothing will be cleaned")
	}
	for _, key := range s.sleeperVars() {
		if err := s.subHelper.SubscribeToState(key, func(string, interface{}, interface{}) { s.poke() }); err != nil {
			s.logger.Warn("Cannot subscribe to sleeper state variable; it counts as asleep",
				zap.String("key", key), zap.Error(err))
		}
	}
	for _, key := range s.holdVars() {
		if err := s.subHelper.SubscribeToState(key, func(string, interface{}, interface{}) { s.poke() }); err != nil {
			s.logger.Warn("Cannot subscribe to hold_while state variable; won't react to changes, "+
				"it may still hold on each tick",
				zap.String("key", key), zap.Error(err))
		}
	}
	for _, entity := range sortedKeys(s.dirtyKeys) {
		if err := s.subHelper.SubscribeToEntity(entity, s.queueBoolEvent); err != nil {
			s.logger.Warn("Cannot subscribe to taint helper", zap.String("entity", entity), zap.Error(err))
		}
	}
	s.startWater()
	s.subscribeProximity()
	s.subHelper.CaptureInitialInputs()

	s.logger.Info("Vacuum scheduler started",
		zap.String("mode", s.cfg.Mode), zap.Bool("read_only", s.readOnly),
		zap.String("dock_room", s.dockRoom), zap.Int("rooms", len(s.cfg.Rooms)))

	if !s.manualTicks {
		s.wg.Add(1)
		go s.loop()
	}
	return nil
}

// Stop ends the loop and the subscriptions.
func (s *Scheduler) Stop() {
	s.stopOnce.Do(func() { close(s.stopCh) })
	s.wg.Wait()
	if s.unsubOcc != nil {
		s.unsubOcc()
	}
	if s.occupancy != nil {
		s.occupancy.SetVacuum("") // stopped: the robot's area is no longer known
	}
	s.subHelper.UnsubscribeAll()
}

func (s *Scheduler) loop() {
	defer s.wg.Done()
	interval := s.cfg.TrackInterval
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	// Quiet travel polls faster while the robot drives between rooms.
	retime := func() {
		if d := s.currentPollInterval(); d != interval {
			interval = d
			ticker.Reset(d)
		}
	}
	s.tick(true)
	retime()
	for {
		select {
		case <-s.stopCh:
			return
		case <-s.ctx.Done():
			return
		case <-ticker.C:
			s.tick(false)
		case <-s.wake:
			s.tick(true)
		}
		retime()
	}
}

// poke wakes the loop after an input changed. It never blocks.
func (s *Scheduler) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// tick is one step: read the robot, track a run, update taints, plan, and maybe start a run. woke means an
// input changed.
//
// tickMu is held across the robot's HTTP calls, so ticks never overlap. Stop waits for an in-flight call;
// every call is bounded by the client timeout, and commands by commandTimeout.
func (s *Scheduler) tick(woke bool) {
	s.tickMu.Lock()
	defer s.tickMu.Unlock()
	now := s.timeProvider.Now()
	defer s.persistRunState()
	s.warnings = map[string]string{}
	defer s.forgetClearedWarnings()

	s.processEvents()
	if !s.travelFanTried {
		s.travelFanTried = true
		s.checkTravelFan()
	}
	st, err := s.robot.State(s.ctx)
	if err != nil {
		s.robotErr = err.Error()
		s.warn("robot", "cannot read the robot: "+err.Error())
		if s.run != nil && s.robotState != nil {
			// The robot cannot be read, but it may still take commands. Keep occupancy-aware routing working with
			// what was last seen: the last state and the last room.
			s.checkRouteAvailability(s.robotState, "", false)
		}
		s.evaluateTaints(now)
		s.fanWarnings()
		s.fenceWarnings()
		s.publish(now)
		return
	}
	prev := s.robotState
	s.robotState, s.robotErr, s.lastPoll = st, "", now
	s.checkFreshwaterRecovery(now, st)
	if prev == nil || prev.Battery != st.Battery || prev.Status != st.Status {
		woke = true
	}

	s.trackRun(now, st)
	if s.run == nil {
		// With no run, scheduler walls must come off before anything else starts, and a robot left standing
		// away from the dock is sent home.
		s.settleFence()
		s.checkStranded(now, st)
	} else {
		s.strandSince, s.strandHomeAt = time.Time{}, time.Time{}
	}
	s.evaluateTaints(now)
	backoffOver := !s.backoffUntil.IsZero() && !now.Before(s.backoffUntil)
	if s.run == nil && (woke || backoffOver || s.pendingKey != "" || now.Sub(s.lastPlanAt) >= s.cfg.ReplanInterval) {
		s.replan(now)
	}
	s.fanWarnings()
	s.fenceWarnings()
	s.publish(now)
}

// ---------------------------------------------------------------------------
// Planning and the start gate
// ---------------------------------------------------------------------------

// blockedAreas lists areas that are occupied or not known. Without a hub every area is blocked.
func (s *Scheduler) blockedAreas() map[string]bool {
	out := map[string]bool{}
	for _, room := range s.graph.Rooms() {
		a := s.graph.Area(room)
		if s.occupancy == nil {
			out[a] = true
			continue
		}
		occ, known := s.occupancy.Occupied(a)
		if occ || !known {
			out[a] = true
		}
	}
	return out
}

func (s *Scheduler) sleeperVars() []string {
	seen := map[string]bool{}
	var out []string
	for _, sl := range s.cfg.Sleepers {
		for _, v := range []string{sl.State, sl.Require} {
			if v != "" && !seen[v] {
				seen[v] = true
				out = append(out, v)
			}
		}
	}
	return out
}

// sleepers lists the rooms of people asleep now, and maps each room near one of them (SleeperConfig.Near) to
// that sleeper's rooms. A variable that cannot be read counts as asleep, and a require variable that cannot
// be read counts as on.
func (s *Scheduler) sleepers() (rooms []string, near map[string]string) {
	near = map[string]string{}
	for _, sl := range s.cfg.Sleepers {
		asleep, err := s.stateManager.GetBool(sl.State)
		if err != nil {
			s.warn("sleeper:"+sl.State, "cannot read "+sl.State+"; its rooms count as asleep")
			asleep = true
		}
		if asleep && sl.Require != "" {
			req, err := s.stateManager.GetBool(sl.Require)
			if err != nil {
				s.warn("sleeper:"+sl.Require, "cannot read "+sl.Require+"; counted as on")
				req = true
			}
			asleep = req
		}
		if asleep {
			rooms = append(rooms, sl.Rooms...)
			for _, r := range sl.Near {
				if _, ok := near[r]; !ok {
					near[r] = strings.Join(sl.Rooms, ", ")
				}
			}
		}
	}
	return rooms, near
}

// restrictions applies the planner's room rules to the current sleepers and quiet_for rooms, with the given
// areas blocked.
func (s *Scheduler) restrictions(blockedAreas map[string]bool) Restrictions {
	rooms, near := s.sleepers()
	return ComputeRestrictions(s.graph, blockedAreas, rooms, near, s.quietFor())
}

func (s *Scheduler) segments() map[string]string {
	out := make(map[string]string, len(s.cfg.Rooms))
	for name, r := range s.cfg.Rooms {
		out[name] = r.SegmentID
	}
	return out
}

// quietFor maps each configured room to the areas within earshot of it.
func (s *Scheduler) quietFor() map[string][]string {
	out := map[string][]string{}
	for name, r := range s.cfg.Rooms {
		if len(r.QuietFor) > 0 {
			out[name] = r.QuietFor
		}
	}
	return out
}

// replan builds a plan and runs the start gate: the same plan must hold for StableFor before it starts.
func (s *Scheduler) replan(now time.Time) {
	st := s.robotState
	sleeperRooms, sleeperNear := s.sleepers()
	in := PlanInput{
		Graph:        s.graph,
		DockRoom:     s.dockRoom,
		Segments:     s.segments(),
		BlockedAreas: s.blockedAreas(),
		SleeperRooms: sleeperRooms,
		SleeperNear:  sleeperNear,
		QuietFor:     s.quietFor(),
		Hold:         s.holdReason(),
		Battery:      st.Battery,
		HasBattery:   st.HasBattery,
		Docked:       s.robotCanStart(), // also true while robot sits in the water error; see water.go
		TripCost:     s.tripCost(),
		StartMin:     s.cfg.Battery.StartMinPercent(),
		Floor:        s.cfg.Battery.FloorPercent(),
	}
	var missing []Skip
	for _, t := range s.taints {
		if len(t.Missing) > 0 {
			missing = append(missing, Skip{Room: t.Key.Room, Treatment: t.Key.Treatment,
				Reason: "missing helper " + t.Missing[0]})
			continue
		}
		if t.Dirty {
			in.Items = append(in.Items, PlanItem{Room: t.Key.Room, Treatment: t.Key.Treatment, Score: t.Score,
				Manual: t.Manual, Cost: t.Cost})
		}
	}
	if s.waterEmpty() {
		var dry []Skip
		in.Items, dry = s.vacuumOnly(now, in.Items)
		missing = append(missing, dry...)
	} else {
		clear(s.dryVacuumed)
	}
	p := BuildPlan(in)
	p.Skipped = append(p.Skipped, missing...)
	s.applyRetryGuard(now, &p)
	s.applyRetryBackoff(now, &p)
	// A plan that would start is held back while the fence helper cannot be trusted. Say so in the plan,
	// instead of letting the start fail every time.
	fenceBlock := ""
	if !p.Empty() {
		fenceBlock = s.fenceHelperBlock(now)
		if fenceBlock != "" {
			p.Reason = fenceBlock
		}
	}
	s.plan, s.planAt, s.lastPlanAt = &p, now, now

	if p.Empty() {
		if s.occupancyRetry {
			if s.retryOutcome != "skipped" || s.retrySkipReason != p.Reason {
				s.logger.Info("Vacuum occupancy retry skipped", zap.String("trigger", s.retryTrigger),
					zap.String("reason", p.Reason))
			}
			s.retryOutcome, s.retrySkipReason = "skipped", p.Reason
		}
		if s.pendingKey != "" {
			s.logger.Info("Vacuum plan dropped", zap.String("reason", p.Reason))
		}
		s.pendingKey, s.loggedWould, s.wouldAt = "", "", time.Time{}
		return
	}
	if p.Key() == s.loggedWould {
		// A passive scheduler already "started" this plan. It stays started until the plan changes.
		return
	}
	s.loggedWould, s.wouldAt = "", time.Time{}
	stableFor := s.cfg.StableFor
	if s.occupancyRetry {
		stableFor = s.cfg.OccupancyRetryStableFor
	}
	if p.Key() != s.pendingKey {
		s.pendingKey, s.pendingSince = p.Key(), now
		if s.occupancyRetry {
			s.retryOutcome, s.retrySkipReason = "debouncing", ""
			s.logger.Info("Vacuum occupancy retry triggered", zap.String("trigger", s.retryTrigger),
				zap.Duration("stable_for", s.cfg.OccupancyRetryStableFor), zap.Strings("rooms", p.Rooms))
		}
		s.logger.Info("Vacuum plan pending", zap.String("plan", p.Key()), zap.Float64("cost", p.Cost),
			zap.Float64("budget", p.Budget), zap.Duration("stable_for", stableFor))
		return
	}
	if now.Sub(s.pendingSince) < stableFor {
		return
	}
	if fenceBlock != "" {
		return // the plan's reason says why; the next tick asks again
	}
	s.startRun(now, p)
}

// applyRetryGuard keeps a target that recently failed behind other eligible rooms. A lone failed target
// stays dirty but waits for the stall timeout before another attempt.
func (s *Scheduler) applyRetryGuard(now time.Time, p *Plan) {
	if s.retryTarget == "" {
		return
	}
	failed := -1
	for i, room := range p.Rooms {
		if room == s.retryTarget {
			failed = i
			break
		}
	}
	if failed < 0 {
		if !now.Before(s.retryAfter) {
			s.logger.Info("Vacuum target retry cooldown expired", zap.String("room", s.retryTarget),
				zap.String("failure_reason", s.retryReason))
			s.retryTarget, s.retryReason, s.retryAfter = "", "", time.Time{}
		}
		return
	}
	// Once a rotated plan is pending, keep its order through the start gate even if the cooldown expires.
	// Otherwise the old nearest-neighbour order would replace it and restart stable_for at the last moment.
	if !now.Before(s.retryAfter) && (len(p.Rooms) == 1 || s.pendingKey == "") {
		s.logger.Info("Vacuum target retry cooldown expired", zap.String("room", s.retryTarget),
			zap.String("failure_reason", s.retryReason))
		s.retryTarget, s.retryReason, s.retryAfter = "", "", time.Time{}
		return
	}
	if len(p.Rooms) == 1 {
		reason := fmt.Sprintf("target %s waits for retry cooldown until %s after %s", s.retryTarget,
			s.retryAfter.Format(time.RFC3339), s.retryReason)
		p.Skipped = append(p.Skipped, Skip{Room: s.retryTarget, Treatment: p.Treatment, Reason: reason})
		p.Treatment, p.Rooms, p.Segments, p.Items, p.Cost, p.Reason = "", nil, nil, nil, 0, reason
		s.logger.Info("Vacuum target retry deferred", zap.String("room", s.retryTarget),
			zap.String("failure_reason", s.retryReason), zap.Time("retry_after", s.retryAfter))
		return
	}
	room, segment := p.Rooms[failed], p.Segments[failed]
	p.Rooms = append(append(p.Rooms[:failed], p.Rooms[failed+1:]...), room)
	p.Segments = append(append(p.Segments[:failed], p.Segments[failed+1:]...), segment)
	s.logger.Info("Vacuum failed target rotated to back of plan", zap.String("room", s.retryTarget),
		zap.String("failure_reason", s.retryReason), zap.Strings("rooms", p.Rooms),
		zap.Time("retry_after", s.retryAfter))
}

// retryBackoffDelay is how long the next run waits after n scheduler runs in a row were interrupted without
// finishing a room. One interrupted run keeps the normal start gate. The second waits retry_backoff, and
// every further one doubles the wait, up to retry_backoff_max.
func (s *Scheduler) retryBackoffDelay(n int) time.Duration {
	if n < 2 {
		return 0
	}
	d := s.cfg.RetryBackoff
	for i := 2; i < n && d < s.cfg.RetryBackoffMax; i++ {
		d *= 2
	}
	return min(d, s.cfg.RetryBackoffMax)
}

// noteRunForBackoff updates the backoff when a run ends. A run that completed or finished a room ends the
// backoff. Any other run the scheduler started counts as interrupted, except one ended by the water error:
// the next run is vacuum only, so it is not a retry of the same work.
func (s *Scheduler) noteRunForBackoff(now time.Time, r *run, outcome, reason string) {
	switch {
	case outcome == outcomeCompleted || len(r.done) > 0:
		if s.interruptedRuns > 0 {
			s.logger.Info("Vacuum retry backoff reset", zap.String("outcome", outcome), zap.Strings("done", r.done))
		}
		s.interruptedRuns, s.backoffUntil, s.backoffReason = 0, time.Time{}, ""
	case r.origin == originScheduler && outcome != outcomeNoWater:
		s.interruptedRuns++
		d := s.retryBackoffDelay(s.interruptedRuns)
		if d <= 0 {
			return
		}
		if reason == "" {
			reason = "run ended with outcome " + outcome
		}
		s.backoffUntil = now.Add(d)
		s.backoffReason = fmt.Sprintf("%d interrupted runs in a row finished no room; last: %s", s.interruptedRuns, reason)
		s.logger.Warn("Vacuum retry backs off", zap.Int("interrupted_runs", s.interruptedRuns),
			zap.Duration("delay", d), zap.Time("retry_after", s.backoffUntil), zap.String("reason", reason))
	}
}

// applyRetryBackoff holds every plan back until the backoff is over. The dirty rooms stay dirty.
func (s *Scheduler) applyRetryBackoff(now time.Time, p *Plan) {
	if s.backoffUntil.IsZero() {
		return
	}
	if !now.Before(s.backoffUntil) {
		s.logger.Info("Vacuum retry backoff is over", zap.Int("interrupted_runs", s.interruptedRuns))
		s.backoffUntil, s.backoffReason = time.Time{}, ""
		return
	}
	if p.Empty() {
		return // the plan already says why nothing runs
	}
	reason := fmt.Sprintf("retry backoff until %s: %s", s.backoffUntil.Format(time.RFC3339), s.backoffReason)
	for _, room := range p.Rooms {
		p.Skipped = append(p.Skipped, Skip{Room: room, Treatment: p.Treatment, Reason: reason})
	}
	p.Treatment, p.Rooms, p.Segments, p.Items, p.Cost, p.Reason = "", nil, nil, nil, 0, reason
}

// startRun sets the treatment's presets and starts a segment clean. In log_only mode or read-only, it only
// logs the run it would start.
//
// With quiet travel, the run starts at travel_fan_speed instead of the treatment's fan speed. If that preset
// fails, the run starts at the treatment's fan speed as before.
func (s *Scheduler) startRun(now time.Time, p Plan) {
	tc := s.cfg.Treatments[p.Treatment]
	if s.cfg.Mode != ModeActive || s.readOnly {
		s.loggedWould, s.wouldAt, s.pendingKey = p.Key(), now, ""
		fields := []zap.Field{zap.String("mode", s.cfg.Mode),
			zap.Bool("read_only", s.readOnly), zap.String("treatment", string(p.Treatment)),
			zap.Strings("rooms", p.Rooms), zap.Strings("segments", p.Segments),
			zap.Float64("cost", p.Cost), zap.Float64("budget", p.Budget)}
		if fan := s.quietFanFor(tc); fan != nil {
			fields = append(fields, zap.String("travel_fan_speed", fan.travel), zap.String("room_fan_speed", fan.treat))
		}
		s.logger.Info("Vacuum would start a run", fields...)
		if !s.readOnly {
			s.logWouldFence(p)
		}
		return
	}
	// Fence the no_enter rooms first. If that fails, nothing starts. Once walls are up, any later failure
	// takes them away again.
	fenced, err := s.fenceForRun(p)
	if err != nil {
		if !s.fence.pending { // a failed restore already says so, and matters more
			s.fence.problem = "run not started: " + err.Error()
		}
		s.startFailed(now, fmt.Errorf("fence no-enter rooms: %w", err))
		return
	}
	startFailed := func(err error) {
		s.startFailed(now, err)
		if fenced != nil {
			s.undoFence()
		}
	}
	s.checkTravelFan()
	fan := s.quietFanFor(tc)
	fanSet := ""
	for _, preset := range []struct{ capability, name string }{
		{valetudo.CapabilityOperationMode, tc.OperationMode},
		{valetudo.CapabilityFanSpeed, tc.FanSpeed},
		{valetudo.CapabilityWaterUsage, tc.WaterGrade},
	} {
		if preset.name == "" {
			continue
		}
		isFan := preset.capability == valetudo.CapabilityFanSpeed
		if isFan && fan != nil {
			err := s.setFan(fan.travel)
			if err == nil {
				fanSet = fan.travel
				continue
			}
			s.logger.Warn("Vacuum could not set the travel fan speed; the run starts at the treatment's fan speed",
				zap.String("travel_fan_speed", fan.travel), zap.Error(err))
			fan.lowerFailed = true
		}
		if err := s.withCommandTimeout(func(ctx context.Context) error {
			return s.robot.SetPreset(ctx, preset.capability, preset.name)
		}); err != nil {
			startFailed(fmt.Errorf("set %s %q: %w", preset.capability, preset.name, err))
			return
		}
		if isFan {
			fanSet = preset.name
		}
	}
	if err := s.withCommandTimeout(func(ctx context.Context) error {
		return s.robot.CleanSegments(ctx, p.Segments)
	}); err != nil {
		startFailed(fmt.Errorf("start segment clean: %w", err))
		return
	}
	s.logger.Info("Vacuum run started", zap.String("treatment", string(p.Treatment)),
		zap.Strings("rooms", p.Rooms), zap.Strings("segments", p.Segments),
		zap.Float64("cost", p.Cost), zap.Float64("budget", p.Budget))
	s.run = newRun(originScheduler, p.Treatment, p.Rooms, now, s.robotState)
	if s.occupancyRetry {
		s.retryOutcome, s.retrySkipReason = "newly_started", ""
		s.logger.Info("Vacuum occupancy retry started unfinished work", zap.String("trigger", s.retryTrigger),
			zap.Strings("rooms", p.Rooms))
		s.occupancyRetry = false
	}
	s.retryTarget, s.retryReason, s.retryAfter = "", "", time.Time{}
	s.run.fan, s.run.fanSpeed = fan, fanSet
	s.run.route, _ = plannedRoute(s.graph, s.dockRoom, p.Rooms)
	s.run.fenced = fenced
	s.fence.problem = ""
	s.pendingKey = ""
}

// startFailed restarts the gate, so a robot that refuses is not asked again every tick.
func (s *Scheduler) startFailed(now time.Time, err error) {
	s.logger.Error("Vacuum run did not start", zap.Error(err))
	s.robotErr = err.Error()
	s.pendingSince = now
}

// ---------------------------------------------------------------------------
// Tracking
// ---------------------------------------------------------------------------

// run is a run being tracked.
type run struct {
	origin     string
	accounting string
	treatment  Treatment // "" for a resumed run that clears nothing, such as mop only
	targets    []string  // in order; nil for a resumed run whose targets the robot did not report
	startedAt  time.Time
	// leftDock is true once the robot was seen anywhere but docked. Until then "docked" means "not started yet".
	leftDock bool
	// endPolls counts polls in a row that show the run ended.
	endPolls int
	// stallSince is when the current stretch without progress began; zero while the robot makes progress.
	// stallErr is true once the robot reported an error in that stretch.
	stallSince time.Time
	stallErr   bool
	// partialRoom is the room a resumed run's robot was in when the run was found. Its battery drop was seen
	// only in part, so no cost sample is learned for it.
	partialRoom string
	resumed     bool

	startBattery, lastBattery int
	haveBattery               bool

	current            string
	currentConfirmable bool
	done               []string
	doneSet            map[string]bool
	visited            []string
	visitedSet         map[string]bool
	inferred           []string
	inferredSet        map[string]bool
	confirmableSet     map[string]bool
	room               string // room at the last poll; "" when unknown
	roomSince          time.Time
	// pending is the next room of our own tour once the robot was seen cleaning in it, while that is not yet
	// confirmed; pendingSince is when the robot was first seen cleaning there. It is cleared when the robot is
	// seen cleaning in the current room again. Time not cleaning, such as a mop wash, zeroes pendingSince: the
	// wait starts over the next time the robot is seen cleaning in the pending room.
	pending       string
	pendingSince  time.Time
	lastKnownRoom string
	roomDrop      map[string]float64
	sampled       map[string]float64
	totalDrop     float64
	positionSeen  bool

	aborted      bool
	abortReason  string
	paused       bool
	homeSent     bool
	homeSentAt   time.Time
	homeAttempts int
	homeOutcome  string
	// waitSince is when the robot paused to wait for an occupied area to clear; zero when it is not waiting.
	// While it waits the run is not aborted: a way that clears in time resumes the run. See routeBlockedWait.
	waitSince time.Time
	// blockedReturnAt bounds an occupancy wait. Its reason and outcome are retained for shadow diagnostics.
	blockedReturnAt      time.Time
	blockedReturnReason  string
	blockedReturnOutcome string
	endedAt              time.Time
	outcome              string
	endReason            string

	// fan is quiet travel for this run; nil when it does not apply. fanSpeed is the fan preset the scheduler
	// last set.
	fan      *quietFan
	fanSpeed string

	// route is every room on the planned way, dock to each target and back; nil without targets. fenced
	// lists the doors the scheduler walled off before the run.
	route  map[string]bool
	fenced []string
}

func newRun(origin string, t Treatment, targets []string, now time.Time, st *valetudo.State) *run {
	r := &run{
		origin: origin, accounting: "segment_evidence", treatment: t,
		targets: append([]string(nil), targets...), startedAt: now,
		doneSet: map[string]bool{}, visitedSet: map[string]bool{}, inferredSet: map[string]bool{},
		confirmableSet: map[string]bool{},
		roomDrop:       map[string]float64{},
		sampled:        map[string]float64{},
	}
	if st != nil && st.HasBattery {
		r.startBattery, r.lastBattery, r.haveBattery = st.Battery, st.Battery, true
	}
	return r
}

// modeTreatment is what a resumed run does, from the robot's operation mode. Mop only clears nothing: a full
// clean needs vacuum and mop.
func modeTreatment(st *valetudo.State) Treatment {
	switch st.Presets[valetudo.PresetOperationMode] {
	case "vacuum_and_mop":
		return TreatmentFull
	case "", "vacuum":
		return TreatmentVacuum
	default:
		return ""
	}
}

// nextTarget is the first target the run has not finished and is not cleaning now.
func (r *run) nextTarget() string {
	for _, t := range r.targets {
		if !r.inferredSet[t] && t != r.current {
			return t
		}
	}
	return ""
}

// remaining lists the targets that are not credited. Rooms are credited only when the run ends, so during a
// run this is every target; use todo for what the robot still has to do.
func (r *run) remaining() []string {
	var out []string
	for _, t := range r.targets {
		if !r.doneSet[t] {
			out = append(out, t)
		}
	}
	return out
}

// todo lists the targets the robot still has to clean, in the order it will: the room in progress, then the
// targets it has not reached. A room it finished and left is not in it.
func (r *run) todo() []string {
	var out []string
	for _, t := range r.targets {
		if t == r.current && !r.inferredSet[t] && !r.doneSet[t] {
			out = append(out, t)
		}
	}
	for _, t := range r.targets {
		if t != r.current && !r.inferredSet[t] && !r.doneSet[t] {
			out = append(out, t)
		}
	}
	return out
}

// trackRun starts, follows and ends runs. The caller holds tickMu.
func (s *Scheduler) trackRun(now time.Time, st *valetudo.State) {
	if s.run == nil && st.Status != valetudo.StatusCleaning {
		s.observedIdle = true
		s.robotRoom = ""
		return
	}
	room, posOK := s.locate()
	if s.run == nil {
		s.resumeRun(now, st, room, posOK)
	}
	r := s.run

	if posOK && room != r.room {
		s.logRoomChange(r, st, room)
	}
	s.observe(r, now, st, room, posOK)
	if posOK {
		s.robotRoom = room
	} else {
		s.robotRoom = ""
	}

	if st.Status != valetudo.StatusDocked {
		r.leftDock = true
	}
	if s.waterErrorNow && st.Status == valetudo.StatusError && r.treatment != TreatmentVacuum {
		// The robot cannot mop without water. End at once, so the next run can vacuum.
		s.finish(now, outcomeNoWater, "the clean water tank is empty")
		return
	}
	if s.checkStall(now, r, st) {
		return
	}
	// A job in progress keeps the flag "resumable" while the robot is docked, returning, paused or idle, for
	// example to wash its mop or to recharge. A dock that is washing also means the job may go on. Only a
	// docked or idle robot with neither counts as the end, and only after endConfirmPolls polls in a row.
	// Until then the room being cleaned is not finished: the robot may come back to it.
	// A robot the live occupancy-routing rules paused is ours until it is home, whatever it reports: a Dreame reports
	// idle after a pause, with or without the flag.
	midJob := st.Flag == valetudo.FlagResumable || st.DockStatus == valetudo.DockStatusCleaning
	ended := (st.Status == valetudo.StatusDocked || (st.Status == valetudo.StatusIdle && !r.paused)) && !midJob
	if !ended || !r.leftDock {
		r.endPolls = 0
	}
	switch {
	case st.Status == valetudo.StatusDocked && !r.leftDock:
		// Our run was just sent; the robot has not left the dock yet. Give it a little while.
		if now.Sub(r.startedAt) > startGrace {
			s.logger.Warn("Vacuum run was sent but the robot never left the dock")
			s.finish(now, outcomeStopped, "")
			return
		}
	case ended:
		r.endPolls++
		if r.endPolls >= endConfirmPolls {
			outcome := outcomeCompleted
			switch {
			case r.aborted:
				outcome = outcomeAborted
			case st.Status == valetudo.StatusIdle:
				outcome = outcomeStopped
			}
			s.finish(now, outcome, "")
			return
		}
	}
	s.checkRouteAvailability(st, room, posOK)
	s.steerFan(r, st, room, posOK)
}

// resumeRun tracks a run the robot is in the middle of that this process did not start. It may be an
// external run (observed after idle) or an adopted run (found at startup with no durable record). Its targets
// are the rooms whose segments the robot's map marks active, as a nearest-neighbour tour from the robot's
// room. Its treatment follows the robot's operation mode. The caller holds tickMu.
func (s *Scheduler) resumeRun(now time.Time, st *valetudo.State, room string, posOK bool) {
	segments := s.activeSegments()
	var items []PlanItem
	for _, name := range s.cfg.RoomNames() {
		if segments[s.cfg.Rooms[name].SegmentID] && s.graph.Has(name) {
			items = append(items, PlanItem{Room: name})
		}
	}
	start := s.dockRoom
	if posOK && s.graph.Has(room) {
		start = room
	}
	var targets []string
	for _, it := range nearestNeighbour(s.graph, start, items) {
		targets = append(targets, it.Room)
	}
	origin := originAdopted
	if s.observedIdle {
		origin = originExternal
	}
	r := newRun(origin, modeTreatment(st), targets, now, st)
	if len(targets) == 0 {
		r.accounting = "uncertain"
	}
	s.restoreRunState(r, targets)
	if posOK {
		r.partialRoom = room
	}
	if len(targets) > 0 {
		r.route, _ = plannedRoute(s.graph, s.dockRoom, targets)
	}
	s.run = r
	fields := []zap.Field{zap.String("treatment", string(r.treatment)),
		zap.String("operation_mode", st.Presets[valetudo.PresetOperationMode]), zap.Strings("targets", targets),
		zap.String("robot_room", room)}
	if len(targets) == 0 {
		s.logger.Warn("Vacuum run in progress found, but the robot reports no target rooms; tracking it, and a "+
			"room visit is diagnostic only without active-segment evidence", fields...)
		return
	}
	s.logger.Info("Vacuum external run found; tracking its reported targets", fields...)
}

// activeSegments reads the segment ids the robot's map marks active for the job in progress. It is empty when
// the map cannot be read.
func (s *Scheduler) activeSegments() map[string]bool {
	out := map[string]bool{}
	m, err := s.robot.Map(s.ctx)
	if err != nil {
		s.logger.Warn("Vacuum cannot read the robot map for the run in progress", zap.Error(err))
		return out
	}
	for _, id := range m.ActiveSegments() {
		out[id] = true
	}
	return out
}

// stallPoll reports whether a poll shows the run making no progress. The rule:
//
//   - error always counts.
//   - idle and paused count, except while the dock washes the mop, and except after a pause the occupancy-routing
//     rules sent: the scheduler is waiting for the way home to clear and still owns that run. A Dreame
//     reports idle, not paused, after a pause, so both count as that pause.
//   - docked counts only when the stall began with an error. A robot that goes back to the dock to recharge
//     keeps the flag "resumable" and may stay docked for hours before it goes on, so a plain docked robot is
//     not stalled. A docked robot that is neither washing nor resumable ends the run by the end rule anyway.
//   - cleaning, returning and moving are progress.
//
// The caller holds tickMu.
func stallPoll(r *run, st *valetudo.State) bool {
	switch st.Status {
	case valetudo.StatusError:
		return true
	case valetudo.StatusIdle, valetudo.StatusPaused:
		if st.DockStatus == valetudo.DockStatusCleaning {
			return false
		}
		return !r.paused
	case valetudo.StatusDocked:
		return r.stallErr // reset together with stallSince
	}
	return false
}

// checkStall ends a run that made no progress for stall_timeout, as error when the robot reported an error in
// that time and as stalled otherwise. The room being cleaned stays unfinished and no trip is learned. It
// reports whether the run ended. The caller holds tickMu.
func (s *Scheduler) checkStall(now time.Time, r *run, st *valetudo.State) bool {
	if !stallPoll(r, st) {
		r.stallSince, r.stallErr = time.Time{}, false
		return false
	}
	if r.stallSince.IsZero() {
		r.stallSince = now
	}
	if st.Status == valetudo.StatusError {
		r.stallErr = true
	}
	d := now.Sub(r.stallSince)
	if d < s.cfg.StallTimeout {
		return false
	}
	outcome, what := outcomeStalled, "made no progress"
	if r.stallErr {
		outcome, what = outcomeError, "in error"
	}
	flag := st.Flag
	if flag == "" {
		flag = "none"
	}
	reason := fmt.Sprintf("robot %s for %s: status %s, flag %s", what, shortDuration(d), st.Status, flag)
	if st.DockStatus != "" {
		reason += ", dock " + st.DockStatus
	}
	s.finish(now, outcome, reason)
	return true
}

// shortDuration prints a duration without trailing zero units, such as 30m or 4h.
func shortDuration(d time.Duration) string {
	out := d.Truncate(time.Second).String()
	if strings.HasSuffix(out, "m0s") {
		out = strings.TrimSuffix(out, "0s")
	}
	if strings.HasSuffix(out, "h0m") {
		out = strings.TrimSuffix(out, "0m")
	}
	return out
}

// observe takes one poll: battery drop goes to the room the robot was in at the previous poll, and room
// changes follow the tour. The caller holds tickMu.
func (s *Scheduler) observe(r *run, now time.Time, st *valetudo.State, room string, posOK bool) {
	// Battery used while the robot makes no progress — at the dock for a mid-job mop wash, a recharge or the
	// final return, or stopped in error, idle or paused — is neither a room's cost nor the trip. It is left
	// out of both, so no sample spans a stall.
	noProgress := st.Status == valetudo.StatusDocked || st.DockStatus == valetudo.DockStatusCleaning ||
		st.Status == valetudo.StatusIdle || st.Status == valetudo.StatusPaused || st.Status == valetudo.StatusError
	if st.HasBattery {
		if r.haveBattery && st.Battery < r.lastBattery && !noProgress {
			drop := float64(r.lastBattery - st.Battery)
			r.totalDrop += drop
			if r.room != "" {
				r.roomDrop[r.room] += drop
			}
		}
		if !r.haveBattery {
			r.startBattery, r.haveBattery = st.Battery, true
		}
		r.lastBattery = st.Battery
	}
	if !posOK {
		r.room = ""
		return
	}
	r.positionSeen = true
	if room != r.room {
		r.room, r.roomSince = room, now
	}
	if room != "" {
		r.lastKnownRoom = room
	}
	// Only a cleaning robot moves through the tour. Time spent docked, returning or paused, such as a mop
	// wash in the middle of a job, does not count as dwelling in a room.
	cleaning := st.Status == valetudo.StatusCleaning && st.Flag != valetudo.FlagResumable
	if !cleaning {
		r.roomSince = now
		r.pendingSince = time.Time{}
	}
	switch {
	case r.pending == "":
	case cleaning && room == r.current:
		// Cleaning in the room being cleaned again: a visit to the next room was only a blip over the
		// boundary. Driving through it, such as on the way to a mop wash or home, is not.
		s.logger.Info("Vacuum next room not confirmed; back in the current room",
			zap.String("pending", r.pending), zap.String("current", r.current))
		r.pending = ""
	case r.pending != r.nextTarget():
		// Defensive: r.pending is cleared whenever r.current changes, so this holds only if the tour's next
		// room changed some other way. A pending room that is no longer next is dropped.
		s.logger.Info("Vacuum pending room is no longer the next room; dropped",
			zap.String("pending", r.pending), zap.String("next", r.nextTarget()),
			zap.String("current", r.current))
		r.pending = ""
	}
	if r.aborted || !cleaning || room == "" || room == r.current || r.inferredSet[room] {
		return
	}
	target := false
	if len(r.targets) > 0 {
		for _, t := range r.targets {
			target = target || t == room
		}
	} else {
		_, target = s.cfg.Rooms[room]
	}
	if !target {
		return
	}
	if !r.visitedSet[room] {
		r.visitedSet[room] = true
		r.visited = append(r.visited, room)
		s.logger.Info("Vacuum visited target room", zap.String("room", room), zap.String("origin", r.origin),
			zap.String("evidence", "cleaning status and mapped position"))
	}
	// The next room of the tour advances inferred progress once the robot has been in it for NextRoomDwell
	// without going back to the current room; blips to a neighbour or to no room do not restart the wait. The
	// first room becomes current at once. Out-of-order targets in a targeted run still use MinDwell for steering
	// and are still confirmable (currentConfirmable = len(r.targets) > 0). Resumed runs without targets use
	// MinDwell too, but their evidence is diagnostic only: currentConfirmable stays false.
	expected := room == r.nextTarget()
	switch {
	case expected && r.current != "":
		switch {
		case r.pending != room:
			s.logger.Info("Vacuum may have entered the next room; waiting to confirm",
				zap.String("room", room), zap.String("current", r.current),
				zap.Duration("next_room_dwell", s.cfg.NextRoomDwell))
			r.pending, r.pendingSince = room, now
		case r.pendingSince.IsZero():
			// Time not cleaning, such as a mop wash, does not count. The wait starts over.
			s.logger.Info("Vacuum cleaning in the next room again after a break; waiting to confirm from now",
				zap.String("room", room), zap.String("current", r.current),
				zap.Duration("next_room_dwell", s.cfg.NextRoomDwell))
			r.pendingSince = now
		}
		if now.Sub(r.pendingSince) < s.cfg.NextRoomDwell {
			return
		}
	case !expected && now.Sub(r.roomSince) < s.cfg.MinDwell:
		return
	}
	if r.current != "" {
		s.markInferred(r.current, r.currentConfirmable, "next target observed after dwell")
	}
	r.current, r.currentConfirmable, r.pending = room, len(r.targets) > 0, ""
	s.logger.Info("Vacuum entered room", zap.String("room", room), zap.String("origin", r.origin))
}

// markInferred records position-based progress without clearing a dirty helper. The helper clears when the run
// ends: see finish.
func (s *Scheduler) markInferred(room string, confirmable bool, evidence string) {
	r := s.run
	if room == "" {
		return
	}
	if confirmable {
		r.confirmableSet[room] = true
	}
	if r.inferredSet[room] {
		return
	}
	r.inferredSet[room] = true
	r.inferred = append(r.inferred, room)
	s.logger.Info("Vacuum room cleaning inferred", zap.String("room", room), zap.String("origin", r.origin),
		zap.String("evidence", evidence), zap.Float64("battery_drop", r.roomDrop[room]))
}

// markDone credits an inferred room when the run ends: taints clear and a cost sample is learned. evidence says
// what the credit rests on.
func (s *Scheduler) markDone(now time.Time, room, evidence string) {
	r := s.run
	if r.doneSet[room] {
		return
	}
	r.doneSet[room] = true
	r.done = append(r.done, room)

	// A full clean clears both taints. A vacuum-only clean clears the vacuum taint.
	var cleared []Treatment
	if rc, ok := s.cfg.Rooms[room]; ok {
		if r.treatment == TreatmentFull {
			cleared = append(cleared, TreatmentFull)
		}
		if (r.treatment == TreatmentFull || r.treatment == TreatmentVacuum) && rc.Vacuum > 0 {
			cleared = append(cleared, TreatmentVacuum)
		}
	}
	names := make([]string, 0, len(cleared))
	for _, t := range cleared {
		s.markCleaned(itemKey{Room: room, Treatment: t}, now)
		names = append(names, string(t))
	}
	if r.treatment == TreatmentVacuum {
		s.dryVacuumed[room] = now
	}
	r.sampled[room] = r.roomDrop[room]
	if len(cleared) > 0 && cleared[0] == r.treatment && r.positionSeen && room != r.partialRoom {
		s.learnItem(itemKey{Room: room, Treatment: r.treatment}, r.roomDrop[room])
	}
	s.logger.Info("Vacuum finished room", zap.String("room", room), zap.String("origin", r.origin),
		zap.Strings("cleared", names), zap.Float64("battery_drop", r.roomDrop[room]),
		zap.String("mode", s.cfg.Mode), zap.String("evidence", evidence))
}

// finish ends the tracked run. A completed run confirms eligible inferred rooms and teaches the trip cost.
//
// Any other outcome credits only the rooms the robot finished and left: rooms whose cleaning was inferred
// because the robot was then seen cleaning in a later target for the dwell time. Each teaches its room cost,
// because the robot spent that room's whole battery drop before it moved on. The room in progress, a pending
// room and the rooms not reached stay dirty, and no trip cost is learned from a run that was cut short.
// reason may be empty.
func (s *Scheduler) finish(now time.Time, outcome, reason string) {
	r := s.run
	if outcome == outcomeCompleted {
		if r.current != "" {
			s.markInferred(r.current, r.currentConfirmable, "segment run completed while room was current")
		}
		// The robot was cleaning in the next room and never went back: the job ended there, so that room was
		// cleaned too, even if the run ended before next_room_dwell passed. A short last room needs this.
		if r.pending != "" {
			s.markInferred(r.pending, true, "segment run completed while room was pending")
		}
		for _, room := range r.inferred {
			if r.confirmableSet[room] {
				s.markDone(now, room, "segment run completed after cleaning inference")
			}
		}
		// A resumed run saw only part of the battery drop, so it teaches no trip cost.
		switch {
		case len(r.targets) > 0 && !r.positionSeen:
			s.finishWithoutPosition()
		case r.positionSeen && len(r.done) > 0 && r.origin == originScheduler && !r.resumed:
			trip := r.totalDrop
			for _, room := range r.done {
				trip -= r.sampled[room]
			}
			if trip >= 0 {
				s.learnTrip(trip)
			}
		}
	} else {
		for _, room := range r.inferred {
			if r.confirmableSet[room] {
				s.markDone(now, room, "robot left the room and cleaned in a later target before the run was interrupted")
			}
		}
	}
	remaining := r.remaining()
	if ((outcome == outcomeError || outcome == outcomeStalled || outcome == outcomeStopped) && len(remaining) > 0) ||
		(outcome == outcomeAborted && len(remaining) > 1) {
		// Reuse StallTimeout as the rotation cooldown: same scale of "robot had trouble" and already tunable.
		// For outcomeAborted the cooldown is not load-bearing (applyRetryGuard only uses retryAfter to gate
		// lone-room deferral; multi-room plans rotate unconditionally), but it is harmless.
		s.retryTarget, s.retryReason, s.retryAfter = remaining[0], reason, now.Add(s.cfg.StallTimeout)
		if outcome == outcomeAborted {
			s.retryReason = r.abortReason
		}
		if s.retryReason == "" {
			s.retryReason = "run ended with outcome " + outcome
		}
		s.logger.Info("Vacuum unfinished target will rotate on the next plan", zap.String("room", s.retryTarget),
			zap.String("reason", s.retryReason), zap.Time("retry_after", s.retryAfter))
	}
	r.current, r.pending = "", ""
	r.endedAt, r.outcome, r.endReason = now, outcome, reason
	s.logger.Info("Vacuum run ended", zap.String("origin", r.origin), zap.String("outcome", outcome),
		zap.String("reason", reason), zap.String("treatment", string(r.treatment)),
		zap.Strings("done", r.done), zap.Strings("unfinished", r.remaining()),
		zap.Float64("battery_drop", r.totalDrop), zap.String("abort_reason", r.abortReason))
	s.lastRun, s.run = r, nil
	why := reason
	if outcome == outcomeAborted {
		why = r.abortReason
	}
	s.noteRunForBackoff(now, r, outcome, why)
	// Always clear occupancyRetry; re-arm it only when this run was itself aborted by an occupancy block.
	// Without this, a resumeRun (process restart mid-run) followed by a non-aborted finish would leave
	// a prior occupancyRetry flag set, incorrectly applying the short stability gate to the next plan.
	s.occupancyRetry = false
	if outcome == outcomeAborted && !r.blockedReturnAt.IsZero() && len(r.remaining()) > 0 {
		s.occupancyRetry = true
		s.retryTrigger, s.retryOutcome, s.retrySkipReason = "occupancy_block_ended_run", "waiting", r.abortReason
	}
	s.lastPlanAt = time.Time{} // plan again right away
}

// finishWithoutPosition records why a completed run cannot confirm any target.
func (s *Scheduler) finishWithoutPosition() {
	r := s.run
	s.logger.Warn("Vacuum run finished without robot position; targets remain uncertain",
		zap.Strings("targets", r.targets), zap.String("evidence", "run outcome without per-room position"))
}

// locate reads the robot's room from the Valetudo map. ok is false when the position cannot be trusted.
func (s *Scheduler) locate() (room string, ok bool) {
	v := s.houseMap.Valetudo
	if v == nil {
		s.warn("position", "house map has no valetudo frame; robot position is not available")
		return "", false
	}
	m, err := s.robot.Map(s.ctx)
	if err != nil {
		s.warn("position", "cannot read the robot map: "+err.Error())
		return "", false
	}
	if problem := s.frameProblem(m); problem != "" {
		s.warn("position", problem)
		return "", false
	}
	px, has := m.RobotPixel()
	if !has {
		s.warn("position", "the robot map has no robot position")
		return "", false
	}
	return s.houseMap.SpaceAt(v.ToFrame(housemap.Point{px[0], px[1]})), true
}

// frameProblem says why the house map's valetudo frame does not fit the robot map, or "". The caller checked
// that the frame exists.
func (s *Scheduler) frameProblem(m *valetudo.Map) string {
	v := s.houseMap.Valetudo
	if math.Abs(m.PixelSize*0.01-v.PixelSizeM) > 1e-9 {
		return fmt.Sprintf("Valetudo pixel size %g cm does not match pixel_size_m %g", m.PixelSize, v.PixelSizeM)
	}
	if dock, has := m.ChargerPixel(); has && len(v.DockM) == 2 {
		at := v.ToFrame(housemap.Point{dock[0], dock[1]})
		if d := housemap.Distance(at, housemap.Point{v.DockM[0], v.DockM[1]}); d > dockDriftM {
			return fmt.Sprintf("the dock moved %.1f m in the house frame; the robot probably made a new map. "+
				"Fit the valetudo frame again", d)
		}
	}
	return ""
}

// logRoomChange logs every room change of a tracked run, with whether the room is on the run's planned way.
// A room that is neither on the way nor a target is off the route. A run without targets has no route. The
// caller holds tickMu.
func (s *Scheduler) logRoomChange(r *run, st *valetudo.State, room string) {
	fields := []zap.Field{zap.String("room", room), zap.String("from", r.room), zap.String("origin", r.origin),
		zap.String("status", st.Status), zap.String("flag", st.Flag)}
	if len(r.targets) == 0 {
		s.logger.Info("Vacuum moved to another room", fields...)
		return
	}
	target := false
	for _, t := range r.targets {
		target = target || t == room
	}
	onRoute := r.route[room]
	fields = append(fields, zap.Bool("on_route", onRoute), zap.Bool("target", target))
	if room != "" && !onRoute && !target {
		s.logger.Warn("Vacuum is off its planned route", fields...)
		return
	}
	s.logger.Info("Vacuum moved to another room", fields...)
}

// ---------------------------------------------------------------------------
// Live occupancy-aware routing
// ---------------------------------------------------------------------------

// checkRouteAvailability re-checks the run against current room access constraints. When the rest of the
// tour becomes unavailable, the robot goes home if its return path is clear, and pauses where it is if not.
// A paused robot goes home once the path clears. The caller holds tickMu.
//
// The way home is checked for as long as the robot is on its way home: after an abort, after a pause, and
// while it returns at the end of the run.
func (s *Scheduler) checkRouteAvailability(st *valetudo.State, room string, posOK bool) {
	r := s.run
	restr := s.restrictions(s.blockedAreas())

	// Where the robot is. Without a trusted position, assume the last room seen, else the dock.
	at := room
	if !posOK || at == "" || !s.graph.Has(at) {
		at = r.lastKnownRoom
	}
	if !s.graph.Has(at) {
		at = s.dockRoom
	}

	now := s.timeProvider.Now()
	if !r.waitSince.IsZero() && s.checkBlockedWait(now, st, restr, at) {
		return
	}

	crossed, ok := LegCrosses(s.graph, at, s.dockRoom, restr.NoEnter)
	clear := ok && crossed == ""

	goingHome := r.aborted || r.paused || st.Status == valetudo.StatusReturning
	if r.homeAttempts > 0 && (st.Status == valetudo.StatusReturning || st.Status == valetudo.StatusDocked) {
		r.homeOutcome = "observed"
	}
	if r.aborted && clear && r.homeOutcome == "acknowledged" && st.Status != valetudo.StatusError &&
		!now.Before(r.homeSentAt.Add(homeObserveAfter)) {
		if r.homeAttempts < homeMaxAttempts {
			s.logger.Warn("Vacuum home command was acknowledged but return was not observed; retrying",
				zap.Int("attempt", r.homeAttempts+1), zap.String("status", st.Status))
			if s.commandHome("return not observed after acknowledged home command") == nil {
				r.homeSent, r.paused = true, false
				if !r.blockedReturnAt.IsZero() {
					r.blockedReturnOutcome = "sent"
				}
			}
			return
		}
		r.homeOutcome = "failed"
		if !r.paused {
			s.logger.Error("Vacuum home command was acknowledged but return was not observed; pausing",
				zap.Int("attempts", r.homeAttempts), zap.String("status", st.Status))
			if s.command(valetudo.ActionPause, "home command acknowledged but return not observed") == nil {
				r.paused = true
			}
		}
		return
	}
	if goingHome && !clear && !r.blockedReturnAt.IsZero() && now.Before(r.blockedReturnAt) {
		r.blockedReturnOutcome = "waiting"
	}
	if goingHome && !clear && !r.blockedReturnAt.IsZero() && !now.Before(r.blockedReturnAt) &&
		r.blockedReturnOutcome != "sent" && st.Status != valetudo.StatusError && s.routeWaitable(st, at) {
		r.blockedReturnOutcome = "failed"
		s.logger.Warn("Vacuum occupancy return bound reached; overriding blocked route",
			zap.String("reason", r.blockedReturnReason), zap.Duration("waited", now.Sub(r.blockedReturnAt.Add(-s.cfg.BlockedReturnAfter))))
		if s.commandHome("occupancy return bound reached: "+r.blockedReturnReason) == nil {
			r.homeSent, r.paused, r.blockedReturnOutcome = true, false, "sent"
		}
		return
	}
	var waiting bool
	if !goingHome {
		reason := s.routeUnavailableReason(st, restr, at)
		if reason == "" {
			return
		}
		r.abortReason = reason
		s.logger.Warn("Vacuum route is no longer available", zap.String("reason", reason), zap.String("robot_room", at),
			zap.Strings("unfinished", r.todo()))
		// An occupied area often clears in seconds. When the way home is blocked too, the robot pauses in place
		// and the run waits for it before it gives up.
		waiting = s.routeWaitable(st, at) && !clear
		r.aborted = !waiting
	}

	switch {
	case clear && (r.paused || (r.aborted && !r.homeSent)) &&
		(r.homeOutcome != "failed" || !r.blockedReturnAt.IsZero()):
		why := r.abortReason
		if r.paused {
			why = "return path is clear again"
		}
		if s.commandHome(why) == nil {
			r.homeSent, r.paused = true, false
			if !r.blockedReturnAt.IsZero() {
				r.blockedReturnOutcome = "sent"
			}
		}
	case !clear && !r.paused && r.blockedReturnOutcome != "sent":
		why := "return path blocked"
		if crossed != "" {
			why += ": " + restr.NoEnter[crossed]
		}
		if s.command(valetudo.ActionPause, why) == nil {
			r.paused, r.homeSent = true, false
			if (waiting || goingHome) && r.blockedReturnAt.IsZero() && s.routeWaitable(st, at) {
				if goingHome {
					r.waitSince = time.Time{}
				} else {
					r.waitSince = now
				}
				r.blockedReturnAt = now.Add(s.cfg.BlockedReturnAfter)
				r.blockedReturnReason = why
				r.blockedReturnOutcome = "waiting"
			}
		}
	}
}

func (s *Scheduler) commandHome(why string) error {
	err := s.command(valetudo.ActionHome, why)
	if err == nil {
		r := s.run
		r.homeSentAt = s.timeProvider.Now()
		r.homeAttempts++
		r.homeOutcome = "acknowledged"
	}
	return err
}

// routeWaitable says whether a route that is unavailable may be waited for. It may when only occupied areas
// make it unavailable, because a person moves on: the same check with no area occupied finds nothing wrong.
// A room within earshot (quiet_for) of an occupied area is kept from cleaning by that area, so it may be
// waited for too. A sleeper's room, a battery at its floor, or a robot in a room it must not enter for
// another reason cannot be waited for.
func (s *Scheduler) routeWaitable(st *valetudo.State, at string) bool {
	free := s.restrictions(nil)
	return s.routeUnavailableReason(st, free, at) == ""
}

// checkBlockedWait handles a robot paused to wait for an occupied area. It resumes the robot when the route is
// available again. When the wait is over, or the route became unavailable for a reason that cannot be waited
// for, it turns the wait into an abort. It returns true when nothing more is to be done on this poll.
func (s *Scheduler) checkBlockedWait(now time.Time, st *valetudo.State, restr Restrictions, at string) bool {
	r := s.run
	reason := s.routeUnavailableReason(st, restr, at)
	switch {
	case reason == "":
		// Start resumes the job the pause left; Valetudo keeps the rooms still to clean.
		if s.command(valetudo.ActionStart, "route is clear again") != nil {
			if now.Sub(r.waitSince) < s.cfg.RouteBlockedWait {
				return true // try again on the next poll, until the wait runs out
			}
			break // start kept failing until the wait ran out: give up the run
		}
		s.logger.Info("Vacuum route is available again; resuming the run", zap.Duration("waited", now.Sub(r.waitSince)),
			zap.Strings("unfinished", r.todo()))
		r.paused, r.waitSince, r.abortReason = false, time.Time{}, ""
		r.blockedReturnOutcome = "cleared"
		return true
	case !s.routeWaitable(st, at):
		r.abortReason = reason
	case now.Sub(r.waitSince) < s.cfg.RouteBlockedWait:
		r.abortReason = reason
		return true
	}
	s.logger.Warn("Vacuum route stayed blocked; giving up the run", zap.String("reason", r.abortReason),
		zap.Duration("waited", now.Sub(r.waitSince)), zap.Strings("unfinished", r.todo()))
	r.aborted, r.waitSince = true, time.Time{}
	return false
}

// routeUnavailableReason says why room access constraints make the rest of the route unavailable, or "". The
// rest of the route is the room in progress, the rooms still to do and the way home. Rooms the robot finished
// and the legs it already drove do not count.
func (s *Scheduler) routeUnavailableReason(st *valetudo.State, restr Restrictions, at string) string {
	if why, bad := restr.NoEnter[at]; bad {
		// The robot is in a room it must not enter, whether its own path planner went off the planned route
		// or someone walked in. It leaves at once.
		return "robot is in " + at + ", which it must not enter (" + why + ")"
	}
	if st.HasBattery && float64(st.Battery) <= s.cfg.Battery.FloorPercent() {
		return fmt.Sprintf("battery %d%% reached the floor %g%%", st.Battery, s.cfg.Battery.FloorPercent())
	}
	prev := at
	for _, room := range s.run.todo() {
		if why, bad := restr.NoClean[room]; bad {
			return "room " + room + ": " + why
		}
		if crossed, ok := LegCrosses(s.graph, prev, room, restr.NoEnter); !ok || crossed != "" {
			return legReason(prev, room, crossed, restr.NoEnter[crossed], ok)
		}
		prev = room
	}
	if crossed, ok := LegCrosses(s.graph, prev, s.dockRoom, restr.NoEnter); !ok || crossed != "" {
		return legReason(prev, s.dockRoom, crossed, restr.NoEnter[crossed], ok)
	}
	return ""
}

// command sends a basic control action. Only an active, writable scheduler sends anything.
func (s *Scheduler) command(action, why string) error {
	if s.cfg.Mode != ModeActive || s.readOnly {
		s.logger.Info("Vacuum would send command", zap.String("action", action), zap.String("why", why),
			zap.String("mode", s.cfg.Mode), zap.Bool("read_only", s.readOnly))
		return nil
	}
	if err := s.withCommandTimeout(func(ctx context.Context) error { return s.robot.Basic(ctx, action) }); err != nil {
		s.logger.Error("Vacuum command failed", zap.String("action", action), zap.Error(err))
		return err
	}
	s.logger.Info("Vacuum command sent", zap.String("action", action), zap.String("why", why))
	return nil
}

// shareRobotArea tells room presence which area the robot is in, so it can tell the robot from a person.
// It shares "" when the robot is docked, cannot be read, or is in a room with no area. It runs in every
// mode: it only informs room presence and acts on nothing. The caller holds tickMu.
func (s *Scheduler) shareRobotArea() {
	if s.occupancy == nil {
		return
	}
	area := ""
	if st := s.robotState; st != nil && s.graph != nil && s.robotErr == "" && s.robotRoom != "" &&
		st.Status != valetudo.StatusDocked {
		area = s.graph.Area(s.robotRoom)
	}
	s.occupancy.SetVacuum(area)
}

// ---------------------------------------------------------------------------
// Shadow state
// ---------------------------------------------------------------------------

func (s *Scheduler) location() *time.Location {
	return time.Local
}

// publish replaces the scheduler's shadow state.
func (s *Scheduler) publish(now time.Time) {
	s.shareRobotArea()
	o := &shadowstate.VacuumSchedulerOutputs{
		Mode:         s.cfg.Mode,
		ReadOnly:     s.readOnly,
		Configured:   s.reason == "",
		Reason:       s.reason,
		DockRoom:     s.dockRoom,
		Items:        []shadowstate.VacuumItem{},
		Warnings:     s.warningList(),
		UpdatedAt:    now,
		RetryTrigger: s.retryTrigger, RetryOutcome: s.retryOutcome, RetryReason: s.retrySkipReason,
		InterruptedRuns: s.interruptedRuns,
	}
	if !s.backoffUntil.IsZero() {
		until := s.backoffUntil
		o.RetryBackoffUntil, o.RetryBackoffReason = &until, s.backoffReason
	}
	if s.reason != "" {
		s.shadow.SetScheduler(o)
		return
	}
	o.Robot = shadowstate.VacuumRobot{Room: s.robotRoom, LastPollAt: s.lastPoll, LastError: s.robotErr}
	if st := s.robotState; st != nil {
		o.Robot.Status, o.Robot.Flag, o.Robot.Battery, o.Robot.HasBattery = st.Status, st.Flag, st.Battery, st.HasBattery
	}
	for _, t := range s.taints {
		item := shadowstate.VacuumItem{
			Room: t.Key.Room, Treatment: string(t.Key.Treatment), Dirty: t.Dirty, Manual: t.Manual,
			IntervalHours: t.Interval.Hours(), Score: math.Round(t.Score*100) / 100,
			Cost: math.Round(t.Cost*10) / 10, Missing: append([]string(nil), t.Missing...),
		}
		if !t.LastCleaned.IsZero() {
			lc := t.LastCleaned
			item.LastCleaned = &lc
		}
		o.Items = append(o.Items, item)
	}
	tripSt, tripOK := s.getState(tripEntity)
	if v, has := s.number(tripEntity, tripSt, tripOK); has {
		o.TripCost = v
	} else {
		o.TripCost = s.cfg.Battery.DefaultTripCost
	}
	if p := s.plan; p != nil {
		vp := &shadowstate.VacuumPlan{
			PlannedAt: s.planAt, Treatment: string(p.Treatment), Rooms: append([]string{}, p.Rooms...),
			Segments: append([]string{}, p.Segments...), Cost: p.Cost, Budget: p.Budget, Reason: p.Reason,
			NoEnter: append([]string{}, p.NoEnter...), NoClean: append([]string{}, p.NoClean...),
			Skipped: []shadowstate.VacuumSkip{},
		}
		for _, sk := range p.Skipped {
			vp.Skipped = append(vp.Skipped, shadowstate.VacuumSkip{Room: sk.Room, Treatment: string(sk.Treatment),
				Reason: sk.Reason})
		}
		if s.pendingKey != "" && s.pendingKey == p.Key() {
			stableFor := s.cfg.StableFor
			if s.occupancyRetry {
				stableFor = s.cfg.OccupancyRetryStableFor
			}
			since, starts := s.pendingSince, s.pendingSince.Add(stableFor)
			vp.PendingSince, vp.StartsAt = &since, &starts
		}
		if s.loggedWould != "" && s.loggedWould == p.Key() {
			at := s.wouldAt
			vp.WouldStartAt = &at
		}
		o.Plan = vp
	}
	o.Run = runView(s.run)
	o.LastRun = runView(s.lastRun)
	o.FenceRestorePending = s.fence.pending
	o.WaterEmpty = s.waterEmpty()
	s.addProximityShadow(now, o)
	s.shadow.SetScheduler(o)
}

func runView(r *run) *shadowstate.VacuumRun {
	if r == nil {
		return nil
	}
	v := &shadowstate.VacuumRun{
		Origin: r.origin, Accounting: r.accounting, Treatment: string(r.treatment),
		Targets: append([]string(nil), r.targets...),
		Visited: append([]string{}, r.visited...), Inferred: append([]string{}, r.inferred...),
		Done: append([]string{}, r.done...), Current: r.current, Pending: r.pending, StartedAt: r.startedAt,
		Outcome:      r.outcome,
		EndReason:    r.endReason,
		StartBattery: r.startBattery, Battery: r.lastBattery, Aborted: r.aborted, AbortReason: r.abortReason,
		Paused: r.paused, PositionAvailable: r.positionSeen,
		HomeCommandAttempts: r.homeAttempts, HomeCommandOutcome: r.homeOutcome,
		QuietTravel: r.fan != nil && !r.fan.gaveUp, FanSpeed: r.fanSpeed,
		FencedDoors: append([]string(nil), r.fenced...),
	}
	if !r.blockedReturnAt.IsZero() {
		at := r.blockedReturnAt
		v.BlockedReturnAt = &at
		v.BlockedReturnReason = r.blockedReturnReason
		v.BlockedReturnOutcome = r.blockedReturnOutcome
	}
	if !r.endedAt.IsZero() && len(r.remaining()) > 0 {
		v.Uncertain = r.remaining()
	}
	if r.pending != "" && !r.pendingSince.IsZero() {
		pendingSince := r.pendingSince
		v.PendingSince = &pendingSince
	}
	if !r.endedAt.IsZero() {
		e := r.endedAt
		v.EndedAt = &e
	}
	return v
}

// ---------------------------------------------------------------------------
// Test hooks
// ---------------------------------------------------------------------------

// SetManualTicksForTest stops Start from launching the loop; the test calls TickForTest instead. Tests only.
func (s *Scheduler) SetManualTicksForTest() {
	s.manualTicks = true
}

// TickForTest runs one tick. woke says an input changed. Tests only.
func (s *Scheduler) TickForTest(woke bool) {
	s.tick(woke)
}
