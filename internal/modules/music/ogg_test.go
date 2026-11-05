package music

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"testing"
)

// page builds a minimal Ogg page (CRC is not validated by the reader).
func page(continued bool, segments []byte, body []byte) []byte {
	h := make([]byte, 27)
	copy(h, "OggS")
	if continued {
		h[5] = 1
	}
	h[26] = byte(len(segments))
	out := append(h, segments...)
	return append(out, body...)
}

func lacing(n int) []byte {
	var segs []byte
	for n >= 255 {
		segs = append(segs, 255)
		n -= 255
	}
	return append(segs, byte(n))
}

func TestOggReaderPackets(t *testing.T) {
	head := []byte("OpusHead-----------")
	tags := []byte("OpusTags---")
	a := bytes.Repeat([]byte{1}, 10)
	big := bytes.Repeat([]byte{2}, 600) // spans multiple 255-byte segments
	c := bytes.Repeat([]byte{3}, 300)   // split across two pages

	var stream bytes.Buffer
	stream.Write(page(false, lacing(len(head)), head))
	stream.Write(page(false, lacing(len(tags)), tags))
	segs := append(lacing(len(a)), lacing(len(big))...)
	stream.Write(page(false, segs, append(append([]byte{}, a...), big...)))
	// c: first 255 bytes end page 3 (lacing 255 = continues), remainder on a continued page.
	stream.Write(page(false, []byte{255}, c[:255]))
	stream.Write(page(true, []byte{byte(len(c) - 255)}, c[255:]))

	r := newOggOpusReader(&stream)
	for i, want := range [][]byte{a, big, c} {
		got, err := r.Next()
		if err != nil {
			t.Fatalf("packet %d: %v", i, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("packet %d: got %d bytes, want %d", i, len(got), len(want))
		}
	}
	if _, err := r.Next(); !errors.Is(err, io.EOF) {
		t.Fatalf("want EOF, got %v", err)
	}
}

// TestOggReaderWithFFmpeg decodes real ffmpeg output when ffmpeg with libopus is available.
func TestOggReaderWithFFmpeg(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	cmd := exec.Command("ffmpeg", append([]string{"-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=1"}, opusOutputArgs(100)...)...)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		t.Skipf("ffmpeg/libopus unavailable: %v", err)
	}
	r := newOggOpusReader(bytes.NewReader(out))
	n := 0
	for {
		pkt, err := r.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if len(pkt) == 0 || len(pkt) > 1275 {
			t.Fatalf("implausible opus packet size %d", len(pkt))
		}
		n++
	}
	// 1s of audio at 20ms frames = 50 packets (allow encoder padding).
	if n < 49 || n > 52 {
		t.Fatalf("got %d packets, want ~50", n)
	}
}
