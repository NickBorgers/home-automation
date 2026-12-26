package music

import (
	"time"

	"go.uber.org/zap"
)

const (
	// The entities of isMusicHoldActive and isMasterAsleep, whose change times startup compares.
	musicHoldEntityID    = "input_boolean.music_hold"
	primarySleepEntityID = "input_boolean.master_asleep"

	// sleepAfterHoldMargin separates a real sleep from two helpers that Home Assistant restored
	// together. After its own restart, their change times differ by less than this.
	sleepAfterHoldMargin = time.Minute
)

// storeMusicHold writes the hold to its Home Assistant helper, so that the next startup can restore it.
// The plugin owns the helper: it writes the helper and reads it only at startup. SetBool skips a write
// when the helper already matches, so repeated calls are cheap and a call after a failed write tries
// again. After a failure the hold still works in memory.
func (m *Manager) storeMusicHold(held bool) {
	if m.readOnly {
		return
	}
	if err := m.stateManager.SetBool("isMusicHoldActive", held); err != nil {
		m.logger.Warn("Failed to store the music hold in Home Assistant", zap.Bool("held", held), zap.Error(err))
	}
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
