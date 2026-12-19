package vacuum

import (
	"testing"
	"time"

	"homeautomation/pkg/occupancy"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var testPresence = PresenceConfig{ConfirmSpan: 15 * time.Second, SingleSightingTTL: 60 * time.Second,
	FreshFor: 45 * time.Second, StrictSpan: 30 * time.Second, StrictFreshFor: 90 * time.Second}

// emptyAreas is every area of the test house, known and empty. The cameras see family, strip, den, kitchen
// and lounge.
func emptyAreas() map[string]occupancy.Status {
	out := map[string]occupancy.Status{}
	for _, a := range []string{"family", "strip", "den", "kitchen", "lounge"} {
		out[a] = occupancy.Status{Seen: true}
	}
	for _, a := range []string{"mud", "pantry", "office", "suite", "study"} {
		out[a] = occupancy.Status{}
	}
	return out
}

func findListener(t *testing.T, ls []Listener, source string) Listener {
	t.Helper()
	for _, l := range ls {
		if l.Source == source {
			return l
		}
	}
	require.Failf(t, "no listener", "%s not in %+v", source, ls)
	return Listener{}
}

func TestPresenceTrackerGradesBySightings(t *testing.T) {
	g := loadTestMap(t).Graph()
	tr := NewPresenceTracker(g)
	t0 := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }

	areas := emptyAreas()
	assert.Empty(t, tr.Observe(at(0), areas, testPresence), "an empty, known house has no listeners")

	// A camera sees a person in the kitchen once.
	areas["kitchen"] = occupancy.Status{Occupied: true, Seen: true, LastSeen: at(10)}
	ls := tr.Observe(at(10), areas, testPresence)
	require.Len(t, ls, 1)
	l := ls[0]
	assert.Equal(t, "presence:kitchen", l.Source)
	assert.Equal(t, []string{"kitchen"}, l.Rooms)
	assert.Equal(t, ConfSighted, l.Confidence)
	assert.Equal(t, at(10), l.Since)

	// Sightings go on, but not yet for confirm_span.
	areas["kitchen"] = occupancy.Status{Occupied: true, Seen: true, LastSeen: at(24)}
	l = tr.Observe(at(24), areas, testPresence)[0]
	assert.Equal(t, ConfSighted, l.Confidence)
	assert.Equal(t, 14*time.Second, l.Span)

	// 15 seconds of sightings: confirmed.
	areas["kitchen"] = occupancy.Status{Occupied: true, Seen: true, LastSeen: at(25)}
	l = tr.Observe(at(40), areas, testPresence)[0]
	assert.Equal(t, ConfConfirmed, l.Confidence)
	assert.Equal(t, at(25), l.LastSeen)

	// The token leaves and comes back: the grade starts again.
	areas["kitchen"] = occupancy.Status{Seen: true, LastSeen: at(25)}
	assert.Empty(t, tr.Observe(at(50), areas, testPresence))
	areas["kitchen"] = occupancy.Status{Occupied: true, Seen: true, LastSeen: at(55)}
	l = tr.Observe(at(60), areas, testPresence)[0]
	assert.Equal(t, ConfSighted, l.Confidence)
	assert.Equal(t, at(55), l.Since, "the sighting that filled the area is a little older than the look")
}

func TestPresenceTrackerOpenSpaceIsOneListener(t *testing.T) {
	g := loadTestMap(t).Graph()
	tr := NewPresenceTracker(g)
	t0 := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	areas := emptyAreas()
	tr.Observe(at(0), areas, testPresence)

	// A person walks into the family room and on into the den. The two are one open space.
	areas["family"] = occupancy.Status{Occupied: true, Seen: true, LastSeen: at(5)}
	l := tr.Observe(at(5), areas, testPresence)[0]
	assert.Equal(t, "presence:family", l.Source)
	assert.Equal(t, []string{"den", "family", "strip"}, l.Rooms, "a person in an open space may be in all of it")

	areas["family"] = occupancy.Status{Seen: true, LastSeen: at(12)}
	areas["den"] = occupancy.Status{Occupied: true, Seen: true, LastSeen: at(21)}
	ls := tr.Observe(at(21), areas, testPresence)
	require.Len(t, ls, 1)
	assert.Equal(t, "presence:den", ls[0].Source)
	assert.Equal(t, at(5), ls[0].Since, "moving inside the open space does not start the count again")
	assert.Equal(t, ConfConfirmed, ls[0].Confidence)
}

func TestPresenceTrackerUnseenUnknownAndFirstLook(t *testing.T) {
	g := loadTestMap(t).Graph()
	tr := NewPresenceTracker(g)
	t0 := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)

	// The first look: the lounge is already occupied, the suite holds a token, the kitchen cameras are
	// offline, and the hub has never heard of the study.
	areas := emptyAreas()
	areas["lounge"] = occupancy.Status{Occupied: true, Seen: true, LastSeen: t0.Add(-time.Hour)}
	areas["suite"] = occupancy.Status{Occupied: true}
	areas["kitchen"] = occupancy.Status{Unknown: true, Seen: true}
	delete(areas, "study")
	ls := tr.Observe(t0, areas, testPresence)
	require.Len(t, ls, 4)

	lounge := findListener(t, ls, "presence:lounge")
	assert.Equal(t, ConfConfirmed, lounge.Confidence, "occupied at the first look counts as confirmed")
	assert.True(t, lounge.Since.IsZero())
	assert.Equal(t, spanUnknown, lounge.Span)

	suite := findListener(t, ls, "presence:suite")
	assert.Equal(t, ConfPresumed, suite.Confidence)
	assert.Equal(t, []string{"bath", "bed"}, suite.Rooms)
	assert.True(t, suite.Since.IsZero())

	assert.Equal(t, ConfUnknown, findListener(t, ls, "presence:kitchen").Confidence)
	assert.Equal(t, ConfUnknown, findListener(t, ls, "presence:study").Confidence)

	// The office is entered later: its token has a start time.
	areas["office"] = occupancy.Status{Occupied: true}
	office := findListener(t, tr.Observe(t0.Add(time.Minute), areas, testPresence), "presence:office")
	assert.Equal(t, t0.Add(time.Minute), office.Since)
	assert.True(t, office.LastSeen.IsZero())
	assert.Equal(t, spanUnknown, office.SeenFor, "no camera sighting stands behind the token")

	// A token that a 3 second sighting at the doorway sent in keeps that sighting, however long it stays.
	seen := t0.Add(2 * time.Minute)
	areas["office"] = occupancy.Status{Occupied: true, LastSeen: seen, SeenSince: seen.Add(-3 * time.Second)}
	office = findListener(t, tr.Observe(t0.Add(time.Hour), areas, testPresence), "presence:office")
	assert.Equal(t, ConfPresumed, office.Confidence)
	assert.Equal(t, seen, office.LastSeen)
	assert.Equal(t, 3*time.Second, office.SeenFor)

	// Without a hub nothing is known.
	all := NewPresenceTracker(g).Observe(t0, nil, testPresence)
	assert.Len(t, all, 10)
	for _, l := range all {
		assert.Equal(t, ConfUnknown, l.Confidence, l.Source)
	}
}

func TestListenerGrade(t *testing.T) {
	now := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)
	ago := func(s int) time.Time { return now.Add(-time.Duration(s) * time.Second) }
	sighted := func(sinceAgo, seenAgo int) Listener {
		return Listener{Confidence: ConfSighted, Since: ago(sinceAgo), LastSeen: ago(seenAgo),
			Span: time.Duration(sinceAgo-seenAgo) * time.Second}
	}
	confirmed := func(sinceAgo, seenAgo int) Listener {
		l := sighted(sinceAgo, seenAgo)
		l.Confidence = ConfConfirmed
		return l
	}

	tests := []struct {
		name   string
		l      Listener
		trust  string
		counts bool
		fresh  bool
	}{
		{"trusted counts under every trust", Listener{Confidence: ConfTrusted}, TrustNone, true, false},
		{"none ignores a confirmed person", confirmed(100, 1), TrustNone, false, false},
		{"none ignores a presumed person", Listener{Confidence: ConfPresumed}, TrustNone, false, false},
		{"none ignores an unknown area", Listener{Confidence: ConfUnknown}, TrustNone, false, false},

		{"normal: a new single sighting counts", sighted(5, 5), TrustNormal, true, false},
		{"normal: a single sighting counts for 60s", sighted(60, 60), TrustNormal, true, false},
		{"normal: then it is ignored", sighted(61, 61), TrustNormal, false, false},
		{"normal: a short track counts from its last sighting", sighted(70, 58), TrustNormal, true, false},
		{"normal: a token placed after the last sighting counts from when it appeared",
			Listener{Confidence: ConfSighted, Since: ago(30), LastSeen: ago(500), Span: -470 * time.Second},
			TrustNormal, true, false},
		{"normal: confirmed counts however old, and is fresh for 45s", confirmed(4000, 45), TrustNormal, true, true},
		{"normal: confirmed counts however old, then not fresh", confirmed(4000, 46), TrustNormal, true, false},
		{"normal: presumed counts", Listener{Confidence: ConfPresumed}, TrustNormal, true, false},
		{"normal: unknown counts", Listener{Confidence: ConfUnknown}, TrustNormal, true, false},

		{"strict: a doorway blip is ignored", sighted(5, 5), TrustStrict, false, false},
		{"strict: 29s of sightings is not enough", confirmed(40, 11), TrustStrict, false, false},
		{"strict: 30s of sightings, seen lately, counts", confirmed(40, 10), TrustStrict, true, true},
		{"strict: counts for 90s after the last sighting", confirmed(200, 90), TrustStrict, true, false},
		{"strict: then it is ignored", confirmed(200, 91), TrustStrict, false, false},
		{"strict: there at the first look and seen lately counts",
			Listener{Confidence: ConfConfirmed, LastSeen: ago(10), Span: spanUnknown}, TrustStrict, true, true},
		{"strict: presumed counts", Listener{Confidence: ConfPresumed}, TrustStrict, true, false},
		{"strict: unknown counts as empty", Listener{Confidence: ConfUnknown}, TrustStrict, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := tt.l
			l.Grade(now, tt.trust, testPresence)
			assert.Equal(t, tt.counts, l.Counts)
			assert.Equal(t, tt.fresh, l.Fresh)
			assert.Equal(t, tt.counts, l.Note == "", "a listener that does not count says why: %q", l.Note)
		})
	}
}

// Until is the first moment a listener stops counting with nothing new seen: the scheduler looks again then.
func TestListenerGradeUntil(t *testing.T) {
	now := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)
	ago := func(s int) time.Time { return now.Add(-time.Duration(s) * time.Second) }
	tests := []struct {
		name  string
		l     Listener
		trust string
		until time.Time
	}{
		{"normal: a single sighting ends just after single_sighting_ttl",
			Listener{Confidence: ConfSighted, Since: ago(20), LastSeen: ago(10), Span: 10 * time.Second},
			TrustNormal, ago(10).Add(testPresence.SingleSightingTTL + time.Nanosecond)},
		{"normal: an expired sighting has no end to wait for",
			Listener{Confidence: ConfSighted, Since: ago(90), LastSeen: ago(90)}, TrustNormal, time.Time{}},
		{"normal: a confirmed person does not end by time",
			Listener{Confidence: ConfConfirmed, Since: ago(100), LastSeen: ago(10), Span: 90 * time.Second},
			TrustNormal, time.Time{}},
		{"strict: a long track ends just after strict_fresh_for",
			Listener{Confidence: ConfConfirmed, Since: ago(100), LastSeen: ago(10), Span: 90 * time.Second},
			TrustStrict, ago(10).Add(testPresence.StrictFreshFor + time.Nanosecond)},
		{"strict: a blip does not count and has no end",
			Listener{Confidence: ConfSighted, Since: ago(5), LastSeen: ago(5)}, TrustStrict, time.Time{}},
		{"presumed does not end by time", Listener{Confidence: ConfPresumed}, TrustNormal, time.Time{}},
		{"a trusted listener keeps the end its source gave it",
			Listener{Confidence: ConfTrusted, Until: ago(-30)}, TrustNormal, ago(-30)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := tt.l
			l.Until = tt.l.Until
			l.Grade(now, tt.trust, testPresence)
			assert.Equal(t, tt.until, l.Until)
			if !tt.until.IsZero() && l.Confidence != ConfTrusted {
				l.Grade(tt.until, tt.trust, testPresence)
				assert.False(t, l.Counts, "at that moment the listener no longer counts")
			}
		})
	}
}

func TestPresenceTrackerVariableOffDelay(t *testing.T) {
	tr := NewPresenceTracker(loadTestMap(t).Graph())
	t0 := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	const delay = 2 * time.Minute

	on, _ := tr.Variable(0, at(0), false, delay)
	assert.False(t, on, "off at the first look: no listener")

	on, since := tr.Variable(0, at(10), true, delay)
	assert.True(t, on)
	assert.Equal(t, at(10), since)
	on, since = tr.Variable(0, at(500), true, delay)
	assert.True(t, on)
	assert.Equal(t, at(10), since)

	assert.Zero(t, tr.VariableUntil(0, delay), "nothing ends it while the variable has its value")
	on, _ = tr.Variable(0, at(530), false, delay)
	assert.True(t, on, "the off delay starts when the variable is first seen off")
	assert.Equal(t, at(650), tr.VariableUntil(0, delay))
	on, _ = tr.Variable(0, at(649), false, delay)
	assert.True(t, on)
	on, _ = tr.Variable(0, at(650), false, delay)
	assert.False(t, on)
	assert.Zero(t, tr.VariableUntil(0, delay))

	on, since = tr.Variable(0, at(700), true, delay)
	assert.True(t, on)
	assert.Equal(t, at(700), since)
	on, _ = tr.Variable(0, at(710), false, 0)
	assert.False(t, on, "no off delay: off at once")

	on, _ = tr.Variable(1, at(710), true, delay)
	assert.True(t, on, "each listener has its own memory")
}

// SeenFor is the length of the unbroken sighting that the latest sighting of the open space ends. Without a
// start from room presence it is not known.
func TestPresenceTrackerSeenFor(t *testing.T) {
	g := loadTestMap(t).Graph()
	tr := NewPresenceTracker(g)
	t0 := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }

	areas := emptyAreas()
	tr.Observe(at(0), areas, testPresence)
	areas["kitchen"] = occupancy.Status{Occupied: true, Seen: true, LastSeen: at(10)}
	assert.Equal(t, spanUnknown, tr.Observe(at(10), areas, testPresence)[0].SeenFor, "room presence does not say")

	// Many short sightings: the span grows, the unbroken sighting does not.
	areas["kitchen"] = occupancy.Status{Occupied: true, Seen: true, LastSeen: at(300), SeenSince: at(298)}
	l := tr.Observe(at(300), areas, testPresence)[0]
	assert.Equal(t, 290*time.Second, l.Span)
	assert.Equal(t, 2*time.Second, l.SeenFor)
	assert.Equal(t, ConfConfirmed, l.Confidence)

	// In an open space, the area seen last gives the sighting.
	areas["family"] = occupancy.Status{Occupied: true, Seen: true, LastSeen: at(400), SeenSince: at(340)}
	areas["den"] = occupancy.Status{Seen: true, LastSeen: at(350), SeenSince: at(100)}
	l = findListener(t, tr.Observe(at(400), areas, testPresence), "presence:family")
	assert.Equal(t, time.Minute, l.SeenFor)
}
