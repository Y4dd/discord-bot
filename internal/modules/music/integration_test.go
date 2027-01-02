//go:build integration

// Integration tests hit YouTube/SoundCloud for real and need yt-dlp + ffmpeg on PATH:
//
//	go test -tags "nodave integration" ./internal/modules/music/
package music

import (
	"context"
	"testing"
	"time"

	"github.com/Y4dd/jester/internal/app"
	"github.com/Y4dd/jester/internal/config"
)

func testModule() *Module {
	return New(&app.App{Config: config.Config{YtDlpPath: "yt-dlp", FFmpegPath: "ffmpeg"}})
}

func TestIntegrationResolve(t *testing.T) {
	m := testModule()
	ctx := context.Background()
	for _, in := range []string{
		"https://www.youtube.com/watch?v=dQw4w9WgXcQ",
		"https://www.youtube.com/watch?v=dQw4w9WgXcQ&list=RDdQw4w9WgXcQ&start_radio=1",
		"https://soundcloud.com/forss/flickermood",
		"rick astley never gonna give you up",
	} {
		tracks, _, err := m.resolver.Resolve(ctx, in, false, 1)
		if err != nil || len(tracks) != 1 {
			t.Errorf("Resolve(%q) = %v, %v", in, tracks, err)
			continue
		}
		t.Logf("%s → %q (%s, %s)", in, tracks[0].Title, tracks[0].Source, tracks[0].Duration)
	}
}

// Every track of a playlist must be from a site the bot plays.
func TestIntegrationPlaylists(t *testing.T) {
	m := testModule()
	for _, in := range []string{
		"https://soundcloud.com/forss/sets/soulhack",
		"https://www.youtube.com/playlist?list=PLFgquLnL59alCl_2TQvOiD5Vgm1hCaGSI",
	} {
		tracks, _, err := m.resolver.Resolve(context.Background(), in, false, 1)
		if err != nil || len(tracks) < 2 {
			t.Errorf("Resolve(%q) = %d tracks, %v", in, len(tracks), err)
		}
		for _, tr := range tracks {
			if Classify(tr.Playable).Source == SourceRefused {
				t.Errorf("%s would be refused", tr.Playable)
			}
		}
		t.Logf("%s → %d tracks", in, len(tracks))
	}
}

func TestIntegrationStream(t *testing.T) {
	m := testModule()
	cases := []struct {
		source string
		seek   time.Duration
	}{
		{"https://www.youtube.com/watch?v=dQw4w9WgXcQ", 0},
		{"https://www.youtube.com/watch?v=dQw4w9WgXcQ", 60 * time.Second},
		{"https://soundcloud.com/forss/flickermood", 0},
		{"ytsearch1:daft punk one more time audio", 0},
	}
	for _, c := range cases {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		s, err := m.startStream(ctx, c.source, c.seek, 100)
		if err != nil {
			t.Fatalf("%s: %v", c.source, err)
		}
		start := time.Now()
		frames := 0
		for frames < 150 { // 3s of audio
			select {
			case _, ok := <-s.frames:
				if !ok {
					t.Fatalf("%s (seek %s): stream ended after %d frames: %v", c.source, c.seek, frames, s.err)
				}
				frames++
			case <-ctx.Done():
				t.Fatalf("%s: timed out after %d frames", c.source, frames)
			}
		}
		t.Logf("%s (seek %s): first 3s of audio in %s", c.source, c.seek, time.Since(start).Round(time.Millisecond))
		s.Close()
		cancel()
	}
}
