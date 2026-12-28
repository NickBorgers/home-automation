package music

import (
	"bufio"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"time"

	"homeautomation/internal/ha"
	"homeautomation/internal/shadowstate"

	"go.uber.org/zap"
)

// tidalTrackURIPrefix is what Sonos reports in media_content_id for any Tidal-backed track
// after resolving a sharelink. Example: "x-sonos-http:track%2f219523260.flac?sid=174&sn=9".
// The original sharelink (https://tidal.com/browse/playlist/...) is never visible here.
const tidalTrackURIPrefix = "x-sonos-http:track"

// m3uFetchTimeout is the per-request timeout for fetching a configured m3u playlist
// during startup reconciliation. Short — the m3u host is on the local network.
const m3uFetchTimeout = 5 * time.Second

func (m *Manager) adoptStartupZonePlayback(zone *Zone, selected PlaybackOption, trigger string) bool {
	if trigger != "startup" {
		return false
	}

	leadEntityID := m.getSpeakerEntityID(zone.LeadSpeaker)
	lead, err := m.readStartupLead(zone.LeadSpeaker)
	if err != nil {
		m.logger.Debug("Startup reconciliation skipped: failed to read lead speaker state",
			zap.String("speaker", zone.LeadSpeaker),
			zap.Error(err))
		return false
	}
	// A paused lead is adopted too. The running app never resumes music that someone
	// paused, so a restart must not either. The mode and group checks below still apply,
	// so paused music from another mode is replaced.
	paused := lead.state == "paused"
	if lead.state != "playing" && !paused {
		m.logger.Debug("Startup reconciliation skipped: lead speaker is not playing or paused",
			zap.String("speaker", zone.LeadSpeaker),
			zap.String("state", lead.state))
		return false
	}

	currentURI := lead.uri
	if currentURI == "" {
		m.logger.Debug("Startup reconciliation skipped: lead speaker has no current media URI",
			zap.String("speaker", zone.LeadSpeaker))
		return false
	}

	playbackOption, ok := m.playbackOptionForURI(zone.MusicType, currentURI)
	if !ok {
		m.logger.Info("Startup reconciliation mismatch: current URI is not in mode playlist pool",
			zap.String("mode", zone.MusicType),
			zap.String("current_uri", currentURI),
			zap.String("selected_uri", selected.URI))
		return false
	}

	actualGroup := lead.group
	if !m.groupRoughlyMatches(zone, actualGroup) {
		m.logger.Info("Startup reconciliation mismatch: speaker group does not match zone",
			zap.String("zone", zone.Name),
			zap.Strings("actual_group", mapKeys(actualGroup)))
		return false
	}

	participants := m.participantsWithCurrentVolumes(zone.Participants)
	m.mu.Lock()
	m.currentlyPlaying = &CurrentlyPlayingMusic{
		Type:         zone.MusicType,
		URI:          playbackOption.URI,
		MediaType:    playbackOption.MediaType,
		LeadPlayer:   zone.LeadSpeaker,
		Participants: participants,
	}
	m.mu.Unlock()

	m.zoneManager.mu.Lock()
	zone.PlaylistURI = playbackOption.URI
	zone.MediaType = playbackOption.MediaType
	zone.Participants = participants
	m.zoneManager.mu.Unlock()

	m.recordAdoptedStartupShadowState(zone.MusicType, playbackOption, participants, zone.LeadSpeaker, actualGroup, trigger)
	if playbackOption.MediaType == "tidal" {
		m.recordTidalQueue(zone.LeadSpeaker)
	}
	m.logger.Info("Adopted existing startup playback",
		zap.String("zone", zone.Name),
		zap.String("lead_speaker", zone.LeadSpeaker),
		zap.String("uri", currentURI),
		zap.Bool("paused", paused))
	// The health monitor resumes a paused speaker, so it must not watch a pause we adopted.
	if !m.readOnly && !paused {
		m.startPlaybackMonitor(leadEntityID, zone.LeadSpeaker, zone.MusicType)
	}
	return true
}

// startupPlaybackIsManual reports whether the lead speaker of a scheduled zone is playing music that
// no configured mode could have started. The app has no memory of what it played before a restart,
// so music from another configured mode counts as leftover automation, not as a manual choice.
func (m *Manager) startupPlaybackIsManual(zoneToSpeakers map[string][]string) bool {
nextLead:
	for zoneName, speakers := range zoneToSpeakers {
		if len(speakers) == 0 || m.isHandsOff(speakers[0]) {
			continue
		}
		var state, uri string
		var err error
		if m.socoClient != nil {
			state, uri, err = m.readSoCoLeadPlayback(speakers[0])
		} else {
			var lead *startupLead
			lead, err = m.readStartupLead(speakers[0])
			if err == nil {
				state, uri = lead.state, lead.uri
			}
		}
		if err != nil {
			m.logger.Warn("Failed to read the lead speaker at startup; manual playback cannot be detected",
				zap.String("zone", zoneName),
				zap.String("speaker", speakers[0]),
				zap.Error(err))
			continue
		}
		if state != "playing" || uri == "" || isNonMusicURI(uri) {
			continue
		}
		for _, mode := range m.config.Music {
			for _, option := range mode.PlaybackOptions {
				if option.URI == uri || (option.MediaType == "tidal" && strings.HasPrefix(uri, tidalTrackURIPrefix)) {
					continue nextLead
				}
				// Tracks from an m3u playlist play over HTTP. Other sources need no playlist fetch.
				if option.MediaType != "music" || !strings.HasPrefix(uri, "http") {
					continue
				}
				contains, err := m.m3uContainsTrack(option.URI, uri)
				if err != nil {
					m.logger.Warn("Failed to fetch m3u playlist at startup; treating playback as scheduled",
						zap.String("playlist", option.URI),
						zap.Error(err))
					continue nextLead
				}
				if contains {
					continue nextLead
				}
			}
		}
		return true
	}
	return false
}

// isNonMusicURI reports whether the URI is television audio or a link to another group's coordinator.
func isNonMusicURI(uri string) bool {
	return strings.HasPrefix(uri, "x-sonos-htastream:") || strings.HasPrefix(uri, "x-rincon:")
}

// playbackOptionForURI returns the configured PlaybackOption that the currently-playing
// URI belongs to, branching by media_type because Sonos's media_content_id never equals
// the configured URI in production:
//   - tidal: configured value is a https://tidal.com/browse/playlist/... sharelink, but
//     Sonos reports x-sonos-http:track%2f...?sid=174&sn=9 for the active track. We can't
//     verify the originating sharelink, so we match coarsely: any Tidal-backed track is
//     considered a hit if the mode has at least one tidal PlaybackOption. The option is the
//     one that currentlyPlayingMusicUri still names for the zone from before the restart.
//     Without such an entry, the playlist URI is empty because its identity is unverified.
//   - music: configured value is an m3u URL; Sonos reports the active track URL from
//     inside the playlist. We fetch the m3u (cached) and check membership.
//   - other (none today): fall back to exact match.
func (m *Manager) playbackOptionForURI(musicType, uri string) (PlaybackOption, bool) {
	mode, ok := m.config.Music[musicType]
	if !ok {
		return PlaybackOption{}, false
	}
	if strings.HasPrefix(uri, tidalTrackURIPrefix) {
		if option, ok := m.storedTidalOption(musicType, mode.PlaybackOptions); ok {
			return option, true
		}
	}
	for _, option := range mode.PlaybackOptions {
		switch option.MediaType {
		case "tidal":
			if strings.HasPrefix(uri, tidalTrackURIPrefix) {
				option.URI = ""
				return option, true
			}
		case "music":
			contains, err := m.m3uContainsTrack(option.URI, uri)
			if err != nil {
				m.logger.Warn("Startup reconciliation: failed to fetch m3u playlist for membership check",
					zap.String("playlist", option.URI),
					zap.Error(err))
				continue
			}
			if contains {
				return option, true
			}
		default:
			if option.URI == uri {
				return option, true
			}
		}
	}
	return PlaybackOption{}, false
}

// m3uContainsTrack reports whether trackURI appears in the m3u playlist at m3uURI.
// Results are cached for the Manager's lifetime.
func (m *Manager) m3uContainsTrack(m3uURI, trackURI string) (bool, error) {
	tracks, err := m.loadM3UTracks(m3uURI)
	if err != nil {
		return false, err
	}
	_, ok := tracks[trackURI]
	return ok, nil
}

func (m *Manager) loadM3UTracks(m3uURI string) (map[string]struct{}, error) {
	m.m3uCacheMu.Lock()
	if cached, ok := m.m3uCache[m3uURI]; ok {
		m.m3uCacheMu.Unlock()
		return cached, nil
	}
	m.m3uCacheMu.Unlock()

	client := &http.Client{Timeout: m3uFetchTimeout}
	resp, err := client.Get(m3uURI)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil, fmt.Errorf("m3u fetch returned HTTP %d", resp.StatusCode)
	}

	tracks := make(map[string]struct{})
	scanner := bufio.NewScanner(resp.Body)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		tracks[line] = struct{}{}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("m3u parse: %w", err)
	}

	m.m3uCacheMu.Lock()
	m.m3uCache[m3uURI] = tracks
	m.m3uCacheMu.Unlock()
	return tracks, nil
}

// startupLead is what startup reconciliation knows about the lead speaker.
type startupLead struct {
	state string          // "playing", "paused", or another state that is not adopted
	uri   string          // current track URI, empty when nothing is loaded
	group map[string]bool // entity IDs of the speakers in the lead's group, lead included
}

// readStartupLead reads the lead speaker from SoCo-CLI when it is configured, because
// SoCo-CLI addresses speakers by name and needs no Home Assistant entity. Without
// SoCo-CLI it reads the speaker's Home Assistant entity.
func (m *Manager) readStartupLead(leadSpeaker string) (*startupLead, error) {
	leadEntityID := m.getSpeakerEntityID(leadSpeaker)
	if m.socoClient == nil {
		state, err := m.haClient.GetState(leadEntityID)
		if err != nil {
			return nil, err
		}
		uri, _ := stringAttribute(state, "media_content_id")
		return &startupLead{state: state.State, uri: uri, group: m.actualGroupMembers(state, leadEntityID)}, nil
	}

	state, uri, err := m.readSoCoLeadPlayback(leadSpeaker)
	if err != nil {
		return nil, err
	}
	if state != "playing" && state != "paused" {
		return &startupLead{state: state}, nil
	}

	members, err := m.socoClient.GetGroupMembers(leadSpeaker)
	if err != nil {
		return nil, err
	}
	group := map[string]bool{leadEntityID: true}
	for _, member := range members {
		group[m.getSpeakerEntityID(member)] = true
	}
	return &startupLead{state: state, uri: uri, group: group}, nil
}

// readSoCoLeadPlayback reads the transport state and current track without querying groups.
func (m *Manager) readSoCoLeadPlayback(leadSpeaker string) (string, string, error) {
	transport, err := m.socoClient.GetPlaybackState(leadSpeaker)
	if err != nil {
		return "", "", err
	}
	// TRANSITIONING counts as playing, as in the health monitor: it occurs during track changes.
	var state string
	switch transport {
	case "PLAYING", "TRANSITIONING":
		state = "playing"
	case "PAUSED_PLAYBACK":
		state = "paused"
	default:
		state = strings.ToLower(transport)
	}
	if state != "playing" && state != "paused" {
		return state, "", nil
	}

	uri, err := m.socoClient.GetCurrentURI(leadSpeaker)
	if err != nil {
		return "", "", err
	}
	return state, uri, nil
}

func (m *Manager) actualGroupMembers(state *ha.State, leadEntityID string) map[string]bool {
	group := make(map[string]bool)
	if members, ok := stringSliceAttribute(state, "group_members"); ok {
		for _, member := range members {
			if member != "" {
				group[member] = true
			}
		}
	}
	group[leadEntityID] = true
	return group
}

func (m *Manager) groupRoughlyMatches(zone *Zone, actualGroup map[string]bool) bool {
	desired := make(map[string]bool, len(zone.Participants))
	for _, p := range zone.Participants {
		desired[m.getSpeakerEntityID(p.PlayerName)] = true
	}
	for entityID := range actualGroup {
		if !desired[entityID] {
			return false
		}
	}
	return true
}

func (m *Manager) participantsWithCurrentVolumes(participants []ParticipantWithVolume) []ParticipantWithVolume {
	result := make([]ParticipantWithVolume, 0, len(participants))
	for _, p := range participants {
		current := p
		if m.socoClient != nil {
			if volume, err := m.socoClient.GetVolume(p.PlayerName); err == nil {
				current.Volume = volume
			}
		} else if state, err := m.haClient.GetState(m.getSpeakerEntityID(p.PlayerName)); err == nil {
			if volumeLevel, ok := floatAttribute(state, "volume_level"); ok {
				current.Volume = int(math.Round(volumeLevel * 100))
			}
		}
		result = append(result, current)
	}
	return result
}

func (m *Manager) recordAdoptedStartupShadowState(musicType string, playbackOption PlaybackOption, participants []ParticipantWithVolume, leadPlayer string, actualGroup map[string]bool, trigger string) {
	speakers := make([]shadowstate.SpeakerState, 0, len(participants))
	for _, p := range participants {
		speakers = append(speakers, shadowstate.SpeakerState{
			PlayerName:    p.PlayerName,
			Volume:        p.Volume,
			BaseVolume:    p.BaseVolume,
			DefaultVolume: p.DefaultVolume,
			IsLeader:      p.PlayerName == leadPlayer,
			Active:        actualGroup[m.getSpeakerEntityID(p.PlayerName)],
		})
	}

	playlistInfo := &shadowstate.PlaylistInfo{
		URI:       playbackOption.URI,
		Name:      "",
		MediaType: playbackOption.MediaType,
	}
	reason := fmt.Sprintf("Adopted existing playback of '%s' in mode '%s'", playbackOption.URI, musicType)
	m.updateShadowState("adopt_playback", reason, trigger)
	m.updateShadowOutputs(musicType, playlistInfo, speakers, nil)
}

func stringAttribute(state *ha.State, key string) (string, bool) {
	value, ok := state.Attributes[key]
	if !ok {
		return "", false
	}
	str, ok := value.(string)
	return str, ok
}

func floatAttribute(state *ha.State, key string) (float64, bool) {
	value, ok := state.Attributes[key]
	if !ok {
		return 0, false
	}
	switch v := value.(type) {
	case float64:
		return v, true
	case float32:
		return float64(v), true
	case int:
		return float64(v), true
	default:
		return 0, false
	}
}

func stringSliceAttribute(state *ha.State, key string) ([]string, bool) {
	value, ok := state.Attributes[key]
	if !ok {
		return nil, false
	}
	switch v := value.(type) {
	case []string:
		return v, true
	case []interface{}:
		result := make([]string, 0, len(v))
		for _, item := range v {
			if str, ok := item.(string); ok {
				result = append(result, str)
			}
		}
		return result, true
	default:
		return nil, false
	}
}

func mapKeys(values map[string]bool) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	return keys
}
