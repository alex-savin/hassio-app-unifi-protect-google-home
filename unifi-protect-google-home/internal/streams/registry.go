// Package streams maintains a reference-counted registry of live media streams.
//
// Each Stream has a Producer that, when started, opens an upstream source
// (e.g. RTSP) and fans its media out to per-viewer tracks. Every WebRTC
// session gets its own Track, so the producer can hand a newly connected
// viewer a decodable starting point (the cached keyframe and the frames
// since) without disturbing viewers that are already playing. When the last
// consumer detaches, the Producer is stopped to release the upstream —
// after an optional linger, so a quick re-open skips the reconnect.
package streams

import (
	"context"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/pion/webrtc/v4"
)

// Track is one viewer's media track.
type Track interface {
	webrtc.TrackLocal
	// RequestKeyframe asks the producer to send this viewer a decodable
	// starting point right away (a cached keyframe plus the frames after
	// it) instead of leaving it to wait for the camera's next keyframe.
	// Called when the viewer's media path comes up and on every PLI/FIR.
	RequestKeyframe()
}

// Producer opens an upstream media source and fans it out to tracks.
//
// Lifecycle: Start blocks only long enough to connect to the source; it
// must spawn its own goroutine for the long-running read loop, which
// should exit when ctx is cancelled or Stop is called. NewTrack is only
// called between a successful Start and the matching Stop.
type Producer interface {
	Start(ctx context.Context) error
	// NewTrack attaches a new viewer track. detach removes it again and
	// must be safe to call after Stop.
	NewTrack() (t Track, detach func(), err error)
	Stop() error
}

// Stream couples a name with a Producer and tracks consumers.
type Stream struct {
	Name     string
	Producer Producer
	// Linger keeps the producer running this long after the last consumer
	// detaches. Zero stops it immediately. Set before first use.
	Linger time.Duration

	mu      sync.Mutex
	refs    int
	started bool
	cancel  context.CancelFunc
	// idleGen invalidates pending linger stops: every ref bumps it, and a
	// linger timer only stops the producer if no ref happened since.
	idleGen uint64
}

// NewStream returns an idle Stream wrapping the given Producer.
func NewStream(name string, p Producer) *Stream {
	return &Stream{Name: name, Producer: p}
}

// Acquire starts the producer on first ref and attaches a new viewer
// track. The release function MUST be called when done; it is idempotent.
func (s *Stream) Acquire(ctx context.Context) (Track, func(), error) {
	if err := s.ref(ctx); err != nil {
		return nil, nil, err
	}
	t, detach, err := s.Producer.NewTrack()
	if err != nil {
		s.unref()
		return nil, nil, fmt.Errorf("new track: %w", err)
	}
	var once sync.Once
	return t, func() {
		once.Do(func() {
			detach()
			s.unref()
		})
	}, nil
}

// Warm starts the producer in the background (if it is not running) and
// holds it for d, so a viewer that arrives within d finds the upstream
// connected and a keyframe cached. Google fetches the stream URL a moment
// before it posts the WebRTC offer; warming at that point takes the
// upstream connect off the viewer's critical path.
func (s *Stream) Warm(d time.Duration) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := s.ref(ctx); err != nil {
			log.Printf("stream[%s] warm: %v", s.Name, err)
			return
		}
		time.AfterFunc(d, s.unref)
	}()
}

// ref takes a consumer reference, starting the producer if needed. The
// producer runs on its own context, cancelled only when it is stopped: the
// caller's ctx (usually an HTTP request's) must not end the upstream once
// the request returns. ctx only lets a caller that is already gone skip
// starting it.
func (s *Stream) ref(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	s.idleGen++
	if !s.started {
		runCtx, cancel := context.WithCancel(context.Background())
		if err := s.Producer.Start(runCtx); err != nil {
			cancel()
			return fmt.Errorf("producer start: %w", err)
		}
		s.cancel = cancel
		s.started = true
	}
	s.refs++
	return nil
}

func (s *Stream) unref() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refs--
	if s.refs > 0 || !s.started {
		return
	}
	if s.Linger <= 0 {
		s.stopLocked()
		return
	}
	gen := s.idleGen
	time.AfterFunc(s.Linger, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.refs == 0 && s.started && s.idleGen == gen {
			s.stopLocked()
		}
	})
}

func (s *Stream) stopLocked() {
	s.cancel()
	_ = s.Producer.Stop()
	s.started = false
	s.cancel = nil
}

// Registry maps stream names → *Stream and is safe for concurrent use.
type Registry struct {
	mu      sync.RWMutex
	streams map[string]*Stream
}

func NewRegistry() *Registry { return &Registry{streams: map[string]*Stream{}} }

// Put inserts or replaces a stream. Replacing a started stream is the
// caller's responsibility (release in-flight refs first).
func (r *Registry) Put(s *Stream) {
	r.mu.Lock()
	r.streams[s.Name] = s
	r.mu.Unlock()
}

// Delete removes a stream entry.
func (r *Registry) Delete(name string) {
	r.mu.Lock()
	delete(r.streams, name)
	r.mu.Unlock()
}

func (r *Registry) Get(name string) (*Stream, bool) {
	r.mu.RLock()
	s, ok := r.streams[name]
	r.mu.RUnlock()
	return s, ok
}

// Names returns a snapshot of registered stream names.
func (r *Registry) Names() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	names := make([]string, 0, len(r.streams))
	for n := range r.streams {
		names = append(names, n)
	}
	return names
}
