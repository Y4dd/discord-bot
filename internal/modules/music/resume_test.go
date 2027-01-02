package music

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Y4dd/jester/internal/app"
	"github.com/Y4dd/jester/internal/config"
)

// oneFrame is a song of one frame, as ffmpeg gives it.
func oneFrame() string { return song(1) }

func song(frames int) string {
	var audio bytes.Buffer
	for _, pkt := range append([]string{"OpusHead", "OpusTags"}, slices.Repeat([]string{"frame"}, frames)...) {
		audio.WriteString("OggS\x00\x00")
		audio.Write(make([]byte, 20))
		audio.Write([]byte{1, byte(len(pkt))})
		audio.WriteString(pkt)
	}
	return audio.String()
}

// A download that stalls is not heard right away.
func TestStalledDownload(t *testing.T) {
	dir := t.TempDir()
	const ready = 25 * time.Second
	for name, content := range map[string]string{
		"audio":  song(int(ready / frameLength)),
		"yt-dlp": "#!/bin/sh\ncat '" + dir + "/audio'\nexec sleep 60\n",
		"ffmpeg": "#!/bin/sh\nexec cat\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	m := New(&app.App{Config: config.Config{YtDlpPath: filepath.Join(dir, "yt-dlp"), FFmpegPath: filepath.Join(dir, "ffmpeg")}})
	s, err := m.startStream(t.Context(), "x", 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for deadline := time.Now().Add(5 * time.Second); len(s.frames) < int(ready/frameLength); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("only %s is ready to play", time.Duration(len(s.frames))*frameLength)
		}
	}
}

// What yt-dlp found out about a song is used the next time, unless it doesn't work any more.
func TestSavedInfo(t *testing.T) {
	dir := t.TempDir()
	path := func(name string) string { return filepath.Join(dir, name) }
	for name, content := range map[string]string{
		"audio":  oneFrame(),
		"ffmpeg": "#!/bin/sh\nexec cat\n",
		"yt-dlp": `#!/bin/sh
cd '` + dir + `'
case " $* " in
*" -J "*) echo lookup >>log; echo '{"title":"T","webpage_url":"song","v":1}'; exit ;;
*" --load-info-json "*)
	info=$(cat)
	echo "saved $info" >>log
	if [ -e expired ]; then rm expired; echo "ERROR: HTTP Error 403: Forbidden" >&2; exit 1; fi
	if [ -e breaks ]; then rm breaks; cat audio; exit 1; fi ;;
*) echo fresh >>log; echo '{"v":2}' >&2 ;;
esac
cat audio
`,
	} {
		if err := os.WriteFile(path(name), []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	m := New(&app.App{Config: config.Config{YtDlpPath: path("yt-dlp"), FFmpegPath: path("ffmpeg")}})
	play := func(source, want string) {
		t.Helper()
		_, err := os.Stat(path("breaks"))
		breaks := err == nil
		_ = os.Remove(path("log"))
		s, err := m.startStream(t.Context(), source, 0, 100)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for range s.frames {
			n++
		}
		log, _ := os.ReadFile(path("log"))
		if got := strings.ReplaceAll(strings.TrimSpace(string(log)), "\n", ", "); got != want || n != 1 || (s.err != nil) != breaks {
			t.Errorf("ran %q with %d frames, %v; want %q", got, n, s.err, want)
		}
	}
	play("search", "fresh")
	play("search", `saved {"v":2}`)
	if _, _, err := m.resolver.Resolve(t.Context(), "https://youtu.be/x", false, 1); err != nil {
		t.Fatal(err)
	}
	play("song", `saved {"title":"T","webpage_url":"song","v":1}`)
	if err := os.WriteFile(path("expired"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	play("song", `saved {"title":"T","webpage_url":"song","v":1}, fresh`)
	play("song", `saved {"v":2}`)
	if err := os.WriteFile(path("breaks"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	play("song", `saved {"v":2}`) // breaks off halfway: the player carries on from there, which must not use the same again
	play("song", "fresh")

	var c infoCache
	for i := range maxInfos + 5 {
		c.put(strconv.Itoa(i), []byte("x"))
	}
	if len(c.infos) != maxInfos || c.get("0") != nil || c.get(strconv.Itoa(maxInfos+4)) == nil {
		t.Errorf("kept %d, want the newest %d", len(c.infos), maxInfos)
	}
	c.infos["old"] = savedInfo{[]byte("x"), time.Now().Add(-2 * maxInfoAge)}
	if c.get("old") != nil {
		t.Error("used something from two hours ago")
	}
}

// A download that dies halfway is reported, though ffmpeg is happy with what it got.
func TestBrokenDownloadIsAnError(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}
	data := write("audio", oneFrame())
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
			var once sync.Once // it is opened again if it is needed before loading it ahead is done
			var seeks []time.Duration
			m.openStream = func(_ context.Context, source string, seek time.Duration, _ int) (*audioStream, error) {
				s := &audioStream{cancel: func() {}, frames: make(chan []byte, 2000)}
				if source == "next" {
					once.Do(func() { close(next) })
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
			if _, _, err := p.Enqueue([]*Track{&track, {Playable: "next"}}, false); err != nil {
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

// yt-dlp leaves 85 MB in /tmp each time it is killed, so stopping it has to let it clean up.
func TestStoppedDownloadCleansUp(t *testing.T) {
	dir := t.TempDir()
	unpacked := filepath.Join(dir, "unpacked")
	ytdlp, ffmpeg := filepath.Join(dir, "yt-dlp"), filepath.Join(dir, "ffmpeg")
	for path, script := range map[string]string{
		ytdlp: "#!/bin/sh\ntrap \"rmdir '" + unpacked + "'; exit\" TERM\nmkdir '" + unpacked + "'\n" +
			"i=0; while [ $i -lt 200 ]; do sleep 0.05; i=$((i+1)); done\n",
		ffmpeg: "#!/bin/sh\nexec cat\n",
	} {
		if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	m := New(&app.App{Config: config.Config{YtDlpPath: ytdlp, FFmpegPath: ffmpeg}})
	waitFor := func(what string, there bool) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			if _, err := os.Stat(unpacked); (err == nil) == there {
				return
			}
			if time.Now().After(deadline) {
				t.Fatal(what)
			}
		}
	}

	s, err := m.startStream(t.Context(), "x", 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	waitFor("the download never started", true)
	s.Close()
	waitFor("a skipped song left its files behind", false)

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, _, err := m.resolver.Resolve(ctx, "x", false, 1)
		done <- err
	}()
	waitFor("the lookup never started", true)
	cancel()
	waitFor("a cancelled lookup left its files behind", false)
	if err := <-done; err == nil {
		t.Error("a cancelled lookup gave a result")
	}
}
