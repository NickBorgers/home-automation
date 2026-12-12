package integration

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"homeautomation/internal/plugins/music"
)

// TestScenario_MusicZoneLeaders verifies which speaker leads each production music zone.
//
// Story: "When music plays through the house, I want it to keep playing without dropouts."
//
// The leader (the first participant) streams the music and feeds every follower. Invariants:
//   - The leader is never excluded, so the zone keeps the same leader in every state.
//   - Soundbar never leads. It switches its output to the TV when TV playback starts.
func TestScenario_MusicZoneLeaders(t *testing.T) {
	t.Parallel()
	t.Log("GIVEN: the production music playback zones")
	config, err := music.LoadConfig(filepath.Join("..", "..", "..", "configs", "music_config.yaml"))
	require.NoError(t, err)

	for zoneName, mode := range config.Music {
		t.Run(zoneName, func(t *testing.T) {
			t.Logf("WHEN: the %s zone starts playback", zoneName)
			require.NotEmpty(t, mode.Participants)
			leader := mode.Participants[0]

			t.Log("THEN: the leader can carry the group and cannot drop out of its own zone")
			assert.NotEqual(t, "Soundbar", leader.PlayerName,
				"Soundbar switches to TV audio and must never lead")
			assert.Empty(t, leader.ExcludeIf, "an excluded leader would hand the group to another speaker")
		})
	}
}
