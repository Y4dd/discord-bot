package music

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// opusOutputArgs are the ffmpeg output flags producing 48kHz stereo 20ms Opus frames in Ogg.
func opusOutputArgs(volumePercent int) []string {
	args := []string{"-vn", "-map", "0:a:0?"}
	if volumePercent != 100 {
		args = append(args, "-af", fmt.Sprintf("volume=%.2f", float64(volumePercent)/100))
	}
	return append(args,
		"-c:a", "libopus", "-b:a", "128k", "-ar", "48000", "-ac", "2",
		"-frame_duration", "20", "-application", "audio", "-vbr", "on",
		"-page_duration", "20000", // flush a page per frame to keep latency low
		"-f", "ogg", "pipe:1",
	)
}

// buffered is how much audio is kept ready, so that playing goes on while the internet connection drops out. It takes about 0.5 MB.
const buffered = 30 * time.Second

// audioStream is a running `yt-dlp -o - | ffmpeg` pipeline producing Opus frames.
//
// yt-dlp does the downloading itself: YouTube rejects direct media-URL fetches that don't carry
// yt-dlp's exact client headers, so handing the URL to ffmpeg is not reliable.
type audioStream struct {
	cancel context.CancelFunc
	frames chan []byte // closed at end of stream
	err    error       // set before frames is closed
}

// ytdlpCommand prepares a yt-dlp run that is asked to stop when ctx ends, rather than killed: it unpacks itself
// into 85 MB of temporary files, which it only removes (along with its own child process) if it can exit by itself.
func ytdlpCommand(ctx context.Context, path string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 5 * time.Second // then it is killed after all
	return cmd
}

// startStream starts playing source (a page URL or "ytsearch1:<query>") from position seek.
func (m *Module) startStream(parent context.Context, source string, seek time.Duration, volume int) (*audioStream, error) {
	ctx, cancel := context.WithCancel(parent)
	info := m.resolver.infos.get(source)
	p, err := m.startPipeline(ctx, source, info, seek, volume)
	if err != nil {
		cancel()
		return nil, err
	}
	s := &audioStream{cancel: cancel, frames: make(chan []byte, buffered/frameLength)}
	go func() {
		defer close(s.frames)
		for {
			n, err := p.run(ctx, s.frames)
			if err == nil || ctx.Err() != nil {
				return
			}
			m.resolver.infos.forget(source)
			if info == nil || n > 0 {
				s.err = err
				return
			}
			// What was saved about the song is out of date: look it up again.
			info = nil
			if p, s.err = m.startPipeline(ctx, source, nil, seek, volume); s.err != nil {
				return
			}
		}
	}()
	return s, nil
}

// pipeline is one run of yt-dlp and ffmpeg.
type pipeline struct {
	ytdlp, ffmpeg *exec.Cmd
	out           io.Reader
	ytdlpErr      *ytdlpOutput
	ffmpegErr     *bytes.Buffer
}

// startPipeline uses info, what yt-dlp found out about source before, or if that is nil, has yt-dlp look it up and saves it.
func (m *Module) startPipeline(ctx context.Context, source string, info []byte, seek time.Duration, volume int) (*pipeline, error) {
	p := &pipeline{ytdlpErr: &ytdlpOutput{}, ffmpegErr: &bytes.Buffer{}}
	args := []string{"-f", "bestaudio/best", "--no-playlist",
		"--playlist-items", "1", // a link to a list, say an album on an artist's page, would play as one endless song
		"--retry-sleep", "1", // without a pause all 10 tries fail within a second, and that part of the song is left out
		"--no-warnings", "--quiet", "--no-part", "-o", "-"}
	if info != nil {
		args = append(args, "--load-info-json", "-")
	} else {
		args = append(args, "--no-simulate", "--print", "%()j", "--", source) // goes to stderr, as stdout is the audio
		p.ytdlpErr.info = func(info []byte) { m.resolver.infos.put(source, info) }
	}
	p.ytdlp = ytdlpCommand(ctx, m.app.Config.YtDlpPath, args...)
	p.ytdlp.Stderr = p.ytdlpErr
	if info != nil {
		p.ytdlp.Stdin = bytes.NewReader(info)
	}

	args = []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-i", "pipe:0"}
	if seek > 0 {
		// Output-side seek: the input is a pipe, so ffmpeg decodes and discards up to the position.
		args = append(args, "-ss", strconv.FormatFloat(seek.Seconds(), 'f', 2, 64))
	}
	args = append(args, opusOutputArgs(volume)...)
	p.ffmpeg = exec.CommandContext(ctx, m.app.Config.FFmpegPath, args...)
	p.ffmpeg.Stderr = p.ffmpegErr

	pr, pw, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	// The children hold their own copies of the pipe ends.
	defer pr.Close()
	defer pw.Close()
	p.ytdlp.Stdout = pw
	p.ffmpeg.Stdin = pr
	if p.out, err = p.ffmpeg.StdoutPipe(); err != nil {
		return nil, err
	}
	if err := p.ffmpeg.Start(); err != nil {
		return nil, fmt.Errorf("start ffmpeg: %w", err)
	}
	if err := p.ytdlp.Start(); err != nil {
		_ = p.ffmpeg.Process.Kill()
		_ = p.ffmpeg.Wait()
		return nil, fmt.Errorf("start yt-dlp: %w", err)
	}
	return p, nil
}

// run passes on the audio until it ends, and returns how many frames there were.
func (p *pipeline) run(ctx context.Context, out chan<- []byte) (frames int, err error) {
	r := newOggOpusReader(p.out)
	var readErr error
loop:
	for {
		pkt, err := r.Next()
		if err != nil {
			if !errors.Is(err, io.EOF) {
				readErr = err
			}
			break
		}
		frames++
		select {
		case out <- pkt:
		case <-ctx.Done():
			break loop
		}
	}
	// Always reap both processes (both are stopped on cancel).
	ffErr := p.ffmpeg.Wait()
	ytErr := p.ytdlp.Wait()
	switch {
	case readErr != nil:
		return frames, readErr
	case ytErr != nil && (frames == 0 || ffErr == nil): // ffmpeg takes a download that breaks off for the end of the song
		return frames, fmt.Errorf("yt-dlp: %s", orDefault(lastLine(string(p.ytdlpErr.text)), ytErr.Error()))
	case ffErr != nil:
		return frames, fmt.Errorf("ffmpeg: %s", orDefault(lastLine(p.ffmpegErr.String()), ffErr.Error()))
	case frames == 0:
		return 0, errors.New("no audio was produced")
	}
	return frames, nil
}

// ytdlpOutput splits what yt-dlp writes to stderr into what it found out about the song, a first line of JSON, and errors.
type ytdlpOutput struct {
	info func([]byte) // nil once it was called
	text []byte
}

func (o *ytdlpOutput) Write(p []byte) (int, error) {
	o.text = append(o.text, p...)
	if o.info != nil && o.text[0] == '{' {
		if line, rest, ok := bytes.Cut(o.text, []byte("\n")); ok {
			o.info(line)
			o.info, o.text = nil, bytes.Clone(rest)
		}
	}
	return len(p), nil
}

const (
	maxInfos   = 20 // each can take up 700 KB
	maxInfoAge = time.Hour
)

// infoCache keeps what yt-dlp found out about songs: looking it up takes about 7 seconds on YouTube, which every seek
// and volume change would wait for.
type infoCache struct {
	mu    sync.Mutex
	infos map[string]savedInfo
}

type savedInfo struct {
	json []byte
	at   time.Time
}

func (c *infoCache) get(source string) []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	if i := c.infos[source]; time.Since(i.at) < maxInfoAge {
		return i.json
	}
	return nil
}

func (c *infoCache) put(source string, json []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.infos == nil {
		c.infos = map[string]savedInfo{}
	}
	c.infos[source] = savedInfo{json, time.Now()}
	if len(c.infos) > maxInfos {
		oldest := source
		for k, i := range c.infos {
			if i.at.Before(c.infos[oldest].at) {
				oldest = k
			}
		}
		delete(c.infos, oldest)
	}
}

func (c *infoCache) forget(source string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.infos, source)
}

func (s *audioStream) Close() {
	s.cancel()
	// Drain so the reader goroutine can exit; ignore remaining frames.
	go func() {
		for range s.frames {
		}
	}()
}

// ytdlpPrefix is what yt-dlp puts before a reason, such as "ERROR: [youtube] dQw4w9WgXcQ: ".
var ytdlpPrefix = regexp.MustCompile(`^(yt-dlp: )?ERROR: (\[[^]]+\] )?([^\s:]+: )?`)

// plainReason makes a yt-dlp error fit to show to members.
func plainReason(s string) string {
	switch {
	case strings.Contains(s, "not a bot"):
		return "YouTube is refusing my connection right now. Try again later"
	case strings.Contains(s, "--cookies"): // private, or for adults only, say
		return "that's only available to people who are signed in there"
	case strings.Contains(s, "HTTP Error 404"):
		return "there's nothing at that link"
	}
	s = ytdlpPrefix.ReplaceAllString(s, "")
	s, _, _ = strings.Cut(s, "; please report this")
	s, _, _ = strings.Cut(s, " (caused by")
	return s
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}
