package housemap

import (
	_ "embed"
	"fmt"
	"hash/fnv"
	"html/template"
	"io"
	"math"
	"sort"
	"strings"
)

//go:embed review.html.tmpl
var reviewTemplate string

var reviewTmpl = template.Must(template.New("review").Funcs(template.FuncMap{
	"f0": func(v float64) string { return fmt.Sprintf("%.0f", v) },
	"f1": func(v float64) string { return fmt.Sprintf("%.1f", v) },
}).Parse(reviewTemplate))

// ReviewOptions are the inputs to the review page that are not in the map.
type ReviewOptions struct {
	// Source names the map file in the page header.
	Source string

	// Seen optionally tells which room presence areas a camera sees. Areas missing from it are marked
	// unseen in the legend. Nil marks none.
	Seen map[string]bool
}

// AreaHue is the hue, 0 to 359, that tints an area. It comes from a hash of the name, so it stays the same
// from one render to the next and needs no per-area setting.
func AreaHue(area string) int {
	h := fnv.New32a()
	_, _ = h.Write([]byte(area))
	return int(h.Sum32() % 360)
}

type reviewLine struct{ X1, Y1, X2, Y2 float64 }

type reviewSpace struct {
	Name, Kind, Area, Points string
	Hue                      int
}

type reviewDoor struct {
	Name, Class, KindLabel string
	X1, Y1, X2, Y2, Width  float64
	Zones                  []string
}

type reviewUnplaced struct{ Name, A, B, Lock string }

type reviewCamera struct {
	Name, Wedge, Note   string
	X, Y                float64
	Heading, Fov, Range float64
	Outdoor             bool
	// Class is "outdoor" or "indoor". The page colours the two kinds apart and hides each with its own switch.
	Class string
}

type reviewLight struct {
	Name, Note string
	Beams      []string
	// X, Y is the mount. MX, MY is the top left of the 9 px marker square around it.
	X, Y, MX, MY float64
	Heads        []float64
	Beam         float64
	Range        float64
}

type reviewLabel struct {
	Class, Text string
	X, Y        float64
}

type reviewArea struct {
	Name   string
	Hue    int
	Unseen bool
}

type reviewPage struct {
	Source                        string
	Valetudo                      *Valetudo
	NRooms                        int
	Width, Height, NorthX, ScaleY float64
	ScaleBar                      int
	Grid                          []reviewLine
	Rooms, Outdoor, Lines         []reviewSpace
	Doors                         []reviewDoor
	Unplaced                      []reviewUnplaced
	Cameras                       []reviewCamera
	Lights                        []reviewLight
	Labels                        []reviewLabel
	Areas                         []reviewArea
}

// WriteReviewHTML writes a review page for the map: a north-up plan on a 5 m grid with side panels for
// cameras, lights, areas and doors. The page is one self-contained HTML fragment that starts with <title>, ready
// to publish as an artifact. It loads only Google Fonts.
func (m *Map) WriteReviewHTML(w io.Writer, opts ReviewOptions) error {
	// The box holds every space, line, camera view and light beam, plus 2 m.
	x0, y0 := math.Inf(1), math.Inf(1)
	x1, y1 := math.Inf(-1), math.Inf(-1)
	grow := func(p Point) {
		x0, y0, x1, y1 = math.Min(x0, p[0]), math.Min(y0, p[1]), math.Max(x1, p[0]), math.Max(y1, p[1])
	}
	for _, s := range m.Spaces {
		for _, p := range s.Polygon {
			grow(p)
		}
	}
	for _, l := range m.Lines {
		for _, p := range l.Line {
			grow(p)
		}
	}
	for _, c := range m.Cameras {
		for _, p := range cameraWedge(c) {
			grow(p)
		}
	}
	for _, l := range m.Lights {
		for _, h := range l.Heads {
			for _, p := range wedgePoints(l.At, h.HeadingDeg, l.BeamDeg, l.RangeM) {
				grow(p)
			}
		}
	}
	x0, y0, x1, y1 = x0-svgMargin, y0-svgMargin, x1+svgMargin, y1+svgMargin
	sx := func(x float64) float64 { return (x - x0) * svgScale }
	sy := func(y float64) float64 { return (y1 - y) * svgScale }
	pts := func(points []Point) string {
		parts := make([]string, len(points))
		for i, p := range points {
			parts[i] = fmt.Sprintf("%.1f,%.1f", sx(p[0]), sy(p[1]))
		}
		return strings.Join(parts, " ")
	}

	pg := reviewPage{
		Source: opts.Source, Valetudo: m.Valetudo,
		Width: sx(x1), Height: sy(y0), NorthX: sx(x1) - 24, ScaleY: sy(y0) - 16, ScaleBar: int(scaleBarM * svgScale),
	}
	for x := math.Floor(x0/5)*5 + 5; x <= x1; x += 5 {
		pg.Grid = append(pg.Grid, reviewLine{sx(x), 0, sx(x), pg.Height})
	}
	for y := math.Floor(y0/5)*5 + 5; y <= y1; y += 5 {
		pg.Grid = append(pg.Grid, reviewLine{0, sy(y), pg.Width, sy(y)})
	}

	areas := map[string]bool{}
	for _, name := range sortedKeys(m.Spaces) {
		s := m.Spaces[name]
		c := centroid(s.Polygon)
		label := reviewLabel{Class: "on", Text: strings.ReplaceAll(name, "_", " "), X: sx(c[0]), Y: sy(c[1])}
		sp := reviewSpace{Name: name, Kind: s.Kind, Area: s.Area, Points: pts(s.Polygon)}
		if s.Kind == KindRoom {
			label.Class = "rn"
			sp.Hue = AreaHue(s.Area)
			pg.Rooms = append(pg.Rooms, sp)
			areas[s.Area] = true
		} else {
			pg.Outdoor = append(pg.Outdoor, sp)
		}
		pg.Labels = append(pg.Labels, label)
	}
	pg.NRooms = len(pg.Rooms)
	// Larger outdoor spaces first, so a pool drawn inside a yard stays visible.
	sort.SliceStable(pg.Outdoor, func(i, j int) bool {
		return PolygonArea(m.Spaces[pg.Outdoor[i].Name].Polygon) > PolygonArea(m.Spaces[pg.Outdoor[j].Name].Polygon)
	})
	for _, a := range sortedKeys(areas) {
		pg.Areas = append(pg.Areas, reviewArea{Name: a, Hue: AreaHue(a), Unseen: opts.Seen != nil && !opts.Seen[a]})
	}

	for _, name := range sortedKeys(m.Doors) {
		d := m.Doors[name]
		if !d.Placed() {
			pg.Unplaced = append(pg.Unplaced, reviewUnplaced{Name: name, A: d.Connects[0], B: d.Connects[1], Lock: d.Lock})
			continue
		}
		rd := reviewDoor{
			Name: name, Class: "door", KindLabel: d.Kind,
			X1: sx(d.Span[0][0]), Y1: sy(d.Span[0][1]), X2: sx(d.Span[1][0]), Y2: sy(d.Span[1][1]),
			Width: Distance(d.Span[0], d.Span[1]),
		}
		if d.Kind == KindOpening {
			rd.KindLabel = "open plan"
			if !d.Exterior {
				rd.Class = "opening"
			}
		}
		if d.Exterior {
			rd.Class += " ext"
		}
		for _, cam := range sortedKeys(d.Zones) {
			rd.Zones = append(rd.Zones, d.Zones[cam])
		}
		pg.Doors = append(pg.Doors, rd)
	}

	for _, name := range sortedKeys(m.Lines) {
		pg.Lines = append(pg.Lines, reviewSpace{Name: name, Kind: m.Lines[name].Kind, Points: pts(m.Lines[name].Line)})
	}

	for _, name := range sortedKeys(m.Cameras) {
		c := m.Cameras[name]
		wedge := cameraWedge(c)
		x, y := sx(c.At[0]), sy(c.At[1])
		outdoor := m.Outdoor(c)
		class := "indoor"
		if outdoor {
			class = "outdoor"
		}
		pg.Cameras = append(pg.Cameras, reviewCamera{
			Name: name, Wedge: pts(wedge), Note: c.Note, X: x, Y: y,
			Heading: c.HeadingDeg, Fov: c.FovDeg, Range: c.RangeM, Outdoor: outdoor, Class: class,
		})
		pg.Labels = append(pg.Labels, reviewLabel{Class: "cn " + class, Text: strings.ReplaceAll(name, "_", " "), X: x + 8, Y: y - 6})
	}

	for _, name := range sortedKeys(m.Lights) {
		l := m.Lights[name]
		x, y := sx(l.At[0]), sy(l.At[1])
		rl := reviewLight{Name: name, Note: l.Note, X: x, Y: y, MX: x - 4.5, MY: y - 4.5, Beam: l.BeamDeg, Range: l.RangeM}
		for _, h := range l.Heads {
			rl.Beams = append(rl.Beams, pts(wedgePoints(l.At, h.HeadingDeg, l.BeamDeg, l.RangeM)))
			rl.Heads = append(rl.Heads, h.HeadingDeg)
		}
		pg.Lights = append(pg.Lights, rl)
		pg.Labels = append(pg.Labels, reviewLabel{Class: "ln lt", Text: strings.ReplaceAll(name, "_", " "), X: x + 8, Y: y + 14})
	}

	return reviewTmpl.Execute(w, pg)
}

// cameraWedge is the outline of a camera's view: the camera, then 17 points along the arc at its range.
func cameraWedge(c *Camera) []Point {
	return wedgePoints(c.At, c.HeadingDeg, c.FovDeg, c.RangeM)
}

// wedgePoints is the outline of a pie slice: the tip, then 17 points along the arc at rangeM. heading is the
// middle of the slice in degrees clockwise from north, width its angle in degrees.
func wedgePoints(from Point, heading, width, rangeM float64) []Point {
	wedge := []Point{from}
	for i := 0; i <= 16; i++ {
		r := (heading - width/2 + width*float64(i)/16) * math.Pi / 180
		wedge = append(wedge, Point{from[0] + rangeM*math.Sin(r), from[1] + rangeM*math.Cos(r)})
	}
	return wedge
}
