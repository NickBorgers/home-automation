package music

import (
	"errors"
	"slices"
	"strings"

	"homeautomation/internal/state"

	"go.uber.org/zap"
)

const (
	// currentlyPlayingSeparator separates the zones in currentlyPlayingMusicUri.
	currentlyPlayingSeparator = "; "

	// nothingPlaying is the value of currentlyPlayingMusicUri when no zone plays. It is not empty,
	// because long-term history stores can skip empty values and would then never show a stop.
	// It cannot match a zone, not even one named "none": each zone entry has ": " after the name.
	nothingPlaying = "none"

	// maxCurrentlyPlayingLength is the most characters written to currentlyPlayingMusicUri.
	// Home Assistant rejects a value longer than the helper's own max, which can be below the
	// 255 that an input_text allows. The helper needs a max of at least this value.
	maxCurrentlyPlayingLength = 200
)

// currentlyPlayingEntry describes one zone and its playlist, for example "evening: tidal:<playlist id>"
// or "evening: example-jazz" for .../example-jazz.m3u.
func currentlyPlayingEntry(zoneName, playlistURI string) string {
	if playlistURI == "" {
		return zoneName + ": unknown"
	}
	playlist := strings.TrimRight(playlistURI, "/")
	playlist = strings.TrimSuffix(playlist[strings.LastIndex(playlist, "/")+1:], ".m3u")
	if strings.Contains(playlistURI, "tidal.com/") {
		playlist = "tidal:" + playlist
	}
	return zoneName + ": " + playlist
}

// formatCurrentlyPlaying describes playing zones and the sleep playlist still fading, sorted by zone name.
func formatCurrentlyPlaying(zones []*Zone, fadingSleepEntry string) string {
	entries := make([]string, 0, len(zones))
	for _, zone := range zones {
		if zone.PlaybackStatus == ZonePlaybackPlaying {
			entries = append(entries, currentlyPlayingEntry(zone.Name, zone.PlaylistURI))
			if zone.Name == "sleep" || zone.Name == "wakeup" {
				fadingSleepEntry = ""
			}
		}
	}
	if fadingSleepEntry != "" {
		entries = append(entries, fadingSleepEntry)
	}
	if len(entries) == 0 {
		return nothingPlaying
	}
	slices.Sort(entries)
	value := []rune(strings.Join(entries, currentlyPlayingSeparator))
	if len(value) > maxCurrentlyPlayingLength {
		return string(value[:maxCurrentlyPlayingLength-1]) + "…"
	}
	return string(value)
}

// publishCurrentlyPlaying writes what plays to currentlyPlayingMusicUri, so that Home Assistant keeps
// its history. It is the only writer. Call it after zones start or stop, without zone locks held.
// SetString skips a write when the value did not change.
func (m *Manager) publishCurrentlyPlaying() {
	m.publishPlaybackHistory(true)
}

// SleepFadeSilent discards the carried sleep entry when Sleep Hygiene reaches zero on every speaker.
func (m *Manager) SleepFadeSilent() {
	m.publishPlaybackHistory(false)
}

func (m *Manager) publishPlaybackHistory(keepFadingSleep bool) {
	// Zones start in goroutines. Read and write as one step, so that an older value cannot land last.
	m.publishMu.Lock()
	defer m.publishMu.Unlock()

	zones := m.GetActiveZones()
	waking, _ := m.stateManager.GetBool("isWakeSequenceActive")
	fading, _ := m.stateManager.GetBool("isFadeOutInProgress")

	m.shadowMu.Lock()
	var fadingSleepEntry string
	if keepFadingSleep && waking && fading && !m.shadowState.Outputs.MusicHold {
		for entry := range strings.SplitSeq(m.shadowState.Outputs.CurrentlyPlaying, currentlyPlayingSeparator) {
			if strings.HasPrefix(entry, "sleep: ") {
				fadingSleepEntry = entry
				break
			}
		}
	}
	value := formatCurrentlyPlaying(zones, fadingSleepEntry)
	m.shadowState.Outputs.CurrentlyPlaying = value
	m.shadowMu.Unlock()

	if err := m.stateManager.SetString("currentlyPlayingMusicUri", value); err != nil &&
		!errors.Is(err, state.ErrReadOnlyMode) {
		m.logger.Error("Failed to store what plays in Home Assistant", zap.String("value", value), zap.Error(err))
	}
}

// storedTidalOption returns the Tidal playlist that currentlyPlayingMusicUri names for the zone. After a
// restart it tells the Tidal playlists of a zone apart, because Sonos reports only the current track.
// A value without an entry for the zone, such as "none", "", "unknown" or "unavailable", finds nothing.
func (m *Manager) storedTidalOption(zoneName string, options []PlaybackOption) (PlaybackOption, bool) {
	stored, err := m.stateManager.GetString("currentlyPlayingMusicUri")
	if err != nil {
		return PlaybackOption{}, false
	}
	entries := strings.Split(stored, currentlyPlayingSeparator)
	for _, option := range options {
		if option.MediaType == "tidal" && slices.Contains(entries, currentlyPlayingEntry(zoneName, option.URI)) {
			return option, true
		}
	}
	return PlaybackOption{}, false
}
