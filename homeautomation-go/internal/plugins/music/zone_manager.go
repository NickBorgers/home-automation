package music

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"homeautomation/internal/state"

	"go.uber.org/zap"
)

// Zone represents an active music zone with its own Sonos group
type Zone struct {
	Name             string
	MusicType        string
	Priority         int
	LeadSpeaker      string
	Participants     []ParticipantWithVolume
	PlaylistURI      string
	MediaType        string
	VolumeMultiplier float64 // from active PlaybackOption; used when speakers are added dynamically
	StartedAt        time.Time
	PlaybackStatus   ZonePlaybackStatus

	// Playback monitoring (managed by Manager)
	monitorCancel context.CancelFunc
}

// ZonePlaybackStatus says whether a zone's lead speaker is known to be playing.
type ZonePlaybackStatus string

const (
	// ZonePlaybackStarting means the start sequence is running.
	ZonePlaybackStarting ZonePlaybackStatus = "starting"
	// ZonePlaybackPlaying means the lead speaker was given its playlist.
	ZonePlaybackPlaying ZonePlaybackStatus = "playing"
	// ZonePlaybackRetrying means the last start failed and a retry is scheduled.
	ZonePlaybackRetrying ZonePlaybackStatus = "retrying"
)

// ZoneEvaluation captures the result of evaluating a zone's triggers for audit logging
type ZoneEvaluation struct {
	Zone              string               `json:"zone"`
	Matched           bool                 `json:"matched"`
	MatchedVia        string               `json:"matchedVia,omitempty"`        // "triggers", "trigger_group", "musicPlaybackType", "default"
	MatchedGroupIndex int                  `json:"matchedGroupIndex,omitempty"` // Which trigger group matched (1-indexed, 0 = N/A)
	Reason            string               `json:"reason,omitempty"`            // Why it didn't match
	TriggerResults    []TriggerResult      `json:"triggerResults,omitempty"`    // Individual trigger evaluations
	GroupResults      []TriggerGroupResult `json:"groupResults,omitempty"`      // For zones with trigger_groups - all groups evaluated
	FailedConditions  []FailedCondition    `json:"failedConditions,omitempty"`  // Which conditions failed
}

// TriggerResult captures the evaluation of a single trigger condition
type TriggerResult struct {
	Variable      string      `json:"variable"`
	ExpectedValue interface{} `json:"expectedValue"`
	ActualValue   interface{} `json:"actualValue"`
	Matched       bool        `json:"matched"`
}

// FailedCondition records a trigger condition that prevented zone activation
type FailedCondition struct {
	Variable      string      `json:"variable"`
	ExpectedValue interface{} `json:"expectedValue"`
	ActualValue   interface{} `json:"actualValue"`
}

// TriggerGroupResult captures the evaluation of a trigger group
type TriggerGroupResult struct {
	GroupIndex int             `json:"groupIndex"` // 1-indexed
	Matched    bool            `json:"matched"`
	Triggers   []TriggerResult `json:"triggers"`
}

// ZoneResolutionAudit captures a complete zone resolution cycle for audit logging.
// This consolidates state snapshot, zone evaluations, and speaker assignments
// into a single log entry for easier debugging via Loki queries.
type ZoneResolutionAudit struct {
	// CorrelationID links this resolution to the triggering state change event.
	// Format: {timestamp_ms}-{counter} for uniqueness and chronological ordering.
	CorrelationID string `json:"correlationId,omitempty"`

	// Trigger identifies what caused this zone resolution (e.g., "trigger:isWakeSequenceActive")
	Trigger string `json:"trigger"`

	// Timestamp when zone resolution started
	Timestamp time.Time `json:"timestamp"`

	// StateSnapshot captures the values of all zone-relevant variables at evaluation time
	StateSnapshot map[string]interface{} `json:"stateSnapshot"`

	// ZoneEvaluations contains detailed evaluation results for each zone
	ZoneEvaluations []ZoneEvaluation `json:"zoneEvaluations"`

	// SpeakerAssignments maps zone names to their assigned speakers
	ZoneToSpeakers map[string][]string `json:"zoneToSpeakers"`

	// SpeakersToTurnOff lists speakers that will be stopped (were playing but now unassigned)
	SpeakersToTurnOff []string `json:"speakersToTurnOff,omitempty"`

	// ZoneChanges summarizes what zones will start, stop, or update
	ZoneChanges ZoneChangesSummary `json:"zoneChanges"`
}

// ZoneChangesSummary summarizes the zone changes resulting from resolution
type ZoneChangesSummary struct {
	Start    []string            `json:"start,omitempty"`
	Stop     []string            `json:"stop,omitempty"`
	Update   map[string][]string `json:"update,omitempty"`   // zone -> new speakers
	Seamless []string            `json:"seamless,omitempty"` // zones transitioned seamlessly (e.g., "sleep-prep→sleep")
}

// seamlessTransition describes a zone transition where shared speakers can continue
// playing without interruption because both zones use compatible music (same URIs).
type seamlessTransition struct {
	stoppingZone   string   // zone being stopped
	startingZone   string   // zone being started
	sharedSpeakers []string // speakers present in both zones (continue playing)
	removeSpeakers []string // speakers only in stopping zone (need fade-out + unjoin)
	addSpeakers    []string // speakers only in starting zone (need join + fade-in)
}

// defaultDebounceDelay is the default time to wait for additional triggers before
// resolving zones. When multiple state variables change from a single logical event
// (e.g., wake-up sets isAnyoneAsleep, isMasterAsleep, isWakeSequenceActive within ~250ms),
// debouncing coalesces them into a single zone resolution to avoid duplicate Sonos commands.
const defaultDebounceDelay = 500 * time.Millisecond

// ZoneManager coordinates multiple concurrent music zones
type ZoneManager struct {
	mu           sync.RWMutex
	resolutionMu sync.Mutex
	activeZones  map[string]*Zone  // keyed by zone name
	speakerZone  map[string]string // speaker -> zone name
	heldSpeakers map[string]string // assignments saved for cleanup when the hold ends

	// resolving is set to true during ResolveZones to prevent re-entrant calls.
	// startZone calls setMusicPlaybackType which triggers handleMusicPlaybackTypeChange,
	// which would call ResolveZones again without this guard.
	resolving bool

	// Debounce fields: coalesce rapid trigger changes into a single zone resolution.
	// Protected by debounceMu (separate from mu to avoid holding the main lock during timer operations).
	debounceMu           sync.Mutex
	debounceTimer        *time.Timer
	debouncePending      bool
	debounceCtx          *state.EventContext // latest event context (most recent trigger wins)
	debounceTriggers     []string            // accumulated trigger names
	debounceDelay        time.Duration       // configurable for tests; defaults to defaultDebounceDelay
	debounceDoneCallback func()              // optional callback invoked after debounce fires (for testing)

	manager *Manager
	config  *MusicConfig
	logger  *zap.Logger
}

// NewZoneManager creates a new ZoneManager.
// The debounce delay defaults to 0 (immediate resolution). Call SetDebounceDelay
// to enable debouncing in production. Manager.Start() sets the production default.
func NewZoneManager(manager *Manager, config *MusicConfig, logger *zap.Logger) *ZoneManager {
	return &ZoneManager{
		activeZones:   make(map[string]*Zone),
		speakerZone:   make(map[string]string),
		debounceDelay: 0, // 0 = immediate; production default set by Manager.Start()
		manager:       manager,
		config:        config,
		logger:        logger.Named("zone_manager"),
	}
}

// SetDebounceDelay overrides the debounce delay for testing.
func (zm *ZoneManager) SetDebounceDelay(d time.Duration) {
	zm.debounceMu.Lock()
	defer zm.debounceMu.Unlock()
	zm.debounceDelay = d
}

// SetDebounceDoneCallback sets a callback invoked after each debounce fires.
// This allows tests to wait deterministically for debounce completion
// instead of using time.Sleep with arbitrary delays.
func (zm *ZoneManager) SetDebounceDoneCallback(fn func()) {
	zm.debounceMu.Lock()
	defer zm.debounceMu.Unlock()
	zm.debounceDoneCallback = fn
}

// ScheduleResolve schedules a debounced zone resolution. When multiple triggers arrive
// within the debounce window (default 500ms), they are coalesced into a single
// ResolveZonesWithContext call. This prevents duplicate Sonos commands when several
// state variables change from one logical event (e.g., wake-up sequence).
//
// If debounceDelay is 0, resolution fires immediately (useful for tests).
func (zm *ZoneManager) ScheduleResolve(ctx *state.EventContext, trigger string) {
	zm.debounceMu.Lock()

	// Accumulate trigger names and keep the latest event context
	zm.debounceTriggers = append(zm.debounceTriggers, trigger)
	zm.debounceCtx = ctx

	// When delay is 0, resolve synchronously (for tests that expect immediate results)
	if zm.debounceDelay == 0 {
		zm.debounceMu.Unlock()
		zm.fireDebounce()
		return
	}

	if zm.debouncePending {
		// Timer already running — reset it to extend the window
		zm.debounceTimer.Reset(zm.debounceDelay)
		zm.logger.Debug("Debounce: coalescing trigger",
			zap.String("trigger", trigger),
			zap.Int("pending_count", len(zm.debounceTriggers)))
		zm.debounceMu.Unlock()
		return
	}

	// First trigger — start the debounce timer
	zm.debouncePending = true
	zm.debounceTimer = time.AfterFunc(zm.debounceDelay, zm.fireDebounce)
	zm.debounceMu.Unlock()

	zm.logger.Debug("Debounce: scheduled resolve",
		zap.String("trigger", trigger),
		zap.Duration("delay", zm.debounceDelay))
}

// fireDebounce is called when the debounce timer expires. It runs the coalesced
// zone resolution with the accumulated triggers.
func (zm *ZoneManager) fireDebounce() {
	zm.debounceMu.Lock()
	triggers := zm.debounceTriggers
	ctx := zm.debounceCtx
	zm.debounceTriggers = nil
	zm.debounceCtx = nil
	zm.debouncePending = false
	zm.debounceMu.Unlock()

	// Build a combined trigger string for audit logging
	combinedTrigger := "debounced:" + strings.Join(triggers, "+")

	zm.logger.Info("Debounce: firing coalesced zone resolution",
		zap.String("trigger", combinedTrigger),
		zap.Int("coalesced_count", len(triggers)))

	if err := zm.ResolveZonesWithContext(ctx, combinedTrigger); err != nil {
		zm.logger.Error("Failed to resolve zones after debounced triggers",
			zap.String("trigger", combinedTrigger),
			zap.Error(err))
	}

	// Notify test callback if set
	zm.debounceMu.Lock()
	cb := zm.debounceDoneCallback
	zm.debounceMu.Unlock()
	if cb != nil {
		cb()
	}
}

// IsResolving returns true if zone resolution is currently in progress.
// Used to prevent re-entrant zone resolution from handleMusicPlaybackTypeChange
// when startZone calls setMusicPlaybackType during an active resolution.
func (zm *ZoneManager) IsResolving() bool {
	zm.mu.RLock()
	defer zm.mu.RUnlock()
	return zm.resolving
}

// GetActiveZones returns a copy of all active zones
func (zm *ZoneManager) GetActiveZones() []*Zone {
	zm.mu.RLock()
	defer zm.mu.RUnlock()

	zones := make([]*Zone, 0, len(zm.activeZones))
	for _, zone := range zm.activeZones {
		// Return a copy to avoid external mutations
		zoneCopy := *zone
		zones = append(zones, &zoneCopy)
	}
	return zones
}

// IsBedroomSleepPlaybackActive checks active zone membership while holding the
// zone lock so notification policy cannot observe a partially updated zone.
func (zm *ZoneManager) IsBedroomSleepPlaybackActive() bool {
	zm.mu.RLock()
	defer zm.mu.RUnlock()
	for _, zoneName := range []string{"sleep", "sleep-prep"} {
		zone, active := zm.activeZones[zoneName]
		if !active {
			continue
		}
		for _, participant := range zone.Participants {
			if participant.PlayerName == "Primary Bed" {
				return true
			}
		}
	}
	return false
}

// GetZone returns a zone by name, if it exists
func (zm *ZoneManager) GetZone(name string) (*Zone, bool) {
	zm.mu.RLock()
	defer zm.mu.RUnlock()

	zone, exists := zm.activeZones[name]
	if !exists {
		return nil, false
	}

	// Return a copy
	zoneCopy := *zone
	return &zoneCopy, true
}

// IsZoneActive returns true if the named zone is currently active.
// Used by fadeInSpeaker to check if its zone is still running, instead of
// comparing against the global musicPlaybackType which can only represent
// one zone at a time (fixes multi-zone startup race, issue #772).
func (zm *ZoneManager) IsZoneActive(zoneName string) bool {
	zm.mu.RLock()
	defer zm.mu.RUnlock()
	_, exists := zm.activeZones[zoneName]
	return exists
}

// GetSpeakerZone returns which zone a speaker is assigned to
func (zm *ZoneManager) GetSpeakerZone(speaker string) (string, bool) {
	zm.mu.RLock()
	defer zm.mu.RUnlock()

	zoneName, exists := zm.speakerZone[speaker]
	return zoneName, exists
}

// IsCurrentSpeakerAssignment reports whether this exact zone still owns a speaker.
// Async group work uses it to discard operations planned by an older resolution.
func (zm *ZoneManager) IsCurrentSpeakerAssignment(zone *Zone, speaker string) bool {
	zm.mu.RLock()
	defer zm.mu.RUnlock()
	return zm.activeZones[zone.Name] == zone && zm.speakerZone[speaker] == zone.Name
}

// SpeakerFollowsLead reports whether the speaker's current zone is led by lead.
// A follower join planned when a zone started uses it to drop the join if a later
// resolution moved the speaker to a zone with a different lead.
func (zm *ZoneManager) SpeakerFollowsLead(speaker, lead string) bool {
	zm.mu.RLock()
	defer zm.mu.RUnlock()
	zoneName, ok := zm.speakerZone[speaker]
	if !ok {
		return false
	}
	zone, ok := zm.activeZones[zoneName]
	return ok && zone.LeadSpeaker == lead
}

// StopAllZones stops all active zones
func (zm *ZoneManager) StopAllZones(reason string) {
	// Cancel any pending debounce timer to prevent goroutine leaks
	zm.debounceMu.Lock()
	if zm.debounceTimer != nil {
		zm.debounceTimer.Stop()
	}
	zm.debouncePending = false
	zm.debounceTriggers = nil
	zm.debounceCtx = nil
	zm.debounceMu.Unlock()

	zm.mu.Lock()
	defer zm.mu.Unlock()

	zm.clearActiveZones(reason)
}

// clearActiveZones discards assignments without issuing speaker commands. Call with mu held.
func (zm *ZoneManager) clearActiveZones(reason string) {
	zm.logger.Info("Stopping all zones", zap.String("reason", reason))

	for name, zone := range zm.activeZones {
		zm.logger.Info("Stopping zone",
			zap.String("zone", name),
			zap.String("reason", reason))

		// Cancel playback monitor if running
		if zone.monitorCancel != nil {
			zone.monitorCancel()
		}
	}

	// Clear all state
	zm.activeZones = make(map[string]*Zone)
	zm.speakerZone = make(map[string]string)
}

// evaluateTriggers checks if trigger conditions for a zone are met.
// Supports two modes:
// - Legacy: zone.Triggers (AND logic between all conditions)
// - New: zone.TriggerGroups (OR between groups, AND within each group)
func (zm *ZoneManager) evaluateTriggers(zone ZoneConfig) bool {
	// New: trigger_groups (OR between groups, AND within each)
	if len(zone.TriggerGroups) > 0 {
		for _, group := range zone.TriggerGroups {
			if zm.evaluateTriggerList(group.Triggers) {
				return true // Any group matching activates zone
			}
		}
		return false
	}

	// Legacy: single trigger list (AND logic)
	if len(zone.Triggers) > 0 {
		return zm.evaluateTriggerList(zone.Triggers)
	}

	// No triggers = activated by musicPlaybackType only
	return false
}

// evaluateTriggerList checks if all trigger conditions in a list are met (AND logic)
func (zm *ZoneManager) evaluateTriggerList(triggers []TriggerCondition) bool {
	if len(triggers) == 0 {
		return false
	}

	for _, trigger := range triggers {
		value, err := zm.manager.getStateValue(trigger.Variable)
		if err != nil {
			zm.logger.Debug("Failed to get trigger variable",
				zap.String("variable", trigger.Variable),
				zap.Error(err))
			return false
		}

		if !zm.manager.valuesMatch(value, trigger.Value) {
			return false
		}
	}

	return true
}

// evaluateTriggerListWithDetails returns detailed results for each trigger condition
func (zm *ZoneManager) evaluateTriggerListWithDetails(triggers []TriggerCondition) (bool, []TriggerResult, []FailedCondition) {
	results := make([]TriggerResult, 0, len(triggers))
	failed := make([]FailedCondition, 0)

	if len(triggers) == 0 {
		return false, results, failed
	}

	allMatched := true
	for _, trigger := range triggers {
		value, err := zm.manager.getStateValue(trigger.Variable)
		if err != nil {
			results = append(results, TriggerResult{
				Variable:      trigger.Variable,
				ExpectedValue: trigger.Value,
				ActualValue:   nil,
				Matched:       false,
			})
			failed = append(failed, FailedCondition{
				Variable:      trigger.Variable,
				ExpectedValue: trigger.Value,
				ActualValue:   nil,
			})
			allMatched = false
			continue
		}

		matched := zm.manager.valuesMatch(value, trigger.Value)
		results = append(results, TriggerResult{
			Variable:      trigger.Variable,
			ExpectedValue: trigger.Value,
			ActualValue:   value,
			Matched:       matched,
		})

		if !matched {
			failed = append(failed, FailedCondition{
				Variable:      trigger.Variable,
				ExpectedValue: trigger.Value,
				ActualValue:   value,
			})
			allMatched = false
		}
	}

	return allMatched, results, failed
}

// evaluateTriggersWithDetails performs zone evaluation with detailed results for audit logging
func (zm *ZoneManager) evaluateTriggersWithDetails(zone ZoneConfig) ZoneEvaluation {
	eval := ZoneEvaluation{
		Zone: zone.Name,
	}

	// Check trigger_groups first (OR between groups, AND within each)
	if len(zone.TriggerGroups) > 0 {
		// Evaluate ALL groups to provide complete audit data
		allGroupResults := make([]TriggerGroupResult, 0, len(zone.TriggerGroups))
		matchedGroupIndex := -1

		for i, group := range zone.TriggerGroups {
			matched, triggers, _ := zm.evaluateTriggerListWithDetails(group.Triggers)
			groupResult := TriggerGroupResult{
				GroupIndex: i + 1, // 1-indexed for readability
				Matched:    matched,
				Triggers:   triggers,
			}
			allGroupResults = append(allGroupResults, groupResult)

			// Track first matching group
			if matched && matchedGroupIndex < 0 {
				matchedGroupIndex = i
			}
		}

		// Always populate GroupResults for complete audit trail
		eval.GroupResults = allGroupResults

		if matchedGroupIndex >= 0 {
			eval.Matched = true
			eval.MatchedVia = "trigger_group"
			eval.MatchedGroupIndex = matchedGroupIndex + 1
			// Collect trigger results for the matched group
			eval.TriggerResults = allGroupResults[matchedGroupIndex].Triggers
		} else {
			// No group matched - collect all failed conditions from all groups
			eval.Matched = false
			eval.Reason = "no trigger group conditions met"
			for _, gr := range allGroupResults {
				for _, tr := range gr.Triggers {
					if !tr.Matched {
						eval.FailedConditions = append(eval.FailedConditions, FailedCondition{
							Variable:      tr.Variable,
							ExpectedValue: tr.ExpectedValue,
							ActualValue:   tr.ActualValue,
						})
					}
				}
			}
		}
		return eval
	}

	// Legacy: single trigger list (AND logic)
	if len(zone.Triggers) > 0 {
		matched, triggers, failed := zm.evaluateTriggerListWithDetails(zone.Triggers)
		eval.TriggerResults = triggers
		if matched {
			eval.Matched = true
			eval.MatchedVia = "triggers"
		} else {
			eval.Matched = false
			eval.Reason = "trigger conditions not met"
			eval.FailedConditions = failed
		}
		return eval
	}

	// No triggers = can only be activated by musicPlaybackType
	eval.Matched = false
	eval.Reason = "no triggers defined (musicPlaybackType activation only)"
	return eval
}

// captureStateSnapshot captures the current state of all zone-relevant variables for audit logging
func (zm *ZoneManager) captureStateSnapshot() map[string]interface{} {
	snapshot := make(map[string]interface{})

	// Capture core state variables
	coreVars := []string{
		"dayPhase",
		"isWakeSequenceActive",
		"isMasterAsleep",
		"isAnyoneHome",
		"isAnyoneAsleep",
		"isEveryoneAsleep",
		"musicPlaybackType",
	}

	for _, varName := range coreVars {
		if val, err := zm.manager.getStateValue(varName); err == nil {
			snapshot[varName] = val
		}
	}

	// Also capture any custom trigger variables from zone configs
	for _, zone := range zm.config.GetZones() {
		for _, trigger := range zone.Triggers {
			if _, exists := snapshot[trigger.Variable]; !exists {
				if val, err := zm.manager.getStateValue(trigger.Variable); err == nil {
					snapshot[trigger.Variable] = val
				}
			}
		}
		for _, group := range zone.TriggerGroups {
			for _, trigger := range group.Triggers {
				if _, exists := snapshot[trigger.Variable]; !exists {
					if val, err := zm.manager.getStateValue(trigger.Variable); err == nil {
						snapshot[trigger.Variable] = val
					}
				}
			}
		}
	}

	return snapshot
}

// getActiveZoneConfigs returns zone configs that should currently be active
func (zm *ZoneManager) getActiveZoneConfigs() []ZoneConfig {
	zoneConfigs := zm.config.GetZones()
	activeConfigs := make([]ZoneConfig, 0)

	// Check explicit musicPlaybackType for backward compatibility
	musicPlaybackType, _ := zm.manager.stateManager.GetString("musicPlaybackType")

	for _, zc := range zoneConfigs {
		// Check if zone should be active via triggers
		if zm.evaluateTriggers(zc) {
			activeConfigs = append(activeConfigs, zc)
			continue
		}

		// Check if zone matches explicit musicPlaybackType (backward compat)
		// ONLY for zones WITHOUT triggers - zones WITH triggers must pass their trigger checks
		hasTriggers := len(zc.Triggers) > 0 || len(zc.TriggerGroups) > 0
		if musicPlaybackType != "" && zc.Name == musicPlaybackType && !hasTriggers {
			activeConfigs = append(activeConfigs, zc)
			continue
		}

		// Check if this is the default zone and no other zone is active
		if zc.Default && len(activeConfigs) == 0 {
			activeConfigs = append(activeConfigs, zc)
		}
	}

	// Sort by priority (highest first)
	sort.Slice(activeConfigs, func(i, j int) bool {
		return activeConfigs[i].Priority > activeConfigs[j].Priority
	})

	return activeConfigs
}

// assignSpeakersToZones determines which speakers go to which zones
// Returns: map of zone name -> speaker names, and list of speakers to turn off
func (zm *ZoneManager) assignSpeakersToZones() (map[string][]string, []string) {
	activeZoneConfigs := zm.getActiveZoneConfigs()

	// Track which speakers are assigned
	assigned := make(map[string]string) // speaker -> zone name
	zoneToSpeakers := make(map[string][]string)

	// Process zones in priority order (already sorted)
	for _, zc := range activeZoneConfigs {
		mode, ok := zm.config.Music[zc.Name]
		if !ok {
			zm.logger.Warn("Zone references unknown music mode",
				zap.String("zone", zc.Name))
			continue
		}

		for _, participant := range mode.Participants {
			// Skip if already assigned to higher-priority zone
			if _, taken := assigned[participant.PlayerName]; taken {
				continue
			}

			// Check exclude_if conditions (Phase 1 logic)
			if !zm.manager.shouldIncludeInZone(participant) {
				continue
			}

			assigned[participant.PlayerName] = zc.Name
			zoneToSpeakers[zc.Name] = append(zoneToSpeakers[zc.Name], participant.PlayerName)
		}
	}

	// Find speakers that should be turned off (were playing but now unassigned)
	zm.mu.RLock()
	speakersToTurnOff := make([]string, 0)
	previousAssignments := zm.speakerZone
	if zm.heldSpeakers != nil {
		previousAssignments = zm.heldSpeakers
	}
	for speaker := range previousAssignments {
		if _, stillAssigned := assigned[speaker]; !stillAssigned {
			speakersToTurnOff = append(speakersToTurnOff, speaker)
		}
	}
	zm.mu.RUnlock()

	return zoneToSpeakers, speakersToTurnOff
}

// ResolveZones evaluates zone triggers and updates active zones accordingly.
// This is a convenience wrapper that calls ResolveZonesWithContext with no event context.
func (zm *ZoneManager) ResolveZones(trigger string) error {
	return zm.ResolveZonesWithContext(nil, trigger)
}

// ResolveZonesWithContext evaluates zone triggers and updates active zones accordingly.
// If an EventContext is provided, it will be included in audit logs for cross-plugin correlation.
func (zm *ZoneManager) ResolveZonesWithContext(eventCtx *state.EventContext, trigger string) error {
	// Debounced timers and direct callers can fire at the same time. Serialize the
	// full read/plan/update cycle so each resolution observes the previous result.
	zm.resolutionMu.Lock()
	defer zm.resolutionMu.Unlock()

	// Set resolving flag to prevent re-entrant calls from handleMusicPlaybackTypeChange.
	// startZone → setMusicPlaybackType → handleMusicPlaybackTypeChange → ResolveZones
	// would cause infinite recursion without this guard.
	zm.mu.Lock()
	// This must be true before any startZone call so synchronous state-change
	// handlers cannot re-enter ResolveZones and deadlock on resolutionMu.
	zm.resolving = true
	zm.mu.Unlock()
	defer func() {
		zm.mu.Lock()
		zm.resolving = false
		zm.mu.Unlock()
	}()

	asleep, _ := zm.manager.stateManager.GetBool("isMasterAsleep")
	reset := trigger == "reset"
	if trigger == "startup" && !asleep && zm.manager.storedHoldApplies() {
		if assignments := zm.manager.storedHoldAssignments(); assignments != nil {
			zm.enterMusicHold(assignments, "Restored after a restart", trigger, false)
			return nil
		}
		zm.logger.Warn("Not restoring the stored music hold without a valid speaker scope")
	}
	zm.manager.shadowMu.Lock()
	held := zm.manager.shadowState.Outputs.MusicHold
	if held && (asleep || reset) {
		zm.manager.setMusicHoldLocked(false)
	}
	zm.manager.shadowMu.Unlock()

	if held && !asleep && !reset {
		return nil
	}
	// Attempt to store the release before any speaker command. This also retries a failed clear.
	zm.manager.storeMusicHold(false, nil)

	if !asleep && !reset {
		for _, zone := range zm.GetActiveZones() {
			if zone.PlaybackStatus != ZonePlaybackPlaying || zm.manager.isHandsOff(zone.LeadSpeaker) {
				continue
			}
			var playbackState, uri string
			if zm.manager.socoClient != nil {
				var err error
				playbackState, uri, err = zm.manager.readSoCoLeadPlayback(zone.LeadSpeaker)
				if err != nil {
					continue
				}
			} else {
				speaker, err := zm.manager.haClient.GetState(zm.manager.getSpeakerEntityID(zone.LeadSpeaker))
				if err != nil || speaker == nil {
					continue
				}
				playbackState = speaker.State
				uri, _ = stringAttribute(speaker, "media_content_id")
			}
			if playbackState != "playing" || uri == "" ||
				uri == zone.PlaylistURI || isNonMusicURI(uri) {
				continue
			}

			// Sonos reports the current track rather than the playlist URI.
			switch zone.MediaType {
			case "tidal":
				// Every Tidal track has the same URI prefix, so the queue tells the playlists apart.
				if strings.HasPrefix(uri, tidalTrackURIPrefix) && !zm.manager.tidalQueueChanged(zone.LeadSpeaker) {
					continue
				}
			case "music":
				matches, err := zm.manager.m3uContainsTrack(zone.PlaylistURI, uri)
				if matches || err != nil {
					continue
				}
			}

			zm.mu.RLock()
			assignments := zm.speakerZone
			zm.mu.RUnlock()
			zm.enterMusicHold(assignments, "Manual playback detected", trigger, true)
			return nil
		}
	}

	resolutionTime := time.Now()

	// Build base log fields
	logFields := []zap.Field{zap.String("trigger", trigger)}
	if eventCtx != nil {
		logFields = append(logFields, zap.String("correlation_id", eventCtx.CorrelationID))
	}
	zm.logger.Info("Resolving zones", logFields...)

	// Capture state snapshot at evaluation time for audit logging
	stateSnapshot := zm.captureStateSnapshot()

	// Evaluate all zones with detailed results for audit logging
	zoneConfigs := zm.config.GetZones()
	zoneEvaluations := make([]ZoneEvaluation, 0, len(zoneConfigs))
	musicPlaybackType, _ := zm.manager.stateManager.GetString("musicPlaybackType")

	for _, zc := range zoneConfigs {
		eval := zm.evaluateTriggersWithDetails(zc)

		// Check if zone matches via musicPlaybackType (backward compat)
		if !eval.Matched {
			hasTriggers := len(zc.Triggers) > 0 || len(zc.TriggerGroups) > 0
			if musicPlaybackType != "" && zc.Name == musicPlaybackType && !hasTriggers {
				eval.Matched = true
				eval.MatchedVia = "musicPlaybackType"
				eval.Reason = ""
			}
		}

		// Check if zone matches as default
		if !eval.Matched && zc.Default {
			// Default zone logic is more complex - only activates if no other zone is active
			// For now, just note it's a default zone
			eval.Reason = "default zone (activates only if no other zone matches)"
		}

		zoneEvaluations = append(zoneEvaluations, eval)
	}

	zoneToSpeakers, speakersToTurnOff := zm.assignSpeakersToZones()
	// Check the same startup plan that resolution will apply. No speakers have been managed yet.
	if trigger == "startup" && !asleep && zm.manager.startupPlaybackIsManual(zoneToSpeakers) {
		zm.enterMusicHold(nil, "Manual playback detected", trigger, true)
		return nil
	}

	if held {
		zm.mu.Lock()
		zm.heldSpeakers = nil
		zm.mu.Unlock()
		for _, speaker := range speakersToTurnOff {
			zm.manager.fadeOutSingleSpeaker(speaker)
		}
	}

	// Determine what changed while holding the lock
	var zonesToStop []string
	var zonesToStart []string
	zonesToUpdate := make(map[string][]string) // zone -> new speakers

	zm.mu.Lock()
	// Find zones that should stop (no speakers assigned)
	for zoneName := range zm.activeZones {
		if _, stillActive := zoneToSpeakers[zoneName]; !stillActive {
			zonesToStop = append(zonesToStop, zoneName)
		}
	}

	// Find zones that need to start or update
	for zoneName, speakers := range zoneToSpeakers {
		if len(speakers) == 0 {
			continue // Skip zones with no speakers
		}

		if _, exists := zm.activeZones[zoneName]; !exists {
			zonesToStart = append(zonesToStart, zoneName)
		} else {
			// Check if speaker list changed
			currentSpeakers := zm.getZoneSpeakers(zoneName)
			if !stringSlicesEqual(currentSpeakers, speakers) {
				zonesToUpdate[zoneName] = speakers
			}
		}
	}
	zm.mu.Unlock()

	// Check for seamless transitions: pairs of (stopping, starting) zones that share
	// speakers and compatible music. Shared speakers continue playing without interruption.
	seamlessTransitions := zm.findSeamlessTransitions(zonesToStop, zonesToStart, zoneToSpeakers)
	var seamlessLabels []string

	if len(seamlessTransitions) > 0 {
		// Remove seamless pairs from normal stop/start lists
		seamlessStops := make(map[string]bool)
		seamlessStarts := make(map[string]bool)
		for _, st := range seamlessTransitions {
			seamlessStops[st.stoppingZone] = true
			seamlessStarts[st.startingZone] = true
			seamlessLabels = append(seamlessLabels, fmt.Sprintf("%s→%s", st.stoppingZone, st.startingZone))
		}

		filteredStops := make([]string, 0, len(zonesToStop))
		for _, z := range zonesToStop {
			if !seamlessStops[z] {
				filteredStops = append(filteredStops, z)
			}
		}
		zonesToStop = filteredStops

		filteredStarts := make([]string, 0, len(zonesToStart))
		for _, z := range zonesToStart {
			if !seamlessStarts[z] {
				filteredStarts = append(filteredStarts, z)
			}
		}
		zonesToStart = filteredStarts
	}

	// Build and log comprehensive zone resolution audit
	// This consolidates state snapshot, zone evaluations, speaker assignments, and zone changes
	// into a single log entry for easier debugging via Loki queries
	audit := ZoneResolutionAudit{
		Trigger:           trigger,
		Timestamp:         resolutionTime,
		StateSnapshot:     stateSnapshot,
		ZoneEvaluations:   zoneEvaluations,
		ZoneToSpeakers:    zoneToSpeakers,
		SpeakersToTurnOff: speakersToTurnOff,
		ZoneChanges: ZoneChangesSummary{
			Start:    zonesToStart,
			Stop:     zonesToStop,
			Update:   zonesToUpdate,
			Seamless: seamlessLabels,
		},
	}
	if eventCtx != nil {
		audit.CorrelationID = eventCtx.CorrelationID
	}

	// Log comprehensive audit at Debug level for Loki queries
	zm.logger.Debug("Zone resolution audit", zap.Any("audit", audit))

	// Also log zone changes at Info level for operational visibility
	changeLogFields := []zap.Field{
		zap.Strings("stop", zonesToStop),
		zap.Strings("start", zonesToStart),
		zap.Any("update", zonesToUpdate),
		zap.Strings("seamless", seamlessLabels),
	}
	if eventCtx != nil {
		changeLogFields = append(changeLogFields, zap.String("correlation_id", eventCtx.CorrelationID))
	}
	zm.logger.Info("Zone changes", changeLogFields...)

	// Execute seamless transitions first (before normal stops/starts)
	for _, st := range seamlessTransitions {
		if err := zm.executeSeamlessTransition(st, zoneToSpeakers[st.startingZone], trigger); err != nil {
			zm.logger.Error("Failed to execute seamless transition, falling back to normal stop/start",
				zap.String("from", st.stoppingZone),
				zap.String("to", st.startingZone),
				zap.Error(err))
			// Fall back to normal stop/start
			zonesToStop = append(zonesToStop, st.stoppingZone)
			zonesToStart = append(zonesToStart, st.startingZone)
		}
	}

	// Stop zones first (releases speakers)
	for _, zoneName := range zonesToStop {
		if err := zm.stopZone(zoneName, fmt.Sprintf("trigger:%s", trigger)); err != nil {
			zm.logger.Error("Failed to stop zone",
				zap.String("zone", zoneName),
				zap.Error(err))
		}
	}

	// Start new zones
	for _, zoneName := range zonesToStart {
		if err := zm.startZone(zoneName, zoneToSpeakers[zoneName], trigger); err != nil {
			zm.logger.Error("Failed to start zone",
				zap.String("zone", zoneName),
				zap.Error(err))
		}
	}

	// Update existing zones with new speaker assignments
	for zoneName, speakers := range zonesToUpdate {
		if err := zm.updateZoneSpeakers(zoneName, speakers, trigger); err != nil {
			zm.logger.Error("Failed to update zone speakers",
				zap.String("zone", zoneName),
				zap.Error(err))
		}
	}

	// If all zones stopped and no new zones started, clear musicPlaybackType.
	// This handles cases like "no one home" where no zone triggers match,
	// ensuring music actually stops rather than leaving a stale playback type.
	if len(zonesToStop) > 0 && len(zonesToStart) == 0 {
		zm.mu.RLock()
		remainingZones := len(zm.activeZones)
		zm.mu.RUnlock()

		if remainingZones == 0 {
			zm.logger.Info("All zones stopped with none starting, clearing musicPlaybackType",
				zap.String("trigger", trigger))
			if err := zm.manager.setMusicPlaybackType(""); err != nil {
				zm.logger.Warn("Failed to clear musicPlaybackType after all zones stopped",
					zap.Error(err))
			}
			zm.manager.stopPlayback()
		}
	}

	// If zones were stopped but other zones remain active and musicPlaybackType
	// is stale (empty or refers to a stopped zone), update it to the highest-priority
	// remaining zone. This handles the case where musicPlaybackType was cleared
	// (e.g., wakeup → "") but auto-triggered zones (morning) continue playing.
	// Without this, musicPlaybackType would stay "" even though music is still active.
	if len(zonesToStop) > 0 {
		currentType, _ := zm.manager.stateManager.GetString("musicPlaybackType")
		zm.mu.RLock()
		_, stoppedZoneStillTracked := zm.activeZones[currentType]
		remainingCount := len(zm.activeZones)
		// Find highest-priority remaining zone
		var highestPriorityZone string
		var highestPriority int
		for name, zone := range zm.activeZones {
			if zone.Priority > highestPriority {
				highestPriority = zone.Priority
				highestPriorityZone = name
			}
		}
		zm.mu.RUnlock()

		if remainingCount > 0 && (currentType == "" || (!stoppedZoneStillTracked && currentType != highestPriorityZone)) {
			zm.logger.Info("Updating musicPlaybackType to reflect remaining active zone",
				zap.String("old_type", currentType),
				zap.String("new_type", highestPriorityZone),
				zap.String("trigger", trigger))
			if err := zm.manager.setMusicPlaybackType(highestPriorityZone); err != nil {
				zm.logger.Warn("Failed to update musicPlaybackType for remaining zone",
					zap.Error(err))
			}
		}
	}

	return nil
}

// enterMusicHold stops automatic playback so that manual playback continues. It keeps assignments, so
// that the release can turn off speakers that the schedule no longer uses. It stores the hold, so that a
// restart restores it. Call with resolutionMu held.
func (zm *ZoneManager) enterMusicHold(assignments map[string]string, reason, trigger string, persist bool) {
	zm.manager.shadowMu.Lock()
	zm.manager.setMusicHoldLocked(true)
	zm.manager.shadowMu.Unlock()
	if persist {
		zm.manager.storeMusicHold(true, assignments)
	}
	zm.manager.updateShadowState("music_hold", reason, trigger)
	zm.logger.Info("Holding music automation for manual playback",
		zap.String("reason", reason), zap.String("trigger", trigger))
	zm.manager.cancelAllFadeIns()
	zm.manager.cancelPlaybackMonitor()
	// Discard old assignments without fading them. Release must start
	// fresh instead of handing off the manual stream as scheduled music.
	zm.mu.Lock()
	zm.heldSpeakers = assignments
	zm.clearActiveZones("music hold")
	zm.mu.Unlock()
	zm.manager.refreshZoneShadowState()
}

// getZoneSpeakers returns the speaker names for a zone (must hold mu.RLock)
func (zm *ZoneManager) getZoneSpeakers(zoneName string) []string {
	zone, exists := zm.activeZones[zoneName]
	if !exists {
		return nil
	}

	speakers := make([]string, len(zone.Participants))
	for i, p := range zone.Participants {
		speakers[i] = p.PlayerName
	}
	return speakers
}

// stringSlicesEqual checks if two string slices have the same elements (order-independent)
func stringSlicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}

	aMap := make(map[string]bool)
	for _, s := range a {
		aMap[s] = true
	}

	for _, s := range b {
		if !aMap[s] {
			return false
		}
	}

	return true
}

// findSeamlessTransitions identifies pairs of (stopping, starting) zones that can
// transition seamlessly because they share speakers and the currently playing music
// URI exists in the new zone's playback options.
//
// A seamless transition avoids tearing down and rebuilding shared speakers:
// instead of fade-out → unjoin → rejoin → fade-in, shared speakers just get a
// smooth volume adjustment to the new zone's target volume.
func (zm *ZoneManager) findSeamlessTransitions(zonesToStop, zonesToStart []string, zoneToSpeakers map[string][]string) []seamlessTransition {
	var transitions []seamlessTransition

	zm.mu.RLock()
	defer zm.mu.RUnlock()

	for _, stopZoneName := range zonesToStop {
		activeZone, exists := zm.activeZones[stopZoneName]
		if !exists {
			continue
		}
		// A seamless transition keeps the current playback. If the stopping zone
		// failed to start, there is nothing to keep, so do a full start.
		if activeZone.PlaybackStatus == ZonePlaybackRetrying {
			continue
		}

		// Get stopping zone's speaker names
		stoppingSpeakers := make([]string, len(activeZone.Participants))
		for i, p := range activeZone.Participants {
			stoppingSpeakers[i] = p.PlayerName
		}

		for _, startZoneName := range zonesToStart {
			// Check if the currently playing URI exists in the new zone's playback options
			if !zm.hasCompatibleMusic(activeZone, startZoneName) {
				continue
			}

			startingSpeakers := zoneToSpeakers[startZoneName]

			stopSet := make(map[string]bool, len(stoppingSpeakers))
			for _, s := range stoppingSpeakers {
				stopSet[s] = true
			}
			startSet := make(map[string]bool, len(startingSpeakers))
			for _, s := range startingSpeakers {
				startSet[s] = true
			}

			var shared, remove, add []string
			for _, s := range stoppingSpeakers {
				if startSet[s] {
					shared = append(shared, s)
				} else {
					remove = append(remove, s)
				}
			}
			for _, s := range startingSpeakers {
				if !stopSet[s] {
					add = append(add, s)
				}
			}

			if len(shared) > 0 {
				transitions = append(transitions, seamlessTransition{
					stoppingZone:   stopZoneName,
					startingZone:   startZoneName,
					sharedSpeakers: shared,
					removeSpeakers: remove,
					addSpeakers:    add,
				})
			}
		}
	}

	return transitions
}

// hasCompatibleMusic checks if the currently playing URI from an active zone
// exists in the playback options of the target zone. This determines whether
// shared speakers can continue playing without a music restart.
func (zm *ZoneManager) hasCompatibleMusic(activeZone *Zone, targetZoneName string) bool {
	mode, ok := zm.config.Music[targetZoneName]
	if !ok {
		return false
	}

	currentURI := activeZone.PlaylistURI
	if currentURI == "" {
		return false
	}

	for _, option := range mode.PlaybackOptions {
		if option.URI == currentURI {
			return true
		}
	}
	return false
}

// executeSeamlessTransition transfers shared speakers from a stopping zone to a
// starting zone without interrupting playback. Non-shared speakers in the old zone
// are faded out and unjoined. Volume is smoothly adjusted for shared speakers.
func (zm *ZoneManager) executeSeamlessTransition(st seamlessTransition, newSpeakers []string, trigger string) error {
	zm.logger.Info("Executing seamless zone transition",
		zap.String("from", st.stoppingZone),
		zap.String("to", st.startingZone),
		zap.Strings("shared", st.sharedSpeakers),
		zap.Strings("removing", st.removeSpeakers),
		zap.Strings("adding", st.addSpeakers))

	// Get old zone info and validate new zone config BEFORE modifying state
	zm.mu.RLock()
	oldZone, exists := zm.activeZones[st.stoppingZone]
	if !exists {
		zm.mu.RUnlock()
		return fmt.Errorf("stopping zone not found: %s", st.stoppingZone)
	}
	// Copy values we need from old zone before releasing lock
	oldPlaylistURI := oldZone.PlaylistURI
	oldMediaType := oldZone.MediaType
	zm.mu.RUnlock()

	// Build new zone config
	var zoneConfig *ZoneConfig
	for _, zc := range zm.config.GetZones() {
		if zc.Name == st.startingZone {
			zcCopy := zc
			zoneConfig = &zcCopy
			break
		}
	}
	if zoneConfig == nil {
		return fmt.Errorf("zone config not found: %s", st.startingZone)
	}

	mode, ok := zm.config.Music[st.startingZone]
	if !ok {
		return fmt.Errorf("music mode not found: %s", st.startingZone)
	}

	// Find the playback option matching the currently playing URI
	var playbackOption PlaybackOption
	found := false
	for _, opt := range mode.PlaybackOptions {
		if opt.URI == oldPlaylistURI {
			playbackOption = opt
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("compatible playback option not found in zone %s for URI %s", st.startingZone, oldPlaylistURI)
	}

	// Build participant list for the new zone
	speakerSet := make(map[string]bool, len(newSpeakers))
	for _, s := range newSpeakers {
		speakerSet[s] = true
	}

	participants := make([]ParticipantWithVolume, 0, len(newSpeakers))
	for _, p := range mode.Participants {
		if !speakerSet[p.PlayerName] {
			continue
		}
		volume := zm.manager.calculateVolume(p.BaseVolume, playbackOption.VolumeMultiplier)
		participants = append(participants, ParticipantWithVolume{
			PlayerName:    p.PlayerName,
			BaseVolume:    p.BaseVolume,
			Volume:        volume,
			DefaultVolume: volume,
			LeaveMutedIf:  p.LeaveMutedIf,
			ExcludeIf:     p.ExcludeIf,
		})
	}

	if len(participants) == 0 {
		return fmt.Errorf("no participants for zone: %s", st.startingZone)
	}

	leadSpeaker := participants[0].PlayerName

	// Create new zone (reuses the currently playing URI and media type)
	newZone := &Zone{
		Name:             st.startingZone,
		MusicType:        st.startingZone,
		Priority:         zoneConfig.Priority,
		LeadSpeaker:      leadSpeaker,
		Participants:     participants,
		PlaylistURI:      oldPlaylistURI,
		MediaType:        oldMediaType,
		VolumeMultiplier: playbackOption.VolumeMultiplier,
		StartedAt:        time.Now(),
		PlaybackStatus:   ZonePlaybackPlaying, // keeps the stopping zone's playback
	}

	// Now atomically swap zones in tracking
	zm.mu.Lock()
	// Cancel old zone's monitor
	if oldZone.monitorCancel != nil {
		oldZone.monitorCancel()
	}

	// Remove old zone from tracking
	for _, p := range oldZone.Participants {
		delete(zm.speakerZone, p.PlayerName)
	}
	delete(zm.activeZones, st.stoppingZone)

	// Register new zone
	zm.activeZones[st.startingZone] = newZone
	for _, p := range participants {
		zm.speakerZone[p.PlayerName] = st.startingZone
	}
	zm.mu.Unlock()

	// Update musicPlaybackType
	if err := zm.manager.setMusicPlaybackType(zm.playbackTypeForZoneStart(newZone)); err != nil {
		zm.logger.Warn("Failed to update musicPlaybackType for seamless transition",
			zap.String("zone", st.startingZone),
			zap.Error(err))
	}

	// Update currently playing state (same URI, new zone metadata)
	zm.manager.mu.Lock()
	zm.manager.currentlyPlaying = &CurrentlyPlayingMusic{
		Type:         newZone.MusicType,
		URI:          newZone.PlaylistURI,
		MediaType:    newZone.MediaType,
		LeadPlayer:   leadSpeaker,
		Participants: participants,
	}
	zm.manager.mu.Unlock()

	// Handle non-shared speakers: fade out and remove from old group.
	// If the old leader is being removed, ensure it's removed LAST so Sonos
	// can promote a new coordinator from shared speakers before the old
	// coordinator leaves the group.
	if len(st.removeSpeakers) > 0 {
		if leadSpeaker != oldZone.LeadSpeaker {
			reordered := make([]string, 0, len(st.removeSpeakers))
			for _, s := range st.removeSpeakers {
				if s != oldZone.LeadSpeaker {
					reordered = append(reordered, s)
				}
			}
			for _, s := range st.removeSpeakers {
				if s == oldZone.LeadSpeaker {
					reordered = append(reordered, s)
				}
			}
			st.removeSpeakers = reordered
		}
		if leadSpeaker != oldZone.LeadSpeaker {
			// Coordinator removal must finish before playback continuity can be
			// verified. Other seamless removals remain asynchronous.
			zm.manager.removeSpeakersFromZone(oldZone, st.removeSpeakers, trigger)
		} else {
			go zm.manager.removeSpeakersFromZone(oldZone, st.removeSpeakers, trigger)
		}
	}

	// A coordinator handoff can leave the promoted speaker idle even though all
	// unjoin calls succeeded. Confirm continuity and use a targeted play command
	// to preserve the current queue and position whenever recovery is needed.
	verificationAttempts := 0
	if leadSpeaker != oldZone.LeadSpeaker {
		playing, checkErr := zm.manager.isPlaybackActive(leadSpeaker)
		recoveryAttempts := 0
		for (checkErr != nil || !playing) && recoveryAttempts < 2 {
			recoveryAttempts++
			zm.logger.Warn("Playback inactive after seamless coordinator handoff, attempting recovery",
				zap.String("speaker", leadSpeaker),
				zap.Int("attempt", recoveryAttempts),
				zap.Error(checkErr))
			if err := zm.manager.speakerPlay(leadSpeaker); err != nil {
				checkErr = err
				continue
			}
			zm.manager.sleepFunc(playbackRecoveryDelay)
			playing, checkErr = zm.manager.isPlaybackActive(leadSpeaker)
		}
		if checkErr != nil || !playing {
			// Remove the optimistic zone registration so the caller's normal
			// stop/start fallback can rebuild playback and shadow state.
			zm.mu.Lock()
			delete(zm.activeZones, st.startingZone)
			for _, p := range participants {
				delete(zm.speakerZone, p.PlayerName)
			}
			zm.mu.Unlock()
			if checkErr != nil {
				return fmt.Errorf("playback continuity not confirmed after coordinator handoff to %s: %w",
					leadSpeaker, checkErr)
			}
			return fmt.Errorf("playback continuity not confirmed after coordinator handoff to %s", leadSpeaker)
		}

		// 1 initial check + however many recovery plays were needed.
		verificationAttempts = 1 + recoveryAttempts

		zm.manager.moveTidalQueue(oldZone.LeadSpeaker, leadSpeaker)
		zm.logger.Info("Leader changed during seamless transition, re-applying playback modes",
			zap.String("old_leader", oldZone.LeadSpeaker),
			zap.String("new_leader", leadSpeaker))
		if err := zm.manager.speakerSetRepeat(leadSpeaker, "all"); err != nil {
			zm.logger.Warn("Failed to set repeat on new leader",
				zap.String("speaker", leadSpeaker),
				zap.Error(err))
		}
		if oldMediaType == "playlist" || oldMediaType == "tidal" {
			if err := zm.manager.speakerSetShuffle(leadSpeaker, true); err != nil {
				zm.logger.Warn("Failed to set shuffle on new leader",
					zap.String("speaker", leadSpeaker),
					zap.Error(err))
			}
		}
	}

	// Handle shared speakers: smooth volume adjustment to new target
	sharedSet := make(map[string]bool, len(st.sharedSpeakers))
	for _, s := range st.sharedSpeakers {
		sharedSet[s] = true
	}
	go func() {
		for _, p := range participants {
			if !sharedSet[p.PlayerName] {
				continue
			}
			zm.manager.smoothVolumeAdjust(newZone, p.PlayerName, p.Volume)
		}
	}()

	// Handle new speakers (if any): add to the new zone
	if len(st.addSpeakers) > 0 {
		go zm.manager.addSpeakersToZone(newZone, st.addSpeakers, trigger)
	}

	// Publish the new coordinator and participants only after continuity has
	// been confirmed, so shadow state does not claim an idle handoff succeeded.
	zm.manager.recordPlaybackShadowState(
		newZone.MusicType,
		playbackOption,
		participants,
		leadSpeaker,
		trigger,
		nil,
		verificationAttempts,
	)

	zm.logger.Info("Seamless zone transition complete",
		zap.String("from", st.stoppingZone),
		zap.String("to", st.startingZone),
		zap.Int("shared_speakers", len(st.sharedSpeakers)),
		zap.Int("removed_speakers", len(st.removeSpeakers)),
		zap.Int("added_speakers", len(st.addSpeakers)))

	return nil
}

// startZone starts playback for a new zone
func (zm *ZoneManager) startZone(zoneName string, speakers []string, trigger string) error {
	zm.logger.Info("Starting zone",
		zap.String("zone", zoneName),
		zap.Strings("speakers", speakers),
		zap.String("trigger", trigger))

	// Get zone config and music mode
	var zoneConfig *ZoneConfig
	for _, zc := range zm.config.GetZones() {
		if zc.Name == zoneName {
			zcCopy := zc
			zoneConfig = &zcCopy
			break
		}
	}
	if zoneConfig == nil {
		return fmt.Errorf("zone config not found: %s", zoneName)
	}

	mode, ok := zm.config.Music[zoneName]
	if !ok {
		return fmt.Errorf("music mode not found: %s", zoneName)
	}

	// Build participant list with volumes
	participants := make([]ParticipantWithVolume, 0, len(speakers))
	speakerSet := make(map[string]bool)
	for _, s := range speakers {
		speakerSet[s] = true
	}

	// Get next playlist
	playlistIndex := zm.manager.getNextPlaylistIndex(zoneName, len(mode.PlaybackOptions))
	playbackOption := mode.PlaybackOptions[playlistIndex]

	for _, p := range mode.Participants {
		if !speakerSet[p.PlayerName] {
			continue
		}

		volume := zm.manager.calculateVolume(p.BaseVolume, playbackOption.VolumeMultiplier)
		participants = append(participants, ParticipantWithVolume{
			PlayerName:    p.PlayerName,
			BaseVolume:    p.BaseVolume,
			Volume:        volume,
			DefaultVolume: volume,
			LeaveMutedIf:  p.LeaveMutedIf,
			ExcludeIf:     p.ExcludeIf,
		})
	}

	if len(participants) == 0 {
		return fmt.Errorf("no participants for zone: %s", zoneName)
	}

	// Select lead speaker (first participant)
	leadSpeaker := participants[0].PlayerName

	// Create zone struct
	zone := &Zone{
		Name:             zoneName,
		MusicType:        zoneName,
		Priority:         zoneConfig.Priority,
		LeadSpeaker:      leadSpeaker,
		Participants:     participants,
		PlaylistURI:      playbackOption.URI,
		MediaType:        playbackOption.MediaType,
		VolumeMultiplier: playbackOption.VolumeMultiplier,
		StartedAt:        time.Now(),
		PlaybackStatus:   ZonePlaybackStarting,
	}

	// Store zone state
	zm.mu.Lock()
	zm.activeZones[zoneName] = zone
	for _, p := range participants {
		zm.speakerZone[p.PlayerName] = zoneName
	}
	zm.mu.Unlock()

	// Publish the playback context for consumers of the shared helper.
	if err := zm.manager.setMusicPlaybackType(zm.playbackTypeForZoneStart(zone)); err != nil {
		zm.logger.Warn("Failed to update musicPlaybackType for zone",
			zap.String("zone", zoneName),
			zap.Error(err))
		// Continue anyway - playback will still work, just without state sync
	}

	// Delegate actual playback to manager
	if zm.manager.adoptStartupZonePlayback(zone, playbackOption, trigger) {
		zm.setZonePlaybackStatus(zone, ZonePlaybackPlaying)
		return nil
	}

	go zm.runZoneStart(zone, playbackOption, trigger)

	return nil
}

// playbackTypeForZoneStart preserves bedroom sleep as the wake handler's playback context
// when common-area sleep-prep starts alongside it.
func (zm *ZoneManager) playbackTypeForZoneStart(started *Zone) string {
	if started.Name == "sleep-prep" && zm.IsZoneActive("sleep") {
		return "sleep"
	}
	return started.Name
}

// runZoneStart runs the zone's start sequence until it succeeds. After a
// failure it waits and runs the whole sequence again, for as long as this
// zone stays active. Without the retry, one unresponsive lead speaker at
// start time leaves the zone silent until its triggers next change.
func (zm *ZoneManager) runZoneStart(zone *Zone, playbackOption PlaybackOption, trigger string) {
	delays := zm.manager.zoneStartRetryDelays
	if len(delays) == 0 {
		delays = defaultZoneStartRetryDelays
	}

	for attempt := 1; ; attempt++ {
		if !zm.isCurrentZone(zone) {
			return
		}

		err := zm.manager.orchestrateZonePlayback(zone, playbackOption, trigger)
		if err == nil {
			zm.setZonePlaybackStatus(zone, ZonePlaybackPlaying)
			zm.manager.refreshZoneShadowState()
			if attempt > 1 {
				zm.logger.Info("Zone playback started after retry",
					zap.String("zone", zone.Name),
					zap.Int("attempt", attempt))
			}
			return
		}

		delay := delays[min(attempt-1, len(delays)-1)]
		zm.setZonePlaybackStatus(zone, ZonePlaybackRetrying)
		zm.manager.refreshZoneShadowState()
		zm.logger.Error("Failed to orchestrate zone playback, will retry",
			zap.String("zone", zone.Name),
			zap.Int("attempt", attempt),
			zap.Duration("retry_in", delay),
			zap.Error(err))

		select {
		case <-zm.manager.ctx.Done():
			return
		case <-zm.manager.stopped:
			return
		case <-time.After(delay):
		}
		trigger = fmt.Sprintf("retry:%s:%d", zone.Name, attempt+1)
	}
}

// isCurrentZone reports whether zone is still the active zone under its name.
// A stopped or replaced zone must not be started again.
func (zm *ZoneManager) isCurrentZone(zone *Zone) bool {
	zm.mu.RLock()
	defer zm.mu.RUnlock()
	return zm.activeZones[zone.Name] == zone
}

// setZonePlaybackStatus records the zone's playback status under the zone lock,
// because GetActiveZones copies zones while holding it.
func (zm *ZoneManager) setZonePlaybackStatus(zone *Zone, status ZonePlaybackStatus) {
	zm.mu.Lock()
	defer zm.mu.Unlock()
	zone.PlaybackStatus = status
}

// stopZone stops playback for a zone
func (zm *ZoneManager) stopZone(zoneName string, reason string) error {
	zm.mu.Lock()
	zone, exists := zm.activeZones[zoneName]
	if !exists {
		zm.mu.Unlock()
		return nil // Already stopped
	}

	// Cancel monitor
	if zone.monitorCancel != nil {
		zone.monitorCancel()
	}

	// Remove from tracking
	for _, p := range zone.Participants {
		delete(zm.speakerZone, p.PlayerName)
	}
	delete(zm.activeZones, zoneName)
	zm.mu.Unlock()

	zm.logger.Info("Stopped zone",
		zap.String("zone", zoneName),
		zap.String("reason", reason))

	// When stopping the sleep zone during a wake sequence, skip the fast fade-out.
	// The sleephygiene plugin manages a gradual 30+ minute fade-out for bedroom
	// speakers during wake sequences. If we call fadeOutZoneSpeakers here, it
	// immediately sets volume to 0, overriding the slow fade and causing a
	// jarring 2-second volume drop instead of the intended gentle fade.
	//
	// Issue #599 Symptom 1: "Rain sounds faded out in ~2 seconds instead of
	// the intended 10+ minute fade"
	if zoneName == "sleep" {
		isWakeSequenceActive, err := zm.manager.stateManager.GetBool("isWakeSequenceActive")
		if err == nil && isWakeSequenceActive {
			zm.logger.Info("Skipping fast fade-out for sleep zone during wake sequence",
				zap.String("zone", zoneName),
				zap.String("reason", "sleephygiene manages bedroom fade-out"))
			return nil
		}
	}

	// Fade out speakers (delegate to manager)
	go func() {
		if err := zm.manager.fadeOutZoneSpeakers(zone, reason); err != nil {
			zm.logger.Error("Failed to fade out zone speakers",
				zap.String("zone", zoneName),
				zap.Error(err))
		}
	}()

	return nil
}

// updateZoneSpeakers updates the speaker assignment for an active zone
func (zm *ZoneManager) updateZoneSpeakers(zoneName string, newSpeakers []string, trigger string) error {
	zm.mu.Lock()
	zone, exists := zm.activeZones[zoneName]
	if !exists {
		zm.mu.Unlock()
		return fmt.Errorf("zone not found: %s", zoneName)
	}

	// Find speakers to add/remove
	currentSpeakers := make(map[string]bool)
	for _, p := range zone.Participants {
		currentSpeakers[p.PlayerName] = true
	}

	newSpeakerSet := make(map[string]bool)
	for _, s := range newSpeakers {
		newSpeakerSet[s] = true
	}

	speakersToAdd := make([]string, 0)
	speakersToRemove := make([]string, 0)

	for s := range newSpeakerSet {
		if !currentSpeakers[s] {
			speakersToAdd = append(speakersToAdd, s)
		}
	}

	for s := range currentSpeakers {
		if !newSpeakerSet[s] {
			speakersToRemove = append(speakersToRemove, s)
		}
	}

	// Update tracking
	for _, s := range speakersToRemove {
		// A higher-priority zone started earlier in this resolution may already
		// own this speaker. Do not erase that newer assignment while updating
		// the old zone.
		if zm.speakerZone[s] == zoneName {
			delete(zm.speakerZone, s)
		}
	}
	for _, s := range speakersToAdd {
		zm.speakerZone[s] = zoneName
	}

	// Rebuild zone.Participants to reflect the new speaker list.
	// This ensures subsequent concurrent resolutions see accurate data
	// instead of stale participants from zone creation time.
	updatedParticipants := make([]ParticipantWithVolume, 0, len(newSpeakers))
	for _, p := range zone.Participants {
		if newSpeakerSet[p.PlayerName] {
			updatedParticipants = append(updatedParticipants, p)
		}
	}
	// Add new speakers that weren't in the original participant list
	mode, modeOk := zm.config.Music[zoneName]
	if modeOk {
		for _, s := range speakersToAdd {
			for _, p := range mode.Participants {
				if p.PlayerName == s {
					volume := zm.manager.calculateVolume(p.BaseVolume, zone.VolumeMultiplier)
					updatedParticipants = append(updatedParticipants, ParticipantWithVolume{
						PlayerName:    p.PlayerName,
						BaseVolume:    p.BaseVolume,
						Volume:        volume,
						DefaultVolume: volume,
						LeaveMutedIf:  p.LeaveMutedIf,
						ExcludeIf:     p.ExcludeIf,
					})
					break
				}
			}
		}
	}
	zone.Participants = updatedParticipants
	zm.mu.Unlock()

	zm.logger.Info("Updating zone speakers",
		zap.String("zone", zoneName),
		zap.Strings("add", speakersToAdd),
		zap.Strings("remove", speakersToRemove))

	// Delegate speaker changes to manager
	if len(speakersToRemove) > 0 {
		go zm.manager.removeSpeakersFromZone(zone, speakersToRemove, trigger)
	}
	if len(speakersToAdd) > 0 {
		go zm.manager.addSpeakersToZone(zone, speakersToAdd, trigger)
	}

	return nil
}
