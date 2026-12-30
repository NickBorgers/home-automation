package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"homeautomation/internal/clock"
	"homeautomation/internal/plugins/roompresence"
	"homeautomation/internal/testlogger"
	"homeautomation/pkg/occupancy"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ============================================================================
// Room Presence Scenario Tests
//
// Frigate person events reach the plugin as MQTT messages through Home Assistant's mqtt/subscribe
// command, as in production. The house is the made-up example from docs/architecture/ROOM_PRESENCE.md.
// ============================================================================

func setupRoomPresenceScenario(t *testing.T, cfgFn ...func(*roompresence.Config)) (*MockHAServer, *roompresence.Manager, func()) {
	t.Helper()
	return setupRoomPresenceScenarioWithClock(t, nil, cfgFn...)
}

func setupRoomPresenceScenarioWithClock(t *testing.T, now func() time.Time,
	cfgFn ...func(*roompresence.Config),
) (*MockHAServer, *roompresence.Manager, func()) {
	t.Helper()
	server, client, stateMgr, baseCleanup := setupTest(t)

	cfg, err := roompresence.LoadConfig(filepath.Join("..", "..", "internal", "plugins", "roompresence",
		"testdata", "example_config.yaml"))
	require.NoError(t, err)
	require.NotNil(t, cfg)
	cfg.Mode = roompresence.ModeActive
	for _, fn := range cfgFn {
		fn(cfg)
	}

	mgr := roompresence.NewManager(context.Background(), client, stateMgr, cfg, "", testlogger.New(), false, nil)
	if now != nil {
		mgr.SetNowForTest(now)
	}
	require.NoError(t, mgr.Start())
	require.Eventually(t, func() bool { return server.MQTTSubscriptionCount() == 2 }, 5*time.Second,
		10*time.Millisecond, "plugin subscribes to frigate/events and the camera heartbeats")

	return server, mgr, func() {
		mgr.Stop()
		baseCleanup()
	}
}

func publishFrigate(t *testing.T, server *MockHAServer, typ, id, cam string, entered []string, current ...string) {
	t.Helper()
	payload, err := json.Marshal(map[string]interface{}{
		"type": typ,
		"after": map[string]interface{}{
			"id": id, "camera": cam, "label": "person",
			"entered_zones": entered, "current_zones": current, "false_positive": false,
		},
	})
	require.NoError(t, err)
	require.Equal(t, 1, server.PublishMQTT("frigate/events", string(payload)))
}

func publishFrigateFalsePositive(t *testing.T, server *MockHAServer, id, cam string, entered []string,
	current ...string,
) {
	t.Helper()
	payload, err := json.Marshal(map[string]interface{}{
		"type": "update",
		"after": map[string]interface{}{
			"id": id, "camera": cam, "label": "person",
			"entered_zones": entered, "current_zones": current, "false_positive": true,
		},
	})
	require.NoError(t, err)
	require.Equal(t, 1, server.PublishMQTT("frigate/events", string(payload)))
}

// GIVEN nobody is in the kitchen
// WHEN I walk in from the hall and stand still at the counter until Frigate loses me
// THEN isKitchenOccupied turns on and stays on
func TestScenario_RoomPresence_WalkInAndSitStill(t *testing.T) {
	server, mgr, cleanup := setupRoomPresenceScenario(t)
	defer cleanup()

	t.Log("GIVEN: the kitchen is empty")
	server.SetState("input_boolean.kitchen_occupied", "off", nil)

	t.Log("WHEN: a person comes out of the hall doorway and into the kitchen")
	publishFrigate(t, server, "new", "a", "cam_kitchen", []string{})
	publishFrigate(t, server, "update", "a", "cam_kitchen", []string{"kitchen_to_hall"}, "kitchen_to_hall")
	publishFrigate(t, server, "update", "a", "cam_kitchen", []string{"kitchen_to_hall", "kitchen"}, "kitchen")
	publishFrigate(t, server, "end", "a", "cam_kitchen", []string{"kitchen_to_hall", "kitchen"}, "kitchen")

	t.Log("THEN: isKitchenOccupied is written on")
	waitForServerState(t, server, "input_boolean.kitchen_occupied", "on")
	assert.True(t, mgr.Occupied("kitchen"), "the token stays when the track ends in a room zone")
}

// GIVEN one person is home and in the study
// WHEN Frigate reports a person at a fixed spot in the empty kitchen
// THEN isKitchenOccupied stays off
func TestScenario_RoomPresence_FalsePersonDoesNotOccupyKitchen(t *testing.T) {
	server, mgr, cleanup := setupRoomPresenceScenario(t, func(cfg *roompresence.Config) {
		cfg.HandoffWindow = 100 * time.Millisecond
	})
	defer cleanup()

	t.Log("GIVEN: one person is home, and walked into the study")
	server.SetState("input_boolean.kitchen_occupied", "off", nil)
	server.SetState("input_boolean.nick_home", "on", nil)
	server.SetState("input_boolean.caroline_home", "off", nil)
	server.SetState("input_boolean.assistant_here", "off", nil)
	server.SetState("input_boolean.have_guests", "off", nil)
	require.Eventually(t, func() bool {
		s := mgr.GetShadowState()
		return s.Inputs.Current["isCarolineHome"] == false && s.Inputs.Current["isNickHome"] == true
	}, 5*time.Second, 10*time.Millisecond)
	publishFrigate(t, server, "update", "p", "cam_lounge", []string{"lounge", "lounge_to_study"}, "lounge_to_study")
	publishFrigate(t, server, "end", "p", "cam_lounge", []string{"lounge", "lounge_to_study"}, "lounge_to_study")
	require.Eventually(t, func() bool { return mgr.Occupied("study") }, 5*time.Second, 10*time.Millisecond)

	t.Log("WHEN: a person appears from nowhere in the kitchen, after the handoff window")
	time.Sleep(200 * time.Millisecond) // outside the 100 ms hand-off window
	for i := 0; i < 5; i++ {
		publishFrigate(t, server, "update", "ghost", "cam_kitchen", []string{"kitchen"}, "kitchen")
	}

	t.Log("THEN: the kitchen is not occupied")
	require.Eventually(t, func() bool { return !mgr.Occupied("kitchen") }, time.Second, 10*time.Millisecond)
	assert.False(t, mgr.Occupied("kitchen"))
	assert.Equal(t, "off", server.GetState("input_boolean.kitchen_occupied").State)
	s := mgr.GetShadowState()
	require.Len(t, s.Outputs.ActiveTracks, 1)
	assert.False(t, s.Outputs.ActiveTracks[0].Confirmed)
}

// silentTrackConfig shortens the timings, so a scenario test sees a silent track end in a few seconds.
func silentTrackConfig(cfg *roompresence.Config) {
	idle := time.Second // stands in for the kitchen's 20 min
	cfg.HandoffWindow = 100 * time.Millisecond
	cfg.TrackSilenceTimeout = 2 * time.Second // stands in for the 60 s default
	cfg.Areas["kitchen"].IdleLimit = &idle
}

// waitForSilentEnd waits until the plugin has ended a track because Frigate stopped sending messages for it.
func waitForSilentEnd(t *testing.T, mgr *roompresence.Manager, id string) {
	t.Helper()
	require.Eventually(t, func() bool {
		for _, r := range mgr.GetShadowState().Outputs.RecentTracks {
			if r.ID == id && strings.Contains(r.Outcome, "no update from Frigate") {
				return true
			}
		}
		return false
	}, 10*time.Second, 50*time.Millisecond, "the silent track %s is ended", id)
}

// GIVEN a person came into the kitchen
// WHEN Frigate stops sending messages for their track and never sends end
// THEN the plugin ends the track, and isKitchenOccupied turns off after the kitchen's idle limit
//
// INVARIANT: a track that Frigate never ends does not hold its token forever. Before the fix the silent
// track stayed active, so its token could not expire and the kitchen stayed occupied.
func TestScenario_RoomPresence_SilentTrackDoesNotKeepKitchenOccupied(t *testing.T) {
	server, mgr, cleanup := setupRoomPresenceScenario(t, silentTrackConfig)
	defer cleanup()

	t.Log("GIVEN: a person comes out of the hall doorway into the kitchen")
	server.SetState("input_boolean.kitchen_occupied", "off", nil)
	publishFrigate(t, server, "update", "a", "cam_kitchen", []string{"kitchen_to_hall", "kitchen"}, "kitchen")
	waitForServerState(t, server, "input_boolean.kitchen_occupied", "on")

	t.Log("WHEN: Frigate sends nothing more for the track, not even end")
	waitForSilentEnd(t, mgr, "a")

	t.Log("THEN: the kitchen token expires after the idle limit, and isKitchenOccupied turns off")
	waitForServerState(t, server, "input_boolean.kitchen_occupied", "off")
	assert.Empty(t, mgr.GetShadowState().Outputs.Tokens)
	assert.Empty(t, mgr.GetShadowState().Outputs.ActiveTracks)
}

// GIVEN two people are home, and one of them came into the kitchen
// WHEN Frigate stops sending messages for that person's track, then finds them again with a new track
// THEN the new track takes back the person's token, and there is still one token
//
// INVARIANT: one person has one token. Before the fix the silent track still held the token, so the new
// track of the same person got a second token.
func TestScenario_RoomPresence_NewTrackAfterSilentTrackKeepsOneToken(t *testing.T) {
	server, mgr, cleanup := setupRoomPresenceScenario(t, func(cfg *roompresence.Config) {
		silentTrackConfig(cfg)
		long := time.Hour // the token must outlive the silent track here
		cfg.Areas["kitchen"].IdleLimit = &long
	})
	defer cleanup()

	t.Log("GIVEN: two people are home, and one comes out of the hall doorway into the kitchen")
	server.SetState("input_boolean.nick_home", "on", nil)
	server.SetState("input_boolean.caroline_home", "on", nil)
	server.SetState("input_boolean.assistant_here", "off", nil)
	server.SetState("input_boolean.have_guests", "off", nil)
	require.Eventually(t, func() bool {
		s := mgr.GetShadowState()
		return s.Inputs.Current["isCarolineHome"] == true && s.Inputs.Current["isNickHome"] == true
	}, 5*time.Second, 10*time.Millisecond)
	publishFrigate(t, server, "update", "a", "cam_kitchen", []string{"kitchen_to_hall", "kitchen"}, "kitchen")
	require.Eventually(t, func() bool { return mgr.Occupied("kitchen") }, 5*time.Second, 10*time.Millisecond)

	t.Log("WHEN: Frigate sends nothing more for the track, then finds the person again with a new track")
	waitForSilentEnd(t, mgr, "a")
	publishFrigate(t, server, "update", "b", "cam_kitchen", []string{"kitchen"}, "kitchen")

	t.Log("THEN: the new track holds the person's token, and there is one token")
	require.Eventually(t, func() bool {
		a := mgr.GetShadowState().Outputs.ActiveTracks
		return len(a) == 1 && a[0].ID == "b"
	}, 5*time.Second, 10*time.Millisecond)
	s := mgr.GetShadowState().Outputs
	assert.Equal(t, "resume", s.ActiveTracks[0].Rule)
	require.Len(t, s.Tokens, 1, "one person, one token")
	assert.Equal(t, s.ActiveTracks[0].Token, s.Tokens[0].ID)
}

// GIVEN a person walked into the study, which no camera sees, and the plugin keeps tokens in a helper
// WHEN the plugin restarts, as it does after an image update
// THEN the study is still occupied, and a seen area's token is not brought back
func TestScenario_RoomPresence_RestartKeepsUnseenTokens(t *testing.T) {
	server, client, stateMgr, baseCleanup := setupTest(t)
	defer baseCleanup()
	server.SetState("input_text.room_presence_tokens", "", map[string]interface{}{})

	cfg, err := roompresence.LoadConfig(filepath.Join("..", "..", "internal", "plugins", "roompresence",
		"testdata", "example_config.yaml"))
	require.NoError(t, err)
	cfg.TokenStore = "input_text.room_presence_tokens"
	start := func() *roompresence.Manager {
		mgr := roompresence.NewManager(context.Background(), client, stateMgr, cfg, "", testlogger.New(), false, nil)
		require.NoError(t, mgr.Start())
		return mgr
	}

	t.Log("GIVEN: one person walks from the lounge into the study, another stands in the kitchen")
	mgr := start()
	require.Eventually(t, func() bool { return server.MQTTSubscriptionCount() == 2 }, 5*time.Second, 10*time.Millisecond)
	publishFrigate(t, server, "update", "p", "cam_lounge", []string{"lounge", "lounge_to_study"}, "lounge_to_study")
	publishFrigate(t, server, "end", "p", "cam_lounge", []string{"lounge", "lounge_to_study"}, "lounge_to_study")
	publishFrigate(t, server, "update", "k", "cam_kitchen", []string{"kitchen_to_hall", "kitchen"}, "kitchen")
	require.Eventually(t, func() bool { return mgr.Occupied("study") && mgr.Occupied("kitchen") },
		5*time.Second, 10*time.Millisecond)

	t.Log("WHEN: the plugin stops and starts again")
	mgr.Stop()
	mgr = start()
	defer mgr.Stop()

	t.Log("THEN: the study token is back; the kitchen waits for its camera")
	require.Eventually(t, func() bool { return mgr.Occupied("study") }, 5*time.Second, 10*time.Millisecond,
		"the person in the unseen study is not forgotten")
	assert.False(t, mgr.Occupied("kitchen"), "seen areas are not kept: the camera reports the person again")
	toks := mgr.GetShadowState().Outputs.Tokens
	require.Len(t, toks, 1)
	assert.Equal(t, "study", toks[0].Area)
}

// GIVEN a person has been in the study for a while, so the token store has not changed lately
// WHEN the plugin is killed without a clean stop, and starts again
// THEN the study is still occupied, because the plugin kept the store's save time fresh
func TestScenario_RoomPresence_KilledProcessKeepsUnseenTokens(t *testing.T) {
	server, client, stateMgr, baseCleanup := setupTest(t)
	defer baseCleanup()
	const store = "input_text.room_presence_tokens"
	server.SetState(store, "", map[string]interface{}{})

	cfg, err := roompresence.LoadConfig(filepath.Join("..", "..", "internal", "plugins", "roompresence",
		"testdata", "example_config.yaml"))
	require.NoError(t, err)
	cfg.TokenStore = store
	cfg.TokenStoreMaxAge = 3 * time.Second // stands in for 15 min; the save time refreshes every 1 s
	start := func() *roompresence.Manager {
		mgr := roompresence.NewManager(context.Background(), client, stateMgr, cfg, "", testlogger.New(), false, nil)
		require.NoError(t, mgr.Start())
		return mgr
	}

	t.Log("GIVEN: a person walked into the study, and nothing changed for longer than token_store_max_age")
	mgr := start()
	require.Eventually(t, func() bool { return server.MQTTSubscriptionCount() == 2 }, 5*time.Second, 10*time.Millisecond)
	publishFrigate(t, server, "update", "p", "cam_lounge", []string{"lounge", "lounge_to_study"}, "lounge_to_study")
	publishFrigate(t, server, "end", "p", "cam_lounge", []string{"lounge", "lounge_to_study"}, "lounge_to_study")
	require.Eventually(t, func() bool { return mgr.Occupied("study") }, 5*time.Second, 10*time.Millisecond)
	// Wait for the initial settled save (storeSettle = 10 s), then for one periodic refresh
	// (every max_age/3 = 1 s). Polling is used because the store state is directly observable.
	// The plugin writes an empty list at startup, so wait for a save that holds the study token.
	var firstSave string
	require.Eventually(t, func() bool {
		s := server.GetState(store).State
		if strings.Contains(s, "study") {
			firstSave = s
			return true
		}
		return false
	}, 15*time.Second, 100*time.Millisecond, "waiting for token to settle and be saved")
	require.Eventually(t, func() bool {
		return server.GetState(store).State != firstSave
	}, 5*time.Second, 100*time.Millisecond, "waiting for periodic store refresh")

	t.Log("WHEN: the process is killed, so it never writes the store on stop, and starts again")
	beforeKill := server.GetState(store).State
	mgr.Stop()
	server.SetState(store, beforeKill, map[string]interface{}{}) // undo the stop save: a kill makes none
	require.Eventually(t, func() bool {
		s, err := client.GetState(store)
		return err == nil && s.State == beforeKill
	}, 5*time.Second, 10*time.Millisecond)
	mgr = start()
	defer mgr.Stop()

	t.Log("THEN: the study token is back")
	require.Eventually(t, func() bool { return mgr.Occupied("study") }, 5*time.Second, 10*time.Millisecond,
		"a killed process must not forget the person in the study")
}

// setupRoomPresenceWithHub starts the plugin with an occupancy hub, as production does. The vacuum
// scheduler shares the robot's area through the same hub.
func setupRoomPresenceWithHub(t *testing.T) (*MockHAServer, *roompresence.Manager, *occupancy.Hub, func()) {
	t.Helper()
	server, client, stateMgr, baseCleanup := setupTest(t)
	cfg, err := roompresence.LoadConfig(filepath.Join("..", "..", "internal", "plugins", "roompresence",
		"testdata", "example_config.yaml"))
	require.NoError(t, err)
	hub := occupancy.NewHub()
	mgr := roompresence.NewManager(context.Background(), client, stateMgr, cfg, "", testlogger.New(), false, nil)
	mgr.SetOccupancy(hub)
	require.NoError(t, mgr.Start())
	require.Eventually(t, func() bool { return server.MQTTSubscriptionCount() == 2 }, 5*time.Second, 10*time.Millisecond)
	return server, mgr, hub, func() {
		mgr.Stop()
		baseCleanup()
	}
}

// GIVEN the robot vacuum is cleaning the lounge, and nobody is in the lounge or the study
// WHEN upstream detection identifies a robot-only track as a false positive in the study doorway
// THEN nobody is put in the lounge or the study
func TestScenario_RoomPresence_VacuumIsNotAPerson(t *testing.T) {
	server, mgr, hub, cleanup := setupRoomPresenceWithHub(t)
	defer cleanup()

	t.Log("GIVEN: the robot vacuum is in the lounge")
	hub.SetVacuum("lounge")

	t.Log("WHEN: upstream detection marks a robot-only doorway track as a false positive")
	publishFrigateFalsePositive(t, server, "robot", "cam_lounge",
		[]string{"lounge", "lounge_to_study"}, "lounge_to_study")

	t.Log("THEN: the track is dropped, and no area holds a token")
	require.Eventually(t, func() bool {
		r := mgr.GetShadowState().Outputs.RecentTracks
		return len(r) == 1 && r[0].ID == "robot"
	}, 5*time.Second, 10*time.Millisecond)
	s := mgr.GetShadowState().Outputs
	assert.Empty(t, s.Tokens, "the robot is not a person")
	assert.False(t, s.RecentTracks[0].Confirmed)
	assert.Equal(t, "dropped: Frigate marked it a false positive", s.RecentTracks[0].Outcome)
	occ, known := hub.Occupied("study")
	assert.True(t, known)
	assert.False(t, occ)
}

// GIVEN the robot vacuum is cleaning the lounge, and a person stands in the kitchen
// WHEN the kitchen track ends and the lounge camera picks the person up at the doorway
// THEN the lounge is occupied, so the vacuum scheduler sees the person and stops the run
//
// INVARIANT: sharing a room with the robot does not make a person invisible. Camera handoff commonly
// starts a new track, so this must not depend on the original camera continuing to follow the person.
func TestScenario_RoomPresence_PersonWalksInWhereVacuumIs(t *testing.T) {
	server, mgr, hub, cleanup := setupRoomPresenceWithHub(t)
	defer cleanup()

	t.Log("GIVEN: a person came into the kitchen from the hall, and the robot vacuum is in the lounge")
	publishFrigate(t, server, "update", "k", "cam_kitchen", []string{"kitchen_to_hall", "kitchen"}, "kitchen")
	require.Eventually(t, func() bool { return mgr.Occupied("kitchen") }, 5*time.Second, 10*time.Millisecond)
	hub.SetVacuum("lounge")

	t.Log("WHEN: the kitchen track ends and the lounge camera picks the person up at the doorway")
	publishFrigate(t, server, "end", "k", "cam_kitchen", []string{"kitchen_to_hall", "kitchen"}, "kitchen")
	publishFrigate(t, server, "update", "l", "cam_lounge", []string{"lounge", "lounge_to_kitchen"}, "lounge_to_kitchen")

	t.Log("THEN: the person's token moves into the lounge")
	require.Eventually(t, func() bool {
		occ, known := hub.Occupied("lounge")
		return occ && known
	}, 5*time.Second, 10*time.Millisecond, "a person who walks in where the robot is must still be seen")
	assert.False(t, mgr.Occupied("kitchen"))
	require.Len(t, mgr.GetShadowState().Outputs.Tokens, 1, "the camera handoff keeps one token")
}

// GIVEN a person is asleep in the bedroom, and the robot vacuum is cleaning the hall outside it
// WHEN upstream detection identifies robot-only tracks in the hall and bedroom doorway as false positives
// THEN the sleeper's token stays in the bedroom and the hall stays empty, so the vacuum run goes on
//
// INVARIANT: a track explicitly rejected upstream never takes over a sleeper's token.
func TestScenario_RoomPresence_VacuumDoesNotTakeOverSleepersToken(t *testing.T) {
	server, mgr, hub, cleanup := setupRoomPresenceWithHub(t)
	defer cleanup()

	t.Log("GIVEN: a person is asleep in the bedroom")
	server.SetState("binary_sensor.example_bed_presence", "on", nil)
	require.Eventually(t, func() bool { return mgr.Occupied("bedroom") }, 5*time.Second, 10*time.Millisecond)
	require.Len(t, mgr.GetShadowState().Outputs.Tokens, 1)
	sleeper := mgr.GetShadowState().Outputs.Tokens[0].ID

	t.Log("AND: the robot vacuum is in the hall")
	hub.SetVacuum("hall")

	t.Log("WHEN: upstream detection rejects a robot-only track in the hall")
	publishFrigateFalsePositive(t, server, "robot1", "cam_hall", []string{"hall"}, "hall")

	t.Log("AND: another track starts in the bedroom doorway and goes back into the hall")
	publishFrigateFalsePositive(t, server, "robot2", "cam_hall",
		[]string{"hall_to_bedroom", "hall"}, "hall_to_bedroom")

	t.Log("THEN: both tracks are dropped as explicit false positives")
	require.Eventually(t, func() bool { return len(mgr.GetShadowState().Outputs.RecentTracks) == 2 },
		5*time.Second, 10*time.Millisecond)
	s := mgr.GetShadowState().Outputs
	for _, r := range s.RecentTracks {
		assert.False(t, r.Confirmed, "track %s is a false positive", r.ID)
		assert.Equal(t, "dropped: Frigate marked it a false positive", r.Outcome, "track %s", r.ID)
	}

	t.Log("AND: the sleeper's token has not moved, and the hall is empty")
	require.Len(t, s.Tokens, 1)
	assert.Equal(t, sleeper, s.Tokens[0].ID)
	assert.Equal(t, "bedroom", s.Tokens[0].Area)
	occ, known := hub.Occupied("hall")
	assert.True(t, known)
	assert.False(t, occ, "the robot does not make the hall occupied")
}

// GIVEN a person is in the bedroom with do-not-disturb on
// WHEN the hall camera reports a person coming out of the bedroom doorway
// THEN the bedroom is occupied again within a few seconds
//
// INVARIANT: while a presence sensor is on, its area always holds a token. Without presence_sensors, a false
// sighting in the doorway moves the only bedroom token into the hall, where it expires.
func TestScenario_RoomPresence_PresenceSensorKeepsBedroomOccupied(t *testing.T) {
	server, mgr, cleanup := setupRoomPresenceScenario(t)
	defer cleanup()

	t.Log("GIVEN: someone is home, and do-not-disturb is on in the bedroom")
	server.SetState("input_boolean.anyone_home", "on", nil)
	require.Eventually(t, func() bool { return mgr.GetShadowState().Inputs.Current["isAnyoneHome"] == true },
		5*time.Second, 10*time.Millisecond)
	server.SetState("input_boolean.example_do_not_disturb", "off", nil)
	server.SetState("input_boolean.example_do_not_disturb", "on", nil)
	require.Eventually(t, func() bool { return mgr.Occupied("bedroom") }, 5*time.Second, 10*time.Millisecond)

	t.Log("WHEN: a person seems to come out of the bedroom doorway into the hall")
	publishFrigate(t, server, "new", "ghost", "cam_hall", []string{})
	publishFrigate(t, server, "update", "ghost", "cam_hall", []string{"hall_to_bedroom"}, "hall_to_bedroom")
	publishFrigate(t, server, "update", "ghost", "cam_hall", []string{"hall_to_bedroom", "hall"}, "hall")
	require.Eventually(t, func() bool { return mgr.Occupied("hall") }, 5*time.Second, 10*time.Millisecond)

	t.Log("THEN: the bedroom holds a token again")
	require.Eventually(t, func() bool { return mgr.Occupied("bedroom") }, 5*time.Second, 10*time.Millisecond)
}

// GIVEN a configured bed sensor is off
// WHEN it turns on and then off
// THEN shadow state exposes both transitions for diagnosis
//
// INVARIANT: shadow state always reports the bed sensor state used by peopleAccountedFor.
func TestScenario_RoomPresence_ShadowStateExposesBedSensors(t *testing.T) {
	server, mgr, cleanup := setupRoomPresenceScenario(t)
	defer cleanup()

	const bedSensor = "binary_sensor.example_bed_presence"
	t.Log("GIVEN: the configured bed sensor is off")
	server.SetState(bedSensor, "off", nil)

	t.Log("WHEN: the bed sensor turns on")
	server.SetState(bedSensor, "on", nil)
	require.Eventually(t, func() bool {
		return mgr.GetShadowState().Outputs.BedOn[bedSensor]
	}, 5*time.Second, 10*time.Millisecond)

	t.Log("WHEN: the bed sensor turns off")
	server.SetState(bedSensor, "off", nil)
	require.Eventually(t, func() bool {
		_, on := mgr.GetShadowState().Outputs.BedOn[bedSensor]
		return !on && !mgr.GetShadowState().Outputs.BedOff[bedSensor].IsZero()
	}, 5*time.Second, 10*time.Millisecond)
}

// GIVEN the bedroom holds no token, because the cameras missed a person going in
// WHEN the bedroom door closes
// THEN the bedroom is occupied
//
// AND WHEN that person walks out of the bedroom and closes the door behind them
// THEN the bedroom is empty
func TestScenario_RoomPresence_DoorSensorFindsPersonInBedroom(t *testing.T) {
	server, mgr, cleanup := setupRoomPresenceScenario(t)
	defer cleanup()

	t.Log("GIVEN: the bedroom door is open and the bedroom has no token")
	server.SetState("binary_sensor.example_bedroom_door", "on", nil)
	require.False(t, mgr.Occupied("bedroom"))

	t.Log("WHEN: the bedroom door closes")
	server.SetState("binary_sensor.example_bedroom_door", "off", nil)

	t.Log("THEN: the bedroom is occupied")
	require.Eventually(t, func() bool { return mgr.Occupied("bedroom") }, 5*time.Second, 10*time.Millisecond)

	t.Log("WHEN: the person opens the door, walks out into the hall, and closes the door behind them")
	server.SetState("binary_sensor.example_bedroom_door", "on", nil)
	publishFrigate(t, server, "new", "a", "cam_hall", []string{})
	publishFrigate(t, server, "update", "a", "cam_hall", []string{"hall_to_bedroom"}, "hall_to_bedroom")
	publishFrigate(t, server, "update", "a", "cam_hall", []string{"hall_to_bedroom", "hall"}, "hall")
	require.Eventually(t, func() bool { return mgr.Occupied("hall") }, 5*time.Second, 10*time.Millisecond)
	server.SetState("binary_sensor.example_bedroom_door", "off", nil)

	t.Log("THEN: the bedroom is empty")
	// Give the door-closed event time to be handled. require.Eventually cannot do this: the bedroom is
	// already empty before the event arrives, so it would pass without the handler having run.
	time.Sleep(200 * time.Millisecond)
	assert.False(t, mgr.Occupied("bedroom"), "the person who left closed the door")
	assert.True(t, mgr.Occupied("hall"))
}

// GIVEN output_off_delay is set and a person is in the kitchen
// WHEN they step over the border into the lounge and back within the delay
// THEN isKitchenOccupied stays on
//
// AND WHEN they then stay in the lounge, with no more Frigate events
// THEN isKitchenOccupied turns off after the delay
func TestScenario_RoomPresence_OutputOffDelayIgnoresBorderFlicker(t *testing.T) {
	const delay = 1500 * time.Millisecond
	server, mgr, cleanup := setupRoomPresenceScenario(t, func(cfg *roompresence.Config) {
		cfg.OutputOffDelay = delay
	})
	defer cleanup()

	t.Log("GIVEN: a person walks into the empty kitchen")
	server.SetState("input_boolean.kitchen_occupied", "off", nil)
	publishFrigate(t, server, "new", "a", "cam_kitchen", []string{})
	publishFrigate(t, server, "update", "a", "cam_kitchen", []string{"kitchen_to_hall"}, "kitchen_to_hall")
	publishFrigate(t, server, "update", "a", "cam_kitchen", []string{"kitchen_to_hall", "kitchen"}, "kitchen")
	waitForServerState(t, server, "input_boolean.kitchen_occupied", "on")

	t.Log("WHEN: they step into the lounge")
	publishFrigate(t, server, "update", "a", "cam_kitchen", []string{"kitchen_to_hall", "kitchen", "lounge"}, "lounge")
	require.Eventually(t, func() bool { return mgr.Occupied("lounge") && !mgr.Occupied("kitchen") },
		5*time.Second, 10*time.Millisecond)

	t.Log("THEN: isKitchenOccupied stays on while the off is pending")
	// Give a write time to happen. require.Eventually cannot prove that nothing was written.
	time.Sleep(300 * time.Millisecond)
	assert.Equal(t, "on", server.GetState("input_boolean.kitchen_occupied").State)
	assert.Contains(t, mgr.GetShadowState().Outputs.PendingOff, "isKitchenOccupied")

	t.Log("AND WHEN: they step back into the kitchen within the delay")
	publishFrigate(t, server, "update", "a", "cam_kitchen", []string{"kitchen_to_hall", "kitchen", "lounge"}, "kitchen")
	require.Eventually(t, func() bool { return mgr.Occupied("kitchen") }, 5*time.Second, 10*time.Millisecond)

	t.Log("THEN: the pending off is cancelled, and the output is still on after the delay")
	time.Sleep(delay + 1200*time.Millisecond) // past the delay and the next tick
	assert.Equal(t, "on", server.GetState("input_boolean.kitchen_occupied").State)
	assert.Empty(t, mgr.GetShadowState().Outputs.PendingOff)

	t.Log("AND WHEN: they step into the lounge and stay, with no more Frigate events")
	publishFrigate(t, server, "update", "a", "cam_kitchen", []string{"kitchen_to_hall", "kitchen", "lounge"}, "lounge")
	movedAt := time.Now()
	require.Eventually(t, func() bool { return !mgr.Occupied("kitchen") }, 5*time.Second, 10*time.Millisecond)

	t.Log("THEN: a tick turns isKitchenOccupied off once the delay is over")
	waitForServerState(t, server, "input_boolean.kitchen_occupied", "off")
	assert.GreaterOrEqual(t, time.Since(movedAt), delay, "off waits for the delay")
}

// GIVEN the kitchen output sets output_clear_after, and a long output_off_delay holds the other outputs
// WHEN a person walks into the kitchen and stands still until Frigate loses them
// THEN isKitchenOccupied turns off output_clear_after after the camera last saw them, and the kitchen token
// stays until its own idle limit
//
// INVARIANT: output_clear_after is the whole time from the last sighting to off. output_off_delay does not add
// to it. The rule changes only the output: the token, which other plugins read as a person, stays.
func TestScenario_RoomPresence_OutputClearAfterEndsOutputButKeepsToken(t *testing.T) {
	const clearAfter = 1500 * time.Millisecond
	const offDelay = 5 * time.Second
	server, mgr, cleanup := setupRoomPresenceScenario(t, func(cfg *roompresence.Config) {
		cfg.OutputOffDelay = offDelay
		cfg.OutputClearAfter = map[string]time.Duration{"isKitchenOccupied": clearAfter}
	})
	defer cleanup()

	t.Log("GIVEN: a person walks into the empty kitchen")
	server.SetState("input_boolean.kitchen_occupied", "off", nil)
	publishFrigate(t, server, "update", "a", "cam_kitchen", []string{"kitchen_to_hall"}, "kitchen_to_hall")
	publishFrigate(t, server, "update", "a", "cam_kitchen", []string{"kitchen_to_hall", "kitchen"}, "kitchen")
	waitForServerState(t, server, "input_boolean.kitchen_occupied", "on")

	t.Log("WHEN: they stand still and Frigate ends their track in the kitchen")
	// Taken before the end is sent, so it is no later than the sighting the plugin records.
	lastSeen := time.Now()
	publishFrigate(t, server, "end", "a", "cam_kitchen", []string{"kitchen_to_hall", "kitchen"}, "kitchen")
	require.Eventually(t, func() bool { return len(mgr.GetShadowState().Outputs.ActiveTracks) == 0 },
		5*time.Second, 10*time.Millisecond)

	t.Log("THEN: at first the output stays on, with a pending clear")
	// Give a write time to happen. require.Eventually cannot prove that nothing was written.
	time.Sleep(300 * time.Millisecond)
	assert.Equal(t, "on", server.GetState("input_boolean.kitchen_occupied").State)
	assert.Contains(t, mgr.GetShadowState().Outputs.PendingOff, "isKitchenOccupied")

	t.Log("THEN: a tick turns isKitchenOccupied off once output_clear_after is over, without output_off_delay")
	waitForServerState(t, server, "input_boolean.kitchen_occupied", "off")
	elapsed := time.Since(lastSeen)
	assert.GreaterOrEqual(t, elapsed, clearAfter, "off waits for output_clear_after")
	assert.Less(t, elapsed, clearAfter+offDelay, "output_off_delay does not add to output_clear_after")
	assert.True(t, mgr.Occupied("kitchen"), "the token stays: only the output cleared")
}

// GIVEN the kitchen output sets output_clear_after, and track_silence_timeout is much longer
// WHEN a person walks into the kitchen and Frigate stops sending updates for their track, without an end
// THEN isKitchenOccupied turns off output_clear_after after the last update, while the track is still open
//
// INVARIANT: the clear counts from the last camera update. A track that is only held open, waiting for
// track_silence_timeout, is not a new sighting.
func TestScenario_RoomPresence_OutputClearAfterCountsFromLastUpdateOfSilentTrack(t *testing.T) {
	const clearAfter = 1500 * time.Millisecond
	const silence = 10 * time.Second
	clk := clock.NewMockClock(time.Now())
	server, mgr, cleanup := setupRoomPresenceScenarioWithClock(t, clk.Now, func(cfg *roompresence.Config) {
		cfg.TrackSilenceTimeout = silence
		cfg.OutputClearAfter = map[string]time.Duration{"isKitchenOccupied": clearAfter}
	})
	defer cleanup()

	t.Log("GIVEN: a person walks into the empty kitchen")
	server.SetState("input_boolean.kitchen_occupied", "off", nil)
	publishFrigate(t, server, "update", "a", "cam_kitchen", []string{"kitchen_to_hall", "kitchen"}, "kitchen")
	waitForServerState(t, server, "input_boolean.kitchen_occupied", "on")

	clk.Advance(time.Second)
	lastUpdate := clk.Now()
	publishFrigate(t, server, "update", "a", "cam_kitchen", []string{"kitchen_to_hall", "kitchen"}, "kitchen")
	require.Eventually(t, func() bool {
		return mgr.GetShadowState().Outputs.LastEventAt.Equal(lastUpdate)
	}, 5*time.Second, 10*time.Millisecond, "the plugin recorded the second sighting")

	t.Log("WHEN: Frigate sends nothing more for the track, not even end")
	clk.Advance(clearAfter - time.Millisecond)
	mgr.TickForTest()
	assert.True(t, mgr.GetShadowState().Outputs.Outputs["isKitchenOccupied"], "on just before the deadline")

	t.Log("THEN: isKitchenOccupied turns off just after the last sighting's deadline")
	clk.Advance(2 * time.Millisecond)
	mgr.TickForTest()
	waitForServerState(t, server, "input_boolean.kitchen_occupied", "off")
	assert.Len(t, mgr.GetShadowState().Outputs.ActiveTracks, 1, "the track is still open")
	assert.True(t, mgr.Occupied("kitchen"), "the token stays: only the output cleared")
}

// GIVEN nobody is home, has been for longer than nobody_home_delay, and no guests are flagged
// WHEN a false detection puts a token in the kitchen, and another moves one into the bedroom, which has no
// idle limit
// THEN both tokens go once they are nobody_home_delay old, and isKitchenOccupied turns off
//
// INVARIANT: while nobody is home, a token lives at most nobody_home_delay plus one tick. Before, only the first
// sweep after everyone left removed tokens, so a later false detection kept the kitchen on for its 20 min idle
// limit and the bedroom occupied for ever.
func TestScenario_RoomPresence_NobodyHomeRemovesLaterFalseTokens(t *testing.T) {
	const delay = 2 * time.Second // stands in for the 5 min default
	server, mgr, cleanup := setupRoomPresenceScenario(t, func(cfg *roompresence.Config) {
		cfg.NobodyHomeDelay = delay
	})
	defer cleanup()

	t.Log("GIVEN: nobody is home, no guests are flagged, and the first nobody-home sweep has run")
	server.SetState("input_boolean.kitchen_occupied", "off", nil)
	server.SetState("input_boolean.have_guests", "off", nil)
	server.SetState("input_boolean.anyone_home", "off", nil)
	require.Eventually(t, func() bool {
		in := mgr.GetShadowState().Inputs.Current
		return in["isAnyoneHome"] == false && in["isHaveGuests"] == false
	}, 5*time.Second, 10*time.Millisecond)
	// Wait for the first nobody-home sweep to fire before planting false tokens. Without this wait the
	// false tokens would be cleared by the first sweep, not by the ongoing per-token age check that this
	// test targets. The extra 1200 ms gives the ticker (1 s period) time to fire after the delay expires.
	time.Sleep(delay + 1200*time.Millisecond)

	t.Log("WHEN: a false detection appears in the kitchen doorway and walks into the kitchen")
	publishFrigate(t, server, "new", "ghost1", "cam_kitchen", []string{})
	publishFrigate(t, server, "update", "ghost1", "cam_kitchen", []string{"kitchen_to_hall"}, "kitchen_to_hall")
	publishFrigate(t, server, "update", "ghost1", "cam_kitchen", []string{"kitchen_to_hall", "kitchen"}, "kitchen")
	publishFrigate(t, server, "end", "ghost1", "cam_kitchen", []string{"kitchen_to_hall", "kitchen"}, "kitchen")
	madeAt := time.Now()

	t.Log("AND WHEN: another false detection in the hall ends in the bedroom doorway")
	publishFrigate(t, server, "new", "ghost2", "cam_hall", []string{})
	publishFrigate(t, server, "update", "ghost2", "cam_hall", []string{"hall_to_bedroom"}, "hall_to_bedroom")
	publishFrigate(t, server, "end", "ghost2", "cam_hall", []string{"hall_to_bedroom"}, "hall_to_bedroom")
	waitForServerState(t, server, "input_boolean.kitchen_occupied", "on")
	require.Eventually(t, func() bool { return mgr.Occupied("bedroom") && mgr.Occupied("kitchen") },
		5*time.Second, 10*time.Millisecond)

	t.Log("THEN: both tokens go once they are nobody_home_delay old, and isKitchenOccupied turns off")
	require.Eventually(t, func() bool { return !mgr.Occupied("bedroom") && !mgr.Occupied("kitchen") },
		delay+3*time.Second, 50*time.Millisecond)
	assert.GreaterOrEqual(t, time.Since(madeAt), delay-100*time.Millisecond, "a token lives for the delay")
	waitForServerState(t, server, "input_boolean.kitchen_occupied", "off")
	reasons := map[string]string{}
	for _, r := range mgr.GetShadowState().Outputs.Removed {
		reasons[r.Area] = r.Reason
	}
	assert.Equal(t, "nobody home", reasons["kitchen"])
	assert.Equal(t, "nobody home", reasons["bedroom"])
}

// twoPeopleHome sets two known people home and no guests, and waits until the plugin has read it.
func twoPeopleHome(t *testing.T, server *MockHAServer, mgr *roompresence.Manager) {
	t.Helper()
	server.SetState("input_boolean.nick_home", "on", nil)
	server.SetState("input_boolean.caroline_home", "on", nil)
	server.SetState("input_boolean.assistant_here", "off", nil)
	server.SetState("input_boolean.have_guests", "off", nil)
	require.Eventually(t, func() bool {
		in := mgr.GetShadowState().Inputs.Current
		return in["isCarolineHome"] == true && in["isNickHome"] == true && in["isHaveGuests"] == false
	}, 5*time.Second, 10*time.Millisecond)
}

// GIVEN two people are home: one went into the bedroom, one is in the kitchen
// WHEN Frigate keeps losing the person in the kitchen and finding them again a step away in the lounge, after
// the hand-off window, and each time they step back into the kitchen or towards the study door
// THEN the house holds two tokens the whole time
//
// INVARIANT: one person has one token. Before the fix each new track started where no token was, stayed
// unconfirmed, and made a new token when it walked. The old token stayed until its idle limit, so the count
// grew by one with every re-detection.
func TestScenario_RoomPresence_RefoundPersonKeepsOneToken(t *testing.T) {
	server, mgr, cleanup := setupRoomPresenceScenario(t, func(cfg *roompresence.Config) {
		cfg.HandoffWindow = 100 * time.Millisecond
	})
	defer cleanup()
	tokens := func() int { return len(mgr.GetShadowState().Outputs.Tokens) }

	t.Log("GIVEN: two people are home; one went into the bedroom, the other into the kitchen")
	twoPeopleHome(t, server, mgr)
	publishFrigate(t, server, "update", "sleeper", "cam_hall", []string{"hall_to_bedroom"}, "hall_to_bedroom")
	publishFrigate(t, server, "end", "sleeper", "cam_hall", []string{"hall_to_bedroom"}, "hall_to_bedroom")
	require.Eventually(t, func() bool { return mgr.Occupied("bedroom") }, 5*time.Second, 10*time.Millisecond)
	time.Sleep(200 * time.Millisecond) // the cook is someone else, not a hand-off
	publishFrigate(t, server, "update", "cook", "cam_kitchen", []string{"kitchen_to_hall", "kitchen"}, "kitchen")
	publishFrigate(t, server, "end", "cook", "cam_kitchen", []string{"kitchen_to_hall", "kitchen"}, "kitchen")
	require.Eventually(t, func() bool { return mgr.Occupied("bedroom") && mgr.Occupied("kitchen") && tokens() == 2 },
		5*time.Second, 10*time.Millisecond)

	walks := []struct {
		cam   string
		zones []string // the person is in the first zone when Frigate finds them
		last  string   // where they are when the track ends
	}{
		{"cam_lounge", []string{"lounge", "kitchen"}, "kitchen"},           // found in the lounge, steps back into the kitchen
		{"cam_lounge", []string{"lounge", "lounge_to_study"}, "lounge"},    // found in the lounge, turns at the study door
		{"cam_kitchen", []string{"kitchen", "kitchen_to_hall"}, "kitchen"}, // found in the kitchen, turns at the hall door
	}
	for i, w := range walks {
		id := fmt.Sprintf("refound%d", i)
		t.Logf("WHEN: Frigate finds the cook again in the %s after the hand-off window (%s)", w.zones[0], id)
		time.Sleep(200 * time.Millisecond) // outside the 100 ms hand-off window
		publishFrigate(t, server, "update", id, w.cam, w.zones[:1], w.zones[0])
		publishFrigate(t, server, "update", id, w.cam, w.zones, w.zones[1])
		publishFrigate(t, server, "end", id, w.cam, w.zones, w.last)
		require.Eventually(t, func() bool {
			for _, r := range mgr.GetShadowState().Outputs.RecentTracks {
				if r.ID == id {
					return r.Confirmed
				}
			}
			return false
		}, 5*time.Second, 10*time.Millisecond)

		t.Log("THEN: the house still holds two tokens, one in the bedroom")
		assert.Equal(t, 2, tokens(), "after %s", id)
		assert.True(t, mgr.Occupied("bedroom"))
	}
	assert.True(t, mgr.Occupied("kitchen"), "the last track ended in the kitchen")
	assert.False(t, mgr.Occupied("lounge"), "no token is left behind in the lounge")
}

// GIVEN two people are home and both asleep in the bedroom, with both bed sensors on
// WHEN the bed sensors blip to off and unavailable together, as a polled integration does, and Frigate
// reports short false person tracks in the kitchen meanwhile
// THEN the kitchen stays empty and the house holds one token
//
// INVARIANT: an occupied bed counts as a person. The bedroom holds one token for both beds, by design. Before
// the fix the house looked short of tokens all night, so every short false track confirmed through "fewer
// tokens than people home" and made a phantom token.
func TestScenario_RoomPresence_TwoSleepersInOneBedroomBlockFalseTokens(t *testing.T) {
	const bedB = "binary_sensor.example_bed_presence_2"
	server, mgr, cleanup := setupRoomPresenceScenario(t, func(cfg *roompresence.Config) {
		cfg.HandoffWindow = 100 * time.Millisecond
		cfg.Areas["bedroom"].BedSensors = append(cfg.Areas["bedroom"].BedSensors, bedB)
	})
	defer cleanup()

	t.Log("GIVEN: two people are home and both get into bed")
	twoPeopleHome(t, server, mgr)
	server.SetState("binary_sensor.example_bed_presence", "on", nil)
	server.SetState(bedB, "on", nil)
	require.Eventually(t, func() bool { return mgr.Occupied("bedroom") }, 5*time.Second, 10*time.Millisecond)
	tokens := func() int { return len(mgr.GetShadowState().Outputs.Tokens) }
	require.Equal(t, 1, tokens(), "one token stands for both beds")

	ghost := func(id string) {
		t.Helper()
		publishFrigate(t, server, "update", id, "cam_kitchen", []string{"kitchen"}, "kitchen")
		publishFrigate(t, server, "end", id, "cam_kitchen", []string{"kitchen"}, "kitchen")
		require.Eventually(t, func() bool {
			for _, r := range mgr.GetShadowState().Outputs.RecentTracks {
				if r.ID == id {
					return true
				}
			}
			return false
		}, 5*time.Second, 10*time.Millisecond)
	}

	t.Log("WHEN: a short false track appears in the kitchen")
	ghost("ghost1")

	t.Log("AND: both bed sensors drop to off together, a false track appears, and they come back on")
	server.SetState("binary_sensor.example_bed_presence", "off", nil)
	server.SetState(bedB, "off", nil)
	ghost("ghost2")
	server.SetState("binary_sensor.example_bed_presence", "on", nil)
	server.SetState(bedB, "on", nil)

	t.Log("AND: both bed sensors go unavailable together, and a false track appears")
	server.SetState("binary_sensor.example_bed_presence", "unavailable", nil)
	server.SetState(bedB, "unavailable", nil)
	ghost("ghost3")

	t.Log("THEN: the kitchen stays empty and the house still holds one token")
	assert.False(t, mgr.Occupied("kitchen"))
	assert.Equal(t, 1, tokens())
	for _, r := range mgr.GetShadowState().Outputs.RecentTracks {
		assert.False(t, r.Confirmed, "track %s", r.ID)
		assert.Equal(t, "dropped: never confirmed", r.Outcome, "track %s", r.ID)
	}
}

// GIVEN two people are home, and one of them sits still in the lounge, out of Frigate's view
// WHEN the other, whom no camera saw arrive, appears in the kitchen and walks into the lounge
// THEN both people count: the lounge holds two tokens
//
// INVARIANT: a real second person still gets a token. The house had fewer tokens than people home, so the new
// track makes its own token instead of taking over the sitter's.
func TestScenario_RoomPresence_SecondPersonNextToStillPersonGetsToken(t *testing.T) {
	server, mgr, cleanup := setupRoomPresenceScenario(t, func(cfg *roompresence.Config) {
		cfg.HandoffWindow = 100 * time.Millisecond
	})
	defer cleanup()

	t.Log("GIVEN: two people are home; one walked to the lounge couch and Frigate lost them")
	twoPeopleHome(t, server, mgr)
	publishFrigate(t, server, "update", "sitter", "cam_lounge", []string{"lounge_to_study", "lounge"}, "lounge")
	publishFrigate(t, server, "end", "sitter", "cam_lounge", []string{"lounge_to_study", "lounge"}, "lounge")
	require.Eventually(t, func() bool { return mgr.Occupied("lounge") }, 5*time.Second, 10*time.Millisecond)
	time.Sleep(200 * time.Millisecond) // outside the 100 ms hand-off window

	t.Log("WHEN: a second person appears in the kitchen and walks into the lounge")
	publishFrigate(t, server, "update", "second", "cam_kitchen", []string{"kitchen"}, "kitchen")
	publishFrigate(t, server, "update", "second", "cam_kitchen", []string{"kitchen", "lounge"}, "lounge")

	t.Log("THEN: the lounge holds two tokens")
	require.Eventually(t, func() bool { return mgr.GetShadowState().Outputs.Areas["lounge"].Tokens == 2 },
		5*time.Second, 10*time.Millisecond)
	assert.Len(t, mgr.GetShadowState().Outputs.Tokens, 2)
}

// GIVEN two people are tracked: one stays in the hall while overlapping tracks move the other's token
// WHEN a successor starts in the next area within the hand-off window and confirms after the window
// THEN the moving person's token moves from the kitchen instead of being duplicated
//
// INVARIANT: a shared token's location, not a remaining holder's stale area, determines a hand-off. A genuinely
// separate simultaneous person keeps their token, and the source output turns off after its configured delay.
func TestScenario_RoomPresence_ConfirmedSuccessorTakesQuietActiveTrackToken(t *testing.T) {
	const offDelay = 300 * time.Millisecond
	server, mgr, cleanup := setupRoomPresenceScenario(t, func(cfg *roompresence.Config) {
		cfg.HandoffWindow = 500 * time.Millisecond
		cfg.OutputOffDelay = offDelay
		cfg.Areas["dining"] = &roompresence.AreaConfig{Seen: true, Neighbors: []string{"kitchen"}}
	})
	defer cleanup()

	t.Log("GIVEN: two people are home; one remains tracked in the hall")
	server.SetState("input_boolean.kitchen_occupied", "off", nil)
	twoPeopleHome(t, server, mgr)
	publishFrigate(t, server, "update", "stationary", "cam_hall", []string{"hall_to_bedroom"}, "hall_to_bedroom")
	require.Eventually(t, func() bool { return mgr.Occupied("hall") }, 5*time.Second, 10*time.Millisecond)

	t.Log("AND: overlapping cameras share the moving person's token, and the bridge camera moves it to the kitchen")
	time.Sleep(600 * time.Millisecond) // outside the 500 ms hand-off window
	publishFrigate(t, server, "update", "moving-old", "cam_dining", []string{"dining"}, "dining")
	require.Eventually(t, func() bool { return mgr.Occupied("dining") }, 5*time.Second, 10*time.Millisecond)
	publishFrigate(t, server, "update", "moving-bridge", "cam_kitchen", []string{"dining"}, "dining")
	require.Eventually(t, func() bool {
		for _, tok := range mgr.GetShadowState().Outputs.Tokens {
			if tok.Area == "dining" && len(tok.Tracks) == 2 {
				return true
			}
		}
		return false
	}, 5*time.Second, 10*time.Millisecond)
	publishFrigate(t, server, "update", "moving-bridge", "cam_kitchen",
		[]string{"dining", "kitchen"}, "kitchen")
	require.Eventually(t, func() bool { return mgr.Occupied("kitchen") }, 5*time.Second, 10*time.Millisecond)
	waitForServerState(t, server, "input_boolean.kitchen_occupied", "on")
	publishFrigate(t, server, "end", "moving-bridge", "cam_kitchen", []string{"dining", "kitchen"}, "kitchen")
	require.Eventually(t, func() bool { return len(mgr.GetShadowState().Outputs.Tokens) == 2 },
		5*time.Second, 10*time.Millisecond)

	t.Log("WHEN: the next camera starts within the hand-off window, then confirms after it")
	publishFrigate(t, server, "update", "moving-new", "cam_lounge", []string{"lounge"}, "lounge")
	time.Sleep(600 * time.Millisecond) // outside the 500 ms hand-off window; lets lounge_to_study be treated as confirmation
	publishFrigate(t, server, "update", "moving-new", "cam_lounge",
		[]string{"lounge", "lounge_to_study"}, "lounge_to_study")

	t.Log("THEN: exactly two tokens remain, in the hall and lounge, and none remains in the kitchen")
	require.Eventually(t, func() bool {
		return len(mgr.GetShadowState().Outputs.Tokens) == 2 && mgr.Occupied("hall") &&
			mgr.Occupied("lounge") && !mgr.Occupied("kitchen")
	}, 5*time.Second, 10*time.Millisecond)
	waitForServerState(t, server, "input_boolean.kitchen_occupied", "off")

	t.Log("AND WHEN: the moving person later returns to the kitchen")
	publishFrigate(t, server, "update", "moving-new", "cam_lounge",
		[]string{"lounge", "lounge_to_study", "kitchen"}, "kitchen")

	t.Log("THEN: the kitchen becomes occupied normally without creating another token")
	waitForServerState(t, server, "input_boolean.kitchen_occupied", "on")
	assert.Len(t, mgr.GetShadowState().Outputs.Tokens, 2)
}

// GIVEN two people are home and accounted for: one in the bedroom, one standing still in the kitchen
// WHEN Frigate starts a second track for the person in the kitchen shortly before it ends the first one, and then
// updates the second track about once a minute because they do not move
// THEN isKitchenOccupied stays on for as long as the second track is updated, and turns off output_clear_after
// after it ends
//
// INVARIANT: a person whom a camera keeps reporting keeps their room occupied, also when Frigate replaces their
// track. Before the fix the second track started while the first still held the token, so it stayed unconfirmed.
// Nothing looked again when the first track ended, and every later update was ignored.
func TestScenario_RoomPresence_OverlappingSuccessorKeepsStillPersonPresent(t *testing.T) {
	const clearAfter = 2 * time.Minute
	clk := clock.NewMockClock(time.Now())
	server, mgr, cleanup := setupRoomPresenceScenarioWithClock(t, clk.Now, func(cfg *roompresence.Config) {
		cfg.TrackSilenceTimeout = 3 * time.Minute
		cfg.OutputClearAfter = map[string]time.Duration{"isKitchenOccupied": clearAfter}
	})
	defer cleanup()
	send := func(typ, id, cam string, entered []string, current ...string) {
		t.Helper()
		handled := mgr.GetShadowState().Outputs.EventsHandled
		publishFrigate(t, server, typ, id, cam, entered, current...)
		require.Eventually(t, func() bool { return mgr.GetShadowState().Outputs.EventsHandled > handled },
			5*time.Second, 10*time.Millisecond, "the plugin handled %s of %s", typ, id)
	}
	kitchenOn := func() bool { return mgr.GetShadowState().Outputs.Outputs["isKitchenOccupied"] }

	t.Log("GIVEN: two people are home; one is in the bedroom, one walked into the kitchen")
	server.SetState("input_boolean.kitchen_occupied", "off", nil)
	server.SetState("input_boolean.anyone_home", "on", nil)
	twoPeopleHome(t, server, mgr)
	require.Eventually(t, func() bool { return mgr.GetShadowState().Inputs.Current["isAnyoneHome"] == true },
		5*time.Second, 10*time.Millisecond)
	send("update", "sleeper", "cam_hall", []string{"hall_to_bedroom"}, "hall_to_bedroom")
	clk.Advance(time.Second)
	send("end", "sleeper", "cam_hall", []string{"hall_to_bedroom"}, "hall_to_bedroom")
	clk.Advance(10 * time.Second) // outside the hand-off window: the cook is someone else
	send("update", "old", "cam_kitchen", []string{"kitchen_to_hall", "kitchen"}, "kitchen")
	waitForServerState(t, server, "input_boolean.kitchen_occupied", "on")

	t.Log("WHEN: Frigate starts a new track for the cook 3 s before it ends the old one")
	clk.Advance(time.Minute)
	send("update", "new", "cam_kitchen", []string{"kitchen"}, "kitchen")
	clk.Advance(3 * time.Second)
	send("end", "old", "cam_kitchen", []string{"kitchen_to_hall", "kitchen"}, "kitchen")

	t.Log("THEN: the kitchen stays occupied while the new track is updated once a minute")
	for i := 1; i <= 7; i++ {
		clk.Advance(time.Minute)
		mgr.TickForTest()
		require.True(t, kitchenOn(), "still on just before update %d", i)
		send("update", "new", "cam_kitchen", []string{"kitchen"}, "kitchen")
	}
	assert.Len(t, mgr.GetShadowState().Outputs.Tokens, 2, "one token per person")

	t.Log("WHEN: the new track ends")
	send("end", "new", "cam_kitchen", []string{"kitchen"}, "kitchen")

	t.Log("THEN: the output clears output_clear_after later, not sooner and not at the idle limit")
	clk.Advance(clearAfter - time.Millisecond)
	mgr.TickForTest()
	assert.True(t, kitchenOn(), "on just before the deadline")
	clk.Advance(2 * time.Millisecond)
	mgr.TickForTest()
	waitForServerState(t, server, "input_boolean.kitchen_occupied", "off")
}
