package music

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"time"
	"unicode/utf8"

	"go.uber.org/zap"
)

const (
	// The entities of isMusicHoldActive and isMasterAsleep, whose change times startup compares.
	musicHoldEntityID    = "input_boolean.music_hold"
	musicHoldScopeEntity = "input_text.music_hold_speakers"
	primarySleepEntityID = "input_boolean.master_asleep"

	// sleepAfterHoldMargin separates a real sleep from two helpers that Home Assistant restored
	// together. After its own restart, their change times differ by less than this.
	sleepAfterHoldMargin  = time.Minute
	musicHoldWriteTimeout = time.Second
	musicHoldScopeMax     = 255
)

// storeMusicHold saves the managed speaker scope before setting the hold toggle. Both writes share a
// short deadline, so control continues in memory even if Home Assistant does not answer. The state
// manager skips unchanged toggle writes and rolls back its cache on failure so a later clear can retry.
func (m *Manager) storeMusicHold(held bool, assignments map[string]string) {
	if m.readOnly {
		return
	}
	ctx, cancel := context.WithTimeout(m.ctx, musicHoldWriteTimeout)
	defer cancel()
	if held {
		speakers := slices.AppendSeq([]string{}, maps.Keys(assignments))
		slices.Sort(speakers)
		encoded, err := json.Marshal(speakers)
		if err != nil {
			m.logger.Warn("Failed to encode the held speaker scope", zap.Error(err))
			return
		}
		if utf8.RuneCount(encoded) > musicHoldScopeMax {
			m.logger.Warn("Held speaker scope exceeds the Home Assistant text helper limit")
			return
		}
		if err := m.haClient.CallService(ctx, "input_text", "set_value", map[string]interface{}{
			"entity_id": musicHoldScopeEntity,
			"value":     string(encoded),
		}); err != nil {
			m.logger.Warn("Failed to store the held speaker scope in Home Assistant", zap.Error(err))
			return
		}
	}
	if err := m.stateManager.SetBoolContext(ctx, "isMusicHoldActive", held); err != nil {
		m.logger.Warn("Failed to store the music hold in Home Assistant", zap.Bool("held", held), zap.Error(err))
	}
}

func (m *Manager) storedHoldAssignments() map[string]string {
	stored, err := m.haClient.GetState(musicHoldScopeEntity)
	if err != nil || stored == nil {
		return nil
	}
	var speakers []string
	if err := json.Unmarshal([]byte(stored.State), &speakers); err != nil || speakers == nil {
		return nil
	}
	assignments := make(map[string]string, len(speakers))
	for _, speaker := range speakers {
		if speaker != "" {
			assignments[speaker] = ""
		}
	}
	return assignments
}

// storedHoldApplies reports whether startup should restore the stored hold. Primary sleep ends a hold,
// so a hold from before a sleep that began and ended while the app was down does not apply. If the
// change times cannot be read, the hold applies.
func (m *Manager) storedHoldApplies() bool {
	if stored, _ := m.stateManager.GetBool("isMusicHoldActive"); !stored {
		return false
	}
	hold, err := m.haClient.GetState(musicHoldEntityID)
	if err != nil || hold == nil {
		return true
	}
	sleep, err := m.haClient.GetState(primarySleepEntityID)
	if err != nil || sleep == nil {
		return true
	}
	if sleep.LastChanged.Sub(hold.LastChanged) > sleepAfterHoldMargin {
		m.logger.Info("Not restoring the stored music hold: primary sleep changed after it began")
		return false
	}
	return true
}
