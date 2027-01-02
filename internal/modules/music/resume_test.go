package music

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Y4dd/jester/internal/app"
	"github.com/Y4dd/jester/internal/config"
)

// A download that dies halfway is reported, though ffmpeg is happy with what it got.
func TestBrokenDownloadIsAnError(t *testing.T) {
	dir := t.TempDir()
	var audio bytes.Buffer
	for _, pkt := range []string{"OpusHead", "OpusTags", "frame"} {
		audio.WriteString("OggS\x00\x00")
		audio.Write(make([]byte, 20))
		audio.Write([]byte{1, byte(len(pkt))})
		audio.WriteString(pkt)
	}
	write := func(name, content string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}
	data := write("audio", audio.String())
	for exit, broken := range map[string]bool{"0": false, "1": true} {
		m := New(&app.App{Config: config.Config{
			YtDlpPath:  write("yt-dlp"+exit, "#!/bin/sh\ncat '"+data+"'\nexit "+exit+"\n"),
			FFmpegPath: write("ffmpeg"+exit, "#!/bin/sh\nexec cat\n"),
		}})
		s, err := m.startStream(t.Context(), "x", 0, 100)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for range s.frames {
			n++
		}
		if n != 1 || (s.err != nil) != broken {
			t.Errorf("yt-dlp exit %s: %d frames, error %v", exit, n, s.err)
		}
	}
}

func TestBrokenStreamResumes(t *testing.T) {
	const second = int(time.Second / frameLength)
	for _, c := range []struct {
		name   string
		track  Track
		frames []int // each stream breaks after this many
		want   []time.Duration
	}{
		{"picks up where it broke, until it makes no progress", Track{Duration: time.Hour}, []int{20 * second, 15 * second, second}, []time.Duration{0, 20 * time.Second, 35 * time.Second}},
		{"breaks at once", Track{Duration: time.Hour}, []int{0}, []time.Duration{0}},
		{"breaks at the very end", Track{Duration: 22 * time.Second}, []int{20 * second}, []time.Duration{0}},
		{"live", Track{Live: true}, []int{20 * second}, []time.Duration{0}},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := New(&app.App{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
			m.UseSilentAudio()
			next := make(chan struct{})
			var seeks []time.Duration
			m.openStream = func(_ context.Context, source string, seek time.Duration, _ int) (*audioStream, error) {
				s := &audioStream{cancel: func() {}, frames: make(chan []byte, 2000)}
				if source == "next" {
					close(next)
					return s, nil
				}
				for range c.frames[len(seeks)] {
					s.frames <- nil
				}
				seeks = append(seeks, seek)
				s.err = errors.New("connection reset")
				close(s.frames)
				return s, nil
			}
			p := newPlayer(m, 1, 2, 0, m.newConn(1))
			defer p.shutdown()
			track := c.track
			track.Playable = "song"
			if _, err := p.Enqueue([]*Track{&track, {Playable: "next"}}, false); err != nil {
				t.Fatal(err)
			}
			for deadline := time.Now().Add(5 * time.Second); ; {
				_, _ = p.ProvideOpusFrame()
				select {
				case <-next:
					if len(seeks) != len(c.want) {
						t.Fatalf("started at %v, want %v", seeks, c.want)
					}
					for i := range seeks {
						if seeks[i] != c.want[i] {
							t.Fatalf("started at %v, want %v", seeks, c.want)
						}
					}
					return
				default:
				}
				if time.Now().After(deadline) {
					t.Fatal("the next song never started")
				}
			}
		})
	}
}
