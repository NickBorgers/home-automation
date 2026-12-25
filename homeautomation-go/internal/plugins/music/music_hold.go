package music

import "go.uber.org/zap"

// musicHoldReleaseTrigger is the resolution trigger for a hold that a person released.
const musicHoldReleaseTrigger = "music hold turned off"

// musicHeld reports whether the music hold is active.
func (m *Manager) musicHeld() bool {
	m.shadowMu.RLock()
	defer m.shadowMu.RUnlock()
	return m.shadowState.Outputs.MusicHold
}

// storeMusicHold writes the hold to its Home Assistant helper. It does nothing when the helper already
// matches, so calling it after every resolution also retries a write that failed. After a failure the
// hold still works in memory, but a restart may not restore it.
func (m *Manager) storeMusicHold() {
	if m.readOnly {
		return
	}
	held := m.musicHeld()
	if err := m.stateManager.SetBool("isMusicHoldActive", held); err != nil {
		m.logger.Warn("Failed to store the music hold in Home Assistant", zap.Bool("held", held), zap.Error(err))
	}
}

// handleMusicHoldChange follows a person's change to the hold helper: on starts the hold, off releases
// it. The plugin's own writes find the hold already matching.
func (m *Manager) handleMusicHoldChange(_ string, _, newValue interface{}) {
	want, ok := newValue.(bool)
	if !ok || m.readOnly || want == m.musicHeld() {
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

// holdOnRequest starts the hold because a person turned on the helper. Primary sleep always ends a
// hold, so a request during sleep turns the helper back off.
func (zm *ZoneManager) holdOnRequest() {
	zm.resolutionMu.Lock()
	defer zm.resolutionMu.Unlock()
	defer zm.manager.storeMusicHold()

	asleep, _ := zm.manager.stateManager.GetBool("isMasterAsleep")
	if asleep || zm.manager.musicHeld() {
		return
	}
	zm.mu.RLock()
	assignments := zm.speakerZone
	zm.mu.RUnlock()
	zm.enterMusicHold(assignments, "Music hold turned on", "isMusicHoldActive")
}
