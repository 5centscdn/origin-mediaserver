package abrfallback

import (
	"context"
	"testing"
	"time"

	"github.com/5centscdn/origin-mediaserver/internal/db"
	"github.com/5centscdn/origin-mediaserver/internal/media"
)

type fakeGroups []db.ABRFallbackGroup

func (f fakeGroups) ListABRFallbackGroups(context.Context) ([]db.ABRFallbackGroup, error) {
	return f, nil
}

type harness struct {
	t     *testing.T
	reg   *media.Registry
	m     *Manager
	clock time.Time
	live  chan *media.Stream
}

func newHarness(t *testing.T, tracks ...string) *harness {
	h := &harness{t: t, reg: media.NewRegistry(), clock: time.Unix(1000, 0), live: make(chan *media.Stream, 16)}
	g := db.ABRFallbackGroup{ID: "g1", App: "gpu", Name: "abr", Fallback: "source"}
	for _, tr := range tracks {
		g.Tracks = append(g.Tracks, db.ABRFallbackTrack{App: "gpu", Stream: tr})
	}
	h.m = New(h.reg, fakeGroups{g})
	h.m.now = func() time.Time { return h.clock }
	h.m.OnLive = func(s *media.Stream) { h.live <- s }
	t.Cleanup(func() {
		for _, s := range h.reg.All() {
			h.reg.Unregister(s)
		}
	})
	return h
}

func (h *harness) publish(name, sourceType string) *media.Stream {
	h.t.Helper()
	st := &media.Stream{Key: media.StreamKey{App: "gpu", Name: name}, SourceType: sourceType}
	if err := h.reg.Register(st); err != nil {
		h.t.Fatal(err)
	}
	st.Bus.SetCodecInfo(&media.CodecInfo{VideoCodec: media.CodecH264, Width: 3840, Height: 2160})
	return st
}

// tick advances the clock by d and runs one check.
func (h *harness) tick(d time.Duration) {
	h.clock = h.clock.Add(d)
	h.m.Tick(context.Background())
}

func (h *harness) get(name string) *media.Stream {
	return h.reg.Get(media.StreamKey{App: "gpu", Name: name})
}

// A rendition that goes away is replaced by the source after the grace
// period; the stand-in relays the source from its next keyframe and
// carries its CodecInfo.
func TestFallback_ReplacesMissingRendition(t *testing.T) {
	h := newHarness(t, "stream1", "stream2")
	src := h.publish("source", "rtmp")
	h.publish("stream1", "rtmp")
	s2 := h.publish("stream2", "srt")
	h.tick(time.Second)

	h.reg.Unregister(s2) // transcoder output lost
	h.tick(time.Second)
	if got := h.get("stream2"); got != nil {
		t.Fatalf("replaced before the grace period: %+v", got.SourceType)
	}
	h.tick(2 * time.Second)
	fb := h.get("stream2")
	if fb == nil || fb.SourceType != media.SourceABRFallback || !fb.IsStandIn() {
		t.Fatalf("stream2 not replaced by the source: %+v", fb)
	}
	if fb.Bus.CodecInfo() == nil || fb.Bus.CodecInfo().Width != 3840 {
		t.Fatal("stand-in lacks the source's CodecInfo")
	}
	select {
	case s := <-h.live:
		if s != fb {
			t.Fatal("OnLive got another stream")
		}
	case <-time.After(time.Second):
		t.Fatal("OnLive not called")
	}
	if h.get("stream1").IsStandIn() {
		t.Fatal("live stream1 was touched")
	}

	sub := fb.Bus.Subscribe(context.Background())
	defer sub.Close()
	time.Sleep(20 * time.Millisecond) // let the relay subscribe

	// A delta frame before any keyframe is dropped; the keyframe starts it.
	src.Bus.Publish(&media.Packet{Codec: media.CodecH264, DTS: 1, PTS: 1, Data: []byte{1}})
	src.Bus.Publish(&media.Packet{Codec: media.CodecH264, DTS: 2, PTS: 2, IsKeyframe: true, Data: []byte{2}})
	src.Bus.Publish(&media.Packet{Codec: media.CodecAAC, DTS: 3, PTS: 3, Data: []byte{3}})
	for _, want := range []int64{2, 3} {
		select {
		case p := <-sub.Chan():
			if p.DTS != want {
				t.Fatalf("relayed DTS %d, want %d", p.DTS, want)
			}
		case <-time.After(time.Second):
			t.Fatalf("packet DTS %d not relayed", want)
		}
	}
}

// The transcoder reconnecting evicts the stand-in (as RTMP/SRT publish
// do), and the manager leaves the real rendition alone.
func TestFallback_TranscoderTakesRenditionBack(t *testing.T) {
	h := newHarness(t, "stream1")
	h.publish("source", "rtmp")
	s1 := h.publish("stream1", "rtmp")
	h.tick(time.Second)
	h.reg.Unregister(s1)
	h.tick(time.Second)
	h.tick(2 * time.Second)
	fb := h.get("stream1")
	if fb == nil || !fb.IsStandIn() {
		t.Fatal("no stand-in")
	}

	h.reg.Unregister(fb) // what handlePublish does for a stand-in
	back := h.publish("stream1", "rtmp")
	for i := 0; i < 5; i++ {
		h.tick(time.Second)
	}
	if h.get("stream1") != back {
		t.Fatal("the transcoder's rendition was replaced")
	}
	if len(h.m.active) != 0 {
		t.Fatalf("stand-in still tracked: %v", h.m.active)
	}
}

// Without the source there's nothing to stand in with: the stand-in goes,
// and a missing rendition stays missing until the source is back.
func TestFallback_SourceGone(t *testing.T) {
	h := newHarness(t, "stream1")
	src := h.publish("source", "rtmp")
	s1 := h.publish("stream1", "rtmp")
	h.tick(time.Second)
	h.reg.Unregister(s1)
	h.tick(time.Second)
	h.tick(2 * time.Second)
	if fb := h.get("stream1"); fb == nil || !fb.IsStandIn() {
		t.Fatal("no stand-in")
	}

	h.reg.Unregister(src)
	h.tick(time.Second)
	if h.get("stream1") != nil {
		t.Fatal("stand-in kept without a source")
	}
	h.tick(5 * time.Second)
	if h.get("stream1") != nil {
		t.Fatal("stand-in started without a source")
	}

	// The source reconnects: the rendition is replaced again.
	h.publish("source", "rtmp")
	h.tick(time.Second)
	h.tick(2 * time.Second)
	if fb := h.get("stream1"); fb == nil || !fb.IsStandIn() {
		t.Fatal("no stand-in after the source came back")
	}
}

// A source that reconnects (new *Stream) while standing in is relayed
// again at once, without waiting for the grace period.
func TestFallback_SourceReconnects(t *testing.T) {
	h := newHarness(t, "stream1")
	src := h.publish("source", "rtmp")
	s1 := h.publish("stream1", "rtmp")
	h.tick(time.Second)
	h.reg.Unregister(s1)
	h.tick(time.Second)
	h.tick(2 * time.Second)
	old := h.get("stream1")

	h.reg.Unregister(src)
	h.publish("source", "rtmp")
	h.tick(time.Second)
	fb := h.get("stream1")
	if fb == nil || !fb.IsStandIn() || fb == old {
		t.Fatal("stand-in not restarted on the new source")
	}
}

// A pattern track guards the renditions it has seen live, never one that
// never published, and never the source even when the pattern matches it.
func TestFallback_PatternTrack(t *testing.T) {
	h := newHarness(t, "stream%i")
	h.m.groups = fakeGroups{{ID: "g1", App: "gpu", Name: "abr", Fallback: "stream0",
		Tracks: []db.ABRFallbackTrack{{App: "gpu", Stream: "stream%i"}}}}
	h.publish("stream0", "rtmp") // the source, matching the pattern
	s2 := h.publish("stream2", "rtmp")
	s2.ABRGroup, s2.ABRVariantIndex = "stream", 2
	h.tick(time.Second)

	h.reg.Unregister(s2)
	h.tick(time.Second)
	h.tick(2 * time.Second)
	fb := h.get("stream2")
	if fb == nil || !fb.IsStandIn() {
		t.Fatal("seen pattern rendition not replaced")
	}
	if fb.ABRGroup != "stream" || fb.ABRVariantIndex != 2 {
		t.Fatalf("stand-in lost its %%i group: %q %d", fb.ABRGroup, fb.ABRVariantIndex)
	}
	if h.get("stream9") != nil {
		t.Fatal("a rendition that never published was created")
	}
	if src := h.get("stream0"); src == nil || src.IsStandIn() {
		t.Fatal("the source was treated as a rendition")
	}
}

// Turning the fallback off (group no longer listed) removes stand-ins.
func TestFallback_GroupRemoved(t *testing.T) {
	h := newHarness(t, "stream1")
	h.publish("source", "rtmp")
	s1 := h.publish("stream1", "rtmp")
	h.tick(time.Second)
	h.reg.Unregister(s1)
	h.tick(time.Second)
	h.tick(2 * time.Second)
	if fb := h.get("stream1"); fb == nil {
		t.Fatal("no stand-in")
	}
	h.m.groups = fakeGroups{}
	h.m.Invalidate()
	h.tick(time.Second)
	if h.get("stream1") != nil {
		t.Fatal("stand-in kept after the fallback was turned off")
	}
}
