package roompresence

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// successorScene has a cook in the kitchen with a token, held by track "old". The people count is unknown, so it
// cannot confirm a track.
func successorScene(t *testing.T) *scene {
	s := newScene(t)
	s.event(0, "update", "old", "cam_kitchen", []string{"kitchen_to_hall", "kitchen"}, "kitchen")
	s.tokens(1)
	return s
}

func (s *scene) endOld(sec float64) {
	s.event(sec, "end", "old", "cam_kitchen", []string{"kitchen_to_hall", "kitchen"}, "kitchen")
}

func (s *scene) unconfirmed(id string) {
	s.t.Helper()
	require.Contains(s.t, s.tr.active, id)
	assert.False(s.t, s.tr.active[id].confirmed, "%s stays unconfirmed", id)
	assert.Empty(s.t, s.tr.active[id].tokenID)
}

func TestSuccessor_OverlappingTrackTakesTokenWhenOldTrackEnds(t *testing.T) {
	s := successorScene(t)
	s.event(60, "update", "new", "cam_kitchen", []string{"kitchen"}, "kitchen")
	s.unconfirmed("new")
	s.endOld(63)

	s.tokens(1)
	require.True(t, s.tr.active["new"].confirmed)
	assert.Equal(t, ruleHandoff, s.tr.active["new"].rule)
	s.event(120, "update", "new", "cam_kitchen", []string{"kitchen"}, "kitchen")
	for _, tok := range s.tr.tokens {
		assert.Equal(t, at(120), tok.lastSeen, "the new track's updates count as sightings")
	}
}

func TestSuccessor_FollowsPersonToNextArea(t *testing.T) {
	s := successorScene(t)
	s.event(60, "update", "new", "cam_kitchen", []string{"lounge"}, "lounge")
	s.endOld(63)
	s.tokens(1)
	s.occupied("lounge")
	s.empty("kitchen")
}

// A track that began long before the old one ended is someone, or something, else that was in view beside them.
func TestSuccessor_NotATrackThatRanBesideTheOldOne(t *testing.T) {
	s := successorScene(t)
	s.event(10, "update", "ghost", "cam_kitchen", []string{"kitchen"}, "kitchen")
	s.event(60, "update", "ghost", "cam_kitchen", []string{"kitchen"}, "kitchen")
	s.endOld(63)
	s.unconfirmed("ghost")
	s.tokens(1)
}

func TestSuccessor_NotWhenThePersonLeftThroughADoorway(t *testing.T) {
	s := newScene(t)
	s.event(0, "update", "old", "cam_lounge", []string{"lounge_to_study", "lounge"}, "lounge")
	s.event(60, "update", "new", "cam_lounge", []string{"lounge"}, "lounge")
	s.event(61, "update", "old", "cam_lounge", []string{"lounge_to_study", "lounge"}, "lounge_to_study")
	s.event(63, "end", "old", "cam_lounge", []string{"lounge_to_study", "lounge"}, "lounge_to_study")
	s.occupied("study")
	s.unconfirmed("new")
}

func TestSuccessor_NotWhileAnotherTrackHoldsTheToken(t *testing.T) {
	s := successorScene(t)
	s.event(1, "update", "other", "cam_lounge", []string{"kitchen"}, "kitchen") // shares the token
	s.event(60, "update", "new", "cam_kitchen", []string{"kitchen"}, "kitchen")
	s.tr.active["new"].confirmed, s.tr.active["new"].tokenID = false, ""
	s.endOld(63)
	s.unconfirmed("new")
	s.tokens(1)
}

// A silent track ends at its last message, so the new track is matched against that time.
func TestSuccessor_OfASilentTrack(t *testing.T) {
	s := successorScene(t)
	s.event(3, "update", "new", "cam_kitchen", []string{"kitchen"}, "kitchen")
	s.unconfirmed("new")
	s.event(50, "update", "new", "cam_kitchen", []string{"kitchen"}, "kitchen")
	s.tick(61) // track_silence_timeout is 60 s
	require.NotContains(t, s.tr.active, "old")
	assert.True(t, s.tr.active["new"].confirmed)
	s.tokens(1)
}

// A second person who came in through the doorway has their own token. They must not take over the first one's.
func TestSuccessor_NotASecondPersonWithTheirOwnToken(t *testing.T) {
	s := successorScene(t)
	s.event(60, "update", "second", "cam_kitchen", []string{"kitchen_to_hall", "kitchen"}, "kitchen_to_hall")
	s.tokens(2)
	own := s.tr.active["second"].tokenID
	require.NotEmpty(t, own)
	s.endOld(63)
	assert.Equal(t, own, s.tr.active["second"].tokenID)
	s.tokens(2)
}

func TestSuccessor_NotInAnAreaThatIsNoNeighbor(t *testing.T) {
	s := successorScene(t)
	s.event(60, "update", "far", "cam_kitchen", []string{"hall"}, "hall")
	s.endOld(63)
	s.unconfirmed("far")
	s.occupied("kitchen")
	s.empty("hall")
}
