package music

import (
	"context"
	"encoding/binary"
	"sync"
	"testing"
	"time"

	"github.com/Y4dd/jester/internal/app"
)

// A song goes on while the new volume is loading, and then continues where it is, without a gap or repeat.
func TestVolumeWithoutGap(t *testing.T) {
	m := New(&app.App{})
	m.UseSilentAudio()
	var mu sync.Mutex
	closed := map[int]bool{} // by volume
	isClosed := func(volume int) bool { mu.Lock(); defer mu.Unlock(); return closed[volume] }
	loaded := map[int]chan struct{}{100: make(chan struct{}), 50: make(chan struct{}), 30: make(chan struct{})}
	close(loaded[100])
	m.openStream = func(ctx context.Context, _ string, seek time.Duration, volume int) (*audioStream, error) {
		ctx, cancel := context.WithCancel(ctx)
		s := &audioStream{frames: make(chan []byte, 100)}
		s.cancel = func() { mu.Lock(); closed[volume] = true; mu.Unlock(); cancel() }
		go func() {
			defer close(s.frames)
			select {
			case <-loaded[volume]:
			case <-ctx.Done():
				return
			}
			for i := uint32(seek / frameLength); ; i++ { // each frame says where in the song it is, and how loud
				select {
				case s.frames <- binary.BigEndian.AppendUint32([]byte{byte(volume)}, i):
				case <-ctx.Done():
					return
				}
			}
		}()
		return s, nil
	}
	p := newPlayer(m, 1, 2, 0, m.newConn(1))
	defer p.shutdown()
	if _, _, err := p.Enqueue([]*Track{{Title: "A", Playable: "A", Duration: time.Hour}}, false); err != nil {
		t.Fatal(err)
	}
	waitPlaying(t, p, "A")

	next := uint32(0)
	play := func(frames int) (volume int) {
		t.Helper()
		for end := next + uint32(frames); next < end; {
			f, _ := p.ProvideOpusFrame()
			if f == nil { // the test is faster than what fills the stream
				time.Sleep(time.Millisecond)
				continue
			}
			if got := binary.BigEndian.Uint32(f[1:]); got != next {
				t.Fatalf("frame %d was played after %d", got, int(next)-1)
			}
			next++
			volume = int(f[0])
		}
		return volume
	}
	play(500)
	p.SetVolume(50)
	if v := play(400); v != 100 { // more than fits in the new stream's buffer
		t.Fatalf("playing at %d before the new volume is ready", v)
	}
	p.SetVolume(30) // changed again meanwhile
	play(50)
	close(loaded[30])
	for deadline := time.Now().Add(5 * time.Second); play(1) != 30; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the new volume never came")
		}
	}
	play(200)
	if got := p.Snapshot().Position; got != time.Duration(next)*frameLength {
		t.Errorf("at %s after %s", got, time.Duration(next)*frameLength)
	}
	for deadline := time.Now().Add(5 * time.Second); !isClosed(100) || !isClosed(50); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("an old stream goes on")
		}
	}
	if isClosed(30) {
		t.Error("the new stream was closed")
	}

	// Skipping while a volume is loading ends that.
	p.SetVolume(50)
	p.Skip()
	for deadline := time.Now().Add(5 * time.Second); p.Snapshot().Current != nil || !isClosed(30); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("still playing after a skip")
		}
	}
	close(loaded[50])
	time.Sleep(3 * frameLength)
	if s := p.Snapshot(); s.Current != nil || s.Position != 0 {
		t.Errorf("a skipped song came back: %+v", s)
	}
}
