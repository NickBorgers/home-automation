// Package testutil provides testing utilities for home automation plugins.
// This package contains a mock Home Assistant WebSocket server and helpers
// for writing integration tests.
package testutil

import (
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

var upgrader = websocket.Upgrader{
	CheckOrigin: func(r *http.Request) bool { return true },
}

// connWrapper wraps a WebSocket connection with its write mutex
type connWrapper struct {
	conn    *websocket.Conn
	writeMu sync.Mutex

	mqttMu   sync.Mutex
	mqttSubs map[string]int // MQTT topic filter -> mqtt/subscribe message ID
}

// MockHAServer simulates a Home Assistant WebSocket server
type MockHAServer struct {
	server       *http.Server
	listener     net.Listener // Listener for dynamic port allocation
	addr         string
	actualAddr   string // The actual address after binding (useful when port is 0)
	states       map[string]*EntityState
	statesMu     sync.RWMutex
	connections  []*connWrapper
	connsMu      sync.Mutex
	eventDelay   time.Duration // Simulates network latency
	token        string
	serviceCalls []ServiceCall // Track all service calls for verification
	callsMu      sync.Mutex    // Protects serviceCalls

	configReloads   []ConfigEntryReload // Track config entry reloads for verification
	configReloadsMu sync.Mutex          // Protects configReloads

	currentUserID string // Returned by auth/current_user: the user that owns the app's token
	userMu        sync.RWMutex

	entityRegistry  json.RawMessage // Returned by config/entity_registry/list; empty list when nil
	deviceRegistry  json.RawMessage // Returned by config/device_registry/list; empty list when nil
	registryMu      sync.RWMutex
	registryFailure bool // Registry list requests fail while true

	responders   map[string]ServiceResponder // "domain.service" -> responder
	holds        map[string]chan struct{}    // "domain.service" -> closed when held calls may be answered
	respondersMu sync.RWMutex                // Protects responders and holds
}

// ServiceResponder answers one call_service request. Return the service's response data, which the server
// sends under "response" when the caller set return_response. Return an error to fail the call, as Home
// Assistant does for an unknown entity.
type ServiceResponder func(call ServiceCall) (interface{}, error)

// ConfigEntryReload records a config_entries/reload request received by the mock.
type ConfigEntryReload struct {
	EntryID string
	Time    time.Time
}

// EntityState represents a Home Assistant entity state
type EntityState struct {
	EntityID    string                 `json:"entity_id"`
	State       string                 `json:"state"`
	Attributes  map[string]interface{} `json:"attributes"`
	LastChanged time.Time              `json:"last_changed"`
	LastUpdated time.Time              `json:"last_updated"`
	Context     *StateContext          `json:"context,omitempty"`
}

// StateContext is Home Assistant's record of what caused a state change.
// UserID is set when a person or a token's user made the change. ParentID is
// set when an automation or script made it. Both are empty for a change the
// device reported by itself (a wall switch, the Hue app).
type StateContext struct {
	ID       string `json:"id"`
	ParentID string `json:"parent_id,omitempty"`
	UserID   string `json:"user_id,omitempty"`
}

// Message represents a WebSocket message
type Message struct {
	ID      int             `json:"id,omitempty"`
	Type    string          `json:"type"`
	Success *bool           `json:"success,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *MessageError   `json:"error,omitempty"`
	Event   *Event          `json:"event,omitempty"`
}

// MessageError is the error of a failed result message.
type MessageError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Event represents a Home Assistant event
type Event struct {
	EventType string          `json:"event_type,omitempty"`
	Data      json.RawMessage `json:"data,omitempty"`
	Origin    string          `json:"origin,omitempty"`
	TimeFired time.Time       `json:"time_fired"`

	// MQTT fields, set only on messages of an mqtt/subscribe subscription.
	Topic   string `json:"topic,omitempty"`
	Payload string `json:"payload,omitempty"`
}

// StateChangedEvent represents a state_changed event
type StateChangedEvent struct {
	EntityID string       `json:"entity_id"`
	NewState *EntityState `json:"new_state"`
	OldState *EntityState `json:"old_state"`
}

// AuthMessage represents authentication request
type AuthMessage struct {
	Type        string `json:"type"`
	AccessToken string `json:"access_token,omitempty"`
}

// CallServiceRequest represents a service call
type CallServiceRequest struct {
	ID          int                    `json:"id"`
	Type        string                 `json:"type"`
	Domain      string                 `json:"domain"`
	Service     string                 `json:"service"`
	ServiceData map[string]interface{} `json:"service_data,omitempty"`
	Target      map[string]interface{} `json:"target,omitempty"`
	// ReturnResponse asks for the service's response data, as for weather.get_forecasts.
	ReturnResponse bool `json:"return_response,omitempty"`
}

// GetStatesRequest represents a get_states request
type GetStatesRequest struct {
	ID   int    `json:"id"`
	Type string `json:"type"`
}

// SubscribeEventsRequest represents a subscribe_events request
type SubscribeEventsRequest struct {
	ID        int    `json:"id"`
	Type      string `json:"type"`
	EventType string `json:"event_type,omitempty"`
}

// NewMockHAServer creates a new mock HA server
func NewMockHAServer(addr, token string) *MockHAServer {
	return &MockHAServer{
		addr:         addr,
		states:       make(map[string]*EntityState),
		connections:  make([]*connWrapper, 0),
		eventDelay:   10 * time.Millisecond, // Simulate network latency
		token:        token,
		serviceCalls: make([]ServiceCall, 0),
	}
}

// Addr returns the actual address the server is listening on.
// This is useful when the server was created with port 0 for dynamic allocation.
func (s *MockHAServer) Addr() string {
	if s.actualAddr != "" {
		return s.actualAddr
	}
	return s.addr
}

// SetEventDelay sets the delay for broadcasting events
func (s *MockHAServer) SetEventDelay(delay time.Duration) {
	s.eventDelay = delay
}

// Start starts the mock server
func (s *MockHAServer) Start() error {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/websocket", s.handleWebSocket)

	// Use net.Listen for proper dynamic port allocation
	listener, err := net.Listen("tcp", s.addr)
	if err != nil {
		return fmt.Errorf("failed to listen on %s: %w", s.addr, err)
	}
	s.listener = listener
	s.actualAddr = listener.Addr().String()

	s.server = &http.Server{
		Handler: mux,
	}

	go func() {
		if err := s.server.Serve(listener); err != http.ErrServerClosed {
			log.Printf("Mock HA server error: %v", err)
		}
	}()

	// Wait for server to start (reduced since we already have a listener)
	time.Sleep(10 * time.Millisecond)
	return nil
}

// Stop stops the mock server
func (s *MockHAServer) Stop() error {
	s.CloseConnections()
	if s.server != nil {
		return s.server.Close()
	}
	return nil
}

// CloseConnections drops active WebSockets while the server continues listening.
func (s *MockHAServer) CloseConnections() {
	s.connsMu.Lock()
	for _, wrapper := range s.connections {
		wrapper.conn.Close()
	}
	s.connections = nil
	s.connsMu.Unlock()
}

// SetState sets a state and broadcasts change event
func (s *MockHAServer) SetState(entityID, state string, attributes map[string]interface{}) {
	s.SetStateWithContext(entityID, state, attributes, nil)
}

// RemoveState deletes an entity and broadcasts a state_changed event with a null
// new_state, as Home Assistant does when an entity is removed.
func (s *MockHAServer) RemoveState(entityID string) {
	s.statesMu.Lock()
	oldState := s.states[entityID]
	delete(s.states, entityID)
	s.statesMu.Unlock()

	if s.eventDelay > 0 {
		time.Sleep(s.eventDelay)
	}
	s.broadcastStateChange(entityID, oldState, nil)
}

// SetCurrentUserID sets the user ID that auth/current_user returns. It stands
// for the Home Assistant user that owns the app's access token.
func (s *MockHAServer) SetCurrentUserID(userID string) {
	s.userMu.Lock()
	defer s.userMu.Unlock()
	s.currentUserID = userID
}

// SetServiceResponder sets how the server answers calls to domain.service. Pass nil to remove it. Calls
// without a responder succeed with no result.
func (s *MockHAServer) SetServiceResponder(domain, service string, responder ServiceResponder) {
	s.respondersMu.Lock()
	defer s.respondersMu.Unlock()
	if s.responders == nil {
		s.responders = make(map[string]ServiceResponder)
	}
	key := domain + "." + service
	if responder == nil {
		delete(s.responders, key)
		return
	}
	s.responders[key] = responder
}

// HoldServiceCalls makes domain.service slow: the server records each call at once but does not answer it
// until release is called. Other messages on the same connection are still answered, as in Home Assistant.
// Calls that arrive after release are answered normally. release may be called more than once.
func (s *MockHAServer) HoldServiceCalls(domain, service string) (release func()) {
	hold := make(chan struct{})
	s.respondersMu.Lock()
	defer s.respondersMu.Unlock()
	if s.holds == nil {
		s.holds = make(map[string]chan struct{})
	}
	s.holds[domain+"."+service] = hold
	var once sync.Once
	return func() { once.Do(func() { close(hold) }) }
}

// SetRegistries sets what the entity and device registry list requests return.
// Each argument is a list of registry entries, in Home Assistant's JSON shape.
// Call it before the plugin under test starts.
func (s *MockHAServer) SetRegistries(entities, devices []map[string]interface{}) {
	e, _ := json.Marshal(entities)
	d, _ := json.Marshal(devices)
	s.registryMu.Lock()
	defer s.registryMu.Unlock()
	s.entityRegistry = e
	s.deviceRegistry = d
}

// SetRegistryFailure makes entity and device registry list requests fail, as during a Home Assistant
// restart, until it is called again with false.
func (s *MockHAServer) SetRegistryFailure(fail bool) {
	s.registryMu.Lock()
	defer s.registryMu.Unlock()
	s.registryFailure = fail
}

// SetStateWithContext sets a state with the given change context and
// broadcasts the change event. A nil context sends no context.
func (s *MockHAServer) SetStateWithContext(entityID, state string, attributes map[string]interface{}, ctx *StateContext) {
	s.SetStateAt(entityID, state, attributes, ctx, time.Now())
}

// SetStateAt broadcasts a state change with the supplied Home Assistant timestamp.
func (s *MockHAServer) SetStateAt(
	entityID, state string, attributes map[string]interface{}, ctx *StateContext, now time.Time,
) {
	s.statesMu.Lock()
	oldState := s.states[entityID]

	newState := &EntityState{
		EntityID:    entityID,
		State:       state,
		Attributes:  attributes,
		LastChanged: now,
		LastUpdated: now,
		Context:     ctx,
	}

	s.states[entityID] = newState
	s.statesMu.Unlock()

	// Broadcast state_changed event with delay
	if s.eventDelay > 0 {
		time.Sleep(s.eventDelay)
	}
	s.broadcastStateChange(entityID, oldState, newState)
}

// GetState retrieves a state
func (s *MockHAServer) GetState(entityID string) *EntityState {
	s.statesMu.RLock()
	defer s.statesMu.RUnlock()
	return s.states[entityID]
}

// InitializeStates sets up initial state for testing
func (s *MockHAServer) InitializeStates() {
	// Boolean states
	boolEntities := []string{
		"nick_home", "caroline_home", "assistant_here",
		"any_owner_home", "anyone_home", "anyone_home_and_awake",
		"master_asleep", "guest_asleep", "anyone_asleep", "everyone_asleep",
		"guest_bedroom_door_open", "have_guests",
		"apple_tv_playing", "tv_playing", "tv_on",
		"fade_out_in_progress", "free_energy_available",
		"expecting_someone", "reset", "lighting_reset", "audio_reset",
		"music_hold",                    // Manual music hold (isMusicHoldActive)
		"wake_sequence_active",          // Added for wake sequence user story tests
		"early_wake_active",             // Common areas awake while a bedroom sleeps
		"front_of_house_person_present", // Person detection at front of house
		"christmas",                     // Christmas mode (isChristmasMode)
		"dark_but_awake",                // Common-area lighting suppression (isDarkButAwake)
		"bright",                        // Bright mode (isBrightMode)
	}

	for _, name := range boolEntities {
		s.SetState(fmt.Sprintf("input_boolean.%s", name), "off", map[string]interface{}{
			"friendly_name": name,
		})
	}

	// A normal house has the grid up. Grid-outage tests turn this off.
	s.SetState("input_boolean.grid_available", "on", map[string]interface{}{"friendly_name": "grid_available"})

	// Number states
	s.SetState("input_number.alarm_time", "0", map[string]interface{}{})
	s.SetState("input_number.remaining_solar_generation", "0", map[string]interface{}{})
	s.SetState("input_number.this_hour_solar_generation", "0", map[string]interface{}{})

	// Text states
	s.SetState("input_text.day_phase", "morning", map[string]interface{}{})
	s.SetState("input_text.sun_event", "sunrise", map[string]interface{}{})
	s.SetState("input_text.music_playback_type", "", map[string]interface{}{})
	s.SetState("input_text.currently_playing_music_uri", "", map[string]interface{}{})
	s.SetState("input_text.music_playlist_rotation", "{}", map[string]interface{}{})
	s.SetState("input_text.battery_energy_level", "green", map[string]interface{}{})
	s.SetState("input_text.current_energy_level", "green", map[string]interface{}{})
	s.SetState("input_text.solar_production_energy_level", "white", map[string]interface{}{})
}

// handleWebSocket handles WebSocket connections
func (s *MockHAServer) handleWebSocket(w http.ResponseWriter, r *http.Request) {
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("Failed to upgrade connection: %v", err)
		return
	}

	wrapper := &connWrapper{conn: conn}

	s.connsMu.Lock()
	s.connections = append(s.connections, wrapper)
	s.connsMu.Unlock()

	defer func() {
		s.connsMu.Lock()
		for i, w := range s.connections {
			if w.conn == conn {
				s.connections = append(s.connections[:i], s.connections[i+1:]...)
				break
			}
		}
		s.connsMu.Unlock()
		conn.Close()
	}()

	// Send auth_required
	wrapper.writeMu.Lock()
	conn.WriteJSON(Message{Type: "auth_required"})
	wrapper.writeMu.Unlock()

	// Receive auth
	var authMsg AuthMessage
	if err := conn.ReadJSON(&authMsg); err != nil {
		log.Printf("Failed to read auth: %v", err)
		return
	}

	// Validate token
	if authMsg.AccessToken != s.token {
		wrapper.writeMu.Lock()
		conn.WriteJSON(Message{Type: "auth_invalid"})
		wrapper.writeMu.Unlock()
		return
	}

	// Send auth_ok
	wrapper.writeMu.Lock()
	conn.WriteJSON(Message{Type: "auth_ok"})
	wrapper.writeMu.Unlock()

	// Handle messages
	for {
		var msg json.RawMessage
		if err := conn.ReadJSON(&msg); err != nil {
			log.Printf("Connection closed: %v", err)
			return
		}

		// Parse message type
		var baseMsg struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(msg, &baseMsg); err != nil {
			continue
		}

		switch baseMsg.Type {
		case "subscribe_events":
			s.handleSubscribeEvents(wrapper, msg)
		case "mqtt/subscribe":
			s.handleMQTTSubscribe(wrapper, msg)
		case "get_states":
			s.handleGetStates(wrapper, msg)
		case "call_service":
			s.handleCallService(wrapper, msg)
		case "ping":
			s.handlePing(wrapper, msg)
		case "config/entity_registry/list":
			s.handleRegistryList(wrapper, msg, false)
		case "config/device_registry/list":
			s.handleRegistryList(wrapper, msg, true)
		case "config_entries/reload":
			s.handleConfigEntryReload(wrapper, msg)
		case "auth/current_user":
			s.handleCurrentUser(wrapper, msg)
		}
	}
}

// handleCurrentUser answers auth/current_user with the configured user ID.
func (s *MockHAServer) handleCurrentUser(wrapper *connWrapper, msg json.RawMessage) {
	var req struct {
		ID int `json:"id"`
	}
	if err := json.Unmarshal(msg, &req); err != nil {
		return
	}
	s.userMu.RLock()
	userID := s.currentUserID
	s.userMu.RUnlock()

	result, _ := json.Marshal(map[string]interface{}{
		"id":       userID,
		"name":     "home-automation",
		"is_owner": false,
		"is_admin": true,
	})
	success := true
	wrapper.writeMu.Lock()
	wrapper.conn.WriteJSON(Message{ID: req.ID, Type: "result", Success: &success, Result: result})
	wrapper.writeMu.Unlock()
}

// handleRegistryList handles config/entity_registry/list and config/device_registry/list requests.
// Returns an empty list unless SetRegistries supplied one, so plugins that discover sensors via the
// registry fail fast instead of waiting 10 seconds for a timeout. This keeps DEV_MODE startup time short.
func (s *MockHAServer) handleRegistryList(wrapper *connWrapper, msg json.RawMessage, devices bool) {
	var req struct {
		ID int `json:"id"`
	}
	if err := json.Unmarshal(msg, &req); err != nil {
		return
	}

	success := true
	emptyList := json.RawMessage(`[]`)
	s.registryMu.RLock()
	if s.registryFailure {
		s.registryMu.RUnlock()
		failed := false
		wrapper.writeMu.Lock()
		wrapper.conn.WriteJSON(map[string]interface{}{
			"id": req.ID, "type": "result", "success": failed,
			"error": map[string]string{"code": "unknown_error", "message": "registry unavailable"},
		})
		wrapper.writeMu.Unlock()
		return
	}
	if devices && s.deviceRegistry != nil {
		emptyList = s.deviceRegistry
	} else if !devices && s.entityRegistry != nil {
		emptyList = s.entityRegistry
	}
	s.registryMu.RUnlock()
	wrapper.writeMu.Lock()
	wrapper.conn.WriteJSON(Message{
		ID:      req.ID,
		Type:    "result",
		Success: &success,
		Result:  emptyList,
	})
	wrapper.writeMu.Unlock()
}

// handleConfigEntryReload handles config_entries/reload requests.
// Returns immediate success so the integrationwatchdog plugin's reload calls do
// not block the 10-second sendMessage timeout during integration tests. Each
// request is also recorded for later verification via GetConfigEntryReloads.
func (s *MockHAServer) handleConfigEntryReload(wrapper *connWrapper, msg json.RawMessage) {
	var req struct {
		ID      int    `json:"id"`
		EntryID string `json:"entry_id"`
	}
	if err := json.Unmarshal(msg, &req); err != nil {
		return
	}

	s.configReloadsMu.Lock()
	s.configReloads = append(s.configReloads, ConfigEntryReload{
		EntryID: req.EntryID,
		Time:    time.Now(),
	})
	s.configReloadsMu.Unlock()

	success := true
	wrapper.writeMu.Lock()
	wrapper.conn.WriteJSON(Message{
		ID:      req.ID,
		Type:    "result",
		Success: &success,
	})
	wrapper.writeMu.Unlock()
}

// GetConfigEntryReloads returns a snapshot of all config_entries/reload requests
// received by the mock server.
func (s *MockHAServer) GetConfigEntryReloads() []ConfigEntryReload {
	s.configReloadsMu.Lock()
	defer s.configReloadsMu.Unlock()
	out := make([]ConfigEntryReload, len(s.configReloads))
	copy(out, s.configReloads)
	return out
}

// handlePing responds to application-level ping messages with a pong.
// The HA client sends {"id": N, "type": "ping"} every 5 seconds and expects
// {"id": N, "type": "pong"} back. Without this, the client drops the connection
// after pongWait (15s) due to read deadline expiry.
func (s *MockHAServer) handlePing(wrapper *connWrapper, msg json.RawMessage) {
	var req struct {
		ID int `json:"id"`
	}
	if err := json.Unmarshal(msg, &req); err != nil {
		return
	}

	wrapper.writeMu.Lock()
	wrapper.conn.WriteJSON(Message{
		ID:   req.ID,
		Type: "pong",
	})
	wrapper.writeMu.Unlock()
}

// handleSubscribeEvents handles event subscriptions
func (s *MockHAServer) handleSubscribeEvents(wrapper *connWrapper, msg json.RawMessage) {
	var req SubscribeEventsRequest
	if err := json.Unmarshal(msg, &req); err != nil {
		return
	}

	success := true
	wrapper.writeMu.Lock()
	wrapper.conn.WriteJSON(Message{
		ID:      req.ID,
		Type:    "result",
		Success: &success,
	})
	wrapper.writeMu.Unlock()
}

// handleMQTTSubscribe records an mqtt/subscribe request so PublishMQTT can reach it.
func (s *MockHAServer) handleMQTTSubscribe(wrapper *connWrapper, msg json.RawMessage) {
	var req struct {
		ID    int    `json:"id"`
		Topic string `json:"topic"`
	}
	if err := json.Unmarshal(msg, &req); err != nil {
		return
	}
	wrapper.mqttMu.Lock()
	if wrapper.mqttSubs == nil {
		wrapper.mqttSubs = make(map[string]int)
	}
	wrapper.mqttSubs[req.Topic] = req.ID
	wrapper.mqttMu.Unlock()

	success := true
	wrapper.writeMu.Lock()
	wrapper.conn.WriteJSON(Message{ID: req.ID, Type: "result", Success: &success})
	wrapper.writeMu.Unlock()
}

// PublishMQTT sends an MQTT message to every connection subscribed to a matching topic filter,
// as Home Assistant does for mqtt/subscribe. It returns how many subscriptions received it.
func (s *MockHAServer) PublishMQTT(topic, payload string) int {
	s.connsMu.Lock()
	wrappers := make([]*connWrapper, len(s.connections))
	copy(wrappers, s.connections)
	s.connsMu.Unlock()

	sent := 0
	for _, wrapper := range wrappers {
		wrapper.mqttMu.Lock()
		var ids []int
		for filter, id := range wrapper.mqttSubs {
			if MQTTTopicMatches(filter, topic) {
				ids = append(ids, id)
			}
		}
		wrapper.mqttMu.Unlock()
		for _, id := range ids {
			wrapper.writeMu.Lock()
			wrapper.conn.WriteJSON(Message{ID: id, Type: "event", Event: &Event{Topic: topic, Payload: payload}})
			wrapper.writeMu.Unlock()
			sent++
		}
	}
	return sent
}

// MQTTSubscriptionCount returns how many mqtt/subscribe subscriptions are open across connections.
func (s *MockHAServer) MQTTSubscriptionCount() int {
	s.connsMu.Lock()
	defer s.connsMu.Unlock()
	n := 0
	for _, w := range s.connections {
		w.mqttMu.Lock()
		n += len(w.mqttSubs)
		w.mqttMu.Unlock()
	}
	return n
}

// MQTTTopicMatches reports whether an MQTT topic matches a filter with + and # wildcards.
func MQTTTopicMatches(filter, topic string) bool {
	f := strings.Split(filter, "/")
	t := strings.Split(topic, "/")
	for i, part := range f {
		if part == "#" {
			return true
		}
		if i >= len(t) {
			return false
		}
		if part != "+" && part != t[i] {
			return false
		}
	}
	return len(f) == len(t)
}

// handleGetStates handles get_states requests
func (s *MockHAServer) handleGetStates(wrapper *connWrapper, msg json.RawMessage) {
	var req GetStatesRequest
	if err := json.Unmarshal(msg, &req); err != nil {
		return
	}

	s.statesMu.RLock()
	states := make([]*EntityState, 0, len(s.states))
	for _, state := range s.states {
		states = append(states, state)
	}
	s.statesMu.RUnlock()

	statesJSON, _ := json.Marshal(states)
	success := true
	wrapper.writeMu.Lock()
	wrapper.conn.WriteJSON(Message{
		ID:      req.ID,
		Type:    "result",
		Success: &success,
		Result:  statesJSON,
	})
	wrapper.writeMu.Unlock()
}

// handleCallService handles service calls
func (s *MockHAServer) handleCallService(wrapper *connWrapper, msg json.RawMessage) {
	var req CallServiceRequest
	if err := json.Unmarshal(msg, &req); err != nil {
		return
	}

	// Track the service call for test verification
	call := ServiceCall{
		Timestamp:   time.Now(),
		ContextID:   fmt.Sprintf("mock-%d", req.ID),
		Domain:      req.Domain,
		Service:     req.Service,
		ServiceData: req.ServiceData,
		Target:      req.Target,
	}
	s.callsMu.Lock()
	s.serviceCalls = append(s.serviceCalls, call)
	s.callsMu.Unlock()

	s.respondersMu.RLock()
	hold := s.holds[req.Domain+"."+req.Service]
	s.respondersMu.RUnlock()
	if hold != nil {
		go func() {
			<-hold
			s.answerCallService(wrapper, msg, req, call)
		}()
		return
	}
	s.answerCallService(wrapper, msg, req, call)
}

// answerCallService applies a recorded service call to the mock state and sends its result.
func (s *MockHAServer) answerCallService(
	wrapper *connWrapper, msg json.RawMessage, req CallServiceRequest, call ServiceCall,
) {
	s.respondersMu.RLock()
	responder := s.responders[req.Domain+"."+req.Service]
	s.respondersMu.RUnlock()
	result := json.RawMessage(fmt.Sprintf(`{"context":{"id":%q}}`, call.ContextID))
	if responder != nil {
		// Decode separate request maps so the responder can edit them without changing call history.
		var responderRequest CallServiceRequest
		err := json.Unmarshal(msg, &responderRequest)
		if err == nil {
			responderCall := call
			responderCall.ServiceData = responderRequest.ServiceData
			responderCall.Target = responderRequest.Target
			var response interface{}
			response, err = responder(responderCall)
			if err == nil {
				body := map[string]interface{}{
					"context": map[string]interface{}{"id": call.ContextID},
				}
				if req.ReturnResponse {
					body["response"] = response
				}
				result, err = json.Marshal(body)
				if err != nil {
					err = fmt.Errorf("encode mock service response: %w", err)
				}
			}
		}
		if err != nil {
			failed := false
			wrapper.writeMu.Lock()
			writeErr := wrapper.conn.WriteJSON(Message{
				ID:      req.ID,
				Type:    "result",
				Success: &failed,
				Error:   &MessageError{Code: "home_assistant_error", Message: err.Error()},
			})
			wrapper.writeMu.Unlock()
			if writeErr != nil {
				log.Printf("mock HA: write service error: %v", writeErr)
			}
			return
		}
	}

	// Update state based on service call
	entityID, _ := req.ServiceData["entity_id"].(string)

	switch req.Domain {
	case "input_boolean":
		newState := "off"
		if req.Service == "turn_on" {
			newState = "on"
		}

		s.statesMu.RLock()
		oldState := s.states[entityID]
		s.statesMu.RUnlock()

		if oldState != nil {
			s.SetState(entityID, newState, oldState.Attributes)
		}

	case "input_number", "number":
		if value, ok := req.ServiceData["value"].(float64); ok {
			s.statesMu.RLock()
			oldState := s.states[entityID]
			s.statesMu.RUnlock()

			newState := fmt.Sprintf("%.2f", value)
			if oldState != nil {
				s.SetState(entityID, newState, oldState.Attributes)
			}
		}

	case "input_text":
		if value, ok := req.ServiceData["value"].(string); ok {
			s.statesMu.RLock()
			oldState := s.states[entityID]
			s.statesMu.RUnlock()

			if oldState != nil {
				if maxLen, ok := oldState.Attributes["max"].(float64); !ok || float64(len([]rune(value))) <= maxLen {
					s.SetState(entityID, value, oldState.Attributes)
				}
			}
		}

	case "input_datetime":
		if ts, ok := req.ServiceData["timestamp"].(float64); ok && req.Service == "set_datetime" {
			s.statesMu.RLock()
			oldState := s.states[entityID]
			s.statesMu.RUnlock()

			if oldState != nil {
				attrs := map[string]interface{}{}
				for k, v := range oldState.Attributes {
					attrs[k] = v
				}
				attrs["timestamp"] = ts
				s.SetState(entityID, time.Unix(int64(ts), 0).UTC().Format("2006-01-02 15:04:05"), attrs)
			}
		}

	case "scene":
		// Scene activations are fire-and-forget, just acknowledge
		// Don't need to track state changes for scenes

	case "light":
		// Light service calls (turn_on, turn_off, etc.)
		// For testing, we just acknowledge them without state changes

	case "notify", "tts":
		// Notification and TTS services - just acknowledge

	case "cover":
		// Cover service calls (open_cover, close_cover)
		// For testing, we can update state if needed
		if entityID != "" {
			s.statesMu.RLock()
			oldState := s.states[entityID]
			s.statesMu.RUnlock()

			if oldState != nil {
				newState := "closed"
				if req.Service == "open_cover" {
					newState = "open"
				}
				s.SetState(entityID, newState, oldState.Attributes)
			}
		}

	default:
		// Unknown service domain - still acknowledge to prevent timeouts
	}

	success := true
	wrapper.writeMu.Lock()
	wrapper.conn.WriteJSON(Message{
		ID:      req.ID,
		Type:    "result",
		Success: &success,
		Result:  result,
	})
	wrapper.writeMu.Unlock()
}

// FireEvent sends an event of any type other than state_changed to every connection, as Home
// Assistant does for subscribe_events. Example: a lutron_caseta_button_event from a Pico press.
func (s *MockHAServer) FireEvent(eventType string, data map[string]interface{}) {
	dataJSON, _ := json.Marshal(data)
	msg := Message{
		Type:  "event",
		Event: &Event{EventType: eventType, Data: dataJSON, Origin: "LOCAL", TimeFired: time.Now()},
	}

	s.connsMu.Lock()
	wrappers := make([]*connWrapper, len(s.connections))
	copy(wrappers, s.connections)
	s.connsMu.Unlock()

	for _, wrapper := range wrappers {
		wrapper.writeMu.Lock()
		wrapper.conn.WriteJSON(msg)
		wrapper.writeMu.Unlock()
	}
}

// broadcastStateChange broadcasts a state change event to all connections
func (s *MockHAServer) broadcastStateChange(entityID string, oldState, newState *EntityState) {
	eventData := StateChangedEvent{
		EntityID: entityID,
		NewState: newState,
		OldState: oldState,
	}

	eventDataJSON, _ := json.Marshal(eventData)

	event := &Event{
		EventType: "state_changed",
		Data:      eventDataJSON,
		Origin:    "LOCAL",
		TimeFired: time.Now(),
	}

	msg := Message{
		Type:  "event",
		Event: event,
	}

	s.connsMu.Lock()
	wrappers := make([]*connWrapper, len(s.connections))
	copy(wrappers, s.connections)
	s.connsMu.Unlock()

	for _, wrapper := range wrappers {
		// Write to each connection with per-connection mutex
		wrapper.writeMu.Lock()
		wrapper.conn.WriteJSON(msg)
		wrapper.writeMu.Unlock()
	}
}

// GetServiceCalls returns all service calls since last clear
func (s *MockHAServer) GetServiceCalls() []ServiceCall {
	s.callsMu.Lock()
	defer s.callsMu.Unlock()
	calls := make([]ServiceCall, len(s.serviceCalls))
	copy(calls, s.serviceCalls)
	return calls
}

// ClearServiceCalls resets the service call log.
// Deprecated: Use ServiceCallCount() + GetServiceCallsSince() instead for race-free tracking.
func (s *MockHAServer) ClearServiceCalls() {
	s.callsMu.Lock()
	defer s.callsMu.Unlock()
	s.serviceCalls = nil
}

// ServiceCallCount returns the current number of recorded service calls.
// Use this to take a snapshot index before triggering an action, then pass
// the index to GetServiceCallsSince() to retrieve only the new calls.
func (s *MockHAServer) ServiceCallCount() int {
	s.callsMu.Lock()
	defer s.callsMu.Unlock()
	return len(s.serviceCalls)
}

// GetServiceCallsSince returns all service calls recorded after the given index.
// Use with ServiceCallCount() for race-free assertion windows:
//
//	snapshot := server.ServiceCallCount()
//	// ... trigger action ...
//	calls := server.GetServiceCallsSince(snapshot)
func (s *MockHAServer) GetServiceCallsSince(index int) []ServiceCall {
	s.callsMu.Lock()
	defer s.callsMu.Unlock()
	if index >= len(s.serviceCalls) {
		return nil
	}
	calls := make([]ServiceCall, len(s.serviceCalls)-index)
	copy(calls, s.serviceCalls[index:])
	return calls
}

// FindServiceCall finds the most recent service call matching criteria
// Returns nil if no matching call found
func (s *MockHAServer) FindServiceCall(domain, service string, entityID string) *ServiceCall {
	s.callsMu.Lock()
	defer s.callsMu.Unlock()

	// Search backwards to find most recent match
	for i := len(s.serviceCalls) - 1; i >= 0; i-- {
		call := s.serviceCalls[i]
		if call.Domain == domain && call.Service == service {
			// If no entity ID specified, match on domain/service only
			if entityID == "" {
				return &call
			}
			// Check if entity_id matches
			if eid, ok := call.ServiceData["entity_id"].(string); ok && eid == entityID {
				return &call
			}
		}
	}
	return nil
}

// CountServiceCalls counts service calls matching criteria
func (s *MockHAServer) CountServiceCalls(domain, service string) int {
	s.callsMu.Lock()
	defer s.callsMu.Unlock()

	count := 0
	for _, call := range s.serviceCalls {
		if call.Domain == domain && call.Service == service {
			count++
		}
	}
	return count
}
