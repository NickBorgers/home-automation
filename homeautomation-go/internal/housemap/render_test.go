package housemap

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWriteSVG_ExampleIsWellFormed(t *testing.T) {
	m := exampleMap(t)
	var buf bytes.Buffer
	require.NoError(t, m.WriteSVG(&buf))

	dec := xml.NewDecoder(&buf)
	elements := map[string]int{}
	var root string
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		if se, ok := tok.(xml.StartElement); ok {
			if root == "" {
				root = se.Name.Local
			}
			elements[se.Name.Local]++
		}
	}
	assert.Equal(t, "svg", root)
	assert.Equal(t, len(m.Spaces), elements["polygon"], "one polygon per space")
	assert.Equal(t, len(m.Doors)+1, elements["line"], "doors, plus the scale bar")
	assert.Equal(t, len(m.Lines), elements["polyline"])
	assert.Equal(t, len(m.Cameras), elements["circle"])
	assert.Equal(t, len(m.Lights)+1, elements["rect"], "one marker per light, plus the background")
	heads := 0
	for _, l := range m.Lights {
		heads += len(l.Heads)
	}
	assert.Equal(t, len(m.Cameras)+heads+1, elements["path"], "camera views, one beam per light head, and the north arrow")
}

func TestWriteSVG_EscapesNamesAndDrawsFullCircles(t *testing.T) {
	m := &Map{
		Spaces: map[string]*Space{"a<b": {Kind: KindYard, Polygon: []Point{{0, 0}, {1, 0}, {1, 1}}}},
		Doors: map[string]*Door{
			"unplaced": {Kind: KindDoor, Connects: []string{"a<b", "x"}},
			"wide":     {Kind: KindOpening, Connects: []string{"a<b", "x"}, Span: []Point{{0, 0}, {1, 0}}},
		},
		Cameras: map[string]*Camera{"all": {At: Point{0, 0}, FovDeg: 360, RangeM: 3},
			"wide": {At: Point{1, 1}, FovDeg: 270, RangeM: 3}},
	}
	var buf bytes.Buffer
	require.NoError(t, m.WriteSVG(&buf))
	assert.Contains(t, buf.String(), "a&lt;b")
	assert.NotContains(t, buf.String(), "<title>unplaced</title>")
	assert.Contains(t, buf.String(), " 0 1 1 ", "a view wider than 180 degrees uses the large arc")
	dec := xml.NewDecoder(&buf)
	for {
		if _, err := dec.Token(); err != nil {
			require.ErrorIs(t, err, io.EOF)
			break
		}
	}
}

func TestWriteReviewHTML_Example(t *testing.T) {
	m := exampleMap(t)
	var buf bytes.Buffer
	seen := map[string]bool{"lounge": true, "kitchen": true, "hall": true}
	require.NoError(t, m.WriteReviewHTML(&buf, ReviewOptions{Source: "testdata/example_house_map.yaml", Seen: seen}))
	page := buf.String()

	assert.True(t, strings.HasPrefix(page, "<title>"), "an artifact fragment starts with <title>")
	for _, tag := range []string{"<html", "<head>", "<head ", "<body"} {
		assert.NotContains(t, page, tag)
	}
	for name := range m.Spaces {
		assert.Contains(t, page, "<title>"+name+" ", "space %s", name)
	}
	for name := range m.Doors {
		assert.Contains(t, page, "<code>"+name+"</code>", "door %s", name)
	}
	for name := range m.Cameras {
		assert.Contains(t, page, "<title>"+name+"</title>", "camera %s", name)
	}
	assert.Contains(t, page, "<code>porch_cam</code>", "the outdoor camera is in the table")
	assert.NotContains(t, page, "<code>cam_hall</code>", "indoor cameras are not in the outdoor table")
	assert.Contains(t, page, `<circle class="cam outdoor"`, "outdoor cameras are marked so the page can colour and hide them")
	assert.Contains(t, page, `<circle class="cam indoor"`, "indoor cameras are marked so the page can colour and hide them")
	assert.Contains(t, page, "<code>study</code> <em>unseen</em>")
	assert.NotContains(t, page, "<code>lounge</code> <em>unseen</em>")
	assert.Contains(t, page, "<code>hall_to_kitchen</code>")
	assert.Contains(t, page, "6 doors and openings")
	assert.Equal(t, 2, strings.Count(page, `<polygon class="beam lt"`), "one beam per head of the example light")
	assert.Contains(t, page, `<rect class="lamp lt"`)
	assert.Contains(t, page, "<title>porch_flood</title>")
	assert.Contains(t, page, `id="t-lights"`, "a map with lights gets a switch to hide them")
	assert.Contains(t, page, "<code>porch_flood</code>", "the light is in the lights table")
	assert.Contains(t, page, "330°, 30°", "the table lists each head's direction")
	assert.NotContains(t, page, "Still to place", "every example door is placed")

	for _, url := range []string{"http://", "https://"} {
		for _, rest := range strings.Split(page, url)[1:] {
			assert.True(t, strings.HasPrefix(rest, "fonts.googleapis.com") || strings.HasPrefix(rest, "www.w3.org"),
				"only Google Fonts may be loaded: %.40s", rest)
		}
	}
}

func TestWriteReviewHTML_NoLightsNoLightControls(t *testing.T) {
	m := exampleMap(t)
	m.Lights = nil
	var buf bytes.Buffer
	require.NoError(t, m.WriteReviewHTML(&buf, ReviewOptions{}))
	page := buf.String()
	assert.NotContains(t, page, `id="t-lights"`)
	assert.NotContains(t, page, "<h2>Lights</h2>")
	assert.NotContains(t, page, `class="beam`)
}

func TestWriteReviewHTML_LightBeamsGrowThePlan(t *testing.T) {
	m := exampleMap(t)
	var without bytes.Buffer
	m.Lights = nil
	require.NoError(t, m.WriteReviewHTML(&without, ReviewOptions{}))

	m.Lights = map[string]*Light{"far": {At: Point{5, 5}, Heads: []LightHead{{HeadingDeg: 90}}, BeamDeg: 30, RangeM: 60}}
	var with bytes.Buffer
	require.NoError(t, m.WriteReviewHTML(&with, ReviewOptions{}))

	viewBox := func(page string) string {
		i := strings.Index(page, `viewBox="`)
		require.GreaterOrEqual(t, i, 0)
		rest := page[i+len(`viewBox="`):]
		return rest[:strings.Index(rest, `"`)]
	}
	assert.NotEqual(t, viewBox(without.String()), viewBox(with.String()), "a long beam widens the plan")
}

func TestWriteReviewHTML_DrawsWallsApartFromFences(t *testing.T) {
	m := exampleMap(t)
	m.Lines["outside"] = &Line{Kind: KindWall, Line: []Point{{0, 0}, {4, 0}, {4, 4}, {0, 0}}}
	var buf bytes.Buffer
	require.NoError(t, m.WriteReviewHTML(&buf, ReviewOptions{}))
	page := buf.String()

	assert.Contains(t, page, `<polyline class="wall"`)
	assert.Contains(t, page, "<title>outside</title>")
	assert.Equal(t, 1, strings.Count(page, `<polyline class="wall"`), "the wall is drawn once, as a wall")
	assert.Equal(t, 1, strings.Count(page, `<polyline class="fence"`), "the example fence is still a fence")
}

func TestWriteReviewHTML_EscapesAndListsUnplaced(t *testing.T) {
	m := exampleMap(t)
	m.Doors["side"] = &Door{Kind: KindDoor, Connects: []string{"kitchen", "yard"}, Lock: "lock.<side>"}
	m.Cameras["porch_cam"].Note = `<script>alert("x")</script>`
	var buf bytes.Buffer
	require.NoError(t, m.WriteReviewHTML(&buf, ReviewOptions{Source: "x"}))
	page := buf.String()
	assert.Contains(t, page, "Still to place")
	assert.Contains(t, page, "<code>side</code>: kitchen ↔ yard · lock <code>lock.&lt;side&gt;</code>")
	assert.NotContains(t, page, `<script>alert`)
	assert.NotContains(t, page, "<em>unseen</em>", "no room presence config marks nothing unseen")
}

func TestAreaHueIsStable(t *testing.T) {
	assert.Equal(t, AreaHue("kitchen"), AreaHue("kitchen"))
	assert.NotEqual(t, AreaHue("kitchen"), AreaHue("lounge"))
	for _, a := range []string{"", "a", "kitchen", "bedroom"} {
		assert.GreaterOrEqual(t, AreaHue(a), 0)
		assert.Less(t, AreaHue(a), 360)
	}
}
