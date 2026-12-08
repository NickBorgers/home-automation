package integration

import (
	"errors"
	"testing"
	"time"

	"homeautomation/internal/alert"
	"homeautomation/internal/clock"
	"homeautomation/internal/ha"
	"homeautomation/internal/plugins/environmental"
	"homeautomation/internal/state"

	"go.uber.org/zap"
)

type failingFreezeSubscriptionClient struct {
	*ha.MockClient
	entityID string
}

func (c *failingFreezeSubscriptionClient) SubscribeStateChanges(
	entityID string,
	handler ha.StateChangeHandler,
) (ha.Subscription, error) {
	if entityID == c.entityID {
		return nil, errors.New("subscription failed")
	}
	return c.MockClient.SubscribeStateChanges(entityID, handler)
}

func TestScenario_Environmental_FailedFreezeSubscriptionDoesNotAlertFromStartupSnapshot(t *testing.T) {
	t.Parallel()

	const entityID = "sensor.example_freeze_watch_temperature"
	mockHA := ha.NewMockClient()
	mockHA.AddDevice(&ha.Device{ID: "freeze-device", Name: "Example Place", Labels: []string{ha.FreezeWatchLabel}})
	mockHA.AddEntityRegistryEntry(&ha.EntityRegistryEntry{EntityID: entityID, DeviceID: "freeze-device"})
	mockHA.SetState(entityID, "30", map[string]interface{}{
		"device_class":        "temperature",
		"unit_of_measurement": "°F",
	})
	client := &failingFreezeSubscriptionClient{MockClient: mockHA, entityID: entityID}
	mockAlerter := &alert.MockAlerter{}
	logger := zap.NewNop()
	stateManager := state.NewManager(client, logger, false)
	manager := environmental.NewManagerWithClock(
		client, stateManager, logger, false, nil, mockAlerter, clock.NewMockClock(time.Now()),
	)

	t.Log("GIVEN: a cold freeze-watch sensor whose state subscription fails during startup")
	t.Log("WHEN: the environmental plugin starts and evaluates its initial sensor snapshots")
	if err := manager.Start(); err != nil {
		t.Fatalf("start environmental manager: %v", err)
	}
	defer manager.Stop()

	t.Log("THEN: it must not alert from a snapshot that can never receive updates")
	if calls := mockAlerter.Calls(); len(calls) != 0 {
		t.Fatalf("expected no freeze alerts, got %d", len(calls))
	}
}

func TestScenario_Environmental_FailedLeakSubscriptionDoesNotAlertFromStartupSnapshot(t *testing.T) {
	t.Parallel()

	const entityID = "binary_sensor.example_sink_water_leak"
	mockHA := ha.NewMockClient()
	mockHA.SetState(entityID, "on", map[string]interface{}{
		"device_class":  "moisture",
		"friendly_name": "Example Sink Water leak detected",
	})
	client := &failingFreezeSubscriptionClient{MockClient: mockHA, entityID: entityID}
	mockAlerter := &alert.MockAlerter{}
	logger := zap.NewNop()
	stateManager := state.NewManager(client, logger, false)
	manager := environmental.NewManagerWithClock(
		client, stateManager, logger, false, nil, mockAlerter, clock.NewMockClock(time.Now()),
	)

	t.Log("GIVEN: a wet water-leak sensor whose state subscription fails during startup")
	t.Log("WHEN: the environmental plugin starts and evaluates its initial sensor snapshots")
	if err := manager.Start(); err != nil {
		t.Fatalf("start environmental manager: %v", err)
	}
	defer manager.Stop()

	t.Log("THEN: it must not alert from a snapshot that can never receive updates")
	if calls := mockAlerter.Calls(); len(calls) != 0 {
		t.Fatalf("expected no water-leak alerts, got %d", len(calls))
	}
}
