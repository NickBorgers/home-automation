package music

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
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
		{name: "nothing plays", want: ""},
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
			got := formatCurrentlyPlaying(tt.zones)
			assert.Equal(t, tt.want, got)
			assert.LessOrEqual(t, utf8.RuneCountInString(got), maxCurrentlyPlayingLength)
		})
	}
}
