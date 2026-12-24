package music

import (
	"regexp"

	"go.uber.org/zap"
)

// SoCo-CLI prefixes the current row with " *  " or " *> ", depending on playback state.
// Match numbered rows so track metadata and queue order remain part of the comparison.
var tidalQueueRowPrefix = regexp.MustCompile(`(?m)^[ 	]*(\*>?[ 	]+)?([0-9]+:)`)

// Sonos reports the same kind of track URI for every Tidal playlist, so the track URI cannot show
// that someone switched from the scheduled Tidal playlist to another one. The queue can: automation
// clears the queue before it loads a playlist, and the Sonos app replaces the queue when someone
// plays a different playlist. These helpers keep the queue listing that automation loaded on each
// lead speaker and compare it with the speaker's current queue.

// recordTidalQueue saves the lead speaker's current queue listing as the one automation loaded.
// If SoCo-CLI cannot list the queue, the speaker has no saved listing.
func (m *Manager) recordTidalQueue(leadSpeaker string) {
	if m.socoClient == nil {
		return
	}
	queue, err := m.socoClient.ListQueue(leadSpeaker)
	m.tidalQueuesMu.Lock()
	defer m.tidalQueuesMu.Unlock()
	if err != nil {
		delete(m.tidalQueues, leadSpeaker)
		m.logger.Warn("Failed to list the Tidal queue; manual Tidal playback cannot be detected",
			zap.String("speaker", leadSpeaker),
			zap.Error(err))
		return
	}
	m.tidalQueues[leadSpeaker] = tidalQueueRowPrefix.ReplaceAllString(queue, "$2")
}

// forgetTidalQueue removes the saved queue listing, before automation loads a new playlist.
func (m *Manager) forgetTidalQueue(leadSpeaker string) {
	m.tidalQueuesMu.Lock()
	defer m.tidalQueuesMu.Unlock()
	delete(m.tidalQueues, leadSpeaker)
}

// moveTidalQueue moves the saved queue listing to a new group coordinator. Sonos keeps the queue
// when coordination moves to another speaker in the group.
func (m *Manager) moveTidalQueue(oldLead, newLead string) {
	m.tidalQueuesMu.Lock()
	defer m.tidalQueuesMu.Unlock()
	if queue, ok := m.tidalQueues[oldLead]; ok {
		m.tidalQueues[newLead] = queue
		delete(m.tidalQueues, oldLead)
	}
}

// tidalQueueChanged reports whether the lead speaker's queue differs from the one automation loaded.
// It reports false when there is no saved listing or the queue cannot be read, so playback that
// cannot be checked is treated as scheduled.
func (m *Manager) tidalQueueChanged(leadSpeaker string) bool {
	if m.socoClient == nil {
		return false
	}
	m.tidalQueuesMu.Lock()
	loaded, ok := m.tidalQueues[leadSpeaker]
	m.tidalQueuesMu.Unlock()
	if !ok {
		return false
	}
	queue, err := m.socoClient.ListQueue(leadSpeaker)
	if err != nil {
		m.logger.Warn("Failed to list the Tidal queue; treating playback as scheduled",
			zap.String("speaker", leadSpeaker),
			zap.Error(err))
		return false
	}
	return tidalQueueRowPrefix.ReplaceAllString(queue, "$2") != loaded
}
