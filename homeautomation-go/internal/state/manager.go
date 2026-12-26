package state

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"

	"homeautomation/internal/ha"

	"go.uber.org/zap"
)

// ErrReadOnlyMode is returned when attempting to modify state in read-only mode
var ErrReadOnlyMode = errors.New("state manager is in read-only mode")

// StateChangeHandler is called when a state variable changes
type StateChangeHandler func(key string, oldValue, newValue interface{})

// StateChangeHandlerWithContext is called when a state variable changes,
// with an event context for cross-plugin correlation tracking.
type StateChangeHandlerWithContext func(ctx *EventContext, key string, oldValue, newValue interface{})

// Subscription represents an active state change subscription
type Subscription interface {
	Unsubscribe()
}

type subscription struct {
	key     string
	id      uint64
	manager *Manager
}

func (s *subscription) Unsubscribe() {
	s.manager.unsubscribe(s.key, s.id)
}

// Manager manages state synchronization with Home Assistant
type Manager struct {
	client             ha.HAClient
	logger             *zap.Logger
	cache              map[string]interface{}
	cacheMu            sync.RWMutex
	variables          map[string]StateVariable
	entityToKey        map[string]string
	effectiveEntityIDs map[string]string
	effectiveEntityMu  sync.RWMutex
	subscribers        map[string]map[uint64]StateChangeHandler
	// subscribersWithContext holds handlers that receive event correlation context
	subscribersWithContext map[string]map[uint64]StateChangeHandlerWithContext
	subsMu                 sync.RWMutex
	haSubs                 map[string]ha.Subscription
	haSubsMu               sync.Mutex
	nextSubID              uint64
	readOnly               bool

	// pendingWrites tracks values that the app has written to HA but whose
	// echo-back confirmation hasn't arrived yet. When HA echoes back a state
	// change that matches a pending write, it's recognized as our own write
	// and suppressed to avoid phantom transitions that re-trigger handlers.
	// Protected by cacheMu.
	pendingWrites map[string]interface{}

	// syncedValues holds each variable's value as read from Home Assistant by the
	// last SyncFromHA, before any plugin wrote to it. Protected by cacheMu.
	// The map is overwritten (not merged) on each reconnect resync, so callers
	// should not treat it as "initial startup value" after a reconnect has occurred.
	syncedValues map[string]interface{}

	// wakeSequenceLatch is internal state for computed isAnyoneHomeAndAwake.
	// When the wake sequence activates (isWakeSequenceActive false->true),
	// this latch is set to keep isAnyoneHomeAndAwake=true even if someone
	// is still asleep. The latch clears when isAnyoneAsleep becomes false.
	// Protected by cacheMu for simplicity (accessed during recomputation).
	// DEPRECATED: This field is kept for backward compatibility but will be
	// removed once all computed state logic moves to the ComputedStateRegistry.
	wakeSequenceLatch bool

	// ComputedStateRegistry manages all computed state providers.
	// This is the new unified system for computed state management.
	// Access via GetComputedStateRegistry().
	computedRegistry *ComputedStateRegistry

	// WakeSequenceLatch manages the wake sequence latch for isAnyoneHomeAndAwake.
	// Access via GetWakeSequenceLatch().
	wakeLatch *WakeSequenceLatch
}

// NewManager creates a new state manager
func NewManager(client ha.HAClient, logger *zap.Logger, readOnly bool) *Manager {
	variables := make(map[string]StateVariable)
	entityToKey := make(map[string]string)
	effectiveEntityIDs := make(map[string]string)

	for _, v := range AllVariables {
		variables[v.Key] = v
		if v.EntityID != "" {
			entityToKey[v.EntityID] = v.Key
			effectiveEntityIDs[v.Key] = v.EntityID
			if fallback, ok := EntityFallback(v.EntityID); ok && fallback != "" {
				entityToKey[fallback] = v.Key
			}
		}
	}

	return &Manager{
		client:                 client,
		logger:                 logger,
		cache:                  make(map[string]interface{}),
		variables:              variables,
		entityToKey:            entityToKey,
		effectiveEntityIDs:     effectiveEntityIDs,
		subscribers:            make(map[string]map[uint64]StateChangeHandler),
		subscribersWithContext: make(map[string]map[uint64]StateChangeHandlerWithContext),
		haSubs:                 make(map[string]ha.Subscription),
		readOnly:               readOnly,
		pendingWrites:          make(map[string]interface{}),
		syncedValues:           make(map[string]interface{}),
	}
}

func (m *Manager) canonicalKey(key string) string {
	return CanonicalKey(key)
}

func (m *Manager) canonicalVariable(key string) (StateVariable, string, bool) {
	canonicalKey := m.canonicalKey(key)
	variable, ok := m.variables[canonicalKey]
	return variable, canonicalKey, ok
}

func (m *Manager) effectiveEntityID(variable StateVariable) string {
	if variable.EntityID == "" {
		return ""
	}

	m.effectiveEntityMu.RLock()
	entityID, ok := m.effectiveEntityIDs[variable.Key]
	m.effectiveEntityMu.RUnlock()
	if ok && entityID != "" {
		return entityID
	}

	return variable.EntityID
}

func (m *Manager) setEffectiveEntityID(key, entityID string) {
	if entityID == "" {
		return
	}

	m.effectiveEntityMu.Lock()
	m.effectiveEntityIDs[key] = entityID
	m.effectiveEntityMu.Unlock()
	m.entityToKey[entityID] = key
}

// SyncFromHA reads all state variables from Home Assistant
func (m *Manager) SyncFromHA() error {
	m.logger.Info("Syncing state from Home Assistant...")

	// Preserve pending values for comparison before clearing them. A failed
	// setter can roll the cache back while this sync is reading HA, but the
	// pending value still represents the logical pre-sync cache state.
	m.cacheMu.Lock()
	pendingWrites := m.pendingWrites // old map isolated by next line; no defensive clone needed
	m.pendingWrites = make(map[string]interface{})
	m.cacheMu.Unlock()

	states, err := m.client.GetAllStates()
	if err != nil {
		return fmt.Errorf("failed to get states: %w", err)
	}

	// Create a map for quick lookup
	stateMap := make(map[string]*ha.State)
	for _, state := range states {
		stateMap[state.EntityID] = state
	}

	// Sync each variable
	type missedChange struct {
		key      string
		oldValue interface{}
		newValue interface{}
	}
	var missed []missedChange
	syncCount := 0
	localCount := 0
	for _, variable := range AllVariables {
		// Skip local-only variables (not synced with HA)
		if variable.LocalOnly {
			m.cacheMu.Lock()
			if _, exists := m.cache[variable.Key]; !exists {
				m.cache[variable.Key] = variable.Default
				m.logger.Debug("Initialized local-only variable",
					zap.String("key", variable.Key))
			}
			m.cacheMu.Unlock()
			localCount++
			continue
		}

		entityID := variable.EntityID
		state, ok := stateMap[entityID]
		if !ok {
			if fallbackEntityID, hasFallback := EntityFallback(variable.EntityID); hasFallback {
				if fallbackState, foundFallback := stateMap[fallbackEntityID]; foundFallback {
					entityID = fallbackEntityID
					state = fallbackState
					ok = true
				}
			}
		}
		if !ok {
			m.logger.Warn("Entity not found in HA, using default",
				zap.String("entity_id", variable.EntityID),
				zap.String("key", variable.Key))
			m.cacheMu.Lock()
			m.cache[variable.Key] = variable.Default
			m.cacheMu.Unlock()
			continue
		}

		// Parse and cache the value
		value, err := m.parseStateValue(state.State, variable.Type)
		if err != nil {
			m.logger.Error("Failed to parse state value",
				zap.String("entity_id", variable.EntityID),
				zap.String("key", variable.Key),
				zap.Error(err))
			m.cacheMu.Lock()
			m.cache[variable.Key] = variable.Default
			m.cacheMu.Unlock()
			continue
		}

		m.cacheMu.Lock()
		oldValue, hadOldValue := m.cache[variable.Key]
		m.cache[variable.Key] = value
		m.syncedValues[variable.Key] = value
		m.cacheMu.Unlock()
		if pendingValue, hadPendingWrite := pendingWrites[variable.Key]; hadPendingWrite {
			oldValue = pendingValue
			hadOldValue = true
		}
		m.setEffectiveEntityID(variable.Key, entityID)
		syncCount++

		// A value that differs from the cache changed while events were not reaching us.
		// The first sync has no earlier value, so it stays silent.
		if hadOldValue && !reflect.DeepEqual(oldValue, value) {
			missed = append(missed, missedChange{key: variable.Key, oldValue: oldValue, newValue: value})
		}

		// Subscribe to state changes
		if err := m.subscribeToEntity(entityID, variable.Key); err != nil {
			m.logger.Warn("Failed to subscribe to entity",
				zap.String("entity_id", entityID),
				zap.Error(err))
		}
	}

	m.logger.Info("State sync complete",
		zap.Int("synced", syncCount),
		zap.Int("local_only", localCount),
		zap.Int("total", len(AllVariables)))

	// Tell subscribers only after the whole cache is current, so handlers read consistent state.
	for _, change := range missed {
		m.logger.Info("State changed while disconnected, notifying subscribers",
			zap.String("key", change.key),
			zap.Any("old", change.oldValue),
			zap.Any("new", change.newValue))
		m.notifySubscribers(change.key, change.oldValue, change.newValue)
	}

	return nil
}

// SyncedString returns a string variable's value as read from Home Assistant by the
// last SyncFromHA. A plugin that starts after another plugin changed the value can
// compare it with the current value to find a change it did not see.
// The second result is false if the variable was not read from Home Assistant.
func (m *Manager) SyncedString(key string) (string, bool) {
	m.cacheMu.RLock()
	value, ok := m.syncedValues[key]
	m.cacheMu.RUnlock()
	if !ok {
		return "", false
	}
	str, ok := value.(string)
	return str, ok
}

// parseStateValue parses a state string into the appropriate type
func (m *Manager) parseStateValue(stateStr string, varType StateType) (interface{}, error) {
	switch varType {
	case TypeBool:
		return stateStr == "on", nil
	case TypeNumber:
		return strconv.ParseFloat(stateStr, 64)
	case TypeString:
		return stateStr, nil
	case TypeJSON:
		var result interface{}
		if err := json.Unmarshal([]byte(stateStr), &result); err != nil {
			// If it's not valid JSON, return empty object
			return map[string]interface{}{}, nil
		}
		return result, nil
	default:
		return nil, fmt.Errorf("unknown type: %s", varType)
	}
}

// hasActiveHASub returns true if there is an active HA subscription for the given entity ID.
// Must be called without holding haSubsMu.
func (m *Manager) hasActiveHASub(entityID string) bool {
	m.haSubsMu.Lock()
	_, exists := m.haSubs[entityID]
	m.haSubsMu.Unlock()
	return exists
}

// subscribeToEntity subscribes to state changes for an entity
func (m *Manager) subscribeToEntity(entityID, key string) error {
	m.haSubsMu.Lock()
	if _, exists := m.haSubs[entityID]; exists {
		m.haSubsMu.Unlock()
		return nil
	}
	m.haSubsMu.Unlock()

	sub, err := m.client.SubscribeStateChanges(entityID, func(entity string, oldState, newState *ha.State) {
		if newState == nil {
			return
		}

		variable, _, ok := m.canonicalVariable(key)
		if !ok {
			return
		}

		// Parse new value
		newValue, err := m.parseStateValue(newState.State, variable.Type)
		if err != nil {
			m.logger.Error("Failed to parse state change",
				zap.String("entity_id", entityID),
				zap.String("key", key),
				zap.Error(err))
			return
		}

		// Update cache and check if value actually changed
		m.cacheMu.Lock()

		// Check for pending write echo-back suppression.
		// If we recently wrote a value to HA, the echo-back should be suppressed
		// to avoid phantom transitions that re-trigger handlers.
		if pendingValue, hasPending := m.pendingWrites[key]; hasPending {
			if reflect.DeepEqual(newValue, pendingValue) {
				// Echo-back matches our pending write - confirmed.
				// Clear the pending flag and return without notifying.
				delete(m.pendingWrites, key)
				m.cacheMu.Unlock()
				m.logger.Debug("Echo-back confirmed pending write",
					zap.String("key", key),
					zap.Any("value", newValue))
				return
			}
			// Echo-back differs from our pending write - this is a stale
			// echo from before our write was processed. Suppress it to
			// prevent the cache from being overwritten with the old value.
			m.cacheMu.Unlock()
			m.logger.Debug("Suppressed stale echo-back",
				zap.String("key", key),
				zap.Any("pending", pendingValue),
				zap.Any("stale_echo", newValue))
			return
		}

		oldValue := m.cache[key]
		if reflect.DeepEqual(oldValue, newValue) {
			// Value hasn't changed, skip notification
			m.cacheMu.Unlock()
			return
		}
		m.cache[key] = newValue
		m.cacheMu.Unlock()

		m.logger.Debug("State changed",
			zap.String("key", key),
			zap.Any("old", oldValue),
			zap.Any("new", newValue))

		// Notify subscribers
		m.notifySubscribers(key, oldValue, newValue)
	})

	if err != nil {
		return err
	}

	m.haSubsMu.Lock()
	m.haSubs[entityID] = sub
	m.haSubsMu.Unlock()
	return nil
}

// notifySubscribers notifies all subscribers of a state change
func (m *Manager) notifySubscribers(key string, oldValue, newValue interface{}) {
	m.subsMu.RLock()

	// Collect regular handlers
	entries := m.subscribers[key]
	ids := make([]uint64, 0, len(entries))
	for id := range entries {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	handlers := make([]StateChangeHandler, 0, len(ids))
	for _, id := range ids {
		handlers = append(handlers, entries[id])
	}

	// Collect context-aware handlers
	ctxEntries := m.subscribersWithContext[key]
	ctxIDs := make([]uint64, 0, len(ctxEntries))
	for id := range ctxEntries {
		ctxIDs = append(ctxIDs, id)
	}
	sort.Slice(ctxIDs, func(i, j int) bool { return ctxIDs[i] < ctxIDs[j] })
	ctxHandlers := make([]StateChangeHandlerWithContext, 0, len(ctxIDs))
	for _, id := range ctxIDs {
		ctxHandlers = append(ctxHandlers, ctxEntries[id])
	}

	m.subsMu.RUnlock()

	// Create event context for correlation tracking
	// Only create if there are context-aware handlers to avoid allocation
	var eventCtx *EventContext
	if len(ctxHandlers) > 0 {
		eventCtx = NewEventContext(key, oldValue, newValue)
		m.logger.Debug("Created event context for state change",
			zap.String("correlation_id", eventCtx.CorrelationID),
			zap.String("key", key))
	}

	// Call regular handlers
	for idx, handler := range handlers {
		func(h StateChangeHandler, ordinal int) {
			defer func() {
				if r := recover(); r != nil {
					m.logger.Warn("State change handler panicked",
						zap.String("key", key),
						zap.Int("handler_index", ordinal),
						zap.Any("panic", r),
						zap.Stack("stack"))
				}
			}()

			h(key, oldValue, newValue)
		}(handler, idx)
	}

	// Call context-aware handlers
	for idx, handler := range ctxHandlers {
		func(h StateChangeHandlerWithContext, ordinal int, ctx *EventContext) {
			defer func() {
				if r := recover(); r != nil {
					m.logger.Warn("State change handler with context panicked",
						zap.String("key", key),
						zap.String("correlation_id", ctx.CorrelationID),
						zap.Int("handler_index", ordinal),
						zap.Any("panic", r),
						zap.Stack("stack"))
				}
			}()

			h(ctx, key, oldValue, newValue)
		}(handler, idx, eventCtx)
	}
}

// WaitForProcessing blocks until all in-flight HA event handler goroutines
// have completed. This ensures that state changes triggered by server.SetState()
// in tests have fully propagated through the WebSocket → HA client → state manager
// → plugin handler chain before test assertions or ClearServiceCalls() are executed.
//
// For state changes made via stateManager.SetBool()/SetString() (which are synchronous),
// this is effectively a no-op but safe to call.
func (m *Manager) WaitForProcessing() {
	if m.client != nil {
		m.client.WaitForHandlers()
	}
}

func (m *Manager) ensureWritable(variable StateVariable) error {
	if variable.ReadOnly {
		return fmt.Errorf("variable %s is read-only", variable.Key)
	}
	// Allow writes to computed outputs even in read-only mode
	// These are values calculated by the Go code that need to be published to HA
	if m.readOnly && !variable.LocalOnly && !variable.ComputedOutput {
		return ErrReadOnlyMode
	}
	return nil
}

// GetBool retrieves a boolean state variable
func (m *Manager) GetBool(key string) (bool, error) {
	variable, key, ok := m.canonicalVariable(key)
	if !ok {
		return false, fmt.Errorf("variable %s not found", key)
	}

	if variable.Type != TypeBool {
		return false, fmt.Errorf("variable %s is not a boolean", key)
	}

	m.cacheMu.RLock()
	value, ok := m.cache[key]
	m.cacheMu.RUnlock()

	if !ok {
		return variable.Default.(bool), nil
	}

	boolValue, ok := value.(bool)
	if !ok {
		return false, fmt.Errorf("cached value for %s is not a boolean", key)
	}

	return boolValue, nil
}

// SetBool sets a boolean state variable
func (m *Manager) SetBool(key string, value bool) error {
	return m.SetBoolContext(context.Background(), key, value)
}

// SetBoolContext sets a boolean state variable with a context for the Home Assistant write.
func (m *Manager) SetBoolContext(ctx context.Context, key string, value bool) error {
	variable, key, ok := m.canonicalVariable(key)
	if !ok {
		return fmt.Errorf("variable %s not found", key)
	}

	if variable.Type != TypeBool {
		return fmt.Errorf("variable %s is not a boolean", key)
	}
	if err := m.ensureWritable(variable); err != nil {
		return err
	}

	// Check if value has actually changed
	m.cacheMu.Lock()
	oldValue, ok := m.cache[key]
	if ok {
		if oldBool, isBool := oldValue.(bool); isBool && oldBool == value {
			// Value hasn't changed, skip update
			m.cacheMu.Unlock()
			return nil
		}
	}

	// Update cache
	m.cache[key] = value

	// Track pending write if there's an active HA subscription that would
	// deliver an echo-back for this entity.
	entityID := m.effectiveEntityID(variable)
	if !variable.LocalOnly && entityID != "" && m.hasActiveHASub(entityID) {
		m.pendingWrites[key] = value
	}
	m.cacheMu.Unlock()

	// Skip HA sync for local-only variables, but still notify subscribers
	if variable.LocalOnly {
		m.notifySubscribers(key, oldValue, value)
		return nil
	}

	// Skip HA sync if no client (e.g., in tests)
	if m.client == nil {
		m.notifySubscribers(key, oldValue, value)
		return nil
	}

	// Sync to HA
	service := "turn_off"
	if value {
		service = "turn_on"
	}
	if err := m.client.CallService(ctx, "input_boolean", service, map[string]interface{}{
		"entity_id": "input_boolean." + extractEntityName(entityID),
	}); err != nil {
		// Rollback cache and pending write on error
		m.cacheMu.Lock()
		m.cache[key] = oldValue
		delete(m.pendingWrites, key)
		m.cacheMu.Unlock()
		return fmt.Errorf("failed to set HA value for %s: %w", entityID, err)
	}

	// Notify subscribers after successful HA sync
	// The HA echo-back will be suppressed by the pending write tracker.
	m.notifySubscribers(key, oldValue, value)

	return nil
}

// ForceNotifyBool re-notifies subscribers of a boolean state variable's current value,
// even if the value hasn't changed. This is useful when external systems (e.g., Hue
// entertainment areas) may have overridden physical state without changing the logical
// state variable, and downstream plugins need to re-apply their actions.
func (m *Manager) ForceNotifyBool(key string) error {
	variable, key, ok := m.canonicalVariable(key)
	if !ok {
		return fmt.Errorf("variable %s not found", key)
	}

	if variable.Type != TypeBool {
		return fmt.Errorf("variable %s is not a boolean", key)
	}

	m.cacheMu.RLock()
	value, ok := m.cache[key]
	m.cacheMu.RUnlock()

	if !ok {
		return fmt.Errorf("variable %s has no cached value", key)
	}

	// Notify subscribers with old=new to trigger re-evaluation
	m.notifySubscribers(key, value, value)
	return nil
}

// GetString retrieves a string state variable
func (m *Manager) GetString(key string) (string, error) {
	variable, key, ok := m.canonicalVariable(key)
	if !ok {
		return "", fmt.Errorf("variable %s not found", key)
	}

	if variable.Type != TypeString {
		return "", fmt.Errorf("variable %s is not a string", key)
	}

	m.cacheMu.RLock()
	value, ok := m.cache[key]
	m.cacheMu.RUnlock()

	if !ok {
		return variable.Default.(string), nil
	}

	strValue, ok := value.(string)
	if !ok {
		return "", fmt.Errorf("cached value for %s is not a string", key)
	}

	return strValue, nil
}

// SetString sets a string state variable
func (m *Manager) SetString(key string, value string) error {
	variable, key, ok := m.canonicalVariable(key)
	if !ok {
		return fmt.Errorf("variable %s not found", key)
	}

	if variable.Type != TypeString {
		return fmt.Errorf("variable %s is not a string", key)
	}
	if err := m.ensureWritable(variable); err != nil {
		return err
	}

	// Check if value has actually changed
	m.cacheMu.Lock()
	oldValue, ok := m.cache[key]
	if ok {
		if oldStr, isStr := oldValue.(string); isStr && oldStr == value {
			// Value hasn't changed, skip update
			m.cacheMu.Unlock()
			return nil
		}
	}

	// Update cache
	m.cache[key] = value

	// Track pending write if there's an active HA subscription
	entityID := m.effectiveEntityID(variable)
	if !variable.LocalOnly && entityID != "" && m.hasActiveHASub(entityID) {
		m.pendingWrites[key] = value
	}
	m.cacheMu.Unlock()

	// Skip HA sync for local-only variables, but still notify subscribers
	if variable.LocalOnly {
		m.notifySubscribers(key, oldValue, value)
		return nil
	}

	// Skip HA sync if no client (e.g., in tests)
	if m.client == nil {
		m.notifySubscribers(key, oldValue, value)
		return nil
	}

	// Sync to HA
	entityName := extractEntityName(entityID)
	if err := m.client.SetInputText(entityName, value); err != nil {
		// Rollback cache and pending write on error
		m.cacheMu.Lock()
		m.cache[key] = oldValue
		delete(m.pendingWrites, key)
		m.cacheMu.Unlock()
		return fmt.Errorf("failed to set HA value for %s: %w", entityID, err)
	}

	// Notify subscribers after successful HA sync
	// The HA echo-back will be suppressed by the pending write tracker.
	m.notifySubscribers(key, oldValue, value)

	return nil
}

// GetNumber retrieves a number state variable
func (m *Manager) GetNumber(key string) (float64, error) {
	variable, key, ok := m.canonicalVariable(key)
	if !ok {
		return 0, fmt.Errorf("variable %s not found", key)
	}

	if variable.Type != TypeNumber {
		return 0, fmt.Errorf("variable %s is not a number", key)
	}

	m.cacheMu.RLock()
	value, ok := m.cache[key]
	m.cacheMu.RUnlock()

	if !ok {
		return variable.Default.(float64), nil
	}

	numValue, ok := value.(float64)
	if !ok {
		return 0, fmt.Errorf("cached value for %s is not a number", key)
	}

	return numValue, nil
}

// SetNumber sets a number state variable
func (m *Manager) SetNumber(key string, value float64) error {
	variable, key, ok := m.canonicalVariable(key)
	if !ok {
		return fmt.Errorf("variable %s not found", key)
	}

	if variable.Type != TypeNumber {
		return fmt.Errorf("variable %s is not a number", key)
	}
	if err := m.ensureWritable(variable); err != nil {
		return err
	}

	// Check if value has actually changed
	m.cacheMu.Lock()
	oldValue, ok := m.cache[key]
	if ok {
		if oldNum, isNum := oldValue.(float64); isNum && oldNum == value {
			// Value hasn't changed, skip update
			m.cacheMu.Unlock()
			return nil
		}
	}

	// Update cache
	m.cache[key] = value

	// Track pending write if there's an active HA subscription
	entityID := m.effectiveEntityID(variable)
	if !variable.LocalOnly && entityID != "" && m.hasActiveHASub(entityID) {
		m.pendingWrites[key] = value
	}
	m.cacheMu.Unlock()

	// Skip HA sync for local-only variables, but still notify subscribers
	if variable.LocalOnly {
		m.notifySubscribers(key, oldValue, value)
		return nil
	}

	// Skip HA sync if no client (e.g., in tests)
	if m.client == nil {
		m.notifySubscribers(key, oldValue, value)
		return nil
	}

	// Sync to HA
	entityName := extractEntityName(entityID)
	if err := m.client.SetInputNumber(entityName, value); err != nil {
		// Rollback cache and pending write on error
		m.cacheMu.Lock()
		m.cache[key] = oldValue
		delete(m.pendingWrites, key)
		m.cacheMu.Unlock()
		return fmt.Errorf("failed to set HA value for %s: %w", entityID, err)
	}

	// Notify subscribers after successful HA sync
	// The HA echo-back will be suppressed by the pending write tracker.
	m.notifySubscribers(key, oldValue, value)

	return nil
}

// GetJSON retrieves a JSON state variable
func (m *Manager) GetJSON(key string, target interface{}) error {
	variable, key, ok := m.canonicalVariable(key)
	if !ok {
		return fmt.Errorf("variable %s not found", key)
	}

	if variable.Type != TypeJSON {
		return fmt.Errorf("variable %s is not JSON", key)
	}

	m.cacheMu.RLock()
	value, ok := m.cache[key]
	m.cacheMu.RUnlock()

	if !ok {
		jsonBytes, err := marshalJSONValue(variable.Default)
		if err != nil {
			return fmt.Errorf("invalid default for %s: %w", key, err)
		}
		return json.Unmarshal(jsonBytes, target)
	}

	// Marshal and unmarshal to convert to target type
	jsonBytes, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("failed to marshal cached value: %w", err)
	}

	return json.Unmarshal(jsonBytes, target)
}

// SetJSON sets a JSON state variable
func (m *Manager) SetJSON(key string, value interface{}) error {
	variable, key, ok := m.canonicalVariable(key)
	if !ok {
		return fmt.Errorf("variable %s not found", key)
	}

	if variable.Type != TypeJSON {
		return fmt.Errorf("variable %s is not JSON", key)
	}
	if err := m.ensureWritable(variable); err != nil {
		return err
	}

	// Check if value has actually changed (using deep equality for JSON)
	m.cacheMu.Lock()
	oldValue, ok := m.cache[key]
	if ok && reflect.DeepEqual(oldValue, value) {
		// Value hasn't changed, skip update
		m.cacheMu.Unlock()
		return nil
	}

	// Update cache
	m.cache[key] = value

	// Track pending write if there's an active HA subscription
	entityID := m.effectiveEntityID(variable)
	if !variable.LocalOnly && entityID != "" && m.hasActiveHASub(entityID) {
		m.pendingWrites[key] = value
	}
	m.cacheMu.Unlock()

	// Skip HA sync for local-only variables, but still notify subscribers
	if variable.LocalOnly {
		m.notifySubscribers(key, oldValue, value)
		return nil
	}

	// Skip HA sync if no client (e.g., in tests)
	if m.client == nil {
		m.notifySubscribers(key, oldValue, value)
		return nil
	}

	// Convert to JSON string for HA
	jsonBytes, err := json.Marshal(value)
	if err != nil {
		// Rollback cache and pending write on error
		m.cacheMu.Lock()
		m.cache[key] = oldValue
		delete(m.pendingWrites, key)
		m.cacheMu.Unlock()
		return fmt.Errorf("failed to marshal JSON: %w", err)
	}

	// Sync to HA
	entityName := extractEntityName(entityID)
	if err := m.client.SetInputText(entityName, string(jsonBytes)); err != nil {
		// Rollback cache and pending write on error
		m.cacheMu.Lock()
		m.cache[key] = oldValue
		delete(m.pendingWrites, key)
		m.cacheMu.Unlock()
		return fmt.Errorf("failed to set HA value for %s: %w", entityID, err)
	}

	// Notify subscribers after successful HA sync
	// The HA echo-back will be suppressed by the pending write tracker.
	m.notifySubscribers(key, oldValue, value)

	return nil
}

// CompareAndSwapBool atomically compares and swaps a boolean value
func (m *Manager) CompareAndSwapBool(key string, old, new bool) (bool, error) {
	variable, key, ok := m.canonicalVariable(key)
	if !ok {
		return false, fmt.Errorf("variable %s not found", key)
	}

	if variable.Type != TypeBool {
		return false, fmt.Errorf("variable %s is not a boolean", key)
	}
	if err := m.ensureWritable(variable); err != nil {
		return false, err
	}

	m.cacheMu.Lock()

	currentValue, ok := m.cache[key]
	if !ok {
		currentValue = variable.Default
	}

	currentBool, ok := currentValue.(bool)
	if !ok {
		m.cacheMu.Unlock()
		return false, fmt.Errorf("cached value for %s is not a boolean", key)
	}

	if currentBool != old {
		m.cacheMu.Unlock()
		return false, nil
	}

	// Update cache (still holding lock)
	m.cache[key] = new

	// Track pending write if there's an active HA subscription
	entityID := m.effectiveEntityID(variable)
	if !variable.LocalOnly && entityID != "" && m.hasActiveHASub(entityID) {
		m.pendingWrites[key] = new
	}

	// Release lock before calling HA client to avoid deadlock
	m.cacheMu.Unlock()

	// Skip HA sync if no client (e.g., in tests)
	if m.client == nil {
		return true, nil
	}

	// Sync to HA
	entityName := extractEntityName(entityID)
	if err := m.client.SetInputBoolean(entityName, new); err != nil {
		// Rollback on error
		m.cacheMu.Lock()
		m.cache[key] = old
		delete(m.pendingWrites, key)
		m.cacheMu.Unlock()
		return false, fmt.Errorf("failed to set HA value for %s: %w", entityID, err)
	}

	return true, nil
}

// Subscribe subscribes to state changes for a variable
func (m *Manager) Subscribe(key string, handler StateChangeHandler) (Subscription, error) {
	variable, canonicalKey, ok := m.canonicalVariable(key)
	if !ok {
		return nil, fmt.Errorf("variable %s not found", key)
	}

	if !variable.LocalOnly {
		if err := m.ensureHASubscription(variable); err != nil {
			return nil, err
		}
	}

	subID := atomic.AddUint64(&m.nextSubID, 1)
	m.subsMu.Lock()
	if _, ok := m.subscribers[canonicalKey]; !ok {
		m.subscribers[canonicalKey] = make(map[uint64]StateChangeHandler)
	}
	m.subscribers[canonicalKey][subID] = handler
	m.subsMu.Unlock()

	return &subscription{
		key:     canonicalKey,
		id:      subID,
		manager: m,
	}, nil
}

// SubscribeWithContext subscribes to state changes with event correlation context.
// The handler receives an EventContext that contains a correlation ID and timestamp,
// allowing cross-plugin event tracking in logs (e.g., Loki queries).
func (m *Manager) SubscribeWithContext(key string, handler StateChangeHandlerWithContext) (Subscription, error) {
	variable, canonicalKey, ok := m.canonicalVariable(key)
	if !ok {
		return nil, fmt.Errorf("variable %s not found", key)
	}

	if !variable.LocalOnly {
		if err := m.ensureHASubscription(variable); err != nil {
			return nil, err
		}
	}

	subID := atomic.AddUint64(&m.nextSubID, 1)
	m.subsMu.Lock()
	if _, ok := m.subscribersWithContext[canonicalKey]; !ok {
		m.subscribersWithContext[canonicalKey] = make(map[uint64]StateChangeHandlerWithContext)
	}
	m.subscribersWithContext[canonicalKey][subID] = handler
	m.subsMu.Unlock()

	return &subscriptionWithContext{
		key:     canonicalKey,
		id:      subID,
		manager: m,
	}, nil
}

// subscriptionWithContext represents a subscription for context-aware handlers
type subscriptionWithContext struct {
	key     string
	id      uint64
	manager *Manager
}

func (s *subscriptionWithContext) Unsubscribe() {
	s.manager.unsubscribeWithContext(s.key, s.id)
}

// unsubscribe removes a specific subscription
func (m *Manager) unsubscribe(key string, id uint64) {
	m.subsMu.Lock()
	handlers, ok := m.subscribers[key]
	if !ok {
		m.subsMu.Unlock()
		return
	}
	delete(handlers, id)
	if len(handlers) == 0 {
		delete(m.subscribers, key)
	}
	empty := len(handlers) == 0
	m.subsMu.Unlock()

	if empty {
		m.teardownHASubscription(key)
	}
}

// unsubscribeWithContext removes a context-aware subscription
func (m *Manager) unsubscribeWithContext(key string, id uint64) {
	m.subsMu.Lock()
	handlers, ok := m.subscribersWithContext[key]
	if !ok {
		m.subsMu.Unlock()
		return
	}
	delete(handlers, id)
	if len(handlers) == 0 {
		delete(m.subscribersWithContext, key)
	}
	// Check if we should teardown HA subscription
	// Only teardown if BOTH regular and context-aware subscribers are empty
	regularEmpty := len(m.subscribers[key]) == 0
	contextEmpty := len(handlers) == 0
	m.subsMu.Unlock()

	if regularEmpty && contextEmpty {
		m.teardownHASubscription(key)
	}
}

func (m *Manager) ensureHASubscription(variable StateVariable) error {
	if variable.EntityID == "" {
		return nil
	}
	entityID := m.effectiveEntityID(variable)
	m.haSubsMu.Lock()
	_, ok := m.haSubs[entityID]
	m.haSubsMu.Unlock()
	if ok {
		return nil
	}
	return m.subscribeToEntity(entityID, variable.Key)
}

func (m *Manager) teardownHASubscription(key string) {
	variable, _, ok := m.canonicalVariable(key)
	if !ok || variable.LocalOnly || variable.EntityID == "" {
		return
	}
	entityID := m.effectiveEntityID(variable)

	m.haSubsMu.Lock()
	sub, ok := m.haSubs[entityID]
	if ok {
		delete(m.haSubs, entityID)
	}
	m.haSubsMu.Unlock()

	if !ok {
		return
	}

	if err := sub.Unsubscribe(); err != nil {
		m.logger.Warn("Failed to unsubscribe from HA entity", zap.String("entity_id", entityID), zap.Error(err))
	}
}

// GetAllValues returns all cached values
func (m *Manager) GetAllValues() map[string]interface{} {
	m.cacheMu.RLock()
	defer m.cacheMu.RUnlock()

	values := make(map[string]interface{})
	for k, v := range m.cache {
		values[k] = v
	}
	return values
}

// extractEntityName extracts the entity name from full entity ID
// e.g., "input_boolean.nick_home" -> "nick_home"
func extractEntityName(entityID string) string {
	for i := len(entityID) - 1; i >= 0; i-- {
		if entityID[i] == '.' {
			return entityID[i+1:]
		}
	}
	return entityID
}

func marshalJSONValue(value interface{}) ([]byte, error) {
	switch v := value.(type) {
	case nil:
		return []byte("null"), nil
	case json.RawMessage:
		return v, nil
	case []byte:
		if !json.Valid(v) {
			return nil, fmt.Errorf("invalid JSON bytes")
		}
		return v, nil
	case string:
		if json.Valid([]byte(v)) {
			return []byte(v), nil
		}
		return json.Marshal(v)
	default:
		return json.Marshal(v)
	}
}

// GetComputedStateRegistry returns the computed state registry.
// The registry is created lazily on first access.
func (m *Manager) GetComputedStateRegistry() *ComputedStateRegistry {
	if m.computedRegistry == nil {
		m.computedRegistry = NewComputedStateRegistry(m, m.logger)
	}
	return m.computedRegistry
}

// GetWakeSequenceLatch returns the wake sequence latch for isAnyoneHomeAndAwake.
// The latch is created lazily on first access.
func (m *Manager) GetWakeSequenceLatch() *WakeSequenceLatch {
	if m.wakeLatch == nil {
		// Create latch with callback that triggers registry recalculation
		m.wakeLatch = NewWakeSequenceLatch(m, m.logger, func() {
			if m.computedRegistry != nil {
				if err := m.computedRegistry.Recalculate("isAnyoneHomeAndAwake"); err != nil {
					m.logger.Error("Failed to recalculate isAnyoneHomeAndAwake after latch change",
						zap.Error(err))
				}
			}
		})
	}
	return m.wakeLatch
}

// StopComputedState stops the computed state registry and wake sequence latch.
// This should be called during application shutdown.
func (m *Manager) StopComputedState() {
	if m.computedRegistry != nil {
		m.computedRegistry.Stop()
	}
	if m.wakeLatch != nil {
		m.wakeLatch.Stop()
	}
}
