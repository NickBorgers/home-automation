# Concurrency Lessons - WebSocket & State Management

## Overview

This document explains critical concurrency patterns used in the Go implementation. These patterns emerged from bugs discovered during integration testing and represent important lessons for working with WebSockets and concurrent state management.

**Core Philosophy**: Go encourages "share memory by communicating" rather than "communicate by sharing memory." When shared state is necessary, use proper synchronization primitives. Always test with `-race`.

---

## Lesson 1: WebSocket Writes Must Be Serialized

**Pattern**: All WebSocket writes must be protected by a mutex.

**Why**: The `gorilla/websocket` library is **NOT thread-safe for writes**. Multiple goroutines writing to the same connection will cause:
```
panic: concurrent write to websocket connection
```

**Implementation**:
```go
type Client struct {
    conn    *websocket.Conn
    writeMu sync.Mutex  // Protects all writes to conn
    // ...
}

func (c *Client) sendMessage(msg interface{}) error {
    c.writeMu.Lock()
    err := c.conn.WriteJSON(msg)
    c.writeMu.Unlock()
    return err
}
```

**Where to Apply**:
- `internal/ha/client.go` - All WebSocket write operations
- Any future WebSocket client implementations
- Test mock servers that broadcast to multiple connections

**Tests That Validate This**:
- `TestConcurrentWrites` - 20 goroutines writing simultaneously
- `TestConcurrentReadsAndWrites` - Mixed read/write workload

---

## Lesson 2: Subscription Tracking Requires Per-Handler IDs

**Pattern**: Track individual subscription handlers, not just by entity ID.

**Why**: Multiple handlers can subscribe to the same entity. Unsubscribing one must not affect others.

**Wrong Approach** (causes memory leak):
```go
// ❌ BAD: Deletes ALL handlers for entity
func (c *Client) unsubscribe(entityID string) {
    delete(c.subscribers, entityID)  // Removes all handlers!
}
```

**Correct Approach**:
```go
// ✅ GOOD: Track individual subscriptions
type subscription struct {
    id       string
    entityID string
    handler  func(state)
}

// Store by subscription ID, not entity ID
subscribers map[string]*subscription

func (c *Client) unsubscribe(subID string) {
    delete(c.subscribers, subID)  // Removes only this handler
}
```

**Where to Apply**:
- `internal/ha/client.go` - Subscription management
- `internal/state/manager.go` - State change notifications
- Any pub/sub or event handler system

**Test That Validates This**:
- `TestMultipleSubscribersOnSameEntity` - 3 handlers on same entity, unsubscribe one

---

## Lesson 3: Use RWMutex for Read-Heavy Workloads

**Pattern**: Use `sync.RWMutex` when reads vastly outnumber writes.

**Why**: Allows multiple concurrent readers while still protecting against concurrent writes.

**Implementation**:
```go
type Manager struct {
    cacheMu sync.RWMutex
    cache   map[string]interface{}
}

func (m *Manager) Get(key string) interface{} {
    m.cacheMu.RLock()         // Multiple readers OK
    defer m.cacheMu.RUnlock()
    return m.cache[key]
}

func (m *Manager) Set(key string, val interface{}) {
    m.cacheMu.Lock()          // Exclusive write lock
    defer m.cacheMu.Unlock()
    m.cache[key] = val
}
```

**Where to Apply**:
- `internal/state/manager.go` - State cache access
- Any shared cache or lookup table

---

## Lesson 4: Mock External Services for Concurrency Testing

**Pattern**: Use mock servers instead of real external services for integration tests.

**Why Mock HA Server vs Real Home Assistant**:

| Aspect | Mock Server | Real HA |
|--------|-------------|---------|
| **Isolation** | ✅ No external deps | ❌ Requires infrastructure |
| **Speed** | ✅ <30 seconds | ❌ Minutes + network latency |
| **Repeatability** | ✅ Exact same conditions | ❌ Variable state |
| **Concurrency Testing** | ✅ Can simulate 1000s of ops | ❌ Rate limited |
| **Race Detection** | ✅ `-race` flag works | ❌ Harder to reproduce |
| **CI/CD** | ✅ Runs in Docker | ❌ Needs HA instance |

**When to Use Real HA**:
- Final end-to-end validation
- Compatibility testing with specific HA versions
- Real-world performance benchmarking

**Implementation**:
- See `test/integration/mock_ha_server.go` for reference implementation
- Implements full WebSocket protocol with auth, state, subscriptions
- Can simulate disconnects, delays, and error conditions

---

## Lesson 5: Event Handlers Must Not Block Message Processing

**Pattern**: Call event handlers asynchronously in separate goroutines.

**Why**: Event handlers are invoked from the `receiveMessages()` goroutine. If a handler tries to send a message to HA and wait for a response, it will deadlock because `receiveMessages()` is blocked waiting for the handler to return.

**Deadlock Scenario** (CRITICAL BUG - Fixed in PR #XX):
```go
// ❌ BAD: Synchronous handler call causes deadlock
func (c *Client) handleEvent(msg *Message) {
    for _, entry := range entries {
        entry.handler(...)  // BLOCKS receiveMessages goroutine
        // Handler tries to send message → waits for response
        // But response can never be received because receiveMessages is blocked!
        // → 10 second timeout → error
    }
}
```

**Error Symptoms**:
```
Failed to set solarProductionEnergyLevel: failed to set HA value: timeout waiting for response
```

**Call Chain Leading to Deadlock**:
```
receiveMessages() goroutine:
  → ReadJSON() - reads state change event
  → handleEvent() - processes event
  → handler() - energy manager handler called SYNCHRONOUSLY
    → recalculateSolarProductionLevel()
      → stateManager.SetString()
        → haClient.SetInputText()
          → haClient.CallService()
            → haClient.sendMessage()
              → Waits for response with 10 second timeout
              → BUT receiveMessages() is BLOCKED waiting for handler to return
              → Response can never be received
              → DEADLOCK → timeout → error
```

**Correct Approach**:
```go
// ✅ GOOD: Async handler calls prevent deadlock
func (c *Client) handleEvent(msg *Message) {
    for _, entry := range entries {
        // Run each handler in its own goroutine
        // This allows receiveMessages to continue processing
        go entry.handler(entityID, oldState, newState)
    }
}
```

**Benefits**:
- No blocking of message processing
- Handlers can safely send messages back to HA
- Better performance (parallel handler execution)
- Prevents cascading delays when handlers are slow

**Where to Apply**:
- `internal/ha/client.go` - Event handler invocation
- Any callback/handler system invoked from a message processing loop
- Plugin systems where plugins might need to communicate back

**Test That Validates This**:
- `TestClient_HandleEventBackpressuresHandlers` - Verifies handlers don't block message processing
- Production logs showing timeout errors when handlers were synchronous

**Production Impact**:
- **Before Fix**: Frequent 10-second timeout errors in energy manager
- **After Fix**: No timeouts, all HA updates succeed immediately

---

## Lesson 6: Always Test with Race Detector

**Command**: `make unit-tests` (includes `-race` flag automatically)

**Why**: Race conditions are timing-dependent and may not manifest in normal runs.

**What It Catches**:
- Concurrent map access without locks
- Concurrent writes to shared variables
- Channel races and deadlocks

**Cost**: ~10x slower test execution, but catches critical bugs.

**CI Requirement**: All tests must pass with `-race` flag before merging.

---

## Lesson 7: Message ID Allocation and WebSocket Write Must Be Atomic

**Pattern**: When a protocol requires strictly increasing message IDs, allocate the ID while holding the write lock.

**Why**: Home Assistant's WebSocket API requires message IDs to strictly increase. If ID allocation and writing are protected by different locks, concurrent goroutines can allocate IDs in order but write them out of order.

**Race Condition Scenario** (Fixed in [PR #165](https://github.com/NickBorgersOnLowSecurityNode/home-automation/pull/165)):
```go
// ❌ BAD: ID allocation and write protected by different locks
func (c *Client) CallService(...) error {
    msgID := c.nextMsgID()  // Gets ID 10, releases msgIDMu
    // Context switch! Another goroutine gets ID 11 and writes first
    req := &CallServiceRequest{ID: msgID, ...}
    _, err := c.sendMessage(req)  // Writes ID 10 AFTER ID 11 was sent
    return err
    // HA rejects ID 10: "id_reuse - Identifier values have to increase"
}
```

**Error Symptoms**:
```
Failed to set volume during fade-in: service call failed: HA error: id_reuse - Identifier values have to increase.
```

**Interleaving That Causes the Bug**:
```
Goroutine A: nextMsgID() → gets ID 10, releases msgIDMu
Goroutine B: nextMsgID() → gets ID 11, releases msgIDMu
Goroutine B: sendMessage() → acquires writeMu, writes ID 11
Goroutine A: sendMessage() → acquires writeMu, writes ID 10
HA: Rejects ID 10 (already saw ID 11)
```

**Correct Approach**:
```go
// ✅ GOOD: ID allocation inside write lock ensures ordering
func (c *Client) sendMessage(msg interface{}) (*Message, error) {
    c.writeMu.Lock()

    // Allocate message ID while holding write lock
    msgID := c.nextMsgID()

    // Set the ID on the request
    switch m := msg.(type) {
    case *CallServiceRequest:
        m.ID = msgID
    // ... other request types
    }

    // Write the message
    err := conn.WriteJSON(msg)
    c.writeMu.Unlock()

    // ... handle response
}
```

**Key Insight**: The write lock now protects two operations atomically:
1. Message ID allocation
2. WebSocket write

This guarantees that if goroutine A allocates ID 10, no other goroutine can allocate ID 11 until A has written its message.

**Where to Apply**:
- Any WebSocket or TCP protocol with ordered message IDs
- Request-response protocols where IDs must be unique
- Any system where multiple goroutines share a monotonic counter for network messages

**Test That Validates This**:
- `TestClient_ConcurrentCallService` - 50 concurrent calls, verifies strict ID ordering

**Production Impact**:
- **Before Fix**: Intermittent "id_reuse" errors during speaker fade-in (5+ speakers)
- **After Fix**: All concurrent service calls succeed with strictly ordered IDs

---

## Lesson 8: Configure TCP Keepalive with Syscalls for Dead Connection Detection

**Pattern**: Use syscalls to configure TCP keepalive parameters (`TCP_KEEPIDLE`, `TCP_KEEPINTVL`, `TCP_KEEPCNT`) directly, because Go's `net.Dialer.KeepAlive` is insufficient.

**Why**: Go's `net.Dialer.KeepAlive` only sets the keepalive probe *interval*, but does **NOT** configure `TCP_KEEPIDLE` (time before the first probe). On Linux, `TCP_KEEPIDLE` defaults to **7200 seconds (2 hours)**, meaning dead connections aren't detected for hours even with keepalive "enabled."

**Symptoms**:
- Write timeouts detected at variable intervals (11-56 seconds)
- Connection appears alive but writes block indefinitely
- `net.Dialer.KeepAlive` is set but doesn't help
- OS reports connection is still established even when remote end is dead

**Root Cause**:
```
Go's net.Dialer.KeepAlive:
  - Sets SO_KEEPALIVE=1 (enables keepalive)
  - Sets probe interval (e.g., 30s)
  - Does NOT set TCP_KEEPIDLE (defaults to 7200s = 2 hours!)

Result: First keepalive probe sent after 2 HOURS, not 30 seconds!
```

**Wrong Approach** (partially works):
```go
// ❌ INSUFFICIENT: KeepAlive only sets the interval, not the idle time
d := net.Dialer{
    KeepAlive: 30 * time.Second,  // OS still waits 2 hours before first probe!
}
```

**Correct Approach** (uses syscalls):
```go
// ✅ CORRECT: Configure all TCP keepalive parameters with syscalls
import (
    "syscall"
    "golang.org/x/sys/unix"
)

func setTCPKeepAlive(conn net.Conn, idle, interval time.Duration, count int) error {
    tcpConn := conn.(*net.TCPConn)
    rawConn, _ := tcpConn.SyscallConn()

    rawConn.Control(func(fd uintptr) {
        // Enable TCP keepalive
        syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_KEEPALIVE, 1)

        // Time before first probe (was 7200s, now 10s)
        syscall.SetsockoptInt(int(fd), syscall.IPPROTO_TCP, unix.TCP_KEEPIDLE, int(idle.Seconds()))

        // Interval between probes (was 75s, now 5s)
        syscall.SetsockoptInt(int(fd), syscall.IPPROTO_TCP, unix.TCP_KEEPINTVL, int(interval.Seconds()))

        // Number of failed probes before giving up (was 9, now 3)
        syscall.SetsockoptInt(int(fd), syscall.IPPROTO_TCP, unix.TCP_KEEPCNT, count)
    })
    return nil
}

// In WebSocket dialer:
dialer := websocket.Dialer{
    NetDialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
        conn, err := net.Dial(network, addr)
        if err != nil {
            return nil, err
        }
        // 10s idle + 5s interval × 3 probes = dead connection detected in ~25 seconds
        setTCPKeepAlive(conn, 10*time.Second, 5*time.Second, 3)
        return conn, nil
    },
}
```

**How It Works**:
| Parameter | OS Default | Our Setting | Purpose |
|-----------|------------|-------------|---------|
| `TCP_KEEPIDLE` | 7200s (2h) | 10s | Time before first probe |
| `TCP_KEEPINTVL` | 75s | 5s | Interval between probes |
| `TCP_KEEPCNT` | 9 | 3 | Failed probes before giving up |

**Detection Time**: 10s + (5s × 3) = **25 seconds** to detect dead connection (vs 2+ hours with defaults).

**Layered Defense**:
This project uses multiple mechanisms:
- **TCP keepalive (syscalls)**: Detects dead connections at OS level in ~25 seconds
- **Application pings (15s)**: Keeps Home Assistant's WebSocket session alive
- **Write timeout detection (10s)**: Catches blocked writes and triggers reconnection

**Where to Apply**:
- Any WebSocket or TCP client that needs fast dead connection detection
- Long-running connections where network outages are possible
- Connections through NAT gateways or firewalls with aggressive timeouts
- MQTT, gRPC, or other persistent connections

**Platform Notes**:
- Linux-only: Uses `golang.org/x/sys/unix` for `TCP_KEEPIDLE`, `TCP_KEEPINTVL`, `TCP_KEEPCNT`
- On macOS/Windows, different syscall constants are needed (not implemented here)

**References**:
- [golang/go#62254](https://github.com/golang/go/issues/62254) - Discussion of KeepAlive limitations
- [golang/go#73386](https://github.com/golang/go/issues/73386) - KeepAlive documentation is misleading
- Issue #281, #282, #289 - Investigation and fixes for this project

**Production Impact**:
- **Before Syscall Fix**: Write timeouts every 11-56 seconds, dead connections undetected for hours
- **After Syscall Fix**: Dead connections detected in ~25 seconds, stable reconnection

---

## Lesson 9: Cancel Concurrent Goroutines Before Starting New Operations

**Pattern**: Use `context.Context` to cancel active goroutines before starting new operations that would conflict.

**Why**: When multiple goroutines operate on the same resource, a new operation may conflict with an active one, causing:
- Resource contention (e.g., volume jumping when multiple fade-ins run)
- False state detection (e.g., old goroutine sees new operation's state as "unexpected")
- Wasted work (old operation continues when its result is no longer needed)

**Problem Scenario** (Fixed in [PR #458](https://github.com/NickBorgersOnLowSecurityNode/home-automation/pull/458)):
```go
// ❌ BAD: No cancellation - concurrent fade-ins cause chaos
func (m *Manager) executePlayback(...) {
    for _, speaker := range speakers {
        go m.fadeInSpeaker(speaker, targetVolume)  // No way to stop old fade-ins!
    }
}

// When user changes music, old fade-ins are still running:
// - Old fade-in sees volume at 0 (set by new fade-in) → "human override detected!"
// - Old and new fade-ins fight for volume → volume jumps wildly
```

**Error Symptoms**:
```
Aborting fade-in: apparent human override - volume changed unexpectedly
```

**Correct Approach**:
```go
// ✅ GOOD: Track and cancel goroutines with context
type Manager struct {
    fadeInContexts   map[string]context.CancelFunc
    fadeInContextsMu sync.Mutex
}

func (m *Manager) cancelAllFadeIns() {
    m.fadeInContextsMu.Lock()
    defer m.fadeInContextsMu.Unlock()
    for _, cancel := range m.fadeInContexts {
        cancel()
    }
    m.fadeInContexts = make(map[string]context.CancelFunc)
}

func (m *Manager) startFadeInWithContext(entityID string) context.Context {
    m.fadeInContextsMu.Lock()
    defer m.fadeInContextsMu.Unlock()

    // Cancel existing fade-in for this speaker
    if cancel, exists := m.fadeInContexts[entityID]; exists {
        cancel()
    }

    ctx, cancel := context.WithCancel(context.Background())
    m.fadeInContexts[entityID] = cancel
    return ctx
}

func (m *Manager) executePlayback(...) {
    m.cancelAllFadeIns()  // Stop all old fade-ins first!
    for _, speaker := range speakers {
        ctx := m.startFadeInWithContext(speaker)
        go m.fadeInSpeaker(ctx, speaker, targetVolume)
    }
}

func (m *Manager) fadeInSpeaker(ctx context.Context, speaker string, target int) {
    defer m.unregisterFadeIn(speaker)
    for volume := 0; volume <= target; volume++ {
        select {
        case <-ctx.Done():
            return  // Cancelled - exit gracefully
        default:
        }
        // ... do fade-in step
    }
}
```

**Key Elements**:
1. **Map of cancel functions**: Track active goroutines by resource identifier
2. **Mutex protection**: Context map is shared state, needs synchronization
3. **Cancel before start**: Always cancel old operations before starting new ones
4. **Graceful exit**: Goroutines check `ctx.Done()` and return cleanly
5. **Cleanup on completion**: Unregister context when goroutine finishes

**Where to Apply**:
- Any long-running goroutine that operates on a shared resource
- Operations that can be superseded by newer requests
- Retry/polling loops that should stop when conditions change
- Background tasks that should abort when parent operation completes
- `Stop()` methods on managers with background goroutines — always cancel their contexts before returning, or the goroutines outlive the manager and busy-poll in tests with a no-op sleepFunc (e.g., `cancelPlaybackMonitor()` added to `Manager.Stop()` in `internal/plugins/music/manager.go`)

**Test That Validates This**:
- `TestFadeInCancellation_NewPlaybackCancelsActiveFadeIns`
- `TestFadeInCancellation_CancelledBeforeStart`

In lighting, a newer room evaluation can cancel a scene recall waiting in a service retry. Check
the room context after the recall returns and exit if it was canceled, before updating room state
or evaluating lux. The newer evaluation decides whether to recall the scene or use the lux fallback.
The [reconnect scenario](../../homeautomation-go/test/integration/scenario_christmas_mode_test.go)
covers this in `TestScenario_UserStory_ChristmasRoomSceneCanceledDuringReconnect`.

State handlers for one change run one after another, so a slow service call in one handler delays every
later handler. Run such a call in the background with a cancellable context, cancel it when a newer intent
arrives, and wait for it in `Stop()`. Sleep hygiene does this for its bed-off calls (`startBedOff`). It is
covered by the [slow bed service scenarios](../../homeautomation-go/test/integration/scenario_wake_slow_bed_service_test.go).

**Production Impact**:
- **Before Fix**: Volume jumping during music changes, false "human override" detection
- **After Fix**: Clean handoff between playback sequences, no spurious aborts

---

## Lesson 10: Use Buffered Channels to Prevent Goroutine Leaks

**Pattern**: When a goroutine sends to a channel that might not be received (e.g., timeout scenarios), use a buffered channel.

**Why**: If a receiver times out and stops waiting, an unbuffered send will block forever, leaking the goroutine and its resources.

**Leak Scenario**:
```go
// ❌ BAD: Goroutine leaks if timeout occurs
func fetchWithTimeout(ctx context.Context) (Result, error) {
    ch := make(chan Result)  // Unbuffered!
    go func() {
        result := slowOperation()
        ch <- result  // BLOCKS FOREVER if ctx times out
    }()

    select {
    case result := <-ch:
        return result, nil
    case <-ctx.Done():
        return Result{}, ctx.Err()  // Goroutine is now leaked!
    }
}
```

**Correct Approach**:
```go
// ✅ GOOD: Buffered channel allows goroutine to complete
func fetchWithTimeout(ctx context.Context) (Result, error) {
    ch := make(chan Result, 1)  // Buffer of 1
    go func() {
        result := slowOperation()
        ch <- result  // Never blocks - buffer absorbs the send
    }()

    select {
    case result := <-ch:
        return result, nil
    case <-ctx.Done():
        return Result{}, ctx.Err()  // Goroutine will finish and exit cleanly
    }
}
```

**Key Insight**: A buffer of 1 ensures the goroutine can always complete its send, even if no one is listening. The channel and its contents will be garbage collected when no references remain.

**Where to Apply**:
- Any pattern where a goroutine sends a result and the receiver might time out
- Response channels in request/response patterns
- Fire-and-forget notification channels

**Real-World Example in This Project**:
```go
// internal/ha/client.go - Response channel for WebSocket messages
respChan := make(chan Message, 1)  // Buffered to prevent leak
```

---

## Lesson 11: Maintain Consistent Lock Ordering to Prevent Deadlocks

**Pattern**: When multiple locks must be held simultaneously, always acquire them in the same order across all goroutines.

**Why**: Inconsistent lock ordering is the most common cause of deadlocks. If goroutine A holds lock X and waits for lock Y, while goroutine B holds lock Y and waits for lock X, neither can proceed.

**General Deadlock Scenario**:
```go
// ❌ BAD: Inconsistent lock ordering causes deadlock
// Goroutine A
func updateUserProfile() {
    userMu.Lock()
    defer userMu.Unlock()
    profileMu.Lock()      // Waits for profileMu
    defer profileMu.Unlock()
    // ...
}

// Goroutine B
func updateProfileSettings() {
    profileMu.Lock()
    defer profileMu.Unlock()
    userMu.Lock()         // Waits for userMu - DEADLOCK!
    defer userMu.Unlock()
    // ...
}
```

**Real-World Example** (Fixed in [Issue #552](https://github.com/NickBorgersOnLowSecurityNode/home-automation/issues/552)):

The `MockClock` implementation had a lock ordering violation between `mockTimer.Reset()` and `MockClock.Advance()`:

```go
// ❌ BAD: Inconsistent lock ordering causes deadlock
// Reset acquires: timer.mu → clock.mu
func (t *mockTimer) Reset(d time.Duration) bool {
    t.mu.Lock()           // 1. timer.mu FIRST
    defer t.mu.Unlock()

    t.clock.mu.Lock()     // 2. clock.mu SECOND
    t.deadline = t.clock.current.Add(d)
    t.clock.mu.Unlock()
    return wasActive
}

// Advance acquires: clock.mu → timer.mu
func (c *MockClock) Advance(d time.Duration) {
    c.mu.Lock()           // 1. clock.mu FIRST
    for _, timer := range c.timers {
        timer.mu.Lock()   // 2. timer.mu SECOND
        // ...
        timer.mu.Unlock()
    }
    c.mu.Unlock()
}
```

**Interleaving That Causes Deadlock**:
```
Goroutine A (Reset):     Goroutine B (Advance):
─────────────────────    ────────────────────────
timer.mu.Lock() ✓        clock.mu.Lock() ✓
clock.mu.Lock() ← BLOCKED timer.mu.Lock() ← BLOCKED

                 DEADLOCK!
```

**Correct Approach**:
```go
// ✅ GOOD: Consistent lock ordering (clock.mu always before timer.mu)
func (t *mockTimer) Reset(d time.Duration) bool {
    // Acquire clock.mu first (consistent with Advance)
    t.clock.mu.Lock()
    defer t.clock.mu.Unlock()

    t.mu.Lock()
    defer t.mu.Unlock()

    wasActive := !t.stopped
    t.stopped = false
    t.deadline = t.clock.current.Add(d)

    if !wasActive {
        t.clock.timers = append(t.clock.timers, t)
    }
    return wasActive
}
```

**How to Identify Lock Ordering Issues**:
1. Document which locks each method acquires
2. Draw an "acquisition order" diagram for each method
3. Check that all methods follow the same order
4. Look for methods that acquire locks on "child" objects (like timers owned by a clock)

**Choosing a Lock Order**:
- **Hierarchical**: Parent before child (e.g., `clock.mu` before `timer.mu`)
- **Alphabetical**: When no hierarchy exists, use alphabetical as a tiebreaker
- **Document it**: Add comments like `// Lock ordering: clock.mu before timer.mu`

**Where to Apply**:
- Any struct that owns objects with their own mutexes
- Bi-directional references between objects (parent ↔ child)
- Nested data structures with concurrent access
- Test mocks that mirror production lock patterns

**Best Practices**:
1. **Document lock ordering** in struct comments or package docs
2. **Use hierarchical ordering**: Higher-level locks before lower-level
3. **Prefer single locks**: If possible, use one lock instead of multiple
4. **Consider lock-free patterns**: Channels, atomic operations, or immutable data
5. **Use go-deadlock for debugging**: Drop-in replacement that detects ordering violations

**Detecting Lock Order Violations**:
```go
// For debugging, replace sync.Mutex with go-deadlock
import "github.com/sasha-s/go-deadlock"
var mu deadlock.Mutex  // Reports when lock ordering is violated
```

**Test That Validates This**:
- `TestMockClock_ConcurrentResetAndAdvance` - Concurrent Reset/Advance operations with timeout-based deadlock detection

**Risk Assessment**:
- **Severity**: Medium (affected test code, not production)
- **Impact**: Test flakiness or hangs with concurrent timer operations
- **Detection**: Race detector may not catch this; requires concurrent stress tests

---

## Common Pitfalls to Avoid

### 1. Forgetting to Lock Before Map Access
```go
// ❌ BAD: Race condition
m.cache[key] = value

// ✅ GOOD: Protected access
m.mu.Lock()
m.cache[key] = value
m.mu.Unlock()
```

### 2. Holding Locks Across Network Calls
```go
// ❌ BAD: Lock held during slow I/O
m.mu.Lock()
result := callAPI()  // May take seconds!
m.cache[key] = result
m.mu.Unlock()

// ✅ GOOD: Release lock before I/O
result := callAPI()
m.mu.Lock()
m.cache[key] = result
m.mu.Unlock()
```

### 3. Not Closing Channels in Cleanup
```go
// ❌ BAD: Goroutine leak
func subscribe() chan Event {
    ch := make(chan Event)
    go sendEvents(ch)  // Never stops!
    return ch
}

// ✅ GOOD: Proper cleanup
type Subscription struct {
    events chan Event
    done   chan struct{}
}

func (s *Subscription) Close() {
    close(s.done)  // Signals goroutine to stop
}
```

### 4. Using Defer in Loops
```go
// ❌ BAD: Defer only runs when function returns, not per iteration
func processItems(items []Item) {
    for _, item := range items {
        mu.Lock()
        defer mu.Unlock()  // WRONG: Defers stack up, unlock happens at function end
        process(item)
    }
}

// ✅ GOOD: Explicit unlock or wrap in function
func processItems(items []Item) {
    for _, item := range items {
        func() {
            mu.Lock()
            defer mu.Unlock()  // Runs at end of anonymous func
            process(item)
        }()
    }
}
```

### 5. Copying Mutexes and Sync Primitives
```go
// ❌ BAD: Mutex is copied - each copy has independent state
func processCopy(m Manager) {  // Value receiver copies the mutex!
    m.mu.Lock()  // Locks a COPY, not the original
    // ...
}

// ✅ GOOD: Always pass sync primitives by pointer
func processPtr(m *Manager) {
    m.mu.Lock()  // Locks the original
    // ...
}
```

### 6. Forgetting to Check ctx.Done() in Long Loops
```go
// ❌ BAD: Loop ignores cancellation
func pollForever(ctx context.Context) {
    for {
        doWork()
        time.Sleep(time.Second)  // Doesn't respect context!
    }
}

// ✅ GOOD: Check context and use timer
func pollForever(ctx context.Context) {
    ticker := time.NewTicker(time.Second)
    defer ticker.Stop()
    for {
        select {
        case <-ctx.Done():
            return  // Exit on cancellation
        case <-ticker.C:
            doWork()
        }
    }
}
```

### 7. Reading and Writing Shared Variables Without Synchronization
```go
// ❌ BAD: Data race on 'running' flag
type Worker struct {
    running bool
}

func (w *Worker) Start() { w.running = true }
func (w *Worker) IsRunning() bool { return w.running }

// ✅ GOOD: Use atomic or mutex
type Worker struct {
    running atomic.Bool
}

func (w *Worker) Start() { w.running.Store(true) }
func (w *Worker) IsRunning() bool { return w.running.Load() }
```

---

## Debugging Deadlocks and Race Conditions

When concurrency bugs occur, use these techniques to diagnose them:

### 1. Race Detector
```bash
make unit-tests                              # Tests with -race (preferred)
cd homeautomation-go && go build -race ./cmd/main.go && ./main  # Race-instrumented binary
```
The race detector instruments memory accesses and reports concurrent access without synchronization. It catches ~95% of data races but has ~10x performance overhead.

### 2. Stack Traces with SIGQUIT
Send SIGQUIT to a running process to dump all goroutine stacks:
```bash
kill -QUIT <pid>
# Or press Ctrl+\ in the terminal
```
Look for multiple goroutines blocked on the same mutex or channel.

### 3. pprof Goroutine Dumps
Add pprof to your application:
```go
import _ "net/http/pprof"
go http.ListenAndServe("localhost:6060", nil)
```
Then access `http://localhost:6060/debug/pprof/goroutine?debug=1` to see all goroutine stacks with blocking reasons.

### 4. go-deadlock Library
For lock ordering violations, use [go-deadlock](https://github.com/sasha-s/go-deadlock) as a drop-in replacement during development:
```go
import "github.com/sasha-s/go-deadlock"
var mu deadlock.Mutex  // Reports potential deadlocks
```
It detects when lock ordering is violated and logs warnings before actual deadlocks occur.

### 5. Runtime Detection Limitations
Go's runtime only detects deadlocks when **all** goroutines are blocked. If even one goroutine is running (like an HTTP server), partial deadlocks go undetected. The techniques above help find these "silent" deadlocks.

---

## Key Takeaways

1. **WebSocket writes need mutex protection** - gorilla/websocket is not thread-safe
2. **Track subscriptions individually** - Multiple handlers per entity must be supported
3. **Use RWMutex for caches** - Better concurrency for read-heavy workloads
4. **Mock external services** - Faster, more reliable concurrency testing
5. **Event handlers must be async** - Prevents deadlocks when handlers send messages
6. **Always test with -race** - Catches bugs you can't see in normal runs
7. **Message ID allocation and write must be atomic** - Prevents out-of-order IDs
8. **Configure TCP keepalive with syscalls** - Go's net.Dialer.KeepAlive is insufficient for fast dead connection detection
9. **Cancel concurrent goroutines before new operations** - Use context.Context to stop conflicting goroutines
10. **Buffer channels in timeout patterns** - Prevents goroutine leaks when receivers time out
11. **Maintain consistent lock ordering** - Prevents deadlocks when multiple locks are needed
12. **Use errgroup for structured concurrency** - Provides bounded parallelism, error propagation, and cleaner code than manual WaitGroup
13. **Propagate shutdown context through service calls** - Enables fast graceful shutdown by allowing retry loops to exit immediately
14. **Establish clear ownership for shared state changes** - When multiple handlers react to the same variable, one must have explicit authority; others defer
15. **Track pending writes to suppress echo-back races** - Record the expected value when writing to HA so the echo-back can be recognized and dropped
16. **Don't use a shared scalar to guard concurrent multi-value operations** - A single flag can't safely represent the combination of values it is meant to protect
17. **Serialize calls to congestion-sensitive device networks** - Parallel UPnP calls to Sonos triggers timeout storms; sequence them instead
18. **Use `waitForServiceCallQuiescenceSince` for absence assertions** - `waitForProcessing` only covers the HA handler fence; fire-and-forget goroutines require quiescence polling
19. **Fence between GIVEN and WHEN phases** - always call `waitForProcessing` or `waitForBoolState` after GIVEN-phase `SetState` calls; only `input_boolean.*` entities have `MockHAServer` defaults and can be omitted when their default matches the test's starting value
20. **Serialize per-entity event handlers via channel queues** - prevents out-of-order execution while preserving cross-entity parallelism; use a non-blocking send with drop to avoid blocking `receiveMessages`
21. **Copy under read-lock to protect slices appended during setup** - take RLock, copy the slice, release, then iterate the copy; avoids holding the lock across slow I/O
22. **Hold the lock across network I/O when the remote side rotates a credential** - acceptable when the bounded critical section prevents a concurrent caller from burning the token being refreshed
23. **Claim guard state before releasing the lock** - set guard flags in the same critical section as the check, before running side effects outside the lock; prevents concurrent callers from passing the guard and repeating every side effect
26. **Mutex-serialized generation counter for check-then-act cancellation** - hold the mutex across both the generation check and the resource command; a stale goroutine cannot act after the new owner increments the generation, closing the TOCTOU gap that `ctx.Done()` leaves open

---

## Lesson 12: Use errgroup for Structured Concurrency with Bounded Parallelism

**Pattern**: Use `golang.org/x/sync/errgroup` for coordinating groups of goroutines that should complete together.

**Why**: errgroup provides several advantages over manual `sync.WaitGroup` management:
- **Automatic error propagation** - First error is captured and returned by `Wait()`
- **Bounded concurrency** - `SetLimit(n)` controls parallelism (useful for network operations)
- **Cleaner code** - No manual `Add(1)` / `Done()` bookkeeping
- **Context integration** - `errgroup.WithContext()` cancels remaining goroutines on first error

**Implementation**:
```go
import "golang.org/x/sync/errgroup"

func (m *Manager) buildSpeakerGroupAsync(participants []ParticipantWithVolume, leadEntityID string) {
    // Use errgroup for structured concurrency with bounded parallelism
    g := new(errgroup.Group)
    g.SetLimit(3) // Limit concurrent speaker joins to reduce IGMP congestion

    for i := 1; i < len(participants); i++ {
        p := participants[i]
        staggerDelay := time.Duration(i-1) * asyncJoinStaggerDelay

        g.Go(func() error {
            if staggerDelay > 0 {
                time.Sleep(staggerDelay)
            }
            return m.joinSpeakerWithRetry(p, leadEntityID)
        })
    }

    // Wait for all goroutines to complete
    if err := g.Wait(); err != nil {
        m.logger.Debug("Some speakers failed to join", zap.Error(err))
    }
}
```

**When to Use errgroup vs WaitGroup**:

| Scenario | Use |
|----------|-----|
| Batch of operations that should complete together | `errgroup` |
| Need bounded parallelism (rate limiting) | `errgroup.SetLimit(n)` |
| Long-running goroutines signaling startup completion | `sync.WaitGroup` |
| Simple synchronization with no error handling | `sync.WaitGroup` |
| Cancel remaining work on first error | `errgroup.WithContext()` |

**Where Applied**:
- `internal/plugins/music/fadein.go` - Async speaker group building with concurrency limit

**Where WaitGroup is Still Appropriate**:
- `internal/plugins/energy/manager.go` - Startup synchronization for long-running goroutines that signal initial work completion but continue running
- `internal/plugins/music/manager.go` - Test synchronization for rotation syncs

**References**:
- [errgroup package documentation](https://pkg.go.dev/golang.org/x/sync/errgroup)
- Issue #553 - errgroup adoption

---

## Lesson 13: Propagate Shutdown Context Through Service Calls for Graceful Shutdown

**Pattern**: Pass a cancellable context through all service call layers so retry loops exit immediately during application shutdown.

**Why**: Service calls with retry logic may wait for minutes (exponential backoff, max retries). During shutdown, these in-flight calls should exit immediately, not hold up the process.

**Problem Scenario**:
```go
// ❌ BAD: Service calls ignore shutdown signal
func (c *Client) CallService(domain, service string, data map[string]interface{}) error {
    for attempt := 0; attempt <= maxRetries; attempt++ {
        if attempt > 0 {
            time.Sleep(delay)  // Blocks for full delay even during shutdown!
        }
        // ... try service call
    }
    return lastErr
}

// During shutdown:
// - SIGTERM received
// - Service call is on retry 2 of 5, sleeping for 8 seconds
// - Application waits 8 seconds (plus remaining retries) before exiting
// - Graceful shutdown takes minutes instead of seconds
```

**Correct Approach**:
```go
// ✅ GOOD: Context-aware service calls exit quickly on shutdown
func (c *Client) CallService(ctx context.Context, domain, service string, data map[string]interface{}) error {
    for attempt := 0; attempt <= maxRetries; attempt++ {
        // Check for cancellation before each attempt
        select {
        case <-ctx.Done():
            return fmt.Errorf("service call cancelled: %w", ctx.Err())
        default:
        }

        if attempt > 0 {
            // Respect context during retry delay
            select {
            case <-ctx.Done():
                return fmt.Errorf("service call cancelled during retry: %w", ctx.Err())
            case <-time.After(delay):
            }
        }
        // ... try service call
    }
    return lastErr
}
```

**Application-Level Wiring**:
```go
// In main/app setup:
shutdownCtx, cancelShutdown := context.WithCancel(context.Background())
pluginCtx.ShutdownCtx = shutdownCtx

// In signal handler:
func handleShutdown() {
    cancelShutdown()  // All service calls with shutdownCtx exit immediately
    logger.Info("Cancelled shutdown context - service calls will exit quickly")
    // Continue cleanup...
}
```

**Key Elements**:
1. **Create shutdown context at app startup** - Single cancellable context for all plugins
2. **Pass through plugin context** - Available to all plugin managers
3. **Use in all service calls** - Every HA API call should accept and respect the context
4. **Cancel early in shutdown sequence** - Before waiting for other cleanup to complete
5. **Check context in loops** - Both before attempts and during delays

**Where Applied**:
- `cmd/app/run.go` - Creates `shutdownCtx` and cancels during SIGTERM handling
- `pkg/plugin/context.go` - `ShutdownCtx` field in plugin context
- `internal/ha/client.go` - `CallService()` and `CallServiceWithTarget()` respect context
- `internal/plugins/lighting` passes a cancellable child context to both cans and follower lux commands in opted-in rooms. Dark but awake cancels that context on entry, so a turn-on waiting in service retry backoff cannot relight the room.
- All plugin managers - Pass `ShutdownCtx` to service calls

**Benefits**:
- Graceful shutdown completes in seconds, not minutes
- No partial operations left hanging
- Clean exit even with many in-flight retries
- Works with existing context cancellation patterns

**Test That Validates This**:
- `TestClient_CallService_CancelledContext` - Verifies immediate return on cancelled context

**References**:
- Issue #559 - Propagate cancellable contexts for graceful shutdown
- Related to Lesson 9 (cancelling goroutines) but operates at a higher level

---

## External Resources

- [Effective Go - Concurrency](https://go.dev/doc/effective_go#concurrency) - Official Go concurrency guide
- [Go Concurrency Patterns](https://go.dev/blog/pipelines) - Pipelines and cancellation
- [go-deadlock](https://github.com/sasha-s/go-deadlock) - Runtime deadlock detection
- [errgroup package](https://pkg.go.dev/golang.org/x/sync/errgroup) - Structured concurrency
- [Common Concurrent Programming Mistakes](https://go101.org/article/concurrent-common-mistakes.html) - Comprehensive pitfall list
- [Goroutine Leaks - The Forgotten Sender](https://www.ardanlabs.com/blog/2018/11/goroutine-leaks-the-forgotten-sender.html) - Ardan Labs deep dive

---

## References

- Integration tests: `test/integration/integration_test.go`
- HA client: `internal/ha/client.go`
- State manager: `internal/state/manager.go`
- Mock server: `test/integration/mock_ha_server.go`

**Last Updated**: 2026-04-30
**Test Status**: All 11/11 integration tests passing with `-race` flag

---

## Lesson 14: Establish Clear Ownership When Multiple Systems React to the Same State Change

**Pattern**: When multiple systems handle the same state change, one system should have clear authority; others should defer.

**Why**: When a state variable change triggers multiple handlers (each with different logic), they race to update shared output state. Without coordination, the "wrong" handler may win, leaving the system in an inconsistent state.

**Problem Scenario** (Fixed in [Issue #599](https://github.com/NickBorgersOnLowSecurityNode/home-automation/issues/599)):

When `isWakeSequenceActive` becomes true, two systems raced:

```go
// System 1 — Zone Manager (should win):
// Sees isWakeSequenceActive=true → activates "morning" zone → sets musicPlaybackType="morning"

// System 2 — Legacy selectAppropriateMusicMode (should NOT run):
// Sees isAnyoneAsleep=true → forces musicPlaybackType="sleep"
```

**The Mismatch**:
Zone manager correctly starts morning zone, but `selectAppropriateMusicMode` overwrites `musicPlaybackType="sleep"`. Downstream code (fade-in) sees "sleep" != "morning" and aborts, causing silent speakers.

**Error Symptoms**:
- Music type not matching active zone
- Fade-ins aborting due to "music type changed during fade"
- Expected music not playing despite correct zone activation

**Resolution (PR #639)**:
The dual-path architecture was eliminated entirely. Zones are now the **only** code path — configs without explicit zones auto-generate zones with proper triggers at load time. This removes the entire class of race conditions between the zone manager and the legacy `selectAppropriateMusicMode` path.

**Key Principles**:
1. **Single source of truth**: Only one system should control a shared output variable
2. **Eliminate dual paths**: Don't gate between old and new systems at runtime — make the new system the only path
3. **Document ownership**: Comments should explain which system has authority and why
4. **Test the race explicitly**: Write tests that simulate the interleaving (see `wakeup_scenario_test.go`)

**Where to Apply**:
- Migrating from legacy to new system (eliminate the legacy path entirely when possible)
- Multiple plugins reacting to same state variable
- Any handler that updates shared state also updated by other handlers

**Test That Validates This**:
- `TestScenario_WakeSequenceActive_MorningMusicActuallyPlays` - Verifies zone manager controls music type

**Production Impact**:
- **Before Fix**: Morning music never played during wake sequence; sleep music settings persisted
- **After Fix**: Zone manager controls music type, fade-ins complete successfully

---

## Lesson 15: Track Pending Writes to Suppress Echo-Back Races

**Pattern**: When writing state to Home Assistant, record the expected value so echo-backs can be recognized and suppressed.

**Why**: Home Assistant echoes back state changes via WebSocket `state_changed` events. When the Go app sets a value, the echo arrives asynchronously. Two race conditions arise:

1. **Stale echo-back**: HA echoes back the *old* value before processing the write. This overwrites the cache with stale data and fires phantom handler notifications.
2. **Correct echo-back**: HA echoes back the *new* value after processing the write. Without tracking, this is indistinguishable from a genuine external change and triggers redundant handler notifications.

**Race Scenario (Without Fix)**:
```
T+0ms:  SetBool("isAnyoneHome", true)    → cache = true
T+2ms:  HA echo: false (stale)           → cache = false ← WRONG
T+3ms:  Subscribers notified: true→false  ← PHANTOM
T+50ms: HA echo: true (correct)          → cache = true
T+51ms: Subscribers notified: false→true  ← PHANTOM
```

**Implementation**:
```go
type Manager struct {
    // ...
    pendingWrites map[string]interface{}  // Protected by cacheMu
}
```

**Write Path** (`SetBool`, `SetString`, `SetNumber`, `SetJSON`):
1. Update cache with new value
2. If there's an active HA subscription for this entity, record `pendingWrites[key] = value`
3. Sync to HA
4. If HA sync fails, rollback both cache and pending write
5. Notify subscribers

**Receive Path** (subscription callback):
1. Check if `pendingWrites[key]` exists
2. If pending value == echo value: confirmed echo-back → clear pending, return (no notification)
3. If pending value != echo value: stale echo-back → suppress, return (no cache update)
4. If no pending: normal flow (compare with cache, update, notify)

**Key Details**:
- `pendingWrites` is protected by `cacheMu` (same lock as cache) for atomicity
- Only record pending writes when there's an active HA subscription (`hasActiveHASub`)
- `SyncFromHA` snapshots pending writes before clearing them. The snapshot remains the pre-sync value if
  a failed setter concurrently rolls the cache back before HA values are compared.
- Rapid writes update the pending value to the latest (last write wins)
- `SyncFromHA` notifies subscribers of values that differ from the cache. A write can reach HA while the
  call still fails (connection drops before the reply). The rollback then hides the change, and HA's
  event never arrives. Without this notification, plugins such as lighting never hear about the change.
  The first sync is silent because the cache is empty.

**Where Applied**:
- `internal/state/manager.go` - All Set* methods and subscription callback

**Tests That Validate This**:
- `TestSetBool_SuppressesEchoBack` - Echo from own write suppressed
- `TestSetBool_SuppressesStaleEchoBack` - Stale echo doesn't overwrite cache
- `TestSetBool_EchoBackConfirmsClearsPendingFlag` - Confirmed echo clears flag
- `TestSetString_SuppressesStaleEchoBack` - String variant
- `TestSetNumber_SuppressesStaleEchoBack` - Number variant
- `TestManager_EchoBackSuppression_RapidWrites` - Latest pending value wins
- `TestManager_EchoBackSuppression_HAFailureRollback` - Failure clears pending
- `TestManager_SetString_NoPendingWriteWithoutSub` - No pending without subscription
- `TestManager_SyncFromHA_ClearsPendingWrites` - SyncFromHA resets pending state
- `TestManager_SetString_WriteReachesHAButCallFails_ResyncNotifies` - Missed change reaches subscribers after resync
- `TestManager_SyncFromHA_NotifiesSubscribersOfMissedChanges` - Only changed values notify
- `TestManager_SyncFromHA_FirstSyncDoesNotNotify` - Startup sync stays silent
- `TestManager_SyncFromHA_PendingWriteSurvivesConcurrentRollback` - Resync retains the pre-rollback comparison value

---

## Lesson 16: Don't Use a Shared Scalar to Guard Concurrent Multi-Value Operations

**Pattern**: When multiple concurrent operations each need to track their own identity, don't rely on a single global variable that can only hold one value at a time. Use a concurrent-safe collection (e.g., a map protected by a mutex) to track all active operations independently.

**Why**: A single global variable creates a last-writer-wins race. When multiple goroutines start simultaneously, each writes its identity to the shared variable. Only the last write survives, causing all earlier goroutines to see a mismatch and abort.

**Race Scenario (Before Fix)**:
```
T+0ms:  Zone "winddown" starts    → sets musicPlaybackType = "winddown"
T+1ms:  Zone "sleep-prep" starts  → sets musicPlaybackType = "sleep-prep"  ← overwrites!
T+5ms:  winddown fade-in checks musicPlaybackType → "sleep-prep" ≠ "winddown" → ABORTS ← BUG
T+5ms:  sleep-prep fade-in checks musicPlaybackType → "sleep-prep" = "sleep-prep" → continues ✓
```

**Fix**: Check zone-level state (a map of active zones) instead of the global scalar. Critically, do NOT keep a fallback path that checks the global scalar — it defeats the fix:
```go
// WRONG: Single global variable can only represent one zone
musicType, _ := m.stateManager.GetString("musicPlaybackType")
if musicType != startingMusicType {
    // Aborts fade-in — but this is a false positive in multi-zone!
    return
}

// ALSO WRONG: Fallback path re-introduces the race (issue #777)
if m.zoneManager != nil {
    // ... zone check (correct) ...
} else {
    // Falls back to global musicPlaybackType check — STILL RACES
}

// RIGHT: Only use zone-level check, skip when zone manager is nil
if m.zoneManager != nil && !m.zoneManager.IsZoneActive(startingMusicType) {
    return  // Zone was genuinely stopped
}
// When zoneManager is nil, context cancellation provides safety
```

**General Pattern**:
- **Identify**: A shared variable that multiple goroutines read/write to track "am I still active?"
- **Problem**: The variable can only hold one value, but N goroutines need N independent values
- **Solution**: Replace with a concurrent-safe collection (map + mutex) where each goroutine checks its own entry
- **Corollary**: When replacing a check, remove the old path entirely. A fallback to the old check defeats the fix

**Where Applied**:
- `internal/plugins/music/fadein.go` - Multi-zone fade-in checks `IsZoneActive()` instead of global `musicPlaybackType`
- `internal/plugins/music/zone_manager.go` - `IsZoneActive()` checks the `activeZones` map (protected by `sync.RWMutex`)

**Tests That Validate This**:
- `TestFadeInSpeaker_MultiZone_DoesNotAbortWhenOtherZoneActive` - Both zones' fade-ins complete
- `TestFadeInSpeaker_ZoneRemoved_AbortsFadeIn` - Fade-in correctly aborts when zone is stopped
- `TestFadeInSpeaker_NoZoneManager_DoesNotAbortOnPlaybackTypeMismatch` - No abort when zone manager absent (issue #777)
- `TestMultiZoneStartup_BothZonesActive` - Both zones become active simultaneously

---

## Lesson 17: Serialize Calls to Congestion-Sensitive External Device Networks

**Pattern**: When calling external devices on a shared network (e.g., UPnP/SOAP on a Sonos mesh), serialize requests with inter-call delays instead of fanning out concurrently — even when the calls are logically independent.

**Why**: Device mesh networks like Sonos UPnP have limited capacity for concurrent SOAP requests. When 6 speakers received simultaneous `BecomeCoordinatorOfStandaloneGroup` calls, ~63% failed with `HTTPConnectionPool ReadTimeoutError` on port 1400. The devices share a mesh network and overwhelm each other when processing concurrent topology changes.

**Symptoms**:
- High failure rates on logically-independent device calls sent in parallel
- `HTTPConnectionPool ReadTimeoutError` or similar network-layer timeouts
- Failures are intermittent and load-dependent (work fine with 2 speakers, fail with 6)

**Fix**: Replace goroutine fan-out (`sync.WaitGroup` + goroutines) with a serial loop and inter-call delay:

```go
// BEFORE: Parallel fan-out overwhelms device mesh
var wg sync.WaitGroup
for _, speaker := range speakers {
    wg.Add(1)
    go func(s Speaker) {
        defer wg.Done()
        unjoin(s) // All hit mesh simultaneously
    }(speaker)
}
wg.Wait()

// AFTER: Serial with inter-call delay
for i, speaker := range speakers {
    unjoin(speaker)
    if i < len(speakers)-1 {
        time.Sleep(500 * time.Millisecond) // Let mesh settle
    }
}
```

**Key Insight**: Concurrency is not always faster. When the bottleneck is a shared external resource (device mesh, rate-limited API, shared bus), serialization with pacing can be both faster (fewer retries/timeouts) and more reliable than parallel execution.

**Where Applied**:
- `internal/plugins/music/fadein.go` - `breakSpeakerGroups()` serializes unjoin calls with 500ms inter-delay
- `internal/plugins/music/orchestration.go` - `removeSpeakersFromZone()` already used serial pattern

**Tests That Validate This**:
- `TestBreakSpeakerGroups/Unjoins_all_speakers_serially` - All speakers unjoined with mock sleep
- `TestBreakSpeakerGroups/Handles_unjoin_failures_gracefully` - Failures don't block subsequent speakers

---

## Lesson 18: Use `waitForServiceCallQuiescenceSince` When Asserting Absence of Async Service Calls

**Pattern**: After triggering an async handler, use `waitForServiceCallQuiescenceSince` (not `waitForProcessing` alone) before asserting that a service call was NOT made.

**Why**: `waitForProcessing` only synchronizes on the HA event handler fence — it waits for all goroutines registered through `state.Manager`'s handler dispatch to return. But handlers frequently spawn fire-and-forget goroutines (e.g., opening a garage door, launching zone orchestration) that are NOT covered by the handler fence. If you assert "no service call was made" immediately after `waitForProcessing`, a fire-and-forget goroutine spawned by the handler may still be in flight, causing a false pass before the goroutine makes its service call.

**Problem Scenario**:
```go
// ❌ WRONG: waitForProcessing doesn't cover fire-and-forget goroutines
server.SetState("input_boolean.nick_near_home", "on", nil)
waitForProcessing(t, manager)
// BUG: The security handler returns quickly after spawning a goroutine
// that may open the garage. That goroutine is NOT inside the handler
// fence — the assertion below can falsely pass before it runs.
garageCall := FindServiceCallWithEntityID(server.GetServiceCallsSince(snapshot), "cover", "open_cover", "cover.garage_door_door")
assert.Nil(t, garageCall, "Garage should NOT open")
```

**Correct Approach**:
```go
// ✅ CORRECT: quiescence waits until all fire-and-forget goroutines settle
snapshot := server.ServiceCallCount()
server.SetState("input_boolean.nick_near_home", "on", nil)
waitForProcessing(t, manager)
waitForServiceCallQuiescenceSince(t, server, snapshot, 200*time.Millisecond)
// Safe: service call count has been stable for 200ms — any goroutines
// spawned by the handler have either completed or did not run.
garageCall := FindServiceCallWithEntityID(server.GetServiceCallsSince(snapshot), "cover", "open_cover", "cover.garage_door_door")
assert.Nil(t, garageCall, "Garage should NOT open")
```

**Helper Selection Table**:

| Scenario | Helper to Use |
|----------|--------------|
| Assert a specific call **was** made | `waitForServiceCallSince(t, server, snapshot, domain, service, msg)` |
| Assert a specific call **was** made (with entity) | `waitForServiceCallWithEntitySince(t, server, snapshot, domain, service, entityID, msg)` |
| Assert a call **was NOT** made after async trigger | `waitForProcessing` + `waitForServiceCallQuiescenceSince(t, server, snapshot, 200ms)` |
| Wait for multiple async calls to finish and stabilize | `waitForServiceCallsToStabilizeSince(t, server, snapshot, window)` |
| Assert call count reaches N | `waitForServiceCallCountSince(t, server, snapshot, n, msg)` |

**`waitForServiceCallQuiescenceSince` vs `waitForServiceCallsToStabilizeSince`**:

These helpers look similar but serve different purposes:
- `waitForServiceCallsToStabilizeSince` **requires at least one call to appear first** before it checks for stability — it will time out if no call is ever made. Use this when you expect a service call and want to wait for all related calls to complete.
- `waitForServiceCallQuiescenceSince` **does not require any calls** — it succeeds immediately if no calls appear and the count stays stable. Use this when zero calls is the expected outcome.

**Where Applied**:
- `test/integration/scenario_security_test.go` — Garage door absence assertions after Nick passes through `near_home` geofence during departure
- `test/integration/scenario_sexmode_test.go` — No-scene and no-duplicate service call assertions after sex mode activation

**References**:
- PR #1033 — Replaced five `waitForProcessing`-only guards with `waitForProcessing` + `waitForServiceCallQuiescenceSince`

---

## Lesson 19: Fence Between GIVEN and WHEN Phases to Prevent Handler Goroutine Races

**Pattern**: After all GIVEN-phase `server.SetState()` calls, call `waitForProcessing` (or `waitForBoolState`) before the first WHEN-phase `SetState`. Additionally, for `input_boolean.*` entities that `InitializeStates()` already sets to `"off"`, omit the redundant GIVEN-phase `SetState` entirely.

**Why**: `MockHAServer.SetState()` is not idempotent — it always broadcasts a `state_changed` event regardless of whether the value actually changed. Each broadcast causes the app's event handler to spawn a goroutine. If a GIVEN-phase goroutine is still running when the WHEN-phase `SetState` arrives milliseconds later, both goroutines race to update the same derived state, producing flaky results.

**Race Scenario (Without Fix)**:
```
T+0ms:  GIVEN: server.SetState("switch.sync_box_power", "off", ...)
        → broadcasts state_changed → spawns goroutine G1
T+2ms:  WHEN:  server.SetState("switch.sync_box_power", "on", ...)
        → broadcasts state_changed → spawns goroutine G2
T+3ms:  G1 runs: sees "off" → sets isTVon=false
T+4ms:  G2 runs: sees "on"  → sets isTVon=true   ← correct result (lucky ordering)

// But if scheduling flips G1/G2:
T+3ms:  G2 runs: sees "on"  → sets isTVon=true
T+4ms:  G1 runs: sees "off" → sets isTVon=false   ← STALE RESULT (flaky failure)
```

**Correct Pattern**:
```go
// GIVEN: Initialize entities to their test-scenario starting values.
server.SetState("media_player.sony_xr_65a80k", "off", map[string]interface{}{})
server.SetState("switch.sync_box_power", "off", map[string]interface{}{})

// Fence: drain all GIVEN-phase handler goroutines before the WHEN phase.
// waitForBoolState polls until derived state settles; also acceptable: waitForProcessing.
waitForBoolState(t, manager, "isTVon", false, "isTVon should be false when sync box is off")

// WHEN: trigger the event under test.
server.SetState("switch.sync_box_power", "on", map[string]interface{}{})
```

**Key Elements**:
1. **Know which entities have defaults**: `MockHAServer.InitializeStates()` pre-sets `input_boolean.*` entities to `"off"`. See `pkg/testutil/mock_ha_server.go`. All other domains (`switch.*`, `media_player.*`, `select.*`, etc.) start absent from the states map — their first `SetState` call is a necessary initialization, not a redundant one.
2. **Omit truly redundant calls**: For `input_boolean.*` entities, don't call `SetState("off", ...)` if the scenario needs `"off"` as the starting value — `InitializeStates()` already handles that. Add a comment explaining the omission rather than silently dropping the call.
3. **Drain before WHEN**: After all GIVEN-phase `SetState` calls, call `waitForProcessing` or `waitForBoolState` to ensure all spawned goroutines finish before the next state change.
4. **One SetState per entity per phase**: Multiple calls to the same entity in quick succession compound the race window.

Before manually ticking a scheduler or advancing a fake clock, wait for the callback to finish, not just for
the cache or shadow state to show the input. With `MockHAServer`, a `GetAllStates` round trip after `SetState`
ensures the client has received and queued the event; `WaitForHandlers` then waits for the callback to finish
queuing scheduler work or arming the timer.

**Where Applied**:
- `test/integration/scenario_tv_test.go` - `TestScenario_TVOffSyncBoxOn` and `TestScenario_SyncBoxPowerOnRecalculates` (PR #1045): added `waitForBoolState` fence between GIVEN and WHEN phases to prevent GIVEN-phase handler goroutines from racing with WHEN-phase events.

**Tests That Validate This**:
- `TestScenario_TVOffSyncBoxOn` - `waitForBoolState(isTVon=false)` used as GIVEN/WHEN fence
- `TestScenario_SyncBoxPowerOnRecalculates` - `waitForBoolState(isTVon=false)` used as GIVEN/WHEN fence for simultaneous HDMI input + power-on events

---

## Lesson 20: Serialize Per-Entity Event Handlers via Channel Queues to Prevent Out-of-Order Execution

**Pattern**: Route state-change events for each entity through a dedicated buffered channel, processed by a single goroutine, so handlers for the same entity run FIFO while handlers for different entities run in parallel.

**Why**: Without this, concurrent goroutines dispatched for successive events on the same entity can execute out of order. If event N+1 arrives while N's handler is still running, a new goroutine starts immediately and may finish before N, producing incorrect state.

**Race Scenario (Before Fix)**:
```
Entity "sensor.test": event "first" fires  → spawns G1 (slow)
Entity "sensor.test": event "second" fires → spawns G2 (fast)
G2 finishes: handler sees "second"
G1 finishes: handler sees "first"   ← stale — flaky tests and incorrect state
```

**Correct Approach**: One buffered channel per entity; a single goroutine drains each queue. Successive events for the same entity are processed FIFO. Events for different entities still run in parallel (separate queues). All handlers for a single event run concurrently, but the queue worker waits for all to finish (`eventWg.Wait()`) before dequeuing the next event.

**Current Implementation** (queue lookup and send are inlined in `handleEvent`; `getEntityEventQueue` no longer exists as a separate function):

```go
// Hold entityDispatchMu across lookup and send to prevent a race with Disconnect,
// which closes queue channels under the same lock. A non-blocking send avoids
// blocking receiveMessages when the queue is full (which would deadlock if a
// queued handler awaits a HA response that receiveMessages needs to deliver).
c.entityDispatchMu.Lock()
queue, ok := c.entityEventQueues[eventData.EntityID]
if !ok {
    queue = make(chan entityEventJob, entityEventQueueSize)
    c.entityEventQueues[eventData.EntityID] = queue
    go c.processEntityEventQueue(queue) // goroutine start is intentionally inside the lock
}
select {
case queue <- entityEventJob{...}:
default:
    // Drop + decrement handlerCount to avoid leak; log the drop.
    for range entries {
        c.handlerCount.Add(-1)
    }
    c.logger.Warn("entity event queue full, dropping event", ...)
}
c.entityDispatchMu.Unlock()
```

**Why the non-blocking send**: Holding `entityDispatchMu` across a blocking channel send would deadlock: a full queue means a queued handler is running, and that handler may call back into HA, requiring `receiveMessages` to deliver a response — which cannot happen if `receiveMessages` is blocked on the send. The `select`/`default` drops the event and logs it instead of deadlocking. The 256-slot buffer makes drops extremely unlikely at home automation event rates.

**Lifecycle — Close Channels on Disconnect**: The drain goroutines exit when the channel is closed. Always close all entity queue channels during shutdown. **Important**: before closing, wait for `receiveMessages` to exit via `<-receiveDone` so `handleEvent` can no longer send to these channels — see full sequence in `Disconnect()`.

```go
// In Disconnect(), after clearSubscribers():
c.entityDispatchMu.Lock()
for _, ch := range c.entityEventQueues {
    close(ch)
}
c.entityEventQueues = make(map[string]chan entityEventJob)
c.entityDispatchMu.Unlock()
```

**Lock ordering**: `entityDispatchMu` is acquired after `subsMu` (which is released before the `entityDispatchMu.Lock()` call in `handleEvent`). This ordering is consistent across all callers.

**Where Applied**: `internal/ha/client.go` — `handleEvent`, `processEntityEventQueue`, `Disconnect`

**Test That Validates This**: `TestClient_HandleEventSerializesHandlersPerEntity`

**References**: PR #1076 (Issue #1074); non-blocking send refinement added in PR #1079 (Issue #1081)

---

## Lesson 21: Copy-Under-Read-Lock to Protect Slices Appended During Setup

**Pattern**: When a slice is appended to by setup goroutines (`Subscribe*`) and iterated by event-driven goroutines (`captureInputs`), protect it with a `sync.RWMutex`. Writers hold `mu.Lock()` around each `append`; the reader takes `mu.RLock()`, copies the slice, releases the lock, then iterates the copy.

**Why**: During plugin startup, `SubscribeToState()`, `SubscribeToEntity()`, and `SubscribeToSensor()` append to `subscribedStateKeys` and `subscribedHAEntities` on the main goroutine. Simultaneously, incoming HA events trigger `captureInputs()` on a separate goroutine, which iterates the same slices. Go's race detector flags this as a concurrent read/write data race.

**Race Scenario (Before Fix)**:
```
Main goroutine (plugin setup):           HA event goroutine:
SubscribeToState("dayPhase", ...)        (dayPhase event arrives during setup)
  → append(subscribedStateKeys, key)     → captureInputs() reads subscribedStateKeys
                                           ← DATA RACE: concurrent read + write
```

**Correct Approach**:
```go
// Writer (setup, called once per subscription):
h.mu.Lock()
h.subscribedStateKeys = append(h.subscribedStateKeys, key)
h.mu.Unlock()

// Reader (called on every state-change event):
h.mu.RLock()
stateKeys := make([]string, len(h.subscribedStateKeys))
copy(stateKeys, h.subscribedStateKeys)
h.mu.RUnlock()
// Iterate stateKeys (the copy) — lock is NOT held during slow HA/state calls
for _, key := range stateKeys { ... }
```

The copy-under-lock pattern is important: holding the read lock across the entire iteration would block writers and could hold the lock across slow operations (HA `GetState` calls, state manager reads). Copying and releasing first keeps the critical section minimal.

**Where Applied**: `internal/shadowstate/subscription_helper.go` — `SubscribeToState`, `SubscribeToEntity`, `SubscribeToSensor` (writers) and `captureInputs` (reader)

**Discovered By**: Go race detector (`-race`) on integration tests; vacuum plugin test triggered it.

**References**: PR #1110 (Issue #1107)

---

## Lesson 22: Hold the Lock Across Network I/O When the Remote Side Rotates a Credential

**Pattern**: Holding a mutex across an HTTP call is normally a bug — it blocks every other caller for the length of a network round trip. It is the right call when the remote service invalidates the old credential the moment it issues a new one. Then a second concurrent call does not just waste a request: it destroys the credential the first call is about to store.

**Why**: Tesla's OAuth refresh rotates the refresh token. The moment Tesla issues a replacement, the token used to request it stops working. Two callers that both see an expired access token both send the same refresh token. Tesla serves the first and rejects the second, and the loser is left holding a token that no longer exists. Recovering means a person opening a browser and authorizing again.

**Race Scenario (Before Fix)**:
```
Poll loop goroutine:                     Reset() goroutine:
AccessToken()                            AccessToken()
  mu.Lock(); read tokens; mu.Unlock()      mu.Lock(); read tokens; mu.Unlock()
  → sees expired, refresh_token = R0       → sees expired, refresh_token = R0
  POST /token (refresh_token=R0)           POST /token (refresh_token=R0)
  ← 200, new pair (R1)                     ← 400, R0 was just invalidated
  persist(R1)                              integration is now broken until
                                           someone re-authorizes in a browser
```

This is reachable, not theoretical: `Reset()` calls `Poll()` from the reset coordinator's goroutine while the plugin's own ticker is running.

**Correct Approach**:
```go
// The expiry check and the refresh happen under ONE lock. A caller that
// arrives mid-refresh waits, then re-reads and reuses the fresh token.
func (a *Authenticator) AccessToken(ctx context.Context) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	tokens, err := a.currentLocked()
	if err != nil {
		return "", err
	}
	if tokens.Valid(a.now(), refreshSkew) {
		return tokens.AccessToken, nil
	}
	refreshed, err := a.refreshLocked(ctx, tokens.RefreshToken)  // network I/O, lock held
	if err != nil {
		return "", err
	}
	return refreshed.AccessToken, nil
}
```

Two things make the held lock affordable:

- It is rare. Tesla's access tokens last 8 hours, so the refresh path runs about three times a day.
- The HTTP client has a 30-second timeout, so the worst-case wait is bounded. A lock held across an *unbounded* network call would still be a bug.

**Naming convention**: helpers that assume the caller already holds the lock are suffixed `Locked` (`currentLocked`, `persistLocked`, `refreshLocked`) and say so in their doc comment. Without that, someone calls `current()` from inside `AccessToken()` and self-deadlocks on the next edit.

**Testing it**: a test that merely starts N goroutines will pass against the broken code, because the first caller finishes before the others begin. The test needs two things to have teeth — a start barrier so every caller enters at once, and a delayed response from the fake server so the window stays open:

```go
server.delay = 100 * time.Millisecond   // hold the refresh in flight
ready.Wait()                            // every caller is parked
close(start)                            // release them together
done.Wait()

assert.Equal(t, 1, server.Requests())   // reports 16 without the fix
```

**Related — single-flight on the expensive operation**: `Manager.Poll()` carries an `atomic.Bool` for the same reason at a coarser grain. `Reset()` and the ticker can both call it, and each poll spends billable Fleet API requests. The second caller is dropped rather than queued, because it would only re-read what the first is already fetching.

**Where Applied**: `internal/tesla/oauth.go` — `AccessToken`, `Exchange`, `Authorized`, and the `*Locked` helpers. `internal/plugins/tesla/manager.go` — `Poll`.

**Discovered By**: AI code review on PR #1157; four independent reviewers flagged the same window.

**References**: PR #1157

---

## Lesson 26: Mutex-Serialized Generation Counter for Check-Then-Act Cancellation

**Pattern**: Hold a shared mutex across both the generation check **and** the resource command. Increment the generation counter when a new owner takes over. A goroutine that sees its generation is stale must return without acting.

**Why not `context.Context`**: `ctx.Done()` leaves a window between the check and the action — a goroutine can read a live context, be pre-empted, and then issue a command after the new owner has already started. Holding the same mutex for both the check and the command closes that window entirely: the new owner cannot increment the generation until every in-flight command step has released the lock, and stale goroutines cannot issue a command step until after the owner has incremented and released.

**Problem Scenario** (Fixed in [PR #1285](https://github.com/NickBorgersOnLowSecurityNode/home-automation/pull/1285), Issue #1283):

The bedroom fade-out goroutine issues one `volume_set` call per step, then sleeps up to 59 seconds before the next step. Wake music starts during that sleep. With context-based cancellation, the goroutine could check `ctx.Done()`, see the context live, and then — after the scheduler switches to wake-music setup — issue a `volume_set` that undercuts the wake music volume.

```
Fade goroutine:                             scheduleWakeMusic:
─────────────────────────────               ────────────────────────────────────
select { case <-ctx.Done(): ... }           (not yet cancelled)
← context is not cancelled — passes guard
                                            cancelFunc() // cancels context
                                            SetString("musicPlaybackType", "wakeup")
haClient.CallService(volume_set, 0)  ← STALE COMMAND still runs!
```

**Correct Approach**:

```go
type Manager struct {
    fadeMu         sync.Mutex
    fadeGeneration uint64
}

// When a new fade begins:
func (m *Manager) handleBeginWake() {
    m.fadeMu.Lock()
    m.fadeGeneration++
    fadeGeneration := m.fadeGeneration
    m.fadeMu.Unlock()

    go m.fadeOutSpeakerGeneration(speaker, fadeGeneration)
}

// In the fade goroutine, before every volume command:
func (m *Manager) fadeOutSpeakerGeneration(speaker string, fadeGeneration uint64) {
    for each step {
        // ... compute next volume ...

        // Serialize generation check with the volume command.
        m.fadeMu.Lock()
        if fadeGeneration != m.fadeGeneration {
            m.fadeMu.Unlock()
            return  // Stale — wake music has taken over
        }
        m.haClient.CallService(..., "volume_set", ...)  // lock held across network call
        m.fadeMu.Unlock()
    }
}

// When wake music takes over — atomically bumps generation and sets state.
func (m *Manager) scheduleWakeMusic() {
    m.fadeMu.Lock()
    m.fadeGeneration++                        // Stale fade goroutines will return
    m.stateManager.SetBool("isFadeOutInProgress", false)
    m.stateManager.SetString("musicPlaybackType", "wakeup")
    m.fadeMu.Unlock()
}
```

**Key Elements**:
1. **Monotonic `uint64` counter** — simple to reason about; never wraps in practice.
2. **Single shared mutex** — same `fadeMu` held by both the fade goroutine (around each volume command) and the new owner (around the generation bump + handoff state changes).
3. **Lock held across the network call** — this is the deliberate choice that closes the TOCTOU window. It is acceptable when the critical section is bounded (5 s timeout per command) and contention is rare (the adaptive inter-step delay is 1–59 s, so the mutex is uncontended when wake music fires).
4. **New owner increments before setting output state** — the state changes happen inside the same critical section, so stale goroutines can never observe a newer owner's state changes and then overwrite them.

**Contrast with Lesson 23 (Claim Guard State Before Releasing the Lock)**:
Lesson 23 prevents a concurrent second caller from *starting* the same operation. This pattern prevents an older goroutine that *already started* from completing its remaining steps after ownership transfers.

**Contrast with Lesson 9 (Cancel Concurrent Goroutines with `context.Context`)**:
`ctx.Done()` is a cooperative, non-atomic check; a goroutine that is pre-empted between the check and the action may still issue the command. Hold the shared mutex across both when even a one-step gap is unacceptable.

**Side Effects to Know**:
- **Multi-speaker commands are serialized**: each goroutine acquires `fadeMu` before its `volume_set`, so parallel bedroom-speaker goroutines queue behind each other. For one or two speakers this is harmless.
- **Wake-music start is blocked up to one `volume_set` timeout** (5 s): `scheduleWakeMusic` blocks on `fadeMu.Lock()` until whatever fade goroutine currently holds it completes its `CallService`. No deadlock — the WebSocket receive loop is not blocked on `fadeMu`.

**Where to Apply**:
- When a goroutine issues resource commands in a loop and must not act after a newer owner has taken over.
- When the resource is a speaker volume, motor position, or similar stateful hardware where even a single command after handoff is incorrect.
- When context cancellation leaves an unacceptable window between the check and the action.

**Where Applied**:
- `internal/plugins/sleephygiene/manager.go` — `fadeMu` / `fadeGeneration` guards bedroom speaker volume commands during fade-out

**Test That Validates This**:
- `TestScenario_WakeMusic_CancelsStaleBedroomFade` — Runs fade to near-completion, starts wake music mid-step, asserts no subsequent bedroom `volume_set` from the stale goroutine

**References**:
- PR #1285 (Issue #1283) — Initial implementation

---

## Lesson 23: Claim Guard State Before Releasing the Lock

**Pattern**: When a boolean flag guards against duplicate execution, set it to the "claimed" state within the same critical section as the check — not after releasing the lock and running side effects.

**Why**: If the guard is checked under the lock but set only after the lock is released and side effects have run, a concurrent caller can pass the guard check before the flag is claimed. Both callers then run every side effect, defeating the guard entirely.

**Race Scenario (Before Fix)**:
```
Goroutine A (first HA event):     Goroutine B (concurrent HA event / Reset):
─────────────────────────────     ────────────────────────────────────────────
mu.Lock()                         mu.Lock() ← waits for A
isActive == false → proceed
mu.Unlock()                       isActive == false → proceed (PASSES GUARD!)
saveMusicState()                  mu.Unlock()
setScene()                        saveMusicState()  ← duplicate!
setEightSleep()                   setScene()        ← duplicate!
                                  setEightSleep()   ← duplicate!
mu.Lock()
isActive = true   ← too late
mu.Unlock()
```

**Error Symptoms**:
- Every service call (scene, music, device) runs twice on a duplicate activation event
- No log indication because the guard check passes correctly on each goroutine individually

**Correct Approach**:
```go
// ✅ GOOD: Claim before unlock — concurrent callers see isActive=true and exit early
func (m *Manager) handleSexModeOn() {
    m.mu.Lock()
    if m.isActive {
        m.mu.Unlock()
        return
    }
    // Claim activation BEFORE running side effects.
    m.isActive = true
    m.activatedAt = time.Now()
    m.mu.Unlock()  // Now safe to unlock — concurrent callers see isActive=true

    m.saveMusicStateAndActivate()
    m.setScene()
    m.setEightSleepToColdest()
    // ...
}
```

**Key Insight**: The side effects happen outside the lock (correct — lock must not be held across I/O), but the guard flag is set inside the lock before the side effects run. The lock window is briefly expanded to cover the flag assignment, not the I/O.

**Trade-off**: If a side effect panics or fails partway through, `isActive` remains `true` and the handler is permanently blocked until the next deactivation event. This is strictly better than the old behavior (where a partial execution left `isActive=false` and would repeat everything on the next trigger), but callers that want retry-on-failure would be blocked.

**Where to Apply**:
- Any guard flag that protects against duplicate execution of expensive or stateful operations
- `Start()` / `Activate()` / `Enable()` patterns where concurrent triggers should be idempotent
- Handlers where the flag is set inside a critical section but the work runs outside

**Applied In**: `internal/plugins/sexmode/manager.go` — `handleSexModeOn()` (PR #1173)

**Related**: The mirror pattern — `handleSexModeOff` has the same shape; a concurrent "on" during deactivation is silently dropped. Not fixed in this PR but worth knowing.

## Lesson 24: Serialize Stateful Read/Plan/Update Cycles

**Pattern**: Protect the entire operation when it reads shared state, plans mutations, and then applies them. Locking the individual map accesses is insufficient because another operation can build a conflicting plan between those steps.

**Why**: Music zone resolution can be triggered both by a debounce timer and by direct callers. Concurrent resolutions could both read the sleep-prep zone, then one perform a seamless sleep transition while the other applied a stale full stop/start plan. The stale plan faded out and regrouped speakers that should have continued playing.

**Where Applied**:

- `internal/plugins/music/zone_manager.go` — `resolutionMu` serializes `ResolveZonesWithContext` while the existing `mu` continues to protect individual zone-state accesses. The companion `resolving` flag prevents synchronous same-goroutine re-entry from deadlocking on `resolutionMu`.
- Asynchronous playback startup is outside `resolutionMu`. Each attempt checks that the zone is still current and copies it under `mu` before issuing speaker commands. The participant slice can be shared with the snapshot because membership updates replace it rather than editing its backing array. A retry takes a fresh snapshot.
- `internal/plugins/dayphase/manager.go` — `updateMu` prevents a periodic recalculation from publishing a stale phase after a newer explicit reset.

**References**: Issues #1171, #1564, #1755

## Lesson 25: A Local State Cache Is Only Valid While Subscribed and Seeded

**Pattern**: `ha.Client.GetState` answers from an in-memory copy of every entity, kept current by `state_changed` events. It trusts that copy only in the `valid` state. In any other state it falls back to a live `get_states`, so it is slow but never stale.

**Why**: Each `get_states` returns all ~1,800 entities (~0.9 MB). Callers use `GetState` in loops and handlers, and bursts of 350-430 MB overflowed a network receive ring and stalled the connection.

**Rules** (`internal/ha/state_cache.go`):
- States: `disconnected` (no confirmed subscription) → `unseeded` (subscribed) → `warming` (one GetState caller owns the seed fetch; others wait for it) → `valid`.
- `GetState` re-checks the cache after `beginSeed` regardless of whether `done` is nil. When `beginSeed` returns `done==nil`, it means the cache is already valid (common case) or another goroutine finished seeding between the caller's initial miss and the `beginSeed` call (warming→valid race window). Skipping this re-check in the `done==nil` path caused an unnecessary live `get_states` fallback. Fixed in PR #1214.
- Every disconnect, explicit or detected, drops to `disconnected` before a reconnect can start. An undecodable event drops to `unseeded`, and the next `GetState` re-seeds.
- Events that arrive during the seed are recorded and merged over the snapshot. The event wins unless the snapshot's `last_updated` is strictly newer, and removals always win. An old snapshot never overwrites a newer event.
- An epoch counter fences each connection, so a seed or subscription ack from a dropped connection cannot validate a newer one.
- The cache is updated in `handleEvent` before subscribers are queued, so a handler calling `GetState` sees the value that woke it.
- Stored states are never mutated. Readers and subscribers receive deep copies.
- The cache lock is a leaf lock: no I/O and no other locks while it is held.
- `GetAllStates` stays a live fetch on purpose. `SyncFromHA` relies on a fresh view after reconnect.

## Lesson 27: Observers Must Publish Even When Another Subscriber Updated the Value First

**Pattern**: Give one component ownership of derived values and their timers. An observer can request recalculation, but it must publish its diagnostic snapshot even if recalculation leaves the values unchanged.

**Why**: The computed-state registry starts before State Tracking, calculates derived presence and sleep, and owns the departure debounce timer. By the time State Tracking requests recalculation, the registry may already have updated the shared values. Skipping the shadow callback when nothing changes would leave the shadow snapshot stale even though consumers read the current values.

**Where Applied**: `internal/state/helpers.go` — every input change invokes the State Tracking callback, even when no derived value changed, so its shadow snapshot stays aligned with the authoritative state (Issue #1265).

---

## Lesson 28: Serialize HTTP Requests to a Server That Has Internal Output-Capture Races

**Pattern**: When a third-party server captures each command's output by swapping process-wide state without a lock, the client must ensure only one HTTP request is in flight at a time — across all client instances that share the same server URL.

**Why**: soco-cli swaps process-wide stdout per request with no internal lock. When two requests overlap, both commands run on the speaker but one HTTP response carries an empty `result` with `exit_code 0`. For volume reads during fade-out this caused a sleep-zone speaker to fade from 0 instead of its real volume (issue #1431).

**Key distinction from Lesson 17**: Lesson 17 serializes device-mesh calls (UPnP/SOAP to Sonos) to avoid overwhelming the mesh. This lesson serializes HTTP client-to-server calls because the server's internal concurrency model is broken. The fix lives in the Go client, not in inter-call delays.

**Key implementation detail — why a buffered channel and not a mutex**: A `sync.Mutex` cannot be released by `ctx.Done()` while waiting to acquire it. A buffered channel of capacity 1 lets a cancelled caller bail out of the queue without holding the lock, while a caller that has acquired the token holds it for the full attempt.

**Key implementation detail — `context.WithoutCancel` for in-flight requests**: Once a request is sent, the caller's context deadline must not abort it — soco-cli keeps running the command anyway. Stripping the parent context and using only `attemptTimeout` prevents the caller's short deadline from abandoning a sent request and creating an overlap for the next one.

**Key implementation detail — process-wide lock map**: Multiple plugins create their own `SoCoClient` instances. If each held a separate lock they could send simultaneously. `socoRequestLocks sync.Map`, keyed by base URL, ensures all clients of the same soco-cli server share one token.

**Retry policy consequence**: A client-side timeout must not be retried, because the command is still running in soco-cli and a retry would cause the overlap the lock was added to prevent. Only errors that definitively prove the request never reached soco-cli are retried: dial errors and HTTP 502/503/429.

**Where Applied**: `internal/plugins/music/sococli.go` — `SoCoClient.doGetResultCtx`, `socoRequestLocks`, `socoRequestLock`

**Tests**: `TestSoCoClient_OneRequestInFlight`, `TestSoCoClient_UngroupCtxHoldsTurnPastCallerDeadline`, `TestSoCoClient_CancelledCallerIsNotSent`, `TestSoCoClient_NoRetryAfterClientTimeout`, `TestScenario_WakeFadeOut_SoCoRequestsDoNotOverlap`

**References**: Issue #1431, PR #1436

---

## Lesson 29: Record State Before the Network Call, Restore on Failure

**Pattern**: When a callback can arrive while a network call is in flight, record the new state *before* sending. If the send fails, restore under a pointer-identity guard.

**Why**: Some lights report their new level to the plugin while the service call is still in flight. If the command is recorded only after the call returns, the in-flight callback compares the report against the *previous* command. The report matches the new commanded level but not the old recorded one — so it looks like a manual change and the room is incorrectly held.

**Key details**:
- In the cans path, `luxEvaluate` reads group-member starting levels outside `luxMu`. After reacquiring the lock, it checks for a confirmed hold and a pending confirmation before recording the command. A light report can start or confirm a hold during the reads.
- Record the new command under the lock, then release the lock before calling out.
- On failure, re-acquire the lock and check `st.cmd == newCmd` (pointer identity) before restoring. A concurrent evaluation may have already replaced it; in that case, the rollback must not overwrite the replacement.
- This is distinct from Lesson 15 (suppress echo-backs from the state manager). That lesson guards against the plugin's own writes echoing back through the HA event bus. This lesson guards against callbacks that arrive *during* the outbound service call, before the plugin has recorded what it sent.

**Where Applied**: `internal/plugins/lighting/luxcontrol.go` — `luxEvaluate` (cans) and `luxDriveFollowers` (follower lights)

**Tests**: `TestLux_ReportDuringServiceCallIsNotManual`, `TestLuxFollowers_FailedSendKeepsThePreviousCommand`

**References**: PR #1485

---

## Lesson 30: Cleanup Must Verify Ownership Before Mutating Shared Resources

**Pattern**: When one resolution starts a new owner before updating an old owner, old-owner cleanup must conditionally remove bookkeeping and recheck ownership before issuing device commands.

**Why**: A music zone resolution can assign a speaker to a newly started zone, then update an older zone that previously contained the same speaker. Unconditional deletion erased the new assignment, so its delayed join appeared stale. Concurrent cleanup from the old zone could also fade and unjoin the speaker after reassignment.

**Where Applied**: `internal/plugins/music/zone_manager.go` preserves assignments owned by another zone, and `internal/plugins/music/zones.go` skips stale fade/unjoin cleanup (Issue #1508). Seamless volume ramps check the exact zone assignment before each step so clearing assignments during a manual hold also retires the old ramps. A pending SoCo-CLI volume, mute, shuffle, or repeat write, SoCo-CLI asynchronous follower join or removal, Tidal or M3U queue startup sequence, or Home Assistant service call keeps its original cancellation context through retries so hold release cannot revive it. Best-effort unjoin also uses the hold context, with a short Home Assistant timeout and a single SoCo-CLI attempt. SoCo-CLI commands already sent may finish. Playback recovery uses the monitor context, which is cancelled when the hold begins.

**Test**: `TestScenario_ZoneUpdateDoesNotCancelJoinForReassignedSpeaker`

---

## Lesson 31: One Policy Lock for Controllers That Share a Device, and an Identity Check for Fired Timers

**Problem.** The load shedding plugin had two controllers (load shedding and thermal battery) that wrote the
same thermostats, and four locks that each guarded a few fields. A decision took and released several locks
on its way, so another decision or a timer could run between two of its steps. One case: a rate-limited
action waited on a `time.AfterFunc` timer. The timer fired while the handler for the opposite energy level
was in progress. The handler then cancelled the action, but the timer callback had already taken it, and it
sent its thermostat commands after the level had changed.

**Pattern.**

1. Give the plugin one policy lock. Every entry point (state handlers, reset, stop, each timer) takes it and
   holds it for the whole decision, including the service calls. Inner functions assume the lock is held.
2. Put every command to the shared device behind one type (here `thermostatArbiter`). It has no lock of its
   own, and it records the plugin's policy claim for each device, not confirmed device state.
3. `Timer.Stop` cannot stop a callback that has already started. Pass the pending action to the callback, and
   let the callback compare it with the current pending action under the lock. If they differ, return.

```go
action := &deferredAction{...}
m.deferredAction = action
m.deferredTimer = time.AfterFunc(delay, func() { m.executeDeferredAction(action) })

func (m *Manager) executeDeferredAction(action *deferredAction) {
    m.mu.Lock()
    if m.deferredAction != action { // cancelled or replaced while this call waited for the lock
        m.mu.Unlock()
        return
    }
    // ... run the action under the lock
}
```

**Cost.** A slow service call delays the next decision. That is acceptable here: the decisions are rare, and
their commands must not interleave. Keep a separate leaf lock only for data that needs no ordering with the
policy, such as a forecast cache. Take it inside the policy lock, never the other way round.

4. A state-change handler must not take the policy lock if a decision that holds the lock can cause that state
   change. A client may deliver the change while the decision still waits for its own service call. Let the
   handler wake one worker goroutine through a buffered channel of size 1; the worker takes the lock
   (`handleWindowsInput` and `runWindowsReconciler` in `windows.go`).
   The handler separately records each off report so a coalesced wake cannot erase the feedback needed to
   resolve a pending pause. Only the reconcile pass updates thermostat claims under the policy lock.

**Where applied.** `internal/plugins/loadshedding/` (`Manager.mu`, `thermostats.go`, `shedding.go`).
Regression test: `TestScenario_ThermostatArbiter_CancelledDeferredActionNeverRuns`.

## Change Log

### 2026-12-26
- **Added Lesson 31**: One Policy Lock for Controllers That Share a Device, and an Identity Check for Fired Timers
  - The load shedding plugin went from five mutexes to two; all thermostat commands go through one arbiter
  - A deferred action whose timer fired during the opposite decision no longer runs after its cancellation

### 2026-12-01
- **Added Lesson 30**: Cleanup Must Verify Ownership Before Mutating Shared Resources
  - Old-zone updates preserve newer speaker assignments and skip stale device cleanup (Issue #1508)

### 2026-11-24
- **Added Lesson 29**: Record State Before the Network Call, Restore on Failure
  - In-flight callbacks compare a report against the *previous* command if the new one is recorded after the call returns — the report falsely looks like a manual change
  - Pattern: record before send; rollback under pointer-identity guard on failure
  - Applied to `internal/plugins/lighting/luxcontrol.go` — `luxEvaluate` and `luxDriveFollowers` (PR #1485)

### 2026-11-19
- **Added Lesson 28**: Serialize HTTP Requests to a Server That Has Internal Output-Capture Races
  - soco-cli swaps process-wide stdout per request without a lock; overlapping requests silently
    return an empty result — the command ran on the speaker but the reply is unusable
  - Pattern: buffered channel of capacity 1 shared across all clients of the same base URL;
    caller's ctx can cancel the wait but not an in-flight request (use `context.WithoutCancel`)
  - Retry policy tightened: a client-side timeout is no longer retried; only dial errors and
    HTTP 502/503/429 prove the request never reached soco-cli
  - Applied to `internal/plugins/music/sococli.go` (Issue #1431, PR #1436)

### 2026-11-08
- **Added Lesson 26**: Mutex-Serialized Generation Counter for Check-Then-Act Cancellation
  - Bedroom fade-out goroutine could issue a volume command after wake music took over, because `ctx.Done()` leaves a TOCTOU window between the cancellation check and the `CallService` call
  - Pattern: hold `fadeMu` across both the generation check and the volume command; `scheduleWakeMusic` increments the generation and sets handoff state under the same lock, so stale goroutines cannot act after ownership transfer
  - Contrast with Lesson 9 (`ctx.Done()` cooperative) and Lesson 23 (prevents duplicate starts; this prevents stale completions)
  - Applied to `internal/plugins/sleephygiene/manager.go` — `fadeMu` / `fadeGeneration` (PR #1285, Issue #1283)

### 2026-11-07
- **Added Lesson 27**: Observers must publish even when another subscriber updated the value first
  - Keeps State Tracking shadow outputs aligned with the computed-state registry and Music consumers (Issue #1265)

### 2026-10-30
- **Updated Lesson 25**: Document `GetState` post-`beginSeed` cache re-check
  - `beginSeed` returning `done==nil` no longer bypasses the cache re-check; covers both the common `cacheValid` path and the warming→valid race window
  - Fixed in `internal/ha/client.go` (PR #1214)

### 2026-10-25
- **Added Lesson 25**: A Local State Cache Is Only Valid While Subscribed and Seeded
  - `GetState` served from an event-maintained cache instead of a full `get_states` per call
- **Updated Lesson 15**: Snapshot pending writes before reconnect resync clears them
  - Prevents a concurrent failed-write rollback from hiding the transition to HA's authoritative value (Issue #1185)

### 2026-10-22
- **Added Lesson 23**: Claim Guard State Before Releasing the Lock
  - Sexmode TOCTOU fix: `isActive` was checked under the lock but set only after unlock and all service calls; a concurrent trigger could pass the guard and repeat every call
  - Pattern: set the guard flag in the same critical section as the check, before releasing the lock; run side effects outside the lock after the flag is claimed
  - Applied to `handleSexModeOn()` in `internal/plugins/sexmode/manager.go` (PR #1173)
- **Updated Lesson 9 "Where to Apply"**: Added `Stop()` lifecycle bullet
  - `Manager.Stop()` in music plugin now calls `cancelPlaybackMonitor()` to prevent the health monitor goroutine from outliving the manager — and from busy-polling in tests with a no-op sleepFunc

- **Added Lesson 24**: Serialize Stateful Read/Plan/Update Cycles
  - Prevents concurrent music zone resolutions from applying plans built from stale zone state (Issue #1171)

### 2026-08-28
- **Added Lesson 22**: Hold the Lock Across Network I/O When the Remote Side Rotates a Credential
  - Tesla OAuth refresh: concurrent refreshes strand the integration, since Tesla invalidates the old refresh token on issue
  - Pattern: one lock spanning the expiry check and the refresh; `*Locked` suffix for helpers that assume it is held
  - Also covers single-flight on `Poll()`, where a duplicate run costs real money
  - Notes why a naive concurrency test passes against the broken code (PR #1157)

### 2026-05-17
- **Added Lesson 21**: Copy-Under-Read-Lock to Protect Slices Appended During Setup
  - Documents data race between `SubscribeToState/Entity/Sensor()` (appenders) and `captureInputs()` (iterator) in `SubscriptionHelper`
  - Pattern: `sync.RWMutex` with copy-under-read-lock — take `RLock`, copy the slice, `RUnlock`, iterate the copy
  - Keeps critical section minimal: lock not held across slow HA client or state manager calls
  - Applied to `internal/shadowstate/subscription_helper.go` (PR #1110, Issue #1107)

### 2026-05-05 (PR #1082)
- **Fix race in Lesson 20 teardown**: `Disconnect()` previously closed per-entity queue channels while `receiveMessages` / `handleEvent` could still be sending to them — a use-after-close channel panic. Fix adds two primitives:
  - `lifecycleMu sync.Mutex` (lock ordering position **1**, outermost) serializes concurrent `Connect()` / `Disconnect()` calls
  - `receiveDone chan struct{}` closed by `receiveMessages` via `defer close(done)`; `Disconnect()` blocks on `<-receiveDone` before closing entity queues, ensuring the producer is gone first
- **Updated Lesson 20**: corrected `entityDispatchMu` lock ordering position from 6 → **7** (shifted by the new `lifecycleMu` at position 1); added note that the channel-close loop must be preceded by the `receiveDone` drain step

### 2026-05-05
- **Restored Lesson 20**: Serialize Per-Entity Event Handlers via Channel Queues
  - Updated to reflect inlined `handleEvent` implementation (no longer uses separate `getEntityEventQueue` helper)
  - Updated "Known Tradeoff" section: the blocking-send deadlock risk is now resolved by a non-blocking `select`/default that drops and logs overflows
  - Lock ordering note updated: `entityDispatchMu` is held across both queue creation and the channel send
  - Restored `TestClient_HandleEventSerializesHandlersPerEntity` regression test

### 2026-04-30
- **Added Lesson 19**: Fence Between GIVEN and WHEN Phases to Prevent Handler Goroutine Races
  - Documents race between GIVEN-phase handler goroutines and WHEN-phase events when no fence separates them
  - Pattern: call `waitForProcessing` or `waitForBoolState` after GIVEN-phase `SetState` calls; additionally omit `SetState` calls that duplicate `InitializeStates()` defaults (`input_boolean.*` only)
  - Applied to `scenario_tv_test.go` `TestScenario_TVOffSyncBoxOn` and `TestScenario_SyncBoxPowerOnRecalculates` (PR #1045): added `waitForBoolState` fences

### 2026-04-27
- **Added Lesson 18**: Use `waitForServiceCallQuiescenceSince` When Asserting Absence of Async Service Calls
  - Documents why `waitForProcessing` alone is insufficient for "no service call" assertions
  - Provides helper-selection table for all service call assertion scenarios
  - Applied in `scenario_security_test.go` (garage absence) and `scenario_sexmode_test.go` (no-scene, no-duplicate)

### 2026-03-26
- **Added Lesson 17**: Serialize Calls to Congestion-Sensitive External Device Networks
  - Documents UPnP timeout storm from parallel Sonos ungroup calls (PR #911)
  - Pattern: Serial + inter-call delay for device mesh networks
  - Applied to `internal/plugins/music/fadein.go` - `breakSpeakerGroups()`

### 2026-03-04
- **Added Lesson 16**: Don't Use a Shared Scalar to Guard Concurrent Multi-Value Operations
  - Documents multi-zone startup race where `musicPlaybackType` could only represent one zone (Issue #772)
  - Pattern: Replace shared scalar with concurrent-safe map when N goroutines need independent identity tracking
  - Applied to `internal/plugins/music/fadein.go` - checks `IsZoneActive()` instead of global state
  - Added `IsZoneActive()` to `internal/plugins/music/zone_manager.go`

### 2026-02-11
- **Added Lesson 15**: Track Pending Writes to Suppress Echo-Back Races
  - Documents pending write tracking pattern for HA echo-back suppression (Issue #640)
  - Replaces timestamp-based filtering with deterministic value-based matching
  - Applied to all Set* methods and subscription callback in `internal/state/manager.go`

### 2026-02-09
- **Added Lesson 14**: Establish Clear Ownership When Multiple Systems React to the Same State Change
  - Documents race condition between zone manager and legacy `selectAppropriateMusicMode` (Issue #599)
  - Pattern: Establish clear authority when multiple handlers update the same state
  - Applied to `internal/plugins/music/manager.go` - zone-enabled configs skip legacy path

### 2026-02-02
- **Added Lesson 13**: Propagate Shutdown Context Through Service Calls for Graceful Shutdown
  - Documents pattern for passing cancellable context through service call layers (Issue #559)
  - Enables retry loops to exit immediately during application shutdown
  - Applied to `CallService()` and `CallServiceWithTarget()` in `internal/ha/client.go`
  - All plugins receive `ShutdownCtx` via plugin context

### 2026-02-01
- **Added Lesson 12**: Use errgroup for Structured Concurrency with Bounded Parallelism
  - Adopted `golang.org/x/sync/errgroup` for managing groups of goroutines (Issue #553)
  - Provides bounded parallelism via `SetLimit(n)`, error propagation, and cleaner code
  - Applied to `internal/plugins/music/fadein.go` for async speaker group building
  - Documented when to prefer errgroup vs WaitGroup
- **Added Lesson 10**: Use Buffered Channels to Prevent Goroutine Leaks
  - Documents pattern for using buffered channels in timeout scenarios
  - Prevents goroutine leaks when receivers time out or cancel
- **Enhanced Lesson 11**: Maintain Consistent Lock Ordering to Prevent Deadlocks
  - Added real-world example: lock ordering violation in `MockClock` (Issue #552)
  - Documents how `mockTimer.Reset()` and `MockClock.Advance()` caused deadlock
  - Pattern: Always acquire parent locks (clock.mu) before child locks (timer.mu)
  - Added comprehensive tests for MockClock timer operations
  - References go-deadlock library for detection
- **Added new Common Pitfalls**:
  - Using defer in loops (defers stack up)
  - Copying mutexes and sync primitives
  - Forgetting to check ctx.Done() in long loops
  - Reading/writing shared variables without synchronization
- **Added Debugging Deadlocks section**: Tools and techniques (pprof, SIGQUIT, go-deadlock)
- **Added External Resources section**: Links to authoritative Go concurrency resources
- **Removed arbitrary performance numbers** from Lesson 3 (were misleading without benchmarks)

### 2026-01-10
- **Added Lesson 9**: Cancel Concurrent Goroutines Before Starting New Operations
  - Documents pattern for using `context.Context` to cancel conflicting goroutines (Issue #457, PR #458)
  - Pattern: Track cancel functions in map, cancel before starting new operations, check `ctx.Done()` in goroutines
  - Fixes volume jumping and false human-override detection in music fade-ins

### 2026-01-05
- **Simplification**: WebSocket Connection Management (Issue #405)
  - Removed `sendWebSocketPings()` - redundant with application-level JSON pings
  - Added `managedConn` wrapper to encapsulate nil checks and connection lifecycle
  - Ping goroutines now receive explicit context and connection, eliminating stale reference races
  - Consolidated `metricsMu` into `connMu`, reducing mutex count in Client struct from 10 to 9
  - Layered keepalive is now 2 mechanisms (TCP keepalive + application pings) instead of 3

### 2026-01-02
- **Updated Lesson 8**: Configure TCP Keepalive with Syscalls for Dead Connection Detection
  - Go's `net.Dialer.KeepAlive` is insufficient - doesn't set `TCP_KEEPIDLE` (defaults to 2 hours)
  - New pattern: Use syscalls to set `TCP_KEEPIDLE`, `TCP_KEEPINTVL`, `TCP_KEEPCNT` directly
  - Dead connections now detected in ~25 seconds instead of hours (Issue #289)
  - Added connection health metrics: disconnect count, write timeouts, connection duration

### 2026-01-01
- **Added Lesson 8**: Enable TCP Keepalive for WebSocket Connections Through Proxies
  - Fixes 60-second WebSocket timeout caused by reverse proxy idle detection (Issue #281, #282)
  - Pattern: Use custom `websocket.Dialer` with `net.Dialer{KeepAlive: 30s}`
  - TCP keepalive probes prevent proxy idle timeouts at the network layer

### 2025-12-28
- **Added Lesson 7**: Message ID Allocation and WebSocket Write Must Be Atomic
  - Documents fix for race condition causing "id_reuse" errors (PR #165)
  - Pattern: allocate message IDs while holding write lock

### 2025-11-16
- **Added Lesson 5**: Event Handlers Must Not Block Message Processing
  - Fixed critical deadlock bug causing 10-second timeouts in production
  - Changed handlers from synchronous to asynchronous execution
  - Updated `TestClient_HandleEventBackpressuresHandlers` to verify async behavior
  - See `internal/ha/client.go:356-360` for implementation
