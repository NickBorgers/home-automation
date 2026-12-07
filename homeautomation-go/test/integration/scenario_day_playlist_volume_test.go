package integration

import (
	"math"
	"path/filepath"
	"testing"

	"homeautomation/internal/plugins/music"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestScenario_PianoGuysDayPlaylistUsesLowerVolume verifies the shipped day profile.
//
// User story: "When The Piano Guys playlist rotates in during the day, I want it quieter."
//
// INVARIANT: only The Piano Guys playlist lowers the day speaker targets; per-speaker offsets,
// rounding, and volume clamping remain unchanged.
func TestScenario_PianoGuysDayPlaylistUsesLowerVolume(t *testing.T) {
	t.Parallel()
	t.Log("GIVEN: the shipped day music profile")
	config, err := music.LoadConfig(filepath.Join("..", "..", "..", "configs", "music_config.yaml"))
	require.NoError(t, err)

	mode := config.Music["day"]
	require.Len(t, mode.PlaybackOptions, 8)

	t.Log("WHEN: The Piano Guys playlist rotates in")
	const pianoGuysURI = "http://rain-sounds.nickborgers.net:8080/playlists/evening-piano-guys.m3u"
	var pianoGuys music.PlaybackOption
	for _, option := range mode.PlaybackOptions {
		if option.URI == pianoGuysURI {
			pianoGuys = option
			break
		}
	}
	require.Equal(t, pianoGuysURI, pianoGuys.URI)
	assert.InDelta(t, 1.6, pianoGuys.VolumeMultiplier, 0.001,
		"THEN: its playlist-specific multiplier is reduced")

	t.Log("THEN: speaker targets retain relative offsets, rounding, and clamping")
	expectedTargets := map[string]int{
		"Pantry": 14, "Utility": 13, "Lounge": 14, "Kitchen": 13, "Soundbar": 16,
		"Kids Bathroom": 11, "Primary Bed": 11, "Primary Bath": 11, "Sitting": 14,
	}
	for _, participant := range mode.Participants {
		target := int(math.Round(float64(participant.BaseVolume) * pianoGuys.VolumeMultiplier))
		target = max(0, min(100, target))
		assert.Equal(t, expectedTargets[participant.PlayerName], target, participant.PlayerName)
	}

	t.Log("THEN: all other day playlists retain their configured volume behavior")
	for _, option := range mode.PlaybackOptions {
		if option.URI != pianoGuysURI {
			assert.InDelta(t, 1.0, option.VolumeMultiplier, 0.001, option.URI)
		}
	}
}
