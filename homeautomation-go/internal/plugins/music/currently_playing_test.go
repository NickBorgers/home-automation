package music

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"

	"homeautomation/pkg/testutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFormatCurrentlyPlaying(t *testing.T) {
	t.Parallel()
	zone := func(name, uri string, status ZonePlaybackStatus) *Zone {
		return &Zone{Name: name, PlaylistURI: uri, PlaybackStatus: status}
	}
	tests := []struct {
		name  string
		zones []*Zone
		want  string
	}{
		{name: "nothing plays", want: "none"},
		{
			name:  "a zone named none differs from nothing plays",
			zones: []*Zone{zone("none", "http://example.com/a.m3u", ZonePlaybackPlaying)},
			want:  "none: a",
		},
		{
			name: "zones are sorted by name",
			zones: []*Zone{
				zone("zone-b", "http://example.com/playlists/example-rain.m3u", ZonePlaybackPlaying),
				zone("zone-a", "https://tidal.com/browse/playlist/example-id", ZonePlaybackPlaying),
			},
			want: "zone-a: tidal:example-id; zone-b: example-rain",
		},
		{
			name: "only zones that play are shown",
			zones: []*Zone{
				zone("zone-a", "http://example.com/a.m3u", ZonePlaybackStarting),
				zone("zone-b", "http://example.com/b.m3u", ZonePlaybackRetrying),
				zone("zone-c", "spotify:playlist:example", ZonePlaybackPlaying),
			},
			want: "zone-c: spotify:playlist:example",
		},
		{
			name:  "a long value is cut",
			zones: []*Zone{zone("zone-a", "http://example.com/"+strings.Repeat("é", 300), ZonePlaybackPlaying)},
			want:  "zone-a: " + strings.Repeat("é", maxCurrentlyPlayingLength-len("zone-a: ")-1) + "…",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := formatCurrentlyPlaying(tt.zones, "")
			assert.Equal(t, tt.want, got)
			assert.LessOrEqual(t, utf8.RuneCountInString(got), maxCurrentlyPlayingLength)
		})
	}
}

func TestStoredTidalOption(t *testing.T) {
	t.Parallel()
	second := PlaybackOption{URI: "https://tidal.com/browse/playlist/example-second", MediaType: "tidal"}
	options := []PlaybackOption{{URI: "https://tidal.com/browse/playlist/example-first", MediaType: "tidal"}, second}
	tests := []struct {
		stored string
		zone   string
		found  bool
	}{
		{stored: "zone-a: tidal:example-second; zone-b: example-rain", zone: "zone-a", found: true},
		{stored: "zone-a: tidal:example-second", zone: "zone-b"},
		{stored: "none: tidal:example-second", zone: "none", found: true},
		// These values mean that nothing played, even for a zone with the same name.
		{stored: "none", zone: "none"},
		{stored: "", zone: "zone-a"},
		{stored: "unknown", zone: "unknown"},
		{stored: "unavailable", zone: "unavailable"},
	}
	for _, tt := range tests {
		t.Run(tt.zone+" in "+tt.stored, func(t *testing.T) {
			env := testutil.NewEnv(t)
			require.NoError(t, env.StateMgr.SetString("currentlyPlayingMusicUri", tt.stored))
			manager := NewManager(context.Background(), env.MockHA, env.StateMgr, &MusicConfig{}, env.Logger, false, nil, nil)

			option, found := manager.storedTidalOption(tt.zone, options)
			assert.Equal(t, tt.found, found)
			if tt.found {
				assert.Equal(t, second, option)
			}
		})
	}
}
