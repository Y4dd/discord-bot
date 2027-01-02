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

	ytdlp := ytdlpCommand(ctx, m.app.Config.YtDlpPath,
		"-f", "bestaudio/best", "--no-playlist",
		"--playlist-items", "1", // a link to a list, say an album on an artist's page, would play as one endless song
		"--retry-sleep", "1", // without a pause all 10 tries fail within a second, and that part of the song is left out
		"--no-warnings", "--quiet", "--no-part", "-o", "-", "--", source)
	var ytdlpErr bytes.Buffer
	ytdlp.Stderr = &ytdlpErr

	args := []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-i", "pipe:0"}
	if seek > 0 {
		// Output-side seek: the input is a pipe, so ffmpeg decodes and discards up to the position.
		args = append(args, "-ss", strconv.FormatFloat(seek.Seconds(), 'f', 2, 64))
	}
	args = append(args, opusOutputArgs(volume)...)
	ffmpeg := exec.CommandContext(ctx, m.app.Config.FFmpegPath, args...)
	var ffmpegErr bytes.Buffer
	ffmpeg.Stderr = &ffmpegErr

	pr, pw, err := os.Pipe()
	if err != nil {
		cancel()
		return nil, err
	}
	ytdlp.Stdout = pw
	ffmpeg.Stdin = pr
	stdout, err := ffmpeg.StdoutPipe()
	if err != nil {
		cancel()
		pr.Close()
		pw.Close()
		return nil, err
	}
	if err := ffmpeg.Start(); err != nil {
		cancel()
		pr.Close()
		pw.Close()
		return nil, fmt.Errorf("start ffmpeg: %w", err)
	}
	if err := ytdlp.Start(); err != nil {
		cancel()
		pr.Close()
		pw.Close()
		_ = ffmpeg.Wait()
		return nil, fmt.Errorf("start yt-dlp: %w", err)
	}
	// The children hold their own copies of the pipe ends.
	pr.Close()
	pw.Close()

	s := &audioStream{cancel: cancel, frames: make(chan []byte, 100)} // ~2s buffer
	go func() {
		defer close(s.frames)
		r := newOggOpusReader(stdout)
		frames := 0
	loop:
		for {
			pkt, err := r.Next()
			if err != nil {
				if !errors.Is(err, io.EOF) && ctx.Err() == nil {
					s.err = err
				}
				break
			}
			frames++
			select {
			case s.frames <- pkt:
			case <-ctx.Done():
				break loop
			}
		}
		// Always reap both processes (both are stopped on cancel).
		ffErr := ffmpeg.Wait()
		ytErr := ytdlp.Wait()
		if ctx.Err() != nil || s.err != nil {
			return
		}
		switch {
		case ytErr != nil && (frames == 0 || ffErr == nil): // ffmpeg takes a download that breaks off for the end of the song
			s.err = fmt.Errorf("yt-dlp: %s", orDefault(lastLine(ytdlpErr.String()), ytErr.Error()))
		case ffErr != nil:
			s.err = fmt.Errorf("ffmpeg: %s", orDefault(lastLine(ffmpegErr.String()), ffErr.Error()))
		case frames == 0:
			s.err = errors.New("no audio was produced")
		}
	}()
	return s, nil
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
