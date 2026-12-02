package integration

import (
	"math"
	"path/filepath"
	"testing"

	"homeautomation/internal/plugins/music"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestScenario_EpicClassicalMorningPlaylistUsesLowerVolume verifies the shipped morning profile.
//
// User story: "When the Epic Classical playlist rotates in, I want it quieter than other morning music."
//
// INVARIANT: this playlist reduces each configured morning speaker target by 10% without changing the other profiles.
func TestScenario_EpicClassicalMorningPlaylistUsesLowerVolume(t *testing.T) {
	t.Parallel()
	t.Log("GIVEN: the production morning music profile")
	config, err := music.LoadConfig(filepath.Join("..", "..", "..", "configs", "music_config.yaml"))
	require.NoError(t, err)

	mode := config.Music["morning"]
	require.Len(t, mode.PlaybackOptions, 5)

	t.Log("WHEN: each morning playlist rotates in")
	expectedMultipliers := []float64{1.0, 1.0, 1.0, 0.9, 1.3}
	for index, option := range mode.PlaybackOptions {
		assert.InDelta(t, expectedMultipliers[index], option.VolumeMultiplier, 0.001,
			"THEN: playlist %d has the intended relative volume", index+1)
	}

	t.Log("THEN: the louder playlist's effective targets are reduced using production rounding")
	quieterOption := mode.PlaybackOptions[3]
	for _, participant := range mode.Participants {
		expected := int(math.Round(float64(participant.BaseVolume) * 0.9))
		actual := int(math.Round(float64(participant.BaseVolume) * quieterOption.VolumeMultiplier))
		assert.Equal(t, expected, actual, "%s gets its reduced target", participant.PlayerName)
	}
}
