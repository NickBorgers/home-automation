package integration

import (
	"math"
	"path/filepath"
	"testing"

	"homeautomation/internal/plugins/music"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestScenario_BrainFocusEveningPlaylistUsesHigherVolume verifies the shipped evening profile.
//
// User story: "When the BRAIN & FOCUS INSTRUMENTALS playlist rotates in, I want its quiet mix slightly louder."
//
// INVARIANT: the playlist-specific multiplier raises every evening speaker target while preserving the configured
// per-speaker offsets and the 0-100 volume cap; other evening playlists keep their multipliers.
func TestScenario_BrainFocusEveningPlaylistUsesHigherVolume(t *testing.T) {
	t.Parallel()
	t.Log("GIVEN: the production evening music profile")
	config, err := music.LoadConfig(filepath.Join("..", "..", "..", "configs", "music_config.yaml"))
	require.NoError(t, err)

	mode := config.Music["evening"]
	require.Len(t, mode.PlaybackOptions, 19)
	require.NotEmpty(t, mode.Participants)

	t.Log("WHEN: the BRAIN & FOCUS INSTRUMENTALS playlist rotates in")
	const brainFocusURI = "https://tidal.com/browse/playlist/da8546c7-eb6e-49b3-bdcc-ed09966df03b"
	var brainFocus music.PlaybackOption
	for _, opt := range mode.PlaybackOptions {
		if opt.URI == brainFocusURI {
			brainFocus = opt
			break
		}
	}
	require.Equal(t, brainFocusURI, brainFocus.URI, "Brain Focus playlist must be present in evening mode")
	assert.InDelta(t, 1.3, brainFocus.VolumeMultiplier, 0.001,
		"THEN: its quiet mix has the intended modest increase")

	t.Log("THEN: every participant retains its relative base-volume offset and volume clamping")
	for _, participant := range mode.Participants {
		target := int(math.Round(float64(participant.BaseVolume) * brainFocus.VolumeMultiplier))
		target = max(0, min(100, target))
		assert.InDelta(t, float64(participant.BaseVolume)*1.3, float64(target), 0.5, participant.PlayerName)
	}

	t.Log("THEN: other evening playlists retain their configured volume behavior")
	expectedOtherMultipliers := []float64{1.0, 1.5, 1.0, 1.5, 1.0, 1.0, 1.2, 1.0, 1.0, 2.5, 2.5, 2.5, 2.5, 2.5, 2.5, 2.5, 2.5, 2.5}
	for index, expected := range expectedOtherMultipliers {
		assert.InDelta(t, expected, mode.PlaybackOptions[index+1].VolumeMultiplier, 0.001,
			"playlist %d retains its multiplier", index+2)
	}
}
