package ha

import (
	"context"
	"encoding/json"
	"fmt"
	"homeautomation/internal/testlogger"
	"net"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

var upgrader = websocket.Upgrader{
	CheckOrigin: func(r *http.Request) bool { return true },
}

// mockHAServer creates a mock Home Assistant WebSocket server
func mockHAServer(t *testing.T, handler func(*websocket.Conn)) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Fatalf("Failed to upgrade connection: %v", err)
		}
		defer conn.Close()

		handler(conn)
	}))
}

// standardAuthFlow handles the standard authentication flow
func standardAuthFlow(t *testing.T, conn *websocket.Conn, token string) {
	// Send auth_required
	err := conn.WriteJSON(Message{Type: "auth_required"})
	require.NoError(t, err)

	// Receive auth message
	var authMsg AuthMessage
	err = conn.ReadJSON(&authMsg)
	require.NoError(t, err)
	assert.Equal(t, "auth", authMsg.Type)
	assert.Equal(t, token, authMsg.AccessToken)

	// Send auth_ok
	err = conn.WriteJSON(Message{Type: "auth_ok"})
	require.NoError(t, err)
}

// readMessageSkipPings reads messages from the WebSocket connection, automatically
// handling ping requests by sending pong responses. This is needed because the client
// now sends an immediate ping after connecting, which may interleave with other messages.
func readMessageSkipPings(t *testing.T, conn *websocket.Conn, dest interface{}) {
	t.Helper()
	for {
		_, data, err := conn.ReadMessage()
		require.NoError(t, err)

		// Check if this is a ping message
		var msg struct {
			ID   int    `json:"id"`
			Type string `json:"type"`
		}
		if err := json.Unmarshal(data, &msg); err == nil && msg.Type == "ping" {
			// Respond to ping with pong
			err := conn.WriteJSON(Message{ID: msg.ID, Type: "pong"})
			require.NoError(t, err)
			continue
		}

		// Unmarshal into destination
		err = json.Unmarshal(data, dest)
		require.NoError(t, err)
		return
	}
}

func TestClient_Connect(t *testing.T) {
	t.Parallel()
	logger := testlogger.New()
	token := "test_token"

	t.Run("successful connection", func(t *testing.T) {

		server := mockHAServer(t, func(conn *websocket.Conn) {
			standardAuthFlow(t, conn, token)

			// Receive subscribe_events message (may receive pings too)
			var subMsg SubscribeEventsRequest
			readMessageSkipPings(t, conn, &subMsg)

			// Send success response
			success := true
			conn.WriteJSON(Message{
				ID:      subMsg.ID,
				Type:    "result",
				Success: &success,
			})

			// Keep connection open
			time.Sleep(100 * time.Millisecond)
		})
		defer server.Close()

		url := "ws" + strings.TrimPrefix(server.URL, "http")
		client := NewClient(url, token, logger)

		err := client.Connect()
		assert.NoError(t, err)
		assert.True(t, client.IsConnected())

		client.Disconnect()
	})

	t.Run("invalid token", func(t *testing.T) {

		server := mockHAServer(t, func(conn *websocket.Conn) {
			// Send auth_required
			conn.WriteJSON(Message{Type: "auth_required"})

			// Receive auth message
			var authMsg AuthMessage
			conn.ReadJSON(&authMsg)

			// Send auth_invalid
			conn.WriteJSON(Message{Type: "auth_invalid"})
		})
		defer server.Close()

		url := "ws" + strings.TrimPrefix(server.URL, "http")
		client := NewClient(url, "wrong_token", logger)

		err := client.Connect()
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "authentication failed")
		assert.False(t, client.IsConnected())
	})

	t.Run("already connected", func(t *testing.T) {

		server := mockHAServer(t, func(conn *websocket.Conn) {
			standardAuthFlow(t, conn, token)

			// Receive subscribe_events (may receive pings too)
			var subMsg SubscribeEventsRequest
			readMessageSkipPings(t, conn, &subMsg)
			success := true
			conn.WriteJSON(Message{
				ID:      subMsg.ID,
				Type:    "result",
				Success: &success,
			})

			time.Sleep(100 * time.Millisecond)
		})
		defer server.Close()

		url := "ws" + strings.TrimPrefix(server.URL, "http")
		client := NewClient(url, token, logger)

		err := client.Connect()
		require.NoError(t, err)

		err = client.Connect()
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "already connected")

		client.Disconnect()
	})
}

func TestClient_GetCurrentUserID(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		resp    *Message
		wantID  string
		wantErr bool
	}{
		{"returns the token's user", currentUserResponse(`{"id":"app-user","name":"home-automation"}`), "app-user", false},
		{"rejects a user with no id", currentUserResponse(`{"name":"nobody"}`), "", true},
		{"passes on an error", ErrorResponse("unauthorized", "no"), "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fixture := NewTestFixture(t, func(req interface{}) *Message {
				if _, ok := req.(*CurrentUserRequest); ok {
					return tt.resp
				}
				return nil
			})
			defer fixture.Close()

			if !tt.wantErr {
				t.Log("The fixture must answer requests after more than 100 ms of idle time")
				time.Sleep(300 * time.Millisecond)
			}
			id, err := fixture.Client.GetCurrentUserID()
			if tt.wantErr {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantID, id)
		})
	}
}

func currentUserResponse(result string) *Message {
	success := true
	return &Message{Type: "result", Success: &success, Result: json.RawMessage(result)}
}

func TestClient_GetStates(t *testing.T) {
	t.Parallel()
	states := []*State{
		{EntityID: "input_boolean.test", State: "on", Attributes: map[string]interface{}{"friendly_name": "Test Boolean"}},
		{EntityID: "input_number.test", State: "42.5", Attributes: map[string]interface{}{"friendly_name": "Test Number"}},
	}

	fixture := NewTestFixture(t, func(req interface{}) *Message {
		if _, ok := req.(*GetStatesRequest); ok {
			return StatesResponse(states)
		}
		return nil
	})
	defer fixture.Close()

	t.Run("GetAllStates", func(t *testing.T) {

		result, err := fixture.Client.GetAllStates()
		assert.NoError(t, err)
		assert.Len(t, result, 2)
		assert.Equal(t, "input_boolean.test", result[0].EntityID)
	})

	t.Run("GetState existing", func(t *testing.T) {

		state, err := fixture.Client.GetState("input_boolean.test")
		assert.NoError(t, err)
		assert.Equal(t, "on", state.State)
	})

	t.Run("GetState nonexistent", func(t *testing.T) {

		_, err := fixture.Client.GetState("nonexistent")
		assert.Error(t, err)
	})
}

func TestClient_CallService(t *testing.T) {
	t.Parallel()
	var lastReq *CallServiceRequest

	fixture := NewTestFixture(t, func(req interface{}) *Message {
		if r, ok := req.(*CallServiceRequest); ok {
			lastReq = r
		}
		return nil
	})
	defer fixture.Close()

	err := fixture.Client.CallService(context.Background(), "input_boolean", "turn_on", map[string]interface{}{
		"entity_id": "input_boolean.test",
	})
	assert.NoError(t, err)
	require.NotNil(t, lastReq)
	assert.Equal(t, "input_boolean", lastReq.Domain)
	assert.Equal(t, "turn_on", lastReq.Service)
	assert.Equal(t, "input_boolean.test", lastReq.ServiceData["entity_id"])
}

func TestClient_CallServiceWithTarget(t *testing.T) {
	t.Parallel()
	logger := testlogger.New()
	token := "test_token"

	server := mockHAServer(t, func(conn *websocket.Conn) {
		standardAuthFlow(t, conn, token)

		// Handle subscribe_events (may receive pings too)
		var subMsg SubscribeEventsRequest
		readMessageSkipPings(t, conn, &subMsg)
		success := true
		conn.WriteJSON(Message{
			ID:      subMsg.ID,
			Type:    "result",
			Success: &success,
		})

		// Handle call_service request with target (may receive pings too)
		var serviceReq CallServiceRequest
		readMessageSkipPings(t, conn, &serviceReq)

		assert.Equal(t, "light", serviceReq.Domain)
		assert.Equal(t, "turn_on", serviceReq.Service)
		assert.NotNil(t, serviceReq.Target)
		assert.Equal(t, []string{"holiday_light"}, serviceReq.Target.LabelID)

		conn.WriteJSON(Message{
			ID:      serviceReq.ID,
			Type:    "result",
			Success: &success,
		})

		time.Sleep(100 * time.Millisecond)
	})
	defer server.Close()

	url := "ws" + strings.TrimPrefix(server.URL, "http")
	client := NewClient(url, token, logger)

	err := client.Connect()
	require.NoError(t, err)
	defer client.Disconnect()

	target := &ServiceTarget{
		LabelID: []string{"holiday_light"},
	}
	err = client.CallServiceWithTarget(context.Background(), "light", "turn_on", target, nil)
	assert.NoError(t, err)
}

// TestClient_SetInputHelpers consolidates SetInputBoolean, SetInputNumber, SetInputText tests
func TestClient_SetInputHelpers(t *testing.T) {
	t.Parallel()
	testCases := []struct {
		name           string
		call           func(c *Client) error
		expectedDomain string
		expectedSvc    string
		checkData      func(t *testing.T, data map[string]interface{})
	}{
		{
			name:           "SetInputBoolean true",
			call:           func(c *Client) error { return c.SetInputBoolean("test", true) },
			expectedDomain: "input_boolean",
			expectedSvc:    "turn_on",
			checkData: func(t *testing.T, data map[string]interface{}) {
				assert.Equal(t, "input_boolean.test", data["entity_id"])
			},
		},
		{
			name:           "SetInputBoolean false",
			call:           func(c *Client) error { return c.SetInputBoolean("test", false) },
			expectedDomain: "input_boolean",
			expectedSvc:    "turn_off",
			checkData: func(t *testing.T, data map[string]interface{}) {
				assert.Equal(t, "input_boolean.test", data["entity_id"])
			},
		},
		{
			name:           "SetInputNumber",
			call:           func(c *Client) error { return c.SetInputNumber("test", 42.5) },
			expectedDomain: "input_number",
			expectedSvc:    "set_value",
			checkData: func(t *testing.T, data map[string]interface{}) {
				assert.Equal(t, "input_number.test", data["entity_id"])
				assert.Equal(t, 42.5, data["value"])
			},
		},
		{
			name:           "SetInputText",
			call:           func(c *Client) error { return c.SetInputText("test", "hello") },
			expectedDomain: "input_text",
			expectedSvc:    "set_value",
			checkData: func(t *testing.T, data map[string]interface{}) {
				assert.Equal(t, "input_text.test", data["entity_id"])
				assert.Equal(t, "hello", data["value"])
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {

			var lastReq *CallServiceRequest

			fixture := NewTestFixture(t, func(req interface{}) *Message {
				if r, ok := req.(*CallServiceRequest); ok {
					lastReq = r
				}
				return nil
			})
			defer fixture.Close()

			err := tc.call(fixture.Client)
			assert.NoError(t, err)
			require.NotNil(t, lastReq)
			assert.Equal(t, tc.expectedDomain, lastReq.Domain)
			assert.Equal(t, tc.expectedSvc, lastReq.Service)
			tc.checkData(t, lastReq.ServiceData)
		})
	}
}

func TestMockClient(t *testing.T) {
	t.Parallel()
	mock := NewMockClient()

	t.Run("connection", func(t *testing.T) {

		assert.False(t, mock.IsConnected())

		err := mock.Connect()
		assert.NoError(t, err)
		assert.True(t, mock.IsConnected())

		err = mock.Connect()
		assert.Error(t, err)

		err = mock.Disconnect()
		assert.NoError(t, err)
		assert.False(t, mock.IsConnected())
	})

	t.Run("state management", func(t *testing.T) {

		mock.SetState("input_boolean.test", "on", map[string]interface{}{
			"friendly_name": "Test",
		})

		state, err := mock.GetState("input_boolean.test")
		assert.NoError(t, err)
		assert.Equal(t, "on", state.State)

		_, err = mock.GetState("nonexistent")
		assert.Error(t, err)
	})

	t.Run("service calls", func(t *testing.T) {

		snapshot := mock.ServiceCallCount()

		err := mock.SetInputBoolean("test", true)
		assert.NoError(t, err)

		calls := mock.GetServiceCallsSince(snapshot)
		assert.Len(t, calls, 1)
		assert.Equal(t, "input_boolean", calls[0].Domain)
		assert.Equal(t, "turn_on", calls[0].Service)
	})

	t.Run("service calls with target", func(t *testing.T) {

		snapshot := mock.ServiceCallCount()

		target := &ServiceTarget{
			LabelID: []string{"holiday_light"},
			AreaID:  []string{"living_room"},
		}
		err := mock.CallServiceWithTarget(context.Background(), "light", "turn_on", target, map[string]interface{}{
			"brightness": 255,
		})
		assert.NoError(t, err)

		calls := mock.GetServiceCallsSince(snapshot)
		assert.Len(t, calls, 1)
		assert.Equal(t, "light", calls[0].Domain)
		assert.Equal(t, "turn_on", calls[0].Service)
		assert.NotNil(t, calls[0].Target)
		assert.Equal(t, []string{"holiday_light"}, calls[0].Target.LabelID)
		assert.Equal(t, []string{"living_room"}, calls[0].Target.AreaID)
		assert.Equal(t, 255, calls[0].Data["brightness"])
	})

	t.Run("service error injection", func(t *testing.T) {

		// Set a service error
		testErr := fmt.Errorf("test service error")
		mock.SetServiceError("light", "turn_on", testErr)

		// Service call should fail
		err := mock.CallService(context.Background(), "light", "turn_on", nil)
		assert.Error(t, err)
		assert.Equal(t, testErr, err)

		// Clear the error
		mock.SetServiceError("light", "turn_on", nil)

		// Service call should succeed now
		err = mock.CallService(context.Background(), "light", "turn_on", nil)
		assert.NoError(t, err)
	})

	t.Run("subscriptions", func(t *testing.T) {

		callCount := 0
		handler := func(entityID string, oldState, newState *State) {
			callCount++
			assert.Equal(t, "input_boolean.test", entityID)
			assert.Equal(t, "off", newState.State)
		}

		_, err := mock.SubscribeStateChanges("input_boolean.test", handler)
		assert.NoError(t, err)

		// SimulateStateChange dispatches handlers synchronously on MockClient
		mock.SimulateStateChange("input_boolean.test", "off")

		assert.Equal(t, 1, callCount)
	})
}

func TestClient_DisconnectClearsSubscribers(t *testing.T) {
	t.Parallel()
	logger := zap.NewNop()
	client := NewClient("ws://example", "token", logger)

	client.connMu.Lock()
	client.connected = true
	client.connMu.Unlock()

	_, err := client.SubscribeStateChanges("input_boolean.test", func(string, *State, *State) {})
	require.NoError(t, err)

	err = client.Disconnect()
	require.NoError(t, err)

	client.subsMu.RLock()
	defer client.subsMu.RUnlock()
	assert.Empty(t, client.subscribers)
}

func TestClient_DisconnectWaitsForReceiverBeforeClosingEntityQueues(t *testing.T) {
	t.Parallel()
	logger := zap.NewNop()
	client := NewClient("ws://example", "token", logger)
	receiveDone := make(chan struct{})
	queue := make(chan entityEventJob, 1)

	client.connMu.Lock()
	client.connected = true
	client.receiveDone = receiveDone
	client.connMu.Unlock()

	client.entityDispatchMu.Lock()
	client.entityEventQueues["sensor.test"] = queue
	client.entityDispatchMu.Unlock()

	disconnected := make(chan error, 1)
	go func() {
		disconnected <- client.Disconnect()
	}()

	select {
	case err := <-disconnected:
		assert.NoError(t, err)
		t.Fatal("Disconnect returned before receiveMessages exited")
	case <-time.After(20 * time.Millisecond):
	}

	queue <- entityEventJob{}

	close(receiveDone)
	select {
	case err := <-disconnected:
		require.NoError(t, err)
	case <-time.After(200 * time.Millisecond):
		t.Fatal("Disconnect did not return after receiveMessages exited")
	}

	<-queue
	_, ok := <-queue
	assert.False(t, ok, "entity queue should close after receiveMessages exits")
}

func TestClient_HandleEventBackpressuresHandlers(t *testing.T) {
	t.Parallel()
	client := &Client{
		logger:            zap.NewNop(),
		subscribers:       make(map[string][]subscriberEntry),
		entityEventQueues: make(map[string]chan entityEventJob),
	}

	var calls int32
	done := make(chan struct{})

	handler := func(entityID string, oldState, newState *State) {
		time.Sleep(50 * time.Millisecond)
		count := atomic.AddInt32(&calls, 1)
		if count == 2 {
			close(done)
		}
	}

	client.subscribers["sensor.test"] = []subscriberEntry{
		{subID: 1, handler: handler},
		{subID: 2, handler: handler},
	}

	eventPayload := StateChangedEvent{EntityID: "sensor.test"}
	data, err := json.Marshal(eventPayload)
	require.NoError(t, err)

	start := time.Now()
	client.handleEvent(&Message{
		Type: "event",
		Event: &Event{
			EventType: "state_changed",
			Data:      data,
		},
	})
	elapsed := time.Since(start)

	// With async handlers, handleEvent should return immediately (not block).
	// Each handler sleeps 50ms; if handleEvent blocked on any handler, elapsed
	// would be ≥50ms. Use 50ms as the threshold to validate non-blocking dispatch.
	assert.Less(t, elapsed, 50*time.Millisecond, "handleEvent should return immediately, not block on handlers")

	// Wait for both handlers to complete
	select {
	case <-done:
		assert.Equal(t, int32(2), atomic.LoadInt32(&calls))
	case <-time.After(200 * time.Millisecond):
		t.Fatal("handlers did not complete in time")
	}
}

// TestClient_HandleEventSerializesHandlersPerEntity verifies that successive
// events for the same entity are processed FIFO via the per-entity queue.
func TestClient_HandleEventSerializesHandlersPerEntity(t *testing.T) {
	t.Parallel()
	client := &Client{
		logger:            zap.NewNop(),
		subscribers:       make(map[string][]subscriberEntry),
		eventProcessed:    make(chan struct{}, 8),
		entityEventQueues: make(map[string]chan entityEventJob),
	}
	t.Cleanup(func() {
		client.entityDispatchMu.Lock()
		for _, ch := range client.entityEventQueues {
			close(ch)
		}
		client.entityEventQueues = make(map[string]chan entityEventJob)
		client.entityDispatchMu.Unlock()
	})

	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	secondStarted := make(chan struct{})

	var mu sync.Mutex
	sequence := make([]string, 0, 2)

	client.subscribers["sensor.test"] = []subscriberEntry{
		{
			subID: 1,
			handler: func(entityID string, oldState, newState *State) {
				switch newState.State {
				case "first":
					close(firstStarted)
					<-releaseFirst
				case "second":
					close(secondStarted)
				}

				mu.Lock()
				sequence = append(sequence, newState.State)
				mu.Unlock()
			},
		},
	}

	sendEvent := func(value string) {
		eventPayload := StateChangedEvent{
			EntityID: "sensor.test",
			NewState: &State{
				EntityID: "sensor.test",
				State:    value,
			},
		}
		data, err := json.Marshal(eventPayload)
		require.NoError(t, err)

		client.handleEvent(&Message{
			Type: "event",
			Event: &Event{
				EventType: "state_changed",
				Data:      data,
			},
		})
	}

	sendEvent("first")
	select {
	case <-firstStarted:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("first handler did not start")
	}

	sendEvent("second")
	select {
	case <-secondStarted:
		t.Fatal("second handler started before first handler completed")
	case <-time.After(20 * time.Millisecond):
	}

	close(releaseFirst)
	select {
	case <-secondStarted:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("second handler did not start after first handler completed")
	}

	client.WaitForHandlers()

	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, []string{"first", "second"}, sequence)
}

// TestClient_ConcurrentCallService verifies that concurrent CallService calls
// result in messages with monotonically increasing IDs being sent in order.
func TestClient_ConcurrentCallService(t *testing.T) {
	t.Parallel()
	logger := zap.NewNop()
	token := "test_token"

	const numConcurrentCalls = 50

	// Track received message IDs in order
	var receivedIDsMu sync.Mutex
	receivedIDs := make([]int, 0, numConcurrentCalls)
	allReceived := make(chan struct{})

	server := mockHAServer(t, func(conn *websocket.Conn) {
		standardAuthFlow(t, conn, token)

		// Handle subscribe_events (may receive pings too)
		var subMsg SubscribeEventsRequest
		readMessageSkipPings(t, conn, &subMsg)
		success := true
		conn.WriteJSON(Message{
			ID:      subMsg.ID,
			Type:    "result",
			Success: &success,
		})

		// Handle all service calls - track the order of received IDs
		// Need to handle pings that may interleave with service calls
		serviceCallsReceived := 0
		for serviceCallsReceived < numConcurrentCalls {
			_, data, err := conn.ReadMessage()
			if err != nil {
				return
			}

			// Check if this is a ping message
			var msg struct {
				ID   int    `json:"id"`
				Type string `json:"type"`
			}
			if err := json.Unmarshal(data, &msg); err == nil && msg.Type == "ping" {
				// Respond to ping with pong
				conn.WriteJSON(Message{ID: msg.ID, Type: "pong"})
				continue
			}

			// Otherwise it's a service call
			var serviceReq CallServiceRequest
			if err := json.Unmarshal(data, &serviceReq); err != nil {
				continue
			}

			receivedIDsMu.Lock()
			receivedIDs = append(receivedIDs, serviceReq.ID)
			count := len(receivedIDs)
			receivedIDsMu.Unlock()

			// Send success response
			conn.WriteJSON(Message{
				ID:      serviceReq.ID,
				Type:    "result",
				Success: &success,
			})

			serviceCallsReceived++
			if count == numConcurrentCalls {
				close(allReceived)
			}
		}

		// Keep connection alive for responses
		time.Sleep(100 * time.Millisecond)
	})
	defer server.Close()

	url := "ws" + strings.TrimPrefix(server.URL, "http")
	client := NewClient(url, token, logger)

	err := client.Connect()
	require.NoError(t, err)
	defer client.Disconnect()

	// Launch many concurrent CallService calls
	var wg sync.WaitGroup
	wg.Add(numConcurrentCalls)

	for i := 0; i < numConcurrentCalls; i++ {
		go func(n int) {
			defer wg.Done()
			err := client.CallService(context.Background(), "test", "service", map[string]interface{}{
				"call_number": n,
			})
			_ = err
		}(i)
	}

	// Wait for all calls to be received by server
	select {
	case <-allReceived:
	case <-time.After(5 * time.Second):
		t.Fatal("Timeout waiting for all messages to be received")
	}

	wg.Wait()

	// Verify IDs were received in strictly increasing order
	receivedIDsMu.Lock()
	idsCopy := make([]int, len(receivedIDs))
	copy(idsCopy, receivedIDs)
	receivedIDsMu.Unlock()

	assert.Len(t, idsCopy, numConcurrentCalls, "Should have received all messages")

	// Check that IDs are strictly increasing
	sortedIDs := make([]int, len(idsCopy))
	copy(sortedIDs, idsCopy)
	sort.Ints(sortedIDs)

	assert.Equal(t, sortedIDs, idsCopy,
		"Message IDs should be received in strictly increasing order")

	// Note: We do NOT verify that IDs are consecutive (no gaps) because
	// ping messages can be interleaved with service calls. Ping messages
	// consume message IDs too, so gaps in service call IDs are expected.
	// The important invariant is that IDs are strictly increasing (ordered).
}

// TestIsRetryableError verifies the retry classification logic
func TestIsRetryableError(t *testing.T) {
	t.Parallel()
	testCases := []struct {
		name      string
		err       error
		retryable bool
	}{
		{"nil error", nil, false},
		{"i/o timeout", fmt.Errorf("write tcp: i/o timeout"), true},
		{"connection reset", fmt.Errorf("connection reset by peer"), true},
		{"connection refused", fmt.Errorf("dial tcp: connection refused"), true},
		{"broken pipe", fmt.Errorf("write: broken pipe"), true},
		{"not connected", fmt.Errorf("not connected"), true},
		{"timeout waiting for response", fmt.Errorf("timeout waiting for response"), true},
		{"HA application error", fmt.Errorf("HA error: service_not_found - Service not found"), false},
		{"generic error", fmt.Errorf("something went wrong"), false},
		{"wrapped timeout", fmt.Errorf("failed to send message: write tcp 10.0.0.1:1234->10.0.0.2:443: i/o timeout"), true},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {

			result := isRetryableError(tc.err)
			assert.Equal(t, tc.retryable, result, "isRetryableError(%v) = %v, want %v", tc.err, result, tc.retryable)
		})
	}
}

func TestClient_CallServiceRetry(t *testing.T) {
	t.Parallel()
	logger := testlogger.New()
	token := "test_token"

	t.Run("no retry on HA application error", func(t *testing.T) {

		var attemptCount atomic.Int32

		server := mockHAServer(t, func(conn *websocket.Conn) {
			standardAuthFlow(t, conn, token)

			// Handle subscribe_events (may receive pings too)
			var subMsg SubscribeEventsRequest
			readMessageSkipPings(t, conn, &subMsg)
			success := true
			conn.WriteJSON(Message{
				ID:      subMsg.ID,
				Type:    "result",
				Success: &success,
			})

			// Handle service call with HA error (may receive pings too)
			var serviceReq CallServiceRequest
			readMessageSkipPings(t, conn, &serviceReq)
			attemptCount.Add(1)

			// Return HA application error - should NOT be retried
			fail := false
			conn.WriteJSON(Message{
				ID:      serviceReq.ID,
				Type:    "result",
				Success: &fail,
				Error: &Error{
					Code:    "service_not_found",
					Message: "Service not found",
				},
			})

			time.Sleep(100 * time.Millisecond)
		})
		defer server.Close()

		url := "ws" + strings.TrimPrefix(server.URL, "http")
		client := NewClient(url, token, logger)

		err := client.Connect()
		require.NoError(t, err)
		defer client.Disconnect()

		err = client.CallService(context.Background(), "nonexistent", "service", nil)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "service_not_found")
		assert.Equal(t, int32(1), attemptCount.Load(), "Should NOT retry on HA application errors")
	})
}

func TestClient_CallServiceWithTargetRetry(t *testing.T) {
	t.Parallel()
	logger := testlogger.New()
	token := "test_token"

	t.Run("with service data", func(t *testing.T) {

		server := mockHAServer(t, func(conn *websocket.Conn) {
			standardAuthFlow(t, conn, token)

			// Handle subscribe_events (may receive pings too)
			var subMsg SubscribeEventsRequest
			readMessageSkipPings(t, conn, &subMsg)
			success := true
			conn.WriteJSON(Message{
				ID:      subMsg.ID,
				Type:    "result",
				Success: &success,
			})

			// Handle call_service request with target and data (may receive pings too)
			var serviceReq CallServiceRequest
			readMessageSkipPings(t, conn, &serviceReq)

			assert.Equal(t, "light", serviceReq.Domain)
			assert.Equal(t, "turn_on", serviceReq.Service)
			assert.NotNil(t, serviceReq.Target)
			assert.Equal(t, []string{"living_room"}, serviceReq.Target.AreaID)
			assert.Equal(t, 255, int(serviceReq.ServiceData["brightness"].(float64)))

			conn.WriteJSON(Message{
				ID:      serviceReq.ID,
				Type:    "result",
				Success: &success,
			})

			time.Sleep(100 * time.Millisecond)
		})
		defer server.Close()

		url := "ws" + strings.TrimPrefix(server.URL, "http")
		client := NewClient(url, token, logger)

		err := client.Connect()
		require.NoError(t, err)
		defer client.Disconnect()

		target := &ServiceTarget{
			AreaID: []string{"living_room"},
		}
		err = client.CallServiceWithTarget(context.Background(), "light", "turn_on", target, map[string]interface{}{
			"brightness": 255,
		})
		assert.NoError(t, err)
	})

	t.Run("no retry on HA application error", func(t *testing.T) {

		var attemptCount atomic.Int32

		server := mockHAServer(t, func(conn *websocket.Conn) {
			standardAuthFlow(t, conn, token)

			// Handle subscribe_events (may receive pings too)
			var subMsg SubscribeEventsRequest
			readMessageSkipPings(t, conn, &subMsg)
			success := true
			conn.WriteJSON(Message{
				ID:      subMsg.ID,
				Type:    "result",
				Success: &success,
			})

			// Handle service call with HA error (may receive pings too)
			var serviceReq CallServiceRequest
			readMessageSkipPings(t, conn, &serviceReq)
			attemptCount.Add(1)

			// Verify target was sent
			assert.NotNil(t, serviceReq.Target)
			assert.Equal(t, []string{"holiday_light"}, serviceReq.Target.LabelID)

			// Return HA application error - should NOT be retried
			fail := false
			conn.WriteJSON(Message{
				ID:      serviceReq.ID,
				Type:    "result",
				Success: &fail,
				Error: &Error{
					Code:    "service_not_found",
					Message: "Service not found",
				},
			})

			time.Sleep(100 * time.Millisecond)
		})
		defer server.Close()

		url := "ws" + strings.TrimPrefix(server.URL, "http")
		client := NewClient(url, token, logger)

		err := client.Connect()
		require.NoError(t, err)
		defer client.Disconnect()

		target := &ServiceTarget{
			LabelID: []string{"holiday_light"},
		}
		err = client.CallServiceWithTarget(context.Background(), "light", "turn_on", target, nil)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "service_not_found")
		assert.Equal(t, int32(1), attemptCount.Load(), "Should NOT retry on HA application errors")
	})
}

// TestClient_CallServiceContextCancellation verifies that CallService respects context
// cancellation, allowing service calls to exit quickly during shutdown instead of
// waiting for their full retry budget.
func TestClient_CallServiceContextCancellation(t *testing.T) {
	t.Parallel()

	t.Run("immediate cancellation before first attempt", func(t *testing.T) {
		mock := NewMockClient()
		mock.Connect()
		defer mock.Disconnect()

		// Create an already-cancelled context
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		snapshot := mock.ServiceCallCount()
		err := mock.CallService(ctx, "light", "turn_on", nil)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "cancelled")

		// Verify the service was never called
		calls := mock.GetServiceCallsSince(snapshot)
		assert.Len(t, calls, 0, "Service should not be called when context is already cancelled")
	})

	t.Run("CallServiceWithTarget respects cancellation", func(t *testing.T) {
		mock := NewMockClient()
		mock.Connect()
		defer mock.Disconnect()

		// Create an already-cancelled context
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		snapshot := mock.ServiceCallCount()
		target := &ServiceTarget{LabelID: []string{"test"}}
		err := mock.CallServiceWithTarget(ctx, "light", "turn_on", target, nil)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "cancelled")

		// Verify the service was never called
		calls := mock.GetServiceCallsSince(snapshot)
		assert.Len(t, calls, 0, "Service should not be called when context is already cancelled")
	})
}

// TestClient_ApplicationLevelPingPong verifies that the client sends application-level
// JSON pings and properly handles pong responses to keep the connection alive.
// Home Assistant expects {"id": N, "type": "ping"} and responds with {"id": N, "type": "pong"}.
func TestClient_ApplicationLevelPingPong(t *testing.T) {
	t.Parallel()
	logger := testlogger.New()
	token := "test_token"

	// Track received pings
	var pingCount atomic.Int32
	var lastPingID atomic.Int32

	server := mockHAServer(t, func(conn *websocket.Conn) {
		standardAuthFlow(t, conn, token)

		// Read messages and respond to pings with pongs
		// The first message after auth may be a ping (immediate ping) or subscribe_events
		success := true
		subscribed := false
		for i := 0; i < 10; i++ {
			conn.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
			_, data, err := conn.ReadMessage()
			if err != nil {
				continue
			}

			// Check message type
			var msg struct {
				ID   int    `json:"id"`
				Type string `json:"type"`
			}
			if err := json.Unmarshal(data, &msg); err != nil {
				continue
			}

			if msg.Type == "ping" {
				pingCount.Add(1)
				lastPingID.Store(int32(msg.ID))

				// Send pong response (as HA would)
				conn.WriteJSON(Message{
					ID:   msg.ID,
					Type: "pong",
				})
			} else if msg.Type == "subscribe_events" && !subscribed {
				// Receive subscribe_events message
				conn.WriteJSON(Message{
					ID:      msg.ID,
					Type:    "result",
					Success: &success,
				})
				subscribed = true
			}
		}
	})
	defer server.Close()

	url := "ws" + strings.TrimPrefix(server.URL, "http")
	client := NewClient(url, token, logger)

	err := client.Connect()
	require.NoError(t, err)
	assert.True(t, client.IsConnected())

	// Wait briefly - with immediate ping on connect, we should see at least 1 ping
	time.Sleep(100 * time.Millisecond)

	// Verify we received at least 1 ping (the immediate ping)
	assert.GreaterOrEqual(t, pingCount.Load(), int32(1), "Should receive at least the immediate ping")

	client.Disconnect()
	assert.False(t, client.IsConnected())
}

// TestClient_PingMessageFormat verifies that the ping message has the correct JSON format
// expected by Home Assistant.
func TestClient_PingMessageFormat(t *testing.T) {
	t.Parallel()
	logger := testlogger.New()
	token := "test_token"

	// Channel to capture the ping message
	pingReceived := make(chan PingRequest, 1)

	server := mockHAServer(t, func(conn *websocket.Conn) {
		standardAuthFlow(t, conn, token)

		// Read messages - may receive ping before subscribe_events due to immediate ping
		success := true
		subscribed := false
		for i := 0; i < 50; i++ {
			conn.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
			_, data, err := conn.ReadMessage()
			if err != nil {
				continue
			}

			var msg struct {
				ID   int    `json:"id"`
				Type string `json:"type"`
			}
			if err := json.Unmarshal(data, &msg); err != nil {
				continue
			}

			if msg.Type == "ping" {
				var pingMsg PingRequest
				json.Unmarshal(data, &pingMsg)
				select {
				case pingReceived <- pingMsg:
				default:
				}
				// Send pong to keep connection alive
				conn.WriteJSON(Message{
					ID:   pingMsg.ID,
					Type: "pong",
				})
			} else if msg.Type == "subscribe_events" && !subscribed {
				conn.WriteJSON(Message{
					ID:      msg.ID,
					Type:    "result",
					Success: &success,
				})
				subscribed = true
			}
		}
	})
	defer server.Close()

	url := "ws" + strings.TrimPrefix(server.URL, "http")
	client := NewClient(url, token, logger)

	err := client.Connect()
	require.NoError(t, err)
	defer client.Disconnect()

	// With immediate ping on connect, we should receive a ping right away
	// Wait for the ping to be received and verify format
	select {
	case ping := <-pingReceived:
		assert.Equal(t, "ping", ping.Type)
		assert.Greater(t, ping.ID, 0, "Ping ID should be positive")
	case <-time.After(500 * time.Millisecond):
		t.Fatal("Timeout waiting for ping message")
	}
}

// TestClient_IsHealthy tests health tracking without needing WebSocket
func TestClient_IsHealthy(t *testing.T) {
	t.Parallel()
	logger := zap.NewNop()

	newConnectedClient := func() *Client {
		c := NewClient("ws://localhost", "token", logger)
		c.connMu.Lock()
		c.connected = true
		c.connMu.Unlock()
		return c
	}

	t.Run("unhealthy when disconnected", func(t *testing.T) {

		client := NewClient("ws://localhost", "token", logger)
		assert.False(t, client.IsHealthy())
	})

	t.Run("healthy with no service calls", func(t *testing.T) {

		client := newConnectedClient()
		assert.True(t, client.IsHealthy())
	})

	t.Run("healthy with successful service calls", func(t *testing.T) {

		client := newConnectedClient()
		for i := 0; i < 5; i++ {
			client.recordServiceResult(true)
		}
		assert.True(t, client.IsHealthy())
	})

	t.Run("unhealthy with majority failures", func(t *testing.T) {

		client := newConnectedClient()
		client.recordServiceResult(true)
		client.recordServiceResult(true)
		for i := 0; i < 4; i++ {
			client.recordServiceResult(false)
		}
		assert.False(t, client.IsHealthy())
	})

	t.Run("unhealthy at exactly 50% failures", func(t *testing.T) {

		client := newConnectedClient()
		for i := 0; i < 3; i++ {
			client.recordServiceResult(true)
			client.recordServiceResult(false)
		}
		assert.False(t, client.IsHealthy())
	})

	t.Run("healthy just below 50% failures", func(t *testing.T) {

		client := newConnectedClient()
		for i := 0; i < 4; i++ {
			client.recordServiceResult(true)
		}
		for i := 0; i < 3; i++ {
			client.recordServiceResult(false)
		}
		assert.True(t, client.IsHealthy())
	})

	t.Run("rolling window behavior", func(t *testing.T) {

		client := newConnectedClient()
		// Fill with failures
		for i := 0; i < healthWindowSize; i++ {
			client.recordServiceResult(false)
		}
		assert.False(t, client.IsHealthy())

		// Add enough successes to recover
		for i := 0; i < 6; i++ {
			client.recordServiceResult(true)
		}
		assert.True(t, client.IsHealthy())
	})
}

func TestDeadlineExtendingConn_ExtendsOnlyWhenArmed(t *testing.T) {
	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()

	conn := &deadlineExtendingConn{Conn: client, idle: time.Hour}
	go func() { _, _ = server.Write([]byte("a")) }()

	buf := make([]byte, 1)
	if _, err := conn.Read(buf); err != nil {
		t.Fatalf("read failed: %v", err)
	}
	// An unarmed conn leaves the deadline alone, so a read must time out immediately.
	_ = conn.SetReadDeadline(time.Now().Add(-time.Second))
	if _, err := conn.Read(buf); err == nil {
		t.Fatal("expected deadline error from unarmed conn")
	}

	// An armed conn pushes the deadline forward after bytes arrive.
	conn.armed.Store(true)
	_ = conn.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
	go func() { _, _ = server.Write([]byte("b")) }()
	if _, err := conn.Read(buf); err != nil {
		t.Fatalf("read failed: %v", err)
	}
	// Sleep is intentional: there is nothing to poll. We need wall-clock time to pass so
	// the original 50ms deadline expires, proving that the read above extended it.
	time.Sleep(100 * time.Millisecond)
	go func() { _, _ = server.Write([]byte("c")) }()
	if _, err := conn.Read(buf); err != nil {
		t.Fatalf("deadline was not extended: %v", err)
	}
}
