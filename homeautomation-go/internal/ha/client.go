package ha

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	"go.uber.org/zap"
)

// Application-level ping/pong keepalive constants.
// Home Assistant expects JSON pings ({"id": N, "type": "ping"}) and responds with pongs.
// WebSocket control frame pings are NOT sufficient - HA only resets its idle timeout
// on application-layer JSON activity. See: https://developers.home-assistant.io/docs/api/websocket/
const (
	// pingInterval is how often we send application-level JSON pings.
	// Set aggressively low (5s) because Tailscale DERP relays and some NATs
	// may timeout connections as early as 10-15 seconds of inactivity.
	// The previous value of 15s was too slow - connections were timing out at
	// exactly 10 seconds before the first ping could be sent.
	pingInterval = 5 * time.Second

	// pongWait is the max time the connection can be silent before we consider it dead.
	// The read deadline is extended on ANY successful message read (not just pongs),
	// so this is effectively "max time without any messages from Home Assistant".
	// Set to 3x pingInterval to tolerate network latency and brief HA pauses.
	pongWait = 15 * time.Second

	// writeWait is the time allowed to write a message (including pings).
	writeWait = 10 * time.Second
)

// Note: TCP keepalive constants (tcpKeepIdle, tcpKeepInterval, tcpKeepCount) are
// defined in tcp_keepalive.go and configured via syscalls for proper dead connection
// detection. The old net.Dialer.KeepAlive approach was insufficient because it doesn't
// set TCP_KEEPIDLE (time before first probe), which defaults to 2 hours on Linux.
// See: https://github.com/golang/go/issues/62254

// Retry constants for service calls
const (
	// maxRetries is the number of retry attempts for transient network errors.
	// With exponential backoff (500ms, 1s, 2s, 4s, 8s, 16s, 30s, 30s, 30s, 30s, 30s, 30s),
	// this provides approximately 3 minutes of retry coverage to handle
	// Home Assistant restarts which can take 1.5-2 minutes.
	maxRetries = 12

	// initialRetryDelay is the base delay before first retry
	initialRetryDelay = 500 * time.Millisecond

	// maxRetryDelay caps the exponential backoff
	maxRetryDelay = 30 * time.Second
)

// Health tracking constants
const (
	// healthWindowSize is the number of recent service call results to track
	healthWindowSize = 10

	// unhealthyThreshold is the failure rate above which the client is considered unhealthy
	unhealthyThreshold = 0.5

	// minResultsForHealth is the minimum number of results needed before declaring unhealthy
	minResultsForHealth = 3

	// entityEventQueueSize is the per-entity state_changed event buffer.
	// A full queue backpressures receiveMessages for that entity instead of
	// allowing later events to overtake earlier ones.
	entityEventQueueSize = 256
)

// HAClient defines the interface for Home Assistant WebSocket client
type HAClient interface {
	Connect() error
	Disconnect() error
	IsConnected() bool
	IsHealthy() bool
	GetState(entityID string) (*State, error)
	GetAllStates() ([]*State, error)
	CallService(ctx context.Context, domain, service string, data map[string]interface{}) error
	CallServiceWithResponse(ctx context.Context, domain, service string, data map[string]interface{}) (json.RawMessage, error)
	CallServiceWithTarget(ctx context.Context, domain, service string, target *ServiceTarget, data map[string]interface{}) error
	SubscribeStateChanges(entityID string, handler StateChangeHandler) (Subscription, error)
	// SubscribeEvents delivers events of one type other than state_changed, such as
	// lutron_caseta_button_event. Events of one type reach handlers in the order Home Assistant sent them.
	SubscribeEvents(eventType string, handler EventHandler) (Subscription, error)
	// SubscribeMQTT delivers MQTT messages on a topic filter through Home Assistant's mqtt/subscribe command.
	// Messages on one filter reach handlers in the order Home Assistant sent them.
	SubscribeMQTT(topic string, handler MQTTHandler) (Subscription, error)
	SetInputBoolean(name string, value bool) error
	SetInputNumber(name string, value float64) error
	SetInputText(name string, value string) error
	SendNotification(deviceName string, notification *Notification) error
	SendNotificationToMultiple(deviceNames []string, notification *Notification) error
	ClearNotification(deviceName, tag string) error
	SetReconnectCallback(cb func())
	GetReconnectCount() int
	GetDisconnectCount() int
	GetLastDisconnectTime() time.Time
	GetWriteTimeoutCount() int
	GetConnectionDuration() time.Duration
	GetDevices() ([]*Device, error)
	GetEntityRegistry() ([]*EntityRegistryEntry, error)
	// ReloadConfigEntry reloads a Home Assistant config entry by its entry ID.
	// Used to recover stale integrations (e.g., Bravia TV).
	ReloadConfigEntry(ctx context.Context, entryID string) error
	// GetCurrentUserID returns the ID of the Home Assistant user that owns the app's
	// access token (auth/current_user). State changes the app causes carry this ID in
	// their context, which lets a plugin tell the app's own changes from a person's.
	GetCurrentUserID() (string, error)
	// WaitForHandlers blocks until all in-flight event handler goroutines complete.
	// Used in tests to replace time.Sleep-based synchronization with deterministic waiting.
	WaitForHandlers()
}

// errConnectionClosed is returned when attempting to use a closed connection.
var errConnectionClosed = fmt.Errorf("connection is closed")

// managedConn wraps a WebSocket connection with lifecycle management.
// It provides thread-safe access and handles nil checks internally.
type managedConn struct {
	mu     sync.RWMutex
	conn   *websocket.Conn
	closed bool
}

// newManagedConn creates a new managed connection wrapper.
func newManagedConn(conn *websocket.Conn) *managedConn {
	return &managedConn{conn: conn}
}

// WriteJSON writes a JSON message to the connection.
// Returns errConnectionClosed if the connection is closed or nil.
func (m *managedConn) WriteJSON(v interface{}) error {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.closed || m.conn == nil {
		return errConnectionClosed
	}
	return m.conn.WriteJSON(v)
}

// WriteMessage writes a message to the connection.
// Returns errConnectionClosed if the connection is closed or nil.
func (m *managedConn) WriteMessage(messageType int, data []byte) error {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.closed || m.conn == nil {
		return errConnectionClosed
	}
	return m.conn.WriteMessage(messageType, data)
}

// ReadJSON reads a JSON message from the connection.
// Returns errConnectionClosed if the connection is closed or nil.
func (m *managedConn) ReadJSON(v interface{}) error {
	m.mu.RLock()
	conn := m.conn
	closed := m.closed
	m.mu.RUnlock()
	if closed || conn == nil {
		return errConnectionClosed
	}
	return conn.ReadJSON(v)
}

// SetReadDeadline sets the read deadline on the connection.
func (m *managedConn) SetReadDeadline(t time.Time) error {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.closed || m.conn == nil {
		return errConnectionClosed
	}
	return m.conn.SetReadDeadline(t)
}

// SetWriteDeadline sets the write deadline on the connection.
func (m *managedConn) SetWriteDeadline(t time.Time) error {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.closed || m.conn == nil {
		return errConnectionClosed
	}
	return m.conn.SetWriteDeadline(t)
}

// Close marks the connection as closed and closes the underlying connection.
func (m *managedConn) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil
	}
	m.closed = true
	if m.conn != nil {
		return m.conn.Close()
	}
	return nil
}

// IsClosed returns true if the connection has been closed.
func (m *managedConn) IsClosed() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.closed
}

// subscriberEntry holds a handler with its unique subscription ID
type subscriberEntry struct {
	subID   int
	handler StateChangeHandler
}

type entityEventJob struct {
	entityID string
	oldState *State
	newState *State
	entries  []subscriberEntry
}

// Client implements HAClient interface
//
// Lock ordering (to prevent deadlocks, always acquire in this order):
//  1. lifecycleMu - connect/disconnect lifecycle
//  2. connMu - connection state and metrics
//  3. ctxMu - context for cancellation
//  4. writeMu - websocket writes (also protects msgID to ensure ordered sends)
//  5. pendingMu - pending response channels
//  6. subsMu - subscribers
//  7. entityDispatchMu - per-entity event queues
//  8. nextSubIDMu - subscription ID counter
//  9. healthMu - health tracking (acquired last, never held while acquiring others)
//  10. stateCache.mu - leaf lock; may be taken under connMu, never held across I/O
//  11. mqttMu - leaf lock; may be taken under writeMu, never held across I/O
//
// Note: msgIDMu has been eliminated; msgID is now protected by writeMu to ensure
// message IDs are allocated and sent atomically, preventing out-of-order sends.
//
// Note: metricsMu has been consolidated into connMu since both protect
// connection-related state. This reduces mutex count and simplifies lock ordering.
type Client struct {
	url       string
	token     string
	logger    *zap.Logger
	conn      *managedConn // Thread-safe connection wrapper
	connected bool
	connMu    sync.RWMutex // Protects connected, conn, reconnect, and connection metrics
	// Serializes Connect and Disconnect while allowing receiveMessages to take connMu during teardown.
	lifecycleMu sync.Mutex

	// Connection metrics (protected by connMu)
	disconnectCount    int       // Total number of disconnections
	lastDisconnectTime time.Time // When the last disconnect occurred
	writeTimeoutCount  int       // Number of write timeouts detected
	connectedAt        time.Time // When the current connection was established

	msgID             int // Protected by writeMu (not separate mutex) to ensure atomic ID+send
	pending           map[int]chan Message
	pendingMu         sync.Mutex
	subscribers       map[string][]subscriberEntry
	subsMu            sync.RWMutex
	entityDispatchMu  sync.Mutex
	entityEventQueues map[string]chan entityEventJob
	// Subscriptions to event types other than state_changed. See events.go.
	eventSubs        map[string][]eventSubscriberEntry
	eventServerTypes map[string]bool // types subscribed on the current connection
	eventSubsMu      sync.Mutex
	eventQueues      map[string]chan customEventJob // guarded by entityDispatchMu
	// MQTT subscriptions through mqtt/subscribe. See mqtt.go.
	mqttSubs         map[string][]mqttSubscriberEntry
	mqttServerTopics map[string]bool         // topic filters subscribed on the current connection
	mqttTopicByMsgID map[int]string          // subscribe message ID -> topic filter, for the current connection
	mqttMu           sync.Mutex              // leaf lock; may be taken under writeMu
	mqttQueues       map[string]chan mqttJob // guarded by entityDispatchMu
	// hasConnected is true once Connect has succeeded. Guarded by lifecycleMu.
	hasConnected bool
	nextSubID    int
	nextSubIDMu  sync.Mutex
	ctx          context.Context
	cancel       context.CancelFunc
	ctxMu        sync.RWMutex // Protects ctx and cancel
	reconnect    bool
	writeMu      sync.Mutex // Protects websocket writes AND msgID counter

	// Ping goroutine lifecycle management
	pingCancel  context.CancelFunc // Cancels the ping goroutine; protected by connMu
	receiveDone chan struct{}      // Closed when the current receiveMessages goroutine exits; protected by connMu

	// Reconnect callback (called after successful reconnection)
	onReconnect   func()
	onReconnectMu sync.RWMutex

	// Reconnect metrics for observability
	reconnectCount   int
	reconnectCountMu sync.RWMutex

	// Health tracking for service calls (rolling window)
	healthMu      sync.RWMutex
	recentResults []bool // circular buffer: true=success, false=failure
	resultIndex   int    // next write position in circular buffer
	resultCount   int    // how many results recorded (up to healthWindowSize)

	// handlerCount tracks the number of in-flight handlers using atomic operations.
	// This replaces WaitGroup to avoid Add/Wait races detected by the race detector.
	handlerCount atomic.Int64

	// processedEvents counts fully-processed state_changed events (all handler
	// goroutines for the event have completed). Used by WaitForHandlers to
	// detect when new events have been processed since the last check.
	processedEvents atomic.Int64

	// eventProcessed is signaled after each state_changed event's handlers
	// complete, allowing WaitForHandlers to wake up without polling.
	eventProcessed chan struct{}

	// stateCache serves GetState from memory while it is valid. Its zero value
	// is a disconnected cache. See state_cache.go for the invalidation rules.
	stateCache stateCache
}

func (c *Client) clearSubscribers() {
	c.subsMu.Lock()
	defer c.subsMu.Unlock()

	if len(c.subscribers) == 0 {
		c.subscribers = make(map[string][]subscriberEntry)
		return
	}

	c.subscribers = make(map[string][]subscriberEntry)
}

// resetContext cancels the current context and creates a new one.
// This function acquires ctxMu internally - callers should NOT hold ctxMu.
// Safe to call while holding connMu (follows lock ordering).
func (c *Client) resetContext() {
	c.ctxMu.Lock()
	defer c.ctxMu.Unlock()
	if c.cancel != nil {
		c.cancel()
	}
	c.ctx, c.cancel = context.WithCancel(context.Background())
}

// NewClient creates a new Home Assistant WebSocket client
func NewClient(url, token string, logger *zap.Logger) *Client {
	ctx, cancel := context.WithCancel(context.Background())
	return &Client{
		url:               url,
		token:             token,
		logger:            logger,
		pending:           make(map[int]chan Message),
		subscribers:       make(map[string][]subscriberEntry),
		entityEventQueues: make(map[string]chan entityEventJob),
		eventSubs:         make(map[string][]eventSubscriberEntry),
		eventServerTypes:  make(map[string]bool),
		eventQueues:       make(map[string]chan customEventJob),
		mqttSubs:          make(map[string][]mqttSubscriberEntry),
		mqttServerTopics:  make(map[string]bool),
		mqttTopicByMsgID:  make(map[int]string),
		mqttQueues:        make(map[string]chan mqttJob),
		ctx:               ctx,
		cancel:            cancel,
		reconnect:         true,
		recentResults:     make([]bool, healthWindowSize),
		eventProcessed:    make(chan struct{}, 256),
	}
}

// Connect establishes WebSocket connection and authenticates
func (c *Client) Connect() error {
	c.lifecycleMu.Lock()
	defer c.lifecycleMu.Unlock()

	c.connMu.Lock()

	if c.connected {
		c.connMu.Unlock()
		return fmt.Errorf("already connected")
	}

	// Cancel any existing ping goroutine from a previous connection
	if c.pingCancel != nil {
		c.pingCancel()
		c.pingCancel = nil
	}

	// Reset message ID counter for new connection
	// Each WebSocket session expects message IDs to start from 1
	// Protected by writeMu for consistency, though not strictly needed during Connect
	c.writeMu.Lock()
	c.msgID = 0
	c.writeMu.Unlock()

	// Connect to WebSocket with proper TCP keepalive configuration.
	// We use syscalls to configure TCP_KEEPIDLE, TCP_KEEPINTVL, and TCP_KEEPCNT
	// because Go's net.Dialer.KeepAlive only sets the interval but NOT the idle time
	// before the first probe (TCP_KEEPIDLE defaults to 2 hours on Linux).
	// See: https://github.com/golang/go/issues/62254
	var dialedConn *deadlineExtendingConn
	dialer := websocket.Dialer{
		NetDialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			d := net.Dialer{}
			conn, err := d.DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}

			// Configure aggressive TCP keepalive using syscalls
			// This detects dead connections in ~25 seconds (10s idle + 5s * 3 probes)
			if err := setTCPKeepAlive(conn, tcpKeepIdle, tcpKeepInterval, tcpKeepCount); err != nil {
				c.logger.Warn("Failed to set TCP keepalive (non-fatal)", zap.Error(err))
				// Continue anyway - better to connect without optimal keepalive
				// than fail completely
			}

			// Wrap after the keepalive call, which needs the raw *net.TCPConn.
			wrapped := &deadlineExtendingConn{Conn: conn, idle: pongWait}
			dialedConn = wrapped
			return wrapped, nil
		},
		HandshakeTimeout: 45 * time.Second,
	}
	rawConn, _, err := dialer.Dial(c.url, nil)
	if err != nil {
		c.connMu.Unlock()
		return fmt.Errorf("failed to connect to WebSocket: %w", err)
	}

	// Arm only after the handshake, so it keeps its own HandshakeTimeout deadline.
	if dialedConn != nil {
		dialedConn.armed.Store(true)
	}

	// Wrap connection with lifecycle management
	c.conn = newManagedConn(rawConn)

	// Record connection time for duration tracking (protected by connMu, already held)
	c.connectedAt = time.Now()

	c.logger.Debug("WebSocket connected with TCP keepalive enabled",
		zap.Duration("tcp_keep_idle", tcpKeepIdle),
		zap.Duration("tcp_keep_interval", tcpKeepInterval),
		zap.Int("tcp_keep_count", tcpKeepCount))

	// Receive auth_required message
	var authRequired Message
	if err := c.conn.ReadJSON(&authRequired); err != nil {
		c.conn.Close()
		c.connMu.Unlock()
		return fmt.Errorf("failed to read auth_required: %w", err)
	}

	if authRequired.Type != "auth_required" {
		c.conn.Close()
		c.connMu.Unlock()
		return fmt.Errorf("expected auth_required, got %s", authRequired.Type)
	}

	// Send authentication
	authMsg := AuthMessage{
		Type:        "auth",
		AccessToken: c.token,
	}
	c.writeMu.Lock()
	err = c.conn.WriteJSON(authMsg)
	c.writeMu.Unlock()

	if err != nil {
		c.conn.Close()
		c.connMu.Unlock()
		return fmt.Errorf("failed to send auth: %w", err)
	}

	// Receive auth response
	var authResponse Message
	if err := c.conn.ReadJSON(&authResponse); err != nil {
		c.conn.Close()
		c.connMu.Unlock()
		return fmt.Errorf("failed to read auth response: %w", err)
	}

	if authResponse.Type == "auth_invalid" {
		c.conn.Close()
		c.connMu.Unlock()
		return fmt.Errorf("authentication failed: invalid token")
	}

	if authResponse.Type != "auth_ok" {
		c.conn.Close()
		c.connMu.Unlock()
		return fmt.Errorf("expected auth_ok, got %s", authResponse.Type)
	}

	c.resetContext()
	c.connected = true
	c.reconnect = true
	c.resetEventServerTypes()
	c.resetMQTTServerTopics()
	// Fence the cache to this connection before any of its events are read. The
	// subscription below can only make the cache seedable within this epoch.
	cacheEpoch, _, _ := c.stateCache.invalidate(cacheDisconnected)
	c.logger.Info("Connected to Home Assistant")

	// Set up keepalive with application-level pings
	// Set initial read deadline - will be extended when we receive pong responses
	c.conn.SetReadDeadline(time.Now().Add(pongWait))

	// Create a fresh context for the ping goroutine
	// This ensures the ping goroutine is properly cancelled on disconnect/reconnect
	pingCtx, pingCancel := context.WithCancel(context.Background())
	c.pingCancel = pingCancel

	// Start background ping sender with explicit connection and context
	// This eliminates races where the goroutine captures a stale connection reference
	conn := c.conn
	go c.sendPings(pingCtx, conn)

	// Start background message receiver
	receiveDone := make(chan struct{})
	c.receiveDone = receiveDone
	go c.receiveMessages(receiveDone)

	// Release lock before calling subscribeToStateChanges to avoid deadlock
	c.connMu.Unlock()

	// Subscribe to state_changed events
	if err := c.subscribeToStateChanges(); err != nil {
		c.logger.Warn("Failed to subscribe to state changes; state cache disabled for this connection",
			zap.Error(err))
	} else if c.stateCache.markSubscribed(cacheEpoch) {
		c.logger.Debug("State cache ready to seed on first GetState")
	}

	c.subscribeRegisteredEvents()
	c.subscribeRegisteredMQTT(c.hasConnected)
	c.hasConnected = true

	return nil
}

// Disconnect closes the WebSocket connection
func (c *Client) Disconnect() error {
	c.lifecycleMu.Lock()
	defer c.lifecycleMu.Unlock()

	c.connMu.Lock()

	if !c.connected {
		// Safe to skip <-receiveDone: receiveMessages only runs while connected, and
		// handleDisconnect (the only path that exits receiveMessages) sets connected=false
		// under connMu before returning, so this branch cannot race with handleEvent.
		c.connMu.Unlock()
		return nil
	}

	c.reconnect = false

	// Cancel ping goroutine first to prevent it from using the closing connection
	if c.pingCancel != nil {
		c.pingCancel()
		c.pingCancel = nil
	}

	// Cancel context
	c.ctxMu.Lock()
	c.cancel()
	c.ctxMu.Unlock()

	c.connected = false
	c.invalidateStateCache("client disconnect")

	if c.conn != nil {
		// Send close message (protected by writeMu)
		c.writeMu.Lock()
		c.conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))
		c.writeMu.Unlock()

		c.conn.Close()
		c.conn = nil
	}

	receiveDone := c.receiveDone
	c.receiveDone = nil
	c.connMu.Unlock()

	// Wait for receiveMessages to stop before closing entity queues. Otherwise
	// handleEvent can still be sending to a per-entity queue while teardown closes it.
	if receiveDone != nil {
		<-receiveDone
	}

	c.clearSubscribers()
	c.clearEventSubscribers()
	c.clearMQTTSubscribers()

	// Close entity queue channels so processEntityEventQueue goroutines exit.
	c.entityDispatchMu.Lock()
	for _, ch := range c.entityEventQueues {
		close(ch)
	}
	c.entityEventQueues = make(map[string]chan entityEventJob)
	for _, ch := range c.eventQueues {
		close(ch)
	}
	c.eventQueues = make(map[string]chan customEventJob)
	for _, ch := range c.mqttQueues {
		close(ch)
	}
	c.mqttQueues = make(map[string]chan mqttJob)
	c.entityDispatchMu.Unlock()

	c.logger.Info("Disconnected from Home Assistant")
	return nil
}

// IsConnected returns true if client is connected
func (c *Client) IsConnected() bool {
	c.connMu.RLock()
	defer c.connMu.RUnlock()
	return c.connected
}

// recordServiceResult records the result of a service call for health tracking.
// Uses a circular buffer to track the last healthWindowSize results.
func (c *Client) recordServiceResult(success bool) {
	c.healthMu.Lock()
	defer c.healthMu.Unlock()

	c.recentResults[c.resultIndex] = success
	c.resultIndex = (c.resultIndex + 1) % healthWindowSize
	if c.resultCount < healthWindowSize {
		c.resultCount++
	}
}

// IsHealthy returns true if the client is connected and service calls are succeeding.
// Returns false if disconnected or if more than 50% of recent service calls failed.
// Requires at least minResultsForHealth results before declaring unhealthy.
func (c *Client) IsHealthy() bool {
	if !c.IsConnected() {
		return false
	}

	c.healthMu.RLock()
	defer c.healthMu.RUnlock()

	// Not enough data to determine health - assume healthy
	if c.resultCount < minResultsForHealth {
		return true
	}

	// Count failures in the tracked results
	failures := 0
	for i := 0; i < c.resultCount; i++ {
		if !c.recentResults[i] {
			failures++
		}
	}

	failureRate := float64(failures) / float64(c.resultCount)
	return failureRate < unhealthyThreshold
}

// SetReconnectCallback registers a callback to be invoked after successful reconnection.
// This allows callers to perform actions like state resynchronization after connection recovery.
// The callback is invoked asynchronously to avoid blocking the reconnection loop.
func (c *Client) SetReconnectCallback(cb func()) {
	c.onReconnectMu.Lock()
	defer c.onReconnectMu.Unlock()
	c.onReconnect = cb
}

// GetReconnectCount returns the number of successful reconnections since client creation.
// This metric is useful for monitoring connection stability.
func (c *Client) GetReconnectCount() int {
	c.reconnectCountMu.RLock()
	defer c.reconnectCountMu.RUnlock()
	return c.reconnectCount
}

// GetDisconnectCount returns the number of disconnections since client creation.
func (c *Client) GetDisconnectCount() int {
	c.connMu.RLock()
	defer c.connMu.RUnlock()
	return c.disconnectCount
}

// GetLastDisconnectTime returns when the last disconnect occurred.
// Returns zero time if no disconnects have occurred.
func (c *Client) GetLastDisconnectTime() time.Time {
	c.connMu.RLock()
	defer c.connMu.RUnlock()
	return c.lastDisconnectTime
}

// GetWriteTimeoutCount returns the number of write timeouts detected.
// Write timeouts indicate the connection is stale and trigger reconnection.
func (c *Client) GetWriteTimeoutCount() int {
	c.connMu.RLock()
	defer c.connMu.RUnlock()
	return c.writeTimeoutCount
}

// GetConnectionDuration returns how long the current connection has been active.
// Returns 0 if not currently connected.
func (c *Client) GetConnectionDuration() time.Duration {
	c.connMu.RLock()
	defer c.connMu.RUnlock()

	if !c.connected {
		return 0
	}

	if c.connectedAt.IsZero() {
		return 0
	}
	return time.Since(c.connectedAt)
}

// WaitForHandlers blocks until all in-flight event handler goroutines complete.
// This is used in tests to deterministically wait for state change propagation
// instead of using time.Sleep. In production code, this is a no-op concern since
// handlers are fire-and-forget.
//
// The method first drains any already-in-flight handlers, then waits briefly for
// any pending WebSocket messages to be received and their handlers spawned, and
// finally drains those handlers too. This two-phase approach handles the async
// gap between server.SetState() writing to the WebSocket and the client goroutine
// reading and processing the message.
func (c *Client) WaitForHandlers() {
	// Phase 1: Wait for any handlers that are already in flight
	for c.handlerCount.Load() > 0 {
		time.Sleep(100 * time.Microsecond)
	}

	// Phase 2: Wait for pending WebSocket events to be received and processed.
	// After Phase 1 completes, there may be WebSocket messages in the buffer
	// that haven't been read yet. We wait for the next event to complete,
	// with a short timeout in case there are no pending events.
	// Use 5ms as a short timeout — tests should use polling/condition-based
	// waits rather than relying on a generous WaitForHandlers timeout.
	snapshot := c.processedEvents.Load()
	timer := time.NewTimer(5 * time.Millisecond)
	defer timer.Stop()
	for {
		select {
		case <-c.eventProcessed:
			// An event was processed. Check if it's new since our snapshot.
			if c.processedEvents.Load() > snapshot {
				// New events were processed. Drain any remaining handlers.
				for c.handlerCount.Load() > 0 {
					time.Sleep(100 * time.Microsecond)
				}
				return
			}
		case <-timer.C:
			// No new events within timeout — nothing pending
			return
		}
	}
}

func (c *Client) processEntityEventQueue(queue <-chan entityEventJob) {
	for job := range queue {
		var eventWg sync.WaitGroup
		for _, entry := range job.entries {
			eventWg.Add(1)
			go func(h StateChangeHandler) {
				defer c.handlerCount.Add(-1)
				defer eventWg.Done()
				h(job.entityID, job.oldState, job.newState)
			}(entry.handler)
		}

		eventWg.Wait()
		c.signalEventProcessed()
	}
}

func (c *Client) signalEventProcessed() {
	c.processedEvents.Add(1)
	if c.eventProcessed == nil {
		return
	}

	select {
	case c.eventProcessed <- struct{}{}:
	default:
	}
}

// nextMsgID returns the next message ID.
// IMPORTANT: Caller must hold writeMu to ensure atomic ID allocation + send.
func (c *Client) nextMsgID() int {
	c.msgID++
	return c.msgID
}

// sendMessage sends a message and waits for response.
// The message ID is assigned atomically with the send to prevent out-of-order delivery.
// This fixes the race condition where goroutines could get sequential IDs but send them
// out of order, causing Home Assistant to return "id_reuse" errors.
func (c *Client) sendMessage(msg interface{}) (*Message, error) {
	// Capture connection reference while holding the lock to prevent race with Disconnect().
	// Invariant: connected == true implies conn != nil (enforced by Connect/Disconnect).
	c.connMu.RLock()
	if !c.connected {
		c.connMu.RUnlock()
		return nil, fmt.Errorf("not connected")
	}
	conn := c.conn
	c.connMu.RUnlock()

	// Get context for cancellation check
	c.ctxMu.RLock()
	ctx := c.ctx
	c.ctxMu.RUnlock()

	// Create response channel (created before locking writeMu to minimize lock hold time)
	respChan := make(chan Message, 1)

	// CRITICAL: Hold writeMu from ID generation through send to ensure messages are
	// sent in ID order. This prevents the race where:
	//   1. Goroutine A gets ID 100
	//   2. Goroutine B gets ID 101
	//   3. Goroutine B sends ID 101 first
	//   4. Goroutine A sends ID 100 -> HA returns "id_reuse" error
	c.writeMu.Lock()

	// Generate message ID while holding writeMu
	msgID := c.nextMsgID()

	// Assign ID to the message
	switch m := msg.(type) {
	case *CallServiceRequest:
		m.ID = msgID
	case *GetStatesRequest:
		m.ID = msgID
	case *SubscribeEventsRequest:
		m.ID = msgID
	case *PingRequest:
		m.ID = msgID
	case *DeviceRegistryListRequest:
		m.ID = msgID
	case *EntityRegistryListRequest:
		m.ID = msgID
	case *ConfigEntryReloadRequest:
		m.ID = msgID
	case *CurrentUserRequest:
		m.ID = msgID
	case *MQTTSubscribeRequest:
		m.ID = msgID
		c.registerMQTTMsgID(msgID, m.Topic)
	default:
		c.writeMu.Unlock()
		return nil, fmt.Errorf("unsupported message type")
	}

	// Register response channel before sending (still holding writeMu)
	c.pendingMu.Lock()
	c.pending[msgID] = respChan
	c.pendingMu.Unlock()

	// Send message while still holding writeMu
	err := conn.WriteJSON(msg)
	c.writeMu.Unlock()

	// Clean up on exit
	defer func() {
		c.pendingMu.Lock()
		delete(c.pending, msgID)
		c.pendingMu.Unlock()
	}()

	if err != nil {
		// If write failed with timeout, the connection is likely dead.
		// Close it immediately to trigger reconnection rather than waiting
		// for the next ping or accumulating more failed retries.
		if strings.Contains(err.Error(), "i/o timeout") {
			c.connMu.Lock()
			c.writeTimeoutCount++
			timeoutNum := c.writeTimeoutCount
			c.connMu.Unlock()
			c.logger.Warn("Write timeout detected, closing connection to trigger reconnect",
				zap.Error(err), zap.Int("timeout_number", timeoutNum))
			conn.Close()
		}
		return nil, fmt.Errorf("failed to send message: %w", err)
	}

	// Wait for response with timeout.
	// This timeout (10s) is intentionally slightly higher than Home Assistant's
	// internal timeout for Sonos operations (9.5s), allowing HA to return errors
	// rather than having the Go client timeout first.
	select {
	case resp := <-respChan:
		if resp.Success != nil && !*resp.Success {
			if resp.Error != nil {
				return nil, fmt.Errorf("HA error: %s - %s", resp.Error.Code, resp.Error.Message)
			}
			return nil, fmt.Errorf("request failed")
		}
		return &resp, nil
	case <-time.After(10 * time.Second):
		return nil, fmt.Errorf("timeout waiting for response")
	case <-ctx.Done():
		return nil, fmt.Errorf("client disconnected")
	}
}

// receiveMessages handles incoming messages in the background.
// Called from Connect() after connection is established, so conn is guaranteed non-nil.
func (c *Client) receiveMessages(done chan struct{}) {
	defer close(done)

	// Capture context reference - replaced on reconnect, so we capture once at start.
	// When cancelled (by Disconnect or resetContext), we exit gracefully.
	c.ctxMu.RLock()
	ctx := c.ctx
	c.ctxMu.RUnlock()

	// Capture connection reference to avoid race with Disconnect setting c.conn = nil.
	// This goroutine is spawned from Connect() which guarantees conn != nil at this point.
	c.connMu.RLock()
	conn := c.conn
	c.connMu.RUnlock()

	for {
		// Check if context is cancelled before blocking on read
		select {
		case <-ctx.Done():
			return
		default:
		}

		var msg Message
		if err := conn.ReadJSON(&msg); err != nil {
			c.logger.Error("Failed to read message", zap.Error(err))
			c.handleDisconnect()
			return
		}

		// Extend read deadline on ANY successful read, not just pongs.
		// This prevents timeouts when we're receiving lots of state_changed events
		// but a pong response is delayed due to network latency.
		// The connection is clearly alive if we're receiving any messages.
		conn.SetReadDeadline(time.Now().Add(pongWait))

		// Handle pong responses (no special action needed since we already extended deadline)
		if msg.Type == "pong" {
			continue
		}

		// Handle event messages
		if msg.Type == "event" {
			c.handleEvent(&msg)
			continue
		}

		// Route response to waiting goroutine
		if msg.ID > 0 {
			c.pendingMu.Lock()
			if ch, ok := c.pending[msg.ID]; ok {
				select {
				case ch <- msg:
				default:
					c.logger.Warn("Response channel full", zap.Int("msg_id", msg.ID))
				}
			}
			c.pendingMu.Unlock()
		}
	}
}

// handleEvent processes event messages
func (c *Client) handleEvent(msg *Message) {
	if msg.Event == nil {
		return
	}

	if c.handleMQTTEvent(msg) {
		return
	}

	if msg.Event.EventType != "state_changed" {
		c.dispatchEvent(msg.Event)
		return
	}

	var eventData StateChangedEvent
	if err := json.Unmarshal(msg.Event.Data, &eventData); err != nil {
		c.logger.Error("Failed to unmarshal state_changed event", zap.Error(err))
		// The cache may now be missing this change, so stop trusting it.
		if prev, changed := c.stateCache.markUnseeded(); changed {
			c.logger.Warn("State cache invalidated",
				zap.String("reason", "undecodable state_changed event"),
				zap.String("previous_status", prev.String()))
		}
		return
	}

	// Update the cache for every event, before subscribers are queued, so a
	// handler that calls GetState for this entity sees the new value.
	c.stateCache.applyEvent(eventData.EntityID, eventData.NewState)

	// Notify subscribers
	c.subsMu.RLock()
	entries := append([]subscriberEntry(nil), c.subscribers[eventData.EntityID]...)
	c.subsMu.RUnlock()

	// Queue handlers by entity so successive events for the same entity are
	// processed FIFO while still allowing different entities to run in parallel.
	// The queue worker invokes handlers asynchronously so receiveMessages can
	// continue reading responses for handlers that call back into HA.
	if len(entries) == 0 {
		return
	}

	// The cache now holds eventData.NewState, so handlers get their own copy.
	newState := cloneState(eventData.NewState)

	for range entries {
		c.handlerCount.Add(1)
	}

	// Hold entityDispatchMu across lookup and send to prevent a race with Disconnect,
	// which closes queue channels under the same lock. A non-blocking send avoids
	// blocking receiveMessages when the queue is full (which would deadlock if a
	// queued handler awaits a HA response that receiveMessages needs to deliver).
	c.entityDispatchMu.Lock()
	queue, ok := c.entityEventQueues[eventData.EntityID]
	if !ok {
		queue = make(chan entityEventJob, entityEventQueueSize)
		c.entityEventQueues[eventData.EntityID] = queue
		go c.processEntityEventQueue(queue)
	}
	select {
	case queue <- entityEventJob{
		entityID: eventData.EntityID,
		oldState: eventData.OldState,
		newState: newState,
		entries:  entries,
	}:
	default:
		for range entries {
			c.handlerCount.Add(-1)
		}
		c.logger.Warn("entity event queue full, dropping event", zap.String("entity_id", eventData.EntityID))
	}
	c.entityDispatchMu.Unlock()
}

// handleDisconnect handles connection loss
func (c *Client) handleDisconnect() {
	c.connMu.Lock()
	wasConnected := c.connected
	c.connected = false
	// Invalidate before attemptReconnect is started below, so no reconnect can
	// complete while the cache still claims to be valid.
	c.invalidateStateCache("connection lost")

	// Cancel ping goroutine to prevent it from using the closing connection
	if c.pingCancel != nil {
		c.pingCancel()
		c.pingCancel = nil
	}

	// Close the old connection to allow Home Assistant to accept new connections.
	// Without this, HA may reject reconnection attempts with "bad handshake" because
	// the old WebSocket connection is still considered active on HA's side.
	if c.conn != nil {
		c.conn.Close()
		c.conn = nil
	}

	// Only log and count if we were actually connected (avoid duplicate disconnect handling)
	if !wasConnected {
		c.connMu.Unlock()
		return
	}

	// Update disconnect metrics (protected by connMu, already held)
	c.disconnectCount++
	c.lastDisconnectTime = time.Now()
	disconnectNum := c.disconnectCount
	shouldReconnect := c.reconnect
	c.connMu.Unlock()

	c.logger.Warn("Connection lost", zap.Int("disconnect_number", disconnectNum))

	if !shouldReconnect {
		return
	}

	// Attempt to reconnect with exponential backoff
	go c.attemptReconnect()
}

// attemptReconnect tries to reconnect with exponential backoff
func (c *Client) attemptReconnect() {
	backoff := time.Second
	maxBackoff := 30 * time.Second

	for {
		// Get context for cancellation check
		c.ctxMu.RLock()
		ctx := c.ctx
		c.ctxMu.RUnlock()

		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}

		c.logger.Info("Attempting to reconnect...")

		if err := c.Connect(); err != nil {
			c.logger.Error("Reconnection failed", zap.Error(err))
			backoff *= 2
			if backoff > maxBackoff {
				backoff = maxBackoff
			}
			continue
		}

		// Increment reconnect count for observability
		c.reconnectCountMu.Lock()
		c.reconnectCount++
		reconnectNum := c.reconnectCount
		c.reconnectCountMu.Unlock()

		c.logger.Info("Reconnected successfully", zap.Int("reconnect_number", reconnectNum))

		// Invoke reconnect callback asynchronously to avoid blocking the reconnect loop
		c.onReconnectMu.RLock()
		cb := c.onReconnect
		c.onReconnectMu.RUnlock()

		if cb != nil {
			go func() {
				c.logger.Info("Invoking reconnect callback for state reconciliation")
				cb()
			}()
		}

		return
	}
}

// sendPings sends periodic application-level JSON pings to keep the connection alive.
// Home Assistant expects {"id": N, "type": "ping"} messages and responds with {"id": N, "type": "pong"}.
// WebSocket control frame pings are NOT sufficient - HA only resets its idle timeout on application-layer activity.
// See: https://developers.home-assistant.io/docs/api/websocket/
//
// The context and connection are passed explicitly to ensure clean goroutine lifecycle:
// - When the context is cancelled (on disconnect/reconnect), this goroutine exits cleanly
// - The connection reference is captured at startup, eliminating races with stale references
func (c *Client) sendPings(ctx context.Context, conn *managedConn) {
	// CRITICAL: Send an immediate ping right after connection to establish
	// application-layer activity. Without this, the first ping would only
	// come after pingInterval (5s), but NATs and DERP relays may timeout
	// the connection faster than that during the initial state sync.
	if err := c.sendImmediatePing(conn); err != nil {
		c.logger.Warn("Failed to send initial ping, closing connection", zap.Error(err))
		conn.Close()
		return
	}

	ticker := time.NewTicker(pingInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			// Check if connection is closed before attempting ping
			if conn.IsClosed() {
				return
			}

			if err := c.sendImmediatePing(conn); err != nil {
				c.logger.Warn("Failed to send application ping, closing connection", zap.Error(err))
				// Close the connection to immediately unblock receiveMessages,
				// which will call handleDisconnect() to trigger reconnection.
				// This is faster than waiting for the read deadline to expire.
				conn.Close()
				return
			}
		}
	}
}

// sendImmediatePing sends an application-level JSON ping immediately.
// Returns an error if the ping fails to send.
func (c *Client) sendImmediatePing(conn *managedConn) error {
	if conn == nil || conn.IsClosed() {
		return errConnectionClosed
	}
	c.writeMu.Lock()
	msgID := c.nextMsgID()
	pingReq := PingRequest{
		ID:   msgID,
		Type: "ping",
	}
	conn.SetWriteDeadline(time.Now().Add(writeWait))
	err := conn.WriteJSON(pingReq)
	c.writeMu.Unlock()

	if err != nil {
		return err
	}
	c.logger.Debug("Application ping sent successfully", zap.Int("id", msgID))
	return nil
}

// subscribeToStateChanges subscribes to all state_changed events
func (c *Client) subscribeToStateChanges() error {
	req := &SubscribeEventsRequest{
		Type:      "subscribe_events",
		EventType: "state_changed",
	}

	_, err := c.sendMessage(req)
	return err
}

// GetState retrieves the state of an entity.
//
// While the state cache is valid the answer comes from memory with no round
// trip. Otherwise the first caller seeds the cache with a get_states request,
// concurrent callers wait for that seed, and if the cache still is not valid
// they fall back to a live get_states as before. The returned State is a copy
// the caller may modify.
func (c *Client) GetState(entityID string) (*State, error) {
	if state, ok, err := c.getCachedState(entityID); ok {
		return state, err
	}

	epoch, done, owner := c.stateCache.beginSeed()
	if owner {
		start := time.Now()
		states, err := c.fetchAllStates()
		applied, merged := c.stateCache.finishSeed(epoch, done, states, err)
		switch {
		case applied:
			c.logger.Info("State cache seeded",
				zap.Int("entities", len(states)),
				zap.Int("events_during_seed", merged),
				zap.Duration("duration", time.Since(start)))
			if state, ok, err := c.getCachedState(entityID); ok {
				return state, err
			}
		case err != nil:
			c.logger.Warn("State cache seed failed; will retry on next GetState", zap.Error(err))
		}
		c.stateCache.fallbacks.Add(1)
		if err != nil {
			return nil, err
		}
		return findState(states, entityID)
	}

	if done != nil {
		// Another caller is seeding. Its request is bounded by sendMessage's
		// timeout and finishSeed always closes done.
		<-done
	}
	// Re-check cache in both paths where beginSeed returns done==nil:
	// common case (cacheValid — beginSeed returns immediately) and race window
	// (warming→valid transition between our initial miss and beginSeed).
	if state, ok, err := c.getCachedState(entityID); ok {
		return state, err
	}

	c.stateCache.fallbacks.Add(1)
	states, err := c.fetchAllStates()
	if err != nil {
		return nil, err
	}
	return findState(states, entityID)
}

// getCachedState answers from the state cache. ok is false when the cache is
// not valid and the caller must fetch live instead.
func (c *Client) getCachedState(entityID string) (*State, bool, error) {
	state, exists, ok := c.stateCache.lookup(entityID)
	if !ok {
		return nil, false, nil
	}
	c.stateCache.hits.Add(1)
	if !exists {
		return nil, true, fmt.Errorf("entity %s not found: %w", entityID, ErrEntityNotFound)
	}
	return state, true, nil
}

// findState returns the state for entityID from a get_states result.
func findState(states []*State, entityID string) (*State, error) {
	for _, state := range states {
		if state.EntityID == entityID {
			return state, nil
		}
	}
	return nil, fmt.Errorf("entity %s not found: %w", entityID, ErrEntityNotFound)
}

// invalidateStateCache marks the cache disconnected and logs if it held data.
func (c *Client) invalidateStateCache(reason string) {
	_, prev, dropped := c.stateCache.invalidate(cacheDisconnected)
	if prev == cacheValid || prev == cacheWarming {
		c.logger.Info("State cache invalidated",
			zap.String("reason", reason),
			zap.String("previous_status", prev.String()),
			zap.Int("entities_dropped", dropped))
	}
}

// StateCacheStats returns the state cache's status and hit/fallback counters.
func (c *Client) StateCacheStats() StateCacheStats {
	return c.stateCache.stats()
}

// GetAllStates retrieves all entity states with a live get_states request.
//
// It deliberately does not use the state cache. Callers such as
// state.Manager.SyncFromHA run it after a reconnect to resynchronize, possibly
// before the cache is re-seeded, and expect a fresh view of HA.
func (c *Client) GetAllStates() ([]*State, error) {
	return c.fetchAllStates()
}

// fetchAllStates sends get_states and decodes the result.
func (c *Client) fetchAllStates() ([]*State, error) {
	req := &GetStatesRequest{
		Type: "get_states",
	}

	resp, err := c.sendMessage(req)
	if err != nil {
		return nil, err
	}

	var states []*State
	if err := json.Unmarshal(resp.Result, &states); err != nil {
		return nil, fmt.Errorf("failed to unmarshal states: %w", err)
	}

	return states, nil
}

// isRetryableError determines if an error is a transient network error worth retrying.
// Returns true for connection errors, timeouts, and websocket close errors.
// Returns false for HA application errors (which won't succeed on retry).
func isRetryableError(err error) bool {
	if err == nil {
		return false
	}
	errStr := err.Error()

	// Network-level errors that indicate transient issues
	retryablePatterns := []string{
		"i/o timeout",
		"connection reset",
		"connection refused",
		"broken pipe",
		"no such host",
		"network is unreachable",
		"not connected",
		"use of closed network connection",
		"timeout waiting for response",
	}

	for _, pattern := range retryablePatterns {
		if strings.Contains(errStr, pattern) {
			return true
		}
	}

	// WebSocket close errors are retryable (connection dropped)
	if websocket.IsCloseError(err, websocket.CloseAbnormalClosure, websocket.CloseGoingAway) {
		return true
	}

	return false
}

// CallService calls a Home Assistant service with automatic retry for transient errors.
// Uses exponential backoff starting at 500ms, doubling each retry (capped at 15s).
// The context can be used to cancel the operation during shutdown.
func (c *Client) CallService(ctx context.Context, domain, service string, data map[string]interface{}) error {
	_, err := c.callService(ctx, domain, service, data)
	return err
}

// CallServiceWithContext returns the Home Assistant context ID for a successful service call.
// A missing or unreadable context leaves the successful write unattributed.
func (c *Client) CallServiceWithContext(
	ctx context.Context, domain, service string, data map[string]interface{},
) (string, error) {
	raw, err := c.callService(ctx, domain, service, data)
	if err != nil {
		return "", err
	}
	var result struct {
		Context Context `json:"context"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return "", nil
	}
	return result.Context.ID, nil
}

func (c *Client) callService(
	ctx context.Context, domain, service string, data map[string]interface{},
) (json.RawMessage, error) {
	var lastErr error
	delay := initialRetryDelay

	for attempt := 0; attempt <= maxRetries; attempt++ {
		// Check for context cancellation before each attempt
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("service call cancelled: %w", ctx.Err())
		default:
		}

		if attempt > 0 {
			c.logger.Warn("Retrying service call",
				zap.String("domain", domain),
				zap.String("service", service),
				zap.Int("attempt", attempt),
				zap.Duration("delay", delay),
				zap.Error(lastErr),
			)

			// Use select to respect context cancellation during retry delay
			select {
			case <-ctx.Done():
				return nil, fmt.Errorf("service call cancelled during retry: %w", ctx.Err())
			case <-time.After(delay):
			}

			// Exponential backoff
			delay *= 2
			if delay > maxRetryDelay {
				delay = maxRetryDelay
			}
		}

		req := &CallServiceRequest{
			Type:        "call_service",
			Domain:      domain,
			Service:     service,
			ServiceData: data,
		}

		resp, err := c.sendMessage(req)
		if err == nil {
			c.recordServiceResult(true)
			if attempt > 0 {
				c.logger.Info("Service call succeeded after retry",
					zap.String("domain", domain),
					zap.String("service", service),
					zap.Int("attempts", attempt+1),
				)
			}
			return resp.Result, nil
		}

		lastErr = err

		// Only retry for transient network errors
		if !isRetryableError(err) {
			c.recordServiceResult(false)
			return nil, err
		}
	}

	c.recordServiceResult(false)
	return nil, fmt.Errorf("service call failed after %d attempts: %w", maxRetries+1, lastErr)
}

// CallServiceWithResponse calls a Home Assistant service and returns the response data.
// Used for services that return data (e.g., weather.get_forecasts with return_response).
// Uses the same retry logic as CallService.
func (c *Client) CallServiceWithResponse(ctx context.Context, domain, service string, data map[string]interface{}) (json.RawMessage, error) {
	var lastErr error
	delay := initialRetryDelay

	for attempt := 0; attempt <= maxRetries; attempt++ {
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("service call cancelled: %w", ctx.Err())
		default:
		}

		if attempt > 0 {
			c.logger.Warn("Retrying service call with response",
				zap.String("domain", domain),
				zap.String("service", service),
				zap.Int("attempt", attempt),
				zap.Duration("delay", delay),
				zap.Error(lastErr),
			)

			select {
			case <-ctx.Done():
				return nil, fmt.Errorf("service call cancelled during retry: %w", ctx.Err())
			case <-time.After(delay):
			}

			delay *= 2
			if delay > maxRetryDelay {
				delay = maxRetryDelay
			}
		}

		req := &CallServiceRequest{
			Type:           "call_service",
			Domain:         domain,
			Service:        service,
			ServiceData:    data,
			ReturnResponse: true,
		}

		resp, err := c.sendMessage(req)
		if err == nil {
			c.recordServiceResult(true)
			if resp != nil {
				return resp.Result, nil
			}
			return nil, nil
		}

		lastErr = err

		if !isRetryableError(err) {
			c.recordServiceResult(false)
			return nil, err
		}
	}

	c.recordServiceResult(false)
	return nil, fmt.Errorf("service call with response failed after %d attempts: %w", maxRetries+1, lastErr)
}

// CallServiceWithTarget calls a Home Assistant service with an explicit target.
// Uses the same retry logic as CallService.
// The context can be used to cancel the operation during shutdown.
func (c *Client) CallServiceWithTarget(ctx context.Context, domain, service string, target *ServiceTarget, data map[string]interface{}) error {
	var lastErr error
	delay := initialRetryDelay

	for attempt := 0; attempt <= maxRetries; attempt++ {
		// Check for context cancellation before each attempt
		select {
		case <-ctx.Done():
			return fmt.Errorf("service call with target cancelled: %w", ctx.Err())
		default:
		}

		if attempt > 0 {
			c.logger.Warn("Retrying service call with target",
				zap.String("domain", domain),
				zap.String("service", service),
				zap.Int("attempt", attempt),
				zap.Duration("delay", delay),
				zap.Error(lastErr),
			)

			// Use select to respect context cancellation during retry delay
			select {
			case <-ctx.Done():
				return fmt.Errorf("service call with target cancelled during retry: %w", ctx.Err())
			case <-time.After(delay):
			}

			// Exponential backoff
			delay *= 2
			if delay > maxRetryDelay {
				delay = maxRetryDelay
			}
		}

		req := &CallServiceRequest{
			Type:        "call_service",
			Domain:      domain,
			Service:     service,
			Target:      target,
			ServiceData: data,
		}

		_, err := c.sendMessage(req)
		if err == nil {
			c.recordServiceResult(true)
			if attempt > 0 {
				c.logger.Info("Service call with target succeeded after retry",
					zap.String("domain", domain),
					zap.String("service", service),
					zap.Int("attempts", attempt+1),
				)
			}
			return nil
		}

		lastErr = err

		// Only retry for transient network errors
		if !isRetryableError(err) {
			c.recordServiceResult(false)
			return err
		}
	}

	c.recordServiceResult(false)
	return fmt.Errorf("service call with target failed after %d attempts: %w", maxRetries+1, lastErr)
}

// SubscribeStateChanges subscribes to state changes for a specific entity
func (c *Client) SubscribeStateChanges(entityID string, handler StateChangeHandler) (Subscription, error) {
	// Get unique subscription ID
	c.nextSubIDMu.Lock()
	subID := c.nextSubID
	c.nextSubID++
	c.nextSubIDMu.Unlock()

	// Add subscriber entry
	c.subsMu.Lock()
	c.subscribers[entityID] = append(c.subscribers[entityID], subscriberEntry{
		subID:   subID,
		handler: handler,
	})
	c.subsMu.Unlock()

	return &subscription{
		entityID: entityID,
		subID:    subID,
		client:   c,
	}, nil
}

// unsubscribe removes a specific subscription by entity ID and subscription ID
func (c *Client) unsubscribe(entityID string, subID int) error {
	c.subsMu.Lock()
	defer c.subsMu.Unlock()

	subscribers, ok := c.subscribers[entityID]
	if !ok {
		return nil // Already unsubscribed
	}

	// Find and remove the subscription with matching subID
	for i, entry := range subscribers {
		if entry.subID == subID {
			// Remove this entry by slicing
			c.subscribers[entityID] = append(subscribers[:i], subscribers[i+1:]...)

			// If no more subscribers for this entity, delete the entry
			if len(c.subscribers[entityID]) == 0 {
				delete(c.subscribers, entityID)
			}
			break
		}
	}

	return nil
}

// SetInputBoolean sets the value of an input_boolean
func (c *Client) SetInputBoolean(name string, value bool) error {
	service := "turn_off"
	if value {
		service = "turn_on"
	}

	return c.CallService(context.Background(), "input_boolean", service, map[string]interface{}{
		"entity_id": fmt.Sprintf("input_boolean.%s", name),
	})
}

// SetInputNumber sets the value of an input_number
func (c *Client) SetInputNumber(name string, value float64) error {
	return c.CallService(context.Background(), "input_number", "set_value", map[string]interface{}{
		"entity_id": fmt.Sprintf("input_number.%s", name),
		"value":     value,
	})
}

// SetInputText sets the value of an input_text
func (c *Client) SetInputText(name string, value string) error {
	return c.CallService(context.Background(), "input_text", "set_value", map[string]interface{}{
		"entity_id": fmt.Sprintf("input_text.%s", name),
		"value":     value,
	})
}

// GetDevices retrieves all devices from the Home Assistant device registry.
// This provides device-level information including labels, area assignments, and manufacturer details.
func (c *Client) GetDevices() ([]*Device, error) {
	req := &DeviceRegistryListRequest{
		Type: "config/device_registry/list",
	}

	resp, err := c.sendMessage(req)
	if err != nil {
		return nil, fmt.Errorf("failed to get device registry: %w", err)
	}

	var devices []*Device
	if err := json.Unmarshal(resp.Result, &devices); err != nil {
		return nil, fmt.Errorf("failed to unmarshal devices: %w", err)
	}

	return devices, nil
}

// GetEntityRegistry retrieves all entities from the Home Assistant entity registry.
// This provides entity-to-device mappings, labels, and disabled state information.
func (c *Client) GetEntityRegistry() ([]*EntityRegistryEntry, error) {
	req := &EntityRegistryListRequest{
		Type: "config/entity_registry/list",
	}

	resp, err := c.sendMessage(req)
	if err != nil {
		return nil, fmt.Errorf("failed to get entity registry: %w", err)
	}

	var entities []*EntityRegistryEntry
	if err := json.Unmarshal(resp.Result, &entities); err != nil {
		return nil, fmt.Errorf("failed to unmarshal entity registry: %w", err)
	}

	return entities, nil
}

// GetCurrentUserID returns the ID of the Home Assistant user that owns the access token.
func (c *Client) GetCurrentUserID() (string, error) {
	resp, err := c.sendMessage(&CurrentUserRequest{Type: "auth/current_user"})
	if err != nil {
		return "", fmt.Errorf("failed to get current user: %w", err)
	}

	var user CurrentUser
	if err := json.Unmarshal(resp.Result, &user); err != nil {
		return "", fmt.Errorf("failed to unmarshal current user: %w", err)
	}
	if user.ID == "" {
		return "", fmt.Errorf("current user has no id")
	}
	return user.ID, nil
}

// ReloadConfigEntry reloads a Home Assistant config entry by its entry ID.
// Tries the WebSocket API first (already authenticated), falling back to REST API.
func (c *Client) ReloadConfigEntry(ctx context.Context, entryID string) error {
	// Try WebSocket first — the connection is already authenticated
	wsErr := c.reloadConfigEntryWebSocket(entryID)
	if wsErr == nil {
		return nil
	}
	c.logger.Warn("WebSocket config entry reload failed, falling back to REST API",
		zap.String("entry_id", entryID),
		zap.Error(wsErr))

	// Fall back to REST API
	return c.reloadConfigEntryREST(ctx, entryID)
}

// reloadConfigEntryWebSocket reloads a config entry via the WebSocket API.
func (c *Client) reloadConfigEntryWebSocket(entryID string) error {
	req := &ConfigEntryReloadRequest{
		Type:    "config_entries/reload",
		EntryID: entryID,
	}
	_, err := c.sendMessage(req)
	return err
}

// reloadConfigEntryREST reloads a config entry via the REST API.
func (c *Client) reloadConfigEntryREST(ctx context.Context, entryID string) error {
	endpoint := fmt.Sprintf("%s/api/config/config_entries/entry/%s/reload", c.restBaseURL(), entryID)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
	if err != nil {
		return fmt.Errorf("failed to create reload request for entry %s: %w", entryID, err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)

	httpClient := &http.Client{Timeout: 10 * time.Second}
	resp, err := httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("failed to reload config entry %s: %w", entryID, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("failed to reload config entry %s: HTTP %d", entryID, resp.StatusCode)
	}

	return nil
}

// restBaseURL derives the REST API base URL from the WebSocket URL:
// wss://host/api/websocket becomes https://host, and ws:// becomes http://.
// A trailing slash on the WebSocket URL is ignored.
func (c *Client) restBaseURL() string {
	base := strings.TrimSuffix(c.url, "/")
	base = strings.Replace(base, "wss://", "https://", 1)
	base = strings.Replace(base, "ws://", "http://", 1)
	base = strings.TrimSuffix(base, "/api/websocket")
	return strings.TrimSuffix(base, "/")
}

// PublishState sets an entity's state and attributes through the REST API
// (POST /api/states/<entity_id>). Home Assistant creates the entity if it
// does not exist. Such an entity is not saved across a Home Assistant restart:
// it reappears at the next publish. The WebSocket API has no command for this.
func (c *Client) PublishState(ctx context.Context, entityID, state string, attributes map[string]interface{}) error {
	body, err := json.Marshal(map[string]interface{}{"state": state, "attributes": attributes})
	if err != nil {
		return fmt.Errorf("encode state for %s: %w", entityID, err)
	}

	endpoint := fmt.Sprintf("%s/api/states/%s", c.restBaseURL(), entityID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("create state request for %s: %w", entityID, err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")

	httpClient := &http.Client{Timeout: 10 * time.Second}
	resp, err := httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("publish state for %s: %w", entityID, err)
	}
	defer resp.Body.Close()

	// 201 means Home Assistant created the entity, 200 that it updated it.
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return fmt.Errorf("publish state for %s: HTTP %d", entityID, resp.StatusCode)
	}
	return nil
}

// deadlineExtendingConn pushes the read deadline forward each time bytes arrive.
// ReadJSON sets one deadline per message, so a large message that arrives slowly
// would otherwise expire it while data is still flowing.
type deadlineExtendingConn struct {
	net.Conn
	idle  time.Duration
	armed atomic.Bool
}

func (c *deadlineExtendingConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if n > 0 && c.armed.Load() {
		_ = c.Conn.SetReadDeadline(time.Now().Add(c.idle))
	}
	return n, err
}
