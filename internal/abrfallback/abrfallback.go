// Package abrfallback keeps a manual ABR group's renditions on the air
// while their transcoder is down, by serving the group's source stream in
// their place.
//
// The setup it is built for: an encoder publishes the source (e.g.
// gpu/source) to this origin, a remote transcoder pulls it over RTMP or
// SRT and publishes the renditions back (gpu/stream1..4). When the
// transcoder or its network fails, the renditions disappear while the
// source is still here.
//
// Players read the master once and then poll one rendition's media
// playlist, so swapping the master alone would only help viewers who join
// later. Instead each missing rendition gets a stand-in Stream at its own
// key (SourceType media.SourceABRFallback) that relays the source's
// packets, and the normal output wiring (OnLive → streamoutputs.Start)
// packages it. HLS with the TS container continues the same playlist with
// #EXT-X-DISCONTINUITY (hls.PlaylistRegistry.Previous), so players ride
// through both switches. When the transcoder publishes again, RTMP's
// handlePublish and SRT's handleConnection evict the stand-in
// (media.Stream.IsStandIn), exactly as for a failover backup.
//
// Scope:
//   - Renditions are known from the group's exact-name tracks, plus, for
//     pattern tracks ("stream%i"), every matching stream seen live since
//     the server started (renditions that never published have no URL a
//     player could be on). A group with no rendition live serves the
//     source alone as its master (api.handlePlaylist).
//   - Only a rendition that is gone is replaced. A publisher that stays
//     connected but stops sending is dropped by RTMP's idle timeout or
//     SRT's peer timeout first, then replaced.
//   - During a fallback every rendition carries the source's quality and
//     bitrate. fMP4/CMAF HLS and DASH restart their timeline on each
//     switch, as on any reconnect.
package abrfallback

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/5centscdn/origin-mediaserver/internal/db"
	"github.com/5centscdn/origin-mediaserver/internal/media"
)

// Groups loads the groups that have a fallback source (db.DB).
type Groups interface {
	ListABRFallbackGroups(ctx context.Context) ([]db.ABRFallbackGroup, error)
}

const (
	// DefaultInterval is how often renditions are checked.
	DefaultInterval = time.Second
	// DefaultGrace is how long a rendition must be missing before the
	// source stands in, so a quick transcoder reconnect doesn't cause two
	// switches (and doesn't race the reconnect for the key).
	DefaultGrace = 2 * time.Second
	// reloadEvery is how often the group list is re-read from the DB, so
	// panel edits apply without a restart.
	reloadEvery = 5 * time.Second
)

// Manager runs the fallback loop.
type Manager struct {
	reg    *media.Registry
	groups Groups
	log    *slog.Logger

	// OnLive starts a stand-in's outputs (HLS/DASH/DVR), as a publish
	// would; set before Run.
	OnLive func(*media.Stream)

	Interval, Grace time.Duration
	now             func() time.Time

	mu           sync.Mutex
	cached       []db.ABRFallbackGroup
	loadedAt     time.Time
	seen         map[string]map[media.StreamKey]bool // group ID → pattern renditions seen live
	fields       map[media.StreamKey]abrFields       // last %i membership of each rendition
	missingSince map[media.StreamKey]time.Time
	active       map[media.StreamKey]*standIn
}

// abrFields is the automatic %i ABR membership a rendition had, copied to
// its stand-in so /{app}/{group}/playlist.m3u8 keeps listing it.
type abrFields struct {
	group      string
	index      int
	label      string
	bwHint     int
	heightHint int
}

type standIn struct {
	stream *media.Stream
	source *media.Stream
}

// New returns a Manager reading groups from g.
func New(reg *media.Registry, g Groups) *Manager {
	return &Manager{
		reg: reg, groups: g, log: slog.With("component", "abr-fallback"),
		Interval: DefaultInterval, Grace: DefaultGrace, now: time.Now,
		seen:         map[string]map[media.StreamKey]bool{},
		fields:       map[media.StreamKey]abrFields{},
		missingSince: map[media.StreamKey]time.Time{},
		active:       map[media.StreamKey]*standIn{},
	}
}

// Run checks the groups every Interval until ctx ends, then removes every
// stand-in.
func (m *Manager) Run(ctx context.Context) {
	t := time.NewTicker(m.Interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			m.mu.Lock()
			for k, s := range m.active {
				m.reg.Unregister(s.stream)
				delete(m.active, k)
			}
			m.mu.Unlock()
			return
		case <-t.C:
			m.Tick(ctx)
		}
	}
}

// Invalidate makes the next Tick re-read the groups (after an API edit).
func (m *Manager) Invalidate() {
	m.mu.Lock()
	m.loadedAt = time.Time{}
	m.mu.Unlock()
}

// Tick runs one check. Exported for tests.
func (m *Manager) Tick(ctx context.Context) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	if now.Sub(m.loadedAt) >= reloadEvery {
		gs, err := m.groups.ListABRFallbackGroups(ctx)
		if err != nil {
			m.log.Warn("load ABR fallback groups", "err", err)
		} else {
			m.cached, m.loadedAt = gs, now
		}
	}

	guarded := map[media.StreamKey]*media.Stream{} // rendition → its group's live source (nil: none)
	for _, g := range m.cached {
		srcKey := media.StreamKey{App: g.App, Name: g.Fallback}
		source := m.reg.Get(srcKey)
		if source != nil && source.IsStandIn() {
			source = nil
		}
		for _, k := range m.renditions(g, srcKey) {
			if _, dup := guarded[k]; !dup || guarded[k] == nil {
				guarded[k] = source
			}
		}
	}

	for k, source := range guarded {
		cur := m.reg.Get(k)
		si := m.active[k]
		switch {
		case si != nil && cur == si.stream:
			// Ours. Drop it when the source went away or reconnected (a new
			// *Stream); a reconnected source is relayed again right away.
			if source != si.source {
				m.stop(k, "source changed")
				if source != nil {
					m.start(k, source)
				}
			}
		case cur != nil:
			// The transcoder's own rendition (or someone else's stand-in).
			if si != nil {
				delete(m.active, k) // ours was evicted by a reconnect
				m.log.Info("rendition back from the transcoder", "stream", k)
			}
			delete(m.missingSince, k)
		default:
			if si != nil {
				delete(m.active, k) // ours went away (source bus closed)
			}
			if source == nil {
				delete(m.missingSince, k)
				continue
			}
			since, ok := m.missingSince[k]
			if !ok {
				m.missingSince[k] = now
				continue
			}
			if now.Sub(since) >= m.Grace {
				delete(m.missingSince, k)
				m.start(k, source)
			}
		}
	}

	// Stand-ins of renditions no group guards any more (group deleted,
	// fallback turned off, track removed).
	for k := range m.active {
		if _, ok := guarded[k]; !ok {
			m.stop(k, "no longer guarded")
		}
	}
	for k := range m.missingSince {
		if _, ok := guarded[k]; !ok {
			delete(m.missingSince, k)
		}
	}
}

// renditions lists g's rendition keys: its exact tracks, and the streams
// its pattern tracks have matched while live. The source itself is never
// one, even if a pattern matches it.
func (m *Manager) renditions(g db.ABRFallbackGroup, srcKey media.StreamKey) []media.StreamKey {
	seen := m.seen[g.ID]
	if seen == nil {
		seen = map[media.StreamKey]bool{}
		m.seen[g.ID] = seen
	}
	var out []media.StreamKey
	add := func(k media.StreamKey) {
		for _, o := range out {
			if o == k {
				return
			}
		}
		out = append(out, k)
	}
	for _, t := range g.Tracks {
		if !db.IsStreamPattern(t.Stream) {
			if k := (media.StreamKey{App: t.App, Name: t.Stream}); k != srcKey {
				add(k)
			}
			continue
		}
		for _, st := range m.reg.All() {
			if st.Key.App == t.App && st.Key != srcKey && !st.IsStandIn() &&
				db.MatchStreamPattern(t.Stream, st.Key.Name) {
				seen[st.Key] = true
			}
		}
		for k := range seen {
			if k.App == t.App && db.MatchStreamPattern(t.Stream, k.Name) {
				add(k)
			}
		}
	}
	for _, k := range out {
		if st := m.reg.Get(k); st != nil && !st.IsStandIn() {
			m.fields[k] = abrFields{st.ABRGroup, st.ABRVariantIndex, st.ABRLabel, st.ABRBandwidthHint, st.ABRHeightHint}
		}
	}
	return out
}

// start registers a stand-in at k relaying source. Called with m.mu held.
func (m *Manager) start(k media.StreamKey, source *media.Stream) {
	ctx, cancel := context.WithCancel(context.Background())
	f := m.fields[k]
	st := &media.Stream{
		Key:              k,
		SourceType:       media.SourceABRFallback,
		SourceAddr:       source.Key.String(),
		StopFunc:         cancel,
		ABRGroup:         f.group,
		ABRVariantIndex:  f.index,
		ABRLabel:         f.label,
		ABRBandwidthHint: f.bwHint,
		ABRHeightHint:    f.heightHint,
	}
	st.Bus = media.NewBus()
	if ci := source.Bus.CodecInfo(); ci != nil {
		st.Bus.SetCodecInfo(ci)
	}
	if err := m.reg.Register(st); err != nil {
		cancel() // the transcoder got there first
		return
	}
	m.active[k] = &standIn{stream: st, source: source}
	m.log.Info("rendition offline, serving the source in its place", "stream", k, "source", source.Key)
	go Relay(ctx, source, st)
	if m.OnLive != nil {
		go m.OnLive(st)
	}
}

// stop removes our stand-in at k. Called with m.mu held.
func (m *Manager) stop(k media.StreamKey, why string) {
	if si := m.active[k]; si != nil {
		m.reg.Unregister(si.stream) // also cancels the relay (StopFunc)
		delete(m.active, k)
		m.log.Info("source stand-in removed", "stream", k, "reason", why)
	}
}

// Relay copies source's packets to dst until ctx ends or source stops,
// (the manager then removes dst on its next check). It starts at a video keyframe (an audio-only
// source at once) and keeps dst's CodecInfo in step with source's: the
// packagers read parameter sets from CodecInfo, so the config packets the
// source sent before the relay began aren't needed. Packets are copied
// (Data shared, which consumers never modify).
func Relay(ctx context.Context, source, dst *media.Stream) {
	sub := source.Bus.Subscribe(ctx)
	defer sub.Close()
	started := false
	for {
		var pkt *media.Packet
		var ok bool
		select {
		case <-ctx.Done():
			return
		case pkt, ok = <-sub.Chan():
		}
		if !ok {
			return
		}
		ci := source.Bus.CodecInfo()
		if ci != dst.Bus.CodecInfo() {
			dst.Bus.SetCodecInfo(ci)
		}
		if pkt.Type == media.PacketConfig || pkt.Type == media.PacketEnd {
			continue
		}
		if !started {
			hasVideo := ci != nil && ci.VideoCodec != 0
			if hasVideo && !(pkt.Codec.IsVideo() && pkt.IsKeyframe) {
				continue
			}
			started = true
		}
		cp := *pkt
		dst.Bus.AddBytesIn(int64(len(cp.Data)))
		dst.Bus.Publish(&cp)
	}
}
