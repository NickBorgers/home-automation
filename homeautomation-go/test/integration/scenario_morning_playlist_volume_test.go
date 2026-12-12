package integration

import (
	"math"
	"path/filepath"
	"testing"

	"homeautomation/internal/plugins/music"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestScenario_MorningPlaylistSpecificVolumes verifies the shipped morning profile.
//
// User story: "When Techno Bunker rotates in, I want it quieter without changing simultaneous wakeup music."
//
// INVARIANT: playlist-specific multipliers change only their playlist, and integer rounding lowers every Techno Bunker
// participant target while the wakeup playlist remains unchanged.
func TestScenario_MorningPlaylistSpecificVolumes(t *testing.T) {
	t.Parallel()
	t.Log("GIVEN: the production morning music profile")
	config, err := music.LoadConfig(filepath.Join("..", "..", "..", "configs", "music_config.yaml"))
	require.NoError(t, err)

	mode := config.Music["morning"]
	require.Len(t, mode.PlaybackOptions, 5) // intentional: keeps expectedMultipliers slice in sync

	t.Log("WHEN: Techno Bunker and the other morning playlists rotate in")
	expectedMultipliers := []float64{1.0, 0.9, 1.0, 0.9, 1.3}
	for index, option := range mode.PlaybackOptions {
		assert.InDelta(t, expectedMultipliers[index], option.VolumeMultiplier, 0.001,
			"THEN: playlist %d has the intended relative volume", index+1)
	}

	t.Log("THEN: integer rounding makes every Techno Bunker speaker quieter")
	technoBunker := mode.PlaybackOptions[1]
	for _, participant := range mode.Participants {
		target := int(math.Round(float64(participant.BaseVolume) * technoBunker.VolumeMultiplier))
		assert.Less(t, target, participant.BaseVolume, participant.PlayerName)
	}

	t.Log("THEN: the simultaneous wakeup playlist keeps its configured volume")
	wakeup := config.Music["wakeup"]
	require.Len(t, wakeup.PlaybackOptions, 1)
	assert.InDelta(t, 1.0, wakeup.PlaybackOptions[0].VolumeMultiplier, 0.001)
}
