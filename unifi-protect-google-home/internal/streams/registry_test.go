package streams

import (
	"context"
	"errors"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
)

// fakeTrack is a viewer track that counts keyframe requests.
type fakeTrack struct {
	*webrtc.TrackLocalStaticSample
	keyframes int
}

func (t *fakeTrack) RequestKeyframe() { t.keyframes++ }

// fakeProducer records Start/Stop/NewTrack/detach calls.
type fakeProducer struct {
	mu         sync.Mutex
	startCalls int
	stopCalls  int
	startCtx   context.Context // ctx passed to the most recent Start
	startErr   error
	trackErr   error
	attached   int
}

func (p *fakeProducer) Start(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.startCalls++
	p.startCtx = ctx
	return p.startErr
}

func (p *fakeProducer) NewTrack() (Track, func(), error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.trackErr != nil {
		return nil, nil, p.trackErr
	}
	sample, err := webrtc.NewTrackLocalStaticSample(
		webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264}, "video", "test")
	if err != nil {
		return nil, nil, err
	}
	p.attached++
	return &fakeTrack{TrackLocalStaticSample: sample}, func() {
		p.mu.Lock()
		p.attached--
		p.mu.Unlock()
	}, nil
}

func (p *fakeProducer) Stop() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stopCalls++
	return nil
}

func (p *fakeProducer) counts() (starts, stops int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.startCalls, p.stopCalls
}

func (p *fakeProducer) attachedTracks() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.attached
}

func (p *fakeProducer) lastCtx() context.Context {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.startCtx
}

func ctxDone(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return true
	default:
		return false
	}
}

// waitFor polls cond for up to 2s.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestStreamAcquireRefCounting(t *testing.T) {
	p := &fakeProducer{}
	s := NewStream("cam1", p)

	track1, release1, err := s.Acquire(context.Background())
	if err != nil {
		t.Fatalf("first acquire: %v", err)
	}
	if starts, _ := p.counts(); starts != 1 {
		t.Fatalf("starts = %d after first acquire, want 1", starts)
	}

	// Second acquire while held must reuse the running producer but get
	// its own track: replays to one viewer must not reach the other.
	track2, release2, err := s.Acquire(context.Background())
	if err != nil {
		t.Fatalf("second acquire: %v", err)
	}
	if track2 == track1 {
		t.Fatal("second acquire returned the first viewer's track")
	}
	if starts, _ := p.counts(); starts != 1 {
		t.Fatalf("starts = %d after second acquire, want 1 (no restart while held)", starts)
	}
	if n := p.attachedTracks(); n != 2 {
		t.Fatalf("attached tracks = %d, want 2", n)
	}

	// Releasing one of two refs must not stop the producer.
	release1()
	release1() // idempotent
	if _, stops := p.counts(); stops != 0 {
		t.Fatalf("stops = %d after releasing first ref, want 0", stops)
	}
	if n := p.attachedTracks(); n != 1 {
		t.Fatalf("attached tracks = %d after one release, want 1", n)
	}
	if ctxDone(p.lastCtx()) {
		t.Fatal("start ctx cancelled while a ref is still held")
	}

	// Releasing the last ref stops the producer and cancels its ctx.
	release2()
	if _, stops := p.counts(); stops != 1 {
		t.Fatalf("stops = %d after releasing last ref, want 1", stops)
	}
	if !ctxDone(p.lastCtx()) {
		t.Fatal("start ctx not cancelled after last release")
	}
}

// TestStreamRunContextOutlivesAcquireContext: the producer must run on its
// own context. Acquire is called with the signaling request's context,
// which ends as soon as the answer is sent; the upstream must keep going.
func TestStreamRunContextOutlivesAcquireContext(t *testing.T) {
	p := &fakeProducer{}
	s := NewStream("cam1", p)
	ctx, cancel := context.WithCancel(context.Background())
	_, release, err := s.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer release()
	cancel()
	if ctxDone(p.lastCtx()) {
		t.Fatal("producer context ended with the acquiring request")
	}
}

func TestStreamRestartAfterFullRelease(t *testing.T) {
	p := &fakeProducer{}
	s := NewStream("cam1", p)

	_, release, err := s.Acquire(context.Background())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	release()

	_, release, err = s.Acquire(context.Background())
	if err != nil {
		t.Fatalf("re-acquire: %v", err)
	}
	defer release()
	starts, stops := p.counts()
	if starts != 2 || stops != 1 {
		t.Fatalf("starts=%d stops=%d after re-acquire, want starts=2 stops=1", starts, stops)
	}
}

func TestStreamStartError(t *testing.T) {
	p := &fakeProducer{startErr: errors.New("rtsp connect failed")}
	s := NewStream("cam1", p)

	if _, _, err := s.Acquire(context.Background()); err == nil {
		t.Fatal("acquire succeeded, want producer start error")
	}
	starts, stops := p.counts()
	if starts != 1 || stops != 0 {
		t.Fatalf("starts=%d stops=%d after failed start, want starts=1 stops=0", starts, stops)
	}
	if !ctxDone(p.lastCtx()) {
		t.Fatal("start ctx not cancelled after failed start")
	}

	// The failure must not leave the stream marked started: a later acquire
	// retries the producer.
	p.mu.Lock()
	p.startErr = nil
	p.mu.Unlock()
	_, release, err := s.Acquire(context.Background())
	if err != nil {
		t.Fatalf("acquire after recovery: %v", err)
	}
	defer release()
	if starts, _ := p.counts(); starts != 2 {
		t.Fatalf("starts = %d after recovery acquire, want 2", starts)
	}
}

// TestStreamTrackErrorReleasesRef: a producer that starts but cannot
// attach a track must not leave the stream holding a phantom ref.
func TestStreamTrackErrorReleasesRef(t *testing.T) {
	p := &fakeProducer{trackErr: errors.New("no codec yet")}
	s := NewStream("cam1", p)

	if _, _, err := s.Acquire(context.Background()); err == nil {
		t.Fatal("acquire succeeded, want track error")
	}
	starts, stops := p.counts()
	if starts != 1 || stops != 1 {
		t.Fatalf("starts=%d stops=%d, want the producer stopped again", starts, stops)
	}
}

// TestStreamLinger: with Linger set, the producer survives the last
// release for that long, a re-acquire inside the window reuses it, and it
// stops once the window passes with no viewer.
func TestStreamLinger(t *testing.T) {
	p := &fakeProducer{}
	s := NewStream("cam1", p)
	s.Linger = 100 * time.Millisecond

	_, release, err := s.Acquire(context.Background())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	release()
	if _, stops := p.counts(); stops != 0 {
		t.Fatal("producer stopped immediately despite Linger")
	}

	// Re-acquire inside the window: same producer, and the pending stop
	// from the first release must not fire under the new viewer.
	_, release, err = s.Acquire(context.Background())
	if err != nil {
		t.Fatalf("re-acquire: %v", err)
	}
	time.Sleep(200 * time.Millisecond)
	if starts, stops := p.counts(); starts != 1 || stops != 0 {
		t.Fatalf("starts=%d stops=%d while re-acquired, want 1/0", starts, stops)
	}
	release()
	waitFor(t, "linger stop", func() bool { _, stops := p.counts(); return stops == 1 })
	if starts, _ := p.counts(); starts != 1 {
		t.Fatalf("starts = %d, want 1 (no restart)", starts)
	}
}

// TestStreamWarm: Warm starts the producer without a viewer and drops its
// hold after the given duration.
func TestStreamWarm(t *testing.T) {
	p := &fakeProducer{}
	s := NewStream("cam1", p)

	s.Warm(100 * time.Millisecond)
	waitFor(t, "warm start", func() bool { starts, _ := p.counts(); return starts == 1 })

	// A viewer arriving while warm reuses the producer.
	_, release, err := s.Acquire(context.Background())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	time.Sleep(200 * time.Millisecond) // warm hold expires; viewer still holds
	if starts, stops := p.counts(); starts != 1 || stops != 0 {
		t.Fatalf("starts=%d stops=%d with a viewer attached, want 1/0", starts, stops)
	}
	release()
	if _, stops := p.counts(); stops != 1 {
		t.Fatalf("stops = %d after the last release, want 1", stops)
	}
}

func TestRegistryBasics(t *testing.T) {
	r := NewRegistry()
	if names := r.Names(); len(names) != 0 {
		t.Fatalf("new registry names = %v, want empty", names)
	}
	if _, ok := r.Get("front"); ok {
		t.Fatal("Get on empty registry returned ok")
	}

	front := NewStream("front", &fakeProducer{})
	back := NewStream("back", &fakeProducer{})
	r.Put(front)
	r.Put(back)

	got, ok := r.Get("front")
	if !ok || got != front {
		t.Fatalf("Get(front) = %v, %v; want the stored stream", got, ok)
	}
	names := r.Names()
	sort.Strings(names)
	if len(names) != 2 || names[0] != "back" || names[1] != "front" {
		t.Fatalf("names = %v, want [back front]", names)
	}

	// Put replaces an existing entry under the same name.
	front2 := NewStream("front", &fakeProducer{})
	r.Put(front2)
	if got, _ := r.Get("front"); got != front2 {
		t.Fatal("Put did not replace existing stream")
	}

	r.Delete("front")
	if _, ok := r.Get("front"); ok {
		t.Fatal("Get(front) ok after Delete")
	}
	if names := r.Names(); len(names) != 1 || names[0] != "back" {
		t.Fatalf("names after delete = %v, want [back]", names)
	}
	// Deleting a missing name is a no-op.
	r.Delete("front")
}

func TestStreamConcurrentAcquireRelease(t *testing.T) {
	p := &fakeProducer{}
	s := NewStream("cam1", p)

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, release, err := s.Acquire(context.Background())
			if err != nil {
				t.Errorf("acquire: %v", err)
				return
			}
			release()
		}()
	}
	wg.Wait()

	// All refs released: every Start must have a matching Stop, every
	// track must be detached, and the stream must be restartable.
	starts, stops := p.counts()
	if starts == 0 || starts != stops {
		t.Fatalf("starts=%d stops=%d after all releases, want equal and > 0", starts, stops)
	}
	if n := p.attachedTracks(); n != 0 {
		t.Fatalf("attached tracks = %d after all releases, want 0", n)
	}
	_, release, err := s.Acquire(context.Background())
	if err != nil {
		t.Fatalf("acquire after concurrent churn: %v", err)
	}
	release()
}
