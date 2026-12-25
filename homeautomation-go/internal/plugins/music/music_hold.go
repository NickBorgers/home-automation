package music

import (
	"time"

	"go.uber.org/zap"
)

const (
	// musicHoldReleaseTrigger is the resolution trigger for a hold that a person released.
	musicHoldReleaseTrigger = "music hold turned off"

	// sleepAfterHoldMargin separates a real sleep from two helpers that Home Assistant restored
	// together. After its own restart, their change times differ by less than this.
	sleepAfterHoldMargin = time.Minute
)

// musicHeld reports whether the music hold is active.
func (m *Manager) musicHeld() bool {
	m.shadowMu.RLock()
	defer m.shadowMu.RUnlock()
	return m.shadowState.Outputs.MusicHold
}

// storeMusicHold writes the hold to its Home Assistant helper. It does nothing when the helper already
// matches, so calling it at every resolution also retries a write that failed. After a failure the
// hold still works in memory, but a restart may not restore it.
func (m *Manager) storeMusicHold() error {
	if m.readOnly {
		return nil
	}
	m.holdStoreMu.Lock()
	defer m.holdStoreMu.Unlock()

	m.shadowMu.RLock()
	held := m.shadowState.Outputs.MusicHold && !m.holdReleasing
	m.shadowMu.RUnlock()

	// Set these before the write, because the write calls handleMusicHoldChange.
	m.holdWanted.Store(held)
	m.holdUnsaved.Store(true)
	if err := m.stateManager.SetBool("isMusicHoldActive", held); err != nil {
		m.logger.Warn("Failed to store the music hold in Home Assistant", zap.Bool("held", held), zap.Error(err))
		return err
	}
	m.holdUnsaved.Store(false)
	return nil
}

// storeMusicHoldRelease clears the helper for a reset, before the reset sends speaker commands. The
// hold stays active in memory until zone resolution releases it.
func (m *Manager) storeMusicHoldRelease() error {
	m.shadowMu.Lock()
	m.holdReleasing = m.shadowState.Outputs.MusicHold
	m.shadowMu.Unlock()
	return m.storeMusicHold()
}

// handleMusicHoldChange follows a person's change to the hold helper: on starts the hold, off releases
// it. The plugin's own writes find the helper already at the wanted value.
func (m *Manager) handleMusicHoldChange(_ string, _, newValue interface{}) {
	want, ok := newValue.(bool)
	if !ok || m.readOnly || want == m.holdWanted.Load() {
		return
	}
	if m.holdUnsaved.Load() {
		// A resync found the old value because the plugin's last write failed. Nobody changed the
		// helper, so keep the hold as it is and write it again.
		_ = m.storeMusicHold()
		return
	}
	if want {
		m.zoneManager.holdOnRequest()
		return
	}
	if err := m.zoneManager.ResolveZones(musicHoldReleaseTrigger); err != nil {
		m.logger.Error("Failed to resolve zones after the music hold was turned off", zap.Error(err))
	}
}

// storedHoldApplies reports whether startup should restore the stored hold. Primary sleep ends a hold,
// so a hold from before a sleep that began and ended while the app was down does not apply. If the
// change times cannot be read, the hold applies.
func (m *Manager) storedHoldApplies() bool {
	if stored, _ := m.stateManager.GetBool("isMusicHoldActive"); !stored {
		return false
	}
	hold, err := m.haClient.GetState("input_boolean.music_hold")
	if err != nil || hold == nil {
		return true
	}
	sleep, err := m.haClient.GetState("input_boolean.master_asleep")
	if err != nil || sleep == nil {
		return true
	}
	if sleep.LastChanged.Sub(hold.LastChanged) > sleepAfterHoldMargin {
		m.logger.Info("Clearing the stored music hold: primary sleep happened after it began")
		return false
	}
	return true
}

// holdOnRequest starts the hold because a person turned on the helper. Primary sleep always ends a
// hold, so a request during sleep turns the helper back off.
func (zm *ZoneManager) holdOnRequest() {
	zm.resolutionMu.Lock()
	defer zm.resolutionMu.Unlock()

	asleep, _ := zm.manager.stateManager.GetBool("isMasterAsleep")
	if asleep || zm.manager.musicHeld() {
		_ = zm.manager.storeMusicHold()
		return
	}
	zm.mu.RLock()
	assignments := zm.speakerZone
	zm.mu.RUnlock()
	zm.enterMusicHold(assignments, "Music hold turned on", "isMusicHoldActive")
}
